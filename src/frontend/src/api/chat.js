import { EventNames } from '../events/event-names'
import { MsgTopics, SessionRunningListKeys } from '../events/msgkeys'
import mq from '@ckfw/utils/mq.js'
import { scopeOfSession } from './session'

// 域化改造（阶段三，20-gui）：send/队列出队不再走 SendChatMessage /
// SendNoticeTurn RPC，改为发布 llm-start 事件。turn 由前端自分配 uuid（客户端分配
// 语义，server llm-start 的 session/turn 必填）；桥把 llm-start 拆两步：
//   llm-start{session,turn,llm} + llm-send{type:text-user, content}
// 取消走 llm-cancel{session,turn}（21-llm-server），CancelChat RPC 已移除。

// 生成客户端自分配 id（uuid）：session / turn 均由前端分配（21-llm-server）。
function newUuid(prefix) {
  if (typeof crypto !== 'undefined' && crypto.randomUUID) return crypto.randomUUID()
  return prefix + '-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10)
}

// newTurnId 生成客户端自分配 turn id（uuid）。
export function newTurnId() {
  return newUuid('turn')
}

// newSessionId 生成客户端自分配 session id（uuid）。
export function newSessionId() {
  return newUuid('sess')
}

// applyLLMScope 给 llm-start 载荷补显式项目作用域（SESSION-SCOPE-1：一个窗口多 workdir）。
// 显式入参优先，其次取会话已登记的 scope；都没有 → 不写键（单项目窗口沿用实例绑定）。
function applyLLMScope(payload, sessionId, workDir = '', dataDir = '') {
  const sc = scopeOfSession(sessionId) || {}
  const wd = workDir || sc.workDir || ''
  const dd = dataDir || sc.dataDir || ''
  if (wd) payload.work_dir = wd
  if (dd) payload.data_dir = dd
  return payload
}

// 发布 llm-start（前端 send/队列出队时调用；载荷对齐 server 协议：
// session/turn 必填 + llm；q 文本随事件携带，由桥拆为 llm-send{text-user}）。
// scenarioId = 场景目录名/key（空 = 默认场景）。
// 返回 { turn, ack }：
//   - turn：前端自分配的 turn id（MessageList 用它过滤流事件，必须**同步**取用）；
//   - ack：/publish 应答 promise（桥同步受理：server 落库 session/turn 后才返回）
//     —— T5 方案 B 的「落库回执」，user 气泡据此渲染（不再乐观插入）。
// E-25：ack 同为请求-响应面，补 30s 超时（后端卡死 → resolve(null) → 发送端按未受理兜底）。
export function publishLLMStart(sessionId, text, llmName, thinkEnabled, effort, scenarioId, workDir = '', dataDir = '') {
  const turn = newTurnId()
  const payload = applyLLMScope({
    session: sessionId,
    turn: turn,
    llm: llmName || '',
    think: thinkEnabled || '',
    effort: effort || '',
    scenario_id: scenarioId || '',
    q: text,
  }, sessionId, workDir, dataDir)
  const ack = mq.emit(EventNames.llmStart, payload, { timeout: 30000 })
  return { turn, ack }
}

// ── INBOX（中途插话 / 等下一轮，2026-10-17；2026-11-01 语义调整）────────────
// 发送统一入口：落 prjusr inbox。`insert=true` = 用户点「插话」→ 登记插话意向，
// 可插入相位时该会话全部意向一次性批量插入；缺省 = 排队下一轮。
// 返回应答 promise：{ok, id, type}；type=insert 表示已登记插话意向。
// `instanceId` 可选：Ask 中心内嵌聊天面板需以**源会话实例**发送（否则 owner conflict）；
// 空 = 由 mq 自动注入当前窗口实例（既有行为）。
export function publishInboxAdd(sessionId, text, llmName, thinkEnabled, effort, scenarioId, insert = false, instanceId = '', workDir = '', dataDir = '') {
  const payload = {
    session: sessionId,
    llm: llmName || '',
    content: text,
    think: thinkEnabled || '',
    effort: effort || '',
    scenario_id: scenarioId || '',
    insert: !!insert,
  }
  if (instanceId) payload.instance_id = instanceId
  applyLLMScope(payload, sessionId, workDir, dataDir)
  return mq.emit(EventNames.llmInboxAdd, payload, { timeout: 10000 })
}

// 读回 inbox 项（status 缺省 = pending）：队列指示器 / 重启拉回。
export function listInbox(sessionId, status = 'pending', workDir = '', dataDir = '') {
  const payload = applyLLMScope({ session: sessionId, status }, sessionId, workDir, dataDir)
  return mq.emit(EventNames.llmInboxList, payload, { timeout: 10000 })
}

// 撤回 / 删除一条 inbox 项。
export function discardInbox(id) {
  return mq.emit(EventNames.llmInboxDiscard, { id }, { timeout: 10000 })
}

// 登记「插话」意向（next_turn → insert，pending；可传 ids 批量）；无运行轮时 = 「继续」消费。
export function promoteInbox(id) {
  return mq.emit(EventNames.llmInboxPromote, { id }, { timeout: 10000 })
}

// 取消「插话」意向（insert → next_turn，仍 pending）。
export function revertInbox(id) {
  return mq.emit(EventNames.llmInboxRevert, { id }, { timeout: 10000 })
}

// listRunningSessions 当前**在跑轮次**的会话清单（61 §4.2 `session-running-list`）：
// 服务端**只读内存快照**（busy 注册表，不落库），每项 `{session_id, turn, instance_id,
// tool_names}`（tool_names = 在飞/待派发工具名；有未答 ask 时服务端合成 `ask_user`），
// 覆盖本进程全部窗口（调用方按自己的会话列表过滤）。
export async function listRunningSessions() {
  const env = await mq.emit(MsgTopics.sessionRunningList, {}, { timeout: 10000 })
  const backend = env && env.backend
  if (!backend || !backend.ok) return []
  const r = backend.result && typeof backend.result === 'object' ? backend.result : {}
  const list = r[SessionRunningListKeys.list]
  return Array.isArray(list) ? list : []
}

/** 删除会话前取消其全部在跑轮次时的单项等待上限（llm-cancel 为事件面，超时即放弃该轮）。 */
export const CANCEL_RUNNING_TURN_TIMEOUT_MS = 5000

/**
 * cancelRunningTurnsOf 取消某会话的**全部**在跑轮次（含其它对话窗口 / 非当前会话）。
 *
 * 删除会话前调用：先读 `session-running-list` 快照，按 session_id 过滤出该会话的所有轮次，
 * 逐项 await `llm-cancel {session, turn, instance_id}`（server 按 session+turn 精确取消）。
 * 快照读取失败 → 返回 []（不阻断删除）；单项取消失败/超时 → warn 后继续其它轮次。
 *
 * deps 仅用于单测注入（listRunningSessions / emit）。
 */
export async function cancelRunningTurnsOf(sessionId, deps = {}) {
  if (!sessionId) return []
  const listRunning = deps.listRunningSessions || listRunningSessions
  const emit = deps.emit || ((topic, payload, context) => mq.emit(topic, payload, context))

  let list
  try {
    list = await listRunning()
  } catch (e) {
    console.warn('[chat] cancelRunningTurnsOf listRunningSessions failed:', e)
    return []
  }

  const turns = (Array.isArray(list) ? list : []).filter(
    (it) => it && it.session_id === sessionId
  )
  await Promise.all(
    turns.map((it) =>
      emit(
        EventNames.llmCancel,
        { session: sessionId, turn: it.turn, instance_id: it.instance_id },
        { timeout: CANCEL_RUNNING_TURN_TIMEOUT_MS }
      ).catch((e) => {
        console.warn('[chat] cancelRunningTurnsOf llm-cancel failed:', sessionId, it.turn, e)
      })
    )
  )
  return turns
}

// 发布「同轮次继续」llm-start（continue=true）：复用既有 turn（不新开 uuid turn），
// server 侧把注入的 user 消息标 Kind=continue（非新轮边界，拼接视为同一轮）。
// turn 为空时由 server 按 session 取最近一轮（桥不再为 continue 分配 turn）。
// 返回 { turn, ack }（turn 为空表示由后端解析；ack 语义同 publishLLMStart）。
export function publishLLMContinue(sessionId, text, turnId, llmName, thinkEnabled, effort, scenarioId, workDir = '', dataDir = '') {
  const payload = applyLLMScope({
    session: sessionId,
    turn: turnId || '',
    llm: llmName || '',
    think: thinkEnabled || '',
    effort: effort || '',
    scenario_id: scenarioId || '',
    continue: true,
    q: text,
  }, sessionId, workDir, dataDir)
  const ack = mq.emit(EventNames.llmStart, payload, { timeout: 30000 })
  return { turn: turnId || '', ack }
}

// ── 恢复（resume ≠ continue，2026-12-01）──────────────────────────────────
// 只针对**异常中断**（断网 / 强制退出 / abort）的主会话：末轮 interrupted、非用户取消、
// 且存在被中断的工具。用户主动取消不可恢复（纯推理中断用「继续」）。
// 服务端权威判定（前端只展示/触发），返回 {ok, resumable, running, turn, reason, tool_count, repaired}。
export function getResumeStatus(sessionId, dialogId = '', workDir = '', dataDir = '') {
  if (!sessionId) return Promise.resolve(null)
  const payload = applyLLMScope({ session: sessionId }, sessionId, workDir, dataDir)
  if (dialogId) payload.dialog_id = dialogId
  return mq.emit(EventNames.llmResumeStatus, payload, { timeout: 10000 }).then((env) => {
    const backend = env && env.backend
    if (!backend || backend.ok === false) return null
    return backend.result && typeof backend.result === 'object' ? backend.result : null
  })
}

// 发起恢复：受理后服务端异步预演（只读工具重跑 / 非只读标记中断）再同 turn 续跑；
// 进度经 `session-resume-progress` 推送，终态仍走 llm-complete（turn 复用）。
// 返回 {accepted, turn, error}。
export function publishResume(sessionId, turnId = '', dialogId = '', workDir = '', dataDir = '') {
  if (!sessionId) return Promise.resolve(null)
  const payload = applyLLMScope({ session: sessionId, turn: turnId || '' }, sessionId, workDir, dataDir)
  if (dialogId) payload.dialog_id = dialogId
  return mq.emit(EventNames.llmResume, payload, { timeout: 10000 }).then((env) => {
    const backend = env && env.backend
    if (!backend || backend.ok === false) {
      return { accepted: false, error: (backend && backend.errors && backend.errors[0]) || 'backend unreachable' }
    }
    return backend.result && typeof backend.result === 'object' ? backend.result : { accepted: true }
  })
}
