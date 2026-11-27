// 本文件覆盖 P3.8 / G18：成员上下文交接（TranscriptPolicy）、移除时任务
// 处理策略（ReassignPolicy），以及移除当前发言者时在安全点停轮。
package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── 断言辅助 ────────────────────────────────────────────────────────

func messageTexts(msgs []Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Text
	}
	return out
}

func containsText(msgs []Message, text string) bool {
	for _, m := range msgs {
		if m.Text == text {
			return true
		}
	}
	return false
}

func countRole(msgs []Message, role Role) int {
	n := 0
	for _, m := range msgs {
		if m.Role == role {
			n++
		}
	}
	return n
}

// runSingleTurnAndJoin 在单聊里跑一轮（user+assistant），随后按策略加入
// reviewer 成员，返回 chat 与 runner。
func runSingleTurnAndJoin(t *testing.T, joinOpts ...MemberOption) (*Chat, *RecordingRunner) {
	t.Helper()
	runner := NewRecordingRunner(
		TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "first reply"}}},
		TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "joined reply"}}},
	)
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return c.State().Idle && c.State().Turns == 1 && len(c.Snapshot().Messages) == 2
	})
	opts := append([]MemberOption{WithTranscript(TranscriptFromNow)}, joinOpts...)
	if _, err := c.AddParticipant(Target{Agent: "reviewer", Role: "reviewer"}, opts...); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Chat.Members) == 2 && s.Chat.Mode == ChatModeGroup
	})
	return c, runner
}

func sendToReviewer(t *testing.T, c *Chat, text string) {
	t.Helper()
	msg := Text(text)
	msg.Mentions = []string{"reviewer"}
	if _, err := c.Send(msg); err != nil {
		t.Fatal(err)
	}
}

// ── TranscriptPolicy ────────────────────────────────────────────────

func TestTranscriptFromNowFiltersHistory(t *testing.T) {
	c, runner := runSingleTurnAndJoin(t, WithTranscript(TranscriptFromNow))
	sendToReviewer(t, c, "after join")
	waitFor(t, 2*time.Second, func() bool {
		return len(runner.Calls()) == 2 && c.State().Idle
	})

	got := runner.Calls()[1].Messages
	if containsText(got, "hello") || containsText(got, "first reply") {
		t.Fatalf("from_now leaked pre-join history: %v", messageTexts(got))
	}
	if !containsText(got, "after join") {
		t.Fatalf("missing new user message: %v", messageTexts(got))
	}
	if countRole(got, RoleUser) != 1 {
		t.Fatalf("user messages = %d, want 1: %v", countRole(got, RoleUser), messageTexts(got))
	}
	// 加入通知是加入后 append 的系统消息，允许出现在切片里。
	if !hasSystemMessage(got, "reviewer", "加入会话") {
		t.Fatalf("missing post-join member notice: %v", messageTexts(got))
	}
	// 请求头按成员视角冻结：MessageCount 与切片长度一致。
	s := c.Snapshot()
	if req := s.Turns[len(s.Turns)-1].Request; req == nil || req.MessageCount != len(got) {
		t.Fatalf("request envelope = %+v, want message_count=%d", req, len(got))
	}
}

func TestTranscriptFullKeepsHistory(t *testing.T) {
	c, runner := runSingleTurnAndJoin(t, WithTranscript(TranscriptFull))
	sendToReviewer(t, c, "after join")
	waitFor(t, 2*time.Second, func() bool {
		return len(runner.Calls()) == 2 && c.State().Idle
	})

	got := runner.Calls()[1].Messages
	if !containsText(got, "hello") || !containsText(got, "first reply") {
		t.Fatalf("full transcript lost history: %v", messageTexts(got))
	}
	if !containsText(got, "after join") {
		t.Fatalf("missing new user message: %v", messageTexts(got))
	}
}

func TestTranscriptSummaryUsesSummaryAndPostJoin(t *testing.T) {
	c, runner := runSingleTurnAndJoin(t, WithTranscript(TranscriptSummary), WithTranscriptSummary("要点"))
	sendToReviewer(t, c, "after join")
	waitFor(t, 2*time.Second, func() bool {
		return len(runner.Calls()) == 2 && c.State().Idle
	})

	got := runner.Calls()[1].Messages
	if len(got) == 0 || got[0].Role != RoleSystem || !strings.Contains(got[0].Text, "历史摘要：要点") {
		t.Fatalf("summary context head = %#v", got)
	}
	if containsText(got, "hello") || containsText(got, "first reply") {
		t.Fatalf("summary leaked pre-join history: %v", messageTexts(got))
	}
	if !containsText(got, "after join") {
		t.Fatalf("missing post-join message: %v", messageTexts(got))
	}
}

func TestTranscriptSummaryEmptyUsesPlaceholder(t *testing.T) {
	c, runner := runSingleTurnAndJoin(t, WithTranscript(TranscriptSummary))
	sendToReviewer(t, c, "after join")
	waitFor(t, 2*time.Second, func() bool {
		return len(runner.Calls()) == 2 && c.State().Idle
	})

	got := runner.Calls()[1].Messages
	if len(got) == 0 || !strings.Contains(got[0].Text, "历史摘要：（无）") {
		t.Fatalf("empty summary placeholder missing: %#v", got)
	}
}

func TestTranscriptPolicyPersistsAcrossResume(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	runner1 := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "first reply"}}})
	a1, err := Init(Config{Store: store, Runner: runner1}, nil)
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
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	if _, err := c.AddParticipant(Target{Agent: "reviewer", Role: "reviewer"}, WithTranscript(TranscriptFromNow)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.Members()) == 2 })
	id := c.ID()
	if err := a1.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	runner2 := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "after resume"}}})
	a2, err := Init(Config{Store: store, Runner: runner2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(context.Background(), id, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	// 成员策略与加入位置（len(messages)=2：user+assistant）随快照保留。
	snap := c2.Snapshot()
	if len(snap.Chat.Members) != 2 {
		t.Fatalf("resumed members = %+v", snap.Chat.Members)
	}
	p2 := snap.Chat.Members[1]
	if p2.Transcript != TranscriptFromNow || p2.JoinedMessage != 2 {
		t.Fatalf("resumed transcript = %+v", p2)
	}

	// Resume 恢复 targets（快照权威）后，群聊用 @mention 定位成员；验证其
	// from_now 边界仍从加入点起算。
	msg := Text("after resume again")
	msg.Mentions = []string{"reviewer"}
	if _, err := c2.Send(msg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return len(runner2.Calls()) == 1 && c2.State().Idle
	})
	got := runner2.Calls()[0].Messages
	if containsText(got, "hello") || containsText(got, "first reply") {
		t.Fatalf("resume lost from_now boundary: %v", messageTexts(got))
	}
	if !containsText(got, "after resume again") {
		t.Fatalf("missing post-resume message: %v", messageTexts(got))
	}
}

// ── ReassignPolicy ──────────────────────────────────────────────────

// taskOwnerChat 构造一个 2 人群聊，先用第一轮让 p1 名下有 running task。
func taskOwnerChat(t *testing.T) (*Chat, *eventRecorder, *taskNotifierRunner) {
	t.Helper()
	runner := &taskNotifierRunner{started: make(chan struct{})}
	rec := &eventRecorder{}
	a, err := Init(Config{Runner: runner}, rec.sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.CreateChat([]Target{
		{Agent: "planner", Role: "planner"},
		{Agent: "reviewer", Role: "reviewer"},
	}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	first := Text("start task")
	first.Mentions = []string{"planner"}
	if _, err := c.Send(first); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.Idle && len(s.Tasks) == 1 && s.Tasks[0].Participant == "p1" && s.Tasks[0].Status == TaskRunning
	})
	return c, rec, runner
}

func TestReassignPolicyDetach(t *testing.T) {
	c, rec, _ := taskOwnerChat(t)
	before := c.Snapshot().Tasks[0]

	if _, err := c.RemoveParticipant("p1", WithReassignPolicy(ReassignDetach)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Chat.Members) == 1 && len(s.Tasks) == 1 && s.Tasks[0].Status == TaskDetached
	})
	st := c.Snapshot().Tasks[0]
	if st.Error != "" {
		t.Fatalf("detached task error = %q, want empty", st.Error)
	}
	if st.Participant != "p1" {
		t.Fatalf("detached task owner = %q, want p1 (no transfer)", st.Participant)
	}
	if st.CallID != before.CallID || st.TurnID != before.TurnID {
		t.Fatalf("detached task lost call/turn: %+v, want call=%s turn=%s", st, before.CallID, before.TurnID)
	}

	if err := a_flush(t, c); err != nil {
		t.Fatal(err)
	}
	if rec.has(EventTaskReassigned) {
		t.Fatalf("detach must not emit task_reassigned: %+v", rec.snapshot())
	}
	if !rec.has(EventTaskUpdated) {
		t.Fatal("missing task_updated for detached task")
	}
}

func TestReassignPolicyCancel(t *testing.T) {
	c, rec, _ := taskOwnerChat(t)
	if _, err := c.RemoveParticipant("p1", WithReassignPolicy(ReassignCancel)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Chat.Members) == 1 && len(s.Tasks) == 1 && s.Tasks[0].Status == TaskCancelled
	})
	if got := c.Snapshot().Tasks[0].Error; got != "member_removed" {
		t.Fatalf("cancelled task error = %q, want member_removed", got)
	}
	if err := a_flush(t, c); err != nil {
		t.Fatal(err)
	}
	if rec.has(EventTaskReassigned) {
		t.Fatalf("cancel must not emit task_reassigned: %+v", rec.snapshot())
	}
	if !rec.has(EventTaskUpdated) {
		t.Fatal("missing task_updated for cancelled task")
	}
}

// 移除时的 opts 优先于成员加入时记录的策略。
func TestReassignPolicyRemoveOverride(t *testing.T) {
	runner := &taskNotifierRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "planner", Role: "planner"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	// p2 加入时记录 detach；移除时显式覆盖为 cancel。
	if _, err := c.AddParticipant(Target{Agent: "reviewer", Role: "reviewer"}, WithReassignPolicy(ReassignDetach)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.Members()) == 2 })

	first := Text("start task")
	first.Mentions = []string{"reviewer"}
	if _, err := c.Send(first); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.Idle && len(s.Tasks) == 1 && s.Tasks[0].Participant == "p2" &&
			s.Tasks[0].Status == TaskRunning
	})

	if _, err := c.RemoveParticipant("p2", WithReassignPolicy(ReassignCancel)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Tasks) == 1 && s.Tasks[0].Status == TaskCancelled
	})
	if got := c.Snapshot().Tasks[0].Error; got != "member_removed" {
		t.Fatalf("override did not win: error = %q, want member_removed", got)
	}
}

// ── 移除当前发言者：安全点停轮 ──────────────────────────────────────

// safePointSpeakerRunner 首轮上报 StepRunning 后阻塞到 stepDone，再上报
// StepComplete（安全点）并等 ctx 取消；后续轮立即完成。
type safePointSpeakerRunner struct {
	mu       sync.Mutex
	calls    int
	started  chan struct{}
	stepDone chan struct{}
	once     sync.Once
}

func (r *safePointSpeakerRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()
	if n == 1 {
		r.once.Do(func() { close(r.started) })
		req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StepState{Index: 0, Status: StepRunning}})
		select {
		case <-r.stepDone:
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		}
		req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StepState{Index: 0, Status: StepComplete}})
		<-ctx.Done()
		return TurnResult{}, ctx.Err()
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func TestRemoveActiveSpeakerStopsAtSafePoint(t *testing.T) {
	runner := &safePointSpeakerRunner{started: make(chan struct{}), stepDone: make(chan struct{})}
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

	first := Text("start")
	first.Mentions = []string{"planner"}
	if _, err := c.Send(first); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && s.Turns[0].Participant == "p1" &&
			len(s.Turns[0].Steps) == 1 && s.Turns[0].Steps[0].Status == StepRunning
	})

	if _, err := c.Send(Text("later", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })

	// 移除发言者 p1：此时不在安全点（StepRunning），不得立刻结束/取消。
	if _, err := c.RemoveParticipant("p1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.Members()) == 1 })
	if s := c.Snapshot(); s.Chat.ActiveTurn == "" || terminalTurnStatus(s.Turns[len(s.Turns)-1].Status) {
		t.Fatalf("turn must stay active until safe point: %+v", s.Chat)
	}

	// 到达安全点（StepComplete）后停轮。
	close(runner.stepDone)
	waitFor(t, 2*time.Second, func() bool { return c.Snapshot().Chat.ActiveTurn == "" })

	s := c.Snapshot()
	last := s.Turns[len(s.Turns)-1]
	if last.Status != TurnInterrupted {
		t.Fatalf("turn status = %s, want %s", last.Status, TurnInterrupted)
	}
	if last.Error != "member_removed" {
		t.Fatalf("turn reason = %q, want member_removed", last.Error)
	}
	if memberStatus(s.Chat.Members, "p1") != "" {
		t.Fatalf("removed member still present: %+v", s.Chat.Members)
	}
	if memberStatus(s.Chat.Members, "p2") != MemberActive {
		t.Fatalf("remaining member status = %s, want active", memberStatus(s.Chat.Members, "p2"))
	}
	if got := len(c.InboxList(InboxQueued)); got != 1 {
		t.Fatalf("queued = %d, want 1 (preserved)", got)
	}

	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	ev, ok := rec.first(EventTurnInterrupted)
	if !ok {
		t.Fatalf("missing turn_interrupted: %+v", rec.snapshot())
	}
	if data, ok := ev.Data.(map[string]any); !ok || data["error"] != "member_removed" {
		t.Fatalf("turn_interrupted payload = %#v", ev.Data)
	}

	// 剩余成员可继续：新 Send 由 p2 发言，随后消费保留的 queued。
	if _, err := c.Send(Text("continue")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })
	s = c.Snapshot()
	if len(s.Turns) != 3 {
		t.Fatalf("turns = %d, want 3 (new + preserved queued)", len(s.Turns))
	}
	for _, turn := range s.Turns[1:] {
		if turn.Participant != "p2" {
			t.Fatalf("follow-up turn participant = %q, want p2", turn.Participant)
		}
	}
	if s.Chat.Mode != ChatModeSingle {
		t.Fatalf("mode = %s, want single after removing one of two", s.Chat.Mode)
	}
}

// ── UpdateParticipant 的 transcript patch ──────────────────────────

func TestMemberUpdateTranscriptPatch(t *testing.T) {
	c, runner := runSingleTurnAndJoin(t, WithTranscript(TranscriptFromNow))

	policy := TranscriptSummary
	summary := "PG 要点"
	if _, err := c.UpdateParticipant("p2", ParticipantPatch{
		Transcript:        &policy,
		TranscriptSummary: &summary,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		ms := c.Members()
		return len(ms) == 2 && ms[1].Transcript == TranscriptSummary && ms[1].TranscriptSummary == "PG 要点"
	})

	sendToReviewer(t, c, "after patch")
	waitFor(t, 2*time.Second, func() bool {
		return len(runner.Calls()) == 2 && c.State().Idle
	})
	got := runner.Calls()[1].Messages
	if len(got) == 0 || got[0].Role != RoleSystem || !strings.Contains(got[0].Text, "历史摘要：PG 要点") {
		t.Fatalf("patch did not take effect next turn: %#v", got)
	}
	if containsText(got, "hello") {
		t.Fatalf("patched summary leaked pre-join history: %v", messageTexts(got))
	}
}

// a_flush 是 FlushEvents 的测试包装（需要 Agent 句柄，从 Chat 侧不可达），
// 这里通过 Chat 所在 Agent 的公开事件队列刷新。
func a_flush(t *testing.T, c *Chat) error {
	t.Helper()
	return c.a.FlushEvents(context.Background())
}
