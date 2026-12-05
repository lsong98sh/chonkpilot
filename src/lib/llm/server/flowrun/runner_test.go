package flowrun

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
)

func TestRunnerTextTurn(t *testing.T) {
	var gotReq runpub.StepRequest
	step := func(ctx context.Context, req runpub.StepRequest) (runpub.StepReply, error) {
		gotReq = req
		if req.OnDelta != nil {
			req.OnDelta(runpub.StepDelta{Text: "he"})
			req.OnDelta(runpub.StepDelta{Text: "llo"})
		}
		return runpub.StepReply{
			Text:     "hello",
			Usage:    agent.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5},
			UsageRaw: map[string]any{"provider": "fake"},
		}, nil
	}
	r := New(Config{Step: step})
	var updates []agent.TurnUpdate
	var deltas []agent.MessageDelta
	req := agent.TurnRequest{
		ChatID: "chat1", TurnID: "turn1",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
		Tools:    []string{"t1"},
		OnUpdate: func(u agent.TurnUpdate) { updates = append(updates, u) },
		OnDelta:  func(d agent.MessageDelta) { deltas = append(deltas, d) },
	}
	res, err := r.RunTurn(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Text != "hello" || res.Messages[0].Role != agent.RoleAssistant {
		t.Fatalf("messages = %#v", res.Messages)
	}
	if res.Usage.TotalTokens != 5 {
		t.Fatalf("usage = %#v", res.Usage)
	}
	if len(deltas) != 2 || deltas[0].Text != "he" || deltas[1].Text != "llo" {
		t.Fatalf("deltas = %#v", deltas)
	}
	if gotReq.TurnID != "turn1" || len(gotReq.Messages) != 1 || len(gotReq.Tools) != 1 {
		t.Fatalf("step request = %#v", gotReq)
	}
	if len(updates) != 2 || updates[0].Step.Status != agent.StepRunning || updates[1].Step.Status != agent.StepComplete {
		t.Fatalf("updates = %#v", updates)
	}
}

type fakeTools struct {
	calls []agent.ToolCall
}

func (f *fakeTools) Dispatch(ctx context.Context, call agent.ToolCall) (runpub.ToolOutcome, error) {
	f.calls = append(f.calls, call)
	return runpub.ToolOutcome{Content: "42"}, nil
}

func TestRunnerSyncToolLoop(t *testing.T) {
	call := agent.ToolCall{ID: "call_1", Name: "tool", Arguments: []byte(`{}`)}
	stepN := 0
	step := func(ctx context.Context, req runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		if stepN == 1 {
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		}
		return runpub.StepReply{Text: "final", Usage: agent.Usage{InputTokens: 1, OutputTokens: 2, TotalTokens: 3}}, nil
	}
	tools := &fakeTools{}
	r := New(Config{Step: step, Tools: tools})
	var updates []agent.TurnUpdate
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
		Tools:    []string{"tool"},
		OnUpdate: func(u agent.TurnUpdate) { updates = append(updates, u) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.calls) != 1 || tools.calls[0].ID != "call_1" {
		t.Fatalf("tool calls = %#v", tools.calls)
	}
	if len(res.Messages) != 3 {
		t.Fatalf("messages = %#v", res.Messages)
	}
	if res.Messages[0].Role != agent.RoleAssistant || len(res.Messages[0].ToolCalls) != 1 || res.Messages[1].Role != agent.RoleTool || res.Messages[1].Text != "42" || res.Messages[2].Text != "final" {
		t.Fatalf("messages = %#v", res.Messages)
	}
	var toolSettled int
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateTool && u.Tool.Phase == agent.ToolSettled {
			toolSettled++
		}
	}
	if toolSettled != 1 {
		t.Fatalf("tool settled updates = %d: %#v", toolSettled, updates)
	}
}

type pendingTools struct{}

func (pendingTools) Dispatch(context.Context, agent.ToolCall) (runpub.ToolOutcome, error) {
	return runpub.ToolOutcome{Pending: true}, nil
}

func TestRunnerAsyncToolWaitsForInput(t *testing.T) {
	call := agent.ToolCall{ID: "call_async", Name: "slow"}
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		if stepN == 1 {
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		}
		return runpub.StepReply{Text: "after-async"}, nil
	}
	input := make(chan agent.TurnInput, 4)
	input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{CallID: call.ID, Content: "late"}}
	r := New(Config{Step: step, Tools: pendingTools{}})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
		Input:    input,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 3 || res.Messages[1].Role != agent.RoleTool || res.Messages[1].Text != "late" || res.Messages[2].Text != "after-async" {
		t.Fatalf("messages = %#v", res.Messages)
	}
}

func TestRunnerAsyncInsertMessage(t *testing.T) {
	call := agent.ToolCall{ID: "call_insert", Name: "slow"}
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		switch stepN {
		case 1:
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		case 2:
			return runpub.StepReply{Text: "insert-answer"}, nil
		default:
			return runpub.StepReply{Text: "final"}, nil
		}
	}
	input := make(chan agent.TurnInput, 8)
	var updates []agent.TurnUpdate
	r := New(Config{Step: step, Tools: pendingTools{}})
	sent := false
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
		Input:    input,
		OnUpdate: func(u agent.TurnUpdate) {
			updates = append(updates, u)
			if u.Kind == agent.TurnUpdateTool && u.Tool.Phase == agent.ToolWaiting && !sent {
				sent = true
				input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "inbox-1", Message: agent.Message{ID: "m-1", Role: agent.RoleUser, Text: "insert"}}
				input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{CallID: call.ID, Content: "late"}}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 5 {
		t.Fatalf("messages = %#v", res.Messages)
	}
	if res.Messages[1].Role != agent.RoleUser || res.Messages[1].Text != "insert" || res.Messages[2].Text != "insert-answer" || res.Messages[3].Text != "late" || res.Messages[4].Text != "final" {
		t.Fatalf("messages = %#v", res.Messages)
	}
	acked := false
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateInbox && u.InboxID == "inbox-1" && u.InboxStatus == agent.InboxConsumed {
			acked = true
		}
	}
	if !acked {
		t.Fatalf("inbox not acked: %#v", updates)
	}
}

type pendingOnly struct{ calls int }

func (p *pendingOnly) Dispatch(context.Context, agent.ToolCall) (runpub.ToolOutcome, error) {
	p.calls++
	return runpub.ToolOutcome{Pending: true}, nil
}

func toolCallTurn(t *testing.T, mode InsertMode, cfg Config, cancel func(callID string), cancelResult, lateResult string, msgMode ...agent.InsertMode) []agent.Message {
	t.Helper()
	var perMessage agent.InsertMode
	if len(msgMode) > 0 {
		perMessage = msgMode[0]
	}
	call := agent.ToolCall{ID: "call_mode", Name: "slow"}
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		switch stepN {
		case 1:
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		case 2:
			return runpub.StepReply{Text: "insert-answer"}, nil
		default:
			return runpub.StepReply{Text: "final"}, nil
		}
	}
	input := make(chan agent.TurnInput, 8)
	cfg.Step = step
	cfg.InsertMode = mode
	if cancel != nil {
		cfg.CancelTool = func(_ context.Context, callID string) (bool, error) {
			cancel(callID)
			if cancelResult != "" {
				input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{CallID: callID, Content: cancelResult}}
			}
			return true, nil
		}
	}
	r := New(cfg)
	sent := false
	sentLate := false
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
		Input:    input,
		OnUpdate: func(u agent.TurnUpdate) {
			if u.Kind != agent.TurnUpdateTool {
				return
			}
			if u.Tool.Phase == agent.ToolWaiting && !sent {
				sent = true
				input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "inbox-mode", InsertMode: perMessage, Message: agent.Message{ID: "m-mode", Role: agent.RoleUser, Text: "insert", InsertMode: perMessage}}
			}
			if u.Tool.Phase == agent.ToolDetached && lateResult != "" && !sentLate {
				sentLate = true
				input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{CallID: u.Tool.CallID, Content: lateResult}}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.Messages
}

// TestRunnerInsertInterruptWaitsNormalResult：interrupt 模式下发终止信号后，
// 工具正常返回的回执先到，再处理插话帧。
func TestRunnerInsertInterruptWaitsNormalResult(t *testing.T) {
	var canceled int
	msgs := toolCallTurn(t, InsertInterrupt, Config{Tools: &pendingOnly{}}, func(string) { canceled++ }, "stopped-normal", "")
	if canceled != 1 {
		t.Fatalf("cancel calls = %d", canceled)
	}
	if len(msgs) != 5 {
		t.Fatalf("messages = %#v", msgs)
	}
	if msgs[1].Role != agent.RoleUser || msgs[1].Text != "insert" ||
		msgs[2].Text != "insert-answer" || msgs[3].Text != "stopped-normal" || msgs[4].Text != "final" {
		t.Fatalf("messages = %#v", msgs)
	}
}

// TestRunnerInsertCancelReturnsCancelled：cancel 模式不等待工具正常返回，
// 工具行以 cancelled 收口，然后处理插话。
func TestRunnerInsertCancelReturnsCancelled(t *testing.T) {
	var canceled int
	msgs := toolCallTurn(t, InsertCancel, Config{Tools: &pendingOnly{}}, func(string) { canceled++ }, "", "")
	if canceled != 1 {
		t.Fatalf("cancel calls = %d", canceled)
	}
	if len(msgs) != 5 {
		t.Fatalf("messages = %#v", msgs)
	}
	if msgs[1].Text != "insert" || msgs[2].Text != "insert-answer" || msgs[3].Text != `{"ok":false,"state":"cancelled"}` || msgs[4].Text != "final" {
		t.Fatalf("messages = %#v", msgs)
	}
}

// TestRunnerInsertDetach：detach 只回 ack；父流程立即处理插话帧，但继续等
// 同一工具子流程的结果，最终工具回执仍进入本轮。
func TestRunnerInsertDetach(t *testing.T) {
	detached := 0
	cfg := Config{
		Tools: &pendingOnly{},
		DetachTool: func(context.Context, string) (string, error) {
			detached++
			return "task-bg", nil
		},
	}
	msgs := toolCallTurn(t, InsertDetach, cfg, nil, "", "background-done")
	if detached != 1 {
		t.Fatalf("detach calls = %d", detached)
	}
	if len(msgs) != 5 {
		t.Fatalf("messages = %#v", msgs)
	}
	if msgs[1].Text != "insert" || msgs[2].Text != "insert-answer" || msgs[3].Text != "background-done" || msgs[4].Text != "final" {
		t.Fatalf("messages = %#v", msgs)
	}
}

// TestRunnerPerInsertModeOverridesConfig：逐条插话的 InsertMode 优先于 turn 配置。
func TestRunnerPerInsertModeOverridesConfig(t *testing.T) {
	var canceled int
	msgs := toolCallTurn(t, InsertSafePoint, Config{Tools: &pendingOnly{}}, func(string) { canceled++ }, "stopped-per-message", "", agent.InsertInterrupt)
	if canceled != 1 {
		t.Fatalf("cancel calls = %d", canceled)
	}
	if len(msgs) != 5 || msgs[3].Text != "stopped-per-message" {
		t.Fatalf("messages = %#v", msgs)
	}
}

// TestRunnerStepBudgetStopsRunawayLoop 覆盖：模型每步都请求工具时，单轮
// LLM step 预算截断循环并返回与旧 runner 一致的 ErrMaxSteps（Chat 据此映射）。
func TestRunnerStepBudgetStopsRunawayLoop(t *testing.T) {
	call := agent.ToolCall{ID: "loop", Name: "tool"}
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
	}
	tools := &fakeTools{}
	r := New(Config{Step: step, Tools: tools, MaxSteps: 2})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
	})
	if !errors.Is(err, runpub.ErrMaxSteps) {
		t.Fatalf("err = %v, want ErrMaxSteps", err)
	}
	if res.Err != runpub.ErrMaxSteps.Error() {
		t.Fatalf("res.Err = %q", res.Err)
	}
	if len(tools.calls) != 2 {
		t.Fatalf("tool calls = %d, want 2 (steps 0,1)", len(tools.calls))
	}
}

// TestRunnerToolMetaDrivesCancelAndInterruptibility 覆盖：工具声明必须进入
// tool 事件（ReadOnly → abort，WaitInterruptible=false → 不可插话），
// 否则 Chat 的插话/停止门禁会误判。
func TestRunnerToolMetaDrivesCancelAndInterruptibility(t *testing.T) {
	call := agent.ToolCall{ID: "call_ro", Name: "ro"}
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		if stepN == 1 {
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		}
		return runpub.StepReply{Text: "done"}, nil
	}
	cfg := Config{
		Step: step, Tools: &fakeTools{},
		ToolMeta: map[string]agent.ToolMeta{
			"ro": {ReadOnly: true, WaitInterruptible: false, Risk: agent.RiskLow},
		},
		CancelTool: func(context.Context, string) (bool, error) { return true, nil },
	}
	var updates []agent.TurnUpdate
	res, err := New(cfg).RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
		OnUpdate: func(u agent.TurnUpdate) { updates = append(updates, u) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 3 {
		t.Fatalf("messages = %#v", res.Messages)
	}
	var running, waiting bool
	for _, u := range updates {
		if u.Kind != agent.TurnUpdateTool || u.Tool.Name != "ro" {
			continue
		}
		if u.Tool.Phase == agent.ToolRunning {
			running = true
			if u.Tool.CancelMode != agent.CancelAbortMode {
				t.Fatalf("running cancel mode = %q, want abort", u.Tool.CancelMode)
			}
		}
		if u.Tool.Phase == agent.ToolWaiting {
			waiting = true
			if u.Tool.Interruptible {
				t.Fatalf("waiting interruptible = true, want false")
			}
		}
	}
	if !running || !waiting {
		t.Fatalf("missing running/waiting updates: %#v", updates)
	}
}

// TestRunnerContinuePolicyAndDelay 覆盖：FinishLength 的续写决策走注入策略，
// 且宽限期内插话提前续写（用户已介入，不再空等满宽限）。
func TestRunnerContinuePolicyAndDelay(t *testing.T) {
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		if stepN == 1 {
			return runpub.StepReply{Text: "cut", Finish: runpub.FinishLength}, nil
		}
		return runpub.StepReply{Text: "final"}, nil
	}
	input := make(chan agent.TurnInput, 4)
	go func() {
		time.Sleep(10 * time.Millisecond)
		input <- agent.TurnInput{Kind: agent.TurnInputMessage, Message: agent.Message{Role: agent.RoleUser, ID: "i1", Text: "插话"}}
	}()
	start := time.Now()
	r := New(Config{
		Step: step, AutoContinue: true, AutoContinueMax: 2,
		AutoContinueDelay: time.Second,
		Policies:          agent.Policies{Continue: continuePolicy{}},
	})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t", Input: input,
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("insert did not cut the continue delay: %v", elapsed)
	}
	if len(res.Messages) != 4 {
		t.Fatalf("messages = %#v", res.Messages)
	}
	if res.Messages[1].Kind != runpub.KindContinue || res.Messages[1].Text != "CTRL" {
		t.Fatalf("continue message = %#v", res.Messages[1])
	}
	if res.Messages[2].Text != "插话" {
		t.Fatalf("insert message = %#v", res.Messages[2])
	}
	if res.Messages[3].Text != "final" {
		t.Fatalf("final message = %#v", res.Messages[3])
	}
}

type continuePolicy struct{}

func (continuePolicy) Continue(agent.ContinueInput) agent.ContinueDecision {
	return agent.ContinueDecision{Continue: true, Text: "CTRL"}
}

// TestRunnerPendingToolWithoutInputFailsClosed 覆盖：没有 TurnRequest.Input 时，
// 异步工具不可能有回执来源，必须立即以 ErrNoInput 收口而不是永久 Park。
func TestRunnerPendingToolWithoutInputFailsClosed(t *testing.T) {
	call := agent.ToolCall{ID: "call_no_input", Name: "slow"}
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		if stepN == 1 {
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		}
		return runpub.StepReply{Text: "unreachable"}, nil
	}
	res, err := New(Config{Step: step, Tools: pendingTools{}}).RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
	})
	if !errors.Is(err, runpub.ErrNoInput) {
		t.Fatalf("err = %v, want ErrNoInput", err)
	}
	if res.Err != runpub.ErrNoInput.Error() {
		t.Fatalf("res.Err = %q", res.Err)
	}
}

// TestRunnerUnboundToolResultBindsFirstPendingCall 覆盖：宿主回执未带 call_id 时，
// 预到达的结果也必须绑定到随后派发的调用（旧 runner 的“补当前 call”语义）。
func TestRunnerUnboundToolResultBindsFirstPendingCall(t *testing.T) {
	call := agent.ToolCall{ID: "call_unbound", Name: "slow"}
	stepN := 0
	step := func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		stepN++
		if stepN == 1 {
			return runpub.StepReply{ToolCalls: []agent.ToolCall{call}}, nil
		}
		return runpub.StepReply{Text: "after"}, nil
	}
	input := make(chan agent.TurnInput, 4)
	input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{Content: "unbound"}}
	res, err := New(Config{Step: step, Tools: pendingTools{}}).RunTurn(context.Background(), agent.TurnRequest{
		ChatID: "c", TurnID: "t",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "go"}},
		Input:    input,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 3 || res.Messages[1].Role != agent.RoleTool || res.Messages[1].Text != "unbound" {
		t.Fatalf("messages = %#v", res.Messages)
	}
}
