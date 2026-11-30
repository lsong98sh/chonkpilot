// Package run 是 agent 的执行内核（P3.1 的下沉目标）。
//
// 当前实现（P3.1 步骤 4）：LLM step 循环 + 同步工具派发 + 按 call 顺序回填
// tool 消息；异步（Pending）工具由 runner goroutine 阻塞等待
// TurnInputToolResult / TurnInputStop，不阻塞 Chat 的命令循环；等待期间与
// 每个步边界都会消费 TurnInputMessage（插话），并以
// TurnUpdateInbox/InboxConsumed 回执替代 Chat 的内部等待。
// 每步结束按 StepReply.Finish 收口（stop/正常、error、length+自动续写），并把
// StepReply.Retry 原样上报为 TurnUpdate.Retry（retry_* 的权威状态仍由 Chat 维护）。
// 它只依赖 agent 端口类型（TurnRequest/TurnUpdate/TurnResult/Message），
// 不 import chat/chatadapter，保持 agent 核心零外部依赖；internal 可见性
// 保证它只对 github.com/lsong98sh/chonkpilot-agent/agent/... 开放，
// 主仓无法直接依赖。
//
// 仍未接管（P3.1 步骤 5 及后续）：runner 主动创建 ask（TurnUpdateAsk 仍由上层
// 投递回执）、task poll，以及 Agent.Config/Chat 的默认接线。runner 不写
// Store/事件、不消费 TurnRequest.Insert、不改写 req.Messages：这些仍由 Chat 负责。
//
// 报文级 LLM 重试/退避不在本包实现：RetryState 由 StepFunc（其背后的 LLM
// 适配器）产生并随 StepReply 返回，runner 只负责上报，不 sleep、不重放 Step。
package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// ErrMaxSteps 表示本轮 step 数达到 Config.MaxSteps 上限（防失控循环）。
//
// 已产生的消息（assistant/tool）保留在 TurnResult.Messages 中，便于上层审计。
var ErrMaxSteps = errors.New("run: max steps exceeded")

// ErrStopped 表示轮内收到 TurnInputStop（或输入通道关闭），本轮按停止收口。
//
// 它与 ctx 取消不同：停止是上层显式请求，ctx 仍可能存活。停止不伪造 complete，
// 等待中的工具按 settled(cancelled) 上报。
var ErrStopped = errors.New("run: stopped")

// ErrNoInput 表示 Pending 工具需要等待 TurnInputToolResult，但 TurnRequest
// 没有提供 Input 通道（nil）。此时立即收口而不是永久阻塞。
var ErrNoInput = errors.New("run: pending tool requires input")

// ErrIncomplete 表示本轮输出被截断（Finish=length）且没有可用的自动续写额度。
//
// 已产生的 partial assistant 文本保留在 TurnResult.Messages 中，便于上层审计与
// 后续“继续”轮次复用上下文（与旧引擎 length → incomplete 的词表一致）。
var ErrIncomplete = errors.New("run: incomplete")

// errFinishError 表示 StepFunc 显式声明本步失败（Finish=error）。
//
// 它与 StepFunc 返回 error 的区别：Step 已经产出（可能部分）文本并完成计费，
// 只是结果不可用；runner 以 StepFailed 收口并保留已追加的消息。
var errFinishError = errors.New(finishErrorReason)

// StepReply.Finish 的取值（"" 等价 FinishStop）。
const (
	FinishStop   = "stop"
	FinishLength = "length"
	FinishError  = "error"
)

// finishErrorReason 是 Finish=error 时 TurnResult.Err / StepFailed.Reason 的稳定原因码。
const finishErrorReason = "run: finish=error"

// ContinuePrompt 是自动续写注入的 user 消息正文（与旧引擎 / 生产默认值一致）。
const ContinuePrompt = "继续"

// errStepRequired 表示 New 时没有注入 Step，无法执行任何 turn。
var errStepRequired = errors.New("run: Step required")

// defaultMaxSteps 是 Config.MaxSteps <= 0 时的步数上限。
const defaultMaxSteps = 16

// noToolExecutorContent 是没有注入 ToolExecutor 时合成的工具回执正文。
const noToolExecutorContent = "[no tool executor]"

// deniedToolResult 是策略拒绝的固定回执（G7：调用未派发到工具实现）。
const deniedToolResult = `{"ok":false,"error":"tool_denied"}`

// StepRequest 是一次单 step 调用的输入。
//
// Messages/Tools 是 Chat 传入口的快照副本，Step 可以自由读写而不影响 Chat。
type StepRequest struct {
	TurnID   string
	Model    string
	Messages []agent.Message
	Tools    []string
	// OnDelta 可选：Step 产生增量文本/思维链时调用。它是瞬态观察通道（不占 Seq、
	// 不写 Store），runner 立即转给 TurnRequest.OnDelta；nil = 不上报增量。
	// Step 若跨 goroutine 调用，需自行保证顺序（runner 侧扇出是非阻塞的）。
	OnDelta func(StepDelta)
	// OnRetry 可选：报文级重试状态在 Step 执行过程中即时上报（非阻塞）。
	// runner 立即转成 TurnUpdate{Retry}，Chat 据此逐次发 retry_scheduled/started。
	OnRetry func(agent.RetryState)
}

// StepDelta 是单 step 内的增量输出（文本/思维链）；不进入 assistant 消息正文。
type StepDelta struct {
	Text      string
	Reasoning string
}

// StepReply 是一次单 step 调用的结果。
//
// Reasoning 是思维链：随 assistant 消息保存/回传（与旧引擎一致，不进入正文），
// 也供 OnDelta 实时上屏。
//
// Finish 是模型/适配器给出的收口信号（"" 等价 FinishStop）：
//   - FinishStop / "": 正常结束；
//   - FinishLength: 输出被截断，按 Config.AutoContinue 决定续写或 ErrIncomplete；
//   - FinishError: 本步失败，以 StepFailed 收口并返回 finishErrorReason。
//
// Retry 是本步 LLM 报文的可见重试状态（可选，由适配器决定是否上报）；runner
// 只把它折成 TurnUpdate.Retry 交给上层，不做报文级重试/退避。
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
// Pending 表示工具改走异步：runner 先上报 waiting，再阻塞等待上层投递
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

// Config 是 Runner 的依赖注入点。
type Config struct {
	Step StepFunc
	// Tools 为 nil 时，所有工具调用都合成 "[no tool executor]" 错误回执并继续。
	Tools ToolExecutor
	// MaxSteps <= 0 时使用 defaultMaxSteps（16）。自动续写同样计入步数。
	MaxSteps int

	// AutoContinue 开启 Finish=length 的语义级续写（RETRY-2）：同一 turn 内追加
	// ContinuePrompt 后继续下一步。false（零值）= 不续写。
	AutoContinue bool
	// AutoContinueMax 是每轮最多自动续写次数；<=0 = 不续写（即使 AutoContinue=true），
	// 用尽后以 ErrIncomplete 收口。
	AutoContinueMax int
	// AutoContinueDelay 是续写前的宽限期（<=0 = 不等待）。等待期间收到插话即提前
	// 进入下一步，Stop/ctx 取消立即生效。
	AutoContinueDelay time.Duration

	// PendingPlaceholder 是非空时，异步工具等待期在该 call 之后插入一条占位 tool
	// 消息（回执到达后就地替换）。作用：等待期间若发生插话并跑插入帧，LLM 上下文
	// 仍是 assistant.tool_calls → tool → user（协议合法），与旧引擎同口径。
	PendingPlaceholder string
	// ContinueText 是自动续写注入的 user 消息正文（空 = ContinuePrompt）。
	ContinueText string

	// ToolMeta 是工具自身声明的能力（宿主从 gateway `_meta` / 能力文档转换）。
	// 缺失（nil / 无该工具）→ defaultToolMeta()：保持历史行为（等待可插话、
	// 协作取消）；声明只用于收窄，不改变未声明工具的既有语义。
	ToolMeta map[string]agent.ToolMeta

	// Policies 是可替换策略集合；零值 = 全部走历史默认。
	Policies agent.Policies
}

// Runner 是 agent.TurnRunner 的 step/tool 循环实现。
type Runner struct {
	cfg Config
	// held 缓存乱序/异调用的工具回执（嵌套插入帧时主调用与插入调用交替到达）。
	// 仅 runner goroutine 访问，无需锁。
	held map[string]agent.ToolResult
}

var _ agent.TurnRunner = (*Runner)(nil)

// New 用给定依赖构造 Runner；Step 为 nil 时 RunTurn 立即报错。
func New(cfg Config) *Runner { return &Runner{cfg: cfg, held: make(map[string]agent.ToolResult)} }

// takeHeld 取出已缓存的工具回执（按 call ID）。
func (r *Runner) takeHeld(callID string) (agent.ToolResult, bool) {
	if len(r.held) == 0 || callID == "" {
		return agent.ToolResult{}, false
	}
	res, ok := r.held[callID]
	if ok {
		delete(r.held, callID)
	}
	return res, ok
}

// callStep 构造单步请求（消息/工具副本 + OnDelta 转发）并调用 StepFunc。
func (r *Runner) callStep(ctx context.Context, req agent.TurnRequest, buf *turnBuffer, step int, model string) (StepReply, error) {
	stepReq := StepRequest{
		TurnID:   req.TurnID,
		Model:    model,
		Messages: append([]agent.Message(nil), buf.msgs...),
		Tools:    append([]string(nil), req.Tools...),
	}
	if req.OnUpdate != nil {
		stepReq.OnRetry = func(r agent.RetryState) {
			cp := r
			req.OnUpdate(agent.TurnUpdate{Retry: &cp})
		}
	}
	if req.OnDelta != nil {
		onDelta := req.OnDelta
		stepReq.OnDelta = func(d StepDelta) {
			onDelta(agent.MessageDelta{
				TurnID:    req.TurnID,
				Step:      step,
				Text:      d.Text,
				Reasoning: d.Reasoning,
			})
		}
	}
	return r.cfg.Step(ctx, stepReq)
}

// KindContinue 标记自动续写注入的 user 消息（宿主落库为正轮内的 Kind=continue 行）。
const KindContinue = "continue"

// maxInsertToolRounds 限制插入帧内“工具 → 再请求”的轮数，防模型死循环（安全阀）。
const maxInsertToolRounds = 4

// runInsertStep 在 Pending 等待期执行“插入帧”：插话已进入上下文，立即请求 LLM 并追加
// assistant 回答；若模型在插入帧内发起工具调用，按 call 顺序派发并等待回执（嵌套），
// 有回执后在同一插入帧内继续请求，直到无工具调用（对齐旧引擎的嵌套插入语义）。
//
// 等待期主调用的回执若先到达，缓存进 held，由外层 await 继续消费。
func (r *Runner) runInsertStep(ctx context.Context, req agent.TurnRequest, buf *turnBuffer, step int, model string) (agent.Usage, error) {
	var usage agent.Usage
	for round := 0; ; round++ {
		reply, err := r.callStep(ctx, req, buf, step, model)
		if err != nil {
			return usage, err
		}
		usage = addUsage(usage, reply.Usage)
		if reply.Text != "" || len(reply.ToolCalls) > 0 {
			buf.append(agent.Message{
				Role:      agent.RoleAssistant,
				Text:      reply.Text,
				Reasoning: reply.Reasoning,
				ToolCalls: reply.ToolCalls,
			})
		}
		if reply.Finish == FinishError {
			return usage, errFinishError
		}
		if len(reply.ToolCalls) == 0 || round >= maxInsertToolRounds {
			return usage, nil
		}
		for _, call := range reply.ToolCalls {
			msg, u, terminal, ierr := r.execInsertTool(ctx, req, buf, step, model, call)
			usage = addUsage(usage, u)
			if terminal {
				return usage, ierr
			}
			buf.append(msg)
		}
	}
}

// execInsertTool 派发插入帧内的一次工具调用并等待回执（Pending 时嵌套等待）。
// 返回要追加的 tool 消息；terminal=true 表示本轮需立即收口（stop/ctx 取消）。
func (r *Runner) execInsertTool(ctx context.Context, req agent.TurnRequest, buf *turnBuffer, step int, model string, call agent.ToolCall) (agent.Message, agent.Usage, bool, error) {
	emitToolRunning(req.OnUpdate, call)
	if r.cfg.Tools == nil {
		emitToolSettled(req.OnUpdate, call, agent.ToolError, "no_tool_executor")
		return agent.Message{Role: agent.RoleTool, ToolCallID: call.ID, Text: noToolExecutorContent}, agent.Usage{}, false, nil
	}
	outcome, err := r.cfg.Tools.Dispatch(ctx, call)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ctxErr.Error())
			return agent.Message{}, agent.Usage{}, true, ctxErr
		}
		emitToolSettled(req.OnUpdate, call, agent.ToolError, "dispatch_error")
		return agent.Message{Role: agent.RoleTool, ToolCallID: call.ID, Text: err.Error()}, agent.Usage{}, false, nil
	}
	if outcome.Denied {
		emitToolSettled(req.OnUpdate, call, agent.ToolDenied, "policy")
		content := outcome.Content
		if content == "" {
			content = deniedToolResult
		}
		return agent.Message{Role: agent.RoleTool, ToolCallID: call.ID, Text: content}, agent.Usage{}, false, nil
	}
	if outcome.Pending {
		emitToolWaiting(req.OnUpdate, call)
		res := r.awaitToolResult(ctx, req, buf, step, model, call, true)
		if res.terminal {
			return agent.Message{}, res.usage, true, res.err
		}
		return agent.Message{Role: agent.RoleTool, ToolCallID: call.ID, Text: res.content, Meta: res.meta}, res.usage, false, nil
	}
	settle := agent.ToolDone
	if outcome.IsError {
		settle = agent.ToolError
	}
	emitToolSettled(req.OnUpdate, call, settle, "")
	return agent.Message{Role: agent.RoleTool, ToolCallID: call.ID, Text: outcome.Content, Meta: outcome.Meta}, agent.Usage{}, false, nil
}

// RunTurn 执行一次 turn：step ↔ 工具循环，直到无工具调用或需要收口。
//
// 事件顺序（Step.Index 从 0 起）：
//
//	每步:      step running -> [retry(可选, Retry 非 nil)] -> step complete
//	finish=error: step running -> [retry] -> step failed(Reason=run: finish=error)
//	finish=length: step complete -> 追加 user「继续」->（宽限期）-> 下一步 running
//	               （额度用尽：step complete + ErrIncomplete）
//	同步工具:  tool running(call ID/Name) -> tool settled(done/error)
//	异步工具:  tool running -> tool waiting(WaitResult + interruptible) -> tool settled
//	插话消费:  inbox consumed(InboxID)（每条用户消息恰好一次）
//	step 失败: step running -> step failed（Reason = err）
//	ctx 取消:  step running -> step cancelled；工具按 settled(interrupted/cancelled)
//	停止:      等待中的工具 settled(cancelled)，或步边界直接收口；本轮以 ErrStopped 返回
//
// 工具按模型给出的 call 顺序串行执行与回填（不并发）；tool 消息只带
// ToolCallID + Text。Usage 按 step 累加（自动续写的 step 同样计入）。
// TurnResult.Messages 只含本轮新增消息，不含 req.Messages（插话消息算本轮新增，
// 按到达顺序插入；自动续写的「继续」消息同样算本轮新增）。
//
// 步边界（每步调用 Step 之前）非阻塞排空 req.Input：插话进入上下文，
// Stop/通道关闭立即收口（不伪造 step 事件）。自动续写的宽限期等待是唯一的
// 主动等待：它同样只等 timer/ctx/Stop/插话，不裸 sleep。
//
// Step 为 nil 时不发任何 update，直接返回 errStepRequired。
func (r *Runner) RunTurn(ctx context.Context, req agent.TurnRequest) (agent.TurnResult, error) {
	if r.cfg.Step == nil {
		return agent.TurnResult{Err: errStepRequired.Error()}, errStepRequired
	}

	model := req.Actor.LLM.Model
	provider := req.Actor.LLM.Provider
	// 按工具声明覆盖事件里的 Interruptible / CancelMode（未声明 → 历史默认）。
	req.OnUpdate = r.instrumentUpdates(req.OnUpdate)
	// buf.msgs 是本轮上下文（req.Messages 的副本，逐步追加）；buf.out 只保留本轮新增。
	buf := &turnBuffer{
		msgs:     append([]agent.Message(nil), req.Messages...),
		out:      make([]agent.Message, 0, 2),
		onUpdate: req.OnUpdate,
	}
	var usage agent.Usage
	// continues 是本轮已自动续写次数（AutoContinueMax 是硬预算）。
	continues := 0

	maxSteps := r.cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}

	for step := 0; ; step++ {
		if step >= maxSteps {
			// 已产生的消息保留：上层仍能审计最后一轮的工具调用。
			return agent.TurnResult{Messages: buf.out, Usage: usage, Err: ErrMaxSteps.Error()}, ErrMaxSteps
		}

		// 步边界安全点：只消费“已到达”的输入，不等待（不改变 Step 的零逻辑等待）。
		// 插话在此进入下一步上下文；Stop/通道关闭直接收口，不伪造 step 事件。
		if err := r.drainInputs(ctx, req, buf); err != nil {
			return agent.TurnResult{Messages: buf.out, Usage: usage, Err: err.Error()}, err
		}

		emitStep(req.OnUpdate, step, provider, model, agent.StepRunning, nil, "")

		reply, err := r.callStep(ctx, req, buf, step, model)
		if err != nil {
			// ctx 取消优先于 Step 返回的错误：只要 ctx 已结束，不论 Step 返回
			// 什么错误，都按 cancelled 上报并返回 ctx 错误（与旧引擎语义一致）。
			if ctxErr := ctx.Err(); ctxErr != nil {
				emitStep(req.OnUpdate, step, provider, model, agent.StepCancelled, nil, ctxErr.Error())
				return agent.TurnResult{Messages: buf.out, Usage: usage, Err: ctxErr.Error()}, ctxErr
			}
			emitStep(req.OnUpdate, step, provider, model, agent.StepFailed, nil, err.Error())
			return agent.TurnResult{Messages: buf.out, Usage: usage, Err: err.Error()}, err
		}

		usage = addUsage(usage, reply.Usage)

		// 旧引擎对空回复也不追加 assistant 消息；这里沿用该语义。
		// Finish=length 的 partial 文本同样保留（续写前的上下文与审计依据）。
		if reply.Text != "" || len(reply.ToolCalls) > 0 {
			buf.append(agent.Message{
				Role:      agent.RoleAssistant,
				Text:      reply.Text,
				Reasoning: reply.Reasoning,
				ToolCalls: reply.ToolCalls,
			})
		}

		// Retry 先于 step 终态上报：Chat.handleTurnUpdate 在 Kind 分派之前处理
		// Retry，零 Kind 帧即可（避免同一 step 重复发 complete）；先 scheduled 后
		// complete 的顺序也让 Chat 的 maybeRetrySucceeded 看到真实进展。
		emitRetry(req.OnUpdate, reply.Retry)

		switch reply.Finish {
		case FinishError:
			// 本步明确失败：complete 是终态、不能再转 failed，故只发 failed。
			// 已追加的部分文本保留在 out，便于上层审计。
			emitStep(req.OnUpdate, step, provider, model, agent.StepFailed, nil, finishErrorReason)
			return agent.TurnResult{Messages: buf.out, Usage: usage, Err: finishErrorReason}, errFinishError
		case FinishLength:
			emitStep(req.OnUpdate, step, provider, model, agent.StepComplete, stepUsage(reply), "")
			// 截断：额度内注入 ContinuePrompt 后在**同一 turn**继续下一步（计入 MaxSteps）；
			// 关闭/额度用尽（含 AutoContinueMax<=0）→ incomplete，已产生消息保留。
			cont, text := r.continueDecision(continues)
			if !cont {
				return agent.TurnResult{Messages: buf.out, Usage: usage, Err: ErrIncomplete.Error(), Incomplete: true}, ErrIncomplete
			}
			continues++
			if text == "" {
				text = ContinuePrompt
			}
			buf.append(agent.Message{Role: agent.RoleUser, Kind: KindContinue, Text: text})
			if err := r.waitContinue(ctx, req, buf); err != nil {
				return agent.TurnResult{Messages: buf.out, Usage: usage, Err: err.Error()}, err
			}
			// 不执行截断步里的 tool calls（输出不完整，回执语义不可靠），直接续写。
			continue
		}

		emitStep(req.OnUpdate, step, provider, model, agent.StepComplete, stepUsage(reply), "")

		if len(reply.ToolCalls) == 0 {
			return agent.TurnResult{Messages: buf.out, Usage: usage}, nil
		}

		// 工具回填严格按模型给出的 call 顺序串行执行（P3.5 的有界并发属于上层策略，
		// 不改变“回执按 call 顺序进入上下文”的协议要求）。
		for _, call := range reply.ToolCalls {
			res := r.execToolCall(ctx, req, buf, step, model, call)
			usage = addUsage(usage, res.usage)
			if res.terminal {
				return agent.TurnResult{Messages: buf.out, Usage: usage, Err: res.err.Error()}, res.err
			}
			toolMsg := agent.Message{
				Role:       agent.RoleTool,
				ToolCallID: call.ID,
				Text:       res.content,
				Meta:       res.meta,
			}
			if res.placeholder >= 0 {
				buf.replaceTool(res.placeholder, toolMsg)
				continue
			}
			buf.append(toolMsg)
		}
	}
}

// canContinue 报告本轮是否还有自动续写额度。
//
// AutoContinueMax<=0 时即使 AutoContinue=true 也不续写：预算是硬门（默认 0 = 关闭），
// 避免宿主只打开开关就得到无限续写。
func (r *Runner) canContinue(used int) bool {
	if !r.cfg.AutoContinue || r.cfg.AutoContinueMax <= 0 {
		return false
	}
	return used < r.cfg.AutoContinueMax
}

// cancelMode 优先走注入策略；未注入 → 历史内置解析。
func (r *Runner) cancelMode(name string) agent.CancelMode {
	m := r.toolMeta(name)
	if p := r.cfg.Policies.Cancel; p != nil {
		return p.CancelMode(m)
	}
	return resolveCancelMode(m)
}

// continueDecision 优先走注入策略；未注入 → canContinue + 配置文案。
func (r *Runner) continueDecision(used int) (bool, string) {
	if p := r.cfg.Policies.Continue; p != nil {
		d := p.Continue(agent.ContinueInput{
			Finish:    FinishLength,
			Continues: used,
			Max:       r.cfg.AutoContinueMax,
			Enabled:   r.cfg.AutoContinue,
			Text:      r.cfg.ContinueText,
		})
		return d.Continue, d.Text
	}
	if !r.canContinue(used) {
		return false, ""
	}
	return true, r.cfg.ContinueText
}

// waitContinue 在自动续写的宽限期内等待 AutoContinueDelay。
//
// 返回 nil 表示应当立即进入下一步：宽限期到点，或用户插话已消费（用户已介入，
// 不再空等满宽限期）。其余出口与轮内输入一致：
//   - Stop → ErrStopped（不伪造 step 事件，已产生消息保留）；
//   - 通道关闭 → ctx 已结束以 ctx 为准，否则 ErrStopped；
//   - ctx 取消 → ctx.Err()；
//   - 没有等待中的工具调用时，工具回执/未知输入忽略并继续等宽限期；
//   - AutoContinueDelay<=0 或 req.Input==nil → 只等 timer/ctx，绝不永久阻塞。
//
// 等待用 timer + select（不裸 time.Sleep），保证取消与停止即时生效。
func (r *Runner) waitContinue(ctx context.Context, req agent.TurnRequest, buf *turnBuffer) error {
	delay := r.cfg.AutoContinueDelay
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case in, ok := <-req.Input:
			if !ok {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return ErrStopped
			}
			switch in.Kind {
			case agent.TurnInputMessage:
				// 用户插话 = 已介入：消费（ack + append）后不再等满宽限期，
				// 让下一次 Step 同时看到「继续」与用户消息。
				buf.consumeInsert(req, in)
				return nil
			case agent.TurnInputStop:
				return ErrStopped
			default:
				// 没有等待中的调用：回执/未知输入忽略，继续等宽限期。
			}
		}
	}
}

// turnBuffer 是本轮上下文与新消息的唯一入口。
//
// msgs 参与后续 Step 的输入（含 req.Messages 副本与逐步追加）；out 只保留
// 本轮新增消息，作为 TurnResult.Messages 返回。
type turnBuffer struct {
	msgs []agent.Message
	out  []agent.Message
	seq  int
	// onUpdate 是本轮的即时上报口（与 TurnResult 同 ID，供 Chat 去重）。
	onUpdate func(agent.TurnUpdate)
}

// append 同时进入上下文与本轮新增列表，并即时上报消息（Chat 收到即提交）。
// 空 ID 的消息在此分配轮内唯一 ID（插话消息保留宿主给的 ID）。
func (b *turnBuffer) append(m agent.Message) {
	m = b.prepare(m)
	b.msgs = append(b.msgs, m)
	b.out = append(b.out, m)
}

// prepare 为消息分配轮内 ID（空 ID 时）并即时上报。返回带 ID 的副本。
func (b *turnBuffer) prepare(m agent.Message) agent.Message {
	if m.ID == "" {
		b.seq++
		m.ID = fmt.Sprintf("msg_%d", b.seq)
	}
	if b.onUpdate != nil {
		cp := m
		b.onUpdate(agent.TurnUpdate{Kind: agent.TurnUpdateMessage, Message: &cp})
	}
	return m
}

// replaceTool 用最终回执就地替换等待期占位 tool 消息（上下文不重复），并把最终
// 回执进入本轮新增列表（即时上报）。
func (b *turnBuffer) replaceTool(idx int, m agent.Message) {
	m = b.prepare(m)
	if idx >= 0 && idx < len(b.msgs) {
		b.msgs[idx] = m
	} else {
		b.msgs = append(b.msgs, m)
	}
	b.out = append(b.out, m)
}

// hasID 报告上下文中是否已有同 ID 消息（空 ID 不参与去重）。
func (b *turnBuffer) hasID(id string) bool {
	if id == "" {
		return false
	}
	for i := range b.msgs {
		if b.msgs[i].ID == id {
			return true
		}
	}
	return false
}

// consumeInsert 消费一条 TurnInputMessage：先回执 inbox（消费 ack），再按 ID
// 去重后追加。返回 false 表示该输入不是可插入消息（非 message 或空白正文），
// 此时既不追加也不 ack。
//
// 去重命中（durable 重放）仍要 ack：Chat 只有收到 consumed 才会清掉 inserted
// 状态，否则本轮结束时会把该条退回 queued 并重复开轮。返回值 = 是否新追加（true 才跑插入帧）。
func (b *turnBuffer) consumeInsert(req agent.TurnRequest, in agent.TurnInput) bool {
	msg, ok := consumeMessage(in)
	if !ok {
		return false
	}
	if in.InboxID != "" {
		emitInboxConsumed(req.OnUpdate, in.InboxID)
	}
	// Delivery/Strict/Request 原样保留（Message 值拷贝）。重复 ID（durable 重放）
	// 只 ack、不追加、也不再跑一帧插入回答（避免重复回答同一插话）。
	if b.hasID(msg.ID) {
		return false
	}
	b.append(msg)
	return true
}

// consumeMessage 判断一条轮内输入是否是可插入的用户消息，并取出它。
//
// 只认 Kind==TurnInputMessage 且正文 trim 后非空；空白正文视为忽略
// （不 append、不 ack）。其余字段（Delivery/Strict/Request）不做改写。
func consumeMessage(in agent.TurnInput) (agent.Message, bool) {
	if in.Kind != agent.TurnInputMessage {
		return agent.Message{}, false
	}
	if strings.TrimSpace(in.Message.Text) == "" {
		return agent.Message{}, false
	}
	return in.Message, true
}

// drainInputs 在步边界非阻塞地消费已到达的轮内输入。
//
// 它只取“此刻已进入通道”的输入，不等待：Step 的执行路径与逻辑等待不变。
// 返回非 nil 表示本轮必须立即收口：
//   - TurnInputStop：显式停止（已产生的 out 由调用方保留）；
//   - 通道关闭：上层不会再投递，与等待中的通道关闭一致（ctx 已结束以 ctx 为准，
//     否则 ErrStopped）；
//   - 其余输入按类型消费：插话进入上下文并 ack，工具回执在没有等待中的调用时
//     忽略（回执只会针对 runner 已上报 waiting 的调用，时序由上层保证）。
func (r *Runner) drainInputs(ctx context.Context, req agent.TurnRequest, buf *turnBuffer) error {
	if req.Input == nil {
		return nil
	}
	for {
		select {
		case in, ok := <-req.Input:
			if !ok {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return ErrStopped
			}
			switch in.Kind {
			case agent.TurnInputMessage:
				buf.consumeInsert(req, in)
			case agent.TurnInputStop:
				return ErrStopped
			case agent.TurnInputToolResult:
				// 没有等待中的调用：忽略。后发先至/重投由上层（Chat）缓存并重投，
				// runner 不在步边界做 heldResults。
			default:
				// 未知输入：忽略，保持前向兼容。
			}
		default:
			return nil
		}
	}
}

// toolCallResult 是单次工具调用的结算结果。
//
// terminal 为 true 表示本轮必须立即收口（停止/取消/无输入通道），此时 err 非 nil
// 且对应工具已按 settled 上报；否则 content 是要回填的 tool 消息正文。
type toolCallResult struct {
	content  string
	meta     map[string]any
	terminal bool
	err      error
	// placeholder 是等待期占位 tool 消息在本轮上下文中的下标（-1 = 未插入）。
	placeholder int
	// usage 是等待期插入帧（runInsertStep）产生的用量；由 RunTurn 累加。
	usage agent.Usage
}

// execToolCall 派发一次工具调用并按结果上报事件。
//
// 它不负责追加 tool 消息（由 RunTurn 统一按 call 顺序完成），只负责
// running →（waiting）→ settled 的事件序列。
func (r *Runner) execToolCall(ctx context.Context, req agent.TurnRequest, buf *turnBuffer, step int, model string, call agent.ToolCall) toolCallResult {
	emitToolRunning(req.OnUpdate, call)

	if r.cfg.Tools == nil {
		// 没有执行器仍然是“工具结果错误”，不是 turn 失败：合成回执后继续下一步。
		emitToolSettled(req.OnUpdate, call, agent.ToolError, "no_tool_executor")
		return toolCallResult{content: noToolExecutorContent, placeholder: -1}
	}

	outcome, err := r.cfg.Tools.Dispatch(ctx, call)
	if err != nil {
		// 取消优先：Dispatch 在 ctx 结束时的返回值不可信，按中断收口。
		if ctxErr := ctx.Err(); ctxErr != nil {
			emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ctxErr.Error())
			return toolCallResult{terminal: true, err: ctxErr}
		}
		emitToolSettled(req.OnUpdate, call, agent.ToolError, "dispatch_error")
		return toolCallResult{content: err.Error(), placeholder: -1}
	}

	if outcome.Denied {
		emitToolSettled(req.OnUpdate, call, agent.ToolDenied, "policy")
		content := outcome.Content
		if content == "" {
			content = deniedToolResult
		}
		return toolCallResult{content: content, placeholder: -1}
	}
	if outcome.Pending {
		emitToolWaiting(req.OnUpdate, call)
		placeholder := -1
		if r.cfg.PendingPlaceholder != "" {
			buf.msgs = append(buf.msgs, agent.Message{
				Role:       agent.RoleTool,
				ToolCallID: call.ID,
				Text:       r.cfg.PendingPlaceholder,
			})
			placeholder = len(buf.msgs) - 1
		}
		res := r.awaitToolResult(ctx, req, buf, step, model, call, false)
		res.placeholder = placeholder
		return res
	}

	settle := agent.ToolDone
	if outcome.IsError {
		settle = agent.ToolError
	}
	emitToolSettled(req.OnUpdate, call, settle, "")
	return toolCallResult{content: outcome.Content, meta: outcome.Meta, placeholder: -1}
}

// awaitToolResult 在 runner goroutine 内阻塞等待异步工具回执或轮内停止。
//
// 允许阻塞：Chat 的 loop 只负责投递 TurnInput，不等待 runner 返回。
// 唯一出口是回执、TurnInputStop、输入通道关闭、ctx 取消或缺少输入通道。
// 等待期间的 TurnInputMessage 会被消费为插话（ack + append），顺序为
// assistant tool_call → user 插话 → tool 回执 → 下一步。
func (r *Runner) awaitToolResult(ctx context.Context, req agent.TurnRequest, buf *turnBuffer, step int, model string, call agent.ToolCall, nested bool) toolCallResult {
	if res, ok := r.takeHeld(call.ID); ok {
		settle := agent.ToolDone
		if res.IsError {
			settle = agent.ToolError
		}
		emitToolSettled(req.OnUpdate, call, settle, "")
		return toolCallResult{content: res.Content, meta: res.Meta, placeholder: -1}
	}
	if req.Input == nil {
		// 没有输入通道就没有回执来源：立即收口，绝不永久挂起。
		emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ErrNoInput.Error())
		return toolCallResult{terminal: true, err: ErrNoInput}
	}
	var usage agent.Usage
	for {
		select {
		case <-ctx.Done():
			ctxErr := ctx.Err()
			emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ctxErr.Error())
			return toolCallResult{terminal: true, err: ctxErr}
		case in, ok := <-req.Input:
			if !ok {
				// 通道关闭 = 上层不会再投递；ctx 仍有错误时以 ctx 为准。
				if ctxErr := ctx.Err(); ctxErr != nil {
					emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ctxErr.Error())
					return toolCallResult{terminal: true, err: ctxErr}
				}
				emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ErrStopped.Error())
				return toolCallResult{terminal: true, err: ErrStopped}
			}
			switch in.Kind {
			case agent.TurnInputToolResult:
				if in.Result == nil {
					continue
				}
				// CallID 为空视为投递方未绑定具体调用（宿主级回执），补的是本 call
				// 的 tool 消息（RunTurn 只用 call.ID），无需改写入参指针。
				if in.Result.CallID != "" && in.Result.CallID != call.ID {
					// 乱序/嵌套插入帧的回执：按 call ID 缓存，由对应 await 领取。
					r.held[in.Result.CallID] = *in.Result
					continue
				}
				settle := agent.ToolDone
				if in.Result.IsError {
					settle = agent.ToolError
				}
				emitToolSettled(req.OnUpdate, call, settle, "")
				return toolCallResult{content: in.Result.Content, meta: in.Result.Meta}
			case agent.TurnInputStop:
				// 显式停止 = 取消等待中的工具；不伪造 complete，本轮以 ErrStopped 收口。
				reason := in.Reason
				if reason == "" {
					reason = ErrStopped.Error()
				}
				emitToolSettled(req.OnUpdate, call, agent.ToolCancelled, reason)
				return toolCallResult{terminal: true, err: ErrStopped}
			case agent.TurnInputMessage:
				// 插话：先消费（ack + append），随后立即跑一次插入帧 Step 回答用户，
				// 再继续等待本 call 的工具回执（对齐旧引擎的即时插入语义）。
				// 空白正文/重复 ID 由 consumeInsert 内部判定；未消费则不跑插入帧。
				if nested {
					// 嵌套等待内到达的插话：只 ack/入上下文，不再开第二层插入帧（深度限 1）。
					buf.consumeInsert(req, in)
					continue
				}
				if buf.consumeInsert(req, in) {
					u, ierr := r.runInsertStep(ctx, req, buf, step, model)
					usage = addUsage(usage, u)
					if ierr != nil {
						if ctxErr := ctx.Err(); ctxErr != nil {
							emitToolSettled(req.OnUpdate, call, agent.ToolInterrupted, ctxErr.Error())
							return toolCallResult{terminal: true, err: ctxErr, usage: usage}
						}
						emitToolSettled(req.OnUpdate, call, agent.ToolError, ierr.Error())
						return toolCallResult{terminal: true, err: ierr, usage: usage}
					}
				}
				continue
			default:
				continue
			}
		}
	}
}

// addUsage 累加两个 Usage（逐字段相加，避免把“未提供”当成“重置”）。
func addUsage(total, step agent.Usage) agent.Usage {
	total.InputTokens += step.InputTokens
	total.OutputTokens += step.OutputTokens
	total.TotalTokens += step.TotalTokens
	return total
}

// emitRetry 把 StepFunc 给出的重试状态上报为独立帧（Kind 为零值）。
//
// Chat.handleTurnUpdate 在 Kind 分派之前处理 Retry，因此不需要借用某个 Kind；
// 用独立帧可避免同一 step 重复发 complete。RetryState 按值拷贝，适配器后续
// 改写自己的指针不会影响已上报状态。
func emitRetry(update func(agent.TurnUpdate), retry *agent.RetryState) {
	if retry == nil {
		return
	}
	r := *retry
	emit(update, agent.TurnUpdate{Retry: &r})
}

// emitStep 安全地上报一次 step 状态；OnUpdate 为 nil 时静默跳过。
func emitStep(update func(agent.TurnUpdate), index int, provider, model string, status agent.StepStatus, usage *agent.StepUsage, reason string) {
	st := agent.StepState{Index: index, Status: status, Model: model, Provider: provider}
	if usage != nil {
		st.Usage = *usage
	}
	emit(update, agent.TurnUpdate{
		Kind:   agent.TurnUpdateStep,
		Step:   st,
		Reason: reason,
	})
}

// stepUsage 把 StepReply 用量折成 step 事件载荷（nil = 本步无用量可报）。
func stepUsage(reply StepReply) *agent.StepUsage {
	if reply.Usage.InputTokens == 0 && reply.Usage.OutputTokens == 0 &&
		reply.Usage.TotalTokens == 0 && len(reply.UsageRaw) == 0 {
		return nil
	}
	return &agent.StepUsage{
		InputTokens:  reply.Usage.InputTokens,
		OutputTokens: reply.Usage.OutputTokens,
		TotalTokens:  reply.Usage.TotalTokens,
		Raw:          reply.UsageRaw,
	}
}

// defaultToolMeta 是工具未声明能力时的保守默认。
//
// 与改造前行为逐项一致：等待期可插话（Interruptible=true）、协作取消。
// 工具声明只能在此基础上收窄（如 read_only=true / risk=high）。
func defaultToolMeta() agent.ToolMeta {
	return agent.ToolMeta{WaitInterruptible: true, Risk: agent.RiskMedium}
}

// toolMeta 取工具声明；未声明 → defaultToolMeta。
func (r *Runner) toolMeta(name string) agent.ToolMeta {
	if m, ok := r.cfg.ToolMeta[name]; ok {
		return m
	}
	return defaultToolMeta()
}

// resolveCancelMode 按工具声明解析取消模式（声明只能收窄，默认沿用历史行为）：
//   - 不可逆 → cooperative（绝不 abort）
//   - 只读 → abort（不改外部状态，杀掉安全）
//   - 其余 → cooperative（历史默认）
func resolveCancelMode(m agent.ToolMeta) agent.CancelMode {
	switch {
	case m.Risk == agent.RiskIrreversible:
		return agent.CancelCooperativeMode
	case m.ReadOnly:
		return agent.CancelAbortMode
	default:
		return agent.CancelCooperativeMode
	}
}

// instrumentUpdates 包装 OnUpdate：在事件进入 Chat 前按 ToolMeta 覆盖
// Interruptible / CancelMode。nil OnUpdate 保持 nil（emit 静默跳过）。
func (r *Runner) instrumentUpdates(update func(agent.TurnUpdate)) func(agent.TurnUpdate) {
	if update == nil {
		return nil
	}
	return func(u agent.TurnUpdate) {
		if u.Kind == agent.TurnUpdateTool {
			switch u.Tool.Phase {
			case agent.ToolRunning, agent.ToolWaiting:
				u.Tool.CancelMode = r.cancelMode(u.Tool.Name)
				if u.Tool.Phase == agent.ToolWaiting {
					u.Tool.Interruptible = r.toolMeta(u.Tool.Name).WaitInterruptible
				}
			}
		}
		update(u)
	}
}

// emitToolRunning 上报工具调用进入 running（Name 供 UI/审计关联）。
func emitToolRunning(update func(agent.TurnUpdate), call agent.ToolCall) {
	emit(update, agent.TurnUpdate{
		Kind: agent.TurnUpdateTool,
		Tool: agent.ToolCallState{
			CallID:     call.ID,
			Name:       call.Name,
			Phase:      agent.ToolRunning,
			CancelMode: agent.CancelCooperativeMode,
		},
	})
}

// emitToolWaiting 上报工具进入异步等待（可被插话/停止打断）。
func emitToolWaiting(update func(agent.TurnUpdate), call agent.ToolCall) {
	emit(update, agent.TurnUpdate{
		Kind: agent.TurnUpdateTool,
		Tool: agent.ToolCallState{
			CallID:        call.ID,
			Name:          call.Name,
			Phase:         agent.ToolWaiting,
			Wait:          agent.WaitSpec{Kind: agent.WaitResult, Ref: call.ID},
			Interruptible: true,
			CancelMode:    agent.CancelCooperativeMode,
		},
	})
}

// emitToolSettled 上报工具调用落终态。
func emitToolSettled(update func(agent.TurnUpdate), call agent.ToolCall, outcome agent.ToolOutcome, reason string) {
	emit(update, agent.TurnUpdate{
		Kind: agent.TurnUpdateTool,
		Tool: agent.ToolCallState{
			CallID:     call.ID,
			Name:       call.Name,
			Phase:      agent.ToolSettled,
			CancelMode: agent.CancelCooperativeMode,
			Outcome:    outcome,
			Reason:     reason,
		},
	})
}

// emitInboxConsumed 上报一条插话已被消费（Chat 的 inbox ack）。
//
// 每条被消费的用户消息恰好一次；工具回执/Stop 不发 ack。
func emitInboxConsumed(update func(agent.TurnUpdate), inboxID string) {
	emit(update, agent.TurnUpdate{
		Kind:        agent.TurnUpdateInbox,
		InboxID:     inboxID,
		InboxStatus: agent.InboxConsumed,
	})
}

// emit 安全地上报一次更新；OnUpdate 为 nil 时静默跳过。
func emit(update func(agent.TurnUpdate), u agent.TurnUpdate) {
	if update == nil {
		return
	}
	update(u)
}
