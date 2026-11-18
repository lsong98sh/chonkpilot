package runner

import (
	"context"
	"sync"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
)

// Lifecycle 是一轮的生命周期闸门（TURNRUN-1 批次 5，2H §3.1「turn 生命周期」）。
//
// 职责 = 创建 / 关闭 / 收尾三件事的**唯一判定点**，与迁移前 llm/server 的
// `turnCtx.once` + `done` + `finishOnce` 逐项等价：
//   - 创建：`NewLifecycle(cancel)`（cancel 由宿主按自身 ctx 派生后注入）；
//   - 关闭：`Close()` 幂等 —— 先 cancel 再关 done（顺序与迁移前一致）；
//   - 收尾：`BeginFinish()` 申请**唯一终态**权（并发完成 / 取消只允许一次落库与广播）。
type Lifecycle struct {
	once       sync.Once
	finishOnce sync.Once
	done       chan struct{}
	cancel     context.CancelFunc
}

// NewLifecycle 构造一轮的生命周期闸门。cancel 可为 nil（仅状态语义；Close 时跳过取消）。
func NewLifecycle(cancel context.CancelFunc) *Lifecycle {
	return &Lifecycle{done: make(chan struct{}), cancel: cancel}
}

// Done 返回关闭信号通道（nil 接收者 / 未构造 → nil 通道，永不关闭）。
func (l *Lifecycle) Done() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.done
}

// Close 关闭本轮（幂等）：先取消 ctx，再关闭 done。快照与终态由唯一终态路径写，此处不写。
func (l *Lifecycle) Close() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.cancel != nil {
			l.cancel()
		}
		if l.done != nil {
			close(l.done)
		}
	})
}

// Closed 报告是否已关闭（nil 接收者 = 未关闭）。
func (l *Lifecycle) Closed() bool {
	if l == nil || l.done == nil {
		return false
	}
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

// BeginFinish 申请本轮的**唯一终态**权：true = 本次为唯一终态，false = 已有终态（静默跳过）。
func (l *Lifecycle) BeginFinish() bool {
	if l == nil {
		return true
	}
	first := false
	l.finishOnce.Do(func() { first = true })
	return first
}

// FollowUp 是轮次终态后的续轮动作（纯决策；IO 由宿主的落库 / inbox 端口执行）。
type FollowUp struct {
	// ConsumeNextTurn = 消费 `next_turn` 项起新一轮（主轮次正常结束）。
	ConsumeNextTurn bool
	// DiscardNextRun = 丢弃本 turn 的 LLM 排队项（主轮次非正常终态，避免「僵尸提示词」）。
	DiscardNextRun bool
}

// DecideFollowUp 把「终态 + 是否子轮次」映射为续轮动作（口径与迁移前 `finish` 逐项一致）：
//   - complete / incomplete 且主轮次 → 消费 next_turn；
//   - 其余终态（error / interrupted / cancelled）且主轮次 → 丢弃本 turn 的 LLM 排队项；
//   - 子轮次（hasParents）→ 两者皆否（子会话 / 群聊由各自调度器驱动）。
func DecideFollowUp(status string, hasParents bool) FollowUp {
	if hasParents {
		return FollowUp{}
	}
	switch llmtypes.TurnStatus(status) {
	case llmtypes.TurnStatusComplete, llmtypes.TurnStatusIncomplete:
		return FollowUp{ConsumeNextTurn: true}
	}
	return FollowUp{DiscardNextRun: true}
}
