// 引擎内核（MOD-1 M5）：turn 循环 = 上下文 → step → 工具循环 → 终态。
//
// 边界（专题 §2.2 / §3.7）：
//   - chat 内核持有：工具循环、`TurnState` 演进（只经 `Apply`）、事件日志、生命周期分发；
//   - 宿主实现端口：`ContextProvider`（读库/压缩/系统提示拼装）、`TurnStore`（落库/事件日志）、
//     `EventSink`（UI 事件）、`ToolInvoker`（MCP 派发/异步策略）、`LLMClient`（router 报文级 step）；
//   - 本文件**零 MQ / 零 data / 零 router import**；主会话 / 子会话 / 群聊 / DSL 子轮次
//     都走同一 `run`（差异只在宿主如何建实例与是否 `persist`）。
//
// 本阶段（M6f-1 / M6f-2 / M6f-3）：step/工具循环 + 事件发射 + 事件日志 + 影子记录 +
// 生命周期钩子 + 插话帧栈（`Inbox` 的 `insert` 项 → LIFO 插入帧 + 一次性续接说明）+
// 异步工具回执续轮（`Inbox` 的 `tool_result` 项 → 轮内等待（无超时，取消是唯一出口）/ 期间可插话）+
// 自动续写编排（`finish_reason=length` / 已产生文本后断流 → `session_interrupted` +
// 宽限期无用户输入则同一 turn 内追加「继续」）；子会话/群聊注入仍待迁入。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
)

// ErrMaxSteps 表示 turn 超过最大 step 数（防死循环；收敛为 error）。
var ErrMaxSteps = errors.New("chat: max steps exceeded")

const defaultMaxSteps = 32

// maxInsertDepth 是插入帧深上限（与生产 turn.go 同值；与 MaxSteps 独立双保护）。
const maxInsertDepth = 5

// defaultAutoContinueDelay 是自动续写宽限期缺省值（AutoContinueDelay<=0；
// 与生产 usr `autoContinueDelaySec` 默认 600s 同值）。
const defaultAutoContinueDelay = 600 * time.Second

// defaultContinueText 是自动续写注入的 user 消息文本缺省值（AutoContinueText 为空；
// 与生产 usr `continueText` 默认「继续」同值）。
const defaultContinueText = "继续"

// continueMessageKind 是自动续写注入的 user 消息 Kind（与生产 `assembleContinueKind` 同值）。
const continueMessageKind = "continue"

// RuntimeConfig 是引擎运行参数（宿主从配置注入）。
type RuntimeConfig struct {
	MaxSteps      int               // <=0 → 32
	EventLogLevel TurnEventLogLevel // 空 → outline
	// RetryCount / RetryBudget 是**报文级重试**的宿主配置（原样透传给 StepOptions）：
	// nil = 不指定（宿主默认）；&0 = 不重试；&n = n 次；Budget 0 = 宿主默认，<0 = 关闭预算。
	// 重试判定与退避归 router；引擎只把 OnRetry 折成 EventLLMRetry（可见重试）。
	RetryCount  *int
	RetryBudget time.Duration
	// PendingPlaceholder 是「等待回执期间」该 tool_call 在上下文里的占位 tool 消息内容
	// （生产同形：assistant.tool_calls 之后必须紧跟 tool 行，插话帧的请求才合法）。
	// 空 = 不插占位（消息列表在回执到达后直接追加一条 tool）。
	PendingPlaceholder string
	// AutoContinue 是 RETRY-2 语义级续写开关：false（零值）= 关闭（旧行为）——
	// 断流 → error、length → complete，且不发 session_interrupted。
	AutoContinue bool
	// AutoContinueDelay 是中断后的宽限期（<=0 → 600s）：期间无用户输入才自动续写。
	AutoContinueDelay time.Duration
	// AutoContinueText 是自动续写注入的 user 消息文本（空 → 「继续」）。
	AutoContinueText string
	// AutoContinueMax 是每次中断最多自动续写次数（<=0 → 1）；用尽后按中断类型收口。
	AutoContinueMax int
}

// Deps 是引擎依赖（全部为端口；nil 的 Catalog/Tools 表示无工具）。
// 轮次身份（InstanceID / SessionID / TurnID）已外提到 TurnParams（2H §3.4）。
type Deps struct {
	Context   ContextProvider
	Store     TurnStore
	Sink      EventSink
	Tools     ToolInvoker
	Catalog   ToolCatalog
	LLM       LLMClient
	Clock     Clock
	Logger    *slog.Logger
	Lifecycle Lifecycle
	Config    RuntimeConfig
	// Inbox 是 turn 中途输入端口；nil = 无中途输入（行为与 M6e 及之前逐字节一致）。
	Inbox Inbox
}

// TurnParams 是单轮身份（从 Deps 外提，见 2H §3.4 批次 3）：
// 同一 Runtime 可按轮传入不同身份，为后续 Engine 单例并发多轮铺路。
type TurnParams struct {
	InstanceID string
	SessionID  string
	TurnID     string
}

// SubTurnRequest 是无会话持久化的子轮次（DSL `llm_run`）。
type SubTurnRequest struct {
	SessionID string
	TurnID    string
	Messages  []Message
	Tools     []ToolSpec
	MaxSteps  int
}

// Engine 是**无状态单例**（TURNRUN-1 批次 6）：只持端口依赖（logger/clock/store/…），
// 轮内可变状态全部在每次 RunTurn 新建的局部 `turn` 上 → 同一 Engine 可并发跑多轮。
type Engine struct {
	deps Deps
	// p 仅服务过渡入口（NewForTurn + RunTurn(ctx,turnID)），批次 6 后删除。
	p TurnParams
	// mu 保护 last（最近一轮的状态快照，仅用于 State() 观测 / 测试）。
	mu   sync.Mutex
	last TurnState
}

// Runtime 是一轮的局部状态（单 goroutine 拥有，不需要锁）。
// 批次 6 起 Engine 为无状态单例，Runtime 只在 RunTurn 内部存在。
type Runtime struct {
	deps Deps
	// p 是本轮身份（RunTurnParams 入口写入；批次 3 起不再从 Deps 读取）。
	p     TurnParams
	state TurnState
	seq   uint64
	// resumeNotes 是每帧的一次性续接说明（键 = 帧 ID；主帧为空串）。插入帧出栈后给父帧标注，
	// 由父帧下一次请求临时携带（不落库、不进 messages / 快照）。
	resumeNotes map[string]string
	// heldResults 是轮内等待期间收到的、CallID 不匹配当前等待项的回执（同一 step 多路异步时
	// 后发先至）——留到下一次等待循环，避免被丢弃后该调用只能一直等到自己的回执。
	heldResults []ToolResult
	// heldInserts 是嵌套帧（skipInbox）等待自身回执期间取到的插话——按序暂存，交回外层循环
	// 建帧消费（嵌套帧不在自身等待里消费插话，也不丢弃）。
	heldInserts []InboxItem
	// heldInbox 是批量插话（BATCH-INSERT，2026-11-01）期间「顺手取出但本次不消费」的输入
	// （例如插入项之后的 tool_result）：按序暂存，下一次取件优先返回，保证不丢、不乱序。
	heldInbox []InboxItem
}

// New 构造（无状态）引擎单例（默认值在此收敛）。
func New(deps Deps) *Engine {
	return &Engine{deps: withDepsDefaults(deps), last: NewTurnState("", "")}
}

// withDepsDefaults 收敛零值默认（New 与每轮端口覆盖共用同一口径）。
func withDepsDefaults(deps Deps) Deps {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.Clock == nil {
		deps.Clock = systemClock{}
	}
	if deps.Lifecycle == nil {
		deps.Lifecycle = NewLifecycle(deps.Logger)
	}
	if deps.Config.MaxSteps <= 0 {
		deps.Config.MaxSteps = defaultMaxSteps
	}
	if deps.Config.AutoContinueDelay <= 0 {
		deps.Config.AutoContinueDelay = defaultAutoContinueDelay
	}
	if deps.Config.AutoContinueText == "" {
		deps.Config.AutoContinueText = defaultContinueText
	}
	if deps.Config.AutoContinueMax <= 0 {
		deps.Config.AutoContinueMax = 1
	}
	deps.Config.EventLogLevel = ParseTurnEventLogLevel(string(deps.Config.EventLogLevel))
	return deps
}

// mergeDeps 以 base 补齐 per-turn 端口缺省（Logger/Clock/Lifecycle 与 Config 的零值项）。
func mergeDeps(d, base Deps) Deps {
	if d.Logger == nil {
		d.Logger = base.Logger
	}
	if d.Clock == nil {
		d.Clock = base.Clock
	}
	if d.Lifecycle == nil {
		d.Lifecycle = base.Lifecycle
	}
	if d.Config.MaxSteps <= 0 {
		d.Config.MaxSteps = base.Config.MaxSteps
	}
	if d.Config.AutoContinueDelay <= 0 {
		d.Config.AutoContinueDelay = base.Config.AutoContinueDelay
	}
	if d.Config.AutoContinueText == "" {
		d.Config.AutoContinueText = base.Config.AutoContinueText
	}
	if d.Config.AutoContinueMax <= 0 {
		d.Config.AutoContinueMax = base.Config.AutoContinueMax
	}
	if d.Config.EventLogLevel == "" {
		d.Config.EventLogLevel = base.Config.EventLogLevel
	}
	return d
}

// RunTurnParamsWith 是**单例 Engine + 每轮端口**入口（TURNRUN-1 批次 6）：
// 端口（Context/Store/Sink/Tools/Catalog/LLM/Inbox）可逐轮不同，Engine 自身无轮内状态。
func (e *Engine) RunTurnParamsWith(ctx context.Context, p TurnParams, deps Deps) (TurnResult, error) {
	return e.runTurnWith(ctx, p, withDepsDefaults(mergeDeps(deps, e.deps)))
}

// State 返回最近一轮的 turn 状态（快照副本；调试 / 测试 / 宿主观测用）。
// 并发多轮时该值只代表「最后完成的一轮」，不作为业务判据。
func (e *Engine) State() TurnState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.last
}

func (e *Engine) setLast(st TurnState) {
	e.mu.Lock()
	e.last = st
	e.mu.Unlock()
}

// NewForTurn 是单例便捷构造函数：等价于 New(deps) + 设定过渡入口的轮次身份。
// 仅测试 / 单例场景使用；生产请用 New + RunTurnParamsWith（每轮显式传身份，可并发）。
func NewForTurn(deps Deps, instanceID, sessionID string) *Engine {
	e := New(deps)
	e.p = TurnParams{InstanceID: instanceID, SessionID: sessionID}
	return e
}

// RunTurn 跑一轮会话 turn（单例便捷入口：沿用 NewForTurn 设定的身份，仅覆盖 turnID）。
// 仅测试 / 单例场景使用；生产请用 RunTurnParamsWith（本入口的 Engine 级身份不可并发复用）。
func (e *Engine) RunTurn(ctx context.Context, turnID string) (TurnResult, error) {
	p := e.p
	p.TurnID = turnID
	return e.RunTurnParams(ctx, p)
}

// RunTurnParams 跑一轮会话 turn：身份由 p 传入，轮内状态只存在于本次局部 `turn`。
// 读上下文 → 循环 step / 工具 → 落库 + 事件 + 事件日志。
func (e *Engine) RunTurnParams(ctx context.Context, p TurnParams) (TurnResult, error) {
	return e.runTurnWith(ctx, p, e.deps)
}

// runTurnWith 是单轮实现（deps 为**本轮生效**的端口快照）。
func (e *Engine) runTurnWith(ctx context.Context, p TurnParams, deps Deps) (TurnResult, error) {
	turnID := p.TurnID
	if strings.TrimSpace(turnID) == "" {
		return TurnResult{}, errors.New("chat: turn id required")
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return TurnResult{}, errors.New("chat: session id required")
	}
	if deps.Context == nil {
		return TurnResult{}, errors.New("chat: ContextProvider required")
	}
	if deps.LLM == nil {
		return TurnResult{}, errors.New("chat: LLMClient required")
	}
	if deps.Store == nil {
		return TurnResult{}, errors.New("chat: TurnStore required")
	}
	rt := &Runtime{
		deps:        deps,
		p:           p,
		state:       NewTurnState(p.SessionID, turnID),
		resumeNotes: map[string]string{},
	}
	defer func() { e.setLast(rt.state) }()

	c, err := rt.deps.Context.Build(ctx, ContextRequest{
		InstanceID: p.InstanceID, SessionID: p.SessionID, TurnID: turnID,
	})
	if err != nil {
		return TurnResult{}, fmt.Errorf("chat: build context: %w", err)
	}
	msgs := make([]Message, 0, len(c.Messages)+1)
	if c.SystemPrompt != "" {
		msgs = append(msgs, Message{Role: "system", Content: c.SystemPrompt})
	}
	msgs = append(msgs, c.Messages...)

	var tools []ToolSpec
	if rt.deps.Catalog != nil {
		if tools, err = rt.deps.Catalog.Tools(ctx, rt.p.InstanceID); err != nil {
			return TurnResult{}, fmt.Errorf("chat: list tools: %w", err)
		}
	}

	return rt.run(ctx, runOpts{
		turnID: turnID, messages: msgs, tools: tools,
		maxSteps: rt.deps.Config.MaxSteps, persist: true, emit: true,
	})
}

// RunSubTurn 跑一个无持久化、无 UI 事件的子轮次（工具集由调用方显式给定）。
// 子轮次同样使用局部 `turn`，身份继承过渡入口的 InstanceID。
func (e *Engine) RunSubTurn(ctx context.Context, req SubTurnRequest) (TurnResult, error) {
	if strings.TrimSpace(req.TurnID) == "" {
		return TurnResult{}, errors.New("chat: sub turn id required")
	}
	if e.deps.LLM == nil {
		return TurnResult{}, errors.New("chat: LLMClient required")
	}
	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = e.p.SessionID
	}
	rt := &Runtime{
		deps: e.deps,
		p: TurnParams{
			InstanceID: e.p.InstanceID, SessionID: sessionID, TurnID: req.TurnID,
		},
		state:       NewTurnState(sessionID, req.TurnID),
		resumeNotes: map[string]string{},
	}
	defer func() { e.setLast(rt.state) }()
	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = rt.deps.Config.MaxSteps
	}
	return rt.run(ctx, runOpts{
		turnID: req.TurnID, messages: req.Messages, tools: req.Tools,
		maxSteps: maxSteps, persist: false, emit: false,
	})
}

// runOpts 是主 turn / 子轮次共用的执行参数。
type runOpts struct {
	turnID   string
	messages []Message
	tools    []ToolSpec
	maxSteps int
	persist  bool // 落库 + 事件日志
	emit     bool // EventSink
	// skipInbox 让本次执行不再轮询 Inbox（用于等待回执期间执行的插入帧：
	// 回执与后续插话由外层等待循环统一轮询，避免插入帧抢走待回填结果）。
	skipInbox bool
}

// frameRun 是一轮 turn 的跨帧累加器（消息 / 工具记录 / usage / 文本 / 全局 step 计数）。
// 插入帧与主帧共享同一份：插入帧产生的 user / assistant / tool 消息对外层可见
// （生产 `msgs()` 从库内读取，同为「插入帧内容进上下文」语义）。
type frameRun struct {
	messages []Message
	records  []ToolCallRecord
	usage    Usage
	final    strings.Builder
	steps    int // 全局总 step 数（跨帧累计，受 MaxSteps 约束）
	// continues 是本轮已自动续写次数（RETRY-2 / M6f-3：受 autoContinueMax 保护，
	// 每次中断最多续写一次，避免无限循环）。
	continues int
}

// run 是唯一执行路径。
func (rt *Runtime) run(ctx context.Context, o runOpts) (TurnResult, error) {
	frame := &ExecContext{TurnID: o.turnID, FrameKind: FrameMain}
	info := &TurnInfo{InstanceID: rt.p.InstanceID, SessionID: rt.p.SessionID, TurnID: o.turnID}

	// 1) 生命周期：BeforeTurn（插入帧规则由 Lifecycle 保证；本处恒主帧）。
	act, err := rt.deps.Lifecycle.BeforeTurn(ctx, frame, info)
	if err != nil {
		rt.recordQuiet(ctx, o, TurnEventEnd, TurnEndPayload{Status: TurnStatusError})
		rt.emitComplete(ctx, o, TurnStatusError, "")
		return rt.result(o, "", o.messages, nil, Usage{}, "error"), err
	}
	if act == ActionDrop {
		rt.recordQuiet(ctx, o, TurnEventEnd, TurnEndPayload{Status: TurnStatusInterrupted})
		rt.emitComplete(ctx, o, TurnStatusInterrupted, "")
		return rt.result(o, "", o.messages, nil, Usage{}, "interrupted"), nil
	}

	// 2) turn_start 入日志（状态机起点）。
	if err := rt.record(ctx, o, TurnEventStart, TurnStartPayload{SessionID: rt.state.SessionID, TurnID: o.turnID}); err != nil {
		return rt.fail(ctx, o, err)
	}

	fr := &frameRun{messages: append([]Message(nil), o.messages...)}
	res, terminal, err := rt.runFrame(ctx, o, 0, "", fr)
	if terminal {
		return res, err
	}
	if err != nil {
		return rt.fail(ctx, o, err)
	}

	// 主帧用尽全局 step 额度：显式失败（不静默）。
	rt.recordQuiet(ctx, o, TurnEventEnd, TurnEndPayload{Status: TurnStatusError})
	rt.emitComplete(ctx, o, TurnStatusError, fr.final.String())
	return rt.result(o, fr.final.String(), fr.messages, fr.records, fr.usage, "error"), ErrMaxSteps
}

// runFrame 执行一帧（depth=0 = 主帧）的 step 循环，直到本帧收口或全局 step 额度用尽。
//
// 插入帧（depth>0）由 pollInsert 在命中 inbox insert 时递归执行（LIFO；栈本身以
// rt.state.Frames 为唯一事实源）；插入帧收口 → 记 inbox_consume 出栈 → 给父帧标注
// 一次性续接说明 → 回父帧继续。
//
// 返回 (res, terminal, err)：terminal=true 表示整轮已终结（res 有效；depth>0 时仅
// 「工具挂起」会出现）；depth>0 且非 terminal = 已出栈，调用方继续本帧。
func (rt *Runtime) runFrame(ctx context.Context, o runOpts, depth int, frameID string, fr *frameRun) (TurnResult, bool, error) {
	frame := &ExecContext{TurnID: o.turnID, FrameKind: FrameMain}
	if depth > 0 {
		frame = &ExecContext{TurnID: o.turnID, FrameID: frameID, FrameKind: FrameInsert, Depth: depth}
	}

	// pollInsert 轮询一次中途输入；命中 insert → 建帧并递归执行。
	// fired=false = 本次无输入（或被忽略）→ 调用方继续本帧。
	pollInsert := func() (fired bool, res TurnResult, terminal bool, err error) {
		item, ok := rt.pollInbox(ctx, o, fr)
		if !ok {
			return false, TurnResult{}, false, nil
		}
		res, terminal, err = rt.runFrame(ctx, o, depth+1, item.ID, fr)
		return true, res, terminal, err
	}

	for {
		if fr.steps >= o.maxSteps {
			break
		}

		if err := rt.record(ctx, o, TurnEventStepStart, nil); err != nil {
			return TurnResult{}, false, err
		}
		// 3) 生命周期：BeforeStep。
		//    续接说明（方案 A）：插入帧出栈后本帧（或主帧）下一次请求最前面临时插一条 system；
		//    只随本次请求携带，不落库、不进 messages 切片（一次性取走）。
		stepMsgs := fr.messages
		if note := rt.takeResumeNote(frameID); note != "" {
			stepMsgs = append([]Message{{Role: "system", Content: note}}, fr.messages...)
		}
		act, err := rt.deps.Lifecycle.BeforeStep(ctx, frame, &StepRequest{
			InstanceID: rt.p.InstanceID, SessionID: rt.p.SessionID, TurnID: o.turnID,
			Messages: stepMsgs, Tools: o.tools,
		})
		if err != nil {
			return TurnResult{}, false, err
		}
		if act == ActionDrop {
			res, ferr := rt.finish(ctx, o, TurnStatusInterrupted, "interrupted", fr.final.String(), fr.messages, fr.records, fr.usage)
			return res, true, ferr
		}

		fr.steps++

		// 4) LLM step（报文级重试在 router；chat 只消费事件）。
		//    RetryCount / RetryBudget 由宿主配置注入并原样透传；OnRetry 把 router 的可见重试
		//    折成 EventLLMRetry（宿主 sink → `llm-retry`），使引擎驱动时「正在重试 n/N」不丢。
		//     Count 取宿主配置值（nil 时 0，仅供影子 / 诊断；重试次数本身归 router）。
		req := StepRequest{
			InstanceID: rt.p.InstanceID, SessionID: rt.p.SessionID, TurnID: o.turnID,
			Messages: stepMsgs, Tools: o.tools,
		}
		cfg := rt.deps.Config
		ch, err := rt.deps.LLM.Step(ctx, req, StepOptions{
			MaxRetries:  cfg.RetryCount,
			RetryBudget: cfg.RetryBudget,
			OnRetry: func(attempt int, wait time.Duration) {
				retryCount := 0
				if cfg.RetryCount != nil {
					retryCount = *cfg.RetryCount
				}
				rt.emit(ctx, o, Event{Type: EventLLMRetry, Retry: &RetryInfo{
					Attempt: attempt, Count: retryCount, Wait: wait, WaitMilli: wait.Milliseconds(),
				}})
			},
		})
		if err != nil {
			// 取消语义统一：Step 因 ctx 取消而失败同样按中断收口（不走 failed）。
			if ctx.Err() != nil {
				res, ferr := rt.finish(context.WithoutCancel(ctx), o, TurnStatusInterrupted, "interrupted",
					fr.final.String(), fr.messages, fr.records, fr.usage)
				return res, true, ferr
			}
			return TurnResult{}, false, fmt.Errorf("chat: llm step: %w", err)
		}
		text, reasoning, calls, done := consumeStep(ctx, ch, func(delta string) {
			rt.emit(ctx, o, Event{Type: EventLLMDelta, Text: delta})
		})
		fr.usage.PromptTokens += done.Usage.PromptTokens
		fr.usage.CompletionTokens += done.Usage.CompletionTokens
		fr.usage.TotalTokens += done.Usage.TotalTokens
		fr.final.WriteString(text)

		// 取消语义统一：consumeStep 后 ctx 已取消 = 用户中断（唯一外部出口）。
		// 不进入 failed、不走 AutoContinue、不发 session_interrupted；直接用未取消的 ctx
		// 以 interrupted 收口，保证终态事件可落库。
		if ctx.Err() != nil {
			res, ferr := rt.finish(context.WithoutCancel(ctx), o, TurnStatusInterrupted, "interrupted",
				fr.final.String(), fr.messages, fr.records, fr.usage)
			return res, true, ferr
		}

		// RETRY-2 语义级中断判定（M6f-3）：
		//   - 已产生文本后断流（`done.Err`）→ 已连接后中断（不进入 failed）；
		//   - `finish_reason=length` → 输出被截断（同样视为中断）；
		//   - 其余流错误（无文本）→ 保持既有失败路径。
		interrupted := false
		if done.Err != nil {
			if text == "" {
				return TurnResult{}, false, fmt.Errorf("chat: llm step: %w", done.Err)
			}
			interrupted = true
		} else if done.Finish == "length" {
			interrupted = true
		}

		assistant := Message{Role: "assistant", Content: text, Reasoning: reasoning, ToolCalls: calls}
		if text != "" || len(calls) > 0 {
			if o.persist {
				if err := rt.deps.Store.SaveMessage(ctx, assistant); err != nil {
					return TurnResult{}, false, fmt.Errorf("chat: save assistant message: %w", err)
				}
			}
			fr.messages = append(fr.messages, assistant)
		}

		// 5) 生命周期：AfterStep（必达）。
		if err := rt.deps.Lifecycle.AfterStep(ctx, frame, &StepResult{
			Text: text, Reasoning: reasoning, ToolCalls: calls,
			Finish: done.Finish, Usage: done.Usage,
		}); err != nil {
			return TurnResult{}, false, err
		}

		if err := rt.record(ctx, o, TurnEventStepDone, StepDonePayload{Pending: calls}); err != nil {
			return TurnResult{}, false, err
		}

		// 5b) 语义级中断（M6f-3）：部分文本已按上面路径落库；AutoContinue 开启 →
		//     `session_interrupted` + 宽限期等待（期间用户输入即取消）→ 到期追加「继续」后续 step；
		//     关闭 / 次数用尽 → 按既有语义收口（length → incomplete，断流 → error）。
		//     与宿主 session/runner.DecideTerminal 对齐：length 的持久化终态是 incomplete，
		//     内存状态必须同词表，避免 chat 与落库状态不一致。
		if interrupted {
			if rt.deps.Config.AutoContinue {
				// 中断事件字段（对齐宿主 `session-interrupted`）：code = 截断 / 断流；
				// 语义级续写恒可重试；宽限期 = 已启用自动续写时的配置值（毫秒）。
				code := "stream"
				if done.Finish == "length" {
					code = "length"
				}
				rt.emit(ctx, o, Event{
					Type: EventSessionInterrupted, Text: text,
					Code: code, Retryable: true,
					DelayMilli: rt.deps.Config.AutoContinueDelay.Milliseconds(),
				})
				if fr.continues < rt.deps.Config.AutoContinueMax {
					res, terminal, err := rt.awaitAutoContinue(ctx, o, depth, fr)
					if err != nil {
						return TurnResult{}, false, err
					}
					if terminal {
						return res, true, nil
					}
					continue // 已续写或用户已介入 → 回到本帧循环（下一次 step）
				}
			}
			if done.Err != nil {
				return TurnResult{}, false, fmt.Errorf("chat: llm step: %w", done.Err)
			}
			if depth == 0 {
				res, ferr := rt.finish(ctx, o, turnStatusForFinish(done.Finish), finishOf(done.Finish), fr.final.String(), fr.messages, fr.records, fr.usage)
				return res, true, ferr
			}
			break
		}
		// 6) 工具循环：同步 → 直接回填；Pending（异步）→ 有 Inbox 则「轮内无限等待回执」
		//    （唯一出口是 ctx 取消），无 Inbox 则旧行为挂起。一次只等一个 Pending（其余调用
		//    在本循环内按既有顺序继续处理；生产侧多路并发在飞 + 统一闸门的语义留生产切换时对齐）。
		for _, call := range calls {
			act, err := rt.deps.Lifecycle.BeforeTool(ctx, frame, &call)
			if err != nil {
				return TurnResult{}, false, err
			}
			var res ToolResult
			placeholder := -1
			var perr error
			switch {
			case act == ActionDrop:
				res = ToolResult{CallID: call.ID, Content: "[skipped by extension hook]", IsError: true}
			case rt.deps.Tools == nil:
				res = ToolResult{CallID: call.ID, Content: "[no tool invoker]", IsError: true}
			default:
				if err := rt.record(ctx, o, TurnEventToolDispatch, ToolDispatchPayload{CallID: call.ID}); err != nil {
					return TurnResult{}, false, err
				}
				outcome, derr := rt.deps.Tools.Dispatch(ctx, call)
				switch {
				case derr != nil:
					res = ToolResult{CallID: call.ID, Content: derr.Error(), IsError: true}
				case outcome.Pending && o.persist && rt.canAwaitPending():
					// M6f-2：轮内等待宿主回填（不重复 Dispatch）；期间可处理插话。
					// 非持久轮次（o.persist=false）没有可恢复的 Inbox / 回执落库 → 保持
					// 旧 pending 返回，避免无超时后在这里永久阻塞。
					// 等待期间该调用先以占位 tool 消息进入上下文（生产同形：否则插入帧的
					// assistant.tool_calls 后没有 tool 行，请求是非法协议序列）。
					placeholder, perr = rt.appendPendingPlaceholder(ctx, o, fr, call)
					if perr != nil {
						// 与其它 SaveMessage 失败同口径：本轮直接 error 收口（不静默丢占位）。
						return TurnResult{}, false, perr
					}
					out, werr := rt.awaitPendingResult(ctx, o, depth, fr, call)
					if werr != nil {
						return TurnResult{}, false, werr
					}
					if out.Terminal {
						return out.Res, true, nil
					}
					res = out.Result
				case outcome.Pending:
					// 旧行为（无 Inbox）：本轮到此挂起，宿主回填后重建实例继续。
					pending := rt.result(o, fr.final.String(), fr.messages, fr.records, fr.usage, "pending")
					pending.Frames = len(rt.state.Frames)
					return pending, true, nil
				default:
					res = outcome.Result
				}
			}
			if err := rt.deliverToolResult(ctx, o, frame, fr, call, res, placeholder); err != nil {
				return TurnResult{}, false, err
			}
		}

		// 0) 中途输入轮询（下一次 step 的 BeforeStep 之前 / 本帧收口之前）：命中即先跑插入帧，
		//    出栈后回本帧继续（下一次请求携带续接说明）。主帧首步之前不轮询——生产在轮次
		//    启动时尚不存在插入帧（未开轮的插入会走 next_turn）。
		fired, res, terminal, err := pollInsert()
		if err != nil {
			return TurnResult{}, false, err
		}
		if terminal {
			return res, true, nil
		}
		if fired {
			continue
		}

		if len(calls) == 0 {
			if depth == 0 {
				res, ferr := rt.finish(ctx, o, turnStatusForFinish(done.Finish), finishOf(done.Finish), fr.final.String(), fr.messages, fr.records, fr.usage)
				return res, true, ferr
			}
			break
		}
	}

	// 本帧结束：插入帧 → 出栈（inbox_consume）+ 给父帧标注一次性续接说明；主帧 → step 额度用尽。
	if depth > 0 {
		if err := rt.record(ctx, o, TurnEventInboxConsume, InboxConsumePayload{FrameID: frameID}); err != nil {
			return TurnResult{}, false, err
		}
		rt.setResumeNote(rt.currentFrameID())
	}
	return TurnResult{}, false, nil
}

// deliverToolResult 按同步结果路径回填一次工具结果：tool 消息落库 → 进 messages / records →
// 发 tool_result 事件 → AfterTool 钩子 → 记 tool_result 事件日志。
// 同步结果与轮内等待到的异步回执共用此路径（事件顺序一致）。
// placeholder >= 0 表示 fr.messages[placeholder] 是该调用等待期间插入的占位 tool 消息 →
// 就地回填（不追加第二条），否则追加一条新的 tool 消息。
func (rt *Runtime) deliverToolResult(ctx context.Context, o runOpts, frame *ExecContext, fr *frameRun, call ToolCall, res ToolResult, placeholder int) error {
	if res.CallID == "" {
		res.CallID = call.ID
	}
	if o.persist {
		if err := rt.deps.Store.SaveMessage(ctx, Message{
			Role: "tool", ToolCallID: res.CallID, Content: res.Content, Meta: res.Meta,
		}); err != nil {
			return fmt.Errorf("chat: save tool message: %w", err)
		}
	}
	if placeholder >= 0 && placeholder < len(fr.messages) {
		fr.messages[placeholder] = Message{Role: "tool", ToolCallID: res.CallID, Content: res.Content, Meta: res.Meta}
	} else {
		fr.messages = append(fr.messages, Message{Role: "tool", ToolCallID: res.CallID, Content: res.Content, Meta: res.Meta})
	}
	fr.records = append(fr.records, ToolCallRecord{CallID: res.CallID, Name: call.Name, Result: res})
	rt.emit(ctx, o, Event{Type: EventToolResult, ToolResult: &res})
	if err := rt.deps.Lifecycle.AfterTool(ctx, frame, &res); err != nil {
		return err
	}
	return rt.record(ctx, o, TurnEventToolResult, res)
}

// appendPendingPlaceholder 在轮内等待异步回执之前，为该调用插入一条占位 tool 消息
// （Content = RuntimeConfig.PendingPlaceholder；空 → 不插，返回 -1 保持旧行为）。
//
// 持久化契约：本轮 persist 时先经 TurnStore.SavePendingTool 落库占位再进内存；
// 落库失败返回 error（本轮 error 收口，不静默丢）。
//
// 说明：生产宿主在 dispatchToolCall 已落 running 行，因此宿主侧 SavePendingTool 是幂等
// no-op；本方法保证独立使用 chat（无宿主 running 行）时 assistant.tool_calls 之后也有
// 对应 tool 占位行。
func (rt *Runtime) appendPendingPlaceholder(ctx context.Context, o runOpts, fr *frameRun, call ToolCall) (int, error) {
	text := rt.deps.Config.PendingPlaceholder
	if text == "" {
		return -1, nil
	}
	if o.persist {
		if err := rt.deps.Store.SavePendingTool(ctx, call, text); err != nil {
			return -1, fmt.Errorf("chat: save pending tool message: %w", err)
		}
	}
	fr.messages = append(fr.messages, Message{Role: "tool", ToolCallID: call.ID, Content: text})
	return len(fr.messages) - 1, nil
}

// canAwaitPending 报告是否在轮内等待异步回执（M6f-2）：有 Inbox 就等待（无超时）；
// 无 Inbox → 旧行为（Pending 立即返回）。
func (rt *Runtime) canAwaitPending() bool {
	return rt.deps.Inbox != nil
}

// awaitAutoContinue 在自动续写宽限期内等待（RETRY-2 / M6f-3）：
//   - 期间任何 Inbox 输入 → 视为用户已介入，取消本次自动续写：
//     `insert` 先走 M6f-1 插话路径（CommitInbox + 插入帧），`tool_result` 因本步已结束、
//     无待回填调用而无法按 M6f-2 回填（不重复 Dispatch），仅留痕；
//   - 宽限期到期且无输入 → 追加一条 user 续写消息（落库 + 内存 + `continue` 事件日志）；
//   - ctx 取消 → 整轮 interrupted（用未取消的 ctx 收尾，保证终态可落库）。
//
// 等待 = 单个宽限期 timer + `Inbox.Wait`（事件驱动）。
//
// 返回 terminal=true 表示整轮已终结（res 有效）；否则调用方回到本帧循环跑下一次 step。
func (rt *Runtime) awaitAutoContinue(ctx context.Context, o runOpts, depth int, fr *frameRun) (TurnResult, bool, error) {
	timer := rt.deps.Clock.After(rt.deps.Config.AutoContinueDelay)

	for {
		if item, ok := rt.pollInboxRaw(ctx, o); ok {
			switch item.Type {
			case InboxTypeInsert:
				if !rt.consumeInsertBatch(ctx, o, fr, item) {
					continue // 空内容 / 帧深超限 / 落库失败 → 未消费，继续等宽限期
				}
				// 插话已执行 → 用户已介入，插入帧跑完后取消本次自动续写。
				inner := o
				inner.skipInbox = true
				res, terminal, err := rt.runFrame(ctx, inner, depth+1, item.ID, fr)
				if err != nil {
					return TurnResult{}, false, err
				}
				if terminal {
					return res, true, nil
				}
			case InboxTypeToolResult:
				rt.deps.Logger.Debug("chat: inbox input during auto-continue grace; no pending call",
					slog.String("turn_id", o.turnID), slog.String("inbox_id", item.ID))
			}
			return TurnResult{}, false, nil // 用户 / 宿主已介入 → 取消自动续写
		}

		// 宽限期到点优先（不放宽为“恰好同时到达时随机”）。
		select {
		case <-timer:
			if err := rt.appendContinueMessage(ctx, o, fr); err != nil {
				return TurnResult{}, false, err
			}
			return TurnResult{}, false, nil
		default:
		}

		var item InboxItem
		var ok, timedOut bool
		if rt.canReadTurnInput(o) {
			item, ok, timedOut = rt.waitInboxItem(ctx, o.turnID, timer)
		} else {
			// skipInbox / 非持久轮次：本帧不取中途输入，只等宽限期 / 取消。
			select {
			case <-timer:
				timedOut = true
			case <-ctx.Done():
			}
		}
		if timedOut {
			if err := rt.appendContinueMessage(ctx, o, fr); err != nil {
				return TurnResult{}, false, err
			}
			return TurnResult{}, false, nil
		}
		if !ok {
			res, err := rt.finish(context.WithoutCancel(ctx), o, TurnStatusInterrupted, "interrupted",
				fr.final.String(), fr.messages, fr.records, fr.usage)
			return res, true, err
		}
		// 等待期取到的输入按上面的既有语义处理（插入项可能因空内容/帧深未消费 → 继续等）。
		switch item.Type {
		case InboxTypeInsert:
			if !rt.consumeInsertBatch(ctx, o, fr, item) {
				continue
			}
			inner := o
			inner.skipInbox = true
			res, terminal, err := rt.runFrame(ctx, inner, depth+1, item.ID, fr)
			if err != nil {
				return TurnResult{}, false, err
			}
			if terminal {
				return res, true, nil
			}
		case InboxTypeToolResult:
			rt.deps.Logger.Debug("chat: inbox input during auto-continue grace; no pending call",
				slog.String("turn_id", o.turnID), slog.String("inbox_id", item.ID))
		}
		return TurnResult{}, false, nil
	}
}

// appendContinueMessage 追加一条自动续写 user 消息（同一 turn 内、不终结轮次）：
// 落库（persist）→ 内存 messages → `continue` 事件日志 → 本轮续写计数 +1。
func (rt *Runtime) appendContinueMessage(ctx context.Context, o runOpts, fr *frameRun) error {
	msg := Message{Role: "user", Kind: continueMessageKind, Content: rt.deps.Config.AutoContinueText}
	if o.persist {
		if err := rt.deps.Store.SaveMessage(ctx, msg); err != nil {
			return fmt.Errorf("chat: save continue message: %w", err)
		}
	}
	fr.messages = append(fr.messages, msg)
	fr.continues++
	return rt.record(ctx, o, TurnEventContinue, nil)
}

// pendingOutcome 是「轮内等待异步回执」的结果。
// Terminal=true 表示等待期间（插入帧）已终结整轮，Res 有效。
type pendingOutcome struct {
	Result   ToolResult
	Terminal bool
	Res      TurnResult
}

// awaitPendingResult 在轮内等待一次异步工具回执（M6f-2）：
//   - `tool_result` 且匹配当前调用 → 立即返回回执（CallID 为空补为当前调用）；
//     不匹配 → 暂存（heldResults）并继续等（同一 step 的另一个异步调用随后取用）；
//     无载荷 → 忽略并继续等；
//   - `insert` → 走 M6f-1 插话路径（CommitInbox + 插入帧），跑完后**继续等**原回执；
//   - ctx 取消 → 整轮 interrupted。
//
// **chat 层不存在等待回执超时**：等待到回执到达或 ctx 取消为止；工具强制取消只由宿主的
// 执行硬上限（gateway `_meta.timeout` / 界面 hard_timeout）负责。
// 等待 = 非阻塞 `pollForResult` + `Inbox.Wait`（事件驱动，无轮询间隔）。
// 等待期间**不重复 Dispatch** 同一调用（Dispatch 已在工具循环内完成一次）。
func (rt *Runtime) awaitPendingResult(ctx context.Context, o runOpts, depth int, fr *frameRun, call ToolCall) (pendingOutcome, error) {
	// 同一 step 的多个异步调用按顺序等待：后发先至的回执已在上一次等待里暂存 → 直接取用。
	if res, ok := rt.takeHeldResult(call.ID); ok {
		return pendingOutcome{Result: res}, nil
	}
	interrupted := func() (pendingOutcome, error) {
		// 取消语义：整轮收敛到 interrupted（用未取消的 ctx 收尾，保证终态可落库）。
		res, err := rt.finish(context.WithoutCancel(ctx), o, TurnStatusInterrupted, "interrupted",
			fr.final.String(), fr.messages, fr.records, fr.usage)
		return pendingOutcome{Terminal: true, Res: res}, err
	}

	for {
		if item, ok := rt.pollForResult(ctx, o); ok {
			out, done, err := rt.handlePendingItem(ctx, o, depth, fr, call, item)
			if err != nil {
				return pendingOutcome{}, err
			}
			if done {
				return out, nil
			}
			continue
		}

		item, ok, err := rt.deps.Inbox.Wait(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return interrupted()
			}
			// Wait 失败（非取消）→ 本轮显式失败（不忙循环）。
			return pendingOutcome{}, fmt.Errorf("chat: wait tool result: %w", err)
		}
		if !ok {
			if ctx.Err() != nil {
				return interrupted()
			}
			// 无法继续等待（ok=false, err=nil）→ 本轮显式失败，不忙循环。
			return pendingOutcome{}, errors.New("chat: inbox wait stopped without input")
		}
		// 嵌套帧（skipInbox）等待自身回执期间取到的插话 → 暂存交回外层消费，继续等本帧回执。
		if o.skipInbox && item.Type == InboxTypeInsert {
			rt.heldInserts = append(rt.heldInserts, item)
			continue
		}
		out, done, err := rt.handlePendingItem(ctx, o, depth, fr, call, item)
		if err != nil {
			return pendingOutcome{}, err
		}
		if done {
			return out, nil
		}
	}
}

// handlePendingItem 处理一条等待期输入；done=true 表示本次等待已有结局（返回 out）。
func (rt *Runtime) handlePendingItem(ctx context.Context, o runOpts, depth int, fr *frameRun, call ToolCall, item InboxItem) (pendingOutcome, bool, error) {
	switch item.Type {
	case InboxTypeToolResult:
		if item.Result == nil {
			return pendingOutcome{}, false, nil
		}
		res := *item.Result
		if res.CallID == "" {
			res.CallID = call.ID
		}
		if res.CallID != call.ID {
			// 只接受匹配当前待回填调用的回执；其余（同 step 的另一个异步调用）**暂存**
			// 到 heldResults，等轮到它等待时取用（不丢弃、不重复 Dispatch）。
			rt.deps.Logger.Debug("chat: hold mismatched tool_result",
				slog.String("inbox_id", item.ID), slog.String("call_id", res.CallID))
			rt.heldResults = append(rt.heldResults, res)
			return pendingOutcome{}, false, nil
		}
		return pendingOutcome{Result: res}, true, nil
	case InboxTypeInsert:
		if rt.consumeInsertBatch(ctx, o, fr, item) {
			// 插话不打断等待：先跑完插入帧再继续等原回执。该帧不再轮询 inbox
			// （否则会抢走本循环待消费的回执）。
			inner := o
			inner.skipInbox = true
			res, terminal, err := rt.runFrame(ctx, inner, depth+1, item.ID, fr)
			if err != nil {
				return pendingOutcome{}, false, err
			}
			if terminal {
				return pendingOutcome{Terminal: true, Res: res}, true, nil
			}
		}
	}
	return pendingOutcome{}, false, nil
}

// canReadInbox 报告本帧是否可从 Inbox 取件（与 pollForResult 同判据）：
// 嵌套帧（skipInbox）仍须取**自身工具回执**，只是把途中的插话暂存交回外层。
func (rt *Runtime) canReadInbox(o runOpts) bool {
	return o.persist && rt.deps.Inbox != nil
}

// canReadTurnInput 报告本帧是否可消费**中途插话**（与 pollInboxRaw 同判据）：
// skipInbox 帧不消费插话（交回外层），也不为其阻塞等待。
func (rt *Runtime) canReadTurnInput(o runOpts) bool {
	return !o.skipInbox && rt.canReadInbox(o)
}

// inboxWaitResult 是 Wait 的一次返回值（缓冲 channel 转发，避免取消后 goroutine 泄漏）。
type inboxWaitResult struct {
	item InboxItem
	ok   bool
	err  error
}

// waitInboxItem 阻塞等待一条中途输入（事件驱动）：
//   - timer 到点 → timedOut=true；但若 Wait 同时已出队一条输入，则按输入返回（不丢项）；
//   - ctx 结束 → ok=false（调用方按取消收尾）；同上，已出队输入优先返回；
//   - 输入到达 → (item, true, false)。
//
// 依赖 Inbox.Wait（必选方法）；空队列等待不轮询、不丢已有队列项（调用方已先 Poll）。
func (rt *Runtime) waitInboxItem(ctx context.Context, turnID string, timer <-chan time.Time) (InboxItem, bool, bool) {
	// 派生 ctx：timer / 取消先到时唤醒 Wait 并让其退出（结果写回缓冲 channel 后 goroutine 结束）。
	// timer / ctx 先命中时必须 cancel 后**等 Wait goroutine 返回**（一定会写一次 ch）：
	// Wait 可能已把一条输入出队，不能把已出队项丢掉；返回 ok=true 的 item 按输入优先。
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan inboxWaitResult, 1)
	go func() {
		item, ok, err := rt.deps.Inbox.Wait(waitCtx)
		ch <- inboxWaitResult{item: item, ok: ok, err: err}
	}()
	select {
	case <-timer:
		cancel()
		if r := <-ch; r.err == nil && r.ok {
			return r.item, true, false
		}
		return InboxItem{}, false, true
	case <-ctx.Done():
		cancel()
		if r := <-ch; r.err == nil && r.ok {
			// Wait 已出队但本轮已取消：放回队首，避免用户插话丢失。
			if err := rt.deps.Inbox.Requeue(context.WithoutCancel(ctx), r.item); err != nil {
				rt.deps.Logger.Warn("chat: requeue inbox item failed",
					slog.String("turn_id", turnID), slog.String("inbox_id", r.item.ID), slog.String("err", err.Error()))
			}
		}
		return InboxItem{}, false, false
	case r := <-ch:
		if r.err == nil && r.ok {
			if ctx.Err() != nil {
				if err := rt.deps.Inbox.Requeue(context.WithoutCancel(ctx), r.item); err != nil {
					rt.deps.Logger.Warn("chat: requeue inbox item failed",
						slog.String("turn_id", turnID), slog.String("inbox_id", r.item.ID), slog.String("err", err.Error()))
				}
				return InboxItem{}, false, false
			}
			return r.item, true, false
		}
		if ctx.Err() != nil {
			return InboxItem{}, false, false
		}
		if r.err != nil {
			rt.deps.Logger.Warn("chat: inbox wait failed; fall back to timeout",
				slog.String("turn_id", turnID), slog.String("err", r.err.Error()))
		}
		// 非 ctx 的失败 / 空返回：不再重试（避免忙循环），只等 timer / 取消。
		select {
		case <-timer:
			return InboxItem{}, false, true
		case <-ctx.Done():
			return InboxItem{}, false, false
		}
	}
}

// takeHeldResult 取走一条暂存的回执（CallID 匹配才取；未命中 → false）。
func (rt *Runtime) takeHeldResult(callID string) (ToolResult, bool) {
	for i := range rt.heldResults {
		if rt.heldResults[i].CallID == callID {
			res := rt.heldResults[i]
			rt.heldResults = append(rt.heldResults[:i], rt.heldResults[i+1:]...)
			return res, true
		}
	}
	return ToolResult{}, false
}

// pollInbox 在每个 step 结束后（= 下一个 step 的 BeforeStep 之前 / 本帧收口之前）非阻塞取
// 一条中途输入并消费其中的 insert（M6f-1）。
//
// 判定顺序对齐生产 consumeInbox：空内容丢弃 → 非 insert 忽略 → 帧深超限留痕
// （不消费，由宿主持久化为 next_turn）→ 同事务落消息 + 置 consumed（CommitInbox）→
// 记 inbox_insert。ok=true 表示已建帧，调用方须执行该插入帧。
//
// 批量插话（BATCH-INSERT，2026-11-01）：首条插入项消费后，把同一时刻**紧随其后的连续 insert**
// 一并消费（每条各自落库 + 进本帧 messages）→ 一次插入帧 = 一次 LLM 请求，DB 仍逐条保留。
//
// 仅在持久化轮次轮询：子轮次（RunSubTurn）不读也不写 inbox。
func (rt *Runtime) pollInbox(ctx context.Context, o runOpts, fr *frameRun) (InboxItem, bool) {
	item, ok := rt.pollInboxRaw(ctx, o)
	if !ok || !rt.consumeInsertBatch(ctx, o, fr, item) {
		return InboxItem{}, false
	}
	return item, true
}

// consumeInsertBatch 消费一条插入项，并把紧随其后的连续 insert 一并消费到**同一插入帧**。
// 返回首条是否消费成功（false = 空内容 / 帧深超限 / 落库失败）。
func (rt *Runtime) consumeInsertBatch(ctx context.Context, o runOpts, fr *frameRun, first InboxItem) bool {
	if !rt.consumeInsert(ctx, o, fr, first) {
		return false
	}
	for {
		next, ok := rt.pollInboxRaw(ctx, o)
		if !ok {
			return true
		}
		if next.Type != InboxTypeInsert {
			// 非插话输入（tool_result 等）：本次不消费 → 原序暂存，下一次取件优先返回。
			rt.heldInbox = append(rt.heldInbox, next)
			return true
		}
		if !rt.commitInsert(ctx, fr, next) {
			// 空内容 / 帧深超限 / 落库失败 → 该条不消费（宿主侧仍 pending，轮末降级 next_turn）；
			// **不暂存**（避免每个 step 反复重试同一条）。
			return true
		}
	}
}

// pollInboxRaw 非阻塞取一条中途输入（不判定类型、不消费；等待异步回执时也用它）。
// o.skipInbox / 子轮次 / 无 Inbox → 无输入。
func (rt *Runtime) pollInboxRaw(ctx context.Context, o runOpts) (InboxItem, bool) {
	if o.skipInbox || !o.persist || rt.deps.Inbox == nil {
		return InboxItem{}, false
	}
	if item, ok := rt.takeHeldInbox(); ok {
		return item, true
	}
	if item, ok := rt.takeHeldInsert(); ok {
		return item, true
	}
	item, ok, err := rt.deps.Inbox.Poll(ctx)
	if err != nil {
		rt.deps.Logger.Warn("chat: poll inbox failed; continue without insert",
			slog.String("turn_id", o.turnID), slog.String("err", err.Error()))
		return InboxItem{}, false
	}
	if !ok {
		return InboxItem{}, false
	}
	return item, true
}

// pollForResult 是「等待异步回执」期间的取件：**skipInbox 帧同样取件**（嵌套插入帧自身的
// 工具结果也经 Inbox 回填，完全不取件只能一直等到自己的回执 / 取消）；途中取到的 insert 按序暂存
// （heldInserts），不在此建帧 —— 交回外层循环按既有语义消费。
func (rt *Runtime) pollForResult(ctx context.Context, o runOpts) (InboxItem, bool) {
	if !o.persist || rt.deps.Inbox == nil {
		return InboxItem{}, false
	}
	// heldInbox（批量插话期间顺手取出的非插话输入）**不分帧**优先返回：它们本就在原队列最前面，
	// 嵌套帧（skipInbox）自身的工具回执也可能被暂存在这里。
	if item, ok := rt.takeHeldInbox(); ok {
		return item, true
	}
	if !o.skipInbox {
		if item, ok := rt.takeHeldInsert(); ok {
			return item, true
		}
	}
	for {
		item, ok, err := rt.deps.Inbox.Poll(ctx)
		if err != nil {
			rt.deps.Logger.Warn("chat: poll inbox failed; continue waiting tool result",
				slog.String("turn_id", o.turnID), slog.String("err", err.Error()))
			return InboxItem{}, false
		}
		if !ok {
			return InboxItem{}, false
		}
		if o.skipInbox && item.Type == InboxTypeInsert {
			rt.heldInserts = append(rt.heldInserts, item)
			continue
		}
		return item, true
	}
}

// takeHeldInbox 取走一条批量插话期间暂存的非插话输入（FIFO；空 → false）。
func (rt *Runtime) takeHeldInbox() (InboxItem, bool) {
	if len(rt.heldInbox) == 0 {
		return InboxItem{}, false
	}
	item := rt.heldInbox[0]
	rt.heldInbox = rt.heldInbox[1:]
	return item, true
}

// takeHeldInsert 取走一条暂存的插话（FIFO；空 → false）。
func (rt *Runtime) takeHeldInsert() (InboxItem, bool) {
	if len(rt.heldInserts) == 0 {
		return InboxItem{}, false
	}
	item := rt.heldInserts[0]
	rt.heldInserts = rt.heldInserts[1:]
	return item, true
}

// commitInsert 是一条插话的「落库 + 进本帧上下文」（批量插话每条各落一行 messages）。
// 空内容 / 非 insert / 帧深超限 / 落库失败 → false（不消费）。
func (rt *Runtime) commitInsert(ctx context.Context, fr *frameRun, item InboxItem) bool {
	if item.Type != InboxTypeInsert {
		return false
	}
	if strings.TrimSpace(item.Content) == "" {
		return false // 空内容丢弃：不落消息、不建帧（生产同义）
	}
	if len(rt.state.Frames) >= maxInsertDepth {
		rt.deps.Logger.Warn("chat: insert frame depth limit reached; inbox item left to host",
			slog.String("inbox_id", item.ID), slog.Int("depth", len(rt.state.Frames)))
		return false
	}
	if err := rt.deps.Store.CommitInbox(ctx, item.ID, Message{Role: "user", Kind: "text", Content: item.Content}); err != nil {
		// 落消息失败 → 不建帧（宿主侧该条仍为 pending，可重试）；不终结整轮。
		rt.deps.Logger.Warn("chat: commit inbox failed; insert skipped",
			slog.String("inbox_id", item.ID), slog.String("err", err.Error()))
		return false
	}
	fr.messages = append(fr.messages, Message{Role: "user", Kind: "text", Content: item.Content})
	return true
}

// consumeInsert 消费一条中途插话（M6f-1）：空内容丢弃 → 非 insert 忽略 → 帧深超限留痕
// （不消费，由宿主持久化为 next_turn）→ CommitInbox（同事务落消息 + 置 consumed）→ 记 inbox_insert。
// ok=true 表示已建帧，调用方须执行该插入帧。
func (rt *Runtime) consumeInsert(ctx context.Context, o runOpts, fr *frameRun, item InboxItem) bool {
	if !rt.commitInsert(ctx, fr, item) {
		return false
	}
	if err := rt.record(ctx, o, TurnEventInboxInsert, FrameState{
		FrameID: item.ID, ParentFrameID: rt.currentFrameID(), Depth: len(rt.state.Frames) + 1,
	}); err != nil {
		return false
	}
	return true
}

// currentFrameID 返回当前栈顶帧 ID（栈空 = 主帧，返回空串）。rt.state.Frames 是唯一事实源。
func (rt *Runtime) currentFrameID() string {
	if n := len(rt.state.Frames); n > 0 {
		return rt.state.Frames[n-1].FrameID
	}
	return ""
}

// setResumeNote 给某帧标注「续接说明」（一次性；帧 ID 空串 = 主帧）。
func (rt *Runtime) setResumeNote(frameID string) {
	if rt.resumeNotes == nil {
		rt.resumeNotes = map[string]string{}
	}
	rt.resumeNotes[frameID] = InsertResumeNote
}

// takeResumeNote 取走某帧的续接说明（一次性；不落库、不进快照）。
func (rt *Runtime) takeResumeNote(frameID string) string {
	note := rt.resumeNotes[frameID]
	if note != "" {
		delete(rt.resumeNotes, frameID)
	}
	return note
}

// consumeStep 聚合一次 step 的流（文本 / 推理 / 工具调用 / 终态）。
// onDelta 非 nil 时逐段回调（宿主据此发光标事件）；流未以 Done 结束 → 显式错误。
//
// ctx 取消是唯一的外部出口：router 异常不关 channel 时不得让整轮永久挂起（2026-11-17）。
func consumeStep(ctx context.Context, ch <-chan StepEvent, onDelta func(string)) (text, reasoning string, calls []ToolCall, done StepEvent) {
	var b, r strings.Builder
	sawDone := false
loop:
	for {
		select {
		case <-ctx.Done():
			if !sawDone {
				done.Err = ctx.Err()
			}
			break loop
		case ev, ok := <-ch:
			if !ok {
				break loop
			}
			switch ev.Type {
			case StepEventDelta:
				b.WriteString(ev.Text)
				if onDelta != nil && ev.Text != "" {
					onDelta(ev.Text)
				}
			case StepEventReasoning:
				r.WriteString(ev.Text)
			case StepEventToolCall:
				if ev.ToolCall != nil {
					calls = appendToolCall(calls, *ev.ToolCall)
				}
			case StepEventDone:
				done = ev
				sawDone = true
			}
		}
	}
	for _, c := range done.ToolCalls {
		calls = appendToolCall(calls, c)
	}
	if !sawDone && done.Err == nil {
		done.Err = errors.New("chat: llm stream ended without done")
	}
	return b.String(), r.String(), calls, done
}

// appendToolCall 幂等追加（同 ID 覆盖，空 ID 直接追加）。
func appendToolCall(calls []ToolCall, c ToolCall) []ToolCall {
	if c.ID != "" {
		for i := range calls {
			if calls[i].ID == c.ID {
				calls[i] = c
				return calls
			}
		}
	}
	return append(calls, c)
}

// finishOf 规整 finish_reason（空 → stop）。
func finishOf(s string) string {
	if s == "" {
		return "stop"
	}
	return s
}

// turnStatusForFinish 把 finish_reason 映射为 chat 终态：
//   - `length`（输出被截断、未自动续写）→ incomplete（与宿主 session/runner.DecideTerminal 一致，
//     内存状态与持久化状态同词表）；
//   - 其余 → complete。
func turnStatusForFinish(finish string) TurnStatus {
	if finish == "length" {
		return TurnStatusIncomplete
	}
	return TurnStatusComplete
}

// finish 落 turn_end + AfterTurn + turn_complete，返回终态结果。
// 终态只写一次：已终态 → 直接返回结果（不重复 record / AfterTurn / emitComplete）。
func (rt *Runtime) finish(ctx context.Context, o runOpts, status TurnStatus, finish, text string, msgs []Message, records []ToolCallRecord, usage Usage) (TurnResult, error) {
	if llmtypes.TurnStatusTerminal(rt.state.Status) {
		return rt.result(o, text, msgs, records, usage, finish), nil
	}
	if err := rt.record(ctx, o, TurnEventEnd, TurnEndPayload{Status: status}); err != nil {
		return rt.result(o, text, msgs, records, usage, finish), err
	}
	res := rt.result(o, text, msgs, records, usage, finish)
	res.Frames = len(rt.state.Frames)
	if err := rt.deps.Lifecycle.AfterTurn(ctx, &ExecContext{TurnID: o.turnID, FrameKind: FrameMain}, &res); err != nil {
		return res, err
	}
	rt.emitComplete(ctx, o, status, text)
	return res, nil
}

// fail 记录 error 终态并返回错误。已终态 → 短路（不重复 record / emitComplete）。
func (rt *Runtime) fail(ctx context.Context, o runOpts, err error) (TurnResult, error) {
	if llmtypes.TurnStatusTerminal(rt.state.Status) {
		return rt.result(o, "", nil, nil, Usage{}, "error"), err
	}
	rt.recordQuiet(ctx, o, TurnEventEnd, TurnEndPayload{Status: TurnStatusError})
	rt.emitComplete(ctx, o, TurnStatusError, "")
	return rt.result(o, "", nil, nil, Usage{}, "error"), err
}

// result 组装 TurnResult。
func (rt *Runtime) result(o runOpts, text string, msgs []Message, records []ToolCallRecord, usage Usage, finish string) TurnResult {
	return TurnResult{
		SessionID: rt.state.SessionID, TurnID: o.turnID,
		FinalText: text, Messages: msgs, ToolCalls: records,
		Finish: finish, Usage: usage, Frames: len(rt.state.Frames),
	}
}

// record 推进状态机并写事件日志（受 turnEventLog 分级控制）。
//
// 提交顺序：先用 Seq=rt.seq+1 的事件 Apply 得到 next → AppendEvent 成功 → 才提交
// `rt.state = next; rt.seq = next.Seq`。AppendEvent 失败（或 marshal / Apply 失败）时
// **不得推进内存状态 / seq**——否则日志与内存分叉，重放会丢步。
func (rt *Runtime) record(ctx context.Context, o runOpts, typ TurnEventType, payload any) error {
	ev := TurnEvent{Seq: rt.seq + 1, Type: typ, At: rt.deps.Clock.Now()}
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("chat: marshal %s: %w", typ, err)
		}
		ev.Payload = b
	}
	next, err := Apply(rt.state, ev)
	if err != nil {
		return err
	}
	if o.persist && rt.deps.Config.EventLogLevel.Records(typ) {
		if err := rt.deps.Store.AppendEvent(ctx, ev); err != nil {
			return fmt.Errorf("chat: append event %s: %w", typ, err)
		}
	}
	rt.state = next
	rt.seq = next.Seq
	return nil
}

// recordQuiet 是崩溃路径的收尾（best-effort：不返回错误，但失败必须留 warn，不静默）。
func (rt *Runtime) recordQuiet(ctx context.Context, o runOpts, typ TurnEventType, payload any) {
	if err := rt.record(ctx, o, typ, payload); err != nil {
		rt.deps.Logger.Warn("chat: record event failed (best-effort)",
			slog.String("turn_id", o.turnID), slog.String("event", string(typ)), slog.String("err", err.Error()))
	}
}

// emit 发对外事件（非阻塞由 EventSink 实现保证；emit=false 时不发）。
func (rt *Runtime) emit(ctx context.Context, o runOpts, ev Event) {
	if !o.emit || rt.deps.Sink == nil {
		return
	}
	if ev.InstanceID == "" {
		ev.InstanceID = rt.p.InstanceID
	}
	if ev.SessionID == "" {
		ev.SessionID = rt.state.SessionID
	}
	if ev.TurnID == "" {
		ev.TurnID = o.turnID
	}
	if ev.At.IsZero() {
		ev.At = rt.deps.Clock.Now()
	}
	rt.deps.Sink.Emit(ctx, ev)
}

func (rt *Runtime) emitComplete(ctx context.Context, o runOpts, status TurnStatus, text string) {
	rt.emit(ctx, o, Event{Type: EventTurnComplete, Status: string(status), Text: text})
}

// systemClock 是 Clock 的系统实现。
type systemClock struct{}

func (systemClock) Now() time.Time                         { return time.Now() }
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
