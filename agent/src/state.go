// 本文件实现 docs/agent-runtime-optimization.md §5.11 的显式状态模型：
// 转移表、派生可中断性，以及纯字段更新（不发事件）。
//
// 约定：
//   - 转移只改变状态字段（Phase/Status/Outcome/Reason/时间戳/Idle），
//     事件由调用方在转移成功后补发（state_changed + 细粒度 turn_* / tool_* 事件）。
//   - 非法转移显式失败并包装 ErrIllegalTransition，不静默吸收。
//   - 终态不可翻转；deleted / settled / complete 等都是终态。
//   - Interruptibility 是派生值，不持久化，每次从 Inflight 重算。
package agent

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrIllegalTransition 是所有状态机非法转移错误的哨兵；调用方用 errors.Is 判定，
// 并映射到 CodeIllegalTransition。
var ErrIllegalTransition = errors.New("illegal transition")

// ── 转移表 ───────────────────────────────────────────────────────────

// stateChatTransitions 见 §5.11 / §5.6 生命周期。
var stateChatTransitions = map[ChatStatus][]ChatStatus{
	ChatCreated:   {ChatRestoring, ChatDeleted},
	ChatRestoring: {ChatIdle, ChatEmpty, ChatDeleted},
	ChatIdle:      {ChatBusy, ChatArchived, ChatDeleted, ChatEmpty},
	ChatBusy:      {ChatIdle, ChatArchived, ChatDeleted, ChatEmpty},
	ChatEmpty:     {ChatIdle, ChatBusy, ChatArchived, ChatDeleted},
	ChatArchived:  {ChatRestoring, ChatDeleted},
	ChatDeleting:  {ChatDeleted},
	ChatDeleted:   {}, // 终态
}

// stateTurnAwaitingTargets 是所有 awaiting_* 共用的出边：唤醒（running）、
// 重试、终态（含 superseded = Retry 替换）。
var stateTurnAwaitingTargets = []TurnStatus{
	TurnRunning,
	TurnRetrying,
	TurnComplete,
	TurnIncomplete,
	TurnError,
	TurnInterrupted,
	TurnSuperseded,
}

// stateTurnTransitions 见 §5.11.3。注意 awaiting_tool → awaiting_task 合法
// （任务型等待），awaiting_task → running 合法（三源唤醒）。
var stateTurnTransitions = map[TurnStatus][]TurnStatus{
	TurnPending: {TurnRunning, TurnError, TurnInterrupted},
	TurnRunning: {
		TurnAwaitingTool, TurnAwaitingTask, TurnAwaitingUser, TurnAwaitingContinue,
		TurnRetrying, TurnComplete, TurnIncomplete, TurnError, TurnInterrupted, TurnSuperseded,
	},
	// 唯独 awaiting_tool 还能转入 awaiting_task（同步工具返回 poll_after，§5.11.2）。
	// 工具内询问（ask_user）可把 awaiting_tool / awaiting_task 升级为 awaiting_user。
	TurnAwaitingTool:     append(slices.Clone(stateTurnAwaitingTargets), TurnAwaitingTask, TurnAwaitingUser),
	TurnAwaitingTask:     append(slices.Clone(stateTurnAwaitingTargets), TurnAwaitingUser),
	TurnAwaitingUser:     stateTurnAwaitingTargets,
	TurnAwaitingContinue: stateTurnAwaitingTargets,
	TurnRetrying:         {TurnRunning, TurnError, TurnInterrupted},
	TurnComplete:         {}, // 终态
	TurnIncomplete:       {}, // 终态
	TurnError:            {}, // 终态
	TurnInterrupted:      {}, // 终态
	TurnSuperseded:       {}, // 终态
}

// stateStepTransitions 见 §5.11。
var stateStepTransitions = map[StepStatus][]StepStatus{
	StepPending:   {StepRunning, StepCancelled},
	StepRunning:   {StepStreaming, StepToolBatch, StepRetrying, StepComplete, StepFailed, StepCancelled},
	StepStreaming: {StepToolBatch, StepRetrying, StepComplete, StepFailed, StepCancelled},
	StepToolBatch: {StepRetrying, StepComplete, StepFailed, StepCancelled},
	StepRetrying:  {StepRunning, StepFailed, StepCancelled},
	StepComplete:  {}, // 终态
	StepFailed:    {}, // 终态
	StepCancelled: {}, // 终态
}

// stateToolTransitions 是 §5.11.3 的 Phase 级转移表；settled 的 Outcome 约束
// 由 stateToolSettlementAllows 单独校验。
var stateToolTransitions = map[ToolPhase][]ToolPhase{
	ToolPending:    {ToolDispatched, ToolSettled},
	ToolDispatched: {ToolRunning, ToolWaiting, ToolSettled, ToolDetached},
	ToolRunning:    {ToolWaiting, ToolSettled, ToolDetached},
	ToolWaiting:    {ToolRunning, ToolSettled, ToolDetached},
	ToolDetached:   {ToolSettled},
	ToolSettled:    {}, // 终态
}

// ── 转移判定 ─────────────────────────────────────────────────────────

// stateAllowed 判定 from → to 是否在 table 内；自转移恒非法。
func stateAllowed[S ~string](table map[S][]S, from, to S) bool {
	if from == to {
		return false
	}
	return slices.Contains(table[from], to)
}

// CanTransition 判定 ChatStatus 的合法转移；自转移与未知状态恒为 false。
func (from ChatStatus) CanTransition(to ChatStatus) bool {
	return stateAllowed(stateChatTransitions, from, to)
}

// CanTransition 判定 TurnStatus 的合法转移；自转移与未知状态恒为 false。
func (from TurnStatus) CanTransition(to TurnStatus) bool {
	return stateAllowed(stateTurnTransitions, from, to)
}

// CanTransition 判定 StepStatus 的合法转移；自转移与未知状态恒为 false。
func (from StepStatus) CanTransition(to StepStatus) bool {
	return stateAllowed(stateStepTransitions, from, to)
}

// CanTransitionTool 判定 ToolPhase 的合法转移（不含 Outcome 约束）；
// 自转移与未知阶段恒为 false。
func CanTransitionTool(from, to ToolPhase) bool {
	return stateAllowed(stateToolTransitions, from, to)
}

// stateToolOutcomeValid 判定 Outcome 是否为已知枚举值。
func stateToolOutcomeValid(o ToolOutcome) bool {
	switch o {
	case ToolDone, ToolError, ToolCancelled, ToolInterrupted, ToolDenied:
		return true
	default:
		return false
	}
}

// stateToolSettlementAllows 判定 from 阶段进入 settled 时允许的 Outcome。
// 未派发就落终态可能是取消/中断（§5.11.3 的 pending 行），也可能是策略拒绝
// （G7：Dispatch 入口就被拒绝，工具实现从未运行）；已派发的阶段可接受全部终态。
func stateToolSettlementAllows(from ToolPhase, outcome ToolOutcome) bool {
	switch from {
	case ToolPending:
		return outcome == ToolCancelled || outcome == ToolInterrupted || outcome == ToolDenied
	case ToolDispatched, ToolRunning, ToolWaiting, ToolDetached:
		return stateToolOutcomeValid(outcome)
	default:
		return false
	}
}

// ── ToolCallState ────────────────────────────────────────────────────

// Transition 把工具调用推进到 to 阶段，并记录可选的 reason。
//
// 规则：
//   - Phase 已是 settled（终态）时任何转移都失败；
//   - 只有转移表中存在的边合法；自转移非法；
//   - 进入 settled 必须提供已知且与 from 阶段兼容的 Outcome；
//   - 非 settled 目标不接受 Outcome（Outcome 字段仅对 settled 有效）；
//   - 离开 waiting 时清空 WaitSpec / Interruptible，避免快照出现陈旧派生字段；
//     进入 waiting 的 Interruptible 由 RefreshInterruptible(meta) 设置。
//
// 错误均包装 ErrIllegalTransition；失败时状态保持不变。
func (s *ToolCallState) Transition(to ToolPhase, outcome ToolOutcome, reason string) error {
	if s == nil {
		return fmt.Errorf("%w: nil ToolCallState", ErrIllegalTransition)
	}
	from := s.Phase
	if from == ToolSettled {
		return fmt.Errorf("%w: tool %s: settled is terminal (outcome %q), attempted %q",
			ErrIllegalTransition, s.CallID, s.Outcome, to)
	}
	if from == to {
		return fmt.Errorf("%w: tool %s: %q -> %q is a self transition",
			ErrIllegalTransition, s.CallID, from, to)
	}
	if !CanTransitionTool(from, to) {
		return fmt.Errorf("%w: tool %s: %q -> %q", ErrIllegalTransition, s.CallID, from, to)
	}

	if to == ToolSettled {
		if outcome == "" {
			return fmt.Errorf("%w: tool %s: entering settled requires a non-empty outcome",
				ErrIllegalTransition, s.CallID)
		}
		if !stateToolOutcomeValid(outcome) {
			return fmt.Errorf("%w: tool %s: unknown outcome %q",
				ErrIllegalTransition, s.CallID, outcome)
		}
		if !stateToolSettlementAllows(from, outcome) {
			return fmt.Errorf("%w: tool %s: outcome %q not allowed from %q",
				ErrIllegalTransition, s.CallID, outcome, from)
		}
	} else if outcome != "" {
		return fmt.Errorf("%w: tool %s: outcome %q is only valid when entering settled (target %q)",
			ErrIllegalTransition, s.CallID, outcome, to)
	}

	s.Phase = to
	s.Reason = reason
	if to == ToolSettled {
		s.Outcome = outcome
	}
	if to != ToolWaiting {
		// WaitSpec 只在 waiting / detached 有意义；Interruptible 只对 waiting 有意义。
		if to != ToolDetached {
			s.Wait = WaitSpec{}
		}
		s.Interruptible = false
	}
	return nil
}

// RefreshInterruptible 按工具元数据重算当前等待的可抢占性：
// 只有 waiting 阶段才可能为 true，其余阶段恒为 false（§5.11.1）。
func (s *ToolCallState) RefreshInterruptible(meta ToolMeta) {
	if s == nil {
		return
	}
	s.Interruptible = s.Phase == ToolWaiting && meta.WaitInterruptible
}

// Preemptible 表示插话能否在该工具的当前等待上打楔子。
func (s *ToolCallState) Preemptible() bool {
	return s != nil && s.Phase == ToolWaiting && s.Interruptible
}

// ── 派生可中断性 ─────────────────────────────────────────────────────

// DeriveInterruptibility 从在飞工具集派生 Turn 的可中断能力（§5.11.1）：
//   - detached 与 settled 不阻塞 Turn，忽略；
//   - 无阻塞项，或全部阻塞项都是可抢占的 waiting => AllInterruptible；
//   - 全部阻塞项都不可抢占 => NotInterruptible；
//   - 其余（可抢占与不可抢占并存）=> Partial。
func DeriveInterruptibility(inflight []ToolCallState) Interruptibility {
	var blockers, preemptible int
	for i := range inflight {
		c := &inflight[i]
		if c.Phase == ToolDetached || c.Phase == ToolSettled {
			continue
		}
		blockers++
		if c.Preemptible() {
			preemptible++
		}
	}
	switch {
	case blockers == 0 || preemptible == blockers:
		return AllInterruptible
	case preemptible == 0:
		return NotInterruptible
	default:
		return Partial
	}
}

// RefreshInterruptibility 用 Inflight 重算并写入派生字段；不落库。
func (t *TurnState) RefreshInterruptibility() {
	if t == nil {
		return
	}
	t.Interruptibility = DeriveInterruptibility(t.Inflight)
}

// ── TurnState ────────────────────────────────────────────────────────

// Transition 把 Turn 推进到 to 状态；只更新字段，不发事件。
//   - 首次进入 running 时填 StartedAt；进入任一终态时填 EndedAt；
//   - error / incomplete / interrupted 把 reason 记入 Error 字段；
//   - 转移后按 Inflight 重算 Interruptibility。
//
// 错误包装 ErrIllegalTransition；失败时状态保持不变。
func (s *TurnState) Transition(to TurnStatus, reason string) error {
	if s == nil {
		return fmt.Errorf("%w: nil TurnState", ErrIllegalTransition)
	}
	from := s.Status
	if from == to {
		return fmt.Errorf("%w: turn %s: %q -> %q is a self transition",
			ErrIllegalTransition, s.TurnID, from, to)
	}
	if !from.CanTransition(to) {
		return fmt.Errorf("%w: turn %s: %q -> %q", ErrIllegalTransition, s.TurnID, from, to)
	}

	now := time.Now()
	s.Status = to
	switch to {
	case TurnRunning:
		if s.StartedAt.IsZero() {
			s.StartedAt = now
		}
	case TurnComplete, TurnSuperseded:
		s.EndedAt = now
	case TurnIncomplete, TurnError, TurnInterrupted:
		s.Error = reason
		s.EndedAt = now
	}
	s.RefreshInterruptibility()
	return nil
}

// ── ChatState ────────────────────────────────────────────────────────

// Transition 把 Chat 推进到 to 状态；只更新字段，不发事件。
// Idle 是派生视图：仅 idle 为 true。
//
// 错误包装 ErrIllegalTransition；失败时状态保持不变。
func (s *ChatState) Transition(to ChatStatus, reason string) error {
	if s == nil {
		return fmt.Errorf("%w: nil ChatState", ErrIllegalTransition)
	}
	from := s.Status
	if from == to {
		return fmt.Errorf("%w: chat %s: %q -> %q is a self transition",
			ErrIllegalTransition, s.ChatID, from, to)
	}
	if !from.CanTransition(to) {
		return fmt.Errorf("%w: chat %s: %q -> %q (reason %q)",
			ErrIllegalTransition, s.ChatID, from, to, reason)
	}
	s.Status = to
	s.Idle = to == ChatIdle
	return nil
}
