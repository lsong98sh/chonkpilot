<template>
  <!-- 会话列表页签（左侧固定页签之一）：
       条目与工作区会话行共用 SessionItem（左侧状态标识 / 置顶 / 归档灰色 / 右键菜单）。
       本视图保留：新建会话、新建对话窗口、标题过滤、子聊天展开。
       归档会话默认隐藏；项目右键「显示归档」打开后置底灰色显示。 -->
  <div class="sessions-pane">
    <div class="sp-row">
      <span class="sp-heading">{{ $t('chat.session_list') }}</span>
      <span class="sp-actions">
        <Button
          text
          size="small"
          class="sp-new"
          :title="$t('chat.new_session')"
          v-mq:[EventNames.sessionCreate].click
        >
          <Icon name="circle-plus" :size="14" />
        </Button>
        <Button
          text
          size="small"
          class="sp-new-chat"
          :disabled="atLimit"
          :title="atLimit ? $t('chat.chat_window_limit') : $t('chat.new_chat_window')"
          @click="handleNewChatWindow"
        >
          <Icon name="new-window" :size="14" />
        </Button>
      </span>
    </div>

    <div class="sp-filter">
      <Icon name="search" :size="13" class="sp-filter-icon" />
      <Input
        class="sp-filter-input"
        :model-value="filterText"
        :placeholder="$t('chat.session_filter_placeholder')"
        @update:model-value="filterText = $event"
      />
      <button v-if="filterText" type="button" class="sp-filter-clear" @click="filterText = ''">
        <Icon name="circle-close-filled" :size="13" />
      </button>
    </div>

    <div class="sp-list">
      <EmptyState v-if="sessions.length === 0" :message="$t('chat.no_sessions')" />
      <EmptyState v-else-if="visibleSessions.length === 0" :message="$t('chat.session_filter_empty')" />

      <div
        v-for="session in visibleSessions"
        :key="session.session_id"
        class="session-card"
        :class="{ active: isActive(session) }"
      >
        <SessionItem
          :session="session"
          :status="statusStore.statusOf(session)"
          :active="isActive(session)"
          :archived="session.archived === true"
          :pinned="session.pinned === true"
          :editing="editingId === session.session_id"
          :editing-value="editingValue"
          :max-title="MAX_TITLE"
          @click="handleSelect(session)"
          @contextmenu="openSessionMenu(session, $event)"
          @update:editing-value="editingValue = $event"
          @rename-commit="confirmRename"
          @rename-cancel="cancelRename"
        >
          <template #lead>
            <button
              v-if="!subchatToggleHidden(session)"
              type="button"
              class="session-subchat-toggle"
              :disabled="!!subchatLoading[session.session_id]"
              :title="$t('chat.subchat_toggle')"
              @click.stop="toggleSubChats(session)"
            >
              <Icon :name="subchatsExpanded(session) ? 'chevron-down' : 'chevron-right'" :size="11" />
            </button>
          </template>
        </SessionItem>

        <div v-if="subchatsExpanded(session)" class="session-subchats">
          <div v-if="subchatsOf(session).length === 0" class="session-subchat-empty">
            {{ $t('chat.subchat_none') }}
          </div>
          <div
            v-for="c in subchatsOf(session)"
            :key="c.session_id"
            class="session-subchat"
            @click.stop="openSubChatNode(c)"
          >
            <Icon :name="isGroupChatKind(c.kind) ? 'group' : 'chat-dot-round'" :size="12" class="session-subchat-icon" />
            <span
              class="session-subchat-name"
              :class="{ ready: c.lifecycle === SUBCHAT_READY }"
              :title="subChatName(c)"
            >{{ subChatName(c) }}</span>
            <span class="session-subchat-state">{{ $t(subChatStateKey(c.lifecycle)) }}</span>
          </div>
        </div>
      </div>
    </div>

    <ContextMenu
      :visible="menu.visible"
      :x="menu.x"
      :y="menu.y"
      :items="menu.items"
      @close="closeMenu"
    />
  </div>
</template>

<script setup>
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Button, Input, confirm, message } from '@ckfw/components/ui/index.js'
import Icon from '@ckfw/components/icon/Icon.vue'
import EmptyState from '@ckfw/components/common/EmptyState.vue'
import mq from '@ckfw/utils/mq.js'
import ContextMenu from '../../components/common/ContextMenu.vue'
import SessionItem from './SessionItem.vue'
import { EventNames } from '../../events/event-names'
import { MsgTopics, FieldKeys } from '../../events/msgkeys'
import * as sessionApi from '../../api/session'
import { cancelRunningTurnsOf } from '../../api/chat'
import { useChatWindows } from '../../composables/useChatWindows'
import { windowForSession } from '../../utils/chatWindows'
import { listSubChats } from '../../composables/useSubChats'
import { SUBCHAT_READY, subChatName, subChatStateKey } from '../../utils/subchat.js'
import { isGroupChatKind } from '../../utils/groupchat.js'
import { useSelectionStore } from '../../stores/selection'
import { useWorkspacesStore, workspaceKey as norm } from '../../stores/workspaces'
import { useSessionStatusStore } from '../../stores/sessionStatus'
import { orderSessions } from '../../utils/sessionOrder'
import { MAX_TITLE } from '../../utils/fieldRules'

defineOptions({ name: 'SessionsPane' })

const { t } = useI18n()
const selection = useSelectionStore()
const workspaces = useWorkspacesStore()
const statusStore = useSessionStatusStore()

const sessions = ref([])
const filterText = ref('')
const currentSessionId = ref(null)

const editingId = ref('')
const editingValue = ref('')

// ── F8 · 子聊天子节点 ────────────────────────────────────────────────
const subchatChildren = ref({}) // parentId → 子聊天清单
const subchatExpanded = ref({}) // parentId → 是否展开
const subchatLoading = ref({}) // parentId → 取数中（防连点）

const { windows, atLimit, refreshWindows, openNewChatWindow, openSessionChatWindow } = useChatWindows()

const menu = reactive({ visible: false, x: 0, y: 0, session: null, items: [] })

/** 本视图会话所属项目（用于「显示归档」开关；无活动项目 → 不显示归档）。 */
const currentProject = computed(() => {
  const wd = workspaces.active.workDir || selection.workDir
  return (wd && workspaces.projects[norm(wd)]) || null
})

function sessionIdOf(s) {
  return (s && (s.session_id || s.id)) || ''
}

function isActive(session) {
  return !!session && session.session_id === currentSessionId.value
}

/** 过滤命中：标题子串 或 会话号子串；大小写不敏感。排序 = 置顶区/非置顶区按用户发消息时间倒序。 */
const visibleSessions = computed(() => {
  const kw = filterText.value.trim().toLowerCase()
  const list = kw
    ? sessions.value.filter((s) => {
      const title = String((s && s.title) || '').toLowerCase()
      const sid = String((s && s.session_id) || '').toLowerCase()
      return title.includes(kw) || sid.includes(kw)
    })
    : sessions.value
  return orderSessions(list, { showArchived: currentProject.value?.showArchived === true })
})

// ── 子聊天 ─────────────────────────────────────────────────────────
function subchatsExpanded(session) {
  return !!subchatExpanded.value[session && session.session_id]
}

function subchatsOf(session) {
  const sid = session && session.session_id
  return (sid && subchatChildren.value[sid]) || []
}

function subchatToggleHidden(session) {
  const sid = session && session.session_id
  if (!sid) return true
  const list = subchatChildren.value[sid]
  return Array.isArray(list) && list.length === 0 && !subchatExpanded.value[sid]
}

async function loadSubChatsOf(sid) {
  if (!sid) return []
  try {
    const list = await listSubChats(sid)
    subchatChildren.value = { ...subchatChildren.value, [sid]: list }
    return list
  } catch (e) {
    console.warn('[SessionsPane] subchat-list failed:', e)
    return []
  }
}

async function toggleSubChats(session) {
  const sid = session && session.session_id
  if (!sid) return
  const next = !subchatExpanded.value[sid]
  subchatExpanded.value = { ...subchatExpanded.value, [sid]: next }
  if (next && !Array.isArray(subchatChildren.value[sid]) && !subchatLoading.value[sid]) {
    subchatLoading.value = { ...subchatLoading.value, [sid]: true }
    await loadSubChatsOf(sid)
    subchatLoading.value = { ...subchatLoading.value, [sid]: false }
  }
}

async function openSubChatNode(item) {
  const sid = item && item[FieldKeys.session_id]
  if (!sid) return
  const r = await openSessionChatWindow(sid)
  if (!r || !r.ok) {
    message.warning(t(isGroupChatKind(item[FieldKeys.kind])
      ? 'chat.group_chat_window_limit'
      : 'chat.chat_window_limit'))
  }
}

// ── 载入 / 选择 ────────────────────────────────────────────────────
async function load() {
  const wd = workspaces.active.workDir || selection.workDir || ''
  try {
    const [res, active] = await Promise.all([
      sessionApi.listSessions({ workDir: wd || undefined, includeArchived: true }),
      sessionApi.getActiveSessionID(),
      refreshWindows(),
    ])
    sessions.value = res || []
    statusStore.syncRows(sessions.value)
    const proj = wd ? workspaces.projects[norm(wd)] : null
    statusStore.refreshTaskActive(sessions.value, proj?.workDir || wd, proj?.dataDir || '').catch(() => {})
    // store 优先、后端兜底（共享会话已在飞时不用旧值覆盖）。
    const storeSid = selection.activeSessionId
    currentSessionId.value = storeSid || active?.session_id || null
    // 已加载过的子聊天随列表一并刷新。
    const pids = Object.keys(subchatChildren.value)
    if (pids.length) await Promise.all(pids.map((pid) => loadSubChatsOf(pid)))
  } catch (e) {
    console.warn('[SessionsPane] Failed to load sessions:', e)
  }
}

async function handleSelect(session) {
  if (!session) return
  if (editingId.value && editingId.value !== session.session_id) confirmRename()
  const sid = session.session_id
  if (windowForSession(windows.value, sid)) {
    // 已在该会话的独立窗口 → 激活窗口；本列表的 idle/通知未读同样视为已读。
    if (session.notify_unread) session.notify_unread = false
    statusStore.markRead(sid)
    await openSessionChatWindow(sid)
    return
  }
  // 清单项目可能已被其它窗口关闭（open=false）：先重新注册再切会话。
  const p = currentProject.value
  if (p && !p.open) {
    try {
      await workspaces.activate(p.workDir)
    } catch (e) {
      message.error(t('fileTree.project_open_failed') + ' ' + (e.message || e))
      return
    }
  }
  currentSessionId.value = sid
  // 打开即已读：清 idle 未读 + 任务完成未读点（后端 active-set 同步持久化）。
  if (session.notify_unread) session.notify_unread = false
  statusStore.markRead(sid)
  sessionApi.setActiveSessionID(sid).catch((e) => console.warn('[SessionsPane] setActiveSessionID error:', e))
  mq.emit(EventNames.sessionChanged, { session_id: sid })
}

function handleCreate() {
  currentSessionId.value = null
  sessionApi.setActiveSessionID('').catch((e) => console.warn('[SessionsPane] setActiveSessionID error:', e))
  mq.emit(EventNames.sessionChanged, { session_id: null })
}

async function handleNewChatWindow() {
  if (atLimit.value) return
  const r = await openNewChatWindow()
  if (!r || !r.ok) {
    message.warning(t(r && r.reason === 'ensure-failed' ? 'chat.chat_window_open_failed' : 'chat.chat_window_limit'))
  }
}

// ── 行内重命名 ─────────────────────────────────────────────────────
function startRename(session) {
  if (!session) return
  editingId.value = session.session_id
  editingValue.value = session.title || ''
}

function cancelRename() {
  editingId.value = ''
  editingValue.value = ''
}

function confirmRename() {
  const id = editingId.value
  if (!id) return
  const s = sessions.value.find((x) => x.session_id === id)
  const val = (editingValue.value || '').trim()
  editingId.value = ''
  editingValue.value = ''
  if (!val || val === ((s && s.title) || '')) return
  sessionApi.updateSessionTitle(id, val)
    .then(() => {
      if (s) s.title = val
    })
    .catch((e) => message.error(t('chat.rename_failed') + ' ' + (e.message || e)))
}

// ── 右键菜单 ───────────────────────────────────────────────────────
function openSessionMenu(session, e) {
  menu.visible = true
  menu.x = e.clientX
  menu.y = e.clientY
  menu.session = session
  const archived = session.archived === true
  const wd = currentProject.value?.workDir || ''
  const base = {
    kind: 'session',
    source: 'sessions',
    work_dir: wd,
    session_id: session.session_id,
    dialog_id: session.dialog_id || undefined,
  }
  menu.items = [
    {
      key: 'pin',
      label: session.pinned ? t('fileTree.unpin') : t('fileTree.pin'),
      icon: session.pinned ? 'pin-off' : 'pin',
      topic: EventNames.workspaceAction,
      payload: { ...base, pinned: !(session.pinned === true) },
    },
    {
      key: 'rename',
      label: t('fileTree.rename'),
      icon: 'edit',
      topic: EventNames.workspaceUiAction,
      payload: { ...base, key: 'rename' },
    },
    {
      key: 'new-window',
      label: t('fileTree.open_new_window'),
      icon: 'new-window',
      topic: EventNames.workspaceUiAction,
      payload: { ...base, key: 'new-window' },
    },
    { divider: true },
    archived
      ? {
        key: 'restore',
        label: t('fileTree.restore_archived'),
        icon: 'refresh',
        topic: EventNames.workspaceAction,
        payload: { ...base, archived: false },
      }
      : {
        key: 'archive',
        label: t('fileTree.archive'),
        icon: 'archive',
        // 运行中归档需先确认 + llm-cancel → UI 本地流程，确认后再发 workspace-action。
        topic: EventNames.workspaceUiAction,
        payload: { ...base, key: 'archive' },
      },
  ]
}

function closeMenu() {
  menu.visible = false
  menu.session = null
  menu.items = []
}

/** UI 本地动作（确认/行内编辑/新窗口）；状态变更再转 workspace-action。 */
async function onUiAction(d) {
  if (!d || d.source !== 'sessions') return
  const key = d.key
  const sid = String((d && d.session_id) || '')
  if (!key || !sid) return
  // 菜单在发 MQ 前已 close（menu.session 清空）→ 以列表行 + payload 为准。
  const target = sessions.value.find((row) => sessionIdOf(row) === sid) || null
  if (!target) return
  try {
    if (key === 'rename') {
      startRename(target)
      return
    }
    if (key === 'new-window') {
      const r = await openSessionChatWindow(sid, target.dialog_id || d.dialog_id || '')
      if (!r || !r.ok) message.warning(t('chat.chat_window_limit'))
      return
    }
    if (key === 'archive') {
      const running = !!statusStore.running[sid] || !!statusStore.asks[sid]
      if (running) {
        await confirm(t('fileTree.confirm_archive_running'), t('fileTree.archive_title'))
        await cancelRunningTurnsOf(sid)
      }
      await mq.emit(EventNames.workspaceAction, {
        kind: 'session',
        work_dir: d.work_dir || currentProject.value?.workDir || '',
        session_id: sid,
        dialog_id: d.dialog_id,
        archived: true,
      })
      message.success(t('fileTree.archived_done'))
    }
  } catch (e) {
    if (e === 'cancel' || (e && e.message === 'cancel')) return
    message.error((e && e.message) || String(e))
  }
}

// ── 事件订阅 / 生命周期 ────────────────────────────────────────────
const _unsubs = []
let turnRefreshTimer = null
onMounted(() => {
  statusStore.start()
  load()
  _unsubs.push(mq.on(EventNames.workspaceUiAction, onUiAction))
  // 归档广播（任意来源：本视图 / 工作区树 / 另一窗口 / LLM 工具）→ 清本视图当前会话。
  _unsubs.push(mq.on(EventNames.sessionMetaChanged, (d) => {
    if (d && d.archived === true && String(d.session_id || '') === String(currentSessionId.value || '')) {
      currentSessionId.value = null
      mq.emit(EventNames.sessionChanged, { session_id: null })
    }
  }))
  _unsubs.push(mq.on(EventNames.sessionsOpen, load))
  _unsubs.push(mq.on(EventNames.filetreeModeSelect, (d) => {
    if (d && (d.mode === 'sessions' || d.mode === 'workspaces')) load()
  }))
  _unsubs.push(mq.on(EventNames.filetreeModeRefresh, load))
  _unsubs.push(mq.on(EventNames.sessionCreate, handleCreate))
  _unsubs.push(mq.on(EventNames.sessionNew, ({ parent_session_id }) => {
    if (parent_session_id) return
    load()
  }))
  _unsubs.push(mq.on(EventNames.sessionTitleChanged, (d) => {
    const sid = String((d && d.session_id) || '')
    if (!sid) return
    const s = sessions.value.find((x) => x.session_id === sid)
    if (s) s.title = (d && d.title) || s.title
  }))
  _unsubs.push(mq.on(EventNames.toolNotify, (d) => {
    if (!d || d.notice !== 'cron-complete') return
    const active = d.session_id && d.session_id === currentSessionId.value
    if (active) sessionApi.setActiveSessionID(d.session_id).catch(() => {})
    load()
  }))
  _unsubs.push(mq.on(EventNames.llmComplete, () => load()))
  // 轮次开始 → 用户消息刚写入 user_activity_at；稍后刷新以更新「最新活动」排序。
  _unsubs.push(mq.on(EventNames.turnStart, () => {
    if (turnRefreshTimer) clearTimeout(turnRefreshTimer)
    turnRefreshTimer = setTimeout(() => { turnRefreshTimer = null; load() }, 300)
  }))
  _unsubs.push(mq.on(EventNames.sessionSelect, ({ session }) => {
    if (session) handleSelect(session)
  }))
  _unsubs.push(mq.on(EventNames.sessionRename, ({ session }) => {
    if (session) startRename(session)
  }))
  // 子聊天状态变化 → 刷新已加载的父节点。
  const refreshParent = (d) => {
    const pid = d && d[FieldKeys.parent_session_id]
    if (!pid) return
    if (Object.prototype.hasOwnProperty.call(subchatChildren.value, pid)) loadSubChatsOf(pid)
  }
  _unsubs.push(mq.on(MsgTopics.subchatOpened, refreshParent))
  _unsubs.push(mq.on(MsgTopics.subchatState, refreshParent))
})

onUnmounted(() => {
  if (turnRefreshTimer) clearTimeout(turnRefreshTimer)
  turnRefreshTimer = null
  _unsubs.forEach((fn) => fn())
})
</script>

<style scoped>
.sessions-pane {
  height: 100%;
  display: flex;
  flex-direction: column;
  min-width: 0;
  background: var(--bg-primary);
}
.sp-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 4px 8px;
  flex-shrink: 0;
  border-bottom: 1px solid var(--border);
}
.sp-heading {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.sp-actions {
  display: flex;
  align-items: center;
  gap: 2px;
  flex-shrink: 0;
}
.sp-filter {
  position: relative;
  display: flex;
  align-items: center;
  padding: 6px 8px;
  flex-shrink: 0;
}
.sp-filter-icon {
  position: absolute;
  left: 17px;
  color: var(--text-muted);
  pointer-events: none;
}
.sp-filter-input {
  padding-left: 26px;
  padding-right: 24px;
}
.sp-filter-clear {
  position: absolute;
  right: 14px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 16px;
  height: 16px;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}
.sp-filter-clear:hover {
  color: var(--text-primary);
}
.sp-list {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 2px 0 6px;
}
.session-card {
  position: relative;
}
.session-card.active :deep(.session-item) {
  color: var(--accent);
  background: var(--bg-active, var(--bg-hover));
}
.session-subchat-toggle {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 14px;
  height: 14px;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}
.session-subchat-toggle:disabled {
  opacity: 0.5;
}
.session-subchats {
  padding: 1px 0 3px 28px;
}
.session-subchat {
  display: flex;
  align-items: center;
  gap: 5px;
  padding: 2px 6px;
  border-radius: 4px;
  cursor: pointer;
  font-size: 11px;
  color: var(--text-secondary);
}
.session-subchat:hover {
  background: var(--bg-hover);
}
.session-subchat-icon {
  flex: none;
}
.session-subchat-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.session-subchat-name.ready {
  color: var(--accent);
}
.session-subchat-state {
  flex: none;
  font-size: 10px;
  color: var(--text-muted);
}
.session-subchat-empty {
  padding: 2px 6px;
  font-size: 11px;
  color: var(--text-muted);
}
</style>
