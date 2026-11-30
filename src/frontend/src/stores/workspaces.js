/**
 * workspaces —— 一个窗口内的多 workdir 工作区（SESSION-SCOPE-1）。
 *
 * 真相源：
 *   - 项目清单 = usr 库 `projects` 表（gui.project.list；含从未在本进程打开过的项目）；
 *   - 打开态 = 宿主项目注册表 + workdir-opened/closed 事件（open 字段）；
 *   - 页签/活动项 = 本 store（单窗口 UI 状态）。
 *
 * 清单排序（2026-11-28 定稿）：
 *   - 项目：置顶区优先；两区内部按 `projectOrder`（拖拽顺序）排列。
 *   - 会话：不拖拽；置顶区 + 非置顶区，两区各自按 `user_activity_at || updated_at` 倒序；
 *     归档项置底（show_archived 时显示）。排序函数见 `utils/sessionOrder.js`。
 */
import { defineStore } from 'pinia'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../events/event-names'
import { MsgTopics } from '../events/msgkeys'
import { addProject, listProjects, removeProject } from '../api/project'
import { listSessions, setActiveSessionID } from '../api/session'
import { setWorkDir } from '../api/file'

function norm(p) {
  return String(p || '').replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase()
}

function baseName(p) {
  return String(p || '').split(/[\\/]/).filter(Boolean).pop() || String(p || '')
}

// refreshSeq：per-workdir 的会话列表请求序号（非响应式；只用于丢弃乱序的旧响应）。
const refreshSeq = new Map()

function tabKey(workDir, sessionId) {
  return norm(workDir) + '\u0000' + String(sessionId || '')
}

/** scope 订阅/退订载荷：草稿页签（无会话身份）只订 workdir，不带空 session_id。 */
function scopePayload(workDir, sessionId) {
  const p = { work_dir: workDir }
  if (sessionId) p.session_id = sessionId
  return p
}

// 旧版本把项目清单存 localStorage；新版本以 usr projects 表为唯一真相源。
// 保留只读键做一次性迁移（迁移后删除），不再写入。
const LEGACY_PROJECTS_KEY = 'chonkpilot.workspaces.projects'

function readLegacyProjects() {
  try {
    const raw = globalThis.localStorage && globalThis.localStorage.getItem(LEGACY_PROJECTS_KEY)
    if (raw === null) return null
    const list = JSON.parse(raw)
    return Array.isArray(list) ? list.filter((x) => typeof x === 'string' && x) : []
  } catch {
    return null
  }
}

function clearLegacyProjects() {
  try {
    globalThis.localStorage && globalThis.localStorage.removeItem(LEGACY_PROJECTS_KEY)
  } catch {
    // 隐私模式/配额失败不影响运行时
  }
}

export const useWorkspacesStore = defineStore('workspaces', {
  state: () => ({
    projects: {}, // norm(workDir) -> { workDir, dataDir, label, pinned, showArchived, open, sessions: [] }
    projectOrder: [], // norm(workDir) 数组（清单顺序；置顶分组由 getter 叠加）
    expanded: {}, // norm(workDir) -> bool
    tabs: [], // [{ tabId, workDir, sessionId, title, closeable }]
    active: { workDir: '', sessionId: '', tabId: '' },
    loaded: false,
  }),

  getters: {
    /** 工作区树顺序：置顶区（projectOrder 内顺序）+ 非置顶区（同）；未入 order 的追加到尾部。 */
    projectList: (s) => {
      const seen = new Set()
      const ordered = []
      for (const key of s.projectOrder) {
        const p = s.projects[key]
        if (!p || seen.has(key)) continue
        ordered.push(p)
        seen.add(key)
      }
      for (const key of Object.keys(s.projects)) {
        if (!seen.has(key)) ordered.push(s.projects[key])
      }
      return [
        ...ordered.filter((p) => p.pinned),
        ...ordered.filter((p) => !p.pinned),
      ]
    },
    activeWorkDir: (s) => s.active.workDir,
    activeSessionId: (s) => s.active.sessionId,
    activeTab: (s) => s.tabs.find((t) => t.tabId === s.active.tabId) || null,
  },

  actions: {
    /** 从 usr projects 表拉取清单（不打开窗口） + 一次性迁移旧 localStorage 清单。 */
    async load() {
      let list = []
      try {
        list = await listProjects()
      } catch (e) {
        console.warn('[workspaces] list projects failed:', e)
      }
      for (const p of list) {
        this.upsertProject(p)
        this.ensureOrder(p.work_dir || p.workDir)
        if (p.open) this.subscribeProject(p.work_dir || p.workDir)
      }
      // 旧版本 localStorage → projects 表（一次性；失败项跳过，不阻塞启动）。
      const legacy = readLegacyProjects()
      if (legacy) {
        for (const wd of legacy) {
          if (this.projects[norm(wd)]) continue
          try {
            await this.add(wd)
          } catch (e) {
            console.warn('[workspaces] migrate legacy project failed:', wd, e)
          }
        }
        clearLegacyProjects()
      }
      this.loaded = true
    },

    /**
     * 重新对齐 usr 项目清单（workdir-opened/closed 后调用）：
     *   - 新增/已存在 → upsert（同步显示名/置顶/显示归档等其它窗口的修改）；
     *   - 清单已无、且本窗口未打开 → drop（其它窗口显式移除）；
     *   - open 项目即使清单暂缺也保留（避免事件与落库的瞬时竞态误删）。
     */
    async reloadProjects() {
      let list = []
      try {
        list = await listProjects()
      } catch (e) {
        console.warn('[workspaces] reload project list failed:', e)
        return
      }
      const keys = new Set()
      for (const p of list) {
        const wd = p && (p.work_dir || p.workDir)
        if (!wd) continue
        keys.add(norm(wd))
        this.upsertProject(p)
        this.ensureOrder(wd)
        if (p.open) this.subscribeProject(wd)
      }
      for (const key of Object.keys(this.projects)) {
        if (!keys.has(key) && !this.projects[key].open) this.dropProject(this.projects[key].workDir)
      }
    },

    /** 确保项目在清单顺序里（新项目追加尾部）。 */
    ensureOrder(workDir) {
      const key = norm(workDir)
      if (!key) return
      if (!this.projectOrder.includes(key)) this.projectOrder.push(key)
    },

    upsertProject(p) {
      const wd = p && (p.work_dir || p.workDir)
      if (!wd) return
      const key = norm(wd)
      const old = this.projects[key] || {}
      const label = (p && (p.label || p.name)) || old.label || baseName(wd)
      this.projects[key] = {
        workDir: wd,
        dataDir: (p && (p.data_dir || p.dataDir)) || old.dataDir || '',
        label,
        pinned: p && Object.prototype.hasOwnProperty.call(p, 'pinned') ? p.pinned === true : old.pinned === true,
        showArchived:
          p && Object.prototype.hasOwnProperty.call(p, 'show_archived')
            ? p.show_archived === true
            : old.showArchived === true,
        open: p && Object.prototype.hasOwnProperty.call(p, 'open') ? p.open === true : old.open === true,
        sessions: old.sessions || [],
      }
    },

    dropProject(workDir) {
      const key = norm(workDir)
      for (const t of this.tabs) {
        if (norm(t.workDir) === key) {
          mq.emit(MsgTopics.guiScopeUnsubscribe, scopePayload(t.workDir, t.sessionId)).catch(() => {})
        }
      }
      this.unsubscribeProject(workDir)
      delete this.projects[key]
      delete this.expanded[key]
      this.projectOrder = this.projectOrder.filter((k) => k !== key)
      this.tabs = this.tabs.filter((t) => norm(t.workDir) !== key)
      if (norm(this.active.workDir) === key) this.active = { workDir: '', sessionId: '', tabId: '' }
    },

    /** 添加项目（native picker 在调用方完成；这里只注册到当前窗口 + 持久化清单）。 */
    async add(workDir, dataDir = '') {
      const r = await addProject(workDir, dataDir)
      if (r && r.project) this.upsertProject(r.project)
      else this.upsertProject({ work_dir: workDir, data_dir: dataDir, open: true })
      const key = norm(workDir)
      if (this.projects[key]) this.projects[key].open = true
      this.ensureOrder(workDir)
      this.expanded[key] = true
      this.subscribeProject(workDir)
      await this.refreshSessions(workDir)
      return r
    },

    /** 展开项目前激活（清单里有、但本进程未打开 → gui.project.add；已打开 → 只订阅+刷新）。 */
    async activate(workDir) {
      const key = norm(workDir)
      const p = this.projects[key]
      if (!p) return
      this.subscribeProject(p.workDir)
      if (!p.open) {
        const r = await addProject(p.workDir, p.dataDir)
        if (r && r.project) this.upsertProject(r.project)
        const cur = this.projects[key]
        if (cur) cur.open = true
      }
      await this.refreshSessions(workDir)
    },

    async remove(workDir) {
      const r = await removeProject(workDir)
      if (r && r.removed === false) {
        throw new Error('项目仍被窗口占用，无法移除: ' + workDir)
      }
      this.dropProject(workDir)
    },

    /**
     * 项目显示名（不改磁盘目录；空名回落目录名）。
     * 只发 `workspace-action`；状态由 `gui.project.changed` 广播写回（单一写入点）。
     */
    async renameProject(workDir, label) {
      const key = norm(workDir)
      const p = this.projects[key]
      if (!p) return
      const next = String(label || '').trim() || baseName(p.workDir)
      await mq.emit(EventNames.workspaceAction, {
        kind: 'project',
        work_dir: p.workDir,
        label: next,
      })
    },

    async toggleProjectPin(workDir) {
      const key = norm(workDir)
      const p = this.projects[key]
      if (!p) return
      await mq.emit(EventNames.workspaceAction, {
        kind: 'project',
        work_dir: p.workDir,
        pinned: !(p.pinned === true),
      })
    },

    /** 项目拖拽（只在同一置顶分区内）：把 source 移到 target 位置并整组提交。 */
    async reorderProjects(sourceWorkDir, targetWorkDir) {
      const srcKey = norm(sourceWorkDir)
      const tgtKey = norm(targetWorkDir)
      if (!srcKey || !tgtKey || srcKey === tgtKey) return false
      const full = this.projectList
      const from = full.findIndex((p) => norm(p.workDir) === srcKey)
      const to = full.findIndex((p) => norm(p.workDir) === tgtKey)
      if (from < 0 || to < 0 || full[from].pinned !== full[to].pinned) return false
      const arr = [...full]
      const [moved] = arr.splice(from, 1)
      arr.splice(to, 0, moved)
      await mq.emit(EventNames.workspaceAction, {
        kind: 'project',
        order: arr.map((p) => p.workDir),
      })
      return true
    },

    /** 显示/隐藏归档（持久化到 projects.show_archived）。 */
    async setShowArchived(workDir, value) {
      const key = norm(workDir)
      const p = this.projects[key]
      if (!p) return
      const next = value === true
      await mq.emit(EventNames.workspaceAction, {
        kind: 'project',
        work_dir: p.workDir,
        show_archived: next,
      })
    },

    toggle(workDir) {
      const k = norm(workDir)
      this.expanded[k] = !this.expanded[k]
    },

    /** 拉取某 workdir 的会话（data-session-list 带 work_dir；归档项按 showArchived 请求）。
     *
     * 竞态保护（2026-11-21）：首屏 join 与事件触发的 refresh 可能并发；以 per-workdir 序号
     * 只采纳**最后一次**发起的请求结果。
     */
    async refreshSessions(workDir) {
      const key = norm(workDir)
      const project = this.projects[key]
      if (!project) return []
      const seq = (refreshSeq.get(key) || 0) + 1
      refreshSeq.set(key, seq)
      let list = []
      try {
        // 始终取回归档行：显示开关只影响前端分组（避免切换开关就整表重拉）。
        list = await listSessions({
          workDir: project.workDir,
          dataDir: project.dataDir,
          includeArchived: true,
        })
      } catch (e) {
        console.warn('[workspaces] list sessions failed:', e)
      }
      if (refreshSeq.get(key) !== seq) return project.sessions
      project.sessions = Array.isArray(list) ? list : []
      return project.sessions
    },

    /**
     * 会话归档 / 恢复 / 置顶：只发 `workspace-action`（唯一后端入口），
     * 状态由 `data-session-meta-changed` 广播写回（所有窗口一致）。
     * 运行中归档的 llm-cancel/确认仍由调用方（菜单 UI 流程）先做。
     */
    async setSessionArchived(workDir, session, archived) {
      const sid = String((session && (session.session_id || session.id)) || '')
      if (!sid) return
      await mq.emit(EventNames.workspaceAction, {
        kind: 'session',
        work_dir: workDir,
        session_id: sid,
        dialog_id: session.dialog_id || undefined,
        archived: archived === true,
      })
    },

    async toggleSessionPin(workDir, session) {
      const sid = String((session && (session.session_id || session.id)) || '')
      if (!sid) return
      await mq.emit(EventNames.workspaceAction, {
        kind: 'session',
        work_dir: workDir,
        session_id: sid,
        dialog_id: session.dialog_id || undefined,
        pinned: !(session.pinned === true),
      })
    },

    /** 项目清单广播（gui.project.changed）：全量视图 + order → 所有窗口收敛。 */
    applyProjectChanged(p) {
      const rows = Array.isArray(p && p.projects) ? p.projects : []
      const keys = new Set()
      for (const row of rows) {
        const wd = row && (row.work_dir || row.workDir)
        if (!wd) continue
        keys.add(norm(wd))
        this.upsertProject(row)
        this.ensureOrder(wd)
      }
      if (Array.isArray(p && p.order)) {
        const seen = new Set()
        const order = []
        for (const wd of p.order) {
          const key = norm(wd)
          if (!key || seen.has(key) || !this.projects[key]) continue
          seen.add(key)
          order.push(key)
        }
        for (const key of Object.keys(this.projects)) {
          if (!seen.has(key)) order.push(key)
        }
        this.projectOrder = order
      }
      // 清单已无、且本窗口未打开 → 移除（其它窗口显式删除）。
      for (const key of Object.keys(this.projects)) {
        if (!keys.has(key) && !this.projects[key].open) this.dropProject(this.projects[key].workDir)
      }
    },

    /** 会话归档/置顶广播（data-session-meta-changed）：按 session_id 就地更新所有项目行。 */
    applySessionMetaChanged(p) {
      const sid = String((p && p.session_id) || '')
      if (!sid) return
      for (const proj of Object.values(this.projects)) {
        const row = (proj.sessions || []).find((s) => String(s.session_id || s.id) === sid)
        if (!row) continue
        if (typeof p.archived === 'boolean') row.archived = p.archived
        if (typeof p.pinned === 'boolean') row.pinned = p.pinned
        if (p.archived === true) {
          // 归档 → 关闭本窗口该会话页签（任意来源：菜单 / 另一窗口 / LLM 工具）。
          const wasActive = this.active.sessionId === sid
          this.closeTabsOfSessions(proj.workDir, [sid])
          if (wasActive) {
            setActiveSessionID('').catch((e) =>
              console.warn('[workspaces] clear active session after archive:', e))
          }
        }
      }
    },

    /** 打开/复用「新建会话」草稿页签（session_id 尚未分配）。 */
    openDraft(workDir) {
      const wd = String(workDir || '')
      if (!wd) return ''
      const found = this.tabs.find((t) => t.draft && norm(t.workDir) === norm(wd))
      if (found) {
        this.activateTab(found.tabId)
        return found.tabId
      }
      const tabId = 'wt-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 7)
      this.tabs.push({ tabId, workDir: wd, sessionId: '', title: '', draft: true, closeable: true })
      this.activateTab(tabId)
      return tabId
    },

    /** 草稿页签 → 真实会话（ChatPanel 首条消息自分配 id 后经 `session-changed` 回填）。 */
    bindDraftSession(tabId, sessionId) {
      const tab = this.tabs.find((t) => t.tabId === tabId)
      const sid = String(sessionId || '')
      if (!tab || !tab.draft || !sid) return false
      tab.sessionId = sid
      tab.draft = false
      tab.title = tab.title || sid.slice(0, 8)
      return true
    },

    /** 打开/复用会话页签。 */
    openSession(workDir, sessionId, title = '') {
      const wd = String(workDir || '')
      const sid = String(sessionId || '')
      if (!wd || !sid) return ''
      const key = tabKey(wd, sid)
      const found = this.tabs.find((t) => tabKey(t.workDir, t.sessionId) === key)
      if (found) {
        this.activateTab(found.tabId)
        return found.tabId
      }
      const tabId = 'wt-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 7)
      this.tabs.push({ tabId, workDir: wd, sessionId: sid, title: title || sid.slice(0, 8), closeable: true })
      this.activateTab(tabId)
      return tabId
    },

    activateTab(tabId) {
      const tab = this.tabs.find((t) => t.tabId === tabId)
      if (!tab) return
      this.active = { workDir: tab.workDir, sessionId: tab.sessionId, tabId: tab.tabId }
      // 右侧内容区切项目时同步全局工作目录（文件树/编辑器等非 bound 面板跟随当前页签）。
      setWorkDir(tab.workDir)
      // 后端只向显式 scope 订阅者投递；会话页签单独订阅自己（workdir 树已订阅 workdir）。
      mq.emit(MsgTopics.guiScopeSubscribe, scopePayload(tab.workDir, tab.sessionId)).catch(() => {})
    },

    closeTab(tabId) {
      const idx = this.tabs.findIndex((t) => t.tabId === tabId)
      if (idx < 0) return
      const [tab] = this.tabs.splice(idx, 1)
      mq.emit(MsgTopics.guiScopeUnsubscribe, scopePayload(tab.workDir, tab.sessionId)).catch(() => {})
      if (this.active.tabId === tabId) {
        const next = this.tabs[idx] || this.tabs[idx - 1] || null
        if (next) this.activateTab(next.tabId)
        else this.active = { workDir: '', sessionId: '', tabId: '' }
      }
    },

    /** 关闭某项目下所有会话页签（清理归档/恢复活动态用）。 */
    closeTabsOfSessions(workDir, sessionIds) {
      const ids = new Set((sessionIds || []).map(String))
      const targets = this.tabs.filter(
        (t) => norm(t.workDir) === norm(workDir) && ids.has(String(t.sessionId)),
      )
      for (const t of targets) this.closeTab(t.tabId)
    },

    /** 工作区树订阅某项目的事件。 */
    subscribeProject(workDir) {
      const wd = String(workDir || '')
      if (!wd) return
      mq.emit(MsgTopics.guiScopeSubscribe, { work_dir: wd }).catch(() => {})
    },

    unsubscribeProject(workDir) {
      const wd = String(workDir || '')
      if (!wd) return
      mq.emit(MsgTopics.guiScopeUnsubscribe, { work_dir: wd }).catch(() => {})
    },

    /** 宿主 workdir-opened/closed 事件入口（清单行保留；只改 open 态）。 */
    onWorkdirOpened(p) {
      const wd = p && (p.work_dir || p.workDir)
      if (!wd) return
      this.upsertProject({ work_dir: wd, data_dir: p.data_dir || p.dataDir, open: true })
      const key = norm(wd)
      if (this.projects[key]) this.projects[key].open = true
      this.ensureOrder(wd)
      this.subscribeProject(wd)
      // 其它窗口可能刚改过显示名/置顶/显示归档 → 对齐一次（低频事件）。
      this.reloadProjects().catch(() => {})
    },

    onWorkdirClosed(p) {
      const wd = p && (p.work_dir || p.workDir)
      if (!wd) return
      const key = norm(wd)
      if (this.projects[key]) this.projects[key].open = false
      // 区分「窗口关闭」（清单行仍在）与「显式移除」（行已删）→ 以清单为准收敛。
      this.reloadProjects().catch(() => {})
    },

    /** 事件订阅（组件 mount 一次；不在 store 内 watch）。
     * 返回**副本**：调用方可继续 push 自己的本地订阅，不会污染 store 缓存。 */
    bindEvents() {
      if (!this._unsubs) {
        this._unsubs = [
          mq.on(EventNames.workdirOpened, (p) => this.onWorkdirOpened(p)),
          mq.on(EventNames.workdirClosed, (p) => this.onWorkdirClosed(p)),
          // 跨窗口/跨来源收敛：唯一写入点（组件不再直接改 label/pinned/archived/order）。
          mq.on(EventNames.projectChanged, (p) => this.applyProjectChanged(p)),
          mq.on(EventNames.sessionMetaChanged, (p) => this.applySessionMetaChanged(p)),
        ]
      }
      return this._unsubs.slice()
    },

    /** 退订 store 级事件并清空缓存（幂等）。组件卸载必须调用。 */
    unbindEvents() {
      if (!this._unsubs) return
      const subs = this._unsubs
      this._unsubs = null
      for (const fn of subs) {
        try {
          fn()
        } catch (e) {
          console.warn('[workspaces] 退订事件失败:', e)
        }
      }
    },
  },
})

export { norm as workspaceKey }
