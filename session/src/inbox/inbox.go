// Package inbox 是轮次输入队列的**纯策略**（TURNRUN-1 批次 4，2H §3.2）。
//
// 状态词表唯一来源 = `chonkpilot-agent/types`（本包只做转发，不重复定义）。
//
// 只做判定，不写库、不持状态：
//   - Insertable / ClassifyAdd：当前相位是否允许「立即插入」，否则落 next_turn；
//   - CanPromote / CanDiscard / Consumable：显式提升、撤回、消费的前置判定；
//   - Degrade / Promote：insert ↔ next_turn 的降级与提升目标；
//   - LaneOfType / IsDurableType / IsEphemeralType：持久 lane（用户意图）与易失 lane 的分类。
//
// 状态机 pending / consumed / discarded 由调用方经 TurnStore 端口落库。
package inbox

import llmtypes "github.com/lsong98sh/chonkpilot-agent/types"

// Kind 是输入落型（唯一来源 = types.InboxType）。
type Kind = llmtypes.InboxType

const (
	// Insert = 立即插入当前运行轮（消费进入 messages）。
	Insert = llmtypes.InboxTypeInsert
	// NextTurn = 等本轮结束（或无轮时）起下一轮。
	NextTurn = llmtypes.InboxTypeNextTurn
)

// Lane 是输入队列的生命周期分类（唯一来源 = types.InboxLane）。
type Lane = llmtypes.InboxLane

const (
	LaneDurable   = llmtypes.InboxLaneDurable
	LaneEphemeral = llmtypes.InboxLaneEphemeral
)

// 输入类型取值（唯一来源 = types.InboxType*）。
const (
	TypeNextTurn   = llmtypes.InboxTypeNextTurn
	TypeInsert     = llmtypes.InboxTypeInsert
	TypeToolResult = llmtypes.InboxTypeToolResult
	TypeNotify     = llmtypes.InboxTypeNotify
	TypeControl    = llmtypes.InboxTypeControl
	TypeRuntime    = llmtypes.InboxTypeRuntime
)

// LaneOfType 返回类型所属 lane 与是否为已知类型。
// 未知类型 → ok=false（调用方按「不持久、不回放」保守处理）。
func LaneOfType(typ string) (Lane, bool) {
	return llmtypes.InboxLaneOf(llmtypes.InboxType(typ))
}

// IsDurableType 报告类型是否属于持久 lane（仅用户意图 next_turn / insert）。
func IsDurableType(typ string) bool { return llmtypes.InboxTypeDurable(llmtypes.InboxType(typ)) }

// IsEphemeralType 报告类型是否属于易失 lane（未知类型 → false）。
func IsEphemeralType(typ string) bool { return llmtypes.InboxTypeEphemeral(llmtypes.InboxType(typ)) }

// 状态取值（唯一来源 = types.InboxStatus*）。
const (
	StatusPending   = llmtypes.InboxStatusPending
	StatusConsumed  = llmtypes.InboxStatusConsumed
	StatusDiscarded = llmtypes.InboxStatusDiscarded
)

// Phase 是判定所需的相位快照（由调用方在锁内取一次）。
type Phase struct {
	// TurnOpen = 该实例/会话存在运行中的轮。
	TurnOpen bool
	// FrameBusy = 当前帧存在 pending / inflight 工具（= 可插入窗口）。
	FrameBusy bool
}

// Insertable 报告当前相位是否允许立即插入：
// 轮次仍在跑，且当前帧有在飞工具（toolPending / awaitJoin）。
// 流式输出期无在飞工具 → 不可插入（S2：入 inbox 等下一轮）。
func Insertable(p Phase) bool { return p.TurnOpen && p.FrameBusy }

// ClassifyAdd 返回新增输入的落型：可插入 → insert；否则 next_turn。
func ClassifyAdd(p Phase) Kind {
	if Insertable(p) {
		return Insert
	}
	return NextTurn
}

// CanPromote 判定 `next_turn → insert` 是否允许：
// 项仍 pending、当前为 next_turn、且相位可插入。
func CanPromote(status string, cur Kind, p Phase) bool {
	return status == StatusPending && cur == NextTurn && Insertable(p)
}

// CanDiscard 判定撤回是否允许：只作用于 pending（已消费 / 已撤回不再变更）。
func CanDiscard(status string) bool {
	return llmtypes.InboxStatusDiscardable(llmtypes.InboxStatus(status))
}

// Consumable 判定一条项是否仍可被消费：仅 pending。
// 用户可能在入队后撤回（discarded）→ 消费路径必须先问本函数，撤回优先于消费。
func Consumable(status string) bool {
	return llmtypes.InboxStatusConsumable(llmtypes.InboxStatus(status))
}

// Degrade 返回插入失败（轮已关 / 入队失败 / 非可插入相位）时的降级落型。
func Degrade(Kind) Kind { return NextTurn }

// Promote 返回显式提升后的落型。
func Promote(Kind) Kind { return Insert }
