/**
 * sessionStatus —— 会话行左侧状态标识的**唯一聚合点**（工作区树 + 会话列表共用）。
 *
 * 状态优先级（定稿 2026-11-28）：
 *   等待回复（ask_user / 未答 ask） > 执行中（running turn） > 等待任务完成（后台任务树非终态）
 *   > 错误暂停（last_status=error） > idle 未读（正常终态且未查看） > 无（用户取消等）。
 *
 * 数据源：
 *   - `session-running-list`（内存快照，4s 轮询 + turn 生命周期事件触发刷新）；
 *   - `gui.ask.list`（宿主 Ask 缓存，跨窗口兜底）；
 *   - `data-tasktree-list`（只查**已加载**的会话，按需 + task-updated 增量复检）；
 *   - `data-session-list` 行字段 last_status / idle_unread（后端落 prjusr dialogs 行）。
 *
 * 本 store 只做展示聚合：不写业务数据；归档/置顶/清未读由调用方走 data-session-meta-set /
 * data-session-active-set。
 */
import { defineStore } from 'pinia'
import mq, { currentInstanceId } from '@ckfw/utils/mq.js'
import { EventNames } from '../events/event-names'
import { MsgTopics, FieldKeys, GuiAskListKeys } from '../events/msgkeys'
import { listRunningSessions } from '../api/chat'
import { sessionDialogOf } from '../api/session'
import { useSelectionStore } from './selection'
import { useWorkspacesStore } from './workspaces'

const RUNNING_POLL_MS = 4000
// 任务树快照探测的最小间隔：初始快照/事件驱动为主，避免每次列表刷新都对每个会话开库扫描
// （会与 server 写对话库竞争，曾经把 ask 自动答复/文件拖拽拖慢）。
const TASK_PROBE_TTL_MS = 60000
// 探测**串行**且相邻两次留间隙：前端→后端 publish 在单窗口通道上是串行的，任务树查询
// 较重（开对话库 + 扫表），并发探测会长时间占住通道，使同一窗口里的文件重命名/移动等
// 用户操作排队（e2e S-FT-03 实测启动后约 2s 的通道占用）。一次只发一个、之间留 250ms，
// 前台操作最多等一个探测的时长。
const TASK_PROBE_GAP_MS = 250

// 进程级单例轮询/订阅（Pinia state 只放展示数据；timer/退订句柄不进 state）。
let started = false
let pollTimer = null
let pollUnsubs = []
const lastTaskProbe = new Map() // sid -> 上次探测时刻（非响应式）

/** 会话状态枚举（组件按此映射图标/颜色/文案）。 */
export const SESSION_STATUS = {
  ASK: 'ask',
  RUNNING: 'running',
  TASK: 'task',
  ERROR: 'error',
  IDLE: 'idle',
  NONE: '',
}

function sidOf(session) {
  return String((session && (session.session_id || session.id)) || '')
}

function payloadSid(d) {
  return String((d && (d.session || d.session_id)) || '')
}

export const useSessionStatusStore = defineStore('sessionStatus', {
  state: () => ({
    running: {}, // sid -> { toolNames: string[] }
    asks: {}, // sid -> true（Ask 中心未答）
    taskActive: {}, // sid -> true（任务树有 pending/running）
    taskCount: {}, // sid -> 活动任务数（pending/running 节点数；hover 卡片展示）
    lastStatus: {}, // sid -> 最近终态（llm-complete 即时覆盖）
    idleUnread: {}, // sid -> bool（正常终态未读；点击会话清）
  }),

  actions: {
    /** 启动轮询 + 事件订阅（幂等；应用生命周期内常驻）。 */
    start() {
      if (started) return
      started = true
      pollUnsubs = [
        mq.on(EventNames.turnStart, () => this.refreshRunning()),
        mq.on(EventNames.llmComplete, (d) => this.onLlmComplete(d)),
        mq.on(EventNames.sessionNew, () => this.refreshRunning()),
        // 桥 mqTypeMap：task-updated → tasks.updated / task-done → tasks.done（前端主题名）。
        mq.on(EventNames.taskUpdated, (d) => this.onTaskUpdated(d)),
        mq.on(EventNames.taskEnded, (d) => this.onTaskUpdated(d)),
      ]
      pollTimer = setInterval(() => this.refresh(), RUNNING_POLL_MS)
      this.refresh()
    },

    stop() {
      if (pollTimer) clearInterval(pollTimer)
      pollTimer = null
      for (const fn of pollUnsubs) {
        try {
          fn()
        } catch (_) { /* noop */ }
      }
      pollUnsubs = []
      started = false
    },

    refresh() {
      return Promise.allSettled([this.refreshRunning(), this.refreshAsks()])
    },

    /** 拉一次运行态快照（只读；失败不抛，徽标非关键路径）。 */
    async refreshRunning() {
      try {
        this.applyRunning(await listRunningSessions())
      } catch (e) {
        console.warn('[sessionStatus] session-running-list failed:', e)
      }
    },

    applyRunning(list) {
      const next = {}
      for (const it of Array.isArray(list) ? list : []) {
        const sid = String((it && it.session_id) || '')
        if (!sid) continue
        next[sid] = {
          toolNames: Array.isArray(it.tool_names) ? it.tool_names : [],
          workDir: String(it.work_dir || ''),
        }
      }
      this.running = next
    },

    /** 拉一次 Ask 缓存（跨窗口兜底；失败不抛）。 */
    async refreshAsks() {
      try {
        const env = await mq.emit(EventNames.guiAskList, {}, { timeout: 5000 })
        const result = env && env.backend && env.backend.result
        const asks = result && Array.isArray(result[GuiAskListKeys.asks]) ? result[GuiAskListKeys.asks] : []
        const next = {}
        for (const it of asks) {
          const sid = String((it && (it.session || it.session_id)) || '')
          if (sid) next[sid] = true
        }
        this.asks = next
      } catch (e) {
        console.warn('[sessionStatus] gui.ask.list failed:', e)
      }
    },

    /**
     * 查询「后台任务树仍在跑」的会话（仅已加载会话；**串行**探测，间隔 TASK_PROBE_GAP_MS）。
     * task-updated 终态后按 session 单点复检，避免全量重扫。
     */
    async refreshTaskActive(sessions, workDir = '', dataDir = '', { force = false } = {}) {
      const now = Date.now()
      const list = (Array.isArray(sessions) ? sessions : []).filter((s) => {
        if (s?.archived) return false
        const sid = sidOf(s)
        if (!sid) return false
        // 执行中/等待回答时状态优先级已盖过「等待任务完成」→ 不必开库探测。
        if (this.running[sid] || this.asks[sid]) return false
        const last = lastTaskProbe.get(sid) || 0
        return force || now - last >= TASK_PROBE_TTL_MS
      })
      const queue = [...list]
      // 单 worker：并发探测在单窗口 publish 通道上不会更快（服务端按连接串行消费），
      // 反而一次性把多个重查询排进通道；串行 + 间隙让前台操作有机会插队。
      while (queue.length) {
        const s = queue.shift()
        const sid = sidOf(s)
        if (!sid) continue
        lastTaskProbe.set(sid, Date.now())
        try {
          const n = await this.probeTaskActive(sid, workDir, dataDir)
          this.taskCount[sid] = n
          this.taskActive[sid] = n > 0
        } catch (_) {
          this.taskCount[sid] = 0
          this.taskActive[sid] = false
        }
        if (queue.length) await new Promise((r) => setTimeout(r, TASK_PROBE_GAP_MS))
      }
    },

    async probeTaskActive(sessionId, workDir = '', dataDir = '') {
      const body = {
        top_session: sessionId,
        mode: 'full',
        work_dir: workDir,
        instance_id: currentInstanceId(),
      }
      if (dataDir) body.data_dir = dataDir
      const dlg = sessionDialogOf(sessionId)
      if (dlg) body.dialog_id = dlg
      const env = await mq.emit(MsgTopics.dataTasktreeList, body, { timeout: 10000 })
      const result = env && env.backend && env.backend.result
      const nodes = result && Array.isArray(result.nodes) ? result.nodes : []
      let n = 0
      for (const node of nodes) {
        const st = String((node && node.status) || '')
        if (st === 'pending' || st === 'running') n++
      }
      return n
    },

    /**
     * 会话列表载入后同步后端权威状态（last_status / idle_unread）。
     * 只补缺，不覆盖事件已写入的更新值（事件比列表更新）。
     */
    syncRows(sessions) {
      for (const s of Array.isArray(sessions) ? sessions : []) {
        const sid = sidOf(s)
        if (!sid) continue
        if (this.lastStatus[sid] === undefined) this.lastStatus[sid] = String(s.last_status || '')
        // idle/任务通知未读：列表可把「未读」置真；已读由点击 markRead 本地清（列表刷新不反弹）。
        if (s.idle_unread === true || s.notify_unread === true) this.idleUnread[sid] = true
        else if (this.idleUnread[sid] === undefined) this.idleUnread[sid] = false
      }
    },

    onLlmComplete(d) {
      const sid = payloadSid(d)
      if (!sid) return
      // 子会话轮次不改变主会话状态（列表条目 = 主会话）。
      if (Array.isArray(d.parents) && d.parents.length) return
      const status = String(d.status || '')
      this.lastStatus[sid] = status
      if (status === 'complete' || status === 'incomplete') {
        const active = this.isActiveSession(sid)
        this.idleUnread[sid] = !active
      } else {
        // 取消/中断无标识；错误由 last_status=error 显示。
        this.idleUnread[sid] = false
      }
      // 轮次结束 → 运行态刚释放；清探测缓存，待下一次列表刷新补「后台任务」快照。
      lastTaskProbe.delete(sid)
      this.refreshRunning()
    },

    onTaskUpdated(d) {
      const sid = payloadSid(d)
      if (!sid) return
      const state = String((d && d.state) || '')
      if (state === 'pending' || state === 'running') {
        this.taskActive[sid] = true
        if (!(this.taskCount[sid] > 0)) this.taskCount[sid] = 1
        return
      }
      // 终态：可能还有其它并行任务 → 短延迟单会话复检（不扫全量）。
      setTimeout(() => {
        const ws = useWorkspacesStore()
        for (const p of ws.projectList) {
          const row = (p.sessions || []).find((s) => sidOf(s) === sid)
          if (row) {
            lastTaskProbe.set(sid, Date.now())
            this.probeTaskActive(sid, p.workDir, p.dataDir)
              .then((v) => { this.taskCount[sid] = v; this.taskActive[sid] = v > 0 })
              .catch(() => { this.taskCount[sid] = 0; this.taskActive[sid] = false })
            return
          }
        }
      }, 400)
    },

    /** 当前窗口是否正在查看该会话（active tab / 全局活动会话）。 */
    isActiveSession(sid) {
      if (!sid) return false
      try {
        if (useSelectionStore().activeSessionId === sid) return true
      } catch (_) { /* pinia 未就绪 */ }
      try {
        return useWorkspacesStore().active.sessionId === sid
      } catch (_) {
        return false
      }
    },

    /** 点击会话 = 已读（立即清 idle 未读；后端 active-set 同步持久化）。 */
    markRead(sessionId) {
      const sid = String(sessionId || '')
      if (sid) this.idleUnread[sid] = false
    },

    /** 会话状态（按优先级返回 SESSION_STATUS.*）。 */
    statusOf(session) {
      const sid = sidOf(session)
      if (!sid) return SESSION_STATUS.NONE
      const run = this.running[sid]
      if (this.asks[sid] || (run && run.toolNames.includes('ask_user'))) return SESSION_STATUS.ASK
      if (run) return SESSION_STATUS.RUNNING
      if (this.taskActive[sid]) return SESSION_STATUS.TASK
      const last = this.lastStatus[sid] !== undefined ? this.lastStatus[sid] : String(session.last_status || '')
      if (last === 'error') return SESSION_STATUS.ERROR
      const idle =
        this.idleUnread[sid] !== undefined
          ? this.idleUnread[sid]
          : (session.idle_unread === true || session.notify_unread === true)
      if (idle) return SESSION_STATUS.IDLE
      return SESSION_STATUS.NONE
    },

    /** 单会话任务态复检（外部事件/点击刷新用）。 */
    async recheckTask(session, workDir = '', dataDir = '') {
      const sid = sidOf(session)
      if (!sid) return false
      lastTaskProbe.set(sid, Date.now())
      const n = await this.probeTaskActive(sid, workDir, dataDir).catch(() => 0)
      this.taskCount[sid] = n
      this.taskActive[sid] = n > 0
      return this.taskActive[sid]
    },

    /** 活动任务数（hover 卡片；未知 → 0）。 */
    taskCountOf(session) {
      const sid = sidOf(session)
      if (!sid) return 0
      const n = this.taskCount[sid]
      if (typeof n === 'number' && n > 0) return n
      return this.taskActive[sid] ? 1 : 0
    },
  },
})

export { sidOf as sessionIdOf }
