/**
 * 会话列表排序（2026-11-28 定稿）。
 *
 * 口径：
 *   - 置顶区 + 非置顶区，两区各自按「用户最近发消息时间」倒序；
 *   - 归档项单独置底（仅 show_archived 时展示），区内同样按用户活动倒序；
 *   - 用户活动 = `user_activity_at`（role=user 主会话消息；agent/任务/通知/改名都不刷新），
 *     旧行缺该字段 → 回落 `updated_at`（兼容）。
 *   - 会话**不支持拖拽**：排序键唯一，避免「拖拽顺序 vs 最新活动」双真相。
 */

/** 排序键：用户发消息时间 → 旧行回落 updated_at。 */
export function sessionActivityKey(session) {
  return String((session && (session.user_activity_at || session.updated_at)) || '')
}

/** 倒序比较（时间大在前；RFC3339 字典序可比较）。 */
export function compareSessionsByActivity(a, b) {
  const ka = sessionActivityKey(a)
  const kb = sessionActivityKey(b)
  if (ka !== kb) return kb.localeCompare(ka)
  return String(a?.session_id || a?.id || '').localeCompare(String(b?.session_id || b?.id || ''))
}

/** 列表分组：置顶区（活动倒序）+ 非置顶区（活动倒序）+ 归档区（可选，活动倒序）。 */
export function orderSessions(list, { showArchived = false } = {}) {
  const pinned = []
  const normal = []
  const archived = []
  for (const s of Array.isArray(list) ? list : []) {
    if (!s) continue
    if (s.archived) archived.push(s)
    else if (s.pinned) pinned.push(s)
    else normal.push(s)
  }
  pinned.sort(compareSessionsByActivity)
  normal.sort(compareSessionsByActivity)
  archived.sort(compareSessionsByActivity)
  return showArchived ? [...pinned, ...normal, ...archived] : [...pinned, ...normal]
}

/** 仅归档项（「清理归档」/ 归档过滤用）。 */
export function archivedSessions(list) {
  return (Array.isArray(list) ? list : [])
    .filter((s) => s && s.archived)
    .sort(compareSessionsByActivity)
}
