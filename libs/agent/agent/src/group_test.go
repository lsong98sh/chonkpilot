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

