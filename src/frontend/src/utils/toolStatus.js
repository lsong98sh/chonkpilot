/**
 * toolStatus —— 工具调用状态的**唯一归一表**（前后端词表对齐）。
 *
 * 背景（2026-11-27 审查）：
 *   - 落库/线格式用 `completed`（chonkpilot-lib kernel.ToolStatusCompleted、61-messages.schema.json
 *     的 fieldDictionary.tool_call_status），前端展示态用 `done`；此前 MessageItem 只认 `done`，
 *     `completed` 落入 default 分支被渲染成「运行中」转圈（历史会话重载后所有已完成工具都像在跑）。
 *   - 未知/新增状态此前一律 fail-open 成 `running`（会误给停止/转异步入口），这里改为 fail-closed
 *     的 `unknown`：不伪装运行中，由 UI 显示中性问号图标。
 *
 * 展示态词表（**只有这 9 个值**）：
 *   pending / running / done / failed / cancelled / interrupted / detached / unknown
 *   （`running` 吸收 provisional：临时结果仍属执行中。）
 */

export const TOOL_STATUS_UNKNOWN = 'unknown'

const NORMALIZE = {
  // 正常执行链
  pending: 'pending',
  running: 'running',
  provisional: 'running',
  // 终态：completed 是 wire/DB 词，done 是前端既有展示词（两者等价）
  completed: 'done',
  complete: 'done',
  done: 'done',
  // 失败
  failed: 'failed',
  error: 'failed',
  // 取消 / 中断（不合并：取消=用户主动，中断=进程/网络断链）
  cancelled: 'cancelled',
  canceled: 'cancelled',
  // 本地乐观中间态（点停止 → 服务端终态到达前；仅前端产生）
  cancelling: 'cancelling',
  canceling: 'cancelling',
  interrupted: 'interrupted',
  // 转后台
  detached: 'detached',
}

/**
 * 归一一个工具状态值。
 * - 空 / 未知 → `unknown`（**不再**回落 running）；
 * - 大小写不敏感；
 * - 只返回上面 9 个展示态之一。
 */
export function normalizeToolStatus(status) {
  const s = String(status || '').trim().toLowerCase()
  return NORMALIZE[s] || TOOL_STATUS_UNKNOWN
}
