<template>
  <!-- 工作区视图（左侧固定页签之一）：
       顶部固定「添加项目」；项目清单 = 置顶区 + 非置顶区（区内可拖拽排序）；
       项目/会话操作一律右键菜单（无 hover 按钮）；会话条目与「会话」视图共用 SessionItem。 -->
  <div class="workspace-view">
    <div class="ws-head">
      <button type="button" class="ws-add" @click="pickAdd">
        <Icon name="plus" :size="13" />
        <span>{{ $t('fileTree.add_project') }}</span>
      </button>
    </div>

    <div class="ws-tree" @dragover.prevent @drop.prevent>
      <div
        v-for="p in projects"
        :key="p.workDir"
        class="ws-project"
      >
        <div
          class="ws-project-row"
          :class="{ 'drop-target': dropTargetKey === norm(p.workDir) }"
          :title="p.workDir"
          :draggable="projectEditingKey !== norm(p.workDir)"
          @click="toggleProject(p)"
          @dragstart.stop="onProjectDragStart(p, $event)"
          @dragover.prevent="onProjectDragOver(p, $event)"
          @dragleave="onProjectDragLeave(p)"
          @drop.prevent.stop="onProjectDrop(p, $event)"
          @dragend="clearDrag"
          @contextmenu.prevent.stop="openProjectMenu(p, $event)"
        >
          <Icon :name="isExpanded(p) ? 'chevron-down' : 'chevron-right'" class="ws-caret" :size="12" />
          <!-- 项目 = 目录：展开/折叠对应 folder-open / folder-outline（细线同宽） -->
          <Icon :name="isExpanded(p) ? 'folder-open' : 'folder-outline'" class="ws-icon" :size="14" />
          <input
            v-if="projectEditingKey === norm(p.workDir)"
            ref="projectInputRef"
            class="ws-rename-input"
            :value="projectEditingValue"
            @input="projectEditingValue = $event.target.value"
            @keyup.enter="confirmProjectRename"
            @keyup.escape="cancelProjectRename"
            @blur="confirmProjectRename"
            @click.stop
            @mousedown.stop
          />
          <span v-else class="ws-label">{{ p.label }}</span>
          <Icon v-if="p.pinned" name="pin" class="ws-pin" :size="11" :title="$t('fileTree.project_pinned')" />
          <span v-if="runningCount(p)" class="ws-count">{{ runningCount(p) }}</span>
          <!-- hover 动作：菜单（与右键同一份菜单）+ 新建会话（草稿页签） -->
          <span class="ws-actions">
            <button
              type="button"
              class="ws-action"
              data-action="menu"
              :title="$t('fileTree.menu')"
              @click.stop="openMenuFromButton('project', { project: p }, $event)"
              @contextmenu.stop.prevent
              @mousedown.stop
            >
              <Icon name="ellipsis" :size="13" />
            </button>
            <button
              type="button"
              class="ws-action"
              data-action="new-session"
              :title="$t('fileTree.new_session')"
              @click.stop="newSessionInProject(p)"
              @contextmenu.stop.prevent
              @mousedown.stop
            >
              <Icon name="message-square-plus" :size="13" />
            </button>
          </span>
        </div>

        <div v-show="isExpanded(p)" class="ws-sessions">
          <SessionItem
            v-for="s in visibleSessions(p)"
            :key="sessionIdOf(s)"
            class="ws-session"
            :session="s"
            :status="statusStore.statusOf(s)"
            :active="isActive(p, s)"
            :archived="s.archived === true"
            :pinned="s.pinned === true"
            :editing="sessionEditingId === sessionIdOf(s)"
            :editing-value="sessionEditingValue"
            :max-title="MAX_TITLE"
            :task-count="statusStore.taskCountOf(s)"
            :actions="SESSION_ACTIONS"
            @click="openSession(p, s)"
            @contextmenu="openSessionMenu(p, s, $event)"
            @action="(key, ev) => onSessionAction(p, s, key, ev)"
            @update:editing-value="sessionEditingValue = $event"
            @rename-commit="confirmSessionRename"
            @rename-cancel="cancelSessionRename"
          />
          <div v-if="!visibleSessions(p).length" class="ws-empty">{{ $t('fileTree.no_sessions') }}</div>
        </div>
      </div>

      <div v-if="!projects.length" class="ws-empty ws-empty-root">{{ $t('fileTree.no_project') }}</div>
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
import { computed, nextTick, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@ckfw/components/icon/Icon.vue'
import { confirm, message } from '@ckfw/components/ui/index.js'
import mq from '@ckfw/utils/mq.js'
import ContextMenu from '../../components/common/ContextMenu.vue'
import SessionItem from '../sessions/SessionItem.vue'
import { useDirPicker } from '../../composables/useDirPicker'
import { openSessionChatWindow } from '../../composables/useChatWindows'
import { useSelectionStore } from '../../stores/selection'
import { loadInitDataPrefetched, setWorkDir, revealInExplorer, openInConsole } from '../../api/file'
import { useWorkspacesStore, workspaceKey as norm } from '../../stores/workspaces'
import { useSessionStatusStore } from '../../stores/sessionStatus'
import { deleteSession, listSessions, setActiveSessionID, updateSessionTitle } from '../../api/session'
import { cancelRunningTurnsOf } from '../../api/chat'
import { EventNames } from '../../events/event-names'
import { MAX_TITLE } from '../../utils/fieldRules'
import { archivedSessions, orderSessions } from '../../utils/sessionOrder'

defineOptions({ name: 'WorkspaceTree' })

const { t } = useI18n()
const store = useWorkspacesStore()
const statusStore = useSessionStatusStore()
const selection = useSelectionStore()
const { pickDir } = useDirPicker('workspace-tree')

let unsubs = []
let turnRefreshTimer = null
const projects = computed(() => store.projectList)
const expanded = computed(() => store.expanded)

const projectEditingKey = ref('')
const projectEditingValue = ref('')
const projectInputRef = ref(null)

const sessionEditingId = ref('')
const sessionEditingValue = ref('')

const drag = ref(null)
const dropTargetKey = ref('')

const menu = reactive({ visible: false, x: 0, y: 0, kind: '', project: null, session: null, items: [] })

function sessionIdOf(s) {
  return (s && (s.session_id || s.id)) || ''
}

function isExpanded(p) {
  return !!expanded.value[norm(p.workDir)]
}

function isActive(p, s) {
  return norm(store.active.workDir) === norm(p.workDir) && store.active.sessionId === sessionIdOf(s)
}

function runningCount(p) {
  let n = 0
  const single = projects.value.length === 1
  for (const r of Object.values(statusStore.running)) {
    if (!r) continue
    if (r.workDir ? norm(r.workDir) === norm(p.workDir) : single) n += 1
  }
  return n
}

function visibleSessions(p) {
  return orderSessions(p.sessions, { showArchived: p.showArchived === true })
}

function syncProjectStatus(p) {
  statusStore.syncRows(p.sessions)
  statusStore.refreshTaskActive(p.sessions, p.workDir, p.dataDir).catch(() => {})
}

async function refreshProjectSessions(p) {
  await store.refreshSessions(p.workDir)
  syncProjectStatus(p)
}

async function toggleProject(p) {
  if (projectEditingKey.value) confirmProjectRename()
  store.toggle(p.workDir)
  if (!isExpanded(p)) return
  try {
    await store.activate(p.workDir)
    syncProjectStatus(p)
  } catch (e) {
    message.error(t('fileTree.project_open_failed') + ' ' + (e.message || e))
  }
}

async function openSession(p, s) {
  const sid = sessionIdOf(s)
  if (!sid) return
  // 清单项目可能已被其它窗口关闭（open=false）：先重新注册再开会话，避免数据根未绑定。
  if (!p.open) {
    try {
      await store.activate(p.workDir)
    } catch (e) {
      message.error(t('fileTree.project_open_failed') + ' ' + (e.message || e))
      return
    }
  }
  store.openSession(p.workDir, sid, s.title || '')
  setActiveSessionID(sid).catch((e) => console.warn('[workspace] setActiveSessionID error:', e))
  statusStore.markRead(sid)
  if (s.notify_unread) s.notify_unread = false
}

async function pickAdd() {
  let path = ''
  try {
    path = await pickDir()
  } catch (e) {
    console.error('[workspace] pick dir failed:', e)
    return
  }
  if (!path) return
  try {
    await store.add(path)
    const p = store.projects[norm(path)]
    if (p) {
      store.expanded[norm(path)] = true
      syncProjectStatus(p)
    }
  } catch (e) {
    console.error('[workspace] add project failed:', e)
    message.error(t('fileTree.project_add_failed') + ' ' + (e.message || e))
  }
}

// ── 项目行内重命名（只改显示名，不动磁盘） ─────────────────────
function startProjectRename(p) {
  projectEditingKey.value = norm(p.workDir)
  projectEditingValue.value = p.label || ''
  nextTick(() => {
    const el = projectInputRef.value
    if (Array.isArray(el)) el[0]?.focus?.()
    else el?.focus?.()
  })
}

function cancelProjectRename() {
  projectEditingKey.value = ''
  projectEditingValue.value = ''
}

async function confirmProjectRename() {
  const key = projectEditingKey.value
  if (!key) return
  const p = store.projects[key]
  const val = String(projectEditingValue.value || '').trim()
  projectEditingKey.value = ''
  projectEditingValue.value = ''
  if (!p || !val || val === p.label) return
  try {
    await store.renameProject(p.workDir, val)
  } catch (e) {
    message.error(t('fileTree.project_rename_failed') + ' ' + (e.message || e))
  }
}

// ── 会话行内重命名 ───────────────────────────────────────────────
function startSessionRename(p, s) {
  sessionEditingId.value = sessionIdOf(s)
  sessionEditingValue.value = s.title || ''
}

function cancelSessionRename() {
  sessionEditingId.value = ''
  sessionEditingValue.value = ''
}

async function confirmSessionRename() {
  const sid = sessionEditingId.value
  if (!sid) return
  const val = String(sessionEditingValue.value || '').trim()
  sessionEditingId.value = ''
  sessionEditingValue.value = ''
  if (!val) return
  let target = null
  for (const p of store.projectList) {
    const row = (p.sessions || []).find((s) => sessionIdOf(s) === sid)
    if (row) { target = row; break }
  }
  if (!target || val === (target.title || '')) return
  try {
    await updateSessionTitle(sid, val)
    target.title = val
  } catch (e) {
    message.error(t('chat.rename_failed') + ' ' + (e.message || e))
  }
}

// ── 项目拖拽（仅同一置顶分区内） ────────────────────────────────
function onProjectDragStart(p, e) {
  if (projectEditingKey.value) {
    e.preventDefault()
    return
  }
  drag.value = { workDir: p.workDir, pinned: p.pinned === true }
  try {
    e.dataTransfer.effectAllowed = 'move'
    e.dataTransfer.setData('text/plain', p.workDir)
  } catch (_) { /* noop */ }
}

function onProjectDragOver(p, e) {
  const d = drag.value
  if (!d || d.pinned !== (p.pinned === true) || norm(d.workDir) === norm(p.workDir)) return
  e.preventDefault()
  try { e.dataTransfer.dropEffect = 'move' } catch (_) { /* noop */ }
  dropTargetKey.value = norm(p.workDir)
}

function onProjectDragLeave(p) {
  if (dropTargetKey.value === norm(p.workDir)) dropTargetKey.value = ''
}

function clearDrag() {
  drag.value = null
  dropTargetKey.value = ''
}

async function onProjectDrop(p, e) {
  e.preventDefault()
  const d = drag.value
  clearDrag()
  if (!d || norm(d.workDir) === norm(p.workDir)) return
  try {
    await store.reorderProjects(d.workDir, p.workDir)
  } catch (err) {
    message.error(t('fileTree.project_move_failed') + ' ' + (err.message || err))
  }
}

// ── 右键菜单 ────────────────────────────────────────────────────
function showMenu(kind, x, y, data) {
  menu.visible = true
  menu.x = x
  menu.y = y
  menu.kind = kind
  menu.project = data.project || null
  menu.session = data.session || null
  menu.items = kind === 'project' ? projectMenuItems(menu.project) : sessionMenuItems(menu.project, menu.session)
}

function closeMenu() {
  menu.visible = false
  menu.kind = ''
  menu.project = null
  menu.session = null
  menu.items = []
}

// 会话 hover 动作（顺序 = 用户口径：菜单、新窗口打开）。
const SESSION_ACTIONS = computed(() => [
  { key: 'menu', icon: 'ellipsis', title: t('fileTree.menu') },
  { key: 'new-window', icon: 'new-window', title: t('fileTree.open_new_window') },
])

/** hover 按钮 = 同一份右键菜单：锚点取按钮下沿，避免盖住整行。 */
function openMenuFromButton(kind, data, e) {
  const rect = e.currentTarget.getBoundingClientRect()
  showMenu(kind, rect.left, rect.bottom + 2, data)
}

/** 新建会话：先确保项目已登记（数据根绑定），再走既有「会话选择」主题开草稿页签。 */
async function newSessionInProject(p) {
  try {
    if (!p.open) await store.activate(p.workDir)
    store.expanded[norm(p.workDir)] = true
    mq.emit(EventNames.sessionChanged, { session_id: null, work_dir: p.workDir })
  } catch (e) {
    message.error((e && e.message) || String(e))
  }
}

async function onSessionAction(p, s, key, e) {
  if (key === 'menu') {
    openMenuFromButton('session', { project: p, session: s }, e)
    return
  }
  await runSessionAction(key, p, s)
}

function openProjectMenu(p, e) {
  showMenu('project', e.clientX, e.clientY, { project: p })
}

function openSessionMenu(p, s, e) {
  showMenu('session', e.clientX, e.clientY, { project: p, session: s })
}

// 菜单项 = 纯数据 + 目标主题（状态变更 → workspace-action；UI 流程 → workspace-ui-action）。
// 组件不执行业务动作，只发 MQ（17 §2：想改变状态 = 发 MQ 事件）。
function projectMenuItems(p) {
  return [
    {
      key: 'new-session',
      label: t('fileTree.new_session'),
      icon: 'message-square-plus',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'new-session', work_dir: p.workDir },
    },
    { divider: true },
    {
      key: 'pin',
      label: p.pinned ? t('fileTree.unpin') : t('fileTree.pin'),
      icon: p.pinned ? 'pin-off' : 'pin',
      topic: EventNames.workspaceAction,
      payload: { kind: 'project', source: 'workspace', work_dir: p.workDir, pinned: !(p.pinned === true) },
    },
    {
      key: 'rename',
      label: t('fileTree.rename'),
      icon: 'edit',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'rename', work_dir: p.workDir },
    },
    { divider: true },
    {
      key: 'reveal',
      label: t('fileTree.reveal_in_explorer'),
      icon: 'folder-open',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'reveal', work_dir: p.workDir },
    },
    {
      key: 'powershell',
      label: t('fileTree.open_powershell'),
      icon: 'terminal',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'powershell', work_dir: p.workDir },
    },
    {
      key: 'cmd',
      label: t('fileTree.open_cmd'),
      icon: 'command',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'cmd', work_dir: p.workDir },
    },
    {
      key: 'copy',
      label: t('fileTree.copy_path'),
      icon: 'copy-document',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'copy', work_dir: p.workDir },
    },
    { divider: true },
    {
      key: 'show-archived',
      label: p.showArchived ? t('fileTree.hide_archived') : t('fileTree.show_archived'),
      icon: 'archive',
      topic: EventNames.workspaceAction,
      payload: { kind: 'project', source: 'workspace', work_dir: p.workDir, show_archived: !(p.showArchived === true) },
    },
    {
      key: 'clean-archived',
      label: t('fileTree.clean_archived'),
      icon: 'delete',
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'clean-archived', work_dir: p.workDir },
    },
    { divider: true },
    {
      key: 'remove',
      label: t('fileTree.delete'),
      icon: 'delete',
      danger: true,
      topic: EventNames.workspaceUiAction,
      payload: { kind: 'project', source: 'workspace', key: 'remove', work_dir: p.workDir },
    },
  ]
}

function sessionMenuItems(p, s) {
  const archived = s && s.archived === true
  const base = {
    kind: 'session',
    source: 'workspace',
    work_dir: p.workDir,
    session_id: sessionIdOf(s),
    dialog_id: s && s.dialog_id ? s.dialog_id : undefined,
  }
  const items = [
    {
      key: 'new-session',
      label: t('fileTree.new_session'),
      icon: 'message-square-plus',
      topic: EventNames.workspaceUiAction,
      payload: { ...base, key: 'new-session' },
    },
    { divider: true },
    {
      key: 'pin',
      label: s && s.pinned ? t('fileTree.unpin') : t('fileTree.pin'),
      icon: s && s.pinned ? 'pin-off' : 'pin',
      topic: EventNames.workspaceAction,
      payload: { ...base, pinned: !(s && s.pinned === true) },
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
  ]
  if (archived) {
    items.push({
      key: 'restore',
      label: t('fileTree.restore_archived'),
      icon: 'refresh',
      topic: EventNames.workspaceAction,
      payload: { ...base, archived: false },
    })
  } else {
    // 运行中归档需先确认 + llm-cancel → 走 UI 本地动作，确认后再发 workspace-action。
    items.push({
      key: 'archive',
      label: t('fileTree.archive'),
      icon: 'archive',
      topic: EventNames.workspaceUiAction,
      payload: { ...base, key: 'archive' },
    })
  }
  return items
}

/** UI 本地动作订阅：需确认/行内编辑/外部命令的流程；状态变更再转 workspace-action。 */
async function onUiAction(d) {
  if (!d || d.source !== 'workspace') return
  const kind = d.kind
  const key = d && d.key
  const wd = d && d.work_dir
  if (!kind || !key || !wd) return
  if (kind === 'project') {
    const p = store.projects[norm(wd)]
    if (p) await runProjectAction(key, p)
    return
  }
  if (kind === 'session') {
    const p = store.projects[norm(wd)]
    const sid = String((d && d.session_id) || '')
    const s = p && (p.sessions || []).find((row) => sessionIdOf(row) === sid)
    if (p && s) await runSessionAction(key, p, s)
  }
}

async function runProjectAction(key, p) {
  try {
    if (key === 'new-session') await newSessionInProject(p)
    else if (key === 'rename') startProjectRename(p)
    else if (key === 'reveal') await revealInExplorer(p.workDir)
    else if (key === 'powershell') await openInConsole(p.workDir, 'powershell')
    else if (key === 'cmd') await openInConsole(p.workDir, 'cmd')
    else if (key === 'copy') {
      await navigator.clipboard.writeText(p.workDir)
      message.success(t('fileTree.copied_to_clipboard'))
    } else if (key === 'clean-archived') {
      await cleanArchived(p)
    } else if (key === 'remove') {
      await confirm(
        t('fileTree.confirm_remove_project', { label: p.label }),
        t('fileTree.confirm_remove_project_title'),
      )
      // 状态变更统一经 workspace-action（后端执行 + 广播）；成功/失败由广播/失败事件收敛。
      await mq.emit(EventNames.workspaceAction, {
        kind: 'project', work_dir: p.workDir, remove: true,
      })
    }
  } catch (e) {
    // confirm 取消 → reject('cancel')；不提示。其余错误明确提示。
    if (e === 'cancel' || (e && e.message === 'cancel')) return
    message.error((e && e.message) || String(e))
  }
}

async function runSessionAction(key, p, s) {
  const sid = sessionIdOf(s)
  if (!sid) return
  try {
    if (key === 'new-session') {
      await newSessionInProject(p)
      return
    }
    if (key === 'rename') {
      startSessionRename(p, s)
      return
    }
    if (key === 'new-window') {
      const r = await openSessionChatWindow(sid, s.dialog_id || '')
      if (!r || !r.ok) message.warning(t('chat.chat_window_limit'))
      return
    }
    if (key === 'archive') {
      const running = !!(statusStore.running[sid] || statusStore.asks[sid])
      if (running) {
        await confirm(t('fileTree.confirm_archive_running'), t('fileTree.archive_title'))
        await cancelRunningTurnsOf(sid)
      }
      // 状态变更统一经 workspace-action；本窗口页签关闭/活动会话清理由广播 handler 处理。
      await store.setSessionArchived(p.workDir, s, true)
      message.success(t('fileTree.archived_done'))
    }
  } catch (e) {
    if (e === 'cancel' || (e && e.message === 'cancel')) return
    message.error((e && e.message) || String(e))
  }
}

/** 清理归档 = 真删除该项目全部归档会话（二次确认；运行态先优雅取消）。 */
async function cleanArchived(p) {
  let rows = []
  try {
    rows = await listSessions({ workDir: p.workDir, dataDir: p.dataDir, includeArchived: true })
  } catch (e) {
    message.error(t('fileTree.clean_archived_failed') + ' ' + (e.message || e))
    return
  }
  const arch = archivedSessions(rows)
  if (!arch.length) {
    message.info(t('fileTree.no_archived'))
    return
  }
  await confirm(
    t('fileTree.confirm_clean_archived', { n: arch.length }),
    t('fileTree.clean_archived_title'),
  )
  const ids = []
  for (const s of arch) {
    const sid = sessionIdOf(s)
    if (!sid) continue
    ids.push(sid)
    await cancelRunningTurnsOf(sid)
    try {
      await deleteSession(sid)
    } catch (e) {
      message.error(t('fileTree.archived_delete_failed') + ' ' + (e.message || e))
    }
  }
  const wasActive = ids.includes(store.active.sessionId) || ids.includes(selection.activeSessionId)
  store.closeTabsOfSessions(p.workDir, ids)
  if (wasActive) {
    setActiveSessionID('').catch((e) => console.warn('[workspace] clear active session error:', e))
  }
  await refreshProjectSessions(p)
  mq.emit(EventNames.filetreeModeRefresh)
  message.success(t('fileTree.clean_archived_done', { n: ids.length }))
}

// ── 事件订阅 / 生命周期 ─────────────────────────────────────────
onMounted(async () => {
  unsubs = store.bindEvents()
  unsubs.push(mq.on(EventNames.workspaceUiAction, onUiAction))
  await store.load()

  let wd = selection.workDir
  if (!wd) {
    const init = await loadInitDataPrefetched().catch(() => null)
    wd = (init && init.workDir) || ''
    if (wd) setWorkDir(wd)
  }
  if (wd) {
    store.ensureOrder(wd)
    try {
      await store.activate(wd)
    } catch (_) {
      // 清单里没有（或后端注册尚未完成）→ 显式 add 兜底。
      await store.add(wd).catch((e) => console.warn('[workspace] add current workdir failed:', e))
    }
    store.expanded[norm(wd)] = true
    const p = store.projects[norm(wd)]
    if (p) syncProjectStatus(p)
  }

  statusStore.start()

  unsubs.push(mq.on(EventNames.sessionNew, () => {
    for (const p of store.projectList) {
      if (isExpanded(p)) refreshProjectSessions(p)
    }
  }))
  // 「会话」视图改了归档/置顶（本窗口另一视图）→ 刷新已展开项目的行，保持两视图一致。
  unsubs.push(mq.on(EventNames.filetreeModeRefresh, () => {
    for (const p of store.projectList) {
      if (isExpanded(p)) refreshProjectSessions(p)
    }
  }))
  // 标题变更（data-session-title-changed，全局广播）：就地更新行，不整表重拉。
  unsubs.push(mq.on(EventNames.sessionTitleChanged, (d) => {
    const sid = String((d && d.session_id) || '')
    if (!sid) return
    for (const p of store.projectList) {
      const row = (p.sessions || []).find((s) => sessionIdOf(s) === sid)
      if (row) {
        row.title = (d && d.title) || row.title
        return
      }
    }
  }))
  // 轮次终态 → 刷新已展开项目的会话行（后端已写 last_status / idle_unread）。
  unsubs.push(mq.on(EventNames.llmComplete, () => {
    for (const p of store.projectList) {
      if (isExpanded(p)) refreshProjectSessions(p)
    }
  }))
  // 轮次开始 → 用户消息刚写入 user_activity_at；稍后刷新以更新「最新活动」排序。
  unsubs.push(mq.on(EventNames.turnStart, () => {
    if (turnRefreshTimer) clearTimeout(turnRefreshTimer)
    turnRefreshTimer = setTimeout(() => {
      turnRefreshTimer = null
      for (const p of store.projectList) {
        if (isExpanded(p)) refreshProjectSessions(p)
      }
    }, 300)
  }))
})

onUnmounted(() => {
  // 先退订 store 级订阅并清空其缓存（否则重挂时 bindEvents 复用旧回调 → 泄漏 / 重复订阅）。
  store.unbindEvents()
  if (turnRefreshTimer) clearTimeout(turnRefreshTimer)
  turnRefreshTimer = null
  for (const fn of unsubs) fn()
  unsubs = []
})
</script>

<style scoped>
.workspace-view {
  height: 100%;
  display: flex;
  flex-direction: column;
  min-width: 0;
  background: var(--bg-primary);
}
.ws-head {
  flex: none;
  padding: 4px 6px;
  border-bottom: 1px solid var(--border);
  background: var(--bg-tertiary, var(--bg-secondary));
}
.ws-add {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  width: 100%;
  padding: 4px 6px;
  border: 1px dashed var(--border);
  border-radius: 4px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  font-size: 12px;
}
.ws-add:hover {
  color: var(--accent);
  border-color: var(--accent);
}
.ws-tree {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 4px 0;
  font-size: 12px;
}
.ws-project-row {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  cursor: pointer;
  white-space: nowrap;
  user-select: none;
}
.ws-project-row:hover {
  background: var(--bg-hover);
}
.ws-project-row.drop-target {
  box-shadow: inset 0 2px 0 var(--accent);
}
.ws-caret {
  width: 12px;
  height: 12px;
  flex: none;
}
.ws-icon {
  width: 14px;
  height: 14px;
  flex: none;
}
.ws-label {
  overflow: hidden;
  text-overflow: ellipsis;
}
.ws-pin {
  flex: none;
  color: var(--accent);
}
.ws-count {
  margin-left: auto;
  font-size: 10px;
  color: var(--text-secondary);
}
/* hover 动作（项目行）：菜单 + 新建会话；不占位（display:none）保持行宽稳定 */
.ws-actions {
  flex: none;
  display: none;
  align-items: center;
  gap: 1px;
}
.ws-project-row:hover .ws-actions,
.ws-project-row:focus-within .ws-actions {
  display: inline-flex;
}
.ws-action {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  padding: 0;
  border: none;
  border-radius: 3px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
}
.ws-action:hover {
  background: var(--bg-active, var(--bg-hover));
  color: var(--text-primary);
}
.ws-rename-input {
  flex: 1;
  min-width: 0;
  height: 20px;
  padding: 0 4px;
  font: inherit;
  font-size: 12px;
  color: var(--text-primary);
  background: var(--bg-primary);
  border: 1px solid var(--accent);
  border-radius: 3px;
  outline: none;
}
.ws-sessions {
  padding-left: 8px;
}
.ws-session {
  padding-left: 20px;
}
.ws-empty {
  padding: 4px 8px 4px 28px;
  color: var(--text-secondary);
  font-size: 11px;
}
.ws-empty-root {
  padding-left: 8px;
}
</style>
