package run

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// ── 测试替身 ─────────────────────────────────────────────────────────

// scriptedStep 按调用序号返回脚本化回复；请求按调用顺序留存快照。
//
// 超出脚本长度时重复最后一条（用于 MaxSteps 这类“一直是工具调用”的场景），
// 便于断言 runner 到底调用了几次。
type scriptedStep struct {
	mu      sync.Mutex
	reqs    []StepRequest
	replies []StepReply
	errs    []error
}

func (s *scriptedStep) fn(ctx context.Context, req StepRequest) (StepReply, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, StepRequest{
		TurnID:   req.TurnID,
		Model:    req.Model,
		Messages: append([]agent.Message(nil), req.Messages...),
		Tools:    append([]string(nil), req.Tools...),
	})
	idx := len(s.reqs) - 1
	s.mu.Unlock()

	if idx >= len(s.replies) {
		idx = len(s.replies) - 1
	}
	if idx < len(s.errs) && s.errs[idx] != nil {
		return StepReply{}, s.errs[idx]
	}
	return s.replies[idx], nil
}

func (s *scriptedStep) requests() []StepRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]StepRequest(nil), s.reqs...)
}

func (s *scriptedStep) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// fakeTool 记录派发顺序与并发度；dispatch 可自定义返回。
type fakeTool struct {
	mu            sync.Mutex
	calls         []agent.ToolCall
	active        int
	maxConcurrent int
	dispatch      func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error)
}

func (f *fakeTool) Dispatch(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.active++
	if f.active > f.maxConcurrent {
		f.maxConcurrent = f.active
	}
	fn := f.dispatch
	f.mu.Unlock()

	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()

	if fn != nil {
		return fn(ctx, call)
	}
	return ToolOutcome{Content: "ok:" + call.Name}, nil
}

func (f *fakeTool) snapshot() ([]agent.ToolCall, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agent.ToolCall(nil), f.calls...), f.maxConcurrent
}

// ── 事件断言辅助 ─────────────────────────────────────────────────────

type stepEvent struct {
	index  int
	status agent.StepStatus
}

func stepsOf(updates []agent.TurnUpdate) []stepEvent {
	out := make([]stepEvent, 0, len(updates))
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateStep {
			out = append(out, stepEvent{index: u.Step.Index, status: u.Step.Status})
		}
	}
	return out
}

func toolsOf(updates []agent.TurnUpdate) []agent.ToolCallState {
	out := make([]agent.ToolCallState, 0, len(updates))
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateTool {
			out = append(out, u.Tool)
		}
	}
	return out
}

func requireSteps(t *testing.T, updates []agent.TurnUpdate, want ...stepEvent) {
	t.Helper()
	got := stepsOf(updates)
	if len(got) != len(want) {
		t.Fatalf("step events = %+v, want %+v (all updates: %+v)", got, want, updates)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("step event[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func requireTools(t *testing.T, updates []agent.TurnUpdate, want ...agent.ToolCallState) {
	t.Helper()
	got := toolsOf(updates)
	if len(got) != len(want) {
		t.Fatalf("tool events = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].CallID != want[i].CallID || got[i].Phase != want[i].Phase || got[i].Outcome != want[i].Outcome {
			t.Fatalf("tool event[%d] = %+v, want %+v", i, got[i], want[i])
		}
		if want[i].Wait.Kind != "" && got[i].Wait != want[i].Wait {
			t.Fatalf("tool event[%d].Wait = %+v, want %+v", i, got[i].Wait, want[i].Wait)
		}
		if want[i].Interruptible != got[i].Interruptible {
			t.Fatalf("tool event[%d].Interruptible = %v, want %v", i, got[i].Interruptible, want[i].Interruptible)
		}
		if want[i].CancelMode != "" && got[i].CancelMode != want[i].CancelMode {
			t.Fatalf("tool event[%d].CancelMode = %q, want %q", i, got[i].CancelMode, want[i].CancelMode)
		}
		if want[i].Name != "" && got[i].Name != want[i].Name {
			t.Fatalf("tool event[%d].Name = %q, want %q", i, got[i].Name, want[i].Name)
		}
	}
}

// requireMessages 断言本轮新增消息的 role/正文/回执绑定顺序。
type wantMessage struct {
	role       agent.Role
	text       string
	toolCallID string
}

func requireMessages(t *testing.T, got []agent.Message, want ...wantMessage) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("messages = %d %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i].Role != want[i].role || got[i].Text != want[i].text || got[i].ToolCallID != want[i].toolCallID {
			t.Fatalf("message[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// updateAwaiter 在指定 update 出现时关闭一次信号通道（带 once 保护）。
func updateAwaiter(match func(agent.TurnUpdate) bool) (func(agent.TurnUpdate), <-chan struct{}) {
	var once sync.Once
	done := make(chan struct{})
	return func(u agent.TurnUpdate) {
		if match(u) {
			once.Do(func() { close(done) })
		}
	}, done
}

func toolCall(id, name string) agent.ToolCall {
	return agent.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(`{"cmd":"ls"}`)}
}

// ── 用例 ─────────────────────────────────────────────────────────────

// TestToolLoopSync：一次同步工具调用 → 回填 → 下一步 final，Usage 累加。
func TestToolLoopSync(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{
			Text:      "thinking",
			ToolCalls: []agent.ToolCall{toolCall("c1", "shell")},
			Usage:     agent.Usage{InputTokens: 2, OutputTokens: 1, TotalTokens: 3},
		},
		{
			Text:  "final",
			Usage: agent.Usage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6},
		},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Content: "done:ls:" + call.ID}, nil
	}}

	onUpdate, updates := collectUpdates()
	msgs := []agent.Message{{Role: agent.RoleUser, Text: "hi"}}
	r := New(Config{Step: step.fn, Tools: tools})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t1",
		Messages: msgs,
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m1"}},
		Tools:    []string{"shell"},
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	if res.Err != "" {
		t.Errorf("TurnResult.Err = %q, want empty", res.Err)
	}

	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "thinking"},
		wantMessage{role: agent.RoleTool, text: "done:ls:c1", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	if len(res.Messages[0].ToolCalls) != 1 || res.Messages[0].ToolCalls[0].ID != "c1" {
		t.Fatalf("assistant tool calls = %+v, want c1", res.Messages[0].ToolCalls)
	}

	wantUsage := agent.Usage{InputTokens: 6, OutputTokens: 3, TotalTokens: 9}
	if res.Usage != wantUsage {
		t.Errorf("TurnResult.Usage = %+v, want %+v", res.Usage, wantUsage)
	}

	got := updates()
	requireSteps(t, got,
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
		stepEvent{1, agent.StepRunning}, stepEvent{1, agent.StepComplete},
	)
	requireTools(t, got,
		agent.ToolCallState{CallID: "c1", Name: "shell", Phase: agent.ToolRunning, CancelMode: agent.CancelCooperativeMode},
		agent.ToolCallState{CallID: "c1", Name: "shell", Phase: agent.ToolSettled, Outcome: agent.ToolDone, CancelMode: agent.CancelCooperativeMode},
	)

	// 第二次 step 必须看到 assistant + tool 回填；req.Messages 不被改写。
	reqs := step.requests()
	if len(reqs) != 2 {
		t.Fatalf("step calls = %d, want 2", len(reqs))
	}
	second := reqs[1]
	requireMessages(t, second.Messages,
		wantMessage{role: agent.RoleUser, text: "hi"},
		wantMessage{role: agent.RoleAssistant, text: "thinking"},
		wantMessage{role: agent.RoleTool, text: "done:ls:c1", toolCallID: "c1"},
	)
	if len(second.Tools) != 1 || second.Tools[0] != "shell" {
		t.Fatalf("second step tools = %+v, want [shell]", second.Tools)
	}
	if len(msgs) != 1 || msgs[0].Text != "hi" {
		t.Fatalf("req.Messages mutated: %+v", msgs)
	}
}

// TestToolLoopSyncCarriesResultMeta：同步工具回执的 Meta（_meta）写入 tool 消息，
// 并随下一步请求进入上下文（与 assistant/history 的 Meta 对齐）。
func TestToolLoopSyncCarriesResultMeta(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "call", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}},
		{Text: "final"},
	}}
	tools := &fakeTool{dispatch: func(context.Context, agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Content: "ok", Meta: map[string]any{"artifact": "a1"}}, nil
	}}
	r := New(Config{Step: step.fn, Tools: tools})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "tmeta",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
		Tools:    []string{"shell"},
	})
	if err != nil || res.Err != "" {
		t.Fatalf("RunTurn err=%v res.Err=%q", err, res.Err)
	}

	var toolMsg *agent.Message
	for i := range res.Messages {
		if res.Messages[i].Role == agent.RoleTool {
			toolMsg = &res.Messages[i]
		}
	}
	if toolMsg == nil || toolMsg.Meta["artifact"] != "a1" {
		t.Fatalf("tool 消息 Meta = %+v, want artifact=a1（messages=%+v）", toolMsg, res.Messages)
	}

	reqs := step.requests()
	if len(reqs) != 2 {
		t.Fatalf("step calls = %d, want 2", len(reqs))
	}
	found := false
	for _, m := range reqs[1].Messages {
		if m.Role == agent.RoleTool && m.Meta["artifact"] == "a1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("下一步上下文未透传 tool Meta：%+v", reqs[1].Messages)
	}
}

// TestToolLoopMultipleCallsOrdered：同一 step 的多个调用串行执行、按 call 顺序回填。
func TestToolLoopMultipleCallsOrdered(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{
			Text:      "two calls",
			ToolCalls: []agent.ToolCall{toolCall("c1", "shell"), toolCall("c2", "read")},
			Usage:     agent.Usage{TotalTokens: 2},
		},
		{Text: "final", Usage: agent.Usage{TotalTokens: 3}},
	}}
	// 第一个调用慢、第二个快：若实现并发，记录顺序会被打乱。
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		if call.ID == "c1" {
			time.Sleep(5 * time.Millisecond)
		}
		return ToolOutcome{Content: "out:" + call.ID}, nil
	}}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn, Tools: tools})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t2",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}

	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "two calls"},
		wantMessage{role: agent.RoleTool, text: "out:c1", toolCallID: "c1"},
		wantMessage{role: agent.RoleTool, text: "out:c2", toolCallID: "c2"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)

	calls, maxConcurrent := tools.snapshot()
	if len(calls) != 2 || calls[0].ID != "c1" || calls[1].ID != "c2" {
		t.Fatalf("dispatch order = %+v, want c1 then c2", calls)
	}
	if maxConcurrent != 1 {
		t.Fatalf("max concurrent dispatch = %d, want 1 (serial)", maxConcurrent)
	}

	requireTools(t, updates(),
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolDone},
		agent.ToolCallState{CallID: "c2", Phase: agent.ToolRunning},
		agent.ToolCallState{CallID: "c2", Phase: agent.ToolSettled, Outcome: agent.ToolDone},
	)
}

// TestToolLoopToolErrorContinues：工具失败只影响该回执，turn 继续下一步。
func TestToolLoopToolErrorContinues(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		dispatch func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error)
		want     string
	}{
		{
			name: "dispatch error",
			dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
				return ToolOutcome{}, errors.New("boom")
			},
			want: "boom",
		},
		{
			name: "is_error outcome",
			dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
				return ToolOutcome{Content: "bad result", IsError: true}, nil
			},
			want: "bad result",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			step := &scriptedStep{replies: []StepReply{
				{Text: "try", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}},
				{Text: "recovered"},
			}}
			tools := &fakeTool{dispatch: tc.dispatch}

			onUpdate, updates := collectUpdates()
			r := New(Config{Step: step.fn, Tools: tools})
			res, err := r.RunTurn(context.Background(), agent.TurnRequest{
				TurnID:   "t3",
				Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
				OnUpdate: onUpdate,
			})
			if err != nil {
				t.Fatalf("RunTurn err = %v, want nil (tool error is not turn failure)", err)
			}
			if res.Err != "" {
				t.Errorf("TurnResult.Err = %q, want empty", res.Err)
			}
			requireMessages(t, res.Messages,
				wantMessage{role: agent.RoleAssistant, text: "try"},
				wantMessage{role: agent.RoleTool, text: tc.want, toolCallID: "c1"},
				wantMessage{role: agent.RoleAssistant, text: "recovered"},
			)

			requireTools(t, updates(),
				agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning},
				agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolError},
			)
			if step.calls() != 2 {
				t.Fatalf("step calls = %d, want 2", step.calls())
			}
		})
	}
}

// TestToolLoopPendingResult：Pending 工具等待 TurnInputToolResult 后继续。
func TestToolLoopPendingResult(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "wait", ToolCalls: []agent.ToolCall{toolCall("c1", "task")}},
		{Text: "final"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Pending: true}, nil
	}}

	// 回执在进入 waiting 后投递：步骤 3 的步边界 drain 会消费“未等待时已到达”
	// 的 TurnInputToolResult（无对应调用即忽略），因此时序由上层保证。
	input := make(chan agent.TurnInput, 1)
	onUpdate, updates := collectUpdates()
	hook := onWaiting(onUpdate, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{
			CallID: "c1", Content: "async done",
		}}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t4",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)

	requireTools(t, updates(),
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning, CancelMode: agent.CancelCooperativeMode},
		agent.ToolCallState{
			CallID:        "c1",
			Phase:         agent.ToolWaiting,
			Wait:          agent.WaitSpec{Kind: agent.WaitResult, Ref: "c1"},
			Interruptible: true,
			CancelMode:    agent.CancelCooperativeMode,
		},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolDone},
	)
}

// TestToolLoopPendingStop：等待中收到 TurnInputStop → settled(cancelled) + ErrStopped，
// 且不再有后续 step。
func TestToolLoopPendingStop(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "wait", ToolCalls: []agent.ToolCall{toolCall("c1", "task")}},
		{Text: "must not run"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Pending: true}, nil
	}}

	// Stop 在进入 waiting 后投递（步边界 drain 会消费未等待时已到达的 Stop，
	// 若预置则第一步之前就收口，覆盖不到“等待中被停止”）。
	input := make(chan agent.TurnInput, 1)
	onUpdate, updates := collectUpdates()
	hook := onWaiting(onUpdate, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputStop, Reason: "user_stop"}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t5",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	})
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("RunTurn err = %v, want ErrStopped", err)
	}
	if res.Err != ErrStopped.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, ErrStopped.Error())
	}
	// 停止立即收口：本轮只保留已产生的 assistant 消息；tool 回执不在本轮补
	// （上层按 settled(cancelled) 对账，见 P3.1 步骤 3 的收口语义）。
	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
	)

	got := updates()
	requireTools(t, got,
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolWaiting, Wait: agent.WaitSpec{Kind: agent.WaitResult, Ref: "c1"}, Interruptible: true},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolCancelled},
	)
	settled := toolsOf(got)
	if settled[2].Reason != "user_stop" {
		t.Errorf("settled reason = %q, want user_stop", settled[2].Reason)
	}
	// 停止不伪造 complete：step0 只有 running + complete，且没有第二次 step。
	requireSteps(t, got,
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
	)
	if step.calls() != 1 {
		t.Fatalf("step calls = %d, want 1", step.calls())
	}
}

// TestToolLoopPendingContextCancel：等待中 ctx 取消 → 工具 settled(interrupted)、
// 返回 ctx.Err，runner goroutine 正常退出（无泄漏）。
func TestToolLoopPendingContextCancel(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "wait", ToolCalls: []agent.ToolCall{toolCall("c1", "task")}},
		{Text: "must not run"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Pending: true}, nil
	}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	input := make(chan agent.TurnInput) // 无缓冲且不投递：只有 ctx 能解锁

	onUpdate, snap := collectUpdates()
	onWaiting, waiting := updateAwaiter(func(u agent.TurnUpdate) bool {
		return u.Kind == agent.TurnUpdateTool && u.Tool.Phase == agent.ToolWaiting
	})
	updates := func(u agent.TurnUpdate) {
		onUpdate(u)
		onWaiting(u)
	}

	type outcome struct {
		res agent.TurnResult
		err error
	}
	done := make(chan outcome, 1)
	r := New(Config{Step: step.fn, Tools: tools})
	go func() {
		res, err := r.RunTurn(ctx, agent.TurnRequest{
			TurnID:   "t6",
			Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
			Input:    input,
			OnUpdate: updates,
		})
		done <- outcome{res: res, err: err}
	}()

	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not reach waiting phase")
	}
	cancel()

	var got outcome
	select {
	case got = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunTurn did not return after ctx cancel (goroutine leak?)")
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("RunTurn err = %v, want context.Canceled", got.err)
	}
	if got.res.Err != context.Canceled.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", got.res.Err, context.Canceled.Error())
	}
	requireSteps(t, snap(),
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
	)
	requireTools(t, snap(),
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolWaiting, Wait: agent.WaitSpec{Kind: agent.WaitResult, Ref: "c1"}, Interruptible: true},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolInterrupted},
	)
}

// TestToolLoopNoExecutor：Tools=nil 时合成 [no tool executor] 错误回执并继续。
func TestToolLoopNoExecutor(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "try", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}, Usage: agent.Usage{TotalTokens: 1}},
		{Text: "final", Usage: agent.Usage{TotalTokens: 2}},
	}}
	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t7",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "try"},
		wantMessage{role: agent.RoleTool, text: noToolExecutorContent, toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	if res.Usage.TotalTokens != 3 {
		t.Errorf("Usage.TotalTokens = %d, want 3", res.Usage.TotalTokens)
	}
	requireTools(t, updates(),
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolError},
	)
	if step.calls() != 2 {
		t.Fatalf("step calls = %d, want 2", step.calls())
	}
}

// TestToolLoopMaxSteps：每步都请求工具 → MaxSteps 收口，已产生消息保留。
func TestToolLoopMaxSteps(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "loop", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}},
	}}
	tools := &fakeTool{}
	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn, Tools: tools, MaxSteps: 2})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t8",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		OnUpdate: onUpdate,
	})
	if !errors.Is(err, ErrMaxSteps) {
		t.Fatalf("RunTurn err = %v, want ErrMaxSteps", err)
	}
	if res.Err != ErrMaxSteps.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, ErrMaxSteps.Error())
	}
	if step.calls() != 2 {
		t.Fatalf("step calls = %d, want 2", step.calls())
	}
	// 两轮的 assistant/tool 都保留（不因超限丢弃）。
	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "loop"},
		wantMessage{role: agent.RoleTool, text: "ok:shell", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "loop"},
		wantMessage{role: agent.RoleTool, text: "ok:shell", toolCallID: "c1"},
	)
	requireSteps(t, updates(),
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
		stepEvent{1, agent.StepRunning}, stepEvent{1, agent.StepComplete},
	)
}

// TestToolLoopNilInputForPending：Pending 但没有 Input 通道 → 立即 ErrNoInput，
// 不永久挂起，且工具以 interrupted 收口。
func TestToolLoopNilInputForPending(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "wait", ToolCalls: []agent.ToolCall{toolCall("c1", "task")}},
		{Text: "must not run"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Pending: true}, nil
	}}
	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn, Tools: tools})

	done := make(chan struct{})
	var (
		res agent.TurnResult
		err error
	)
	go func() {
		defer close(done)
		res, err = r.RunTurn(context.Background(), agent.TurnRequest{
			TurnID:   "t9",
			Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
			OnUpdate: onUpdate,
		})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunTurn hung with nil Input for pending tool")
	}
	if !errors.Is(err, ErrNoInput) {
		t.Fatalf("RunTurn err = %v, want ErrNoInput", err)
	}
	if res.Err != ErrNoInput.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, ErrNoInput.Error())
	}
	requireTools(t, updates(),
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolRunning},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolWaiting, Wait: agent.WaitSpec{Kind: agent.WaitResult, Ref: "c1"}, Interruptible: true},
		agent.ToolCallState{CallID: "c1", Phase: agent.ToolSettled, Outcome: agent.ToolInterrupted},
	)
	requireSteps(t, updates(),
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
	)
	if step.calls() != 1 {
		t.Fatalf("step calls = %d, want 1", step.calls())
	}
}
