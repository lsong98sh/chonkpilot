// Package inbox 是轮次输入队列的**纯策略**（TURNRUN-1 批次 4，2H §3.2）。
//
// 只做判定，不写库、不持状态：
//   - Insertable / ClassifyAdd：当前相位是否允许「立即插入」，否则落 next_turn；
//   - CanPromote / CanDiscard / Consumable：显式提升、撤回、消费的前置判定；
//   - Degrade / Promote：insert ↔ next_turn 的降级与提升目标。
//
// 状态机 pending / consumed / discarded 由调用方经 TurnStore 端口落库。
package inbox

// Kind 是输入落型（与消息面 `llm-inbox-*` 的 `type` 取值逐字一致）。
type Kind string

const (
	// Insert = 立即插入当前运行轮（消费进入 messages）。
	Insert Kind = "insert"
	// NextTurn = 等本轮结束（或无轮时）起下一轮。
	NextTurn Kind = "next_turn"
)

// 状态取值（与数据面 `inbox_items.status` 逐字一致）。
const (
	StatusPending   = "pending"
	StatusConsumed  = "consumed"
	StatusDiscarded = "discarded"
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
func CanDiscard(status string) bool { return status == StatusPending }

// Consumable 判定一条项是否仍可被消费：仅 pending。
// 用户可能在入队后撤回（discarded）→ 消费路径必须先问本函数，撤回优先于消费。
func Consumable(status string) bool { return status == StatusPending }

// Degrade 返回插入失败（轮已关 / 入队失败 / 非可插入相位）时的降级落型。
func Degrade(Kind) Kind { return NextTurn }

// Promote 返回显式提升后的落型。
func Promote(Kind) Kind { return Insert }
