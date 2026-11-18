// 跨组件共享的**状态词表**（单一来源）。
//
// 约束与 types.go 一致：零外部 import、零业务逻辑；只放枚举与纯判定函数。
// chat / session / gateway / 宿主必须引用本文件，不得再各自定义同义字符串。
package llmtypes

// TurnStatus 是轮次状态（轮内状态 + 持久化终态共用）。
//
// 取值与数据面 `turns.status` 白名单一致：
//
//	pending / running / awaiting_tool / awaiting_user
//	complete / incomplete / error / interrupted
//
// `interrupted` 同时表示用户中断与进程重启遗留（既有产品语义）。
type TurnStatus string

const (
	TurnStatusPending                 = "pending"
	TurnStatusRunning                 = "running"
	TurnStatusAwaitingTool            = "awaiting_tool"
	TurnStatusAwaitingUser            = "awaiting_user"
	TurnStatusComplete                = "complete"
	TurnStatusIncomplete              = "incomplete"
	TurnStatusError        TurnStatus = "error"
	TurnStatusInterrupted             = "interrupted"
)

// TurnStatusTerminal 报告是否为终态（终态不可再推进）。
func TurnStatusTerminal(s TurnStatus) bool {
	switch s {
	case TurnStatusComplete, TurnStatusIncomplete, TurnStatusError, TurnStatusInterrupted:
		return true
	}
	return false
}

// TurnStatusValidTerminal 报告是否是可写入 `turns.status` 的终态值。
func TurnStatusValidTerminal(s TurnStatus) bool { return TurnStatusTerminal(s) }

// InboxType 是轮内/待处理输入的类型（与消息面 `type`、`inbox_items.type` 同值）。
type InboxType string

const (
	InboxTypeInsert     = "insert"
	InboxTypeNextTurn   = "next_turn"
	InboxTypeToolResult = "tool_result"
	InboxTypeNotify     = "notify"
	InboxTypeControl    = "control"
	InboxTypeRuntime    = "runtime"
)

// InboxLane 是输入队列的生命周期分类。
type InboxLane string

const (
	// InboxLaneDurable = 用户意图（next_turn / insert），落库、重启恢复。
	InboxLaneDurable = "durable"
	// InboxLaneEphemeral = 事实已在别处或已过期（tool_result / notify / control / runtime），不落库、不回放。
	InboxLaneEphemeral = "ephemeral"
)

// InboxLaneOf 返回类型所属 lane；未知类型 → ("", false)。
func InboxLaneOf(typ InboxType) (InboxLane, bool) {
	switch typ {
	case InboxTypeNextTurn, InboxTypeInsert:
		return InboxLaneDurable, true
	case InboxTypeToolResult, InboxTypeNotify, InboxTypeControl, InboxTypeRuntime:
		return InboxLaneEphemeral, true
	default:
		return "", false
	}
}

// InboxTypeDurable 报告是否属于持久 lane（仅用户意图）。
func InboxTypeDurable(typ InboxType) bool {
	lane, ok := InboxLaneOf(typ)
	return ok && lane == InboxLaneDurable
}

// InboxTypeEphemeral 报告是否属于易失 lane（未知类型 → false）。
func InboxTypeEphemeral(typ InboxType) bool {
	lane, ok := InboxLaneOf(typ)
	return ok && lane == InboxLaneEphemeral
}

// InboxStatus 是 `inbox_items.status` 的状态。
type InboxStatus string

const (
	InboxStatusPending   = "pending"
	InboxStatusConsumed  = "consumed"
	InboxStatusDiscarded = "discarded"
)

// InboxStatusConsumable 报告该状态是否可被消费（仅 pending）。
func InboxStatusConsumable(s InboxStatus) bool { return s == InboxStatusPending }

// InboxStatusDiscardable 报告该状态是否可撤回（仅 pending）。
func InboxStatusDiscardable(s InboxStatus) bool { return s == InboxStatusPending }

// TaskState 是任务/执行节点的状态（gateway exec、session tasktree 共用）。
//
// 非终态：pending / running / started / detached
// 终态：done / error / cancelled / interrupted
//
// `interrupted` 是“进程重启遗留、可重试”的终态：不再活动，但保留可查询/可重试。
type TaskState string

const (
	TaskStatePending     = "pending"
	TaskStateRunning     = "running"
	TaskStateStarted     = "started"
	TaskStateDetached    = "detached"
	TaskStateDone        = "done"
	TaskStateError       = "error"
	TaskStateCancelled   = "cancelled"
	TaskStateInterrupted = "interrupted"
)

// TaskStateTerminal 报告任务是否已终态（不可再执行，可清理）。
func TaskStateTerminal(s TaskState) bool {
	switch s {
	case TaskStateDone, TaskStateError, TaskStateCancelled, TaskStateInterrupted:
		return true
	}
	return false
}

// TaskStateActive 报告任务是否仍占用执行/会话资源。
//
// interrupted 不是活动态；detached 仍是活动态（底层执行可能仍在跑）。
func TaskStateActive(s TaskState) bool {
	switch s {
	case TaskStatePending, TaskStateRunning, TaskStateStarted, TaskStateDetached:
		return true
	}
	return false
}
