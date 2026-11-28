package run

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// ── 插话（TurnInputMessage）用例的辅助 ───────────────────────────────

type runOutcome struct {
	res agent.TurnResult
	err error
}

// runTurnAsync 在独立 goroutine 内执行 RunTurn，便于带超时保护地等待。
func runTurnAsync(r *Runner, ctx context.Context, req agent.TurnRequest) <-chan runOutcome {
	done := make(chan runOutcome, 1)
	go func() {
		res, err := r.RunTurn(ctx, req)
		done <- runOutcome{res: res, err: err}
	}()
	return done
}

// awaitTurn 等待 RunTurn 返回；超过 2s 视为挂起/泄漏。
func awaitTurn(t *testing.T, done <-chan runOutcome) runOutcome {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("RunTurn did not return (hang or goroutine leak)")
		return runOutcome{}
	}
}

// inboxAcks 取出所有 inbox 更新（消费 ack）事件。
func inboxAcks(updates []agent.TurnUpdate) []agent.TurnUpdate {
	out := make([]agent.TurnUpdate, 0, len(updates))
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateInbox {
			out = append(out, u)
		}
	}
	return out
}

// requireInboxAck 断言 inbox ack 事件恰好为给定的 ID 序列，且状态均为 consumed。
func requireInboxAck(t *testing.T, updates []agent.TurnUpdate, wantIDs ...string) {
	t.Helper()
	acks := inboxAcks(updates)
	if len(acks) != len(wantIDs) {
		t.Fatalf("inbox acks = %+v, want %d (ids %+v)", acks, len(wantIDs), wantIDs)
	}
	for i := range wantIDs {
		if acks[i].InboxID != wantIDs[i] {
			t.Fatalf("inbox ack[%d].InboxID = %q, want %q", i, acks[i].InboxID, wantIDs[i])
		}
		if acks[i].InboxStatus != agent.InboxConsumed {
			t.Fatalf("inbox ack[%d].InboxStatus = %q, want %q", i, acks[i].InboxStatus, agent.InboxConsumed)
		}
	}
}

// insertMsg 构造一条插话消息（保留 Delivery/Strict/Request 用于断言不被清空）。
func insertMsg(id, text string) agent.Message {
	return agent.Message{
		ID:       id,
		Role:     agent.RoleUser,
		Text:     text,
		Delivery: agent.DeliveryInsertOnly,
		Strict:   true,
		Request: agent.ExecutionRequest{
			LLM: agent.Opt[agent.LLMRef]{Mode: agent.OptPinned, Value: agent.LLMRef{Model: "pinned"}},
		},
	}
}

// pendingStepTools 是“一步 pending 工具 + 一步 final”的常用脚本与执行器。
func pendingStepTools() (*scriptedStep, *fakeTool) {
	step := &scriptedStep{replies: []StepReply{
		{Text: "wait", ToolCalls: []agent.ToolCall{toolCall("c1", "task")}},
		{Text: "final"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Pending: true}, nil
	}}
	return step, tools
}

// onWaiting 返回一个 OnUpdate：首次出现指定 call 的 waiting 时执行 fn。
func onWaiting(collect func(agent.TurnUpdate), callID string, fn func()) func(agent.TurnUpdate) {
	var once sync.Once
	return func(u agent.TurnUpdate) {
		collect(u)
		if u.Kind == agent.TurnUpdateTool && u.Tool.CallID == callID && u.Tool.Phase == agent.ToolWaiting {
			once.Do(fn)
		}
	}
}

// onToolSettled 返回一个 OnUpdate：首次出现指定 call 的 settled 时执行 fn。
func onToolSettled(collect func(agent.TurnUpdate), callID string, fn func()) func(agent.TurnUpdate) {
	var once sync.Once
	return func(u agent.TurnUpdate) {
		collect(u)
		if u.Kind == agent.TurnUpdateTool && u.Tool.CallID == callID && u.Tool.Phase == agent.ToolSettled {
			once.Do(fn)
		}
	}
}

// ── 用例 ─────────────────────────────────────────────────────────────

// TestInsertDuringPending：等待工具回执时收到插话 → 先跑一次“插入帧”回答插话，再续等
// 工具回执 → 顺序为 assistant(tool_call) → user(插话) → assistant(插话回答) →
// tool(回执) → assistant(final)，且插话的 inbox consumed ack 恰好一次。
func TestInsertDuringPending(t *testing.T) {
	t.Parallel()

	step, tools := pendingStepTools()
	input := make(chan agent.TurnInput, 4)
	msg := insertMsg("m1", "note")

	collect, updates := collectUpdates()
	hook := onWaiting(collect, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "i1", Message: msg}
		input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{
			CallID: "c1", Content: "async done",
		}}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins1",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if got.err != nil {
		t.Fatalf("RunTurn err = %v, want nil", got.err)
	}

	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleUser, text: "note"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	// Delivery/Strict/Request 原样保留，不被消费路径清空。
	inserted := got.res.Messages[1]
	if inserted.Delivery != agent.DeliveryInsertOnly || !inserted.Strict || inserted.Request.LLM.Value.Model != "pinned" {
		t.Fatalf("insert message lost delivery/strict/request: %+v", inserted)
	}
	// 插话只发一次 consumed ack（工具回执/Stop 不发）。
	requireInboxAck(t, updates(), "i1")
	// StepRequest 顺序：主步 → 插入帧（立即答插话）→ 续轮（含回执）。
	reqs := step.requests()
	if len(reqs) != 3 {
		t.Fatalf("step calls = %d, want 3", len(reqs))
	}
	requireMessages(t, reqs[1].Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleUser, text: "note"},
	)
	requireMessages(t, reqs[2].Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleUser, text: "note"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
	)
}

// TestInsertFrameSeesPendingToolPlaceholder：配置 PendingPlaceholder 时，异步等待期插入
// 占位 tool 消息，插入帧请求为 assistant.tool_calls → tool(占位) → user（协议合法）；
// 回执到达后就地替换（上下文不重复），最终结果只含一条 tool 消息。
func TestInsertFrameSeesPendingToolPlaceholder(t *testing.T) {
	t.Parallel()

	step, tools := pendingStepTools()
	input := make(chan agent.TurnInput, 4)
	collect, updates := collectUpdates()
	hook := onWaiting(collect, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "i-ph", Message: insertMsg("m-ph", "note")}
		input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{
			CallID: "c1", Content: "async done",
		}}
	})

	const placeholder = "（工具执行中，结果稍后返回）"
	r := New(Config{Step: step.fn, Tools: tools, PendingPlaceholder: placeholder})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins-ph",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if got.err != nil {
		t.Fatalf("RunTurn err = %v, want nil", got.err)
	}
	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleUser, text: "note"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	reqs := step.requests()
	if len(reqs) != 3 {
		t.Fatalf("step calls = %d, want 3", len(reqs))
	}
	requireMessages(t, reqs[1].Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleTool, text: placeholder, toolCallID: "c1"},
		wantMessage{role: agent.RoleUser, text: "note"},
	)
	requireMessages(t, reqs[2].Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
		wantMessage{role: agent.RoleUser, text: "note"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	requireInboxAck(t, updates(), "i-ph")
}

// TestInsertBeforeNextStep：step1 完成 → step2 之前到达的插话在步边界被排空，
// 进入 step2 的上下文，顺序为 assistant/tool/user。
func TestInsertBeforeNextStep(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "call", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}},
		{Text: "final"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Content: "done"}, nil
	}}
	input := make(chan agent.TurnInput, 2)
	msg := insertMsg("m2", "note2")

	collect, updates := collectUpdates()
	hook := onToolSettled(collect, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "i2", Message: msg}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins2",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if got.err != nil {
		t.Fatalf("RunTurn err = %v, want nil", got.err)
	}

	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "call"},
		wantMessage{role: agent.RoleTool, text: "done", toolCallID: "c1"},
		wantMessage{role: agent.RoleUser, text: "note2"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	requireInboxAck(t, updates(), "i2")
	reqs := step.requests()
	if len(reqs) != 2 {
		t.Fatalf("step calls = %d, want 2", len(reqs))
	}
	requireMessages(t, reqs[1].Messages,
		wantMessage{role: agent.RoleAssistant, text: "call"},
		wantMessage{role: agent.RoleTool, text: "done", toolCallID: "c1"},
		wantMessage{role: agent.RoleUser, text: "note2"},
	)
}

// TestInsertEmptyIgnored：空白正文的插话不 append、不 ack，也不影响等待工具回执。
func TestInsertEmptyIgnored(t *testing.T) {
	t.Parallel()

	step, tools := pendingStepTools()
	input := make(chan agent.TurnInput, 4)

	collect, updates := collectUpdates()
	hook := onWaiting(collect, "c1", func() {
		input <- agent.TurnInput{
			Kind:    agent.TurnInputMessage,
			InboxID: "i9",
			Message: insertMsg("blank", "  \n\t "),
		}
		input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{
			CallID: "c1", Content: "async done",
		}}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins3",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if got.err != nil {
		t.Fatalf("RunTurn err = %v, want nil", got.err)
	}
	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	requireInboxAck(t, updates()) // 不 ack
}

// TestInsertDuplicateMessageID：同 ID 两次插话 → 只 append 一次，但两条都要 ack
// （Chat 只有收到 consumed 才会清掉 inserted，否则会退回 queued 重复开轮）。
func TestInsertDuplicateMessageID(t *testing.T) {
	t.Parallel()

	step, tools := pendingStepTools()
	input := make(chan agent.TurnInput, 8)

	collect, updates := collectUpdates()
	hook := onWaiting(collect, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "i1", Message: insertMsg("dup", "note")}
		input <- agent.TurnInput{Kind: agent.TurnInputMessage, InboxID: "i2", Message: insertMsg("dup", "note")}
		input <- agent.TurnInput{Kind: agent.TurnInputToolResult, Result: &agent.ToolResult{
			CallID: "c1", Content: "async done",
		}}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins4",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if got.err != nil {
		t.Fatalf("RunTurn err = %v, want nil", got.err)
	}
	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "wait"},
		wantMessage{role: agent.RoleUser, text: "note"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
		wantMessage{role: agent.RoleTool, text: "async done", toolCallID: "c1"},
		wantMessage{role: agent.RoleAssistant, text: "final"},
	)
	requireInboxAck(t, updates(), "i1", "i2")
}

// TestStopAtStepBoundary：step1 完成、step2 之前收到 TurnInputStop → ErrStopped，
// 不再调用 step2，已产生消息保留，且没有伪造的 step2 事件。
func TestStopAtStepBoundary(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "call", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}},
		{Text: "must not run"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Content: "done"}, nil
	}}
	input := make(chan agent.TurnInput, 2)

	collect, updates := collectUpdates()
	hook := onToolSettled(collect, "c1", func() {
		input <- agent.TurnInput{Kind: agent.TurnInputStop, Reason: "user_stop"}
	})

	r := New(Config{Step: step.fn, Tools: tools})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins5",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if !errors.Is(got.err, ErrStopped) {
		t.Fatalf("RunTurn err = %v, want ErrStopped", got.err)
	}
	if got.res.Err != ErrStopped.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", got.res.Err, ErrStopped.Error())
	}
	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "call"},
		wantMessage{role: agent.RoleTool, text: "done", toolCallID: "c1"},
	)
	if step.calls() != 1 {
		t.Fatalf("step calls = %d, want 1 (stop at boundary)", step.calls())
	}
	requireSteps(t, updates(),
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
	)
	requireInboxAck(t, updates()) // Stop 不发 inbox ack
}

// TestInputChannelClosedAtBoundary：步边界发现输入通道已关闭（无 pending 等待者）
// → ErrStopped 立即返回，不挂起；已产生消息保留。
func TestInputChannelClosedAtBoundary(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "call", ToolCalls: []agent.ToolCall{toolCall("c1", "shell")}},
		{Text: "must not run"},
	}}
	tools := &fakeTool{dispatch: func(ctx context.Context, call agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Content: "done"}, nil
	}}
	input := make(chan agent.TurnInput, 1)

	collect, updates := collectUpdates()
	hook := onToolSettled(collect, "c1", func() {
		close(input)
	})

	r := New(Config{Step: step.fn, Tools: tools})
	got := awaitTurn(t, runTurnAsync(r, context.Background(), agent.TurnRequest{
		TurnID:   "ins6",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		Input:    input,
		OnUpdate: hook,
	}))
	if !errors.Is(got.err, ErrStopped) {
		t.Fatalf("RunTurn err = %v, want ErrStopped", got.err)
	}
	if got.res.Err != ErrStopped.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", got.res.Err, ErrStopped.Error())
	}
	requireMessages(t, got.res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "call"},
		wantMessage{role: agent.RoleTool, text: "done", toolCallID: "c1"},
	)
	if step.calls() != 1 {
		t.Fatalf("step calls = %d, want 1", step.calls())
	}
	requireSteps(t, updates(),
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
	)
	requireInboxAck(t, updates())
}
