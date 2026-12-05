<template>
  <div class="panel-inner">
    <!-- 标题条：主窗口 = 完整（标题/会话号/新建会话/新建对话窗口/场景 Tag）；
         纯对话窗口（chatOnly）= **精简**：只保留**场景 Tag** —— 它是该窗口唯一的场景切换入口（2026-09-26 用户裁决 c）；
         窗口控件（最小化/最大化/关闭）由宿主原生标题栏承担，不在页面内画（WIN-018）。
         单聊（`kind ∈ {sub_chat, group_chat}`，F1）：**固定参数** → 隐藏场景切换入口；
         此类窗口只可能是 chatOnly（子聊天不进主窗口）→ 整个精简标题条一并隐藏（不留空条）。 -->
    <div v-if="!chatOnly || !fixedParams" class="panel-header" :class="{ 'panel-header-mini': chatOnly }">
      <template v-if="!chatOnly">
        <Icon name="chat-dot-square" />
        <span>{{ $t('common.main_chat') }}</span>
        <span
          v-if="currentSessionId"
          class="chat-session-tag"
          :title="currentSessionId"
          style="cursor:pointer"
          v-mq:[EventNames.chatCopySessionId].click
        >#{{ currentSessionId.slice(0, 8) }}</span>
        <Button text class="new-session-btn icon-btn" v-mq:[EventNames.sessionChanged].emit="{ session_id: null }" :title="$t('common.new_session')">
          <Icon name="circle-plus" color="#555" />
        </Button>
        <!-- T-1「新建对话窗口」：**仅主窗口**可见（对话窗口内不设该入口，24 §6.4 / MW-T28）。
             目标 = **新会话**（session_id 由前端分配）；达上限（≤5 个独立对话窗口）→ 置灰。 -->
        <Button
          text
          class="new-chat-window-btn icon-btn"
          :disabled="atLimit"
          :title="atLimit ? $t('chat.chat_window_limit') : $t('chat.new_chat_window')"
          @click="handleNewChatWindow"
        >
          <Icon name="new-window" :size="14" :color="atLimit ? '#bbb' : '#555'" />
        </Button>
        <div class="header-spacer" />
      </template>
      <!-- 会话内查找（CHAT-028）：标题条放大镜入口（主窗口 / 纯对话窗口共用）；
           标题条被隐藏的窗口形态（chatOnly + 固定参数会话）由 SessionFindBar 自带启动器提供入口。 -->
      <Button
        text
        class="icon-btn session-find-toggle"
        :title="$t('chatSearch.placeholder')"
        @click="toggleFind"
      >
        <Icon name="search" :size="14" :color="findOpen ? '#1890ff' : '#555'" />
      </Button>
      <!-- 场景切换入口：单聊（F1）为**固定参数会话** → 隐藏（服务端亦以会话参数为准，双保险 §6 E4） -->
      <Popover v-if="!fixedParams" placement="bottom-end" :width="160">
        <template #reference>
          <!-- 未选场景 = **通用模式**（合法态，非错误）：中性色，不用 danger（2026-09-26 用户裁决） -->
          <Tag size="small" type="info" style="cursor:pointer">
            {{ activeScenarioLabel }}
          </Tag>
        </template>
        <div class="popover-list">
          <!-- 通用场景（下拉固定首项）：选中 = 关闭场景 → 走「无场景」通用模式（不注入场景层）。
               可点 ★ 设为默认（写入 defaultScenario 保留值），重开/重启后仍为通用。 -->
          <div
            class="popover-item scenario-item"
            :class="{ active: !activeScenarioId }"
          >
            <span
              class="scenario-item-name"
              v-mq:[EventNames.scenarioSelect].click="{ id: '' }"
            >{{ $t('chat.general_scenario') }}</span>
            <span
              class="scenario-item-star"
              :class="{ on: defaultScenarioId === GENERAL_SCENARIO }"
              :title="$t('config.setDefaultScenario')"
              v-mq:[EventNames.scenarioSetDefault].stop.click="{ id: GENERAL_SCENARIO }"
            ><Icon name="star-filled" :size="12" /></span>
          </div>
          <div
            v-for="s in scenarioOptions"
            :key="s.id"
            class="popover-item scenario-item"
            :class="{ active: activeScenarioId === s.id }"
          >
            <span
              class="scenario-item-name"
              v-mq:[EventNames.scenarioSelect].click="{ id: s.id }"
            >{{ scenarioLabel(s) }}</span>
            <span
              class="scenario-item-star"
              :class="{ on: defaultScenarioId === s.id }"
              :title="$t('config.setDefaultScenario')"
              v-mq:[EventNames.scenarioSetDefault].stop.click="{ id: s.id }"
            ><Icon name="star-filled" :size="12" /></span>
          </div>
        </div>
      </Popover>
    </div>
    <div class="chat-panel">
    <!-- 会话内查找条（CHAT-028）：消息区**上方独立一行**（不占消息滚动区）；
         主窗口由标题条放大镜打开；标题条被隐藏时（chatOnly + 固定参数会话）由自带启动器打开。 -->
    <SessionFindBar
      v-if="findOpen || headerHidden"
      :open="findOpen"
      :show-launcher="headerHidden"
      :query="findQuery"
      :total="findTotal"
      :index="findIndex"
      :loading="findLoading"
      :searched="findSearched"
      :error-hint="findErrorHint"
      :older-hint="findOlderHint"
      @open="openFind"
      @input="onFindInput"
      @prev="findPrev"
      @next="findNext"
      @close="closeFind"
    />
    <MessageList
      ref="messageListRef"
      :session-id="currentSessionId"
      :work-dir="workDir"
      :data-dir="dataDir"
      :find-text="findQuery"
      :find-active-id="findActiveId"
      :active="active"
      :follow-selection="followSelection"
      direction="right"
    />

    <!-- 发送失败后的可行动提示（口径 2026-09-20：本回合失败即提示，不限「未配置」）：非常驻，仅该次失败后出现；CTA 直达「设置 → LLM」。
         非阻塞（不弹模态、不阻断编辑）；同一次失败只提示一次（见 onLlmCompleteHint）；配置一变化即消失（useLLMSetup 回调）。 -->
    <!-- 可见重试中间态（RETRY-1，2026-10-17）：后端每次失败重发前发 session-retry（前端 llm-retry）
         → 这里显示「正在重试 n/N（等待 s 秒）」；**不落错误消息、不进聊天流**；成功即消失。 -->
    <div v-if="retryText" class="llm-fail-hint llm-retry-hint">
      <span class="llm-fail-text">{{ retryText }}</span>
    </div>
    <!-- 语义级中断（RETRY-2）：已输出内容后中断 / length 截断 → 「服务器错误，是否继续。」+ 链接。
         「继续」点击 = 按正常发送路径发一条 continueText 用户消息（同时取消后端自动续写）。 -->
    <div v-if="interrupted" class="llm-fail-hint llm-interrupted-hint">
      <span class="llm-fail-text">{{ $t('chat.llm_interrupted') }}</span>
      <button type="button" class="llm-fail-cta" @click="onInterruptedContinue">{{ $t('chat.continue_link') }}</button>
    </div>
    <!-- 恢复（resume ≠ continue，2026-12-01）：仅异常中断（断网/强制退出）且有被中断的工具的主会话。
         预演阶段显示 processed/total（长工具不静默等待）；点击 = llm-resume（服务端异步预演 + 同 turn 续跑）。 -->
    <div v-if="messageListRef?.resumeState === 'running'" class="llm-fail-hint llm-resume-hint">
      <span class="llm-fail-text">
        {{ messageListRef?.resumePhase === 'llm'
          ? $t('chat.resuming_llm')
          : messageListRef?.resumeTotal
            ? $t('chat.resuming', { done: messageListRef?.resumeProcessed || 0, total: messageListRef.resumeTotal })
            : $t('chat.resuming_start') }}
      </span>
    </div>
    <div v-else-if="messageListRef?.resumeAvailable" class="llm-fail-hint llm-resume-hint">
      <span class="llm-fail-text">{{ $t('chat.resume_hint') }}</span>
      <button type="button" class="llm-fail-cta" @click="messageListRef?.resumeSession()">{{ $t('chat.resume_action') }}</button>
    </div>
    <!-- 终态错误：**唯一错误呈现面**（ERRUX-1，2026-10-17）。聊天流内不再渲染错误气泡；
         本提示条 = 摘要（人话分类）+ retry 次数 +「查看错误信息」（展开原始错误全文）+ 可选 CTA。
         终态判据：llm-complete{status:error, retry_wait_ms=0}（中间态走上方 llm-retry）。 -->
    <div v-if="llmFail" class="llm-fail-hint llm-error-hint">
      <span class="llm-fail-text">
        {{ $t(llmFail.key, llmFail.params) }}
        <span class="llm-fail-retry">{{ $t('chat.retry_count_label', { n: llmFail.attempt, max: llmFail.count }) }}</span>
      </span>
      <button
        type="button"
        class="llm-fail-cta llm-fail-detail-toggle"
        @click="llmFailDetailOpen = !llmFailDetailOpen"
      >{{ llmFailDetailOpen ? $t('chat.error_detail_hide') : $t('chat.error_detail_toggle') }}</button>
      <button
        v-if="llmSetupFailed"
        type="button"
        class="llm-fail-cta"
        v-mq:[EventNames.previewTabOpen].click="{ kind: 'settings-llm' }"
      >{{ $t('chat.llm_setup_failed_cta') }}</button>
      <pre v-if="llmFailDetailOpen" class="force-wrap llm-fail-raw">{{ llmFail.raw }}</pre>
      <!-- 可行动说明（本回合失败即提示；与既有 CTA 同一 i18n）——仅在需要去配置时追加一行 -->
      <span v-if="llmSetupFailed" class="llm-fail-setup">{{ $t('chat.llm_setup_failed_hint') }}</span>
    </div>
    <!-- 继续/重试操作区（输入区上方，**左对齐**）：turn 未完成 →"继续"（**文本按钮**）；存在中断工具 →"重试"；空回复提示。
         显示条件（A7，2026-09-24 用户口径）：正常回复后不显示 / 会话进行中（isLoading）不显示 —— 仅"需要继续"时出现。 -->
    <div
      v-if="!messageListRef?.resumeAvailable && messageListRef?.resumeState !== 'running' && (messageListRef?.showContinue || messageListRef?.lastInterruptedPair || messageListRef?.emptyReplyHint || turnOutcomeText) && (!messageListRef?.isLoading || messageListRef?.turnOutcome === 'stopping')"
      class="turn-actions"
    >
      <!-- 终态文案：取消 / 断链中断 / 截断 分开表达（不再合并成同一种观感） -->
      <span v-if="turnOutcomeText" class="turn-outcome">
        <Icon :name="turnOutcomeIcon" :size="12" />
        {{ turnOutcomeText }}
      </span>
      <span v-if="messageListRef?.emptyReplyHint" class="empty-reply-hint">{{ $t('chat.empty_reply') }}</span>
      <Button v-if="messageListRef?.showContinue" text size="small" class="continue-btn" v-mq:[EventNames.chatContinue].click>
        {{ $t('common.continue') }}
      </Button>
      <Button v-if="messageListRef?.lastInterruptedPair" class="retry-tool-btn" @click="messageListRef?.onRetryToolClick()">
        {{ $t('chat.retry_tool') }}
      </Button>
    </div>
    <div v-if="taskProgress" class="task-progress-bar">{{ taskProgress }}</div>
    <div v-if="compressing" class="compress-progress-bar">{{ $t('chat.compressing') }}</div>
    <!-- 子聊天状态条（F3/F4/F6/F7；§3.4.5）：输入框**上方**常驻；子聊天窗口内另承载常驻「结束」。
         `:key` = 会话 → 会话切换即重挂（重新按父会话取数 + 归零展开态），不引入 watch。 -->
    <SubChatBar
      :key="currentSessionId || 'none'"
      :session-id="currentSessionId || ''"
      :kind="sessionKind"
      :lifecycle="sessionLifecycle"
      @finish="handleSubChatFinish"
      @child-closed="handleSubChatChildClosed"
    />
    <!-- F9：`lifecycle == finished` 的子聊天窗口**只读**（不渲染输入框；终态稳定，不"悄悄复活"） -->
    <InputBox
      v-if="!subChatReadOnly"
      @send="handleSend"
      @cancel="handleCancel"
      @open-config="onUsageOpenConfig"
      :loading="isLoading"
      :queue-count="queueCount"
      :queue-items="queueItems"
      :usage="sessionUsage"
    >
      <template #controls>
        <!-- F1/E4：固定参数会话（sub_chat / group_chat）→ LLM 选择入口**不可用**（服务端以会话行
             为准，前端不再提供切换入口，与场景 Tag 同款双保险）。 -->
        <Tag v-if="fixedParams" type="info" class="fixed-llm-tag" :title="$t('chat.fixed_params')">
          {{ selectedLLMLabel }}
        </Tag>
        <Popover v-else placement="top-end" :width="160">
          <template #reference>
            <Tag type="info" style="cursor:pointer">
              {{ selectedLLMLabel }}
            </Tag>
          </template>
          <div class="popover-list">
            <div
              v-for="(opt, i) in llmOptions"
              :key="opt.value + '#' + i"
              class="popover-item llm-item"
              :class="{ active: selectedLLM === opt.value }"
              @click="onPickLLM(opt)"
            >
              <span class="llm-item-name">{{ opt.label }}</span>
            </div>
          </div>
        </Popover>
        <Button
          text
          class="icon-btn"
          :title="$t('chat.thinking_mode')"
          v-mq:[EventNames.chatToggleThink].click
        >
          <Icon name="think" :size="14" :color="thinkEnabled ? '#1890ff' : '#999'" />
        </Button>
        <Button
          text
          class="icon-btn"
          :title="$t('chat.effort') + ': ' + effortLevel"
          v-mq:[EventNames.chatToggleEffort].click
        >
          <Icon name="effort" :size="14" :color="effortLevel === 'max' ? '#1890ff' : '#999'" />
        </Button>
        <!-- 截图按钮：隐藏本窗口 → GDI 全屏截图 → 附件（与粘贴/拖入图片同一链路）。
             仅在所选 LLM 声明「图形」（vision）能力时可用（否则禁用 + 说明 tooltip）。 -->
        <Button
          text
          class="icon-btn"
          :title="canScreenshot ? $t('chat.screenshot') : $t('chat.screenshot_no_vision')"
          :loading="screenshotting"
          :disabled="!canScreenshot"
          v-mq:[EventNames.chatScreenshot].click
        >
          <Icon name="screenshot" :size="14" :color="screenshotting ? '#1890ff' : '#999'" />
        </Button>
      </template>
    </InputBox>

    <!-- 截图模式：全屏预览 overlay（拖拽选区域裁剪） -->
    <ScreenshotOverlay
      v-if="screenshotImage"
      :image="screenshotImage"
      @done="onScreenshotDone"
      @cancel="closeScreenshot"
    />
  </div>
  </div>
</template>

<script setup>
import { ref, computed, nextTick, onMounted, onUnmounted } from 'vue'
import { storeToRefs } from 'pinia'
import { useI18n } from 'vue-i18n'

import { getLatestSessionID, getSession, getActiveSessionID, setActiveSessionID } from '../../api/session'
import { getUserConfig, saveUserConfig } from '../../api/config'
import { getScenarioList } from '../../api/scenario'
import { newSessionId } from '../../api/chat'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../../events/event-names'
import { MsgTopics, GuiUploadKeys, SubchatOpenedKeys, SubchatStateKeys } from '../../events/msgkeys'
import { captureWindow } from '../../utils/guiAsync'
import MessageList from './MessageList.vue'
import InputBox from './InputBox.vue'
import ScreenshotOverlay from './ScreenshotOverlay.vue'
import SubChatBar from './SubChatBar.vue'
import SessionFindBar from './SessionFindBar.vue'
import Icon from '@ckfw/components/icon/Icon.vue'
import { Button, Tag, Popover, message } from '@ckfw/components/ui/index.js'
import { useTaskView } from '../../composables/useTaskView'
import { sendQueue } from '../../composables/useSendQueue'
import { useChatWindows } from '../../composables/useChatWindows'
import { finishSubChat } from '../../composables/useSubChats'
import { isSubChatKind } from '../../utils/subchat.js'
import { useLLMSetup } from '../../composables/useLLMSetup'
import { useUserConfig } from '../../composables/useUserConfig'
import { useCompressStatus } from '../../composables/useCompressStatus'
import { useQueueStatus } from '../../composables/useQueueStatus'
import { needsLLMConfigHint } from '../../utils/llmSetup'
import { pluginFailureText } from '../../../packages/plugin-ui/src/pluginNotice.js'
import { classifyError } from '../../utils/errorMessage'
import { useSelectionStore } from '../../stores/selection'
import { useSessionStatusStore } from '../../stores/sessionStatus'
import { seedSessionScope } from '../../api/session'
import { useSessionSearch } from '../../composables/useSessionSearch'
import { useLlmUsage } from '../../composables/useLlmUsage'

const { t, te } = useI18n()

// 纯对话窗口适配（24 §6.2 / WIN-018）：
//   - `chatOnly=true` → 绑定 URL 传下来的 `sessionId`（**不切换会话**、不读/不写活动会话）；
//   - 主窗口（默认）→ 沿用既有「活动会话 / 最近会话」启动语义。
const props = defineProps({
  /** 绑定会话（对话窗口 = URL 的 session-id；主窗口不传）。 */
  sessionId: { type: String, default: '' },
  /** 是否纯对话窗口（隐藏 T-1 与「新建会话」等会话切换入口）。 */
  chatOnly: { type: Boolean, default: false },
  /** 项目作用域（一个窗口多个 workdir）：绑定模式下会话由父级页签提供。 */
  workDir: { type: String, default: '' },
  dataDir: { type: String, default: '' },
  /** 绑定模式：不读写全局 selection，会话固定为 props.sessionId。 */
  bound: { type: Boolean, default: false },
  /** 是否当前可见实例（多 ChatPanel LRU）：只有可见实例声明活动会话。 */
  active: { type: Boolean, default: true },
  /** 是否跟随全局 session-changed（页签绑定面板传 false）。 */
  followSelection: { type: Boolean, default: true },
})

// T-1 入口：新建对话窗口（仅主窗口；达上限置灰）—— 状态来自共享的 useChatWindows 单例。
// `openChat` 另供单聊 F2（`subchat-opened` 自动开窗）复用。
const { atLimit, openNewChatWindow, openChat } = useChatWindows()

const boundSessionId = props.sessionId || ''

// 当前主会话 = **跨 view 共享状态**（唯一真相源 = selection store，UILAYOUT-1 §3.7 P2③）：
// 本组件只读（storeToRefs 派生），写入一律经 store action —— 原组件内 `currentSessionId` ref
// 已删（与 SessionTree / 会话面板的双源已消除）。会话切换仍由既有 mq 主题表达。
const selection = useSelectionStore()
const { activeSession } = storeToRefs(selection)
const currentSessionId = computed(() => props.bound || props.chatOnly
  ? (props.sessionId || boundSessionId || null)
  : (activeSession.value.sessionId || null))
const messageListRef = ref(null)
// 轮次终态文案（MessageList 暴露 turnOutcome）：stopping / cancelled / interrupted / incomplete
const turnOutcomeText = computed(() => {
  switch (messageListRef.value?.turnOutcome) {
    case 'stopping': return t('chat.turn_stopping')
    case 'cancelled': return t('chat.turn_cancelled')
    case 'interrupted': return t('chat.turn_interrupted')
    case 'incomplete': return t('chat.turn_incomplete')
    default: return ''
  }
})
const turnOutcomeIcon = computed(() => {
  switch (messageListRef.value?.turnOutcome) {
    case 'stopping': return 'loading'
    case 'cancelled': return 'stop'
    case 'interrupted': return 'refresh'
    case 'incomplete': return 'warning-filled'
    default: return 'info'
  }
})
const isInitializing = ref(true) // prevent rapid sends before initSession completes

// ── 单聊（子聊天）会话元信息（F1 / F9）──
// 本窗口绑定会话的 `kind` / `lifecycle`：来源 = `data-session-get`（会话行初值）+
// `subchat-state`（实时变更）。`kind ∈ {sub_chat, group_chat}` = **固定参数**会话（F1 隐藏
// 场景切换入口）；`lifecycle == finished` = **终态只读**（F9 不渲染输入框）。
const sessionKind = ref('')
const sessionLifecycle = ref('')
const fixedParams = computed(() => isSubChatKind(sessionKind.value))
const subChatReadOnly = computed(() => fixedParams.value && sessionLifecycle.value === 'finished')

// ── 会话内查找（CHAT-028，2026-11-01）──
// 状态逻辑在 composables/useSessionSearch（禁止 watch：全部由 UI 事件/方法调用驱动）；
// 消息面 = 61 §1 `vfts.session.query`（hits 已按 ts 升序）；定位/向上翻页由 MessageList
// 暴露的 revealMessage 完成（最多 5 页，超出 → 查找条内「该命中较早」提示）。
async function revealHit(hit, maxPages) {
  const list = messageListRef.value
  const mid = hit && hit.message_id
  if (!list || !mid) return { found: false, pages: 0 }
  return list.revealMessage(mid, maxPages)
}

const {
  open: findOpen,
  query: findQuery,
  index: findIndex,
  loading: findLoading,
  searched: findSearched,
  errorHint: findErrorHint,
  olderHint: findOlderHint,
  total: findTotal,
  activeHit: findActiveHit,
  openBar: openFind,
  close: closeFind,
  onInput: onFindInput,
  next: findNext,
  prev: findPrev,
} = useSessionSearch({ sessionId: () => currentSessionId.value, reveal: revealHit })

// 当前命中消息 id → MessageList/MessageItem 高亮用（空 = 无当前命中）
const findActiveId = computed(() => (findActiveHit.value && findActiveHit.value.message_id) || '')
// 标题条被隐藏（chatOnly + 固定参数会话）→ 查找入口由 SessionFindBar 自带启动器承担
const headerHidden = computed(() => props.chatOnly && fixedParams.value)

function toggleFind() {
  if (findOpen.value) closeFind()
  else openFind()
}

// ── 发送失败后的可行动提示（问题 A，口径变更 2026-09-20）──
// 原「无可用 LLM → 聊天区常驻引导」已移除；改为**发送失败时**才提示（非常驻 UI）。
// 口径：**兜底可用**（D-30 后 = router 内置兜底 echo，无可用 provider 时启用；此前 = 内置项
// `echo`）→ 不以「usr llms 是否为空」作门槛，改为**本回合失败即提示**（`needsLLMConfigHint`，
// 空回复除外）；提示文案同时覆盖「未配置可用 LLM」与「当前 provider 调用失败」两种情形（同一 CTA）。
const llmSetupFailed = ref(false) // 「去配置 LLM」CTA 是否可见（随终态错误提示条一起出现）
let llmSetupHintKey = ''          // 已提示过的失败标识（turn id）：同一次失败只提示一次
// ── 错误呈现（ERRUX-1，2026-10-17）：**唯一错误面 = 本提示条**（聊天流内不再渲染错误气泡）──
// retryText = 重试中间态（RETRY-1，session-retry → 前端 llm-retry）；llmFail = 终态错误
//（status=error 且非 EMPTY_REPLY；含人话分类 key/params、原始错误全文、真实 retry 计数）。
const retryText = ref('')
// 重试倒计时（2026-10-23，纯前端体验层）：session-retry 只给一次性 retry_wait_ms，
// 前端按该值本地逐秒递减显示（1s 定时器，上限由 retry_wait_ms 决定；到 0 停在 0，
// 等下一次 session-retry 重置或 llm-complete 终态收起）。契约不变（不新增消息/payload）。
let retryCountdownTimer = null
let retryAttempt = 0
let retryMax = 0
let retryWaitLeft = 0

function renderRetryText() {
  retryText.value = t('chat.llm_retry', { attempt: retryAttempt, max: retryMax, wait: retryWaitLeft })
}

function stopRetryCountdown() {
  if (retryCountdownTimer) {
    clearInterval(retryCountdownTimer)
    retryCountdownTimer = null
  }
}

function startRetryCountdown(attempt, maxRetries, waitSec) {
  stopRetryCountdown()
  retryAttempt = attempt
  retryMax = maxRetries
  retryWaitLeft = Math.max(0, Math.round(Number(waitSec) || 0))
  renderRetryText()
  if (retryWaitLeft <= 0) return
  retryCountdownTimer = setInterval(() => {
    retryWaitLeft = Math.max(0, retryWaitLeft - 1)
    renderRetryText()
    if (retryWaitLeft === 0) stopRetryCountdown()
  }, 1000)
}
// interrupted = 语义级中断提示（RETRY-2，llm-interrupted）：{code, message, delayMs}；
// 点击「继续」= 发一条 continueText 用户消息（正常发送路径 → 后端收到后取消自动续写）。
const interrupted = ref(null)
const llmFail = ref(null)
const llmFailDetailOpen = ref(false)

// useLLMSetup：订阅既有配置刷新（data-user-config-refresh + IDE config-refresh），
// 配置一变化（用户在设置页配好 LLM / 改了 provider）→ **提示立即消失**（不必等下一次发送）。
useLLMSetup(() => { llmSetupFailed.value = false })

// 上下文用量环：状态订阅（每 step 的估算/真实 token，按会话保存）；输入框下方渲染。
// `sessionUsage`（分母回落口径）定义在 LLM 控件之后（依赖 llmList / selectedLLM）。
const { usageOf } = useLlmUsage()

// clearFailHint 收起本轮的可见重试 / 终态错误提示（新一次发送、会话切换、成功终态）。
function clearFailHint() {
  stopRetryCountdown()
  retryText.value = ''
  interrupted.value = null
  llmFail.value = null
  llmFailDetailOpen.value = false
  llmSetupFailed.value = false
}

// llm-complete 终态 → 下方提示条（唯一错误面）：
//   ① 成功/取消：清掉重试进度与错误提示（不残留）；
//   ② error（非 EMPTY_REPLY）：错误摘要（人话分类）+ 原始错误全文 + 真实 retry 计数；
//   ③ EMPTY_REPLY：沿用既有「空回复」提示 +「继续」（不在本提示条重复）。
function onLlmCompleteHint(d) {
  const sid = currentSessionId.value
  const es = d && (d.session || d.session_id)
  if (sid && es && es !== sid) return
  stopRetryCountdown() // 终态到达：停止倒计时（避免已收起的提示条继续跑定时器）
  retryText.value = '' // 终态到达：重试中间态一律收起（成功也不残留）
  interrupted.value = null // 终态到达：中断提示一并收起（后续由 llm-complete 错误提示接管）
  if (!d || d.status !== 'error') {
    llmFail.value = null
    llmFailDetailOpen.value = false
    llmSetupFailed.value = false
    return
  }
  if (d.code === 'EMPTY_REPLY') {
    llmFail.value = null
    llmFailDetailOpen.value = false
    return
  }
  const cls = classifyError({ message: d.message, code: d.code })
  llmFail.value = {
    key: cls.key,
    params: cls.params,
    raw: (d.message || '').trim() || cls.detail || d.code || '',
    // RETRY-1：真实计数（session-complete 携带；0/0 = 未重试）
    attempt: Number(d.retry_attempt) || 0,
    count: Number(d.retry_count) || 0,
  }
  llmFailDetailOpen.value = false
  if (!needsLLMConfigHint(d)) return
  const key = (d && (d.turn || d.turn_id)) || ''
  if (key && key === llmSetupHintKey) return // 同一次失败（同 turn）不再重复提示
  llmSetupHintKey = key
  llmSetupFailed.value = true
}

// ── TaskView：会话切换时刷新任务快照 ──
const { refresh: refreshTasks } = useTaskView()

// ── Scenario selector (moved from MainLayout) ──
const activeScenarioId = ref(null)
const scenarioOptions = ref([])
const scenarioPopoverVisible = ref(false)
// 用户配置的"默认选中场景"（defaultScenario = 场景目录名/key；空=未配置 → 回退列表第一个）。
// GENERAL_SCENARIO = 保留值：默认选中「通用场景」（无场景/通用模式）——与"未配置"区分开，
// 否则"显式选通用"会被 loadScenarioOptions 当作未配置而自动选中第一个场景。
const GENERAL_SCENARIO = '__general__'
// 与内置"默认场景"（目录 default）区分：这里是"启动默认选中哪个场景"。
const defaultScenarioId = ref('')

// 未选场景 = **通用模式**（仅全局层提示词 + 全量 hot 工具），是**合法态**（25 §3）；
// UI 文案 = 「通用场景」（下拉固定首项，2026-09-26）——不显示「选择场景」。
const activeScenarioLabel = computed(() => {
  if (!activeScenarioId.value) return t('chat.general_scenario')
  const found = scenarioOptions.value.find(s => s.id === activeScenarioId.value)
  return found ? scenarioLabel(found) : t('chat.general_scenario')
})

// 场景显示名：**统一标注级别**（P5，2026-10-01；原仅同名跨级并存时加后缀）
function scenarioLabel(s) {
  if (!s) return ''
  const n = s.name || s.id
  return `${n} -${t('scenario.level.' + (s.level || 'user'))}`
}

async function loadScenarioOptions() {
  try {
    // data-scenario-list 消息面（20-gui），替代 GetScenarioList RPC
    const res = await getScenarioList()
    scenarioOptions.value = res.scenarios || []
    // 默认选中：当前有效则保持；否则优先"用户配置的默认场景"（defaultScenario），
    // 未配置/已删除则回退列表第一个（与后端 resolveScenario(0) 语义一致）。
    // 例外：defaultScenario = GENERAL_SCENARIO（显式选「通用场景」）→ 保持通用，不自动选场景。
    const currentValid = activeScenarioId.value && scenarioOptions.value.some(s => s.id === activeScenarioId.value)
    if (!currentValid) {
      if (defaultScenarioId.value === GENERAL_SCENARIO) {
        activeScenarioId.value = null
      } else {
        const def = scenarioOptions.value.find(s => s.id === defaultScenarioId.value)
        activeScenarioId.value = def ? def.id : (scenarioOptions.value[0]?.id || null)
      }
    }
  } catch (e) {
    console.error('[ChatPanel] Failed to load scenarios:', e)
    scenarioOptions.value = []
  }
}

// 设为"默认选中场景"（defaultScenario）：保存到用户配置 → 更新星标 → 立即选中。
// id = GENERAL_SCENARIO 时为「通用场景」（保留值）：默认选中通用 → activeScenarioId 置空。
async function setDefaultScenario(id) {
  if (!id) return
  const general = id === GENERAL_SCENARIO
  try {
    await saveUserConfig({ defaultScenario: general ? GENERAL_SCENARIO : id })
    defaultScenarioId.value = general ? GENERAL_SCENARIO : id
    activeScenarioId.value = general ? null : id
    message.success(t('config.defaultScenarioSet'))
  } catch (e) {
    console.warn('[ChatPanel] set default scenario failed:', e)
    message.error(String((e && e.message) || e))
  }
}

function selectScenario(id) {
  // 空 id = 下拉首项「通用场景」→ 归一为 null（无场景，走通用模式）
  activeScenarioId.value = id || null
}

// ── Scroll helpers (exposed to parent) ──
function scrollTop() {
  messageListRef.value?.scrollTop()
}
function scrollBottom() {
  messageListRef.value?.scrollBottom()
}
defineExpose({ scrollTop, scrollBottom })

// ── LLM controls ──
const llmList = ref([]) // usr llms（data-user-config-load，可编辑）
const selectedLLM = ref('')
// auto 档位调度保留名（D-65）：首次解析到默认 LLM，可重试失败后在同档次候选间切换。
const AUTO_LLM = 'auto'
// 默认 LLM（usr defaultLLM 解析结果）：auto 选中项的能力判定（截图门控）跟随它。
const defaultLLMName = ref('')
const thinkEnabled = ref(true)
const effortLevel = ref('high')
const screenshotting = ref(false) // 截图进行中（按钮 loading）
// 截图模式：全屏预览 overlay（截图 dataURL，非空 = 截图模式）
const screenshotImage = ref('')
async function onScreenshotDone(dataUrl) {
  try {
    // gui.upload（61-消息一览 §1）：server 落盘到 <数据根>/screenshot/<name>，result 只回 name。
    const env = await mq.emit(MsgTopics.guiUpload, { name: 'screenshot.png', data: dataUrl, kind: 'image', dir: 'screenshot' })
    const res = env && env.backend && env.backend.result
    const saved = res && res[GuiUploadKeys.name]
    if (saved) {
      // 引用 = 相对数据根的 `screenshot/<name>`（server 决定落盘位置，见 61 §1）。
      mq.emit(EventNames.chatInsertAttachment, {
        kind: 'image',
        name: t('chat.screenshot'),
        ref: 'screenshot/' + saved,
        url: dataUrl, // 本地预览缩略图
      })
    }
  } catch (e) {
    // 上传失败必须可见（调试日志保留）
    console.warn('[ChatPanel] screenshot upload failed:', e)
    message.error(t('chat.screenshot_failed'))
  } finally {
    screenshotImage.value = ''
  }
}
function closeScreenshot() {
  screenshotImage.value = ''
}
const llmPopoverVisible = ref(false)

// LLM 选项列表 = usr llms 记录（value/label = provider name，发给 llm-start.llm）。
// 前置固定 `auto` 选项（D-65 档位调度保留名：首次 = 默认 LLM，可重试失败后同档切换）。
const llmOptions = computed(() => [
  { value: AUTO_LLM, label: t('chat.auto_llm'), kind: 'auto', model: '' },
  ...llmList.value.map(l => ({ value: l.name || '', label: l.name || '', kind: 'user', model: l.model || '' })),
])

// 选中项 → llm-start.llm 传值（provider name）。
function selectedLLMPayloadName() {
  return selectedLLM.value
}

const selectedLLMLabel = computed(() => {
  const opt = llmOptions.value.find(o => o.value === selectedLLM.value)
  return opt ? opt.label : t('chat.default_llm')
})

// 模型能力（usr llms 记录的 capabilities；未声明 → 空数组）。选中 auto 时跟随默认 LLM。
const selectedLLMCaps = computed(() => {
  const name = selectedLLM.value === AUTO_LLM ? defaultLLMName.value : selectedLLM.value
  const rec = llmList.value.find(l => (l.name || '') === name)
  return rec && Array.isArray(rec.capabilities) ? rec.capabilities : []
})
// 截图前提 = 所选 LLM 声明「图形」（vision）能力；未声明 → 按钮禁用（不静默失败）
const canScreenshot = computed(() => selectedLLMCaps.value.includes('vision'))

// 选择 LLM（本组件选择器）：更新选中态 + 广播当前 LLM（MessageList 的 currentLlm / 待发送队列跟随）。
// 广播值 = llm-start.llm 的 provider name。
function onPickLLM(opt) {
  selectLLM(opt.value)
  mq.emit(EventNames.chatSelectLlm, { name: selectedLLMPayloadName() })
}

function selectLLM(name) {
  selectedLLM.value = name
  llmPopoverVisible.value = false
}

// 上下文环的展示状态：分母优先用该次调用随事件下发的上限；事件缺省（旧服务端 / 恢复轮）→
// 回落到当前 LLM 配置（用户补配 maxContextToken 后无需等下一轮即可恢复显示）。
const sessionUsage = computed(() => {
  const u = usageOf(currentSessionId.value)
  if (!u) return null
  if (Number(u.max_context_token) > 0) return u
  const names = [
    String(u.llm || '').trim(),
    selectedLLM.value === AUTO_LLM ? defaultLLMName.value : selectedLLM.value,
    defaultLLMName.value,
  ]
  const rec = names
    .map(n => llmList.value.find(l => (l.name || '') === n))
    .find(Boolean)
  if (!rec) return u
  return {
    ...u,
    max_context_token: Number(u.max_context_token) || Number(rec.maxContextToken) || 0,
    max_output_token: Number(u.max_output_token) || Number(rec.maxOutputToken) || 0,
  }
})

// 上下文环（maxContextToken 未配置）点击 → 打开 LLM 设置页；能定位到具体 provider 就带上名字
// （SettingsLLMPage 加载后直接打开该 LLM 的编辑框）。目标优先级 = 本轮实际 provider（usage.llm；
// auto 已解析为真实 provider）→ 当前选择 → 默认 LLM；仅下发命中 usr llms 的名字。
function onUsageOpenConfig() {
  const names = [
    sessionUsage.value && sessionUsage.value.llm,
    selectedLLMPayloadName(),
    defaultLLMName.value,
  ]
  const name = names
    .map(n => String(n || '').trim())
    .find(n => n && n !== AUTO_LLM && llmOptions.value.some(o => o.value === n)) || ''
  mq.emit(EventNames.previewTabOpen, { kind: 'settings-llm', llm: name })
}

// 点击 session id Tag → 复制完整 id（FP：悬停显示完整 id，点击复制）
async function copySessionId() {
  if (!currentSessionId.value) return
  try {
    await navigator.clipboard.writeText(currentSessionId.value)
    message.success(t('common.copied'))
  } catch (e) {
    console.warn('[ChatPanel] copy session id failed:', e)
  }
}

// T-1：新建对话窗口（**新会话**；先 session-ensure 再 open-chat，24 §6.4）。
// 失败 = 达上限（宿主 ok=false）或建会话失败 → 明确提示，不静默。
async function handleNewChatWindow() {
  if (atLimit.value) return
  const r = await openNewChatWindow()
  if (r && r.ok) return
  message.warning(t(r && r.reason === 'ensure-failed' ? 'chat.chat_window_open_failed' : 'chat.chat_window_limit'))
}

function toggleEffort() {
  effortLevel.value = effortLevel.value === 'high' ? 'max' : 'high'
}

// ── Computed loading state (from MessageList) ──
const isLoading = computed(() => messageListRef.value?.isLoading ?? false)

// ── Task progress (kept in ChatPanel for display; non-message events) ──
const taskProgress = ref('')

// ── 上下文压缩指示（OP-03）：compress-start/compress-done 驱动（会话级）──
const { isCompressing, handleNotice: handleCompressNotice } = useCompressStatus()
const compressing = computed(() => isCompressing(currentSessionId.value))

// ── 长任务状态（STB-1）：记忆提取 / 上下文压缩 → 状态栏条目 + 详情页；**不再弹 toast** ──
const { handleNotice: handleLongTaskNotice } = useQueueStatus()

// ── Tool task notifications (executor tool-notify events) ──
const pendingNotifications = ref([])
// 服务端运行态快照（sessionStatus store）：本地 isLoading 可能滞后/被其它会话终态扰动 →
// 「忙碌暂存」以**服务端在跑**为权威兜底（同一份 session-running-list）。
const sessionStatus = useSessionStatusStore()
function isBusyNow() {
  if (isLoading.value) return true
  const sid = currentSessionId.value
  return !!(sid && sessionStatus.running[sid])
}

function sendNotify(text) {
  if (!text) return
  // 仅前端提示，不再转发为 LLM 消息：LLM 已通过该工具的 tool_result 得知
  // task_id 与 running 状态，把系统通知伪装成用户消息会造成双发与上下文污染。
  message.info(text)
}

/**
 * 弹出**指定会话**的暂存通知（llm-complete 到达时调用；2026-11-30）。
 * 队列项自带入队时所属会话：别的会话终态/无法归属的终态不弹（notifications 留待其会话收尾）。
 */
function flushPendingNotifications(sid) {
  const target = String(sid || '')
  if (!target || pendingNotifications.value.length === 0) return
  const keep = []
  const send = []
  for (const it of pendingNotifications.value) {
    if (String(it.sid || '') === target) send.push(it.msg)
    else keep.push(it)
  }
  if (!send.length) return
  pendingNotifications.value = keep
  send.forEach((text) => sendNotify(text))
}

// 事件归属本窗口当前会话？`llm-complete`（及其兼容 `complete`/`error`）是**实例**级广播，
// 别的会话（后台记忆提取 / 压缩 / 另一窗口会话）收尾不得打断本会话的「忙碌暂存」语义
// —— 否则暂存通知会在本会话仍忙碌时被提前弹出（E2E S-CHAT-TOP-01 抖动根因）。
// 无会话归属（服务就绪等兼容事件）→ 视作本窗口。
function eventBelongsToCurrentSession(d) {
  const sid = String((d && (d.session || d.session_id)) || '')
  if (!sid) return true
  const cur = currentSessionId.value
  return !cur || sid === cur
}

// ── inbox 一览（2026-11-01）：显示该会话**全量** pending 项（两端共享、不按 LLM / 来源过滤）──
const queueItems = computed(() => sendQueue.allItems(currentSessionId.value || ''))
const queueCount = computed(() => queueItems.value.length)

// ── 发送消息（LLM 空闲时）──
// RETRY-2：中断提示条的「继续」= 发一条 continueText 用户消息（正常发送路径；后端收到即取消自动续写）。
const { userConfig } = useUserConfig()
async function onInterruptedContinue() {
  interrupted.value = null
  const txt = String(userConfig.value?.continueText || '继续')
  await handleSend(txt)
}
// busy 时点同一发送键 → MessageList.onMessageSend 检测 isLoading → 自动入队（不再单独「入队」按钮）。
async function handleSend(text) {
  if (!text.trim() || isInitializing.value) return
  clearFailHint() // 新一次发送：上一次的失败提示 / 重试进度不再保留（本次若失败会重新提示）
  const cfgErr = llmConfigReady()
  if (cfgErr) {
    message.warning(t(cfgErr))
    // 发送被拦截：InputBox 已同步清空 textarea，下一 tick 把用户输入写回（复用 chat-queue-restore 通道）
    nextTick(() => mq.emit(EventNames.chatQueueRestore, { text }))
    return
  }
  const sid = await ensureSessionId()
  if (!sid) return
  // Wait for next tick to ensure prop has propagated to MessageList
  await nextTick()
  mq.emit(EventNames.messageSend, buildMessagePayload(sid, text))
}

// S25 前端发送前校验 LLM 配置（35-错误处理与恢复 S25）：
// 无可选项 / 未选中任何 LLM / 选中项缺 model → 返回 i18n key 提示去配置，不发起请求
// （发送前校验，避免空配置发请求后 401/失败）。兜底由 router 承担：无可用 provider 时后端
// 仍能回话（内置 echo），失败则走 needsLLMConfigHint 提示。
// apiKey 不在此校验（配置系统本就允许空 key，本地模型无需 key；缺 key 的 401 走 S16 分类）。
function llmConfigReady() {
  // auto 选项恒在列表内，但**未配置任何 LLM** 时仍须提示去配置（auto 无候选可用）。
  if (!llmList.value || llmList.value.length === 0) return 'chat.no_llm_configured'
  const llm = llmOptions.value.find(l => l.value === selectedLLM.value)
  if (!llm) return 'chat.no_llm_selected'
  if (llm.kind === 'user' && !llm.model) return 'chat.llm_model_missing'
  return ''
}

// 构建消息 payload（send / queue 共用）：携带当前会话、LLM 与场景配置。
function buildMessagePayload(sid, text) {
  const thinkFlag = thinkEnabled.value ? 'on' : 'off'
  return {
    sessionId: sid,
    text: text,
    llm: selectedLLMPayloadName(),
    thinkFlag: thinkFlag,
    effortLevel: effortLevel.value,
    scenarioId: activeScenarioId.value,
  }
}

// 确保存在会话；无则前端自分配 session uuid 直切（21-llm-server 客户端分配语义，
// 不再调 CreateSession RPC；send / queue 共用）。
// 对话窗口：会话由 URL 固定绑定 → **绝不**自分配/切换（24 §6.2）。
async function ensureSessionId() {
  if (currentSessionId.value) return currentSessionId.value
  if (props.chatOnly) return boundSessionId
  const sid = newSessionId()
  seedSessionScope(sid, props.workDir, props.dataDir)
  // 会话切换的唯一通道 = mq（`session-changed`）；store 由订阅者统一写入（组件不直接写共享状态）。
  setActiveSessionID(sid).catch(e => console.warn('[ChatPanel] setActiveSessionID error:', e))
  mq.emit(EventNames.sessionChanged, { session_id: sid })
  return sid
}

// ── 单聊（子聊天）辅助（F1 / F2 / F5 / F9）────────────────────────────

/** 本窗口「有效会话」：对话窗口 = URL 绑定（固定）；主窗口 = 当前活动会话（F2 归属判定共用）。 */
function selfSessionId() {
  return props.chatOnly ? boundSessionId : currentSessionId.value
}

/** 读会话元信息（`kind` / `lifecycle`）。失败 → 保持现状（不阻塞会话切换）。 */
async function loadSessionMeta(sid) {
  if (!sid) { sessionKind.value = ''; sessionLifecycle.value = ''; return }
  try {
    const s = await getSession(sid)
    sessionKind.value = (s && s.kind) || ''
    sessionLifecycle.value = (s && s.lifecycle) || ''
  } catch (e) {
    console.warn('[ChatPanel] load session meta failed:', e)
  }
}

// F5：子聊天窗口内点「结束」→ 发 `subchat-finish{session_id}` → 本窗口**自关**
// （发 `gui.window.status{command:'close'}`，`applyWindowCommand` 的 `destroy` = 本窗口自己）
// → 宿主广播 `gui.window.closed` → 主窗口判定归属后回切原会话。
async function handleSubChatFinish(sid) {
  if (!sid) return
  const ok = await finishSubChat(sid)
  if (!ok) { message.error(t('chat.subchat_finish_failed')); return }
  mq.emit(EventNames.guiWindowStatus, { command: 'close' })
}

// F5：状态条列表内的子聊天窗口被关闭 → 主窗口**回切原 session**（归属判定在 `SubChatBar`：
// 已按本窗口当前会话的 `parent_id` 过滤；命中才回传）。主窗口已在父会话时为零操作（幂等）。
function handleSubChatChildClosed(item) {
  if (props.chatOnly || !item) return
  const parent = item[SubchatOpenedKeys.parent_session_id] || ''
  if (!parent || parent === currentSessionId.value) return
  setActiveSessionID(parent).catch(e => console.warn('[ChatPanel] setActiveSessionID error:', e))
  mq.emit(EventNames.sessionChanged, { session_id: parent })
}

// ── Cancel current LLM turn ──
function handleCancel() {
  mq.emit(EventNames.messageCancel, { session_id: currentSessionId.value || '', work_dir: props.workDir || '' })
  flushPendingNotifications(currentSessionId.value)
}

// ── Cancel LLM handler (from SessionsPane via session-cancel-llm) ──
function handleCancelLLM() {
  mq.emit(EventNames.messageCancel, { session_id: currentSessionId.value || '', work_dir: props.workDir || '' })
  flushPendingNotifications(currentSessionId.value)
  import('../../utils/askUserManager').then(({ askUserManager }) => {
    askUserManager.cancelAll()
  })
}

// 解析 defaultLLM（迁移期两种形态，见 64-配置项一览 §3）→ 选择器 value：
//   - 字符串 = provider name（usr llms 名）
//   - 数字 = 旧记录 int 索引（llms[v]；persist 未配置时补 0 / 无 llms 补 -1）
//   - 名字已失效（改名/删除）/ int 越界 → 回落首个可用 usr LLM（既有语义）；无 usr LLM → ''（未选中）
function resolveDefaultLLM(v, llist) {
  if (typeof v === 'string') {
    if (llmOptions.value.some(o => o.value === v)) return v
  } else if (typeof v === 'number' && v >= 0 && v < llist.length) {
    return llist[v].name || ''
  }
  return llist.length ? (llist[0].name || '') : ''
}

// ── Init session on mount ──
/** 启动期瞬时失败判定（2026-11-02）：首帧的 data-* 请求可能早于 persist/实例登记就绪
 *  → 表现为 backend unreachable / instance not registered。这类失败**重试**而不是直接报错。 */
function isTransientInitError(e) {
  const m = String((e && (e.message || e)) || '')
  return /backend unreachable|instance not registered|AbortError|timeout/i.test(m)
}

async function initSession(attempt = 0) {
  if (props.workDir && currentSessionId.value) seedSessionScope(currentSessionId.value, props.workDir, props.dataDir)
  try {
    try {
      const ures = await getUserConfig()
      const uc = ures.config || ures
      // 用户配置的"默认选中场景"（defaultScenario；与内置默认场景区分）
      defaultScenarioId.value = (uc && uc.defaultScenario) || ''
      llmList.value = Array.isArray(uc.llms) ? uc.llms : []
      const picked = resolveDefaultLLM(uc.defaultLLM, llmList.value)
      // 默认 LLM 名（auto 的基准；defaultLLM=auto 时退化为首个可用 LLM，仅供能力判定展示）。
      defaultLLMName.value = picked === AUTO_LLM ? ((llmList.value[0] || {}).name || '') : picked
      if (picked) {
        selectedLLM.value = picked
        // usr 记录 → think/effort 跟随其配置（auto 时跟随默认 LLM 的记录）
        const rec = llmList.value.find(l => l.name === defaultLLMName.value)
        if (rec) {
          thinkEnabled.value = rec.thinking !== false
          if (rec.reasoningEffort) {
            effortLevel.value = rec.reasoningEffort
          }
        }
        // 广播当前 LLM（MessageList 的 currentLlm / 待发送队列跟随；哨兵不外发，见 onPickLLM）
        mq.emit(EventNames.chatSelectLlm, { name: selectedLLMPayloadName() })
      }

      // 绑定页签：会话固定由父级传入，不读写窗口级活动会话。
      if (props.bound) {
        if (props.sessionId) seedSessionScope(props.sessionId, props.workDir, props.dataDir)
        return
      }

      // 对话窗口：会话**由 URL 固定绑定** → 不读活动会话、不取最近会话、不写活动会话
      // （24 §6.2 / §3.3 C5）。
      if (props.chatOnly && boundSessionId) {
        selection.setActiveSession(boundSessionId)
        return
      }

      const activeRes = await getActiveSessionID()
      let targetSessionID = activeRes?.session_id || null

      if (targetSessionID) {
        try {
          const sessionRes = await getSession(targetSessionID)
          if (sessionRes && !sessionRes.parent_id) {
            selection.setActiveSession(targetSessionID)
            setActiveSessionID(targetSessionID).catch(e => console.warn('[ChatPanel] setActiveSessionID error:', e))
            return
          }
        } catch (e) {
          console.error('[ChatPanel] getSession error:', e)
          // 失败回退到最近会话 → 按可恢复告警可见（E-41，windowsgui 下 console 不可见）
          message.warning(t('chat.session_load_failed'))
        }
      }

      const res = await getLatestSessionID()
      const topSessionID = res?.session_id
      if (topSessionID) {
        selection.setActiveSession(topSessionID)
        setActiveSessionID(topSessionID).catch(e => console.warn('[ChatPanel] setActiveSessionID error:', e))
        return
      }
    } catch (e) {
      if (isTransientInitError(e) && attempt < 2) {
        // 后端尚未就绪：短退避后重试（最多 3 次），成功则完全不打扰用户
        await new Promise((r) => setTimeout(r, 700 * (attempt + 1)))
        return initSession(attempt + 1)
      }
      console.warn('[ChatPanel] Failed to init session:', e)
      // 会话初始化失败 → 可见错误提示（E-41，windowsgui 下 console 不可见）
      message.error(t('chat.session_init_failed'))
    }
    selection.setActiveSession(null)
    setActiveSessionID('').catch(e => console.warn('[ChatPanel] setActiveSessionID error:', e))
  } finally {
    isInitializing.value = false
    // 元信息（`kind` / `lifecycle`）随会话就绪读取：单聊 F1（固定参数）/ F9（finished 只读）依据。
    loadSessionMeta(currentSessionId.value)
  }
}

// ── Lifecycle ──
const permanentUnsubs = []

onMounted(() => {
  initSession().then(() => {
    refreshTasks(currentSessionId.value || '', '', { initOnly: true })
  })

  // 工具区按钮事件化（v-mq 触发 → 本地执行 + /publish 通知后端）
  permanentUnsubs.push(mq.on(EventNames.chatCopySessionId, () => {
    if (currentSessionId.value) {
      navigator.clipboard.writeText(currentSessionId.value).then(() => {
        message.success(t('common.copied'))
      }).catch(e => console.warn('[ChatPanel] copy session id failed:', e))
    }
  }))
  permanentUnsubs.push(mq.on(EventNames.chatSelectLlm, ({ name }) => {
    if (name) selectLLM(name)
  }))
  permanentUnsubs.push(mq.on(EventNames.chatToggleThink, () => {
    thinkEnabled.value = !thinkEnabled.value
  }))
  permanentUnsubs.push(mq.on(EventNames.chatToggleEffort, () => {
    toggleEffort()
  }))

  const unsubSessionChanged = mq.on(EventNames.sessionChanged, ({ session_id, work_dir }) => {
    if (props.bound) return
    if (session_id && (work_dir || props.workDir)) seedSessionScope(session_id, work_dir || props.workDir, props.dataDir)
    // 对话窗口：会话由 URL 固定绑定，**不跟随**主窗口/其它入口的会话切换（24 §6.2）。
    if (props.chatOnly) return
    // 会话身份已由 selectionSubscribers（唯一写入点）写入 store，此处只做本组件的后续动作。
    const sid = session_id || null
    clearFailHint() // 错误提示条按会话隔离：切换会话不残留上一会话的失败/重试进度
    closeFind() // 会话内查找按会话隔离：切会话即关闭并清空高亮
    refreshTasks(sid || '', '', { initOnly: true })
    loadSessionMeta(sid)
  })
  permanentUnsubs.push(unsubSessionChanged)

  const unsubRefresh = mq.on(EventNames.configRefresh, async () => {
    try {
      const ures = await getUserConfig()
      const uc = ures.config || ures
      // 用户配置的"默认选中场景"（defaultScenario；与内置默认场景区分）
      defaultScenarioId.value = (uc && uc.defaultScenario) || ''
      if (uc.llms && uc.llms.length > 0) {
        llmList.value = uc.llms
      }
      // LLM 配置变更（增删/改名/改能力）后：当前选中项已失效或尚未选中 → 重新解析默认 LLM
      // （否则 llmList 已更新、选择器与「模型能力」判定仍停在旧值，须重载页面才生效）。
      if (!llmOptions.value.some(o => o.value === selectedLLM.value)) {
        const picked = resolveDefaultLLM(uc.defaultLLM, llmList.value)
        if (picked) selectLLM(picked)
      }
      // 默认 LLM 名同步刷新（auto 的能力判定/think 跟随其记录）。
      const defName = resolveDefaultLLM(uc.defaultLLM, llmList.value)
      defaultLLMName.value = defName === AUTO_LLM ? ((llmList.value[0] || {}).name || '') : defName
    } catch (e) { console.warn('[ChatPanel] config:refresh error:', e) }
  })
  permanentUnsubs.push(unsubRefresh)

  // Scenario select & open
  const unsubScenarioSelect = mq.on(EventNames.scenarioSelect, (data) => selectScenario(data.id))
  permanentUnsubs.push(unsubScenarioSelect)
  // 设为"默认选中场景"（defaultScenario → SaveUserConfig）
  const unsubScenarioSetDefault = mq.on(EventNames.scenarioSetDefault, (data) => setDefaultScenario(data && data.id))
  permanentUnsubs.push(unsubScenarioSetDefault)
  const unsubScenarioOpen = mq.on(EventNames.scenarioOpen, loadScenarioOptions)
  const unsubScenarioReload = mq.on(EventNames.scenarioReload, loadScenarioOptions)
  permanentUnsubs.push(unsubScenarioReload)
  permanentUnsubs.push(unsubScenarioOpen)
  loadScenarioOptions()

  // Keep session-cancel-llm listener for SessionsPane integration
  permanentUnsubs.push(mq.on(EventNames.sessionCancelLlm, handleCancelLLM))

  // 消息中心：按精确类型订阅（无 _event_type 转换）
  const sessionGuard = (data) => {
    if (currentSessionId.value && data.session_id && data.session_id !== currentSessionId.value) return false
    return true
  }

  const unsubNotify = mq.on(EventNames.toolNotify, (data) => {
    // 长任务（记忆提取 / 上下文压缩，STB-1）：进度 / 完成 / 失败统一落状态栏条目 + 详情页，
    // **不弹 toast**（失败态由条目错误色 + 详情页错误文本承担，不静默吞掉）。
    // 注：跨会话也要记录（状态栏是项目级），故这段在 sessionGuard 之前。
    const notice = String(data.notice || '')
    const isLongTask = data.plugin === 'memory' || data.plugin === 'compress'
      || notice.startsWith('memory-') || notice.startsWith('compress-')
    if (isLongTask) {
      handleLongTaskNotice(data)
      if (!sessionGuard(data)) return
      // 压缩进度（OP-03）：驱动会话级「正在压缩上下文」指示（内联，不是 toast）。
      if (notice === 'compress-start' || notice === 'compress-done') handleCompressNotice(data)
      return
    }
    if (!sessionGuard(data)) return
    // 完成通知（notice=completion）：chat 窗口已有 user-notify 消息，不再弹 toast（去重）。
    if (data.notice === 'completion') return
    // 插件失败（notice=plugin-failure）：按 plugin/kind 映射 i18n 文案（I-117；zh-CN/en-US 双语），
    // 未登记插件回落宿主 `message`（Go 侧中文兜底，见 utils/pluginNotice.js）。
    const msg = data.notice === 'plugin-failure'
      ? pluginFailureText(data, t, te)
      : (data.message || data.text || '')
    if (msg) {
      if (isBusyNow()) {
        pendingNotifications.value.push({ msg, sid: String(currentSessionId.value || '') })
      } else {
        sendNotify(msg)
      }
    }
  })
  permanentUnsubs.push(unsubNotify)

  const unsubProgress = mq.on(EventNames.toolProgress, (data) => {
    if (!sessionGuard(data)) return
    if (data?.task_id) {
      // 进度文案走 i18n（键既有；zh/en 双语，参数 done/total/failed）
      taskProgress.value = t('chat.task_running', { done: data.completed || 0, total: data.total || '?' })
      if (data.failed > 0) taskProgress.value += t('chat.task_failed_suffix', { failed: data.failed })
    }
  })
  permanentUnsubs.push(unsubProgress)

  // 可见重试中间态（RETRY-1）：session-retry → 前端 llm-retry，载荷 =
  // {retryable:true, retry_attempt, retry_count, retry_wait_ms}；等待秒数取 retry_wait_ms 四舍五入。
  // 只更新提示条进度：**不落错误消息、不进聊天流**（终态才走 llm-complete 的错误提示条）。
  const unsubLlmRetry = mq.on(EventNames.llmRetry, (data) => {
    // session-retry 载荷用 `session`（61 §4.3），兼容旧 llm-retry 的 `session_id`
    const sid = currentSessionId.value
    const es = data.session_id || data.session
    if (sid && es && es !== sid) return
    const attempt = Number(data.retry_attempt) || 0
    const maxRetries = Number(data.retry_count) || 0
    if (attempt <= 0) return
    const waitSec = Math.round((Number(data.retry_wait_ms) || 0) / 1000)
    // 重试文案走 i18n（chat.llm_retry；参数 attempt/max/wait）→ 本地逐秒倒计时（wait 递减到 0）
    startRetryCountdown(attempt, maxRetries, waitSec)
    // 进入重试 = 尚无终态错误（旧错误提示/详情收起）
    llmFail.value = null
    llmFailDetailOpen.value = false
  })
  permanentUnsubs.push(unsubLlmRetry)

  // 语义级中断（RETRY-2）：session-interrupted → 前端 llm-interrupted。
  // 提示条「服务器错误，是否继续。」+「继续」链接；点击 = 正常发送一条 continueText 用户消息。
  const unsubLlmInterrupted = mq.on(EventNames.llmInterrupted, (data) => {
    const sid = currentSessionId.value
    const es = data && (data.session_id || data.session)
    if (sid && es && es !== sid) return
    stopRetryCountdown()
    retryText.value = ''
    llmFail.value = null
    llmFailDetailOpen.value = false
    interrupted.value = {
      code: (data && data.code) || '',
      message: (data && data.message) || '',
      delayMs: Number(data && data.auto_continue_delay_ms) || 0,
    }
  })
  permanentUnsubs.push(unsubLlmInterrupted)

  // 收到本会话后续流增量（手动继续或后端自动续写已生效）→ 收起中断提示。
  const unsubInterruptedClear = mq.on(EventNames.llmReceive, (data) => {
    const sid = currentSessionId.value
    const es = data && (data.session_id || data.session)
    if (sid && es && es !== sid) return
    interrupted.value = null
  })
  permanentUnsubs.push(unsubInterruptedClear)

  // 截图：gui.capture（两段式，🆕 2026-10-09）→ 全屏预览 overlay 拖拽选区域 → 裁剪上传附件。
  // 前置：所选 LLM 须声明「图形」能力（按钮已禁用，此处兜底防事件旁路）。
  // **防二次点击**：screenshotting 期间直接忽略（按钮亦置忙）。
  const unsubScreenshot = mq.on(EventNames.chatScreenshot, async () => {
    if (!canScreenshot.value || screenshotting.value) return
    screenshotting.value = true
    try {
      const res = await captureWindow('chat-screenshot')
      if (res && res.b64) screenshotImage.value = 'data:image/png;base64,' + res.b64
    } catch (e) {
      // 截图失败必须可见（调试日志保留）
      console.warn('[ChatPanel] screenshot failed:', e)
      message.error(t('chat.screenshot_failed'))
    } finally {
      screenshotting.value = false
    }
  })
  permanentUnsubs.push(unsubScreenshot)

  // Clear progress on complete/error, and flush notifications queued during
  // the turn (turn end signal replaces the removed isLoading watch)
  // 仅本会话终态才收敛：实例级广播里的其它会话 turn 结束不影响本会话（见 eventBelongsToCurrentSession）。
  const clearTaskProgress = (d) => {
    if (!eventBelongsToCurrentSession(d)) return
    taskProgress.value = ''
    flushPendingNotifications(d && (d.session || d.session_id))
  }
  permanentUnsubs.push(mq.on(EventNames.complete, clearTaskProgress))
  permanentUnsubs.push(mq.on(EventNames.error, clearTaskProgress))
  // LLM turn 结束（llm-complete）也是 turn 边界：flush 忙碌期间暂存的通知；
  // 同时判定本轮失败是否「未配置可用 LLM」→ 给出可行动提示（去配置）。
  permanentUnsubs.push(mq.on(EventNames.llmComplete, (d) => {
    // 必须把事件载荷传下去：flush 按 `d.session` 精确收敛本会话暂存通知（漏传 = 永不弹出）
    clearTaskProgress(d)
    onLlmCompleteHint(d)
  }))

  const unsubSessionRefresh = mq.on(EventNames.sessionRefresh, async () => {
    // 对话窗口：绑定会话不随列表刷新清空（会话行若被删，窗口保持只读现状，不切会话）。
    if (props.chatOnly) return
    if (currentSessionId.value) {
      try {
        const { getSession } = await import('../../api/session')
        const sessionRes = await getSession(currentSessionId.value)
        if (!sessionRes) {
          selection.setActiveSession(null)
        }
      } catch (_) {
        selection.setActiveSession(null)
      }
    }
    loadSessionMeta(currentSessionId.value)
  })
  permanentUnsubs.push(unsubSessionRefresh)

  // ── 单聊（子聊天）订阅（F2 自动开窗 / F7 点亮与只读）──────────────────
  // F2：`subchat-opened` 自带 `parent_session_id`（61 §4.3）→ 本窗口绑定会话 == 父会话时自动开窗；
  // 不匹配则忽略（`sub_session` 不发该事件 → 现行行为不变）。桥按 `instance_id` 精确过滤 →
  // 事件只到「发起该子聊天的窗口」（本窗口），故不会重复建窗。
  const unsubSubChatOpened = mq.on(MsgTopics.subchatOpened, async (d) => {
    if (!d) return
    const sid = d[SubchatOpenedKeys.session_id]
    if (!sid || d[SubchatOpenedKeys.parent_session_id] !== selfSessionId()) return
    const r = await openChat(sid)
    if (!r || !r.ok) message.warning(t('chat.chat_window_limit'))
  })
  permanentUnsubs.push(unsubSubChatOpened)

  // F7：本窗口绑定的子聊天会话状态变化 → 更新「结束」点亮（`ready`）与只读（`finished`）；
  // 子会话新一轮开始时后端回写 `chatting`（`ready` 可逆）→ 一并回落不点亮。
  const unsubSubChatState = mq.on(MsgTopics.subchatState, (d) => {
    if (!d) return
    if (d[SubchatStateKeys.session_id] !== selfSessionId()) return
    sessionLifecycle.value = d[SubchatStateKeys.lifecycle] || ''
  })
  permanentUnsubs.push(unsubSubChatState)
})

onUnmounted(() => {
  stopRetryCountdown()
  permanentUnsubs.forEach(fn => fn())
  permanentUnsubs.length = 0
})
</script>

<style scoped>
.chat-panel {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.task-progress-bar {
  flex-shrink: 0;
  padding: 3px 12px;
  font-size: 11px;
  color: var(--accent);
  background: var(--bg-surface);
  border-top: 1px solid var(--border);
  text-align: center;
}
/* 上下文压缩指示（OP-03）：会话级「正在压缩上下文」，compress-done（或切换会话）后消失 */
.compress-progress-bar {
  flex-shrink: 0;
  padding: 3px 12px;
  font-size: 11px;
  color: var(--text-muted);
  background: var(--bg-surface);
  border-top: 1px solid var(--border);
  text-align: center;
}

/* ── 发送失败（未配置可用 LLM）：可行动提示（非常驻，仅失败后出现；CTA 直达设置 → LLM）── */
.llm-fail-hint {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 6px 8px 0;
  padding: 6px 10px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--text-secondary);
  border: 1px solid var(--warning-border);
  background: var(--warning-bg);
  border-radius: var(--border-radius);
}
.llm-fail-text {
  flex: 1;
  min-width: 0;
}
.llm-fail-cta {
  flex-shrink: 0;
  border: none;
  background: none;
  padding: 0;
  font-size: 11px;
  font-weight: 600;
  color: var(--accent);
  text-decoration: underline;
  cursor: pointer;
}
.llm-fail-cta:hover {
  opacity: 0.8;
}
/* 恢复横幅：与错误/重试条区分（信息态 = 强调色边框，不是告警态）。 */
.llm-resume-hint {
  border-color: var(--accent);
  background: color-mix(in srgb, var(--accent) 10%, var(--bg-surface));
}
/* ── 可见重试 / 终态错误提示条（RETRY-1 / ERRUX-1，2026-10-17）──
   终态错误条 = 摘要 + retry 次数 +「查看错误信息」+（可选）CTA；原始错误展开占整行（flex-basis:100%）。 */
.llm-error-hint {
  flex-wrap: wrap;
}
.llm-fail-retry {
  margin-left: 6px;
  color: var(--text-muted);
}
.llm-fail-raw {
  flex-basis: 100%;
  margin: 4px 0 0;
  padding: 6px 8px;
  max-height: 160px;
  overflow: auto;
  border-radius: 4px;
  background: var(--bg-primary);
  color: var(--text-secondary);
  font-size: 11px;
}
.llm-fail-setup {
  flex-basis: 100%;
  color: var(--text-secondary);
}

:deep(.popover-list) {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
:deep(.popover-item) {
  padding: 6px 10px;
  font-size: 12px;
  border-radius: 4px;
  cursor: pointer;
  color: var(--text-primary, #333);
  transition: background 0.12s;
}
/* 场景项：名称 + "设为默认"星标 */
:deep(.scenario-item) {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
:deep(.scenario-item-name) {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
:deep(.scenario-item-star) {
  color: var(--text-muted, #999);
  cursor: pointer;
  font-size: 13px;
  line-height: 1;
  opacity: 0.5;
}
:deep(.scenario-item-star:hover) {
  opacity: 1;
  color: var(--warning, #e6a23c);
}
:deep(.scenario-item-star.on) {
  opacity: 1;
  color: var(--warning, #e6a23c);
}
/* LLM 项：名称 + 来源标记（系统内置 / 系统默认（启动参数）；用户项无标记） */
:deep(.llm-item) {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}
:deep(.llm-item-name) {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
:deep(.popover-item:hover) {
  background: var(--bg-hover, #f0f0f0);
}
:deep(.popover-item.active) {
  background: var(--accent, #409eff);
  color: #fff;
}
.panel-inner {
  height: 100%;
  display: flex;
  flex-direction: column;
}
.panel-header {
  display: flex;
  align-items: center;
  gap: 4px;
  height: var(--panel-header-height, 28px);
  padding: 0 8px;
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.8px;
  color: var(--text-muted);
  text-transform: uppercase;
  border-bottom: 1px solid var(--border);
  background: var(--bg-tertiary);
  flex-shrink: 0;
}
.header-spacer {
  flex: 1;
  min-width: 0;
}
/* 精简标题条（纯对话窗口 chatOnly）：只含场景 Tag，左对齐（无 header-spacer 撑开） */
.panel-header-mini {
  justify-content: flex-start;
}
.chat-session-tag {
  font-weight: 500;
  text-transform: none;
  letter-spacing: 0;
}

/* ── 继续/重试操作区（输入区上方）：**左对齐**（A7）── */
.turn-actions {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: flex-start;
  gap: 8px;
  padding: 4px 8px;
}
.turn-outcome {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  margin-right: 4px;
  font-size: 12px;
  color: var(--text-muted);
}

.empty-reply-hint {
  font-size: 12px;
  color: var(--text-muted, #999);
  padding: 2px 8px;
}
/* 继续 = **文本按钮**（A7）：无底色/无描边，仅强调色文字（.b-btn.is-text 同口径） */
.continue-btn {
  font-size: 12px;
}
.retry-tool-btn:hover {
  opacity: 0.9;
}
.retry-tool-btn {
  padding: 2px 20px;
  border-radius: 14px;
  font-size: 12px;
  background: var(--warning, #e6a23c);
  color: #fff;
  border: none;
  cursor: pointer;
}
</style>
