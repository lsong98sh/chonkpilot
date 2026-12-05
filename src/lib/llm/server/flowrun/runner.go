// Package flowrun 把 flow 内核接入 agent.TurnRunner：每个 turn 一个 Driver
// （root Flow + 每 Flow 独立执行单元）。工具调用各自是一个 ToolFlow 子流程：
// 工具在子流程 goroutine 中执行，父流程通过控制信号选择安全点/转异步/中断/取消。
package flowrun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
	"github.com/lsong98sh/chonkpilot-agent/flow"
)

// InsertMode 是插话到达工具等待点时父流程对当前工具的处理方式。
//
//   - safe_point：安全点插入（默认），等工具自然结束后再插入；
//   - detach：强制转异步，工具继续后台执行，父流程立即插入；
//   - interrupt：发内部终止信号，等工具正常返回后插入（需工具支持取消协议）；
//   - cancel：发取消信号后立即按 cancelled 收口，然后插入。
type InsertMode string

const (
	InsertSafePoint InsertMode = "safe_point"
	InsertDetach    InsertMode = "detach"
	InsertInterrupt InsertMode = "interrupt"
	InsertCancel    InsertMode = "cancel"
)

// Config 是一轮 Flow Runner 的依赖。
type Config struct {
	Step               runpub.StepFunc
	Tools              runpub.ToolExecutor
	InstanceID         string
	PendingPlaceholder string
	// MaxSteps 是单轮推进步数上限（<=0 = 宿主默认 16），防住无等待死循环。
	MaxSteps int
	// ToolMeta 是本轮工具能力声明（未声明 → agent.DefaultToolMeta）；决定
	// tool 事件的 Interruptible/CancelMode，是 Chat 插话/停止门禁的输入。
	ToolMeta map[string]agent.ToolMeta
	// Policies 是内核可替换策略（Cancel/Continue）；零值 = 历史默认。
	Policies agent.Policies

	AutoContinue      bool
	AutoContinueMax   int
	AutoContinueDelay time.Duration
	ContinueText      string

	// InsertMode 是本轮插话策略；空 = 安全点插入。
	InsertMode InsertMode
	// CancelTool/AbortTool/DetachTool 是宿主执行池控制面（按 call_id 定位在飞调用）。
	// CancelTool = 撤销调用；AbortTool = 强制终止（可缺失，缺失时 abort 退化到 CancelTool）；
	// DetachTool = 转后台。未注入 = 对应能力不可用。
	CancelTool func(ctx context.Context, callID string) (bool, error)
	AbortTool  func(ctx context.Context, callID string) (bool, error)
	DetachTool func(ctx context.Context, callID string) (string, error)
}

// Runner 是 agent.TurnRunner 的 flow 实现；每轮新建。
type Runner struct {
	cfg Config
}

var _ agent.TurnRunner = (*Runner)(nil)

// New 创建每轮 Runner。
func New(cfg Config) *Runner { return &Runner{cfg: cfg} }

type turnState struct {
	req          agent.TurnRequest
	all          []agent.Message // 输入 + 本轮增量，供下一 Step
	out          []agent.Message // 本轮新增，TurnResult.Messages
	usage        agent.Usage
	step         int
	tools        []agent.ToolCall
	toolIndex    int
	hasTools     bool
	inputs       chan agent.TurnInput
	held         map[string]agent.ToolResult
	nested       map[string]chan runpub.ToolOutcome
	seenMsgs     map[string]bool
	continues    int
	needContinue bool
	incomplete   bool

	mu     sync.Mutex
	active *activeTool
}

// activeTool 是当前等待工具子流程的调用。子流程 ID/控制 key 在 StartChild
// 之后才可知，因此先登记调用与结果通道，再补齐 ID。
type activeTool struct {
	call        agent.ToolCall
	callKey     string // 父等待边/子流程调用 key（每次派发唯一）
	childID     string
	controlKey  string
	resultCh    chan runpub.ToolOutcome
	placeholder int // st.all 中占位 tool 消息下标；-1 = 无
}

func (st *turnState) setActive(call agent.ToolCall, callKey, childID, controlKey string, resultCh chan runpub.ToolOutcome) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.active = &activeTool{call: call, callKey: callKey, childID: childID, controlKey: controlKey, resultCh: resultCh, placeholder: -1}
}

func (st *turnState) setActivePlaceholder(callID string, idx int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.active != nil && st.active.call.ID == callID {
		st.active.placeholder = idx
	}
}

func (st *turnState) setActiveChild(callID, childID, controlKey string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.active != nil && st.active.call.ID == callID {
		st.active.childID = childID
		st.active.controlKey = controlKey
	}
}

func (st *turnState) putHeld(res agent.ToolResult) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.held == nil {
		st.held = make(map[string]agent.ToolResult)
	}
	st.held[res.CallID] = res
}

func (st *turnState) takeHeld(callID string) (agent.ToolResult, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	res, ok := st.held[callID]
	if ok {
		delete(st.held, callID)
	}
	return res, ok
}

func (st *turnState) deleteHeld(callID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.held, callID)
}

func (st *turnState) clearActive(callID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.active != nil && st.active.call.ID == callID {
		st.active = nil
	}
}

func (st *turnState) activeSnapshot() (agent.ToolCall, string, string, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.active == nil {
		return agent.ToolCall{}, "", "", ""
	}
	return st.active.call, st.active.callKey, st.active.childID, st.active.controlKey
}

// deliverToolResult 把宿主回执投给工具子流程；当前没有对应在飞调用时返回 false，
// 由调用方落入 held（晚到/已取消结果）。
func (st *turnState) deliverToolResult(res agent.ToolResult) bool {
	st.mu.Lock()
	active := st.active
	if res.CallID == "" && active != nil {
		// 宿主未绑定 call_id：按旧 runner 语义补当前等待中的调用。
		res.CallID = active.call.ID
	}
	var nested chan runpub.ToolOutcome
	if res.CallID != "" {
		if ch := st.nested[res.CallID]; ch != nil {
			nested = ch
			delete(st.nested, res.CallID)
		}
	}
	st.mu.Unlock()
	out := runpub.ToolOutcome{Content: res.Content, IsError: res.IsError, Meta: res.Meta}
	if nested != nil {
		select {
		case nested <- out:
			return true
		default:
		}
	}
	if active == nil || active.resultCh == nil || res.CallID != active.call.ID {
		return false
	}
	select {
	case active.resultCh <- out:
		return true
	default:
		return false
	}
}

func (r *Runner) RunTurn(ctx context.Context, req agent.TurnRequest) (agent.TurnResult, error) {
	if r.cfg.Step == nil {
		return agent.TurnResult{}, errors.New("flowrun: Step is required")
	}
	st := &turnState{
		req: req, all: append([]agent.Message(nil), req.Messages...),
		inputs: make(chan agent.TurnInput, 64), held: make(map[string]agent.ToolResult),
		nested: make(map[string]chan runpub.ToolOutcome), seenMsgs: make(map[string]bool),
	}
	llm := &stepAction{runner: r, st: st}
	tools := &toolsAction{runner: r, st: st}

	hasTools := func(inst *flow.Instance) bool {
		v, _ := inst.Vars["flowrun.hasTools"].(bool)
		return v
	}
	def := &flow.Definition{
		ID: "turn", Version: 1, Entry: "e", Complete: "c",
		Nodes: map[string]*flow.Node{
			"e":   {ID: "e", Kind: flow.KindEntry, Edges: []flow.Edge{{To: "llm", Kind: flow.EdgeForward}}},
			"llm": {ID: "llm", Kind: flow.KindAction, Action: "llm", Edges: []flow.Edge{{To: "fork", Kind: flow.EdgeForward}}},
			"fork": {ID: "fork", Kind: flow.KindFork, ForkMode: flow.ForkExclusive, Edges: []flow.Edge{
				{To: "tools", Kind: flow.EdgeForward, Cond: hasTools},
				{To: "llm", Kind: flow.EdgeForward, Cond: func(inst *flow.Instance) bool {
					v, _ := inst.Vars["flowrun.needContinue"].(bool)
					return v
				}},
				{To: "c", Kind: flow.EdgeForward},
			}},
			"tools": {ID: "tools", Kind: flow.KindAction, Action: "tools", Edges: []flow.Edge{{To: "llm", Kind: flow.EdgeForward}}},
			"c":     {ID: "c", Kind: flow.KindComplete},
		},
	}
	driver := flow.NewDriver(ctx)
	defer driver.Close()
	// 步预算是“LLM step”预算（与旧 runner 同口径），由 Action 在每次调用
	// Step 前检查；Flow 引擎自身的 MaxSteps 不用作业务预算（节点步 ≠ LLM step）。
	rootID, err := driver.Start(def, map[string]flow.Handler{"llm": llm, "tools": tools}, time.Now().UTC(), nil)
	if err != nil {
		return agent.TurnResult{}, err
	}
	inCtx, stopInput := context.WithCancel(ctx)
	defer stopInput()
	if req.Input != nil {
		go func() {
			for {
				select {
				case <-inCtx.Done():
					return
				case in, ok := <-req.Input:
					if !ok {
						return
					}
					if in.Kind == agent.TurnInputStop {
						driver.Cancel(rootID)
						continue
					}
					switch in.Kind {
					case agent.TurnInputMessage:
						// 先入队插话，再下发工具控制；子流程收口后 toolsAction 会
						// 先消费消息并跑插入帧，再继续下一条工具调用。
						select {
						case st.inputs <- in:
						case <-inCtx.Done():
							return
						}
						mode := r.cfg.InsertMode
						if in.InsertMode != "" {
							mode = InsertMode(in.InsertMode)
						}
						routeInsertToTool(driver, mode, st)
						if mode == "" || mode == InsertSafePoint {
							wakeToolInbox(driver, rootID, st)
						}
					case agent.TurnInputToolResult:
						// 回执可能在工具子流程登记之前到达（异步结果先于派发）。
						// 此时直接进 held，由 startTool 取走；不能塞回消息队列，
						// 否则父流程已 Park、无人再排空该队列 → 死锁。
						if in.Result != nil {
							if !st.deliverToolResult(*in.Result) {
								st.putHeld(*in.Result)
							}
						}
					default:
						select {
						case st.inputs <- in:
						case <-inCtx.Done():
							return
						}
					}
				}
			}
		}()
	}
	res, err := driver.Wait(rootID, 0)
	if err != nil {
		return agent.TurnResult{}, err
	}
	if ctx.Err() != nil {
		return agent.TurnResult{Messages: st.out, Usage: st.usage, Err: ctx.Err().Error()}, ctx.Err()
	}
	if res.Final != flow.ActCompleted {
		msg := res.Error
		if msg == "" {
			msg = string(res.Final)
		}
		if res.Final == flow.ActCancelled {
			return agent.TurnResult{Messages: st.out, Usage: st.usage, Err: msg}, runpub.ErrStopped
		}
		// 保留旧 runner 的哨兵错误身份（Chat/宿主用 errors.Is 或错误文案分类）；
		// 内核终态只携带文案，因此在这里按唯一文案映射。
		if msg == runpub.ErrMaxSteps.Error() {
			return agent.TurnResult{Messages: st.out, Usage: st.usage, Err: msg}, runpub.ErrMaxSteps
		}
		if msg == runpub.ErrNoInput.Error() {
			return agent.TurnResult{Messages: st.out, Usage: st.usage, Err: msg}, runpub.ErrNoInput
		}
		return agent.TurnResult{Messages: st.out, Usage: st.usage, Err: msg}, errors.New(msg)
	}
	if st.incomplete {
		return agent.TurnResult{Messages: st.out, Usage: st.usage, Err: runpub.ErrIncomplete.Error(), Incomplete: true}, runpub.ErrIncomplete
	}
	return agent.TurnResult{Messages: st.out, Usage: st.usage}, nil
}

type stepAction struct {
	runner *Runner
	st     *turnState
}

func (a *stepAction) Execute(ctx *flow.ExecCtx) (flow.Outcome, error) {
	a.drainInputs()
	ctx.Inst.Vars["flowrun.needContinue"] = false
	if err := a.runner.checkStepBudget(a.st.step); err != nil {
		return flow.Outcome{}, err
	}
	step := a.st.step
	provider, model := a.st.req.Actor.LLM.Provider, a.st.req.Actor.LLM.Model
	emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepRunning, Provider: provider, Model: model}})
	reply, err := a.runner.cfg.Step(ctx.Context, runpub.StepRequest{
		TurnID: a.st.req.TurnID, Model: model,
		Messages: append([]agent.Message(nil), a.st.all...),
		Tools:    append([]string(nil), a.st.req.Tools...),
		OnDelta: func(d runpub.StepDelta) {
			if a.st.req.OnDelta != nil {
				a.st.req.OnDelta(agent.MessageDelta{ChatID: a.st.req.ChatID, TurnID: a.st.req.TurnID, Step: step, Text: d.Text, Reasoning: d.Reasoning})
			}
		},
		OnRetry: func(rs agent.RetryState) {
			if a.st.req.OnUpdate != nil {
				cp := rs
				a.st.req.OnUpdate(agent.TurnUpdate{Retry: &cp})
			}
		},
	})
	if err != nil {
		if ctxErr := ctx.Context.Err(); ctxErr != nil {
			emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepCancelled, Provider: provider, Model: model}, Reason: ctxErr.Error()})
			return flow.Outcome{}, ctxErr
		}
		emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepFailed, Provider: provider, Model: model}})
		return flow.Outcome{}, err
	}
	a.st.usage.InputTokens += reply.Usage.InputTokens
	a.st.usage.OutputTokens += reply.Usage.OutputTokens
	a.st.usage.TotalTokens += reply.Usage.TotalTokens
	emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{
		Index: step, Status: agent.StepComplete, Provider: provider, Model: model,
		Usage: agent.StepUsage{InputTokens: reply.Usage.InputTokens, OutputTokens: reply.Usage.OutputTokens, TotalTokens: reply.Usage.TotalTokens, Raw: reply.UsageRaw},
	}})
	a.st.step++
	if reply.Text != "" || len(reply.ToolCalls) > 0 {
		msg := agent.Message{Role: agent.RoleAssistant, Text: reply.Text, Reasoning: reply.Reasoning, ToolCalls: reply.ToolCalls, CreatedAt: time.Now().UTC()}
		a.st.all = append(a.st.all, msg)
		a.st.out = append(a.st.out, msg)
	}
	a.st.tools = reply.ToolCalls
	a.st.hasTools = len(reply.ToolCalls) > 0
	ctx.Inst.Vars["flowrun.hasTools"] = a.st.hasTools
	switch reply.Finish {
	case runpub.FinishError:
		emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepFailed, Provider: provider, Model: model}, Reason: "run: finish=error"})
		return flow.Outcome{}, errors.New("run: finish=error")
	case runpub.FinishLength:
		dec := a.runner.continueDecision(a.st.continues)
		if !dec.Continue {
			a.st.incomplete = true
			a.st.hasTools = false
			ctx.Inst.Vars["flowrun.hasTools"] = false
			break
		}
		a.st.continues++
		text := dec.Text
		if text == "" {
			text = runpub.ContinuePrompt
		}
		msg := agent.Message{Role: agent.RoleUser, Kind: runpub.KindContinue, Text: text, CreatedAt: time.Now().UTC()}
		a.st.all = append(a.st.all, msg)
		a.st.out = append(a.st.out, msg)
		a.st.needContinue = true
		a.st.hasTools = false
		ctx.Inst.Vars["flowrun.hasTools"] = false
		ctx.Inst.Vars["flowrun.needContinue"] = true
		// 续写宽限期：期间插话到达即提前续写（用户已介入），Stop/ctx 立即收口。
		if err := a.waitContinue(ctx); err != nil {
			return flow.Outcome{}, err
		}
	}
	return flow.Outcome{Result: &flow.Result{Output: reply.Text}}, nil
}

func (a *stepAction) drainInputs() {
	for {
		select {
		case in := <-a.st.inputs:
			switch in.Kind {
			case agent.TurnInputMessage:
				a.st.consumeInsert(a.st.req, in)
			case agent.TurnInputToolResult:
				if in.Result != nil && in.Result.CallID != "" {
					a.st.putHeld(*in.Result)
				}
			}
		default:
			return
		}
	}
}

func (st *turnState) consumeInsert(req agent.TurnRequest, in agent.TurnInput) bool {
	if in.Kind != agent.TurnInputMessage || strings.TrimSpace(in.Message.Text) == "" {
		return false
	}
	if in.Message.ID != "" {
		if st.seenMsgs[in.Message.ID] {
			return false
		}
		st.seenMsgs[in.Message.ID] = true
	}
	if in.InboxID != "" {
		emitUpdate(req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateInbox, InboxID: in.InboxID, InboxStatus: agent.InboxConsumed})
	}
	st.all = append(st.all, in.Message)
	st.out = append(st.out, in.Message)
	return true
}

func (a *toolsAction) insertStep(ctx *flow.ExecCtx) error {
	for round := 0; ; round++ {
		if err := a.runner.checkStepBudget(a.st.step); err != nil {
			return err
		}
		step := a.st.step
		provider, model := a.st.req.Actor.LLM.Provider, a.st.req.Actor.LLM.Model
		emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepRunning, Provider: provider, Model: model}})
		reply, err := a.runner.cfg.Step(ctx.Context, runpub.StepRequest{
			TurnID: a.st.req.TurnID, Model: model,
			Messages: append([]agent.Message(nil), a.st.all...),
			Tools:    append([]string(nil), a.st.req.Tools...),
			OnDelta: func(d runpub.StepDelta) {
				if a.st.req.OnDelta != nil {
					a.st.req.OnDelta(agent.MessageDelta{ChatID: a.st.req.ChatID, TurnID: a.st.req.TurnID, Step: step, Text: d.Text, Reasoning: d.Reasoning})
				}
			},
			OnRetry: func(rs agent.RetryState) {
				if a.st.req.OnUpdate != nil {
					cp := rs
					a.st.req.OnUpdate(agent.TurnUpdate{Retry: &cp})
				}
			},
		})
		if err != nil {
			if ctxErr := ctx.Context.Err(); ctxErr != nil {
				emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepCancelled, Provider: provider, Model: model}, Reason: ctxErr.Error()})
				return ctxErr
			}
			emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepFailed, Provider: provider, Model: model}})
			return err
		}
		a.st.usage.InputTokens += reply.Usage.InputTokens
		a.st.usage.OutputTokens += reply.Usage.OutputTokens
		a.st.usage.TotalTokens += reply.Usage.TotalTokens
		emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{
			Index: step, Status: agent.StepComplete, Provider: provider, Model: model,
			Usage: agent.StepUsage{InputTokens: reply.Usage.InputTokens, OutputTokens: reply.Usage.OutputTokens, TotalTokens: reply.Usage.TotalTokens, Raw: reply.UsageRaw},
		}})
		a.st.step++
		if reply.Text != "" || len(reply.ToolCalls) > 0 {
			msg := agent.Message{Role: agent.RoleAssistant, Text: reply.Text, Reasoning: reply.Reasoning, ToolCalls: reply.ToolCalls, CreatedAt: time.Now().UTC()}
			a.st.all = append(a.st.all, msg)
			a.st.out = append(a.st.out, msg)
		}
		if reply.Finish == runpub.FinishError {
			emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateStep, Step: agent.StepState{Index: step, Status: agent.StepFailed, Provider: provider, Model: model}, Reason: "run: finish=error"})
			return errors.New("run: finish=error")
		}
		if len(reply.ToolCalls) == 0 || round >= maxInsertToolRounds {
			return nil
		}
		// 插入帧内允许嵌套工具：逐 call 派发->等待回执->再跑插入帧，直到无工具调用。
		for _, call := range reply.ToolCalls {
			if err := a.runNestedTool(ctx, call); err != nil {
				return err
			}
		}
	}
}

func (a *toolsAction) runNestedTool(ctx *flow.ExecCtx, call agent.ToolCall) error {
	emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateTool, Tool: agent.ToolCallState{
		CallID: call.ID, Name: call.Name, Phase: agent.ToolRunning, CancelMode: a.cancelMode(call.Name),
	}})
	if a.runner.cfg.Tools == nil {
		a.appendToolResult(call, "[no tool executor]", true, nil, "no_tool_executor")
		return nil
	}
	ch := make(chan runpub.ToolOutcome, 1)
	a.st.addNested(call.ID, ch)
	out, err := a.runner.cfg.Tools.Dispatch(ctx.Context, call)
	if err != nil {
		a.st.removeNested(call.ID)
		a.appendToolResult(call, err.Error(), true, nil, "dispatch_error")
		return nil
	}
	if out.Pending {
		if a.st.req.Input == nil {
			a.st.removeNested(call.ID)
			a.appendToolResult(call, runpub.ErrNoInput.Error(), true, nil, "interrupted")
			return runpub.ErrNoInput
		}
		emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateTool, Tool: agent.ToolCallState{
			CallID: call.ID, Name: call.Name, Phase: agent.ToolWaiting, Wait: agent.WaitSpec{Kind: agent.WaitResult, Ref: call.ID},
			Interruptible: a.runner.toolMeta(call.Name).WaitInterruptible, CancelMode: a.cancelMode(call.Name),
		}})
		select {
		case got := <-ch:
			out = got
		case <-ctx.Context.Done():
			a.st.removeNested(call.ID)
			if a.runner.cfg.CancelTool != nil {
				_, _ = a.runner.cfg.CancelTool(context.Background(), call.ID)
			}
			a.appendToolResult(call, `{"ok":false,"state":"interrupted"}`, true, nil, "interrupted")
			return ctx.Context.Err()
		}
	}
	reason := ""
	if out.Denied {
		reason = "tool_denied"
		if out.Content == "" {
			out.Content = `{"ok":false,"error":"tool_denied"}`
		}
	}
	a.appendToolResult(call, out.Content, out.IsError, out.Meta, reason)
	return nil
}

func (st *turnState) addNested(id string, ch chan runpub.ToolOutcome) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.nested == nil {
		st.nested = make(map[string]chan runpub.ToolOutcome)
	}
	st.nested[id] = ch
}

func (st *turnState) removeNested(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.nested, id)
}

type toolsAction struct {
	runner *Runner
	st     *turnState
}

func (a *toolsAction) Execute(ctx *flow.ExecCtx) (flow.Outcome, error) {
	if ctx.HasWake {
		switch {
		case isInboxWake(ctx.Wake):
			// 插话唤醒与工具收口可能同刻到达：若工具已先收口，唤醒就是
			// 合法但过期的信号，排空插话后继续正常推进，不能 fail。
			call, callKey, _, _ := a.st.activeSnapshot()
			if err := a.drainPending(ctx); err != nil {
				return flow.Outcome{}, err
			}
			if call.ID != "" {
				return flow.Outcome{Park: &flow.Park{Key: callKey}}, nil
			}
		case isToolFlowAck(ctx.Wake):
			// 同上：ack 在收口后到达时忽略，不把它当成错误。
			call, callKey, _, _ := a.st.activeSnapshot()
			if call.ID == "" {
				break
			}
			emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateTool, Tool: agent.ToolCallState{
				CallID: call.ID, Name: call.Name, Phase: agent.ToolDetached, Reason: "detach", CancelMode: a.cancelMode(call.Name),
			}})
			if err := a.drainPending(ctx); err != nil {
				return flow.Outcome{}, err
			}
			return flow.Outcome{Park: &flow.Park{Key: callKey}}, nil
		default:
			if err := a.finishTool(ctx); err != nil {
				return flow.Outcome{}, err
			}
		}
	}
	for a.st.toolIndex < len(a.st.tools) {
		call := a.st.tools[a.st.toolIndex]
		if res, ok := a.st.takeHeld(call.ID); ok {
			a.appendToolResult(call, res.Content, res.IsError, res.Meta, "")
			a.st.toolIndex++
			continue
		}
		if a.runner.cfg.Tools == nil {
			a.appendToolResult(call, "[no tool executor]", true, nil, "no_tool_executor")
			a.st.toolIndex++
			continue
		}
		callKey, err := a.startTool(ctx, call)
		if err != nil {
			a.appendToolResult(call, err.Error(), true, nil, "dispatch_error")
			a.st.toolIndex++
			continue
		}
		return flow.Outcome{Park: &flow.Park{Key: callKey}}, nil
	}
	a.st.tools = nil
	a.st.toolIndex = 0
	a.st.hasTools = false
	ctx.Inst.Vars["flowrun.hasTools"] = false
	return flow.Outcome{Result: &flow.Result{Output: nil}}, nil
}

// startTool 为一次工具调用创建独立 ToolFlow 子流程：
//   - 真实 Dispatch 在子流程的 goroutine 中运行，主流程 Action 只 Park；
//   - 子流程等待 key 与控制 key 分离，插话/Stop 不会被误认为工具结果；
//   - 工具能力（Cancel/Detach）由宿主执行池端口提供；缺失则不可中断/不可转异步。
func (a *toolsAction) startTool(ctx *flow.ExecCtx, call agent.ToolCall) (string, error) {
	resultCh := make(chan runpub.ToolOutcome, 1)
	// callKey 必须每次派发唯一：模型/测试可能跨 step 复用同一 call ID，
	// 若以 call ID 作 key，StartChild 会命中已完成的旧子流程并永久 Park。
	callKey := toolChildKey(a.st.step, a.st.toolIndex, call.ID)
	a.st.setActive(call, callKey, "", "", resultCh)
	if res, ok := a.st.takeHeld(call.ID); ok {
		resultCh <- runpub.ToolOutcome{Content: res.Content, IsError: res.IsError, Meta: res.Meta}
	} else if res, ok := a.st.takeHeld(""); ok {
		// 宿主未绑定 call_id 的回执：旧 runner 语义是“补当前等待中的调用”。
		resultCh <- runpub.ToolOutcome{Content: res.Content, IsError: res.IsError, Meta: res.Meta}
	}
	idx := -1
	if a.runner.cfg.PendingPlaceholder != "" {
		idx = len(a.st.all)
		a.st.all = append(a.st.all, agent.Message{
			Role: agent.RoleTool, ToolCallID: call.ID, Text: a.runner.cfg.PendingPlaceholder,
		})
		a.st.setActivePlaceholder(call.ID, idx)
	}
	emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateTool, Tool: agent.ToolCallState{
		CallID: call.ID, Name: call.Name, Phase: agent.ToolRunning, CancelMode: a.cancelMode(call.Name),
	}})
	cfg := flow.ToolFlowConfig{
		Execute: func(tctx context.Context) (any, error) {
			return a.runTool(tctx, call, resultCh)
		},
		Cancel: func(reason string) bool {
			if a.runner.cfg.CancelTool == nil {
				return false
			}
			ok, err := a.runner.cfg.CancelTool(context.Background(), call.ID)
			return err == nil && ok
		},
		Abort: func(reason string) {
			if a.runner.cfg.AbortTool != nil {
				_, _ = a.runner.cfg.AbortTool(context.Background(), call.ID)
				return
			}
			if a.runner.cfg.CancelTool != nil {
				_, _ = a.runner.cfg.CancelTool(context.Background(), call.ID)
			}
		},
		Detach: func() bool {
			if a.runner.cfg.DetachTool == nil {
				return false
			}
			_, err := a.runner.cfg.DetachTool(context.Background(), call.ID)
			return err == nil
		},
	}
	def, handlers := flow.NewToolFlow("flowrun-tool", cfg)
	childID, err := ctx.Host.StartChild(ctx.Inst.ID, callKey, def, handlers, nil)
	if err != nil {
		a.st.clearActive(call.ID)
		return "", err
	}
	a.st.setActiveChild(call.ID, childID, flow.ToolFlowKey(childID))
	emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateTool, Tool: agent.ToolCallState{
		CallID: call.ID, Name: call.Name, Phase: agent.ToolWaiting,
		Wait:          agent.WaitSpec{Kind: agent.WaitResult, Ref: call.ID},
		Interruptible: a.runner.toolMeta(call.Name).WaitInterruptible, CancelMode: a.cancelMode(call.Name),
	}})
	return callKey, nil
}

func (a *toolsAction) runTool(ctx context.Context, call agent.ToolCall, results <-chan runpub.ToolOutcome) (any, error) {
	out, err := a.runner.cfg.Tools.Dispatch(ctx, call)
	if err != nil {
		return nil, err
	}
	if out.Pending {
		if a.st.req.Input == nil {
			// 没有输入通道就没有回执来源：立即失败，绝不永久挂起。
			return nil, runpub.ErrNoInput
		}
		select {
		case got := <-results:
			out = got
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return out, nil
}

// finishTool 把已完成的工具子流程结果折成工具消息；插话在子流程收口后、
// 工具回执前处理，保证“插话 → 插入帧 → 工具结果”的顺序。
type inboxWake struct{}

func isInboxWake(v any) bool {
	_, ok := v.(inboxWake)
	return ok
}

// wakeToolInbox 让正在等待工具子流程的父 Action 醒来处理插话（安全点插入）：
// 工具继续运行，父 Action 只消费 inbox/插入帧后重新 Park 在同一个 callKey。
func wakeToolInbox(d *flow.Driver, rootID string, st *turnState) {
	call, callKey, childID, _ := st.activeSnapshot()
	if call.ID == "" || childID == "" {
		return
	}
	_ = d.Deliver(rootID, flow.Signal{Kind: flow.SigToolCtrl, Key: callKey, Payload: inboxWake{}})
}

func (a *toolsAction) finishTool(ctx *flow.ExecCtx) error {
	call, _, _, _ := a.st.activeSnapshot()
	if call.ID == "" {
		return nil
	}
	tr, ok := toolFlowResultFromWake(ctx.Wake)
	if !ok {
		a.st.clearActive(call.ID)
		return fmt.Errorf("flowrun: invalid tool flow result for %s: %T", call.ID, ctx.Wake)
	}
	if err := a.drainPending(ctx); err != nil {
		a.st.clearActive(call.ID)
		return err
	}
	a.st.deleteHeld(call.ID)
	switch tr.Status {
	case flow.ToolFlowDetached:
		// 转异步：本次调用先以 detached 回执收口；后台结果由宿主按通知/迟到结果处理。
		a.appendToolResult(call, `{"ok":true,"state":"detached"}`, false, nil, "detached")
	case flow.ToolFlowCancelled:
		a.appendToolResult(call, `{"ok":false,"state":"cancelled"}`, true, nil, "cancelled")
	case flow.ToolFlowInterrupted:
		a.appendToolResult(call, `{"ok":false,"state":"interrupted"}`, true, nil, "interrupted")
	case flow.ToolFlowError:
		if tr.Error == runpub.ErrNoInput.Error() {
			a.st.clearActive(call.ID)
			return runpub.ErrNoInput
		}
		a.appendToolResult(call, tr.Error, true, nil, "tool_error")
	default:
		out, ok := toolOutcomeFromValue(tr.Output)
		if !ok {
			a.appendToolResult(call, fmt.Sprintf("[invalid tool outcome %T]", tr.Output), true, nil, "invalid_outcome")
			break
		}
		reason := ""
		if out.Denied {
			reason = "tool_denied"
			if out.Content == "" {
				out.Content = `{"ok":false,"error":"tool_denied"}`
			}
		}
		a.appendToolResult(call, out.Content, out.IsError, out.Meta, reason)
	}
	a.st.clearActive(call.ID)
	a.st.toolIndex++
	return nil
}

func (a *toolsAction) appendToolResult(call agent.ToolCall, text string, isError bool, meta map[string]any, reason string) {
	outcome := agent.ToolDone
	switch reason {
	case "cancelled":
		outcome = agent.ToolCancelled
	case "interrupted":
		outcome = agent.ToolInterrupted
	case "tool_denied":
		outcome = agent.ToolDenied
	default:
		if isError {
			outcome = agent.ToolError
		}
	}
	msg := agent.Message{Role: agent.RoleTool, ToolCallID: call.ID, Text: text, Meta: meta}
	a.st.mu.Lock()
	idx := -1
	if a.st.active != nil && a.st.active.call.ID == call.ID {
		idx = a.st.active.placeholder
	}
	a.st.mu.Unlock()
	if idx >= 0 && idx < len(a.st.all) && a.st.all[idx].Role == agent.RoleTool && a.st.all[idx].ToolCallID == call.ID {
		a.st.all[idx] = msg
	} else {
		a.st.all = append(a.st.all, msg)
	}
	a.st.out = append(a.st.out, msg)
	emitUpdate(a.st.req.OnUpdate, agent.TurnUpdate{Kind: agent.TurnUpdateTool, Tool: agent.ToolCallState{
		CallID: call.ID, Name: call.Name, Phase: agent.ToolSettled, Outcome: outcome,
		CancelMode: a.cancelMode(call.Name), Reason: reason,
	}})
}

// drainPending 消费工具子流程收口期间已入队的插话/迟到回执。
func (a *toolsAction) drainPending(ctx *flow.ExecCtx) error {
	for {
		select {
		case in := <-a.st.inputs:
			switch in.Kind {
			case agent.TurnInputMessage:
				if a.st.consumeInsert(a.st.req, in) {
					if err := a.insertStep(ctx); err != nil {
						return err
					}
				}
			case agent.TurnInputToolResult:
				if in.Result != nil && in.Result.CallID != "" {
					a.st.putHeld(*in.Result)
				}
			}
		default:
			return nil
		}
	}
}

// toolMeta 取工具声明；未声明 → 内核默认（等待期可插话、协作取消）。
func (r *Runner) toolMeta(name string) agent.ToolMeta {
	if m, ok := r.cfg.ToolMeta[name]; ok {
		return m
	}
	return agent.DefaultToolMeta()
}

// cancelMode 优先走注入策略；未注入 → 内核内置解析。未注入执行池控制面时
// 工具不可取消，事件必须如实上报 none（Chat 据此拒绝取消/插话）。
func (r *Runner) cancelMode(name string) agent.CancelMode {
	if r.cfg.CancelTool == nil {
		return agent.CancelNoneMode
	}
	m := r.toolMeta(name)
	if p := r.cfg.Policies.Cancel; p != nil {
		return p.CancelMode(m)
	}
	return agent.ResolveCancelMode(m)
}

func (a *toolsAction) cancelMode(name string) agent.CancelMode { return a.runner.cancelMode(name) }

// continueDecision 优先走注入策略；未注入 → 历史默认（开关 + 硬预算）。
func (r *Runner) continueDecision(used int) agent.ContinueDecision {
	if p := r.cfg.Policies.Continue; p != nil {
		return p.Continue(agent.ContinueInput{
			Finish:    runpub.FinishLength,
			Continues: used,
			Max:       r.cfg.AutoContinueMax,
			Enabled:   r.cfg.AutoContinue,
			Text:      r.cfg.ContinueText,
		})
	}
	if !r.cfg.AutoContinue || r.cfg.AutoContinueMax <= 0 || used >= r.cfg.AutoContinueMax {
		return agent.ContinueDecision{}
	}
	return agent.ContinueDecision{Continue: true, Text: r.cfg.ContinueText}
}

// maxInsertToolRounds 限制插入帧内“工具 → 再请求”的轮数（与旧 runner 同值）。
const maxInsertToolRounds = 4

// maxSteps 是单轮 LLM step 上限（<=0 = 宿主默认 16）。
func (r *Runner) maxSteps() int {
	if r.cfg.MaxSteps > 0 {
		return r.cfg.MaxSteps
	}
	return 16
}

// checkStepBudget 在每次调用 Step 前检查；耗尽时用旧 runner 的同一错误文案，
// 使宿主 chat.ErrMaxSteps 映射与既有终态语义不变。
func (r *Runner) checkStepBudget(step int) error {
	if step >= r.maxSteps() {
		return runpub.ErrMaxSteps
	}
	return nil
}

// waitContinue 在续写宽限期内等待；插话到达即提前续写，Stop/ctx 立即收口。
// 没有输入通道或 delay<=0 时不等待（不永久阻塞）。
func (a *stepAction) waitContinue(ctx *flow.ExecCtx) error {
	delay := a.runner.cfg.AutoContinueDelay
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Context.Done():
			return ctx.Context.Err()
		case <-timer.C:
			return nil
		case in := <-a.st.inputs:
			switch in.Kind {
			case agent.TurnInputMessage:
				a.st.consumeInsert(a.st.req, in)
				return nil
			case agent.TurnInputToolResult:
				if in.Result != nil && in.Result.CallID != "" {
					a.st.putHeld(*in.Result)
				}
			}
		}
	}
}

func routeInsertToTool(d *flow.Driver, mode InsertMode, st *turnState) {
	if mode == "" || mode == InsertSafePoint {
		return
	}
	_, _, childID, _ := st.activeSnapshot()
	if childID == "" {
		return
	}
	cmd := flow.ToolInterrupt
	switch mode {
	case InsertDetach:
		cmd = flow.ToolDetach
	case InsertCancel:
		cmd = flow.ToolCancel
	case InsertInterrupt:
		cmd = flow.ToolInterrupt
	default:
		return
	}
	_ = d.Deliver(childID, flow.ToolControlSignal(childID, cmd, "insert"))
}

func isToolFlowAck(w any) bool {
	switch v := w.(type) {
	case flow.ToolFlowAck, *flow.ToolFlowAck:
		return v != nil
	}
	return false
}

func toolFlowResultFromWake(w any) (flow.ToolFlowResult, bool) {
	switch v := w.(type) {
	case flow.ChildResult:
		if tr, ok := v.Output.(flow.ToolFlowResult); ok {
			return tr, true
		}
		if tr, ok := v.Output.(*flow.ToolFlowResult); ok && tr != nil {
			return *tr, true
		}
		if v.Error != "" {
			return flow.ToolFlowResult{Status: flow.ToolFlowError, Error: v.Error}, true
		}
	case flow.ToolFlowResult:
		return v, true
	case *flow.ToolFlowResult:
		if v != nil {
			return *v, true
		}
	}
	return flow.ToolFlowResult{}, false
}

func toolOutcomeFromValue(v any) (runpub.ToolOutcome, bool) {
	switch x := v.(type) {
	case runpub.ToolOutcome:
		return x, true
	case *runpub.ToolOutcome:
		if x != nil {
			return *x, true
		}
	case map[string]any:
		out := runpub.ToolOutcome{}
		out.Content, _ = x["content"].(string)
		out.IsError, _ = x["isError"].(bool)
		out.Denied, _ = x["denied"].(bool)
		if m, ok := x["meta"].(map[string]any); ok {
			out.Meta = m
		}
		return out, true
	}
	return runpub.ToolOutcome{}, false
}

// toolChildKey 是父等待边/子流程调用 key：step + 批内序号 + call ID，
// 保证同一 call ID 跨 step 复用时也不会命中旧子流程。
func toolChildKey(step, index int, callID string) string {
	return fmt.Sprintf("flowrun.tool.child:%d:%d:%s", step, index, callID)
}

func emitUpdate(fn func(agent.TurnUpdate), u agent.TurnUpdate) {
	if fn != nil {
		fn(u)
	}
}
