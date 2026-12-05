// Package runpub 定义 agent 执行器的公开方言：单 step 的输入/输出、工具派发的
// 同步结果、以及收口语义常量。它是 agent 根包与宿主执行器之间的**中立边界**，
// 不绑定任何具体 runner 实现。
//
// 为什么需要独立子包：执行器实现位于主仓（`llm/server/flowrun`），无法 import
// agent 的内部包；而 agent 根包不能反过来 import 执行器（会形成导入环）。因此
// 两侧共用这里的类型与常量，实现方只需满足 `agent.TurnRunner` 接口。
//
// 本包只放**可序列化/可比较的纯数据**与错误哨兵，不含 goroutine、I/O、Store
// 或策略实现；那些属于具体 runner。
package runpub

import (
	"context"
	"errors"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// ErrMaxSteps 表示本轮 LLM step 数达到上限（防失控循环）。
//
// 已产生的消息（assistant/tool）保留在 TurnResult.Messages 中，便于上层审计。
var ErrMaxSteps = errors.New("run: max steps exceeded")

// ErrStopped 表示轮内收到 TurnInputStop（或输入通道关闭），本轮按停止收口。
//
// 它与 ctx 取消不同：停止是上层显式请求，ctx 仍可能存活。停止不伪造 complete，
// 等待中的工具按 settled(cancelled) 上报。
var ErrStopped = errors.New("run: stopped")

// ErrNoInput 表示异步工具需要等待 TurnInputToolResult，但 TurnRequest 没有
// 提供 Input 通道（nil）。此时立即收口而不是永久阻塞。
var ErrNoInput = errors.New("run: pending tool requires input")

// ErrIncomplete 表示本轮输出被截断（Finish=length）且没有可用的自动续写额度。
//
// 已产生的 partial assistant 文本保留在 TurnResult.Messages 中，便于上层审计与
// 后续“继续”轮次复用上下文。
var ErrIncomplete = errors.New("run: incomplete")

// StepReply.Finish 的取值（"" 等价 FinishStop）。
const (
	FinishStop   = "stop"
	FinishLength = "length"
	FinishError  = "error"
)

// ContinuePrompt 是自动续写注入的 user 消息正文。
const ContinuePrompt = "继续"

// KindContinue 标记自动续写注入的 user 消息（宿主落库为同一轮内 Kind=continue）。
const KindContinue = "continue"

// StepRequest 是一次单 step 调用的输入。
//
// Messages/Tools 是宿主传入口的快照副本，Step 可以自由读写而不影响宿主。
type StepRequest struct {
	TurnID   string
	Model    string
	Messages []agent.Message
	Tools    []string
	// OnDelta 可选：Step 产生增量文本/思维链时调用。它是瞬态观察通道（不占 Seq、
	// 不写 Store），runner 立即转给 TurnRequest.OnDelta；nil = 不上报增量。
	// Step 若跨 goroutine 调用，需自行保证顺序。
	OnDelta func(StepDelta)
	// OnRetry 可选：报文级重试状态在 Step 执行过程中即时上报（非阻塞）。
	// runner 立即转成 TurnUpdate{Retry}，宿主据此逐次发 retry_scheduled/started。
	OnRetry func(agent.RetryState)
}

// StepDelta 是单 step 内的增量输出（文本/思维链）；不进入 assistant 消息正文。
type StepDelta struct {
	Text      string
	Reasoning string
}

// StepReply 是一次单 step 调用的结果。
//
// Reasoning 是思维链：随 assistant 消息保存/回传（不进入正文），也供 OnDelta
// 实时上屏。Finish 是模型/适配器给出的收口信号（"" 等价 FinishStop）：
//   - FinishStop / "": 正常结束；
//   - FinishLength: 输出被截断，由 runner 决定续写或 incomplete；
//   - FinishError: 本步失败，以 StepFailed 收口。
//
// Retry 是本步 LLM 报文的可见重试状态（可选）；runner 只折成 TurnUpdate.Retry，
// 不做报文级重试/退避。
type StepReply struct {
	Text      string
	Reasoning string
	ToolCalls []agent.ToolCall
	Usage     agent.Usage
	// UsageRaw 是上游 usage 的归一原始明细（reasoning / cached 等 provider 差异项）。
	// 只随 step 事件透传给宿主（计费/审计），不进入消息与累计 Usage。
	UsageRaw map[string]any
	Finish   string
	Retry    *agent.RetryState
}

// StepFunc 是单 step 的 LLM 调用：不负责工具派发、重试、等待或持久化。
type StepFunc func(ctx context.Context, req StepRequest) (StepReply, error)

// ToolOutcome 是一次工具派发的结果。
//
// Pending 表示工具改走异步：runner 先上报 waiting，再等待上层投递
// TurnInputToolResult；此时 Content/IsError 被忽略。
type ToolOutcome struct {
	Content string
	IsError bool
	Pending bool
	// Denied 是策略拒绝（工具实现未执行）：runner 落 ToolDenied 终态，
	// 回执固定为 deniedToolResult。与 Pending 互斥。
	Denied bool
	// Meta 是工具回执元数据（_meta）：同步回执透传到 tool 消息；
	// 异步回执由 TurnInputToolResult.Result.Meta 承担。
	Meta map[string]any
}

// ToolExecutor 同步派发一次工具调用。
//
// Pending 必须立即返回（不得在 Dispatch 内等待回执）；同步完成后返回
// Content/IsError。Dispatch 返回 error 表示派发本身失败（不是工具结果错误）。
type ToolExecutor interface {
	Dispatch(ctx context.Context, call agent.ToolCall) (ToolOutcome, error)
}
