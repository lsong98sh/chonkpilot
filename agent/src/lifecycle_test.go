package agent

import (
	"context"
	"sync"
	"testing"
	"time"
)

// lifecycle_test.go 覆盖 P3.10 / G16（Archive/Delete admission seam）：
// idle 判定的全部在飞来源、归档后的命令 gate、Delete 的 discarded 上报与清理。

// ── 事件收集 ─────────────────────────────────────────────────────────

type eventLog struct {
	mu  sync.Mutex
	evs []Event
}

func newEventLog(sub *Subscription) *eventLog {
	l := &eventLog{}
	go func() {
		for ev := range sub.C {
			l.mu.Lock()
			l.evs = append(l.evs, ev)
			l.mu.Unlock()
		}
	}()
	return l
}

func (l *eventLog) all() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.evs...)
}

func (l *eventLog) count(t EventType) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, ev := range l.evs {
		if ev.Type == t {
			n++
		}
	}
	return n
}

func (l *eventLog) first(t EventType, pred func(Event) bool) (Event, bool) {
	for _, ev := range l.all() {
		if ev.Type == t && (pred == nil || pred(ev)) {
			return ev, true
		}
	}
	return Event{}, false
}

// waitRejectedCode 从订阅里等一个指定错误码的 command_rejected（loop 侧异步拒绝）。
func waitRejectedCode(t *testing.T, sub *Subscription, code string, timeout time.Duration) CommandRejected {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev, ok := <-sub.C:
			if !ok {
				t.Fatalf("subscription closed while waiting for rejection %q", code)
			}
			if ev.Type != EventCommandRejected {
				continue
			}
			payload, ok := ev.Data.(CommandRejected)
			if !ok {
				t.Fatalf("command_rejected payload = %T", ev.Data)
			}
			if payload.Code == code {
				return payload
			}
		case <-deadline:
			t.Fatalf("timed out waiting for rejection %q", code)
		}
	}
}

func inboxChangedReason(ev Event) (string, bool) {
	m, ok := ev.Data.(map[string]any)
	if !ok {
		return "", false
	}
	r, _ := m["reason"].(string)
	return r, r != ""
}

// ── 测试 runner ──────────────────────────────────────────────────────

// danglingToolRunner 上报 waiting 工具后直接返回：turn 收口（active=-1）但
// Inflight 仍有未 settled 调用，用于验证“悬空工具”不放过生命周期。
type danglingToolRunner struct {
	started chan struct{}
	once    sync.Once
}

func (r *danglingToolRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c_dangling", Phase: ToolWaiting, Interruptible: true,
		CancelMode: CancelCooperativeMode, Wait: WaitSpec{Kind: WaitResult, Ref: "c_dangling"},
	}})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "done"}}}, nil
}

// danglingTaskRunner 上报 running 任务后直接返回：turn 收口但任务投影仍在跑。
type danglingTaskRunner struct {
	started chan struct{}
	once    sync.Once
}

func (r *danglingTaskRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateTask, TaskID: "task_dangling", TaskCallID: "c_task",
		TaskStatus: TaskRunning, Wait: WaitSpec{Kind: WaitTask, Ref: "task_dangling"},
		Status: TurnAwaitingTask, Reason: "task_wait",
	})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "done"}}}, nil
}

// ── 装配 ─────────────────────────────────────────────────────────────

func newLifecycleChat(t *testing.T, cfg Config) *Chat {
	t.Helper()
	a, err := Init(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func lifecycleSnapshot(id string, inbox []InboxItem) Snapshot {
	return Snapshot{
		ChatID:   id,
		Revision: 1,
		Chat: ChatState{
			ChatID: id, Status: ChatIdle, Mode: ChatModeSingle,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Inbox: inbox,
	}
}

// newSeededChat 通过 Store 快照 + Resume 装配带 pending/discarded inbox 的 Chat
// （正常 Send 路径无法在 idle 时留下 queued/discarded 项）。
func newSeededChat(t *testing.T, snap Snapshot) (*Agent, *Chat, *MemoryStore, Scope) {
	t.Helper()
	store := NewMemoryStore()
	scope := Scope{Tenant: "lifecycle"}
	ctx := context.Background()
	if err := store.Tx(ctx, scope, snap.ChatID, func(tx Tx) error { return tx.SaveSnapshot(snap) }); err != nil {
		t.Fatal(err)
	}
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.ResumeChat(ctx, snap.ChatID, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	return a, c, store, scope
}

func setupActiveTurn(t *testing.T) *Chat {
	t.Helper()
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	c := newLifecycleChat(t, Config{Runner: runner})
	// LIFO：先放行 runner，再 Shutdown，避免阻塞的 RunTurn 泄漏。
	t.Cleanup(func() { close(runner.release) })
	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	return c
}

func setupDanglingTool(t *testing.T) *Chat {
	t.Helper()
	runner := &danglingToolRunner{started: make(chan struct{})}
	c := newLifecycleChat(t, Config{Runner: runner})
	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.Idle && len(s.Turns) == 1 && s.Turns[0].Status == TurnComplete &&
			len(s.Turns[0].Inflight) == 1 && s.Turns[0].Inflight[0].Phase == ToolWaiting
	})
	return c
}

func setupDanglingTask(t *testing.T) *Chat {
	t.Helper()
	runner := &danglingTaskRunner{started: make(chan struct{})}
	c := newLifecycleChat(t, Config{Runner: runner})
	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.Idle && len(s.Tasks) == 1 && s.Tasks[0].Status == TaskRunning
	})
	return c
}

func setupPendingAsk(t *testing.T) *Chat {
	t.Helper()
	c := newLifecycleChat(t, Config{})
	if r, err := c.OpenAsk("ask_lc", "call_lc", "continue?", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open ask: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })
	return c
}

func setupQueuedInbox(t *testing.T) *Chat {
	t.Helper()
	_, c, _, _ := newSeededChat(t, lifecycleSnapshot("chat_lc_inbox", []InboxItem{{
		ID: "i_queued", ChatID: "chat_lc_inbox", Delivery: DeliveryQueueOnly,
		Status: InboxQueued, Message: Message{Role: RoleUser, Text: "later"},
	}}))
	return c
}

// ── Archive ──────────────────────────────────────────────────────────

func TestArchiveRejectsBusyStates(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		setup  func(*testing.T) *Chat
	}{
		{"active turn", "turn in flight", setupActiveTurn},
		{"dangling tool", "tool in flight", setupDanglingTool},
		{"running task", "task in flight", setupDanglingTask},
		{"pending ask", "ask pending", setupPendingAsk},
		{"queued inbox", "inbox pending", setupQueuedInbox},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.setup(t)
			sub := c.Subscribe()
			defer sub.Close()

			r, err := c.Archive()
			if err != nil {
				t.Fatal(err)
			}
			if !r.Accepted {
				t.Fatalf("archive receipt = %+v, want mailbox accepted then async reject", r)
			}
			payload := waitRejectedCode(t, sub, CodeBusy, 2*time.Second)
			if payload.Reason != tc.reason {
				t.Fatalf("busy reason = %q, want %q", payload.Reason, tc.reason)
			}
			if got := c.State().Status; got == ChatArchived || got == ChatDeleted {
				t.Fatalf("status after busy archive = %s", got)
			}
		})
	}
}

func TestArchiveAllowsDiscardedInbox(t *testing.T) {
	_, c, _, _ := newSeededChat(t, lifecycleSnapshot("chat_lc_discarded", []InboxItem{{
		ID: "i_discarded", ChatID: "chat_lc_discarded", Delivery: DeliveryQueueOnly,
		Status: InboxDiscarded, Message: Message{Role: RoleUser, Text: "dropped"},
	}}))

	if r, err := c.Archive(); err != nil || !r.Accepted {
		t.Fatalf("archive: %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Status == ChatArchived })

	items := c.InboxList("")
	if len(items) != 1 || items[0].Status != InboxDiscarded {
		t.Fatalf("inbox after archive = %+v", items)
	}
}

func TestArchiveThenSendRejected(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if r, err := c.Archive(); err != nil || !r.Accepted {
		t.Fatalf("archive: %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Status == ChatArchived })
	before := c.Snapshot()

	sub := c.Subscribe()
	defer sub.Close()

	receipts := make([]Receipt, 0, 3)
	r, err := c.Send(Text("too late"))
	if err != nil {
		t.Fatal(err)
	}
	receipts = append(receipts, r)
	r, err = c.InboxUpdate("missing", "edited")
	if err != nil {
		t.Fatal(err)
	}
	receipts = append(receipts, r)
	r, err = c.OpenAsk("ask_late", "", "q?", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	receipts = append(receipts, r)

	seen := make(map[string]bool, len(receipts))
	for _, rc := range receipts {
		if !rc.Accepted {
			t.Fatalf("receipt = %+v, want mailbox accepted then async CodeArchived", rc)
		}
		seen[rc.CommandID] = false
	}
	for i := 0; i < len(receipts); i++ {
		payload := waitRejectedCode(t, sub, CodeArchived, 2*time.Second)
		if _, ok := seen[payload.CommandID]; !ok {
			t.Fatalf("unexpected rejected command id %q", payload.CommandID)
		}
		seen[payload.CommandID] = true
	}
	for id, got := range seen {
		if !got {
			t.Fatalf("command %q was not rejected", id)
		}
	}

	after := c.Snapshot()
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("messages grew after archive: %d -> %d", len(before.Messages), len(after.Messages))
	}
	if after.Chat.Turns != before.Chat.Turns {
		t.Fatalf("turns grew after archive: %d -> %d", before.Chat.Turns, after.Chat.Turns)
	}
	if len(after.Asks) != 0 {
		t.Fatalf("asks after archived open: %+v", after.Asks)
	}
	if len(c.InboxList("")) != 0 {
		t.Fatalf("inbox after archived update: %+v", c.InboxList(""))
	}

	// 归档后命令不写命令日志：Archive 自身那一行处理完后应清空，后续命令从未落日志。
	waitFor(t, 2*time.Second, func() bool {
		recs, err := a.mem.LoadCommands(ctx, Scope{}, c.ID())
		return err == nil && len(recs) == 0
	})
}

func TestArchiveIdempotent(t *testing.T) {
	c := newLifecycleChat(t, Config{})
	sub := c.Subscribe()
	defer sub.Close()
	log := newEventLog(sub)

	r1, err := c.Archive()
	if err != nil || !r1.Accepted {
		t.Fatalf("first archive: %+v %v", r1, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Status == ChatArchived })

	r2, err := c.Archive()
	if err != nil || !r2.Accepted {
		t.Fatalf("second archive: %+v %v", r2, err)
	}
	// 等第二次 Archive 被 loop 处理（command_accepted 两次）后再数事件。
	waitFor(t, 2*time.Second, func() bool { return log.count(EventCommandAccepted) >= 2 })

	if got := log.count(EventChatArchived); got != 1 {
		t.Fatalf("chat_archived events = %d, want 1", got)
	}
	if got := c.State().Status; got != ChatArchived {
		t.Fatalf("status = %s, want archived", got)
	}
}

// ── Delete ───────────────────────────────────────────────────────────

func TestDeleteRejectsBusy(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		setup  func(*testing.T) *Chat
	}{
		{"active turn", "turn in flight", setupActiveTurn},
		{"running task", "task in flight", setupDanglingTask},
		{"pending ask", "ask pending", setupPendingAsk},
		{"queued inbox", "inbox pending", setupQueuedInbox},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.setup(t)
			sub := c.Subscribe()
			defer sub.Close()

			r, err := c.Delete()
			if err != nil {
				t.Fatal(err)
			}
			if !r.Accepted {
				t.Fatalf("delete receipt = %+v, want mailbox accepted then async reject", r)
			}
			payload := waitRejectedCode(t, sub, CodeBusy, 2*time.Second)
			if payload.Reason != tc.reason {
				t.Fatalf("busy reason = %q, want %q", payload.Reason, tc.reason)
			}
			if got := c.State().Status; got == ChatDeleted || got == ChatArchived {
				t.Fatalf("status after busy delete = %s", got)
			}
			select {
			case <-c.Done():
				t.Fatal("chat loop stopped after rejected delete")
			default:
			}
		})
	}
}

func TestDeleteIdleReportsDiscardedAndStops(t *testing.T) {
	_, c, store, scope := newSeededChat(t, lifecycleSnapshot("chat_lc_delete", []InboxItem{{
		ID: "i_discarded", ChatID: "chat_lc_delete", Delivery: DeliveryQueueOnly,
		Status: InboxDiscarded, Message: Message{Role: RoleUser, Text: "dropped"},
	}}))
	ctx := context.Background()

	sub := c.Subscribe()
	defer sub.Close()
	log := newEventLog(sub)

	r, err := c.Delete()
	if err != nil || !r.Accepted {
		t.Fatalf("delete: %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Status == ChatDeleted })
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("chat loop did not stop after delete")
	}

	if got := log.count(EventChatDeleted); got != 1 {
		t.Fatalf("chat_deleted events = %d, want 1", got)
	}
	inboxEv, ok := log.first(EventInboxChanged, func(ev Event) bool {
		reason, ok := inboxChangedReason(ev)
		return ok && reason == "chat_deleted"
	})
	if !ok {
		t.Fatalf("missing inbox_changed(reason=chat_deleted); events = %+v", log.all())
	}
	deletedEv, _ := log.first(EventChatDeleted, nil)
	if inboxEv.Seq >= deletedEv.Seq {
		t.Fatalf("discarded inbox event seq %d not before chat_deleted seq %d", inboxEv.Seq, deletedEv.Seq)
	}

	// 命令日志被清空（Delete 自身那一行也随 clearCommandLog 移除）。
	waitFor(t, 2*time.Second, func() bool {
		recs, err := store.LoadCommands(ctx, scope, c.ID())
		return err == nil && len(recs) == 0
	})

	// 删除后 Send 同步拒绝且不写命令日志。
	sr, err := c.Send(Text("after delete"))
	if err != nil {
		t.Fatal(err)
	}
	if sr.Accepted || sr.Code != CodeDeleted {
		t.Fatalf("send after delete = %+v, want rejected %q", sr, CodeDeleted)
	}
	recs, err := store.LoadCommands(ctx, scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("command log after deleted send = %+v, want empty", recs)
	}
}

func TestDeleteArchivedAllowed(t *testing.T) {
	c := newLifecycleChat(t, Config{})
	if r, err := c.Archive(); err != nil || !r.Accepted {
		t.Fatalf("archive: %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Status == ChatArchived })

	if r, err := c.Delete(); err != nil || !r.Accepted {
		t.Fatalf("delete archived: %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Status == ChatDeleted })
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("chat loop did not stop after delete archived")
	}
}
