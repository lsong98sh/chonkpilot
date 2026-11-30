package agent

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestChatSendCompletesAndPersists(t *testing.T) {
	var mu sync.Mutex
	var events []Event
	sink := func(ev Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "hi"}}})
	a, err := Init(Config{Runner: runner, MailboxSize: 32}, sink)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Scope: scope, Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	r, err := c.Send(Text("hello"))
	if err != nil || !r.Accepted {
		t.Fatalf("send: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	st := c.State()
	if st.Status != ChatIdle || st.Inbox != 0 {
		t.Fatalf("state: %+v", st)
	}
	snap := c.Snapshot()
	if len(snap.Messages) != 2 || snap.Messages[1].Text != "hi" {
		t.Fatalf("messages: %+v", snap.Messages)
	}
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn: %+v", snap.Turns[0])
	}

	loaded, err := a.mem.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Snapshot == nil || loaded.Snapshot.Chat.Turns != 1 {
		t.Fatalf("loaded: %+v", loaded)
	}
	if loaded.Revision != c.State().Revision {
		t.Fatalf("revision mismatch: %d vs %d", loaded.Revision, c.State().Revision)
	}
	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	seen := map[EventType]bool{}
	for i, ev := range events {
		seen[ev.Type] = true
		if i > 0 && ev.Seq != events[i-1].Seq+1 {
			t.Fatalf("seq gap at %d: %d -> %d", i, events[i-1].Seq, ev.Seq)
		}
	}
	for _, want := range []EventType{EventChatCreated, EventTurnStarted, EventTurnCompleted, EventChatIdle, EventMessage} {
		if !seen[want] {
			t.Fatalf("missing event %s in %v", want, seen)
		}
	}
}

func TestInsertDeliveredToActiveTurn(t *testing.T) {
	runner := &inputRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	r, err := c.Send(Text("interrupt", Insert()))
	if err != nil || !r.Accepted {
		t.Fatalf("insert: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	if got := runner.inputs(); len(got) != 1 || got[0].Message.Text != "interrupt" {
		t.Fatalf("inputs: %+v", got)
	}
}

func TestStrictInsertRejectedWhenNotInterruptible(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{}
	opts := ChatOptions{Storage: StorageMemory}
	c := newChat(a, "chat_test", scope, StorageMemory, opts, a.mem, []Target{{Agent: "default"}})
	c.status = ChatBusy
	turn := TurnState{
		TurnID: "t1",
		Status: TurnAwaitingTool,
		Inflight: []ToolCallState{
			{CallID: "c1", Phase: ToolRunning, CancelMode: CancelAbortMode},
		},
	}
	turn.RefreshInterruptibility()
	c.turns = []TurnState{turn}
	c.active = 0
	s := c.buildSnapshot(0)
	c.snap.Store(&s)

	r, err := c.Send(Text("now", Insert(), StrictInsert()))
	if err != nil {
		t.Fatal(err)
	}
	if r.Accepted || r.Code != CodeNotInsertable {
		t.Fatalf("expected not_insertable, got %+v", r)
	}
}

func TestStopImmediateInterruptsTurn(t *testing.T) {
	runner := &cancelRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("long")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	if got := c.Snapshot().Turns[0].Status; got != TurnInterrupted {
		t.Fatalf("turn status = %s", got)
	}
}

func TestQueuedSendsMergeIntoNextTurn(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("one")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	for _, text := range []string{"two", "three"} {
		if _, err := c.Send(Text(text)); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 2 })
	close(runner.release)
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })

	calls := runner.calls()
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	last := calls[1]
	if len(last) < 3 || last[len(last)-2].Text != "two" || last[len(last)-1].Text != "three" {
		t.Fatalf("merged turn messages = %+v", last)
	}
}

func TestMembershipTransitionsSingleGroupSingle(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if c.Mode() != ChatModeSingle {
		t.Fatalf("initial mode = %s", c.Mode())
	}
	if _, err := c.AddParticipant(Target{Agent: "reviewer", Role: "reviewer"}, WithTranscript(TranscriptSummary)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.Members()) == 2 })
	if c.Mode() != ChatModeGroup {
		t.Fatalf("mode after add = %s", c.Mode())
	}
	if _, err := c.RemoveParticipant("reviewer"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.Members()) == 1 })
	if c.Mode() != ChatModeSingle {
		t.Fatalf("mode after remove = %s", c.Mode())
	}
}

func TestDiskWithoutStoreRejected(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{}); err != ErrStoreRequired {
		t.Fatalf("err = %v", err)
	}
}

func TestForkCopiesCommittedState(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "done"}}})
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })

	forked, err := a.ForkChat(context.Background(), c.ID(), ForkPoint{})
	if err != nil {
		t.Fatal(err)
	}
	if forked.ID() == c.ID() {
		t.Fatal("fork id not unique")
	}
	fs := forked.Snapshot()
	if len(fs.Messages) != len(c.Snapshot().Messages) {
		t.Fatalf("fork messages = %d", len(fs.Messages))
	}
	if fs.Chat.Mode != ChatModeSingle {
		t.Fatalf("fork mode = %s", fs.Chat.Mode)
	}
}

func TestInsertPreemptsTaskWaitViaRunnerUpdate(t *testing.T) {
	runner := &taskWaitRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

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
		return s.Chat.ActiveTurn != "" && s.Turns[0].Status == TurnAwaitingTask && s.Turns[0].Interruptibility == AllInterruptible
	})
	r, err := c.Send(Text("interrupt", Insert(), StrictInsert()))
	if err != nil || !r.Accepted {
		t.Fatalf("strict insert: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle })
	if got := runner.input(); got != "interrupt" {
		t.Fatalf("runner input = %q", got)
	}
}

func TestStrictInsertRejectedForSideEffectToolViaRunnerUpdate(t *testing.T) {
	runner := &sideEffectRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("write")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Inflight) == 1 && s.Turns[0].Interruptibility == NotInterruptible
	})
	r, err := c.Send(Text("now", Insert(), StrictInsert()))
	if err != nil {
		t.Fatal(err)
	}
	if r.Accepted || r.Code != CodeNotInsertable {
		t.Fatalf("expected reject, got %+v", r)
	}
	close(runner.release)
	waitFor(t, time.Second, func() bool { return c.State().Idle })
}

func TestResumeDiskChatFromStore(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "first"}}})
	a1, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a1.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Scope: scope, Storage: StorageExternal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	id := c.ID()
	if err := a1.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	a2, err := Init(Config{Store: store, Runner: NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "second"}}})}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(context.Background(), id, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	snap := c2.Snapshot()
	if len(snap.Messages) != 2 || snap.Turns[0].Status != TurnComplete {
		t.Fatalf("restored snapshot: %+v", snap)
	}
	if c2.State().Status != ChatIdle {
		t.Fatalf("restored status = %s", c2.State().Status)
	}
	if _, err := c2.Send(Text("again")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c2.State().Idle && c2.State().Turns == 2 })
}

func TestSubmitToolResultReachesActiveTurn(t *testing.T) {
	runner := &inputRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("start")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	if _, err := c.SubmitToolResult("", "call_1", "result", false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle })
	got := runner.inputs()
	if len(got) != 1 || got[0].Kind != TurnInputToolResult || got[0].Result == nil || got[0].Result.CallID != "call_1" {
		t.Fatalf("input = %+v", got)
	}
}

func TestSlowEventSinkDoesNotBlockChatLoop(t *testing.T) {
	release := make(chan struct{})
	sink := func(Event) { <-release }
	a, err := Init(Config{Runner: NewRecordingRunner(TurnResult{})}, sink)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	// sink 第一条事件就会阻塞；Chat loop 仍必须能处理 Send。
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	close(release)
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveAndDeleteLifecycle(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Archive(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Status == ChatArchived })
	if _, err := c.Delete(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Status == ChatDeleted })
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("chat loop did not stop")
	}
}

type gateOnceRunner struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	callsv  [][]Message
}

func (r *gateOnceRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.callsv = append(r.callsv, append([]Message(nil), req.Messages...))
	n := len(r.callsv)
	r.mu.Unlock()
	if n == 1 {
		r.once.Do(func() { close(r.started) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		}
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func (r *gateOnceRunner) calls() [][]Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]Message, len(r.callsv))
	for i := range r.callsv {
		out[i] = append([]Message(nil), r.callsv[i]...)
	}
	return out
}

// ── 测试 runner ──────────────────────────────────────────────────────

type inputRunner struct {
	mu      sync.Mutex
	started chan struct{}
	once    sync.Once
	got     []TurnInput
}

func (r *inputRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	in := <-req.Input
	if in.InboxID != "" && in.Kind == TurnInputMessage {
		req.OnUpdate(TurnUpdate{Kind: TurnUpdateInbox, InboxID: in.InboxID, InboxStatus: InboxConsumed})
	}
	r.mu.Lock()
	r.got = append(r.got, in)
	r.mu.Unlock()
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "after " + in.Message.Text}}}, nil
}

func (r *inputRunner) inputs() []TurnInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]TurnInput(nil), r.got...)
}

type cancelRunner struct {
	started chan struct{}
	once    sync.Once
}

func (r *cancelRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	<-ctx.Done()
	return TurnResult{}, ctx.Err()
}

type taskWaitRunner struct {
	started chan struct{}
	once    sync.Once
	mu      sync.Mutex
	got     string
}

func (r *taskWaitRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolWaiting, Interruptible: true, CancelMode: CancelCooperativeMode,
		Wait: WaitSpec{Kind: WaitTask, Ref: "task1"},
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTask, Wait: WaitSpec{Kind: WaitTask, Ref: "task1"}, Status: TurnAwaitingTask})
	in := <-req.Input
	if in.InboxID != "" && in.Kind == TurnInputMessage {
		req.OnUpdate(TurnUpdate{Kind: TurnUpdateInbox, InboxID: in.InboxID, InboxStatus: InboxConsumed})
	}
	r.mu.Lock()
	r.got = in.Message.Text
	r.mu.Unlock()
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDone, Reason: "insert",
	}})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func (r *taskWaitRunner) input() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got
}

type sideEffectRunner struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *sideEffectRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolRunning, Interruptible: false, CancelMode: CancelNoneMode,
	}})
	select {
	case <-r.release:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDone,
	}})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "written"}}}, nil
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

func TestInboxCRUDUpdateDiscardList(t *testing.T) {
	runner := &inputRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	if _, err := c.Send(Text("second", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	id := c.InboxList(InboxQueued)[0].ID

	if _, err := c.InboxUpdate(id, "edited"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		items := c.InboxList(InboxQueued)
		return len(items) == 1 && items[0].Message.Text == "edited"
	})
	if _, err := c.InboxDiscard(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList("")) == 0 })

	if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle })
}

func TestInboxPromoteFlushesWhenInterruptible(t *testing.T) {
	runner := &inputRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	if _, err := c.Send(Text("second", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	id := c.InboxList(InboxQueued)[0].ID

	if r, err := c.InboxPromote(id); err != nil || !r.Accepted {
		t.Fatalf("promote: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle })
	if got := runner.inputs(); len(got) != 1 || got[0].Message.Text != "second" {
		t.Fatalf("promoted input = %+v", got)
	}
}

func TestInboxPromoteBlocksThenRevert(t *testing.T) {
	runner := &sideEffectRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("write")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Inflight) == 1 && s.Turns[0].Interruptibility == NotInterruptible
	})
	if _, err := c.Send(Text("intent", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	id := c.InboxList(InboxQueued)[0].ID

	if _, err := c.InboxPromote(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxBlocked)) == 1 })
	if got := c.InboxList(InboxBlocked)[0]; got.Delivery != DeliveryInsertOnly || got.BlockedFor != "side_effect_in_flight" {
		t.Fatalf("blocked item = %+v", got)
	}
	if _, err := c.InboxRevert(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		items := c.InboxList(InboxQueued)
		return len(items) == 1 && items[0].Delivery == DeliveryQueueOnly
	})
	close(runner.release)
	waitFor(t, time.Second, func() bool { return c.State().Idle })
}

func TestStopGracefulKeepsQueuedForLater(t *testing.T) {
	runner := &sideEffectRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("write")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	if _, err := c.Send(Text("later", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	if _, err := c.Stop(WithMode(StopGraceful)); err != nil {
		t.Fatal(err)
	}
	close(runner.release)
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn == "" && len(s.Turns) == 1 && len(s.Inbox) == 1
	})
}

func TestInboxDuplicateSendIdempotent(t *testing.T) {
	runner := &cancelRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	dup := Message{ID: "dup1", Role: RoleUser, Text: "dup", Delivery: DeliveryQueueOnly, CreatedAt: time.Now()}
	if _, err := c.Send(dup); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList("")) == 1 })
	if _, err := c.Send(dup); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if got := len(c.InboxList("")); got != 1 {
		t.Fatalf("duplicate enqueued: %d", got)
	}
}

func TestLateTurnEventsAfterCompletionIgnored(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("hi")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	before := c.Snapshot()

	if _, err := c.SubmitToolResult("", "late_call", "late", false); err != nil {
		t.Fatal(err)
	}
	// 迟到 turn 状态更新：必须被 active 校验丢弃。
	c.postCommand(&turnUpdateCmd{
		commandBase: commandBase{ID: "late_update", Kind: cmdTurnUpdate},
		turnID:      before.Turns[0].TurnID,
		update: TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
			CallID: "late_call", Phase: ToolSettled, Outcome: ToolDone,
		}},
	})
	time.Sleep(30 * time.Millisecond)
	after := c.Snapshot()
	if len(after.Messages) != len(before.Messages) || len(after.Turns) != len(before.Turns) {
		t.Fatalf("late events mutated state: before=%+v after=%+v", before, after)
	}
}

func TestGroupFirstTargetSelectsSpeaker(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("one")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	if _, err := c.Send(Text("two", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	close(runner.release)
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })

	// 内核不再做轮转：无 mention 时恒取首目标（p1）；发言顺序由宿主 groupdecide 决定。
	turns := c.Snapshot().Turns
	if turns[0].Participant != "p1" || turns[1].Participant != "p1" {
		t.Fatalf("participants = %q, %q", turns[0].Participant, turns[1].Participant)
	}
	calls := runner.calls()
	if calls[0][len(calls[0])-1].Text != "one" || calls[1][len(calls[1])-1].Text != "two" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestGroupMentionSelectsSpeaker(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if _, err := c.Send(Text("one")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	mentioned := Text("review this", QueueOnly())
	mentioned.Mentions = []string{"reviewer"}
	if _, err := c.Send(mentioned); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	close(runner.release)
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })
	if got := c.Snapshot().Turns[1].Participant; got != "p2" {
		t.Fatalf("mentioned participant = %q", got)
	}
}
