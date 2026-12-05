<template>
  <template v-if="!sessionId">
    <div class="empty-prompt">{{ $t('chat.select_session') }}</div>
  </template>
  <template v-else>
    <div class="message-body" :class="'dir-' + direction">
      <!-- turn 导航（CHAT-013，2026-09-24；方向可配见 [42 §2 (154)]）：**与内容分开的专用列/行**、
           **不随内容滚动**、总数最多 10 个（>10 → 每圈 2 轮，覆盖不存在轮次的圈置灰）；
           点击滚动到该轮开始，悬停显示该圈覆盖轮次的用户消息。方向由组件参数 `direction`
           （top/bottom/left/right，**代码可配、无用户配置项**）决定：默认 right（主 chat / 纯对话
           窗口），子会话 = bottom；切换方向时 flex 方向 / 尺寸轴 / 弹层方向 / 边框方向同步切换（CSS）。
           原「向上/向下箭头」浮窗按钮已按用户口径移除。 -->
      <div v-if="turnStarts.length >= MIN_NAV_TURNS" class="turn-nav" @mouseleave="navHover = null">
        <div
          v-for="(c, i) in navCircles"
          :key="i"
          class="turn-dot"
          :class="{ active: currentCircle === i, disabled: c.disabled }"
          @click="c.disabled || scrollToTurn(c.turnIdx)"
          @mouseenter="c.disabled || showNavHover($event, c)"
        />
        <div v-if="navHover" class="turn-nav-pop" :style="navPopStyle">
          <div
            v-for="(t, i) in navHover.circle.turns"
            :key="i"
            class="turn-nav-item"
            :title="navHover.circle.msgs[i] ? (navHover.circle.msgs[i].content || '') : ''"
            @click="scrollToTurn(t)"
          >{{ navHover.circle.previews[i] }}</div>
        </div>
      </div>
      <div
        class="message-list"
        ref="listRef"
        :class="{ 'is-scroll-paused': !autoScroll }"
        @scroll="onScroll"
        @wheel="onWheel"
      >
        <!-- Top indicator: shown when near top -->
        <div v-if="isAtTop && messages.length > 0" class="top-indicator">
          <template v-if="loadingMore">
            <span class="load-more-spinner"></span> {{ $t('common.loading') }}
          </template>
          <template v-else-if="!hasMore">
            {{ $t('chat.reached_top') }}
          </template>
        </div>

        <div v-if="messages.length === 0 && !pending" class="empty-inside">{{ $t('chat.no_messages') }}</div>
        <!-- 窗口化渲染（仅 messages.length > VIRTUALIZE_THRESHOLD 时）：上下占位撑高、只渲染视口附近；
             :data-idx = 原始消息下标，供高度测量回填（见 measureItemHeights）。
             小会话（≤ 阈值）走 v-else 分支全量渲染：DOM 与行为不变（须紧邻下方 pending 注释/占位） -->
        <template v-if="virtual.enabled">
          <div v-if="virtual.topPad > 0" class="virtual-pad" :style="{ height: virtual.topPad + 'px' }"></div>
          <MessageItem
            v-for="it in windowItems"
            :key="it.msg.id"
            :message="it.msg"
            :session-id="sessionId"
            :show-header="it.origIdx === 0 || messages[it.origIdx - 1].role !== it.msg.role"
            :is-active="turnActive"
            :is-last-message="it.origIdx === messages.length - 1"
            :from-history="!!it.msg.fromHistory"
            :find-hit="findHitIds.has(it.msg.id)"
            :find-active="!!findActiveId && it.msg.id === findActiveId"
            :data-idx="it.origIdx"
            @clear-timeout="onClearTimeout"
          />
          <div v-if="virtual.bottomPad > 0" class="virtual-pad" :style="{ height: virtual.bottomPad + 'px' }"></div>
        </template>
        <MessageItem
          v-else
          v-for="(msg, i) in messages"
          :key="msg.id"
          :message="msg"
          :session-id="sessionId"
          :show-header="i === 0 || messages[i-1].role !== msg.role"
          :is-active="turnActive"
          :is-last-message="i === messages.length - 1"
          :from-history="!!msg.fromHistory"
          :find-hit="findHitIds.has(msg.id)"
          :find-active="!!findActiveId && msg.id === findActiveId"
          @clear-timeout="onClearTimeout"
        />
        <!-- 「加载中」占位（独立 pending 状态，不在 messages 内）→ 历史全量替换不影响 -->
        <MessageItem
          v-if="pending"
          :key="'pending'"
          :message="pendingMessage"
          :session-id="sessionId"
          :show-header="pendingShowHeader"
          :is-active="turnActive"
          :is-last-message="true"
          :from-history="false"
        />
        <!-- 底部操作区已移至 ChatPanel 输入区上方 -->
      </div>
    </div>
  </template>
</template>

<script setup>
import { ref, computed, onMounted, onUpdated, nextTick, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import MessageItem from './MessageItem.vue'
import mq from '@ckfw/utils/mq.js'
import { resolvePublishError } from '../../utils/publishError'
import { findRetryableToolPair, detectNotifyTurn, isNotifyTurn, isNotifyMessage, isUnfinishedTurn } from '../../utils/chatRetry'
import { EventNames } from '../../events/event-names'
import { createSessionMessages } from '../../utils/sessionMessages'
import { createTurnInterruptState, markInterruptedLocally, convergeOnComplete, resetTurnInterruptState } from '../../utils/turnInterrupt'
import { sessionDialogOf } from '../../api/session'
import {
  publishLLMContinue,
  publishInboxAdd, listInbox, discardInbox, promoteInbox, revertInbox,
  getResumeStatus, publishResume,
} from '../../api/chat'
import { sendQueue } from '../../composables/useSendQueue'
import { useTaskView } from '../../composables/useTaskView'
import {
  VIRTUALIZE_THRESHOLD, OVERSCAN, EST_ITEM_HEIGHT,
  buildOffsets, computeRange,
} from '../../utils/virtualWindow'

const props = defineProps({
  sessionId: { type: String, default: null },
  // 一树一库：会话所属对话 id（可选）。子会话 viewer（任务详情）必须由父组件给
  // **主会话的 dialog_id**——`data-session-list` 只列主会话，缺它会读不到历史。
  dialogId: { type: String, default: '' },
  // 一树一库：所属**主会话** id（viewer 用）。父组件只需给主会话 id，dialog_id 在
  // 加载时经 `sessionDialogOf` 现取（备忘可能晚于 vue 渲染填充，避免拿到过期空值）。
  topSessionId: { type: String, default: '' },
  // 项目作用域（一个窗口多个 workdir）：数据/LLM 请求显式带 work_dir/data_dir。
  workDir: { type: String, default: '' },
  dataDir: { type: String, default: '' },
  // 只读查看模式（子会话详情面板）：挂载即常驻订阅流事件，按 session_id 过滤。
  // 主聊天（ChatPanel）不传此标志，仅在发消息后订阅流事件。
  viewer: { type: Boolean, default: false },
  // turn 导航方向（CHAT-013-S06 / [42 §2 (154)]）：**代码可配**（组件参数），**无用户配置项**。
  // 由父组件显式传入：主 chat（ChatPanel）与纯对话窗口 = right（默认）；子会话（SessionChat）= bottom。
  direction: {
    type: String,
    default: 'right',
    validator: (v) => ['top', 'bottom', 'left', 'right'].includes(v),
  },
  // 会话内查找（CHAT-028）：命中关键字 + 当前命中消息 id。
  // 命中消息加高亮描边（关键字不在 markdown/代码块里二次包裹，避免破坏既有渲染）。
  findText: { type: String, default: '' },
  findActiveId: { type: String, default: '' },
  /**
   * 是否当前可见实例（多 ChatPanel LRU，v10）：只有可见实例声明
   * `data-session-active-set`（后端据此判断「当前活动会话」，用于取消自动续写）。
   */
  active: { type: Boolean, default: true },
  /** 是否跟随全局 `session-changed`（页签绑定面板传 false；只认自己的 props.sessionId） */
  followSelection: { type: Boolean, default: true },
})

// 主会话 cancel（§〇.7）：全部级联，无弹框
const { confirmTurnCancel } = useTaskView()
const { t } = useI18n() // retryText 的"继续"文案（autoContinue 自动续写用）

// ── Internal message state ──
const {
  messages, turns, turnActive,
  hasMore, loadingMore, loadingMessages,
  pending, pendingStatus,
  handleReceive, handleDone, handleError,
  loadMessages, loadMoreMessages, teardown: resetMessages,
  showPending, setPendingStatus, hidePending,
} = createSessionMessages()

// 「加载中」占位行（独立 pending 状态 → **不进 messages**：loadMessages 整体替换历史
// 不会把它冲掉，取消按钮/加载态在历史回填后仍正常）。复用 MessageItem 渲染，
// 保留 `.message-item.pending` / `.pending-bubble` 既有结构（DOM 契约不变）。
const pendingMessage = computed(() => ({
  id: 'pending',
  role: 'assistant',
  type: 'pending',
  pending: true,
  pendingStatus: pendingStatus.value,
  createdAt: new Date().toISOString(),
}))
// 占位行是否显示说话人（与 messages 内联渲染同口径：首条或上一条非 assistant）
const pendingShowHeader = computed(() => {
  const arr = messages.value
  return arr.length === 0 || arr[arr.length - 1].role !== 'assistant'
})

// ── 会话内查找（CHAT-028）：命中消息集合（本地按关键字子串匹配正文）──
// 命中集合只用于**气泡高亮描边**；滚动/翻页由 revealMessage 负责（见下）。
// 无关键字 → 空集合（不参与渲染）；有关键字时随 messages 变化重算（流式期亦保持最新）。
const findHitIds = computed(() => {
  const kw = (props.findText || '').trim().toLowerCase()
  const ids = new Set()
  if (!kw) return ids
  for (const m of messages.value) {
    const c = m.content
    if (typeof c === 'string' && c.toLowerCase().includes(kw)) ids.add(m.id)
  }
  return ids
})

// ── Scroll state ──
const listRef = ref(null)
const autoScroll = ref(true)
const isAtTop = ref(true)
// 继续按钮：最后 turn 未完成（失败/取消/中断/重试耗尽）时显示，仅主 chat
const showContinue = ref(false)
// 轮次终态（取消 / 断链中断 / 截断）：仅用于 UI 文案区分，不参与「继续」显隐判定
const turnOutcome = ref('')
// 空回复提示（S21）：llm-complete status=completed 但本 turn 无任何 assistant 输出
const emptyReplyHint = ref(false)
// 本 turn 是否已产生任何 assistant 输出（文本/推理/工具调用/工具结果）：
// completed 且无输出 = 空回复 → 实时提示"继续"（重发原用户消息）
let turnHadOutput = false
// 本 turn 是否为后端通知轮次（事件 notify / 消息形态 user-notify）：通知轮次
// 空回复不提示"继续"，也不提供工具重试（避免把通知误当用户提问重复发送）。
// ref：lastInterruptedPair 的计算依赖它（turn-start 置位 → 重试按钮即时收起）。
const notifyTurn = ref(false)
// 最后一条可工具重试的 tool_pair（仅 interrupted；cancelled 走轮次级「继续」）：
// 底部"重试"按钮的目标（重跑该工具）。通知轮整体不提供重试。
const lastInterruptedPair = computed(() => findRetryableToolPair(messages.value, notifyTurn.value))

// ── 恢复（resume ≠ continue，2026-12-01）──
// 仅异常中断（断网/强制退出/abort）且有被中断工具的主会话提供「恢复」；用户主动取消不可恢复
// （纯推理中断走「继续」）。判定由服务端权威给出（llm-resume-status），前端只展示与触发。
const resumeAvailable = ref(false)   // 横幅可见（可点击）
const resumeState = ref('idle')      // idle | running（预演/续跑中）
const resumeTurnId = ref('')
const resumeReason = ref('')
const resumeProcessed = ref(0)
const resumeTotal = ref(0)
const resumePhase = ref('')      // started | tools | llm | error（进度文案用）
let resumeStatusSeq = 0
let unsubResumeProgress = null

// ── 虚拟滚动 / 窗口化渲染（2026-10-11）──
// 仅 messages.length > VIRTUALIZE_THRESHOLD 时启用（纯逻辑见 utils/virtualWindow.js）：
// 只渲染视口附近窗口 + 上下占位撑高；小会话完全沿用原全量渲染（enabled=false，DOM 不变）。
// 不引入 watch/watchEffect：滚动/视口/高度变化均由 onScroll / onUpdated / ResizeObserver 回调直接赋值。
const itemHeights = ref(new Map())   // msg.id → 实测高度（px）；缺失条目 → EST_ITEM_HEIGHT 估算
const scrollTopVal = ref(0)   // .message-list 当前 scrollTop（onScroll / 程序化滚动同步）
const viewportH = ref(0)      // .message-list 视口高度（挂载 + ResizeObserver）

// 高度缓存以 **msg.id** 为键（非原始下标）：loadMoreMessages 前插更早消息会使下标整体右移，
// 「下标键」会错位；id 键不受位置变化影响，前插/重排后窗口与占位始终对齐。
//
// offsets 前缀和 = 独立 computed（**纯函数**，不写任何外部缓存）：
//   - 依赖 messages / itemHeights / heightsVersion → Vue 自动缓存；同版本内多处调用
//     （virtual / updateCurrentCircle / scrollToTurn）只算一次，滚动（scrollTop）不触发重建；
//   - 未达窗口化阈值（小会话全量渲染，不需要前缀和）→ 直接返回空数组，省去 O(N) 构建。
const heightsVersion = ref(0)
const virtualOffsets = computed(() => {
  // 读取 heightsVersion 建立响应式依赖：测量写回自增 → 本缓存失效重建。
  // eslint-disable-next-line no-unused-expressions
  heightsVersion.value
  const msgs = messages.value
  if (msgs.length <= VIRTUALIZE_THRESHOLD) return []
  return buildOffsets(msgs.map(m => itemHeights.value.get(m.id)), EST_ITEM_HEIGHT)
})

const virtual = computed(() => {
  const total = messages.value.length
  const offsets = virtualOffsets.value
  const vp = viewportH.value
  // 贴底（autoScroll）时按「内容底部」计算窗口 → 流式新增消息始终在窗口内（否则末尾不渲染 → 贴不到底）
  const st = autoScroll.value ? Math.max(0, (offsets[total] || 0) - vp) : scrollTopVal.value
  return computeRange({
    total, scrollTop: st, viewport: vp, offsets,
    threshold: VIRTUALIZE_THRESHOLD, overscan: OVERSCAN,
  })
})

// 窗口内消息（携带原始下标）：show-header / is-last-message 用 origIdx 计算，不用窗口内相对下标
const windowItems = computed(() => {
  const v = virtual.value
  if (!v.enabled) return []
  const out = []
  for (let i = v.start; i < v.end; i++) out.push({ msg: messages.value[i], origIdx: i })
  return out
})

// 渲染后测量：把当前渲染出的 .message-item 实际高度回填到其 **msg.id** 键（见 itemHeights 说明）。
// 高度不变时不写（Vue 对同值不触发）→ 避免「测量 → 重渲染」死循环。
function measureItemHeights() {
  if (!virtual.value.enabled) return
  const el = listRef.value
  if (!el) return
  const nodes = el.querySelectorAll('.message-item[data-idx]')
  const map = itemHeights.value
  for (const node of nodes) {
    const idx = Number(node.getAttribute('data-idx'))
    if (!Number.isInteger(idx) || idx < 0) continue
    const msg = messages.value[idx]
    if (!msg || !msg.id) continue
    const h = node.offsetHeight
    if (map.get(msg.id) !== h) { map.set(msg.id, h); heightsVersion.value++ }
  }
}

// 测量节流（P3）：onUpdated 每次更新都全量测量 = 强制同步布局（流式期高频 DOM 读写）。
// 并入 rAF 闸：每帧最多测一次，非窗口化/无高度变化时自然不发生写入 → 不触发重渲染。
let measureRafId = null
function scheduleMeasureItemHeights() {
  if (measureRafId != null) return
  measureRafId = requestAnimationFrame(() => {
    measureRafId = null
    measureItemHeights()
  })
}

// 高度缓存淘汰：整体重载（loadMessages 全量替换 messages）后，清理不在当前消息 id 集合内的旧条目。
// itemHeights 以 msg.id 为键、无自然淘汰 → 同会话重载换一批消息时旧 id 会成为孤儿条目（仅内存增长）。
// 仅在确有删除时自增 heightsVersion（触发 virtualOffsets 重建），避免无谓重算/重渲染。
function pruneItemHeights() {
  const map = itemHeights.value
  if (map.size === 0) return
  const live = new Set()
  for (const m of messages.value) if (m && m.id) live.add(m.id)
  let removed = false
  for (const id of map.keys()) {
    if (!live.has(id)) { map.delete(id); removed = true }
  }
  if (removed) heightsVersion.value++
}

// ── turn 导航（圆圈，FP CHAT-013「turn 导航」）──
// 轮次开始 = 用户消息（排除通知）；最多 10 圈，>10 时每圈覆盖 2 轮。
// （「加载中」占位已移出 messages，不再是 messages 里的待排除项。）
const MAX_NAV_CIRCLES = 10
// turn 导航显示阈值（P1-7）：导航列/行为**固定占宽/占高**（竖向 22px 全高、横向 22px 全宽，
// 且带一条分隔边框）。轮次 < 3 时该固定占位换不来可感知收益（1–2 轮内容通常一屏内可见），
// 反而白占 22px + 一条分线 → 隐藏（不占宽、不画 border）。≥ 3 轮才值得导航。
const MIN_NAV_TURNS = 3
const currentCircle = ref(-1)
const navHover = ref(null) // { top, left, circle }
// 导航列/行方向（组件参数）：left/right = 竖向一列；top/bottom = 横向一行。
const isSideways = computed(() => props.direction === 'left' || props.direction === 'right')
// 弹层锚点：竖向列用 top（与该圈垂直对齐）；横向行用 left（与该圈水平对齐）。
// 弹出方向（向左/向右/向上/向下）由 CSS 按 direction 决定，见 <style> 的 .message-body.dir-* 段。
const navPopStyle = computed(() => {
  const h = navHover.value
  if (!h) return null
  return isSideways.value ? { top: h.top + 'px' } : { left: h.left + 'px' }
})

const turnStarts = computed(() => {
  const out = []
  for (let i = 0; i < messages.value.length; i++) {
    const m = messages.value[i]
    if (m.role === 'user' && m.type !== 'user-notify') {
      out.push({ index: i, msg: m })
    }
  }
  return out
})

function previewTurnText(m) {
  const s = (m.content || '').replace(/\s+/g, ' ').trim()
  return s.length > 20 ? s.slice(0, 20) + '...' : s
}

// 圈映射：turn ≤10 → 1 圈/turn；>10 → 固定 10 圈，每圈 2 轮（末圈可能 1 轮）；
// 覆盖的轮次全部不存在 → 置灰禁用（点击无响应、悬停不弹）。
const navCircles = computed(() => {
  const N = turnStarts.value.length
  const circles = []
  if (N === 0) return circles
  const push = (turnIdxs) => {
    const valid = turnIdxs.filter(t => t < N)
    if (valid.length === 0) {
      circles.push({ turnIdx: -1, turns: [], msgs: [], previews: [], disabled: true })
      return
    }
    circles.push({
      turnIdx: valid[0],
      turns: valid,
      msgs: valid.map(t => turnStarts.value[t].msg),
      previews: valid.map(t => previewTurnText(turnStarts.value[t].msg)),
      disabled: false,
    })
  }
  if (N <= MAX_NAV_CIRCLES) {
    for (let i = 0; i < N; i++) push([i])
  } else {
    for (let c = 0; c < MAX_NAV_CIRCLES; c++) push([c * 2, c * 2 + 1])
  }
  return circles
})

// 当前圈：滚动时根据 turn 位置（该轮首条消息元素顶 vs 滚动顶），当前圈高亮。
// .message-item 节点缓存（O(N) 缓解）：条数不变时复用上次查询结果，避免每次
// querySelectorAll 遍历整棵子树；条数变化或首节点已脱离 DOM（整列替换/切会话）时重查。
let cachedItemNodes = null
let cachedItemCount = -1
function messageItemNodes(el) {
  const count = messages.value.length
  if (cachedItemNodes && cachedItemCount === count && cachedItemNodes.length > 0 &&
      cachedItemNodes[0].parentElement === el && cachedItemNodes[0].isConnected) {
    return cachedItemNodes
  }
  cachedItemNodes = el.querySelectorAll('.message-item')
  cachedItemCount = count
  return cachedItemNodes
}
function updateCurrentCircle() {
  const el = listRef.value
  const starts = turnStarts.value
  if (!el || starts.length === 0) {
    currentCircle.value = -1
    return
  }
  let cur = -1
  if (virtual.value.enabled) {
    // 窗口化：DOM 下标 ≠ 消息下标 → 用实测高度前缀和估算各 turn 起始消息的 offsetTop 与 scrollTop 比较
    const offsets = virtualOffsets.value
    for (let i = 0; i < starts.length; i++) {
      const top = offsets[starts[i].index]
      if (top !== undefined && top <= el.scrollTop + 4) cur = i
      else break
    }
  } else {
    const items = messageItemNodes(el)
    for (let i = 0; i < starts.length; i++) {
      const node = items[starts[i].index]
      if (!node) continue
      if (node.offsetTop <= el.scrollTop + 4) cur = i
      else break
    }
  }
  if (cur === -1) cur = 0
  const circles = navCircles.value
  let circle = -1
  for (let i = 0; i < circles.length; i++) {
    if (!circles[i].disabled && circles[i].turns.includes(cur)) {
      circle = i
      break
    }
  }
  currentCircle.value = circle
}

// E-28：圆圈高亮更新节流（**按 turn 数**判断：新增 turn 即时刷新，其余走 100ms 时间闸）。
// 流式回复每 chunk 触发组件更新（onUpdated）→ 全量查询/测量 DOM 开销大；
// turn 数不变（仅流式增量改写末尾内容）→ 命中时间闸直接返回；
// turn 数变化（新增 turn / 切换会话）→ 立即刷新；滚动路径 onScroll 仍实时更新（不受此闸影响）。
const CIRCLE_UPDATE_THROTTLE_MS = 100
let lastCircleUpdateAt = 0
let lastCircleTurnCount = -1
function updateCurrentCircleThrottled() {
  const count = turnStarts.value.length
  const now = Date.now()
  if (count === lastCircleTurnCount && now - lastCircleUpdateAt < CIRCLE_UPDATE_THROTTLE_MS) return
  lastCircleTurnCount = count
  lastCircleUpdateAt = now
  updateCurrentCircle()
}

// 点击圈：滚动到该圈所代表 turn 的开始处。
function scrollToTurn(turnIdx) {
  const el = listRef.value
  const starts = turnStarts.value
  if (!el || !starts[turnIdx]) return
  const origIdx = starts[turnIdx].index
  if (virtual.value.enabled) {
    // 窗口化：目标可能未渲染 → 先滚到估算 offset（触发重算窗口），nextTick 后再用真实 offsetTop 精修
    const offsets = virtualOffsets.value
    const est = offsets[origIdx] || 0
    el.scrollTop = Math.max(0, est - 8)
    scrollTopVal.value = el.scrollTop
    nextTick(() => {
      const node = listRef.value?.querySelector('.message-item[data-idx="' + origIdx + '"]')
      if (node && listRef.value) listRef.value.scrollTop = Math.max(0, node.offsetTop - 8)
    })
    return
  }
  const items = messageItemNodes(el)
  const node = items[origIdx]
  if (node) el.scrollTop = Math.max(0, node.offsetTop - 8)
}

// 悬停圈：记录圈位置（offsetTop/offsetLeft 均相对 .turn-nav 定位锚点）+ 内容。
// 竖向列锚 top、横向行锚 left（见 navPopStyle），故两者都记录。
function showNavHover(e, circle) {
  navHover.value = { top: e.currentTarget.offsetTop, left: e.currentTarget.offsetLeft, circle }
}
const SCROLL_THRESHOLD = 20
const LOAD_MORE_THRESHOLD = 150  // px from top to trigger loadMore
let toppedOut = false  // true = already triggered loadMore at top, reset on scroll-down

// ── Turn / loading state ──
const isLoading = ref(false)
const currentTurnId = ref(null)
// 最近一轮 turn id：同轮次继续（continue）复用它，不新开轮次。
// 实时 turn 由 doSend 记录；重启/切换后回退已加载 turns 列表末项（见 continueTurnId）。
const lastTurnId = ref(null)
// 最近一次发送的参数（同轮次继续时沿用，保证场景 system_prompt / 模型选择不丢）。
let lastSendParams = { llm: '', think: 'on', effort: 'high', scenarioId: '' }
// INBOX 起轮等待（Q6：空闲发送也先落 inbox）：服务端在无运行轮时由 consumeNextTurn
// 起新一轮并广播 `turn-start`（客户端 type）。收到前用 10s 看门狗兜底（未起轮 → 保持队列）。
let awaitingInboxTurn = false
let inboxStartTimer = null
function clearInboxStartTimer() {
  if (inboxStartTimer) { clearTimeout(inboxStartTimer); inboxStartTimer = null }
}
const turnUnsubs = []
// 常驻流订阅（onMounted 注册，组件销毁清理）：脚本注入 llm-start 不经 doSend，
// 流事件（llm-receive/llm-complete）仍按 session+turn 过滤渲染。
const persistentUnsubs = []

// 当前 LLM（待发送队列按 LLM 分桶；ChatPanel initSession/selectLLM 时经 chat-select-llm 广播）
const currentLlm = ref('')
// 本 turn 是否以"取消/出错"结束（§3.5.3）：executorDone 后弹框询问待发消息发送/清除
const lastTurnCanceled = ref(false)
// 本 turn 是否用户主动取消（取消 ≠ 断链/中断：取消不自动续写，断链才自动续写）
let userCanceled = false
// 停止按钮乐观置态：点击即本地收尾（收起加载态），后端 llm-complete 到达后幂等收敛。
// 纯状态机见 utils/turnInterrupt.js；ref 供 UI 可选显示「已停止」。
const turnInterruptState = createTurnInterruptState()
const interruptedLocally = ref(false)
// 本 turn 的 LLM 错误是否可自动重试（分类来源：llm-complete.retryable 优先，S21；
// 缺省回退旧 llm-error.retryable）。false 如 API Key 401 → 只手动重试；每轮发送时复位 true
let lastTurnRetryable = true

// ── Track turnActive transitions for auto-scroll ──
const prevTurnActive = ref(false)

// ── Auto-scroll on content updates ──
onUpdated(() => {
  // 多实例 LRU：同步可见性 / 会话绑定（不引入 watch，按 §4.2 项目约定）
  syncActiveProp()
  syncSessionProp()
  const ta = turnActive.value
  // When turn becomes active, re-enable auto-scroll
  if (ta && !prevTurnActive.value) {
    autoScroll.value = true
  }
  prevTurnActive.value = ta
  // 窗口化：渲染后回填实测高度（驱动 virtual/windowItems 重算；高度不变时不写 → 不死循环）。
  // 经 rAF 闸节流（流式期 onUpdated 高频触发，避免每次同步布局测量）。
  scheduleMeasureItemHeights()
  updateCurrentCircleThrottled()
  // 卡片渲染后补挂早到的阈值提示（mcp-tools-timeout 是 fire-and-forget，可能先于卡片到达）
  flushPendingTimeouts()

  if (!autoScroll.value) return
  if (!ta) {
    // Turn just ended: double nextTick for render
    nextTick(async () => {
      await nextTick()
      scrollToBottom()
    })
  } else {
    nextTick(() => scrollToBottom())
  }
})

function scrollToBottom() {
  if (listRef.value) {
    listRef.value.scrollTop = listRef.value.scrollHeight
    scrollTopVal.value = listRef.value.scrollTop
    if (viewportH.value !== listRef.value.clientHeight) viewportH.value = listRef.value.clientHeight
  }
}

// 窗口化滚动度量同步（rAF 节流）：scrollTop/viewportH 变化触发 virtual 窗口重算；
// 每个 scroll 事件都同步写入会高频重算/重渲染 → 每帧最多同步一次（其余滚动逻辑不受影响）。
let scrollRafId = null
function syncScrollMetrics() {
  if (scrollRafId != null) return
  scrollRafId = requestAnimationFrame(() => {
    scrollRafId = null
    const el = listRef.value
    if (!el) return
    scrollTopVal.value = el.scrollTop
    if (viewportH.value !== el.clientHeight) viewportH.value = el.clientHeight
  })
}

function onScroll() {
  const el = listRef.value
  if (!el) return
  syncScrollMetrics() // 窗口化：滚动位置驱动窗口重算（rAF 节流，见下）
  isAtTop.value = el.scrollTop <= 1
  const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < SCROLL_THRESHOLD
  autoScroll.value = atBottom // 贴底 = 自动跟随；离底 = 暂停（`.message-list.is-scroll-paused`）
  updateCurrentCircle()

  // Load more: trigger when near top, but only once per scroll-up cycle.
  if (el.scrollTop <= LOAD_MORE_THRESHOLD) {
    tryLoadMore(el)
  } else {
    toppedOut = false // 离开顶部区域后复位，允许下次滚到顶再次加载
  }
}

// wheel 兜底：scrollTop 已到 0 时继续向上滚动浏览器不再派发 scroll 事件，
// 直接捕获 wheel 触发加载，否则滚顶一次后就再也加载不到更早的消息。
function onWheel(e) {
  if (e.deltaY >= 0) return
  const el = listRef.value
  if (!el || el.scrollTop > LOAD_MORE_THRESHOLD) return
  tryLoadMore(el)
}

function tryLoadMore(el) {
  if (!el) el = listRef.value
  if (!el) return
  // 初始加载进行中不触发 loadMore（否则 hasMore 临时为 true + beforeTurnId 为空，
  // 会重复抓取最新批次前置导致消息重复显示）
  if (loadingMessages.value) return
  if (!toppedOut && hasMore.value && !loadingMore.value) {
    toppedOut = true
    const prevHeight = el.scrollHeight
    loadMoreMessages().then(() => {
      nextTick(() => {
        nextTick(() => {
          if (listRef.value) {
            listRef.value.scrollTop = listRef.value.scrollHeight - prevHeight
          }
        })
      })
    })
  }
}

function scrollTop() {
  listRef.value?.scrollTo({ top: 0, behavior: 'smooth' })
}

function scrollBottom() {
  listRef.value?.scrollTo({ top: listRef.value.scrollHeight, behavior: 'smooth' })
}

// ── 会话内查找定位（CHAT-028）：滚动到指定消息 / 必要时向上翻页 ──
function messageIndexById(id) {
  if (!id) return -1
  return messages.value.findIndex((m) => m.id === id)
}

/** 取已渲染的消息节点（MessageItem 根节点带 `data-id`）。 */
function findMessageNode(id) {
  const el = listRef.value
  if (!el) return null
  const nodes = el.querySelectorAll('.message-item[data-id]')
  for (const n of nodes) {
    if (n.getAttribute('data-id') === id) return n
  }
  return null
}

/**
 * 滚动到指定消息（消息须已在 messages 中；未渲染时按窗口化估算 offset 再精修）。
 * 手动定位 = 停止贴底自动跟随，避免后续 onUpdated 立刻拉回底部。
 */
async function scrollToMessage(messageId) {
  const idx = messageIndexById(messageId)
  if (idx < 0) return false
  const el = listRef.value
  if (!el) return false
  autoScroll.value = false
  if (virtual.value.enabled) {
    const est = virtualOffsets.value[idx] || 0
    el.scrollTop = Math.max(0, est - 40)
    scrollTopVal.value = el.scrollTop
    await nextTick()
    const node = findMessageNode(messageId)
    if (node) el.scrollTop = Math.max(0, node.offsetTop - 40)
  } else {
    await nextTick()
    const node = findMessageNode(messageId)
    if (node) el.scrollTop = Math.max(0, node.offsetTop - 40)
  }
  scrollTopVal.value = el.scrollTop
  if (viewportH.value !== el.clientHeight) viewportH.value = el.clientHeight
  return true
}

/** 等待在途 loadMore 收口（loadMoreMessages 自带 loadingMore 守卫，不能并发重入）。 */
async function waitLoadMoreIdle(timeoutMs = 4000) {
  const start = Date.now()
  while (loadingMore.value && Date.now() - start < timeoutMs) {
    await new Promise((r) => setTimeout(r, 50))
  }
}

/**
 * 定位命中消息：已在内存则直接滚动；否则向上加载历史（最多 maxPages 页）。
 * @returns {Promise<{found:boolean, pages:number}>}
 */
async function revealMessage(messageId, maxPages = 5) {
  if (!messageId) return { found: false, pages: 0 }
  if (messageIndexById(messageId) >= 0) {
    await scrollToMessage(messageId)
    return { found: true, pages: 0 }
  }
  let pages = 0
  for (let i = 0; i < maxPages; i++) {
    await waitLoadMoreIdle()
    if (!hasMore.value || loadingMessages.value) break
    const before = messages.value.length
    await loadMoreMessages()
    if (messages.value.length === before) break // 守卫挡下 / 本批无新增 → 停止（有界兜底）
    pages++
    await nextTick()
    if (messageIndexById(messageId) >= 0) {
      await scrollToMessage(messageId)
      return { found: true, pages }
    }
  }
  return { found: false, pages }
}

// 当前会话 id（声明**前移**到所有使用点之前，消除「引用后置 const」的 TDZ 隐患）。
// Tracks the last session id this component has processed to avoid duplicate
// reloads when ChatPanel (the prop source) updates before we receive the event.
const activeSessionId = ref(null)

/* ── 活动会话声明（多实例 LRU，v10）────────────────────────────
 * 同一窗口可能同时挂载最多 3 个 ChatPanel（只有 1 个可见）。后端只认「当前活动会话」，
 * 若每个实例挂载/切换都声明，隐藏实例会把活动会话抢走 → 自动续写取消判定错乱。
 * 规则：只有 props.active !== false 的实例声明；切到隐藏时只放弃声明（不发空，避免
 * 与新可见实例的声明竞态）；卸载时若仍持有声明才发空。
 */
let activeClaimed = false
let lastActiveProp = props.active !== false
let lastSessionProp = props.sessionId || ''

function emitActiveSet(sid) {
  // 只读 viewer（会话详情 / 预览区聊天记录）不代表「当前活动会话」，不得抢声明
  if (props.active === false || props.viewer) return
  mq.emit(EventNames.dataSessionActiveSet, { session_id: sid || '', work_dir: props.workDir })
  activeClaimed = true
}

/** 可见性变化（v-show 切换）：新可见 → 声明；转隐藏 → 放弃声明（不发空） */
function syncActiveProp() {
  const isActive = props.active !== false
  if (isActive === lastActiveProp) return
  lastActiveProp = isActive
  if (isActive) emitActiveSet(activeSessionId.value || props.sessionId || '')
  else activeClaimed = false
}

/** props.sessionId 变化（草稿页签首条消息绑定 / 绑定面板换会话）→ 与全局事件同一条收敛路径 */
function syncSessionProp() {
  const sid = props.sessionId || ''
  if (sid === lastSessionProp) return
  lastSessionProp = sid
  if ((activeSessionId.value || '') !== sid) onSessionChanged({ session_id: sid })
}

// 滚动事件按会话隔离：主 LLM（ChatPanel）与子 LLM（SessionChat viewer）是
// 独立的 MessageList 实例，全局 msg-scroll-top/bottom 事件必须只作用于
// 发起点击的那个聊天；按钮通过 v-mq 携带本会话 session_id，这里做过滤，
// 否则点击一个聊天所有实例会同时滚动。
function isForThisSession(d) {
  const sid = activeSessionId.value || props.sessionId
  if (!sid || !d) return true
  return d.session_id === sid
}

// ── 继续按钮：turn 未完成判定 + 双开返回恢复订阅 ──

// 未写完的轮次（权威信号）：finish_reason length / insufficient_system_resource，
// 或 status/finish_reason = cancelled / interrupted（用户取消、断链、abort）。
// cancelled 走轮次级「继续」（任务层不可逆，不能做 tool-retry），见 utils/chatRetry.js。
// 启发式判定"最后 turn 未完成"：
//  1) 权威信号：最后 turn 未完成（isUnfinishedTurn；由后端 turn 终结时落库，重启后仍可靠）
//  2) 兜底：末尾非通知消息不是"带内容的 assistant 回复"（失败/手动取消/中断）
function lastTurnIncomplete(msgs) {
  const turnsArr = turns.value
  const lastTurn = turnsArr.length ? turnsArr[turnsArr.length - 1] : null
  if (isUnfinishedTurn(lastTurn)) {
    return true
  }
  let last = null
  for (let i = msgs.length - 1; i >= 0; i--) {
    if (msgs[i].type === 'user-notify') continue
    last = msgs[i]
    break
  }
  if (!last) return false
  return !(last.role === 'assistant' && last.content)
}

// 加载/切换会话后评估"继续"按钮。
// busy 状态本地维护（20-gui）：发 llm-start 置 busy（doSend 置 isLoading）、
// 收 llm-complete 置 idle（cleanupAndFinish）；GetLLMStatus 调用已移除，双开恢复
// 由 llm-complete 事件驱动（流事件按 session 过滤，后端会话后台继续跑）。
function assessContinueState() {
  const sid = activeSessionId.value || props.sessionId
  if (props.viewer || !sid || isLoading.value) {
    // isLoading 时（如队列续发刚启动）不评估，避免误显"继续"
    showContinue.value = false
    return
  }
  // 通知轮（后端自动发起）：不提供"继续"（历史恢复时由消息形态补判）
  notifyTurn.value = notifyTurn.value || isNotifyTurn(messages.value)
  if (notifyTurn.value) {
    showContinue.value = false
    return
  }
  showContinue.value = lastTurnIncomplete(messages.value)
}

// 恢复状态查询（仅主会话、非加载中）：服务端在查询时顺带定向修复崩溃遗留的 running 轮次。
// 会话切换/历史加载后必查一次（重启后 running → interrupted 的就地修复）；轮次终态为
// interrupted 时再查（恢复失败/再次中断 → 横幅恢复显示）。其余终态不查（省一次库读）。
function resetResumeState() {
  resumeAvailable.value = false
  resumeState.value = 'idle'
  resumeTurnId.value = ''
  resumeReason.value = ''
  resumeProcessed.value = 0
  resumeTotal.value = 0
  resumePhase.value = ''
}

async function refreshResumeStatus() {
  if (props.viewer) return
  const sid = activeSessionId.value || props.sessionId
  if (!sid || isLoading.value || resumeState.value === 'running') return
  const seq = ++resumeStatusSeq
  let r = null
  try {
    r = await getResumeStatus(sid, resolveDialogId() || sessionDialogOf(sid), props.workDir, props.dataDir)
  } catch (e) {
    r = null
  }
  if (seq !== resumeStatusSeq) return
  if (!r || (r.ok === false)) {
    resumeAvailable.value = false
    return
  }
  resumeReason.value = r.reason || ''
  resumeTurnId.value = r.turn || ''
  resumeAvailable.value = !!r.resumable
}

// 「恢复」点击：受理后服务端异步预演（进度经 session-resume-progress）+ 同 turn 续跑；
// 本地进入 busy（可取消），终态仍由 llm-complete 收口。
async function resumeSession() {
  if (resumeState.value === 'running' || isLoading.value) return
  const sid = activeSessionId.value || props.sessionId
  if (!sid) return
  resumeAvailable.value = false
  resumeState.value = 'running'
  resumeProcessed.value = 0
  resumeTotal.value = 0
  resumePhase.value = 'started'
  currentTurnId.value = resumeTurnId.value || null
  isLoading.value = true
  lastTurnCanceled.value = false
  userCanceled = false
  turnOutcome.value = ''
  resetTurnInterruptState(turnInterruptState)
  interruptedLocally.value = false
  showContinue.value = false
  emptyReplyHint.value = false
  showPending('processing')
  let r = null
  try {
    r = await publishResume(sid, resumeTurnId.value, resolveDialogId() || sessionDialogOf(sid), props.workDir, props.dataDir)
  } catch (e) {
    r = null
  }
  if (!r || r.accepted === false) {
    // 未受理（不可恢复 / 忙 / 后端不可达）：收起 busy + 提示；横幅状态以服务端为准重查。
    resumeState.value = 'idle'
    isLoading.value = false
    hidePending()
    handleError({ message: (r && r.error) || 'resume rejected' })
    refreshResumeStatus()
    return
  }
  if (r.turn) {
    resumeTurnId.value = r.turn
    currentTurnId.value = r.turn
  }
}

// 恢复进度：预演逐项完成（processed/total）；error 阶段 → 交 llm-complete 收口。
function onResumeProgress(d) {
  if (props.viewer || !d) return
  const sid = activeSessionId.value || props.sessionId
  if (sid && d.session && d.session !== sid) return
  if (resumeState.value !== 'running') return
  if (d.resume_phase) resumePhase.value = d.resume_phase
  if (typeof d.processed === 'number') resumeProcessed.value = d.processed
  if (typeof d.total === 'number') resumeTotal.value = d.total
  // 预演失败/取消：交 llm-complete 收口（清 busy）；非取消原因给出可见错误（不静默）。
  if (d.resume_phase === 'error') {
    resumeState.value = 'idle'
    if (d.error && d.error !== 'cancelled') handleError({ message: d.error })
  }
}

// 同轮次继续的目标 turn id：优先内存记录的最近一轮（实时 turn，doSend 写入），
// 回退已加载 turns 列表末项（重启恢复后由 DB 历史带回）。为空 = 由后端按 session 解析。
function continueTurnId() {
  if (lastTurnId.value) return lastTurnId.value
  const arr = turns.value
  return arr.length ? (arr[arr.length - 1].turn_id || '') : ''
}

// 点击"继续/重试"：同轮次继续（不新开 turn）。
function sendContinue() {
  if (isLoading.value || !props.sessionId) return
  showContinue.value = false
  emptyReplyHint.value = false
  sendSameTurnContinue()
}

// llm-start 受理校验（E-20）：mq.emit 恒 resolve（网络失败/超时回 null），后端未受理
// （backend 缺失 / ok=false / errors 非空）时不会有 llm-complete 终态 → isLoading/pending
// 永不收起（死锁）。await ack 后调用：失败返回错误串（交 handleError 出错误气泡），
// 成功返回空串。纯前端检查，不改发送 payload。
function ackRejectedReason(ack) {
  const backend = ack && ack.backend
  if (!backend) return 'llm-start: backend unreachable'
  if (backend.ok === false) return resolvePublishError(backend) || (backend.errors && backend.errors[0]) || 'llm-start rejected'
  if (Array.isArray(backend.errors) && backend.errors.length > 0) return resolvePublishError(backend) || backend.errors[0]
  return ''
}

// 同轮次继续出口（手动按钮 + 空回复提示 + 断链自动续写共用）：
// 复用最近一轮 turn id 发 llm-start{continue:true}，注入的 user 消息由 server 标
// Kind=continue（非新轮边界，同一轮次）；发送文本按 retryText()：已收到部分输出 → "继续"
// （续写），首字前失败 → 重发原用户消息。UI 行为（气泡/loading）与普通发送一致
// （同轮次继续无 turn-start 广播，气泡同样以「落库回执」为渲染时点，见 doSend）。
async function sendSameTurnContinue() {
  const text = retryText()
  turnHadOutput = false
  notifyTurn.value = false
  // 取消残留复位（与 doSend 同口径）：无在飞 turn 时点「取消」会置位这两个标志，且仅在
  // llm-complete 复位（无在飞 turn 就无 llm-complete）→ 会污染本轮（正常完成时误走
  // handleCanceledQueue 把队列写回 textarea 并抑制 autoRetry）。每轮起点显式复位。
  lastTurnCanceled.value = false
  userCanceled = false
  // 乐观停止状态随新一轮复位（否则本轮 llm-complete 会被上一轮的 converged 吞掉）
  resetTurnInterruptState(turnInterruptState)
  interruptedLocally.value = false
  turnOutcome.value = ''
  // 续写即新一轮动作（会话进行中）→ 收起「继续」/空回复提示（A7）
  showContinue.value = false
  emptyReplyHint.value = false
  // 可重试分类复位（S21）：每个 turn 起点重新按本轮 llm-complete/llm-error 判定
  lastTurnRetryable = true
  isLoading.value = true
  showPending('processing')
  startPendingProgress()
  const sid = props.sessionId
  const at = messages.value.length // user 气泡插入点（发送时刻的消息末尾）
  const { turn, ack } = publishLLMContinue(
    sid,
    text,
    continueTurnId(),
    lastSendParams.llm || currentLlm.value || '',
    lastSendParams.think || 'on',
    lastSendParams.effort || 'high',
    lastSendParams.scenarioId || '',
    props.workDir || '',
    props.dataDir || '',
  )
  if (turn) currentTurnId.value = turn
  // 落库回执到达后再渲染 user 气泡（不再乐观插入）；等待期间已切会话 → 不渲染
  // （`await ack` 不回写原变量 → 必须用返回值；直接把 Promise 交给 ackRejectedReason
  //  会让 `ack.backend` 恒为 undefined → 每次发送都被判「backend unreachable」）
  const ackRes = await ack
  if (activeSessionId.value && activeSessionId.value !== sid) return
  // E-20：后端未受理（无 llm-complete 终态）→ 错误气泡 + 复位加载态，防死锁
  const rejected = ackRejectedReason(ackRes)
  if (rejected) {
    handleError({ message: rejected })
    cleanupAndFinish()
    // E-29：后端拒绝「继续」→ 复位按钮，供用户再次续写（否则入口已置 false → 永久消失）。
    // Error 气泡带 content 会让 lastTurnIncomplete 启发式误判为「有输出」→ 直接置位
    // （同 onLlmComplete 错误分支口径）。
    showContinue.value = true
    return
  }
  pushUserBubble(text, at)
}

// ── 截断/断链续写（llm-complete status=incomplete / error）──
// LLM 回复未写完时由**后端**按宽限期自动续写（RETRY-2）；前端只保留手动「继续」入口。
// 仅主 chat（viewer 只读不自动）。
const autoContinueCount = ref(0)
// 终态事件序号：onLlmComplete 每处理一次当前会话的终态 +1。切换会话是异步多段
// （loadMessages / refreshInbox / assessContinueState），若终态在切换过程中到达，
// 切换尾部的 assessContinueState 会把事件刚置位的「继续」按历史重新算成 false
// （L4 run_sem_error_recovery E3 间歇复现）→ 用序号判定「切换期间是否已有终态」，
// 有则不再用历史覆盖事件结论。
let terminalSeq = 0

// 手动/自动重试的实际发送文本：
//   已收到部分内容（最后一条是 assistant 输出）→ "继续"（方式 B：续写，避免重发重复）
//   首字前失败（无 assistant 输出）→ 重发原用户消息（方式 A：重发上下文）
function retryText() {
  let last = null
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const m = messages.value[i]
    if (m.type === 'user-notify') continue
    last = m
    break
  }
  if (last && last.role === 'assistant' && (last.content || last.type === 'tool_pair' || last.type === 'reasoning')) {
    return t('common.continue')
  }
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const m = messages.value[i]
    if (m.role === 'user' && m.type !== 'user-notify') {
      return m.content || t('common.continue')
    }
  }
  return t('common.continue')
}

// 一树一库：解析「加载历史」应带的 dialog_id（显式 prop 优先；否则按所属主会话现查备忘）。
function resolveDialogId() {
  if (props.dialogId) return props.dialogId
  const top = props.topSessionId || ''
  return top ? sessionDialogOf(top) : ''
}

// ── Session change handling (event-driven, no watch on props) ──
async function onSessionChanged({ session_id }) {
  const newId = session_id || null
  if (newId === activeSessionId.value) return
  const seqAtSwitch = terminalSeq
  // 切换会话：重置续写计数（自动续写由后端承担，切换即取消；见 data-session-active-set）
  autoContinueCount.value = 0
  activeSessionId.value = newId
  emitActiveSet(newId || '')
  // 空回复/输出标记随会话重置（S21）
  turnHadOutput = false
  notifyTurn.value = false
  emptyReplyHint.value = false
  lastTurnRetryable = true
  // 乐观停止状态随会话复位
  resetTurnInterruptState(turnInterruptState)
  interruptedLocally.value = false
  // 最近一轮 turn 记录随会话重置：继续时改用已加载 turns 列表末项（DB 历史）
  lastTurnId.value = null
  // 双开：切换会话不取消旧 turn（后端 LLM 域按 session 独立，后台继续跑）。
  // 仅解绑本地订阅并清理状态；旧会话 turn 事件不再显示，消息仍落库。
  // viewer（子会话详情）常驻订阅，切换仅换数据源。
  if (!props.viewer) {
    cleanupAndFinish()
  }
  resetMessages()
  toppedOut = false
  // 切会话：消息全量替换 → 高度缓存（msg.id 键）与 offsets（computed）一并失效；
  // 窗口化下由渲染重新测量收敛。
  itemHeights.value = new Map()
  heightsVersion.value++
  scrollTopVal.value = 0

  if (newId) {
    await loadMessages(newId, resolveDialogId())
    pruneItemHeights() // 整体重载后淘汰旧 msg.id 高度缓存条目
    await refreshInbox() // 切会话：拉回该会话 pending inbox（重启/切换后队列可见）
    // 切换期间已收到当前会话终态 → 事件结论优先，不用历史覆盖（见 terminalSeq 注释）
    if (terminalSeq === seqAtSwitch) await assessContinueState()
    resetResumeState()
    refreshResumeStatus()
  } else {
    showContinue.value = false
    resetResumeState()
  }
}

function cleanupAndFinish() {
  awaitingInboxTurn = false
  clearInboxStartTimer()
  turnUnsubs.forEach(fn => { try { fn() } catch (e) { console.error('[MessageList] turnUnsubs cleanup error:', e) } })
  turnUnsubs.length = 0
  isLoading.value = false
  currentTurnId.value = null
  clearPendingTimers()
  handleDone()
}

// ── 常驻流事件订阅（llm-receive 流增量 / llm-complete 终态）──
// 主 chat 与 viewer 均常驻（onMounted 注册，组件销毁清理），交互与脚本注入
// （直接 mq.emit llm-start，不经 doSend）都按 session+turn 过滤渲染。
// server 协议（21-llm-server）：llm-receive{type:text/reason/tool-call} 一个主题
// 承载全部流内容，llm-complete 为唯一终态（complete/incomplete/error/interrupted）。
function setupPersistentStreamSubs() {
  const isForThisTurn = (d) => {
    const sid = activeSessionId.value || props.sessionId
    if (sid && d.session && d.session !== sid) return false
    if (sid && d.session_id && d.session_id !== sid) return false
    if (d.turn && currentTurnId.value && d.turn !== currentTurnId.value) return false
    if (d.turn_id && currentTurnId.value && d.turn_id !== currentTurnId.value) return false
    return true
  }

  // llm-receive 流增量（text/reason/tool-call 拆分在 sessionMessages.handleReceive）。
  // 注：llm-receive 是桥映射后的**客户端 type**（桥 mqTypeMap：session-receive → llm-receive），
  // 非 61 契约主题，唯一事实源 = EventNames.llmReceive（与 Go 侧 messages.MsgLLMReceive 同值）。
  const onReceive = (d) => {
    if (!isForThisTurn(d)) return
    // 真实内容到达 → 标记本 turn 有输出（空回复判定 S21 用）
    if (d.type === 'text' || d.type === 'reason' || d.type === 'tool-call') {
      turnHadOutput = true
    }
    handleReceive(d)
  }
  persistentUnsubs.push(mq.on(EventNames.llmReceive, onReceive))

  // llm-complete：唯一终态（正常/错误/取消都收敛到这里）。
  const onComplete = (d) => {
    if (!isForThisTurn(d)) return
    handleDone()
  }
  persistentUnsubs.push(mq.on(EventNames.llmComplete, onComplete))

  // turn-start（桥 mqTypeMap：session-turn-start → turn-start）：INBOX 起轮时**服务端分配**
  // turn id，前端据此回填 currentTurnId（llm-receive/complete 的 turn 过滤依赖它）。
  const onTurnStart = (d) => {
    const sid = activeSessionId.value || props.sessionId
    const dsid = d.session || d.session_id
    if (sid && dsid && dsid !== sid) return
    if (!d.turn) return
    // 新 turn（含脚本注入/INBOX 起轮）：乐观停止状态随轮次复位，避免上轮 converged 吞掉本轮终态
    if (currentTurnId.value !== d.turn) {
      resetTurnInterruptState(turnInterruptState)
      interruptedLocally.value = false
    }
    currentTurnId.value = d.turn
    lastTurnId.value = d.turn
    // 通知轮判定：事件显式 notify / notify_turn 优先；否则仅当「通知气泡就是本轮的
    // 最后一条消息」时视为通知轮（本地发送/队列消费的 isLoading 期不按历史推断，
    // 避免上一轮通知气泡把新一轮误判为通知轮）。
    const explicitNotify = d && (typeof d.notify === 'boolean' || typeof d.notify_turn === 'boolean')
    if (explicitNotify) {
      notifyTurn.value = detectNotifyTurn(d, messages.value)
    } else if (!isLoading.value) {
      const last = messages.value[messages.value.length - 1]
      notifyTurn.value = isNotifyMessage(last)
    }
    awaitingInboxTurn = false
    clearInboxStartTimer()
    // 起轮即消费：把本地队列镜像与 consumed 状态对齐（避免幽灵队列徽标）。
    refreshInbox()
  }
  persistentUnsubs.push(mq.on(EventNames.turnStart, onTurnStart))
}

// ── Handle user message sending (from ChatPanel via mq) ──
// INBOX（Q6）：**所有发送先落 prjusr inbox**（含空闲首条）。服务端按当前相位分类：
//   - 工具等待期 → insert（立即插入）；流式期 → next_turn（等本轮结束）；
//   - 无运行轮 → next_turn 并**立即消费起轮**（turn id 由服务端分配，经 `turn-start` 回填）。
// 前端不再直接发 llm-start/llm-send（同轮次继续 continue 除外：复用既有 turn，不新起轮）。
function onMessageSend(data) {
  if (data.sessionId !== props.sessionId) return
  if (!data.text?.trim()) return
  if (isLoading.value) {
    inboxAdd(data)
    return
  }
  doSend({ ...data, type: 'message', llm: data.llm || currentLlm.value })
}

// ── Handle queue (from ChatPanel via mq) ──
// 【入队】同样落 inbox（持久化、重启可拉回），不再只是前端内存。
function onMessageQueue(data) {
  if (data.sessionId !== props.sessionId) return
  if (!data.text?.trim()) return
  inboxAdd(data)
}

// inboxAdd：统一发送入口（忙碌 / 显式入队）。失败静默（服务器拒收时无 id，队列不显示）。
async function inboxAdd(data) {
  const sid = props.sessionId
  if (!sid) return
  await publishInboxAdd(
    sid,
    data.text,
    data.llm || currentLlm.value,
    data.thinkFlag || 'on',
    data.effortLevel || 'high',
    data.scenarioId,
    false,
    data.instanceId || '',
    props.workDir,
    props.dataDir,
  )
  await refreshInbox()
}

// refreshInbox：以服务端 `llm-inbox-list` 的 pending 项重建本地镜像（队列指示器 / 重启拉回）。
async function refreshInbox() {
  const sid = activeSessionId.value || props.sessionId
  if (!sid) return
  const res = await listInbox(sid, 'pending', props.workDir, props.dataDir)
  const items = res?.backend?.result?.items || []
  sendQueue.syncInbox(items, sid)
}

// ── 发送队列出口：inbox 由 llm-server 在本轮结束后自动消费（next_turn），
// 前端只做镜像刷新，不再本地出队发送（避免重复发送）。
function drainQueue() {
  refreshInbox()
}

// 真正发送一批（message 单条）。Q6「先入 inbox 再落 message」：**统一走 `llm-inbox-add`** ——
// 无运行轮时服务端立即消费起轮并广播 `turn-start`（前端据此回填 turn id）；忙碌/流式期则入队。
// user 气泡在 inbox 应答（已落库）之后渲染；等待期间已切会话 → 不渲染。
// 同轮次继续（continue）仍走既有 llm-start{continue}（复用原 turn，不新起轮）。
async function doSend(batch) {
  // 每轮重置输出/通知标记（S21 空回复判定按 turn 隔离，非会话级）
  turnHadOutput = false
  notifyTurn.value = false
  // 取消残留复位：无在飞 turn 时点「取消」会置位这两个标志，且仅在 llm-complete 复位
  // （无在飞 turn 就无 llm-complete）→ 会污染后续轮次（如误走 handleCanceledQueue）。
  // 每轮起点显式复位，确保只反映本轮取消。
  lastTurnCanceled.value = false
  userCanceled = false
  // 乐观停止状态随新一轮复位（否则本轮 llm-complete 会被上一轮的 converged 吞掉）
  resetTurnInterruptState(turnInterruptState)
  interruptedLocally.value = false
  turnOutcome.value = ''
  // 新一轮开始（会话进行中）→ 不显示「继续」/空回复提示（A7：正常回复后/进行中都不显示）
  showContinue.value = false
  emptyReplyHint.value = false
  // 可重试分类复位（S21）：每轮起点按本轮 llm-complete.retryable 重新判定，不带上一轮残留
  lastTurnRetryable = true
  isLoading.value = true
  // 发送后立即显示「加载中」占位 + 进度（处理上下文 → 发送 → 思考中）；
  // 占位为**独立状态**（不在 messages 内）→ 历史回填不会冲掉它；定时器兜底推进，
  // 首个真实内容到达时收起。
  showPending('processing')
  startPendingProgress()
  const sid = props.sessionId
  const at = messages.value.length // user 气泡插入点（发送时刻的消息末尾）
  // 记录本轮发送参数，供「同轮次继续」复用（场景/模型/思考档不丢）
  lastSendParams = {
    llm: batch.llm || currentLlm.value || '',
    think: batch.thinkFlag || 'on',
    effort: batch.effortLevel || 'high',
    scenarioId: batch.scenarioId || '',
  }
  // 统一 inbox 入口：服务端按相位分类；无运行轮 → 立即消费起轮（turn id 服务端分配）。
  const ack = publishInboxAdd(
    sid,
    batch.text,
    batch.llm || currentLlm.value || '',
    batch.thinkFlag || 'on',
    batch.effortLevel || 'high',
    batch.scenarioId,
    false,
    batch.instanceId || '',
    props.workDir,
    props.dataDir,
  )
  // 起轮等待 + 看门狗（未收到 turn-start → 消息仍在队列，复位 loading，用户可点「继续」）。
  awaitingInboxTurn = true
  clearInboxStartTimer()
  inboxStartTimer = setTimeout(async () => {
    if (!awaitingInboxTurn) return
    awaitingInboxTurn = false
    await refreshInbox()
    cleanupAndFinish()
  }, 10000)
  // 落库回执到达后再渲染 user 气泡；等待期间已切会话 → 不渲染
  // （`await ack` 不回写原变量 → 必须用返回值，见 sendSameTurnContinue 同注）
  const ackRes = await ack
  if (activeSessionId.value && activeSessionId.value !== sid) return
  // E-20：后端未受理（无 turn-start/llm-complete 终态）→ 错误气泡 + 复位加载态，防死锁。
  const rejected = ackRejectedReason(ackRes)
  const result = ackRes && ackRes.backend && ackRes.backend.result
  if (rejected || (result && result.ok === false)) {
    awaitingInboxTurn = false
    clearInboxStartTimer()
    handleError({ message: rejected || 'inbox-add rejected' })
    cleanupAndFinish()
    return
  }
  await refreshInbox()
  if (String(result && result.type || '') === 'insert') {
    // 竞态：会话实际仍在运行（前端 isLoading 尚未跟上）→ 已立即插入，无需等新轮。
    awaitingInboxTurn = false
    clearInboxStartTimer()
    if (batch.type === 'message') pushUserBubble(batch.text, at)
    cleanupAndFinish()
    return
  }
  if (batch.type === 'message') pushUserBubble(batch.text, at)
}

// ── 待发送占位气泡进度定时器 ──
// 后端无独立事件标注各阶段，用时间推进兜底（覆盖即可）：
//   处理上下文（0s）→ 发送（+1.5s）→ 思考中（+4s）
// 首个真实内容到达 → 占位结束（定时器仅兜底推进）。
let pendingTimerSending = null
let pendingTimerThinking = null
function startPendingProgress() {
  clearPendingTimers()
  pendingTimerSending = setTimeout(() => setPendingStatus('sending'), 1500)
  pendingTimerThinking = setTimeout(() => setPendingStatus('thinking'), 4000)
}
function clearPendingTimers() {
  if (pendingTimerSending) { clearTimeout(pendingTimerSending); pendingTimerSending = null }
  if (pendingTimerThinking) { clearTimeout(pendingTimerThinking); pendingTimerThinking = null }
}

// 超时信号清除：MessageItem 发事件回传消息对象（消息归本组件持有）→ 置空 manualThreshold
//（E-08）：转异步/停止成功后提示高亮一并清理。
function onClearTimeout(msg) {
  if (!msg) return
  msg.manualThreshold = null
}

// user 气泡（send / drain 后的 message / 同轮次继续）：落库回执后渲染。
// at = 发送时刻的消息末尾下标：即使等待回执期间流式内容先到，也按该下标插入，
// 保持「用户消息在 assistant 输出之前」的时序（下标失效时回落追加）。
function pushUserBubble(text, at) {
  const idx = (typeof at === 'number' && at >= 0 && at <= messages.value.length)
    ? at : messages.value.length
  messages.value.splice(idx, 0, {
    role: 'user',
    content: text,
    type: 'text',
    id: Date.now().toString() + Math.random().toString(36).slice(2, 6),
    createdAt: new Date().toISOString(),
    localOnly: true, // 本地乐观气泡：历史回填不得冲掉（sessionMessages.loadMessages 竞态保护）
  })
  autoScroll.value = true
  nextTick(() => scrollToBottom())
}

// 停止按钮乐观置态（第 1 条）：点击即收起「加载中」/结束本地流式段，不等待后端
// （后端可能还要最多 5s 清理工具）。不伪造 assistant 消息、不发 MQ、不写库；
// 真实 llm-complete 到达后由 onLlmComplete 按既有路径收敛（幂等，见 utils/turnInterrupt.js）。
// 注意：**不动** isLoading / currentTurnId / 全局订阅 —— 保持忙碌过滤与 turn 过滤不变，
// 期间新消息仍走 inbox 排队（避免 backend 清理期插入旧轮）。
function finishTurnLocallyInterrupted() {
  if (!markInterruptedLocally(turnInterruptState)) return false
  interruptedLocally.value = true
  awaitingInboxTurn = false
  clearInboxStartTimer()
  clearPendingTimers()
  // 收起「加载中」占位 + 结束本地流式段（turnActive=false / currentSection=null）
  handleDone()
  return true
}

function samePath(a, b) {
  const norm = (p) => String(p || '').replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase()
  return norm(a) === norm(b)
}

// 主会话 cancel（20-gui）：发 llm-cancel{session,turn} 消息，无弹框。
// 标记 lastTurnCanceled：llm-complete 后对队列做简化处理（§3.5.3）——
// 待发消息写回 textarea，由用户点击发送。
// turn-id 缺失兜底（llm-started 缺失/后到，busy 但 currentTurnId 未设置）：
// 仍按 session 发取消，server 经 LLM 域解析运行中 turn。
function onMessageCancel(data) {
  if (data && data.session_id && data.session_id !== props.sessionId) return
  if (data && data.work_dir && props.workDir && samePath(data.work_dir, props.workDir) === false) return
  const turnId = currentTurnId.value
  const sid = activeSessionId.value || props.sessionId
  if (!turnId && !sid) return
  lastTurnCanceled.value = true
  userCanceled = true
  turnOutcome.value = 'stopping'
  // 顺序：先本地置态（UI 立即响应），再发 llm-cancel
  finishTurnLocallyInterrupted()
  confirmTurnCancel({ turnId, sessionId: sid })
}

// ── canceled 队列简化（§3.5.3 / §3.4.1）：当前 LLM 桶的待发消息撤回并写回 textarea ──
// INBOX：撤回 = 服务端置 discarded（不再只改内存），随后重建本地镜像。
async function handleCanceledQueue() {
  await refreshInbox()
  const items = sendQueue.itemsOf(currentLlm.value, props.sessionId)
  if (items.length === 0) return
  const texts = []
  for (const it of items) {
    const t = it.payload?.text || ''
    if (t.trim()) texts.push(t)
    await discardInbox(it.id)
  }
  await refreshInbox()
  if (texts.length > 0) mq.emit(EventNames.chatQueueRestore, { text: texts.join('\n') })
}

// ── inbox 项操作（InputBox 摘要条 / popover）：
//    insert = 登记插话意向（→ 取消插话由 revert 承担）/ revert = 取消意向 / delete = 删除 /
//    recall = 撤回编辑（删除 + 内容写回输入框）──
async function onQueueAction({ id, action }) {
  const item = sendQueue.takeById(id)
  if (!item) return
  if (action === 'recall') {
    const text = item.payload?.text || ''
    if (text && text.trim()) mq.emit(EventNames.chatQueueRestore, { text })
    await discardInbox(id)
  } else if (action === 'insert') {
    await promoteInbox(id)
  } else if (action === 'revert') {
    await revertInbox(id)
  } else {
    await discardInbox(id)
  }
  await refreshInbox()
}

// ── 异步任务完成通知（后端 sendCompletionNotice 推送 tool-notify / notice=completion）──
// DB 已写入"🔔 异步任务已完成"消息（role=user, type=user-notify，同一 message_id）。
// 本视图只会在会话切换时重载——这里即时追加该通知消息，使用户在命令完成后立刻看到。
// 去重依据：事件携带的真实 message_id（DB id 形如 msg-notify-*），重复事件不重复追加（§三 / §六B6）。
//
// 域化（阶段三）：通知轮次由后端 LLM 域空闲时自动触发（notify 归后端，
// 监听 tool-notify 入队 → 空闲发内部 llm-start），前端只负责显示，不入队。
// auto_notice=true（自动轮次内派生的任务）与 viewer（子会话只读详情）照旧仅显示。
function onCompletionNotice(d) {
  // completion：异步任务完成通知；recover：LLM 断链恢复（「继续」气泡）。
  if (!d || (d.notice !== 'completion' && d.notice !== 'recover')) return
  const cur = activeSessionId.value || props.sessionId
  if (cur && d.session_id && d.session_id !== cur) return
  const text = d.message || d.text || ''
  if (!text) return
  const nid = d.message_id || ('ntf_' + (d.task_id || d.turn_id || Date.now()))
  if (messages.value.some(m => m.id === nid)) return
  messages.value.push({
    id: nid,
    role: 'user',
    type: 'user-notify',
    content: text,
    createdAt: new Date().toISOString(),
    localOnly: true, // 本地追加的通知（历史回填竞态保护）
  })
  autoScroll.value = true
  nextTick(() => scrollToBottom())
}

// ── LLM 域事件（server 协议）：llm-complete（唯一终态）──
// busy/idle 由 LLM 域状态驱动（非本地猜测）：
//   llm-complete{status: complete/incomplete/error/interrupted} → 清理订阅 + 空闲 + drain。
// 注：旧 llm-start.reply 无发布方（桥 compat.go：llm-started 现为 server-starting 的服务就绪
// ack，非每轮受理 ack）→ 原 onLlmStarted 死分支已删除（I-45）；占位进度由 startPendingProgress
// 定时器 + 首个流内容推进。

// llm-error（旧兼容主题，桥由 llm-complete{status:error} 兼发）：分类**兜底来源**——
// 本轮 llm-complete 已带真实 retryable 时以其为准（见 onLlmComplete），此订阅仅承接
// 「llm-complete 缺 retryable 字段」（旧载荷/手工注入事件）与诊断。
// 不可自动重试（如 API Key 401）→ 本次 turn 终结后不自动续写，只显示"继续"按钮（手动重试）。
function onLlmError(d) {
  const sid = activeSessionId.value || props.sessionId
  if (sid && d.session_id && d.session_id !== sid) return
  if (d.retryable === false) lastTurnRetryable = false
}

// ── 工具重试（仅 interrupted 的 tool_pair，S2 abort 场景）──
// 按钮 @click 即时计算载荷并 publish tool-retry（主流程）；本 on 订阅仅本地乐观
// 置回 running（列表即时反馈，用本地 lastInterruptedPair，不依赖 payload 的 id 字段）。
// cancelled 是任务层不可逆终态 → 不做 tool-retry，走轮次级「继续」（见 utils/chatRetry.js）。
function onRetryToolClick() {
  const pair = lastInterruptedPair.value
  const sid = activeSessionId.value || props.sessionId
  if (!pair || !sid) return
  // msg-ref §4.2：tool-retry {session, turn} → {ok, task_id?}。turn = 该工具所属 turn id
  // （DB 历史消息带 turn_id；实时气泡无 turn_id 时回退当前轮 currentTurnId）。
  mq.emit(EventNames.toolRetry, {
    session: sid,
    turn: pair.turn_id || currentTurnId.value || '',
    work_dir: props.workDir || '',
    data_dir: props.dataDir || '',
  })
}
function onToolRetry(d) {
  const sid = activeSessionId.value || props.sessionId
  if (!sid) return
  const es = d.session || d.session_id
  if (es && es !== sid) return
  const pair = lastInterruptedPair.value
  if (!pair) return
  if (d.turn && pair.turn_id && d.turn !== pair.turn_id) return
  pair.status = 'running'
}

// tool-pair 终态事件（compat：server 任务节点 tasks.started/updated/done → tool-pair）→
// 更新列表中对应 tool_pair 的状态/结果。匹配键：server 任务载荷自带 tool_call_id
// （call_*，与消息气泡 tool_call_id 同源）优先；无 call id 的旧形态事件回退
// tool_id/task_id（tk-* 任务节点 id → 与气泡 DB 落库 task_id 同值）。
function onToolPairUpdate(d) {
  const sid = activeSessionId.value || props.sessionId
  if (sid && d.session_id && d.session_id !== sid) return
  const callId = d.tool_call_id || ''
  const tid = d.tool_id || d.task_id || ''
  if (!callId && !tid) return
  const msg = messages.value.find((m) => {
    if (m.type !== 'tool_pair') return false
    if (callId) return m.tool_call_id === callId || m.id === 'tp_' + callId
    return m.tool_call_id === tid || m.task_id === tid || m.id === 'tp_' + tid
  })
  if (!msg) return
  if (d.status) msg.status = d.status
  // 通知轮标记（若任务事件携带）：工具重试候选判定据此排除通知轮产物
  if (d.notify !== undefined) msg.notify = d.notify
  if (d.notify_turn !== undefined) msg.notify_turn = d.notify_turn
  if (d.result && !msg.result) msg.result = d.result
}

// 转异步阈值信号（mcp-tools-timeout，后端 → 前端）：按 tool_call_id（回退 task_id）
// 匹配当前 tool_pair 卡片，挂载 `manualThreshold`（timeout_s/tool/task_id）供 MessageItem
// 高亮「转异步」图标。阈值到达后原调用仍在同步等待；用户点转异步 → pending，
// 点停止 → 取消，不操作 → 继续等真实结果。
// 同一调用只提示一次（timeoutShown 去重，含裁决后再次到达）。
//
// 该事件是 fire-and-forget（41 I-57）：可能早于目标卡片渲染（超时很短 / 消息未落库）
// → 未命中卡片时**不丢弃**，先入待决缓存 pendingTimeouts，待卡片渲染（flush）时补挂。
const timeoutShown = new Set()
// key（tool_call_id 优先，回退 task_id）→ { threshold, callId, tid }
const pendingTimeouts = new Map()

// 按调用 id 在已渲染消息中定位 tool_pair 卡片（与 tool-pair 终态事件同一匹配规则）。
function findToolPairMsg(callId, tid) {
  return messages.value.find((m) => {
    if (m.type !== 'tool_pair') return false
    if (callId) return m.tool_call_id === callId || m.id === 'tp_' + callId
    return m.tool_call_id === tid || m.task_id === tid || m.id === 'tp_' + tid
  })
}

// 尝试把「阈值已到、可转异步」标记挂到卡片：'attached' / 'terminal' / 'missing'。
function tryAttachThreshold(thr, callId, tid) {
  const msg = findToolPairMsg(callId, tid)
  if (!msg) return 'missing'
  const s = msg.status
  if (s && s !== 'pending' && s !== 'running') return 'terminal'
  if (!thr.tool) thr.tool = msg.tool || ''
  msg.manualThreshold = thr
  return 'attached'
}

// 补挂缓存项。
function attachPendingItem(item) {
  return tryAttachThreshold(item.threshold, item.callId, item.tid)
}

// 把待决缓存中已能命中的项补挂到卡片（消息加载 / 卡片渲染后调用）。
function flushPendingTimeouts() {
  if (pendingTimeouts.size === 0) return
  for (const [key, item] of pendingTimeouts) {
    if (timeoutShown.has(key)) { pendingTimeouts.delete(key); continue }
    const r = attachPendingItem(item)
    if (r === 'attached' || r === 'terminal') {
      timeoutShown.add(key)
      pendingTimeouts.delete(key)
    }
  }
}

function onToolTimeout(d) {
  if (!d) return
  const callId = d.tool_call_id || ''
  const tid = d.task_id || ''
  if (!callId && !tid) return
  const key = callId || tid
  if (timeoutShown.has(key)) return
  // manual：blocking=true 只报「阈值已到」，原调用仍同步等待。
  const threshold = {
    options: Array.isArray(d.options) ? d.options : [],
    timeout_s: d.timeout_s,
    tool: d.tool || '',
    task_id: tid,
  }
  const r = tryAttachThreshold(threshold, callId, tid)
  if (r === 'attached' || r === 'terminal') { timeoutShown.add(key); return }
  // 卡片尚未渲染 → 入待决缓存，等卡片出现（flush）时补挂
  pendingTimeouts.set(key, { threshold, callId, tid })
}

function onLlmComplete(d) {
  const sid = activeSessionId.value || props.sessionId
  if (sid && d.session && d.session !== sid) return
  if (sid && d.session_id && d.session_id !== sid) return
  if (d.turn && currentTurnId.value && d.turn !== currentTurnId.value) return
  if (d.turn_id && currentTurnId.value && d.turn_id !== currentTurnId.value) return
  // 乐观停止 → 后端终态收敛：同一 turn 的首次终态照常走既有收尾；重复终态（同轮多次
  // llm-complete）幂等跳过，避免重复 cleanup/drain/队列回写。真实终态到达即清空本地乐观标志。
  const terminalTurn = d.turn || d.turn_id || currentTurnId.value || ''
  const firstTerminal = convergeOnComplete(turnInterruptState, terminalTurn)
  interruptedLocally.value = false
  if (!firstTerminal) return
  terminalSeq++
  // server 协议状态枚举映射（20-gui）：
  //   complete↔completed（正常完成）；incomplete（length 截断）；error（错误，错误信息随
  //   message/code 携带，无独立 llm-error 主题）；interrupted↔cancelled（用户取消/中断）。
  const wasIncomplete = d.status === 'incomplete'
  const wasError = d.status === 'error'
  // 取消 ≠ 断链中断（docs agent-chat/中途插话设计方案）：分别落到不同 UI 文案；
  // 两者都保留手动「继续」入口，但只有断链/截断参与自动续写。
  const wasCancelled = d.status === 'cancelled' || d.status === 'canceled'
  const wasInterrupted = d.status === 'interrupted'
  const wasInterruptedOrCancelled = wasInterrupted || wasCancelled
  turnOutcome.value = wasCancelled
    ? 'cancelled'
    : wasInterrupted
      ? 'interrupted'
      : wasIncomplete ? 'incomplete' : ''
  // 回复未写完（finish_reason 权威信号：length 超长截断 / insufficient_system_resource
  // 资源不足中断 / interrupted turn 级失败）
  const unfinished = wasIncomplete || isUnfinishedTurn(d)
  // 空回复（S21）：turn 无任何 assistant 输出 → 实时提示"继续"（重发原用户消息）。
  // server 定稿协议下空回复收敛为 llm-complete{status:error, code:EMPTY_REPLY}
  //（61-消息一览：错误随 llm-complete 携带；空回复也走 error 终态），此处一并识别。
  // 通知轮次（notify=true，后端自动发起）不提示，避免误发用户消息。
  const isEmptyReplyErr = d.status === 'error' && d.code === 'EMPTY_REPLY'
  // 可重试分类（S21 修复要点）：**优先读 llm-complete.retryable**（server 定稿真实分类，
  // 桥原样透传）——该字段在本次终态里即可得，不受桥"兼发旧 llm-error（在 llm-complete之后）"
  // 的时序影响；字段缺省（旧载荷/手工注入事件，如 run_chat_flow CF6）→ 回退 llm-error 记录值。
  const retryable = (typeof d.retryable === 'boolean') ? d.retryable : lastTurnRetryable
  lastTurnRetryable = retryable
  // 自动续写场景（RETRY-1 口径，2026-10-17）：**仅**"回复未写完"（length 截断 / 断链 / 中断）。
  // 错误终态（含 retryable=true）**不再**由前端触发自动续写——重试由后端可见重试承担
  //（session-retry → 提示条「正在重试 n/N」），次数用尽即终态：只在下方提示条显示错误，
  // 并给手动「继续」入口。否则前端静默续写会让"重试"重新变成不可见。
  const autoRetry = unfinished && !wasError && !isEmptyReplyErr && !userCanceled && !wasCancelled && !props.viewer
  const emptyReply = !turnHadOutput && !notifyTurn.value && (d.status === 'complete' || isEmptyReplyErr)
  if (wasError && !isEmptyReplyErr) {
    if (autoRetry) {
      // 断链/中断自动续写：静默收起「加载中」占位（不展示 Error 气泡，续写自然衔接）
      hidePending()
    } else {
      // 启动失败 / 用户取消：标记 canceled 语义（队列简化 + 错误展示）。
      // 传整个终态事件（message + code）：错误气泡按 errorMessage 分类映射出人话文案
      // （message 为空时也能按 code 归类，如 TOOL_LOOP_LIMIT / DB_ERROR）。
      lastTurnCanceled.value = true
      handleError({ message: d.message, code: d.code })
    }
  }
  cleanupAndFinish()
  if (lastTurnCanceled.value) {
    lastTurnCanceled.value = false
    handleCanceledQueue()
  } else {
    drainQueue() // turn 完全结束（LLM 域终结）：发送队列中等待的用户消息
  }
  // RETRY-2：前端**不再**静默自动续写（自动续写由后端按宽限期执行，见 llm-interrupted）；
  // 错误/截断终态只保留手动「继续」入口。
  userCanceled = false
  autoContinueCount.value = 0
  // 空回复（S21）：complete 且无任何 assistant 输出 → 实时提示 +"继续"（重发原消息）
  if (emptyReply) {
    emptyReplyHint.value = true
    showContinue.value = true
  } else if (!wasError && !wasInterruptedOrCancelled) {
    // 正常回复完成（有输出的 complete）：**不需要「继续」** → 收起（A7：正常回复后不显示；
    // 此前只置位不收起，会把上一轮失败留下的按钮一直挂着）
    showContinue.value = false
  }
  // 失败/取消（非自动续写）→ 评估显示"继续"；正常完成（complete）无需评估，直接不显示
  if (wasError || wasInterruptedOrCancelled) {
    assessContinueState()
    // 不可恢复错误（如 401 API Key，lastTurnRetryable=false）→ 直接显示「继续」供手动重试
    // （Error 气泡带 content 会让 lastTurnIncomplete 启发式误判为"有输出"，需强制置位）。
    if (wasError && !autoRetry) showContinue.value = true
  }
  // 恢复（resume）轮收口：预演/续跑结束 → 退出 running；再次中断（或仍是异常中断）→
  // 重查横幅（完成 / 用户取消 → 服务端返回不可恢复，横幅不再出现）。
  const wasResuming = resumeState.value === 'running'
  if (wasResuming) {
    resumeState.value = 'idle'
    resumeProcessed.value = 0
    resumeTotal.value = 0
    resumePhase.value = ''
  }
  if (wasResuming || wasInterrupted) refreshResumeStatus()
}

// ── Lifecycle ──
let unsubMessageSend = null
let unsubMessageQueue = null
let unsubMessageCancel = null
let unsubChatSelectLlm = null
let unsubSessionChanged = null
let unsubScrollTop = null
let unsubScrollBottom = null
let unsubToolNotify = null
let unsubLlmComplete = null
let unsubLlmError = null
let unsubToolRetry = null
let unsubToolPairUpdate = null
let unsubToolTimeout = null
let unsubQueueAction = null
let unsubChatContinue = null
let unsubInboxChanged = null
// 窗口化：视口尺寸监听（ResizeObserver，替代 watch）
let listResizeObserver = null

onMounted(async () => {
  setupPersistentStreamSubs()
  unsubMessageSend = mq.on(EventNames.messageSend, onMessageSend)
  // 入队（LLM 忙碌时）：InputBox 入队按钮 → ChatPanel → mq.emit(message-queue) → 本订阅入队
  unsubMessageQueue = mq.on(EventNames.messageQueue, onMessageQueue)
  unsubMessageCancel = mq.on(EventNames.messageCancel, onMessageCancel)
  // 当前 LLM 跟随 ChatPanel（initSession / 选择 LLM）：待发送队列按 LLM 分桶
  unsubChatSelectLlm = mq.on(EventNames.chatSelectLlm, ({ name }) => {
    currentLlm.value = name || ''
  })
  // LLM 域事件（server 协议）：llm-complete 终结（drain）
  unsubLlmComplete = mq.on(EventNames.llmComplete, onLlmComplete)
  // 恢复预演进度（session-resume-progress：started/tools/llm/error）
  unsubResumeProgress = mq.on(EventNames.sessionResumeProgress, onResumeProgress)
  // llm-error：分类兜底（llm-complete.retryable 优先；此订阅承接旧载荷/手工注入事件）
  unsubLlmError = mq.on(EventNames.llmError, onLlmError)
  // 工具重试（interrupted → 直接重跑）+ tool-pair 终态更新
  unsubToolRetry = mq.on(EventNames.toolRetry, onToolRetry)
  unsubToolPairUpdate = mq.on(EventNames.toolPair, onToolPairUpdate)
  // 调用超时待裁决（mcp-tools-timeout）：挂载裁决条到对应 tool_pair 卡片
  unsubToolTimeout = mq.on(EventNames.toolTimeout, onToolTimeout)
  // 队列项操作（InputBox 摘要条 / popover）：插话 / 取消插话 / 删除 / 撤回编辑
  unsubQueueAction = mq.on(EventNames.chatQueueAction, onQueueAction)
  // inbox 变更广播（session-inbox-changed）：桌面或手机任一端入队 / 插话 / 删除 / 消费
  // → 本端刷新全量一览（2026-11-01 两端共享同一 inbox）。
  unsubInboxChanged = mq.on(EventNames.inboxChanged, (d) => {
    const sid = activeSessionId.value || props.sessionId
    if (!sid) return
    if (d && d.session && d.session !== sid) return
    refreshInbox()
  })
  // 滚动主题（msg-scroll-top/bottom）保留为**程序化入口**（仅本会话实例响应；主 LLM / 子 LLM
  // 各自滚动）——原「向上/向下箭头」浮窗按钮已按用户口径移除（P3-C1，2026-09-24）。
  unsubScrollTop = mq.on(EventNames.msgScrollTop, (d) => { if (isForThisSession(d)) scrollTop() })
  unsubScrollBottom = mq.on(EventNames.msgScrollBottom, (d) => { if (isForThisSession(d)) scrollBottom() })
  unsubToolNotify = mq.on(EventNames.toolNotify, onCompletionNotice)
  // 继续按钮：v-mq 触发 → 发送"继续"
  unsubChatContinue = mq.on(EventNames.chatContinue, (data) => {
    if (data && data.session_id && data.session_id !== props.sessionId) return
    if (data && data.work_dir && props.workDir && !samePath(data.work_dir, props.workDir)) return
    sendContinue()
  })

  if (props.viewer && props.followSelection) {
    // 子会话详情（只读查看）：跟随 subsession-changed 切换会话，流订阅已常驻。
    // followSelection=false（预览区聊天记录）= 固定页面传入的会话，不跟随任何切换。
    unsubSessionChanged = mq.on(EventNames.subsessionChanged, onSessionChanged)
  } else if (!props.viewer && props.followSelection) {
    // 页签绑定面板（followSelection=false）只认自己的 props.sessionId，
    // 否则隐藏的 LRU 实例会被全局切换带走。
    unsubSessionChanged = mq.on(EventNames.sessionChanged, onSessionChanged)
  }

  // If already have sessionId on mount, load messages + 评估"继续"
  if (props.sessionId) {
    activeSessionId.value = props.sessionId
    emitActiveSet(props.sessionId)
    await loadMessages(props.sessionId, resolveDialogId())
    pruneItemHeights() // 整体重载后淘汰旧 msg.id 高度缓存条目
    await refreshInbox() // 重启拉回：pending inbox（默认不自动发送，仅显示队列）
    await assessContinueState()
    refreshResumeStatus() // 重启：定向修复崩溃遗留 running，并给出【恢复】横幅
  }

  // 窗口化：记录视口高度并随容器尺寸变化更新（ResizeObserver；不引入 watch）
  if (listRef.value) {
    viewportH.value = listRef.value.clientHeight
    if (typeof ResizeObserver !== 'undefined') {
      listResizeObserver = new ResizeObserver(() => {
        if (!listRef.value) return
        if (viewportH.value !== listRef.value.clientHeight) viewportH.value = listRef.value.clientHeight
        scrollTopVal.value = listRef.value.scrollTop
      })
      listResizeObserver.observe(listRef.value)
    }
  }
  onScroll()
})

onUnmounted(() => {
  // 关窗/卸载 → 清空活动会话（后端据此取消待触发的自动续写；提示条随窗口消失）。
  // 只有仍持有声明的实例才清空：隐藏实例 / 被 LRU 淘汰的实例不能把可见实例的声明抹掉。
  if (activeClaimed) {
    activeClaimed = false
    mq.emit(EventNames.dataSessionActiveSet, { session_id: '', work_dir: props.workDir })
  }
  if (listResizeObserver) { listResizeObserver.disconnect(); listResizeObserver = null }
  if (measureRafId != null) { cancelAnimationFrame(measureRafId); measureRafId = null }
  if (scrollRafId != null) { cancelAnimationFrame(scrollRafId); scrollRafId = null }
  if (unsubMessageSend) unsubMessageSend()
  if (unsubMessageQueue) unsubMessageQueue()
  if (unsubMessageCancel) unsubMessageCancel()
  if (unsubChatSelectLlm) unsubChatSelectLlm()
  if (unsubSessionChanged) unsubSessionChanged()
  if (unsubScrollTop) unsubScrollTop()
  if (unsubScrollBottom) unsubScrollBottom()
  if (unsubToolNotify) unsubToolNotify()
  if (unsubLlmComplete) unsubLlmComplete()
  if (unsubLlmError) unsubLlmError()
  if (unsubToolRetry) unsubToolRetry()
  if (unsubToolPairUpdate) unsubToolPairUpdate()
  if (unsubToolTimeout) unsubToolTimeout()
  if (unsubQueueAction) unsubQueueAction()
  if (unsubInboxChanged) unsubInboxChanged()
  if (unsubResumeProgress) unsubResumeProgress()
  if (unsubChatContinue) unsubChatContinue()
  persistentUnsubs.forEach(fn => { try { fn() } catch (e) { console.error('[MessageList] persistentUnsubs cleanup error:', e) } })
  persistentUnsubs.length = 0
  // 注：原先这里 clearTimeout 引用了未声明变量（ReferenceError 会中断卸载清理）；
  // 自动续写已由后端承担，前端无此定时器 → 删除该行。
  clearInboxStartTimer()
  clearPendingTimers()
  cleanupAndFinish()
  resetMessages()
})

defineExpose({ scrollTop, scrollBottom, isLoading, showContinue, turnOutcome, lastInterruptedPair, emptyReplyHint, onRetryToolClick, activeSessionId, currentTurnId, interruptedLocally, scrollToMessage, revealMessage, resumeAvailable, resumeState, resumePhase, resumeProcessed, resumeTotal, resumeSession })
</script>

<style scoped>
.top-indicator {
  /* 吸顶：滚动加载更早消息时提示条不会随内容滚走（审查 2026-11-27） */
  position: sticky;
  top: 0;
  z-index: 1;
  background: var(--bg-secondary);
  text-align: center;
  padding: 8px;
  color: var(--text-muted, #888);
  font-size: 12px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
}
.load-more-spinner {
  display: inline-block;
  width: 12px;
  height: 12px;
  border: 2px solid var(--border, #ddd);
  border-top-color: var(--accent, #007bff);
  border-radius: 50%;
  animation: spin 0.6s linear infinite;
}
@keyframes spin {
  to { transform: rotate(360deg); }
}
/* 对话区：turn 导航专用列/行 + 滚动内容区（导航与内容分开，导航不随内容滚动）。
   方向由组件参数 `direction` 决定（CHAT-013-S06 / [42 §2 (154)]，代码可配、无用户配置项）——
   每条 .dir-* 同步切换 4 处：flex 方向 / 尺寸轴 / 弹层弹出方向 / 边框方向。 */
.message-body {
  flex: 1;
  min-height: 0;
  display: flex;
}
.message-list {
  flex: 1;
  min-width: 0;
  overflow-y: auto;
  overflow-x: hidden; /* 防止长 purpose/宽内容撑出水平滚动条 */
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  position: relative;
}
/* 窗口化占位：固定高度撑高（不参与 flex 收缩），上下夹住窗口内渲染的消息 */
.virtual-pad {
  flex-shrink: 0;
  width: 100%;
}
/* turn 导航：独立于滚动内容（不滚动、不随内容移动），最多 10 个圆圈；居中，
   悬停弹出该圈覆盖轮次的用户消息一览。位置/尺寸轴/边框由 .dir-* 修饰。 */
.turn-nav {
  position: relative;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  z-index: 15;
  /* 底色走主题 token（P1-7）：原 rgba(0,0,0,0.02) 在 dark/nord 下不随主题（违反浮层 token 约定）。
     color-mix(var(--text-primary) 2%, transparent) 与既有浮层写法一致，三主题自动适配。 */
  background: color-mix(in srgb, var(--text-primary) 2%, transparent);
}
/* 左列：flex 横排 + 导航列在左（尺寸轴 = width）；边框朝内容（右）；弹层向右弹 */
.message-body.dir-left { flex-direction: row; }
.message-body.dir-left .turn-nav {
  order: 1;
  flex-direction: column;
  width: 22px;
  padding: 8px 0;
  border-right: 1px solid var(--border, #dee2e6);
}
.message-body.dir-left .message-list { order: 2; }
.message-body.dir-left .turn-nav-pop { left: calc(100% + 8px); }
/* 右列（默认：主 chat / 纯对话窗口）：flex 横排 + 导航列在右；边框朝内容（左）；弹层向左弹 */
.message-body.dir-right { flex-direction: row; }
.message-body.dir-right .turn-nav {
  order: 2;
  flex-direction: column;
  width: 22px;
  padding: 8px 0;
  border-left: 1px solid var(--border, #dee2e6);
}
.message-body.dir-right .message-list { order: 1; }
.message-body.dir-right .turn-nav-pop { right: calc(100% + 8px); }
/* 上行：flex 竖排 + 导航行在上（尺寸轴 = height）；边框朝内容（下）；弹层向下弹 */
.message-body.dir-top { flex-direction: column; }
.message-body.dir-top .turn-nav {
  order: 1;
  flex-direction: row;
  height: 22px;
  padding: 0 8px;
  border-bottom: 1px solid var(--border, #dee2e6);
}
.message-body.dir-top .message-list { order: 2; min-height: 0; }
.message-body.dir-top .turn-nav-pop { top: calc(100% + 8px); }
/* 下行（子会话）：flex 竖排 + 导航行在下；边框朝内容（上）；弹层向上弹 */
.message-body.dir-bottom { flex-direction: column; }
.message-body.dir-bottom .turn-nav {
  order: 2;
  flex-direction: row;
  height: 22px;
  padding: 0 8px;
  border-top: 1px solid var(--border, #dee2e6);
}
.message-body.dir-bottom .message-list { order: 1; min-height: 0; }
.message-body.dir-bottom .turn-nav-pop { bottom: calc(100% + 8px); }
.turn-dot {
  width: 10px;
  height: 10px;
  border-radius: 50%;
  border: 1.5px solid var(--border, #bbb);
  background: var(--bg-surface, #fff);
  cursor: pointer;
  transition: all 0.15s;
  box-sizing: border-box;
  flex-shrink: 0;
}
.turn-dot:hover {
  border-color: var(--accent, #409eff);
}
.turn-dot.active {
  border-color: var(--accent, #409eff);
  background: var(--accent, #409eff);
  box-shadow: 0 0 0 1px var(--accent, #409eff);
}
.turn-dot.disabled {
  opacity: 0.25;
  cursor: default;
}
.turn-dot.disabled:hover {
  border-color: var(--border, #bbb);
}
/* 弹层：绝对定位锚定 .turn-nav（position: relative）；弹出方向由 .dir-* 决定，
   对齐用内联 top（竖向列）/ left（横向行）见 navPopStyle。 */
.turn-nav-pop {
  position: absolute;
  min-width: 160px;
  max-width: 240px;
  background: var(--bg-secondary, #fff);
  border: 1px solid var(--border, #ddd);
  border-radius: 6px;
  box-shadow: 0 4px 12px rgba(0, 0, 0, 0.15);
  padding: 4px;
  z-index: 30;
}
.turn-nav-item {
  padding: 4px 8px;
  font-size: 12px;
  color: var(--text-primary);
  cursor: pointer;
  border-radius: 4px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.turn-nav-item:hover {
  background: var(--bg-hover, #eee);
}
/* 底部操作区已移至 ChatPanel 输入区上方 */
.empty-prompt,
.empty-inside {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  color: var(--text-muted);
  font-size: 13px;
}
</style>
