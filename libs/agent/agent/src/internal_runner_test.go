// Package agent_test 覆盖 P3.1 步骤 5 的公开接线：Config.RunnerFactory + 可选
// 内部 runner（runpub.NewInternalRunner）。放在外部测试包是因为 runpub → internal/run
// → agent，若本文件属于 package agent 再 import runpub 会形成测试导入环。
package agent_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
)

// ── 测试替身 ─────────────────────────────────────────────────────────

// scriptedStep 按调用序号返回脚本化回复，并记录每次 StepRequest。
type scriptedStep struct {
	mu       sync.Mutex
	calls    int
	replies  []runpub.StepReply
	requests []runpub.StepRequest
}

func (s *scriptedStep) fn(ctx context.Context, req runpub.StepRequest) (runpub.StepReply, error) {
	s.mu.Lock()
	idx := s.calls
	s.calls++
	s.requests = append(s.requests, runpub.StepRequest{
		TurnID:   req.TurnID,
		Model:    req.Model,
		Messages: append([]agent.Message(nil), req.Messages...),
		Tools:    append([]string(nil), req.Tools...),
	})
	s.mu.Unlock()

	if len(s.replies) == 0 {
		return runpub.StepReply{}, nil
	}
	if idx >= len(s.replies) {
		idx = len(s.replies) - 1
	}
	return s.replies[idx], nil
}

func (s *scriptedStep) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *scriptedStep) requestList() []runpub.StepRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]runpub.StepRequest(nil), s.requests...)
}

// dispatchScript 记录工具派发并按序号返回结果；queued 用于把调用 ID 交给测试。
type dispatchScript struct {
	mu       sync.Mutex
	calls    []agent.ToolCall
	outcomes []runpub.ToolOutcome
	queued   chan agent.ToolCall
}

func (d *dispatchScript) Dispatch(ctx context.Context, call agent.ToolCall) (runpub.ToolOutcome, error) {
	d.mu.Lock()
	idx := len(d.calls)
	d.calls = append(d.calls, call)
	var out runpub.ToolOutcome
	if len(d.outcomes) > 0 {
		if idx < len(d.outcomes) {
			out = d.outcomes[idx]
		} else {
			out = d.outcomes[len(d.outcomes)-1]
		}
	}
	q := d.queued
	d.mu.Unlock()
	if q != nil {
		q <- call
	}
	return out, nil
}

func (d *dispatchScript) dispatched() []agent.ToolCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]agent.ToolCall(nil), d.calls...)
}

// ── 等待辅助（上限 2s） ──────────────────────────────────────────────

func waitCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func waitIdleTurn(t *testing.T, c *agent.Chat, wantTurns int) agent.Snapshot {
	t.Helper()
	waitCond(t, "turn complete + idle", func() bool {
		s := c.Snapshot()
		return len(s.Turns) == wantTurns && s.Idle && s.Chat.Status == agent.ChatIdle
	})
	return c.Snapshot()
}

func waitToolPhase(t *testing.T, c *agent.Chat, phase agent.ToolPhase) {
	t.Helper()
	waitCond(t, "tool phase "+string(phase), func() bool {
		for _, turn := range c.Snapshot().Turns {
			for _, tc := range turn.Inflight {
				if tc.Phase == phase {
					return true
				}
			}
		}
		return false
	})
}

// sendInsertWhenAllowed 反复尝试 StrictInsert 直到 Chat 允许（轮可抢占），
// 上限 2s；非 not_insertable 的拒绝直接失败。
func sendInsertWhenAllowed(t *testing.T, c *agent.Chat, msg agent.Message) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		r, err := c.Send(msg)
		if err != nil {
			t.Fatalf("insert send: %v", err)
		}
		if r.Accepted {
			return
		}
		if r.Code != agent.CodeNotInsertable {
			t.Fatalf("insert rejected: %+v", r)
		}
		if time.Now().After(deadline) {
			t.Fatalf("strict insert never became allowed: %+v", r)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// textIndex 返回历史中第一条匹配正文的消息下标（找不到 -1）。
func textIndex(msgs []agent.Message, text string) int {
	for i := range msgs {
		if msgs[i].Text == text {
			return i
		}
	}
	return -1
}

// ── 用例 ─────────────────────────────────────────────────────────────

func TestRunnerFactoryEndToEndToolLoop(t *testing.T) {
	step := &scriptedStep{replies: []runpub.StepReply{
		{ToolCalls: []agent.ToolCall{{ID: "call_1", Name: "echo"}}},
		{Text: "final answer", Usage: agent.Usage{TotalTokens: 7}},
	}}
	tools := &dispatchScript{outcomes: []runpub.ToolOutcome{{Content: `{"ok":true}`}}}

	var (
		mu     sync.Mutex
		events []agent.Event
		reqs   []agent.TurnRequest
	)
	a, err := agent.Init(agent.Config{
		RunnerFactory: func(req agent.TurnRequest) agent.TurnRunner {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			return runpub.NewInternalRunner(runpub.InternalRunnerConfig{
				Step: step.fn, Tools: tools, MaxSteps: 4,
			})
		},
	}, func(ev agent.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if r, err := c.Send(agent.Text("run the tool")); err != nil || !r.Accepted {
		t.Fatalf("send: %+v %v", r, err)
	}

	snap := waitIdleTurn(t, c, 1)
	turn := snap.Turns[0]
	if turn.Status != agent.TurnComplete {
		t.Fatalf("turn status = %s, want complete (%+v)", turn.Status, turn)
	}

	wantRoles := []agent.Role{agent.RoleUser, agent.RoleAssistant, agent.RoleTool, agent.RoleAssistant}
	if len(snap.Messages) != len(wantRoles) {
		t.Fatalf("messages = %d (%+v), want %d", len(snap.Messages), snap.Messages, len(wantRoles))
	}
	for i, role := range wantRoles {
		if snap.Messages[i].Role != role {
			t.Fatalf("messages[%d].Role = %s, want %s", i, snap.Messages[i].Role, role)
		}
	}
	if got := snap.Messages[1].ToolCalls; len(got) != 1 || got[0].ID != "call_1" {
		t.Fatalf("assistant tool calls = %+v", got)
	}
	if snap.Messages[2].ToolCallID != "call_1" || snap.Messages[2].Text != `{"ok":true}` {
		t.Fatalf("tool receipt = %+v", snap.Messages[2])
	}
	if snap.Messages[3].Text != "final answer" {
		t.Fatalf("final assistant = %+v", snap.Messages[3])
	}
	// Task/Inbox 正常：无任务投影、无残留 inbox。
	if len(snap.Tasks) != 0 || len(snap.Inbox) != 0 || snap.Chat.Inbox != 0 {
		t.Fatalf("tasks/inbox = %+v / %+v / %d", snap.Tasks, snap.Inbox, snap.Chat.Inbox)
	}

	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatalf("FlushEvents: %v", err)
	}
	mu.Lock()
	seen := make(map[agent.EventType]bool, len(events))
	for _, ev := range events {
		seen[ev.Type] = true
	}
	nReqs := len(reqs)
	firstReq := agent.TurnRequest{}
	if nReqs > 0 {
		firstReq = reqs[0]
	}
	mu.Unlock()
	for _, want := range []agent.EventType{
		agent.EventStepStarted, agent.EventStepCompleted,
		agent.EventToolStarted, agent.EventToolEnded,
	} {
		if !seen[want] {
			t.Fatalf("missing event %s", want)
		}
	}
	if nReqs != 1 {
		t.Fatalf("factory calls = %d, want 1", nReqs)
	}
	if firstReq.TurnID != turn.TurnID || len(firstReq.Messages) != 1 || firstReq.Messages[0].Text != "run the tool" {
		t.Fatalf("factory request = %+v", firstReq)
	}
	if firstReq.Actor.Agent != "default" {
		t.Fatalf("factory request actor = %+v", firstReq.Actor)
	}

	// 第二步必须看到工具回执进入上下文。
	steps := step.requestList()
	if len(steps) != 2 {
		t.Fatalf("step calls = %d, want 2", len(steps))
	}
	last := steps[1].Messages
	if len(last) < 2 || last[len(last)-1].Role != agent.RoleTool || last[len(last)-1].ToolCallID != "call_1" {
		t.Fatalf("second step messages = %+v", last)
	}
}

func TestRunnerFactoryPendingSubmit(t *testing.T) {
	step := &scriptedStep{replies: []runpub.StepReply{
		{ToolCalls: []agent.ToolCall{{ID: "call_pending", Name: "slow"}}},
		{Text: "done after pending"},
	}}
	pending := make(chan agent.ToolCall, 4)
	tools := &dispatchScript{outcomes: []runpub.ToolOutcome{{Pending: true}}, queued: pending}

	a, err := agent.Init(agent.Config{
		RunnerFactory: func(req agent.TurnRequest) agent.TurnRunner {
			return runpub.NewInternalRunner(runpub.InternalRunnerConfig{
				Step: step.fn, Tools: tools, MaxSteps: 4,
			})
		},
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if r, err := c.Send(agent.Text("start")); err != nil || !r.Accepted {
		t.Fatalf("send: %+v %v", r, err)
	}

	var call agent.ToolCall
	select {
	case call = <-pending:
	case <-time.After(2 * time.Second):
		t.Fatal("tool was never dispatched (hang)")
	}
	waitToolPhase(t, c, agent.ToolWaiting)

	snap := c.Snapshot()
	turnID := snap.Turns[0].TurnID
	r, err := c.SubmitToolResult(turnID, call.ID, "pending-result", false)
	if err != nil || !r.Accepted {
		t.Fatalf("submit tool result: %+v %v", r, err)
	}

	snap = waitIdleTurn(t, c, 1)
	if snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn status = %s, want complete (%+v)", snap.Turns[0].Status, snap.Turns[0])
	}
	if idx := textIndex(snap.Messages, "pending-result"); idx < 0 {
		t.Fatalf("tool receipt missing from history: %+v", snap.Messages)
	} else if snap.Messages[idx].Role != agent.RoleTool || snap.Messages[idx].ToolCallID != "call_pending" {
		t.Fatalf("history[%d] = %+v", idx, snap.Messages[idx])
	}
	if idx := textIndex(snap.Messages, "done after pending"); idx < 0 {
		t.Fatalf("final assistant missing: %+v", snap.Messages)
	}
	if snap.Chat.Inbox != 0 || len(snap.Inbox) != 0 {
		t.Fatalf("inbox residue: chat=%d items=%+v", snap.Chat.Inbox, snap.Inbox)
	}
}

func TestRunnerFactoryInsertDuringPending(t *testing.T) {
	step := &scriptedStep{replies: []runpub.StepReply{
		{ToolCalls: []agent.ToolCall{{ID: "call_insert", Name: "slow"}}},
		{Text: "after insert"},
	}}
	pending := make(chan agent.ToolCall, 4)
	tools := &dispatchScript{outcomes: []runpub.ToolOutcome{{Pending: true}}, queued: pending}

	a, err := agent.Init(agent.Config{
		RunnerFactory: func(req agent.TurnRequest) agent.TurnRunner {
			return runpub.NewInternalRunner(runpub.InternalRunnerConfig{
				Step: step.fn, Tools: tools, MaxSteps: 4,
			})
		},
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if r, err := c.Send(agent.Text("go")); err != nil || !r.Accepted {
		t.Fatalf("send: %+v %v", r, err)
	}

	var call agent.ToolCall
	select {
	case call = <-pending:
	case <-time.After(2 * time.Second):
		t.Fatal("tool was never dispatched (hang)")
	}
	waitToolPhase(t, c, agent.ToolWaiting)

	// 等待中的工具是 cooperative+interruptible，StrictInsert 必须被接受。
	sendInsertWhenAllowed(t, c, agent.Text("note", agent.Insert(), agent.StrictInsert()))

	turnID := c.Snapshot().Turns[0].TurnID
	r, err := c.SubmitToolResult(turnID, call.ID, "pending-result", false)
	if err != nil || !r.Accepted {
		t.Fatalf("submit tool result: %+v %v", r, err)
	}

	snap := waitIdleTurn(t, c, 1)
	if snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn status = %s, want complete (%+v)", snap.Turns[0].Status, snap.Turns[0])
	}
	// inbox 不残留：ack 后条目被 Chat 移除（未 ack 的 inserted 会在轮末退回 queued）。
	if len(snap.Inbox) != 0 || snap.Chat.Inbox != 0 {
		t.Fatalf("inbox residue: chat=%d items=%+v", snap.Chat.Inbox, snap.Inbox)
	}
	// 顺序：assistant(tool_call) → user note → assistant(插入帧回答) → tool 回执 → assistant。
	iNote := textIndex(snap.Messages, "note")
	iTool := textIndex(snap.Messages, "pending-result")
	iAnswer := textIndex(snap.Messages, "after insert")
	iFinal := -1
	for i := len(snap.Messages) - 1; i >= 0; i-- {
		if snap.Messages[i].Text == "after insert" {
			iFinal = i
			break
		}
	}
	if iNote < 0 || iTool < 0 || iAnswer < 0 || iFinal < 0 {
		t.Fatalf("missing messages (note=%d tool=%d answer=%d final=%d): %+v", iNote, iTool, iAnswer, iFinal, snap.Messages)
	}
	if !(iNote < iAnswer && iAnswer < iTool && iTool < iFinal) {
		t.Fatalf("message order wrong (note=%d answer=%d tool=%d final=%d)", iNote, iAnswer, iTool, iFinal)
	}
	if len(snap.Messages) < 5 || snap.Messages[1].Role != agent.RoleAssistant || len(snap.Messages[1].ToolCalls) != 1 {
		t.Fatalf("expected assistant tool_call at index 1: %+v", snap.Messages)
	}
	if snap.Messages[iNote].Role != agent.RoleUser {
		t.Fatalf("note role = %s, want user", snap.Messages[iNote].Role)
	}
}

func TestRunnerFactoryNilFallsBack(t *testing.T) {
	fallback := agent.NewRecordingRunner(agent.TurnResult{
		Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "from fallback runner"}},
	})
	factoryCalls := atomic.Int32{}
	a, err := agent.Init(agent.Config{
		Runner: fallback,
		RunnerFactory: func(req agent.TurnRequest) agent.TurnRunner {
			factoryCalls.Add(1)
			return nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if r, err := c.Send(agent.Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send: %+v %v", r, err)
	}

	snap := waitIdleTurn(t, c, 1)
	if snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn status = %s, want complete", snap.Turns[0].Status)
	}
	if calls := fallback.Calls(); len(calls) != 1 || calls[0].TurnID != snap.Turns[0].TurnID {
		t.Fatalf("fallback runner calls = %+v", calls)
	}
	if idx := textIndex(snap.Messages, "from fallback runner"); idx < 0 {
		t.Fatalf("fallback reply missing: %+v", snap.Messages)
	}
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("factory calls = %d, want 1", got)
	}
}

func TestRunnerFactoryNotUsedByDefault(t *testing.T) {
	// RunnerFactory 为 nil：旧行为完全不变（宿主注入的 Runner 直接执行）。
	runner := agent.NewRecordingRunner(agent.TurnResult{
		Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "legacy"}},
	})
	a, err := agent.Init(agent.Config{Runner: runner}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if r, err := c.Send(agent.Text("legacy path")); err != nil || !r.Accepted {
		t.Fatalf("send: %+v %v", r, err)
	}
	snap := waitIdleTurn(t, c, 1)
	if snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn status = %s, want complete", snap.Turns[0].Status)
	}
	if calls := runner.Calls(); len(calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(calls))
	}
	if idx := textIndex(snap.Messages, "legacy"); idx < 0 || snap.Messages[idx].Role != agent.RoleAssistant {
		t.Fatalf("legacy reply missing: %+v", snap.Messages)
	}
}

func TestRunnerFactoryPerTurnRequest(t *testing.T) {
	step := &scriptedStep{replies: []runpub.StepReply{{Text: "reply one"}, {Text: "reply two"}}}

	var (
		mu      sync.Mutex
		reqs    []agent.TurnRequest
		runners []agent.TurnRunner
	)
	a, err := agent.Init(agent.Config{
		RunnerFactory: func(req agent.TurnRequest) agent.TurnRunner {
			r := runpub.NewInternalRunner(runpub.InternalRunnerConfig{Step: step.fn})
			mu.Lock()
			reqs = append(reqs, req)
			runners = append(runners, r)
			mu.Unlock()
			return r
		},
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if r, err := c.Send(agent.Text("one")); err != nil || !r.Accepted {
		t.Fatalf("send one: %+v %v", r, err)
	}
	waitIdleTurn(t, c, 1)
	if r, err := c.Send(agent.Text("two")); err != nil || !r.Accepted {
		t.Fatalf("send two: %+v %v", r, err)
	}
	snap := waitIdleTurn(t, c, 2)

	mu.Lock()
	gotReqs := append([]agent.TurnRequest(nil), reqs...)
	gotRunners := append([]agent.TurnRunner(nil), runners...)
	mu.Unlock()

	if len(gotReqs) != 2 || len(gotRunners) != 2 {
		t.Fatalf("factory calls = %d runners, want 2", len(gotReqs))
	}
	if gotRunners[0] == gotRunners[1] {
		t.Fatal("factory returned the same runner instance for two turns")
	}
	for i := 0; i < 2; i++ {
		if gotReqs[i].TurnID == "" || gotReqs[i].TurnID != snap.Turns[i].TurnID {
			t.Fatalf("req[%d].TurnID = %q, want %q", i, gotReqs[i].TurnID, snap.Turns[i].TurnID)
		}
		if gotReqs[i].Actor.Agent != "default" {
			t.Fatalf("req[%d].Actor = %+v", i, gotReqs[i].Actor)
		}
	}
	if len(gotReqs[0].Messages) != 1 || gotReqs[0].Messages[0].Text != "one" {
		t.Fatalf("first request messages = %+v", gotReqs[0].Messages)
	}
	if textIndex(gotReqs[1].Messages, "one") < 0 || textIndex(gotReqs[1].Messages, "two") < 0 {
		t.Fatalf("second request must carry history: %+v", gotReqs[1].Messages)
	}
	if idx := textIndex(snap.Messages, "reply two"); idx < 0 {
		t.Fatalf("second reply missing: %+v", snap.Messages)
	}
}

// TestRunpubFactoryBuildsPerTurn 覆盖 runpub.Factory：build 每轮调用一次、按 TurnRequest
// 选择 Step/Tools，且 factory 产生的实例不跨轮共享；nil build 暴露漏接线（缺 Step 立即错）。
func TestRunpubFactoryBuildsPerTurn(t *testing.T) {
	var (
		mu     sync.Mutex
		builds []agent.TurnRequest
	)
	a, err := agent.Init(agent.Config{
		RunnerFactory: runpub.Factory(func(req agent.TurnRequest) runpub.InternalRunnerConfig {
			mu.Lock()
			builds = append(builds, req)
			mu.Unlock()
			text := "no-user"
			for i := len(req.Messages) - 1; i >= 0; i-- {
				if req.Messages[i].Role == agent.RoleUser {
					text = req.Messages[i].Text
					break
				}
			}
			step := &scriptedStep{replies: []runpub.StepReply{{Text: "reply " + text}}}
			return runpub.InternalRunnerConfig{Step: step.fn, MaxSteps: 2}
		}),
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	for i, input := range []string{"one", "two"} {
		if r, err := c.Send(agent.Text(input)); err != nil || !r.Accepted {
			t.Fatalf("send %s: %+v %v", input, r, err)
		}
		waitIdleTurn(t, c, i+1)
	}
	snap := c.Snapshot()
	mu.Lock()
	got := append([]agent.TurnRequest(nil), builds...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("build calls = %d, want 2", len(got))
	}
	if got[0].TurnID == "" || got[0].TurnID == got[1].TurnID {
		t.Fatalf("per-turn request IDs = %q, %q", got[0].TurnID, got[1].TurnID)
	}
	if textIndex(snap.Messages, "reply one") < 0 || textIndex(snap.Messages, "reply two") < 0 {
		t.Fatalf("replies missing: %+v", snap.Messages)
	}

	// nil build = 零配置：不 panic，但在首次执行时明确报缺 Step。
	r := runpub.Factory(nil)(agent.TurnRequest{TurnID: "t-nil"})
	if r == nil {
		t.Fatal("Factory(nil) returned nil runner")
	}
	if _, err := r.RunTurn(context.Background(), agent.TurnRequest{TurnID: "t-nil"}); err == nil {
		t.Fatal("nil-build runner must fail without Step")
	}
}

// TestInternalRunnerForwardsDeltas 验证 internal/run 把 StepRequest.OnDelta 转成
// Chat 的瞬态 delta（TurnID/Step 由 runner 补齐，Chat 再补 ChatID）。
func TestInternalRunnerForwardsDeltas(t *testing.T) {
	step := runpub.StepFunc(func(_ context.Context, req runpub.StepRequest) (runpub.StepReply, error) {
		if req.OnDelta == nil {
			t.Error("StepRequest.OnDelta is nil")
			return runpub.StepReply{Text: "no-delta"}, nil
		}
		req.OnDelta(runpub.StepDelta{Text: "a"})
		req.OnDelta(runpub.StepDelta{Reasoning: "r"})
		return runpub.StepReply{Text: "a"}, nil
	})
	a, err := agent.Init(agent.Config{
		RunnerFactory: runpub.Factory(func(agent.TurnRequest) runpub.InternalRunnerConfig {
			return runpub.InternalRunnerConfig{Step: step, MaxSteps: 2}
		}),
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	sub := c.SubscribeDeltas(8)
	defer sub.Close()
	if _, err := c.Send(agent.Text("go")); err != nil {
		t.Fatal(err)
	}
	waitIdleTurn(t, c, 1)

	var got []agent.MessageDelta
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
loop:
	for {
		select {
		case d, ok := <-sub.C:
			if !ok {
				break loop
			}
			got = append(got, d)
		case <-timer.C:
			break loop
		}
	}
	turnID := c.Snapshot().Turns[0].TurnID
	if len(got) != 2 {
		t.Fatalf("deltas = %+v", got)
	}
	if got[0].Text != "a" || got[0].TurnID != turnID || got[0].Step != 0 || got[0].ChatID != c.ID() {
		t.Fatalf("delta[0] = %+v", got[0])
	}
	if got[1].Reasoning != "r" || got[1].TurnID != turnID {
		t.Fatalf("delta[1] = %+v", got[1])
	}
}

// TestInternalRunnerIncompleteTurnStatus 覆盖 finish=length 且无续写额度：
// Chat 终态是 TurnIncomplete（turn_completed{status:incomplete}），不是 TurnError。
func TestInternalRunnerIncompleteTurnStatus(t *testing.T) {
	step := runpub.StepFunc(func(context.Context, runpub.StepRequest) (runpub.StepReply, error) {
		return runpub.StepReply{Text: "partial", Finish: runpub.FinishLength}, nil
	})
	var (
		mu     sync.Mutex
		events []agent.Event
	)
	a, err := agent.Init(agent.Config{
		RunnerFactory: runpub.Factory(func(agent.TurnRequest) runpub.InternalRunnerConfig {
			return runpub.InternalRunnerConfig{Step: step, MaxSteps: 4} // AutoContinue 关闭
		}),
	}, func(ev agent.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{Storage: agent.StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(agent.Text("long output")); err != nil {
		t.Fatal(err)
	}
	snap := waitIdleTurn(t, c, 1)
	if got := snap.Turns[0].Status; got != agent.TurnIncomplete {
		t.Fatalf("turn status = %s, want incomplete (%+v)", got, snap.Turns[0])
	}
	if snap.Turns[0].Error != runpub.ErrIncomplete.Error() {
		t.Fatalf("turn error = %q", snap.Turns[0].Error)
	}
	if idx := textIndex(snap.Messages, "partial"); idx < 0 {
		t.Fatalf("partial assistant lost: %+v", snap.Messages)
	}

	mu.Lock()
	gotEvents := append([]agent.Event(nil), events...)
	mu.Unlock()
	var completed, failed int
	for _, ev := range gotEvents {
		switch ev.Type {
		case agent.EventTurnCompleted:
			completed++
			if m, ok := ev.Data.(map[string]any); ok {
				if s, ok := m["status"]; !ok || s != agent.TurnIncomplete {
					t.Fatalf("turn_completed status = %#v, want incomplete", m["status"])
				}
			}
		case agent.EventTurnFailed:
			failed++
		}
	}
	if completed != 1 || failed != 0 {
		t.Fatalf("terminal events: completed=%d failed=%d", completed, failed)
	}
}
