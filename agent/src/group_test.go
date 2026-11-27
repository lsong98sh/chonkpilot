package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// eventRecorder 收集异步 sink 投递的事件（Init 会把 sink 包装成异步队列，
// 断言前需要 a.FlushEvents）。
type eventRecorder struct {
	mu     sync.Mutex
	events []Event
}

func (r *eventRecorder) sink(ev Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *eventRecorder) snapshot() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

func (r *eventRecorder) has(t EventType) bool {
	_, ok := r.first(t)
	return ok
}

func (r *eventRecorder) first(t EventType) (Event, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.events {
		if ev.Type == t {
			return ev, true
		}
	}
	return Event{}, false
}

func hasSystemMessage(msgs []Message, parts ...string) bool {
	for _, m := range msgs {
		if m.Role != RoleSystem {
			continue
		}
		ok := true
		for _, p := range parts {
			if !strings.Contains(m.Text, p) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func memberStatus(members []ParticipantState, id string) MemberStatus {
	for _, m := range members {
		if m.ID == id {
			return m.Status
		}
	}
	return ""
}

func TestAddParticipantAppendsHandoffMessage(t *testing.T) {
	rec := &eventRecorder{}
	a, err := Init(Config{}, rec.sink)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddParticipant(Target{Agent: "reviewer", Role: "reviewer"}, WithTranscript(TranscriptSummary)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Chat.Members) == 2 && hasSystemMessage(s.Messages, "reviewer", "加入会话", "摘要")
	})

	snap := c.Snapshot()
	if snap.Chat.Mode != ChatModeGroup {
		t.Fatalf("mode = %s", snap.Chat.Mode)
	}
	if !hasSystemMessage(snap.Messages, "reviewer", "历史交接：摘要") {
		t.Fatalf("handoff system message missing: %+v", snap.Messages)
	}

	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []EventType{EventParticipantAdded, EventHandoffCommitted, EventModeChanged, EventMessage} {
		if !rec.has(want) {
			t.Fatalf("missing event %s", want)
		}
	}
}

func TestRemoveParticipantNotifiesBoard(t *testing.T) {
	rec := &eventRecorder{}
	a, err := Init(Config{}, rec.sink)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode() != ChatModeGroup {
		t.Fatalf("initial mode = %s", c.Mode())
	}
	if _, err := c.RemoveParticipant("p2"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Chat.Members) == 1 && hasSystemMessage(s.Messages, "reviewer", "离开会话")
	})
	if c.Mode() != ChatModeSingle {
		t.Fatalf("mode after remove = %s", c.Mode())
	}
	if got := memberStatus(c.Members(), "p1"); got != MemberActive {
		t.Fatalf("remaining member status = %s", got)
	}

	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !rec.has(EventParticipantRemoved) || !rec.has(EventModeChanged) || !rec.has(EventMessage) {
		t.Fatalf("missing member events: %+v", rec.snapshot())
	}
}

func TestMemberBusyDuringGroupTurn(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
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
	waitFor(t, time.Second, func() bool {
		members := c.Members()
		return memberStatus(members, "p1") == MemberBusy && memberStatus(members, "p2") == MemberActive
	})

	close(runner.release)
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })
	waitFor(t, time.Second, func() bool { return memberStatus(c.Members(), "p1") == MemberActive })
}

// taskNotifierRunner 首轮上报一个 running task 后立即完成；后续轮阻塞到
// ctx 取消（用于在 turn 活跃期间操作成员集合）。
type taskNotifierRunner struct {
	mu      sync.Mutex
	calls   int
	once    sync.Once
	started chan struct{}
}

func (r *taskNotifierRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()
	if n == 1 {
		req.OnUpdate(TurnUpdate{
			Kind:       TurnUpdateTask,
			TaskID:     "task_x",
			TaskCallID: "call_x",
			TaskStatus: TaskRunning,
		})
		return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "task queued"}}}, nil
	}
	r.once.Do(func() { close(r.started) })
	<-ctx.Done()
	return TurnResult{}, ctx.Err()
}

func TestTaskReassignedOnMemberRemoval(t *testing.T) {
	runner := &taskNotifierRunner{started: make(chan struct{})}
	rec := &eventRecorder{}
	a, err := Init(Config{Runner: runner}, rec.sink)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	// 第一轮由 reviewer(p2) 发言，任务归属 p2。
	first := Text("start task")
	first.Mentions = []string{"reviewer"}
	if _, err := c.Send(first); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.Idle && len(s.Tasks) == 1 &&
			s.Tasks[0].Participant == "p2" && s.Tasks[0].Status == TaskRunning
	})

	// 第二轮由 planner(p1) 发言并在 turn 内阻塞；此时移除空闲成员 p2。
	second := Text("keep going")
	second.Mentions = []string{"planner"}
	if _, err := c.Send(second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start second turn")
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn != "" && s.Turns[len(s.Turns)-1].Participant == "p1"
	})

	if _, err := c.RemoveParticipant("p2"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Tasks) == 1 && s.Tasks[0].Participant == "p1"
	})
	if s := c.Snapshot(); len(s.Tasks) != 1 || s.Tasks[0].Status != TaskRunning {
		t.Fatalf("task after reassign = %+v", s.Tasks)
	}

	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	ev, ok := rec.first(EventTaskReassigned)
	if !ok {
		t.Fatalf("missing task_reassigned event: %+v", rec.snapshot())
	}
	p, ok := ev.Data.(TaskReassigned)
	if !ok || p.TaskID != "task_x" || p.From != "p2" || p.To != "p1" {
		t.Fatalf("task_reassigned payload = %#v", ev.Data)
	}
	if !rec.has(EventTaskUpdated) {
		t.Fatal("missing task_updated after reassign")
	}

	// 收口：取消阻塞中的 turn。
	if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })
}

func TestTaskCancelledWhenLastMemberRemoved(t *testing.T) {
	runner := &taskNotifierRunner{started: make(chan struct{})}
	rec := &eventRecorder{}
	a, err := Init(Config{Runner: runner}, rec.sink)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.Idle && len(s.Tasks) == 1 && s.Tasks[0].Participant == "p1"
	})

	if _, err := c.RemoveParticipant("p1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Chat.Members) == 0 && len(s.Tasks) == 1 &&
			s.Tasks[0].Status == TaskCancelled && s.Tasks[0].Error == "member_removed"
	})
	if got := c.State().Status; got != ChatEmpty {
		t.Fatalf("chat status = %s", got)
	}

	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec.has(EventTaskReassigned) {
		t.Fatal("task must not be reassigned when no members remain")
	}
	if !hasSystemMessage(c.Snapshot().Messages, "会话已无成员") {
		t.Fatalf("missing empty-chat system message: %+v", c.Snapshot().Messages)
	}
}

// ── P5.1 GroupPolicy 纯决策 ──────────────────────────────────────────

func TestDefaultGroupPolicyPureAndDeterministic(t *testing.T) {
	targets := []Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
		{Agent: "writer", Role: "writer"},
	}
	p := DefaultGroupPolicy()

	cases := []struct {
		name string
		in   GroupState
		want GroupDecision
	}{
		{"rr start", GroupState{Targets: targets, Policy: "round_robin", Cursor: 0}, GroupDecision{0, 1}},
		{"rr wrap", GroupState{Targets: targets, Policy: "round_robin", Cursor: 2}, GroupDecision{2, 3}},
		{"rr next cycle", GroupState{Targets: targets, Policy: "round_robin", Cursor: 3}, GroupDecision{0, 4}},
		{"rr negative cursor", GroupState{Targets: targets, Policy: "", Cursor: -2}, GroupDecision{0, 1}},
		{"mention by agent", GroupState{Targets: targets, Mentions: []string{"reviewer"}, Policy: "round_robin", Cursor: 2}, GroupDecision{1, 2}},
		{"mention by role", GroupState{Targets: targets, Mentions: []string{"writer"}, Policy: "first"}, GroupDecision{2, 0}},
		{"first ignores cursor", GroupState{Targets: targets, Policy: "first", Cursor: 2}, GroupDecision{0, 2}},
		{"mention policy no mention", GroupState{Targets: targets, Policy: "mention", Cursor: 2}, GroupDecision{0, 2}},
		{"single target", GroupState{Targets: targets[:1], Policy: "round_robin", Cursor: 4}, GroupDecision{0, 4}},
		{"empty targets", GroupState{}, GroupDecision{-1, 0}},
	}
	for _, tc := range cases {
		cursorBefore := tc.in.Cursor
		got := p.Next(tc.in)
		if got != tc.want {
			t.Fatalf("%s: Next = %+v, want %+v", tc.name, got, tc.want)
		}
		// 纯函数：重复调用结果一致；输入游标不被改写。
		if again := p.Next(tc.in); again != got {
			t.Fatalf("%s: non-deterministic: %+v vs %+v", tc.name, got, again)
		}
		if tc.in.Cursor != cursorBefore {
			t.Fatalf("%s: policy mutated caller cursor: %d", tc.name, tc.in.Cursor)
		}
	}

	// GroupPolicyFunc(nil) 回退到内置策略；自定义函数只做纯映射。
	var nilFn GroupPolicyFunc
	if got := nilFn.Next(GroupState{Targets: targets, Policy: "round_robin", Cursor: 1}); got != (GroupDecision{1, 2}) {
		t.Fatalf("nil GroupPolicyFunc = %+v", got)
	}
}

func TestGroupPolicyInjectionAndCursorFeedback(t *testing.T) {
	var (
		mu     sync.Mutex
		states []GroupState
	)
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, err := Init(Config{
		Runner: runner,
		GroupPolicy: GroupPolicyFunc(func(s GroupState) GroupDecision {
			mu.Lock()
			states = append(states, s)
			mu.Unlock()
			// 固定发言者 = 第二个目标；NextCursor 故意递增以便验证回填。
			return GroupDecision{Index: 1, NextCursor: s.Cursor + 10}
		}),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory, Group: GroupOptions{Policy: "round_robin"}})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if _, err := c.Send(Text("go")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == i+1 })
	}

	snap := c.Snapshot()
	if len(snap.Turns) != 2 {
		t.Fatalf("turns = %d", len(snap.Turns))
	}
	for i, turn := range snap.Turns {
		if turn.Participant != "p2" {
			t.Fatalf("turn %d participant = %q, want p2", i, turn.Participant)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(states) != 2 {
		t.Fatalf("policy calls = %d, want 2", len(states))
	}
	if len(states[0].Targets) != 2 || states[0].Policy != "round_robin" {
		t.Fatalf("policy input = %+v", states[0])
	}
	if states[0].Cursor != 0 || states[1].Cursor != 10 {
		t.Fatalf("cursor not fed back: %+v", []int{states[0].Cursor, states[1].Cursor})
	}
}

func TestGroupPolicyInvalidIndexFallsBackToFirst(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, err := Init(Config{
		Runner:      runner,
		GroupPolicy: GroupPolicyFunc(func(GroupState) GroupDecision { return GroupDecision{Index: 99, NextCursor: 1} }),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{
		{Agent: "planner"},
		{Agent: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	if got := c.Snapshot().Turns[0].Participant; got != "p1" {
		t.Fatalf("invalid index fallback participant = %q, want p1", got)
	}
}
