<template>
  <!-- 纯对话窗口（24 §6.2 / WIN-018）：整页**只有 chat**（无 toolbar/文件树/预览/任务/状态栏）。
       标题栏 = **原生标题栏**（宿主 `Frameless:false`）→ 前端不画自绘标题栏、不提供拖动/最小化/关闭。
       会话**绑定** URL 的 `session-id`（不提供会话切换）；不写 `window.*`/`layout.*`。 -->
  <div class="chat-only-view">
    <!-- 会话类型分派（阶段 G · 群聊 §4 / D39）：`kind=group_chat` → **群聊展示板**（只读：参与者
         头像区 + 结论流 + 右侧子会话分栏）；其余（普通会话 / 单聊 `sub_chat`）→ 既有 ChatPanel。
         `kind` 取自同一份 `data-session-get`（标题读取顺带，零额外往返）。 -->
    <template v-if="!kindLoaded">
      <div class="chat-only-loading" />
    </template>
    <template v-else-if="isGroupChat">
      <GroupChatBoard :session-id="sessionId" />
    </template>
    <template v-else>
      <ChatPanel :session-id="sessionId" :chat-only="true" :follow-selection="false" />
    </template>
    <!-- ask-user 监听器（**无任何可视节点**，仅订阅 ask-user → 全局 AskUserManager）：
         对话窗口「可跑 tools」（WIN-018-S05）→ LLM 提问回路必需，否则该窗口无法应答提问。 -->
    <AskUserDialog />
  </div>
</template>

<script setup>
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import ChatPanel from './ChatPanel.vue'
import GroupChatBoard from './GroupChatBoard.vue'
import AskUserDialog from './AskUserDialog.vue'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../../events/event-names'
import { getSession, seedDialog } from '../../api/session'
import { claimedInstance } from '@ckfw/utils/instanceState.js'
import { isGroupChatKind } from '../../utils/groupchat.js'

const props = defineProps({
  /** URL 绑定的会话（`?session-id=…#chat`；由 App.vue 解析传入，固定不变）。 */
  sessionId: { type: String, required: true },
  /** URL 可选携带的 dialog（`?dialog-id=…#chat`，G-105）：宿主直开时透传；首条请求前
      预置 session→dialog 备忘，使本窗全部 sessionReq 直连该 dialog（免反查自举空库）。 */
  dialogId: { type: String, default: '' },
  /** URL 可选携带的草稿（`?draft=…#chat`，Ask 中心「聊一聊」）：挂载后注入输入框（不发送）。 */
  draft: { type: String, default: '' },
})

// ── 窗口标题（24 §6.3 / WIN-020）──
// 标题 = **会话摘要**（会话 title）；无摘要（新会话）→ 缺省「新会话 + <workdir 目录名>」。
// 仅**独立对话窗口**推送（`gui.window.set-title`），主窗口标题不变（61 §1）。
// workdir 取已认领实例（instance-claim 应答，零额外往返；24 §6.3 C7）。
// ChatOnlyView 受 App 的 `ready`（认领成功）门控 → 挂载时已认领，workDir 必可得。

/** 缺省标题：`新会话 <workdir 目录名>`（与宿主建窗缺省标题同形，避免标题跳变）。 */
function defaultTitle() {
  const wd = (claimedInstance() || {}).workDir || ''
  const base = String(wd).replace(/[\\/]+$/, '').split(/[\\/]/).filter(Boolean).pop() || ''
  return base ? '新会话 ' + base : '新会话'
}

/** 摘要是否有效：空标题、或标题仍等于 `session_id`（数据层 `SessionEnsure` 落库的占位值，
    即「尚未生成摘要」）→ 无效 → 回落缺省标题（24 §6.3 C7）。判据取「已知占位值」而非
    「非空即摘要」，因为 `title` 初值恒为 `session_id`，否则无摘要分支不可达。 */
function hasSummary(title) {
  const t = String(title || '').trim()
  return t !== '' && t !== props.sessionId
}

let lastTitle = ''

/** 本窗绑定会话的 `kind`（= 视图分派依据，D39）：`group_chat` → 群聊展示板，其余 → ChatPanel。 */
const sessionKind = ref('')
/** `kind` 是否已就绪（未就绪不渲染任何分支 → 避免 ChatPanel/展示板**双挂载**闪烁）。 */
const kindLoaded = ref(false)
const isGroupChat = computed(() => isGroupChatKind(sessionKind.value))
// draft 只注入一次（标题刷新会重复触发本函数；不得反复往输入框追加）。
let draftSent = false

/** 标题变化才推送（幂等，避免重复消息）。 */
function applyTitle(summary) {
  const title = hasSummary(summary) ? String(summary).trim() : defaultTitle()
  if (title === lastTitle) return
  lastTitle = title
  mq.emit(EventNames.guiWindowSetTitle, { title })
}

/** 读会话摘要 + `kind`（同一次 data-session-get；读取失败 → 回落缺省标题、按普通会话处理）。 */
async function refreshTitle() {
  try {
    const data = await getSession(props.sessionId)
    sessionKind.value = (data && data.kind) || ''
    applyTitle(data && data.title)
  } catch (e) {
    console.warn('[ChatOnlyView] load session title failed:', e)
    applyTitle('')
  } finally {
    kindLoaded.value = true
    // Ask 中心「聊一聊」（2026-11-04）：URL `draft` → ChatPanel/InputBox 已随 kindLoaded 渲染后
    // 注入输入框（可编辑、不自动发送）。群聊展示板无输入框 → 忽略。
    if (props.draft && !draftSent && !isGroupChat.value) {
      draftSent = true
      nextTick(() => setTimeout(() => mq.emit(EventNames.chatInsertText, { text: props.draft }), 0))
    }
  }
}

// 摘要变化来源：会话列表刷新 / 本会话首次落库 / 本轮结束（标题可能就绪）→ 重读比对。
const TITLE_REFRESH_EVENTS = [
  EventNames.sessionRefresh,
  EventNames.sessionNew,
  EventNames.llmComplete,
]

const _unsubs = []

onMounted(() => {
  // G-105：URL 带 dialog-id → 先预置 session→dialog 备忘（幂等），再发首条 data-session-get；
  // 之后本窗所有 sessionReq（get/history/title 等）自动携带 dialog_id，不触发反查自愈。
  if (props.dialogId) seedDialog(props.sessionId, props.dialogId)
  refreshTitle()
  for (const ev of TITLE_REFRESH_EVENTS) {
    _unsubs.push(mq.on(ev, (d) => {
      if (ev === EventNames.sessionNew && d && d.session_id && d.session_id !== props.sessionId) return
      refreshTitle()
    }))
  }
  // 会话标题变更**下行广播**（61 §3.2 · G-48 ⑦ / #12）：主窗侧改本会话标题 → 本对话窗
  // 标题跟随。**不带 instance_id → 全局**（本窗是另一 instance，故也能收到）；`session_id`
  // 等于本窗绑定的会话才应用（其它会话改名不波及本窗）；载荷直接携带新标题 → 不再往返
  // `data-session-get`。无状态逻辑，故沿用本文件既有的 `mq.on` 订阅（不引入 `watch`）。
  _unsubs.push(mq.on(EventNames.sessionTitleChanged, (d) => {
    if (!d || d.session_id !== props.sessionId) return
    applyTitle(d.title)
  }))
})

onUnmounted(() => {
  _unsubs.forEach(fn => fn())
  _unsubs.length = 0
})
</script>

<style scoped>
.chat-only-view {
  height: 100vh;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--bg-primary);
  color: var(--text-primary);
}
/* 会话类型（`kind`）就绪前的空载（一次性 data-session-get；避免 ChatPanel/群聊展示板双挂载闪烁） */
.chat-only-loading {
  flex: 1;
  min-height: 0;
}
</style>
