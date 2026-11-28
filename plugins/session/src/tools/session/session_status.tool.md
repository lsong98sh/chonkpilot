# 基本信息
```yaml
name: session_status
title: 查询会话状态
args: session_status --input={RAW-INPUT-FILE}
async: sync
category: session
hot: true
runtime: plugin
idempotent: true
output: stdout
timeout: 600
touch_files: false
```

# 摘要
查询某个会话（或其中某轮）的**持久化状态**与**最终回复文本**。

用于 `session_create` / `session_send` 以 `wait_sec=0` 返回 `running` 之后：父轮很快结束，此时
**没有执行中的工具**可承载结果、也没有 inbox 通知；`task_status` 依赖发起轮次仍存活，父轮结束后
不可用。本工具直接读库，因此**在任何轮次、任何会话里都能查**，并可 `wait_sec` 等待到终态。

典型用法：
1. `session_create(prompt=…, wait_sec=0)` → 得到 `session_id` + `state=running`；
2. 稍后 `session_status(session_id=…, wait_sec=60)` → `state=done` + `text` = 最终回复；
3. **自动巡检**：先看 `idle`。`idle=true` 才向该会话发下一轮；`idle=false`（在跑 / 有排队输入 /
   有未答 ask / 无法判定）本轮跳过或改用 `session_send(queue=true)` 排队。

# 参数
```json
{
  "type": "object",
  "properties": {
    "session_id": {
      "type": "string",
      "description": "目标会话 id；省略 = 本会话；\"@top\" = 当前顶层对话"
    },
    "turn_id": {
      "type": "string",
      "description": "可选：指定轮次；省略 = 最新轮"
    },
    "wait_sec": {
      "type": "integer",
      "minimum": 0,
      "maximum": 600,
      "description": "可选：轮次仍 running 时最多等待多少秒（缺省 0 = 立即返回）。不要在单次调用里长时间阻塞，建议 30–60 秒分段轮询"
    },
    "targets": {
      "type": "array",
      "items": { "type": "string" },
      "description": "可选：跨用户查询（语义同 session_search；private 模式点名他人 → permission_denied）"
    }
  }
}
```

# 返回值
```json
{
  "user": "alice",
  "session": { "session_id": "split-…", "dialog_id": "…", "title": "交付讨论", "turn_count": 2 },
  "state": "done",
  "turn_status": "done",
  "turn_id": "t-…",
  "text": "最终回复正文…",
  "updated_at": "2026-11-15T10:00:00.000000000Z",
  "waited_ms": 420,
  "idle": true,
  "busy": false,
  "pending": { "inbox": 0, "asks": 0, "known": true }
}
```

字段口径：

- `state`：`running` / `done` / `incomplete` / `error` / `interrupted` / `cancelled` / `not_started`
  （`turn_status` 是库内原始值，便于诊断）。
- `text`：该轮最后一条 assistant 正文（终态 = 最终回复）；无正文时为空。
- `output`：仅 `state=running` 时出现，= 已产出的部分文本（可能为空）。
- `waited_ms`：本次调用实际等待时长（含首次读取）。

`idle` / `busy` / `pending`（巡检用，宿主内存态 + 持久队列）：

- `idle=true` = **严格空闲**：没在跑 + 没有待消费输入（用户排队 / `next_run` / `session_send(queue=true)`）
  + 没有未答 ask，且最新轮不是 `running`/`unknown`。只有这时才适合自动发下一轮。
- `busy=true` = 该会话当前有运行轮（与 `state=running` 互为印证；不同窗口竞争时以 busy 为准）。
- `pending.inbox` = durable 排队项数；`pending.asks` = 未答 ask 数。
- `pending.known=false` = 无法判定（实例未登记 / inbox 读取失败 / 跨用户会话）→ `idle` 恒 false、
  计数为 `-1`；此时**不要**自动续推。
- `not_started` 且无排队 → `idle=true`（没有在跑的东西）。

`not_found` = 会话 / 指定轮次不存在；`permission_denied` = 跨用户模式不允许。查询不会修改会话。