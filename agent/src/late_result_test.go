// P5.3：迟到/重复工具回执收口 + 插话抢占事件序列 conformance。
//
// 语义（docs/agent-runtime-optimization.md §7）：
//   - 终态不可翻转：turn 已收口、turn 不匹配、同一 call_id 重复投递或已 settle
//     的回执一律丢弃，只发 error{scope:"tool",code:"late_result"}，不改状态；
//   - 插话抢占：waiting + interruptible 时 insert 先于工具收口投递，事件前缀固定为
//     tool_call_waiting → tool_call_interrupted(resumable) → inbox_changed(inserted)
//     → inbox_changed(consumed) → state_changed(tool settled) → tool_call_ended。
package agent

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// lateResultRunner 读一条轮内输入后停在 release 上，让测试在轮内重复投递回执。
type lateResultRunner struct {
	once    sync.Once
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	got     []TurnInput
}

func (r *lateResultRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	in := <-req.Input
	r.mu.Lock()
	r.got = append(r.got, in)
	r.mu.Unlock()
	select {
	case <-r.release:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "done"}}}, nil
}

func (r *lateResultRunner) inputs() []TurnInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]TurnInput(nil), r.got...)
}

// insertEchoRunner 模拟一次可抢占等待：waiting 后收到插话，ack inbox 并把它
// 作为本轮新增消息回传（与 internal/run 的 turnBuffer.append 一致）。
type insertEchoRunner struct {
	once    sync.Once
	started chan struct{}
}

func (r *insertEchoRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolWaiting, Interruptible: true, CancelMode: CancelCooperativeMode,
		Wait: WaitSpec{Kind: WaitTask, Ref: "task1"},
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTask, Wait: WaitSpec{Kind: WaitTask, Ref: "task1"}, Status: TurnAwaitingTask})
	var in TurnInput
	select {
	case in = <-req.Input:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	if in.InboxID != "" {
		req.OnUpdate(TurnUpdate{Kind: TurnUpdateInbox, InboxID: in.InboxID, InboxStatus: InboxConsumed})
	}
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDone, Reason: "insert",
	}})
	return TurnResult{Messages: []Message{
		in.Message,
		{Role: RoleAssistant, Text: "after insert"},
	}}, nil
}

func TestLateToolResultIsDropped(t *testing.T) {
	runner := &lateResultRunner{started: make(chan struct{}), release: make(chan struct{})}
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: runner}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	turnID := c.Snapshot().Turns[0].TurnID

	if _, err := c.SubmitToolResult(turnID, "c1", "first", false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(runner.inputs()) == 1 })

	// 同一 call_id 重复投递：必须被丢弃并只发 late_result。
	if _, err := c.SubmitToolResult(turnID, "c1", "duplicate", false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return countLateResults(log.all()) == 1 })

	ev := firstLateResult(t, log.all())
	if ev.CallID != "c1" || ev.TurnID != turnID {
		t.Fatalf("late_result payload = %+v", ev)
	}
	// 不改状态：仍在飞行，Runner 只收到一次回执。首条回执把等待态推回 running。
	if c.State().Idle || c.Snapshot().Turns[0].Status != TurnRunning {
		t.Fatalf("state mutated: %+v", c.Snapshot().Turns[0])
	}
	if got := runner.inputs(); len(got) != 1 || got[0].Result.Content != "first" {
		t.Fatalf("runner inputs = %+v", got)
	}

	close(runner.release)
	waitFor(t, time.Second, func() bool { return c.State().Idle })
	if got := countLateResults(log.all()); got != 1 {
		t.Fatalf("late_result events = %d, want 1", got)
	}
}

func TestLateToolResultAfterTurnDone(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: runner}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Send(Text("hi")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	before := c.Snapshot()
	base := len(log.all())

	// turn 收口后到达的回执（显式 turnID 与空 turnID 都是迟到）。
	for _, turnID := range []string{before.Turns[0].TurnID, ""} {
		if _, err := c.SubmitToolResult(turnID, "late_call", "late", false); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, time.Second, func() bool { return countLateResults(log.all()) == 2 })

	after := c.Snapshot()
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("messages mutated: before=%d after=%d", len(before.Messages), len(after.Messages))
	}
	if len(after.Turns) != len(before.Turns) || after.Turns[0].Status != TurnComplete {
		t.Fatalf("turns mutated: %+v", after.Turns)
	}
	if len(after.Inflight) != 0 || !after.Idle {
		t.Fatalf("inflight/idle mutated: inflight=%+v idle=%v", after.Inflight, after.Idle)
	}
	// 迟到回执不得产生任何状态转移/新消息事件。
	for _, ev := range log.all()[base:] {
		switch ev.Type {
		case EventStateChanged, EventMessage, EventTurnStarted:
			t.Fatalf("late result produced %s event: %+v", ev.Type, ev)
		}
	}
}

func TestInsertPreemptionEventSequence(t *testing.T) {
	runner := &insertEchoRunner{started: make(chan struct{})}
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: runner}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	base := len(log.all())
	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return s.Turns[0].Status == TurnAwaitingTask && s.Turns[0].Interruptibility == AllInterruptible
	})

	if r, err := c.Send(Text("interrupt", Insert(), StrictInsert())); err != nil || !r.Accepted {
		t.Fatalf("strict insert: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle })

	evs := log.all()[base:]
	// 固定前缀：等待 → 抢占中断 → inbox inserted → inbox consumed →
	// tool settled(state_changed) → tool_call_ended。
	interrupted := indexEvent(evs, EventToolInterrupted, nil)
	inserted := indexEvent(evs, EventInboxChanged, func(ev Event) bool {
		m, ok := ev.Data.(map[string]any)
		return ok && fmt.Sprint(m["status"]) == string(InboxInserted)
	})
	consumed := indexEvent(evs, EventInboxChanged, func(ev Event) bool {
		m, ok := ev.Data.(map[string]any)
		return ok && fmt.Sprint(m["status"]) == string(InboxConsumed)
	})
	toolSettled := indexEvent(evs, EventStateChanged, func(ev Event) bool {
		sc, ok := ev.Data.(StateChanged)
		return ok && sc.Scope == "tool" && sc.ID == "c1" && sc.To == string(ToolSettled)
	})
	toolEnded := indexEvent(evs, EventToolEnded, func(ev Event) bool {
		return toolCallID(ev.Data) == "c1"
	})
	msgInsert := indexEvent(evs, EventMessage, func(ev Event) bool {
		m, ok := ev.Data.(Message)
		return ok && m.Text == "interrupt"
	})
	completed := indexEvent(evs, EventTurnCompleted, nil)
	for name, idx := range map[string]int{
		"tool_interrupted": interrupted, "inbox_inserted": inserted, "inbox_consumed": consumed,
		"tool_settled": toolSettled, "tool_ended": toolEnded, "message_insert": msgInsert, "turn_completed": completed,
	} {
		if idx < 0 {
			t.Fatalf("missing %s in %v", name, lateEventTypes(evs))
		}
	}
	if !(interrupted < inserted && inserted < consumed) {
		t.Fatalf("interrupt/inbox order: interrupted=%d inserted=%d consumed=%d", interrupted, inserted, consumed)
	}
	if !(consumed < toolSettled && toolSettled < toolEnded) {
		t.Fatalf("settle order: consumed=%d settled=%d ended=%d", consumed, toolSettled, toolEnded)
	}
	if !(msgInsert < completed) {
		t.Fatalf("message commit order: msg=%d completed=%d", msgInsert, completed)
	}
	// 抢占是“中断等待并收口”，不得再出现第二个 waiting，也不得伪造终态。
	if got := lateCountEvents(evs, EventToolWaiting, nil); got != 1 {
		t.Fatalf("tool_call_waiting events = %d, want 1", got)
	}
	if got := lateCountEvents(evs, EventToolInterrupted, nil); got != 1 {
		t.Fatalf("tool_call_interrupted events = %d, want 1", got)
	}
	if got := lateCountEvents(evs, EventMessage, func(ev Event) bool {
		m, ok := ev.Data.(Message)
		return ok && m.Text == "interrupt"
	}); got != 1 {
		t.Fatalf("insert message committed %d times, want 1", got)
	}
	if countLateResults(evs) != 0 {
		t.Fatalf("insert path produced late_result: %v", lateEventTypes(evs))
	}

	// 插话消息在历史里只落一次，且位于最终 assistant 之前。
	snap := c.Snapshot()
	iInsert, iFinal := lateTextIndex(snap.Messages, "interrupt"), lateTextIndex(snap.Messages, "after insert")
	if iInsert < 0 || iFinal < 0 || iInsert > iFinal {
		t.Fatalf("message order: insert=%d final=%d msgs=%+v", iInsert, iFinal, snap.Messages)
	}
}

// ── 事件断言助手 ─────────────────────────────────────────────────────

func indexEvent(evs []Event, typ EventType, match func(Event) bool) int {
	for i, ev := range evs {
		if ev.Type != typ {
			continue
		}
		if match == nil || match(ev) {
			return i
		}
	}
	return -1
}

func lateCountEvents(evs []Event, typ EventType, match func(Event) bool) int {
	n := 0
	for _, ev := range evs {
		if ev.Type == typ && (match == nil || match(ev)) {
			n++
		}
	}
	return n
}

func countLateResults(evs []Event) int {
	return lateCountEvents(evs, EventError, func(ev Event) bool {
		re, ok := ev.Data.(RuntimeError)
		return ok && re.Code == CodeLateResult
	})
}

func firstLateResult(t *testing.T, evs []Event) RuntimeError {
	t.Helper()
	for _, ev := range evs {
		if re, ok := ev.Data.(RuntimeError); ok && ev.Type == EventError && re.Code == CodeLateResult {
			return re
		}
	}
	t.Fatalf("no late_result event in %v", lateEventTypes(evs))
	return RuntimeError{}
}

// toolCallID 兼容 tool_ended 的两种载荷：正常收口是 ToolCallState，
// detach 路径是 map{"call_id": ...}。
func toolCallID(data any) string {
	switch v := data.(type) {
	case ToolCallState:
		return v.CallID
	case map[string]any:
		if s, ok := v["call_id"].(string); ok {
			return s
		}
	}
	return ""
}

func lateTextIndex(msgs []Message, text string) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Text == text {
			return i
		}
	}
	return -1
}

func lateEventTypes(evs []Event) []EventType {
	out := make([]EventType, len(evs))
	for i, ev := range evs {
		out[i] = ev.Type
	}
	return out
}
