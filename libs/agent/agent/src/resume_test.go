package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestResumeUnfinishedTurnAndInbox(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	snap := Snapshot{
		ChatID:   "chat_lost",
		Revision: 1,
		Chat: ChatState{
			ChatID: "chat_lost", Status: ChatBusy, Mode: ChatModeSingle,
			ActiveTurn: "turn_lost", Turns: 1, Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
		Tasks:    []TaskState{{ID: "task_lost", CallID: "call_lost", Status: TaskRunning}},
		Turns: []TurnState{{TurnID: "turn_lost", Status: TurnRunning, Inflight: []ToolCallState{{
			CallID: "call_lost", Phase: ToolWaiting, Interruptible: true,
			Wait: WaitSpec{Kind: WaitResult, Ref: "call_lost"}, CancelMode: CancelCooperativeMode,
		}}}},
		Inbox: []InboxItem{{
			ID: "i_later", ChatID: "chat_lost", Delivery: DeliveryQueueOnly, Status: InboxQueued,
			Message: Message{Role: RoleUser, Text: "later"},
		}},
	}
	if err := store.Tx(context.Background(), scope, "chat_lost", func(tx Tx) error {
		return tx.SaveSnapshot(snap)
	}); err != nil {
		t.Fatal(err)
	}

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_lost", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot()
	if got.Turns[0].Status != TurnInterrupted {
		t.Fatalf("unfinished turn = %s", got.Turns[0].Status)
	}
	if len(got.Turns[0].Inflight) != 1 || got.Turns[0].Inflight[0].CallID != "call_lost" {
		t.Fatalf("pending tool state lost: %+v", got.Turns[0].Inflight)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Status != TaskError {
		t.Fatalf("task projection on resume = %+v", got.Tasks)
	}
	if len(got.Inbox) != 1 || got.Inbox[0].ID != "i_later" {
		t.Fatalf("inbox = %+v", got.Inbox)
	}
	if got.Chat.Status != ChatIdle || got.Chat.ActiveTurn != "" {
		t.Fatalf("restored chat = %+v", got.Chat)
	}
	if got.Idle {
		t.Fatalf("restored chat should not be idle with pending inbox: %+v", got.Chat)
	}
	if n := len(runner.Calls()); n != 0 {
		t.Fatalf("resume auto-ran %d turns", n)
	}

	// 恢复后不自动跑；先清掉旧 inbox，再由用户 Send 才开新轮。
	if _, err := c.InboxDiscard("i_later"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle })
	if _, err := c.Send(Text("continue")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })
	if n := len(runner.Calls()); n != 1 {
		t.Fatalf("runner calls = %d", n)
	}
}

func TestResumeDeletedMemoryChatIsEphemeralGone(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Delete(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("chat loop did not stop")
	}
	if _, err := a.ResumeChat(context.Background(), c.ID()); err != ErrEphemeralGone {
		t.Fatalf("resume = %v, want ErrEphemeralGone", err)
	}
}

func TestResumeRequeuesDeliveredButUnackedInbox(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	snap := Snapshot{
		ChatID: "chat_unacked", Revision: 1,
		Chat: ChatState{ChatID: "chat_unacked", Status: ChatBusy, Mode: ChatModeSingle, ActiveTurn: "t1", Turns: 1,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}}},
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
		Turns:    []TurnState{{TurnID: "t1", Status: TurnRunning}},
		Inbox:    []InboxItem{{ID: "i_delivered", Status: InboxInserted, Delivery: DeliveryInsertOnly, Message: Message{Role: RoleUser, Text: "note"}}},
	}
	if err := store.Tx(context.Background(), scope, "chat_unacked", func(tx Tx) error { return tx.SaveSnapshot(snap) }); err != nil {
		t.Fatal(err)
	}
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_unacked", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	items := c.InboxList("")
	if len(items) != 1 || items[0].Status != InboxQueued {
		t.Fatalf("inbox = %+v", items)
	}
}

// ── P3.8 恢复缺陷：targets 必须进快照 ──────────────────────────────

// TestResumeRestoresTargetsAndMention 覆盖真实恢复缺陷：新运行时 Chat.targets
// 没进快照时，Resume 后 @mention 与 LLM/Thinking/Tools 路由全部丢失（回落
// members[0]）。
func TestResumeRestoresTargetsAndMention(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	planner := Target{Agent: "planner"}
	reviewer := Target{
		Agent:    "reviewer",
		Role:     "r",
		LLM:      LLMRef{Provider: "prov", Model: "m2"},
		Thinking: ThinkingConfig{Effort: "high", Budget: 4096},
		Tools:    ToolSelector{Allow: []string{"search"}, Deny: []string{"shell"}},
	}

	a1, err := Init(Config{Store: store, Runner: NewRecordingRunner(
		TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "planned"}}},
	)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a1.CreateChat([]Target{planner, reviewer}, ChatOptions{Scope: scope, Storage: StorageExternal})
	if err != nil {
		t.Fatal(err)
	}
	first := Text("start")
	first.Mentions = []string{"planner"}
	if _, err := c.Send(first); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	if got := c.Snapshot().Targets; !reflect.DeepEqual(got, []Target{planner, reviewer}) {
		t.Fatalf("live targets = %+v", got)
	}
	id := c.ID()
	if err := a1.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	runner2 := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "reviewed"}}})
	a2, err := Init(Config{Store: store, Runner: runner2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(context.Background(), id, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	snap := c2.Snapshot()
	if !reflect.DeepEqual(snap.Targets, []Target{planner, reviewer}) {
		t.Fatalf("resumed targets = %+v", snap.Targets)
	}
	// 真实磁盘 Store 以 JSON 持久化快照：Target 字段必须可往返。
	raw, err := json.Marshal(snap.Targets)
	if err != nil {
		t.Fatalf("marshal targets: %v", err)
	}
	var roundTrip []Target
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("unmarshal targets: %v", err)
	}
	if !reflect.DeepEqual(roundTrip, snap.Targets) {
		t.Fatalf("targets JSON round-trip = %+v, want %+v", roundTrip, snap.Targets)
	}

	// 群聊 @mention 必须命中 reviewer 对应的 p2，而不是回落 members[0]。
	msg := Text("@reviewer hi")
	msg.Mentions = []string{"reviewer"}
	if _, err := c2.Send(msg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(runner2.Calls()) == 1 && c2.State().Idle })

	calls := runner2.Calls()
	if len(calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(calls))
	}
	snap = c2.Snapshot()
	turn := snap.Turns[len(snap.Turns)-1]
	if turn.Participant != "p2" {
		t.Fatalf("mention routed to %q, want p2", turn.Participant)
	}
	if turn.Actor.Agent != "reviewer" || turn.Actor.Role != "r" {
		t.Fatalf("actor agent/role = %q/%q, want reviewer/r", turn.Actor.Agent, turn.Actor.Role)
	}
	if turn.Actor.LLM != reviewer.LLM {
		t.Fatalf("actor LLM = %+v, want %+v", turn.Actor.LLM, reviewer.LLM)
	}
	if turn.Actor.Thinking != reviewer.Thinking {
		t.Fatalf("actor thinking = %+v, want %+v", turn.Actor.Thinking, reviewer.Thinking)
	}
	if !reflect.DeepEqual(turn.Actor.Tools, reviewer.Tools) {
		t.Fatalf("actor tools = %+v, want %+v", turn.Actor.Tools, reviewer.Tools)
	}
	if !reflect.DeepEqual(calls[0].Actor, turn.Actor) {
		t.Fatalf("runner actor = %+v, turn actor = %+v", calls[0].Actor, turn.Actor)
	}
	env, ok := c2.RequestEnvelope(turn.TurnID)
	if !ok {
		t.Fatalf("request envelope missing for %s", turn.TurnID)
	}
	if env.Model != "m2" || env.Effort != "high" {
		t.Fatalf("envelope model/effort = %q/%q, want m2/high", env.Model, env.Effort)
	}
	if !reflect.DeepEqual(env.Tools, []string{"search"}) {
		t.Fatalf("envelope tools = %+v, want [search]", env.Tools)
	}
	if !reflect.DeepEqual(calls[0].Tools, []string{"search"}) {
		t.Fatalf("runner tools = %+v, want [search]", calls[0].Tools)
	}
}

// TestResumeLegacySnapshotRebuildsTargetsFromMembers：旧快照（P3.8 之前）没有
// targets 字段 → 从 Members 重建最小 Target{Agent, Role}，保证可路由、可发送；
// 恢复后落地的快照随即带完整 targets。
func TestResumeLegacySnapshotRebuildsTargetsFromMembers(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	legacy := Snapshot{
		ChatID: "chat_legacy", Revision: 1,
		Chat: ChatState{
			ChatID: "chat_legacy", Status: ChatIdle, Mode: ChatModeGroup,
			Members: []ParticipantState{
				{ID: "p1", Agent: "planner", Role: "planner", Status: MemberActive},
				{ID: "p2", Agent: "reviewer", Role: "reviewer", Status: MemberActive},
			},
		},
	}
	if err := store.Tx(context.Background(), scope, "chat_legacy", func(tx Tx) error {
		return tx.SaveSnapshot(legacy)
	}); err != nil {
		t.Fatal(err)
	}

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_legacy", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot().Targets
	want := []Target{{Agent: "planner", Role: "planner"}, {Agent: "reviewer", Role: "reviewer"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rebuilt targets = %+v, want %+v", got, want)
	}

	// 降级 targets 仍可路由（不 panic、不回落空参与者）：无 mention 时
	// round_robin 选 p1，actor 用从成员重建的 agent/role。
	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(runner.Calls()) == 1 && c.State().Idle })
	snap := c.Snapshot()
	turn := snap.Turns[len(snap.Turns)-1]
	if turn.Participant != "p1" || turn.Actor.Agent != "planner" || turn.Actor.Role != "planner" {
		t.Fatalf("legacy routing = participant %q actor %+v", turn.Participant, turn.Actor)
	}

	// 写回：resume 之后 Store 里的快照已带完整 targets（长度与 members 对齐）。
	loaded, err := store.LoadChat(context.Background(), scope, "chat_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Snapshot == nil || len(loaded.Snapshot.Targets) != 2 {
		t.Fatalf("persisted targets = %+v", loaded.Snapshot)
	}
}

// TestForkCopiesTargets：Fork 从快照复制 targets（源 Chat 运行期的 AddParticipant
// 不会回写 Agent.meta.targets），且两侧深拷贝隔离、互不影响。
func TestForkCopiesTargets(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "planner"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })

	reviewer := Target{
		Agent:    "reviewer",
		Role:     "reviewer",
		LLM:      LLMRef{Model: "m2"},
		Thinking: ThinkingConfig{Effort: "low"},
		Tools:    ToolSelector{Allow: []string{"search"}},
	}
	if _, err := c.AddParticipant(reviewer); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.Members()) == 2 })
	srcTargets := c.Snapshot().Targets
	if len(srcTargets) != 2 || !reflect.DeepEqual(srcTargets[1], reviewer) {
		t.Fatalf("source targets = %+v", srcTargets)
	}

	forked, err := a.ForkChat(context.Background(), c.ID(), ForkPoint{})
	if err != nil {
		t.Fatal(err)
	}
	if got := forked.Snapshot().Targets; !reflect.DeepEqual(got, srcTargets) {
		t.Fatalf("fork targets = %+v, want %+v", got, srcTargets)
	}

	// 深拷贝：Snapshot() 的副本与内部状态不共享 Tools 切片。
	cloned := forked.Snapshot()
	cloned.Targets[1].Tools.Allow[0] = "mutated"
	if got := forked.Snapshot().Targets[1].Tools.Allow[0]; got != "search" {
		t.Fatalf("cloneSnapshot shared targets tools: %q", got)
	}

	// 修改 fork 成员不影响源。
	if _, err := forked.RemoveParticipant("p2"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(forked.Members()) == 1 })
	if got := forked.Snapshot().Targets; len(got) != 1 || got[0].Agent != "planner" {
		t.Fatalf("fork targets after remove = %+v", got)
	}
	if got := c.Snapshot().Targets; !reflect.DeepEqual(got, srcTargets) {
		t.Fatalf("source targets changed by fork member removal: %+v", got)
	}
	if n := len(c.Members()); n != 2 {
		t.Fatalf("source members = %d, want 2", n)
	}
}
