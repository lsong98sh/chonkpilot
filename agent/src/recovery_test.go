package agent

import (
	"context"
	"strings"
	"testing"
)

// ── 恢复对账测试（F-RECOVER-02） ─────────────────────────────────────

func seedRecoverySnapshot(t *testing.T, store *MemoryStore, scope Scope, snap Snapshot) {
	t.Helper()
	if err := store.Tx(context.Background(), scope, snap.ChatID, func(tx Tx) error {
		return tx.SaveSnapshot(snap)
	}); err != nil {
		t.Fatal(err)
	}
}

// drainEvents 取走订阅里当前可读的全部事件（恢复事件都在 ResumeChat 返回前产生）。
func drainEvents(sub *Subscription) []Event {
	var out []Event
	for {
		select {
		case ev, ok := <-sub.C:
			if !ok {
				return out
			}
			out = append(out, ev)
		default:
			return out
		}
	}
}

func eventTypes(evs []Event) []EventType {
	out := make([]EventType, len(evs))
	for i := range evs {
		out[i] = evs[i].Type
	}
	return out
}

func toolMessagesFor(msgs []Message, callID string) []Message {
	var out []Message
	for _, m := range msgs {
		if m.Role == RoleTool && m.ToolCallID == callID {
			out = append(out, m)
		}
	}
	return out
}

// TestResumeReconcilesDanglingToolCall：恢复出的 interrupted turn 上未 settle 的
// 工具调用必须落终态、补工具回执、发对账事件；重复 Resume 幂等。
func TestResumeReconcilesDanglingToolCall(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p"}
	snap := Snapshot{
		ChatID:   "chat_dangling",
		Revision: 7,
		Chat: ChatState{
			ChatID: "chat_dangling", Status: ChatBusy, Mode: ChatModeSingle,
			ActiveTurn: "turn_1", Turns: 1,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{
			{Role: RoleUser, Text: "run the tool"},
			{Role: RoleAssistant, Text: "calling", ToolCalls: []ToolCall{{ID: "call_dangling", Name: "echo"}}},
		},
		Turns: []TurnState{{
			TurnID: "turn_1", Status: TurnAwaitingTask,
			Wait: WaitSpec{Kind: WaitTask, Ref: "task_1"},
			Inflight: []ToolCallState{{
				CallID: "call_dangling", Phase: ToolWaiting, Interruptible: true,
				Wait: WaitSpec{Kind: WaitTask, Ref: "task_1"}, CancelMode: CancelCooperativeMode,
			}},
		}},
		Tasks: []TaskState{{ID: "task_1", CallID: "call_dangling", TurnID: "turn_1", Status: TaskRunning}},
		Asks:  []AskState{{ID: "ask_1", TurnID: "turn_1", CallID: "call_dangling", Question: "continue?", Status: AskPending}},
	}
	seedRecoverySnapshot(t, store, scope, snap)

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "should not run"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.ResumeChat(context.Background(), "chat_dangling", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot()
	if len(got.Turns) != 1 || got.Turns[0].Status != TurnInterrupted {
		t.Fatalf("turn = %+v", got.Turns)
	}
	inflight := got.Turns[0].Inflight
	if len(inflight) != 1 {
		t.Fatalf("inflight = %+v", inflight)
	}
	if inflight[0].Phase != ToolSettled {
		t.Fatalf("dangling call not settled: %+v", inflight[0])
	}
	if got, want := inflight[0].Outcome, ToolOutcome(reconcileToolOutcomeUnknown); got != want {
		t.Fatalf("outcome = %q, want %q", got, want)
	}
	if inflight[0].Reason != reconcileReason {
		t.Fatalf("reason = %q", inflight[0].Reason)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Status != TaskError {
		t.Fatalf("task projection = %+v", got.Tasks)
	}
	if len(got.Asks) != 1 || got.Asks[0].Status != AskCancelled {
		t.Fatalf("ask projection = %+v", got.Asks)
	}

	toolMsgs := toolMessagesFor(got.Messages, "call_dangling")
	if len(toolMsgs) != 1 {
		t.Fatalf("tool messages = %+v", toolMsgs)
	}
	if last := got.Messages[len(got.Messages)-1]; last.Role != RoleTool || last.ToolCallID != "call_dangling" {
		t.Fatalf("tool receipt not appended last: %+v", last)
	}
	if !strings.Contains(toolMsgs[0].Text, reconcileToolOutcomeUnknown) {
		t.Fatalf("tool receipt content = %q", toolMsgs[0].Text)
	}

	// 事件顺序：chat_restored → turn_interrupted → tool_call_ended → message_committed。
	sub := c.SubscribeFrom(snap.Revision)
	evs := drainEvents(sub)
	sub.Close()
	wantTypes := []EventType{EventChatRestored, EventTurnInterrupted, EventToolEnded, EventMessage}
	if len(evs) != len(wantTypes) {
		t.Fatalf("events = %v", eventTypes(evs))
	}
	for i, want := range wantTypes {
		if evs[i].Type != want {
			t.Fatalf("event[%d] = %s, want %s (all: %v)", i, evs[i].Type, want, eventTypes(evs))
		}
	}
	prev := snap.Revision
	for _, ev := range evs {
		if ev.Seq <= prev {
			t.Fatalf("event seq not increasing: %d after %d (%v)", ev.Seq, prev, eventTypes(evs))
		}
		prev = ev.Seq
	}
	if payload, ok := evs[2].Data.(map[string]any); !ok || payload["error"] != reconcileToolOutcomeUnknown {
		t.Fatalf("tool_call_ended payload = %#v", evs[2].Data)
	}
	if msg, ok := evs[3].Data.(Message); !ok || msg.ToolCallID != "call_dangling" {
		t.Fatalf("message_committed payload = %#v", evs[3].Data)
	}
	if n := len(runner.Calls()); n != 0 {
		t.Fatalf("resume auto-ran %d turns", n)
	}

	// 同一 Store 上重新 resume：Inflight 已 settled、回执已存在，必须幂等。
	before := len(got.Messages)
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadChat(context.Background(), scope, "chat_dangling")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := Init(Config{Store: store, Runner: NewRecordingRunner()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(context.Background(), "chat_dangling", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	got2 := c2.Snapshot()
	if len(got2.Turns) != 1 || got2.Turns[0].Inflight[0].Phase != ToolSettled {
		t.Fatalf("second resume inflight = %+v", got2.Turns)
	}
	if len(got2.Messages) != before {
		t.Fatalf("second resume appended messages: %d -> %d", before, len(got2.Messages))
	}
	sub2 := c2.SubscribeFrom(loaded.Revision)
	evs2 := drainEvents(sub2)
	sub2.Close()
	for _, ev := range evs2 {
		if ev.Type == EventToolEnded {
			t.Fatalf("duplicate tool_call_ended on second resume: %v", eventTypes(evs2))
		}
	}
	if len(evs2) != 1 || evs2[0].Type != EventChatRestored {
		t.Fatalf("second resume events = %v", eventTypes(evs2))
	}
}

// TestResumeReconcilePendingToolNotStarted：pending 阶段的调用从未真正开始，
// Outcome 记 TOOL_NOT_STARTED 且 CancelMode=none。
func TestResumeReconcilePendingToolNotStarted(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	snap := Snapshot{
		ChatID:   "chat_pending",
		Revision: 3,
		Chat: ChatState{
			ChatID: "chat_pending", Status: ChatBusy, Mode: ChatModeSingle,
			ActiveTurn: "turn_p", Turns: 1,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{
			{Role: RoleUser, Text: "go"},
			{Role: RoleAssistant, Text: "calling", ToolCalls: []ToolCall{{ID: "call_pending", Name: "echo"}}},
		},
		Turns: []TurnState{{
			TurnID: "turn_p", Status: TurnRunning,
			Inflight: []ToolCallState{{
				CallID: "call_pending", Phase: ToolPending, CancelMode: CancelCooperativeMode,
			}},
		}},
	}
	seedRecoverySnapshot(t, store, scope, snap)

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_pending", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot()
	inflight := got.Turns[0].Inflight
	if len(inflight) != 1 || inflight[0].Phase != ToolSettled {
		t.Fatalf("inflight = %+v", inflight)
	}
	if got, want := inflight[0].Outcome, ToolOutcome(reconcileToolNotStarted); got != want {
		t.Fatalf("outcome = %q, want %q", got, want)
	}
	if inflight[0].CancelMode != CancelNoneMode {
		t.Fatalf("cancel mode = %q, want none", inflight[0].CancelMode)
	}
	if inflight[0].Reason != reconcileReason {
		t.Fatalf("reason = %q", inflight[0].Reason)
	}
	msgs := toolMessagesFor(got.Messages, "call_pending")
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, reconcileToolNotStarted) {
		t.Fatalf("tool messages = %+v", msgs)
	}

	sub := c.SubscribeFrom(snap.Revision)
	evs := drainEvents(sub)
	sub.Close()
	var ended *Event
	for i := range evs {
		if evs[i].Type == EventToolEnded {
			ended = &evs[i]
		}
	}
	if ended == nil {
		t.Fatalf("no tool_call_ended: %v", eventTypes(evs))
	}
	payload, ok := ended.Data.(map[string]any)
	if !ok || payload["error"] != reconcileToolNotStarted {
		t.Fatalf("tool_call_ended payload = %#v", ended.Data)
	}
}

// TestResumePendingResultWithoutMessageBackfills：已 settle 但缺回执的调用补消息；
// 已有回执的不重复追加，也不再发 tool_call_ended。
func TestResumePendingResultWithoutMessageBackfills(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	snap := Snapshot{
		ChatID:   "chat_backfill",
		Revision: 5,
		Chat: ChatState{
			ChatID: "chat_backfill", Status: ChatBusy, Mode: ChatModeSingle,
			ActiveTurn: "turn_b", Turns: 1,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{
			{Role: RoleUser, Text: "run both"},
			{Role: RoleAssistant, Text: "calling", ToolCalls: []ToolCall{
				{ID: "call_done", Name: "echo"},
				{ID: "call_err", Name: "echo"},
			}},
			{Role: RoleTool, ToolCallID: "call_err", Text: "existing"},
		},
		Turns: []TurnState{{
			TurnID: "turn_b", Status: TurnAwaitingTool,
			Inflight: []ToolCallState{
				{CallID: "call_done", Phase: ToolSettled, Outcome: ToolDone, Reason: "tool_done"},
				{CallID: "call_err", Phase: ToolSettled, Outcome: ToolError, Reason: "tool_err"},
			},
		}},
	}
	seedRecoverySnapshot(t, store, scope, snap)

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_backfill", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot()
	if len(got.Messages) != len(snap.Messages)+1 {
		t.Fatalf("messages = %+v", got.Messages)
	}
	done := toolMessagesFor(got.Messages, "call_done")
	if len(done) != 1 {
		t.Fatalf("backfilled call_done = %+v", done)
	}
	if !strings.Contains(done[0].Text, `"ok":true`) {
		t.Fatalf("backfilled content = %q", done[0].Text)
	}
	errMsgs := toolMessagesFor(got.Messages, "call_err")
	if len(errMsgs) != 1 || errMsgs[0].Text != "existing" {
		t.Fatalf("duplicated call_err receipt = %+v", errMsgs)
	}

	// 已 settle 的调用只补消息，不应再发 tool_call_ended（它们是历史终态）。
	sub := c.SubscribeFrom(snap.Revision)
	evs := drainEvents(sub)
	sub.Close()
	for _, ev := range evs {
		if ev.Type == EventToolEnded {
			t.Fatalf("unexpected tool_call_ended for settled calls: %v", eventTypes(evs))
		}
	}
	var committed int
	for _, ev := range evs {
		if ev.Type == EventMessage {
			committed++
			if msg, ok := ev.Data.(Message); !ok || msg.ToolCallID != "call_done" {
				t.Fatalf("message_committed payload = %#v", ev.Data)
			}
		}
	}
	if committed != 1 {
		t.Fatalf("message_committed count = %d (%v)", committed, eventTypes(evs))
	}
}

// TestResumeInboxLazyRestore：只把未 ack 的投递退回 queued；discarded/consumed 不复活；
// 恢复后 Idle=false 且不自动开轮（队列保留到下一次 popQueuedBatch）。
func TestResumeInboxLazyRestore(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	snap := Snapshot{
		ChatID:   "chat_inbox_lazy",
		Revision: 2,
		Chat: ChatState{
			ChatID: "chat_inbox_lazy", Status: ChatBusy, Mode: ChatModeSingle,
			Turns: 1, Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
		Turns:    []TurnState{{TurnID: "turn_old", Status: TurnComplete}},
		Inbox: []InboxItem{
			{ID: "i_queued", ChatID: "chat_inbox_lazy", Status: InboxQueued, Delivery: DeliveryQueueOnly,
				Message: Message{Role: RoleUser, Text: "queued"}},
			{ID: "i_discarded", ChatID: "chat_inbox_lazy", Status: InboxDiscarded, Delivery: DeliveryQueueOnly,
				Message: Message{Role: RoleUser, Text: "discarded"}},
			{ID: "i_inserted", ChatID: "chat_inbox_lazy", Status: InboxInserted, Delivery: DeliveryInsertOnly,
				Message: Message{Role: RoleUser, Text: "inserted-unacked"}},
			{ID: "i_consumed", ChatID: "chat_inbox_lazy", Status: InboxConsumed, Delivery: DeliveryQueueOnly,
				Message: Message{Role: RoleUser, Text: "consumed"}},
		},
	}
	seedRecoverySnapshot(t, store, scope, snap)

	runner := NewRecordingRunner()
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_inbox_lazy", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot()
	if len(got.Inbox) != 4 {
		t.Fatalf("durable inbox projection = %+v", got.Inbox)
	}
	status := map[string]InboxStatus{}
	for _, it := range got.Inbox {
		status[it.ID] = it.Status
	}
	if status["i_queued"] != InboxQueued || status["i_inserted"] != InboxQueued {
		t.Fatalf("requeued items = %+v", status)
	}
	if status["i_discarded"] != InboxDiscarded {
		t.Fatalf("discarded revived: %+v", status)
	}
	if status["i_consumed"] != InboxConsumed {
		t.Fatalf("consumed revived: %+v", status)
	}
	if queued := c.InboxList(InboxQueued); len(queued) != 2 {
		t.Fatalf("deliverable queue = %+v", queued)
	}
	if got.Idle || got.Chat.Idle {
		t.Fatalf("restored chat with queued inbox marked idle: %+v", got.Chat)
	}
	if n := len(runner.Calls()); n != 0 {
		t.Fatalf("resume auto-ran %d turns", n)
	}
	// 队列保持惰性：恢复本身不开轮，事件里也不应有 turn_started。
	sub := c.SubscribeFrom(snap.Revision)
	evs := drainEvents(sub)
	sub.Close()
	for _, ev := range evs {
		if ev.Type == EventTurnStarted {
			t.Fatalf("resume auto-started a turn: %v", eventTypes(evs))
		}
	}
}
