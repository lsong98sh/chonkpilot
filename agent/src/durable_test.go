package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

// ── 1. 命令编解码 RoundTrip ──────────────────────────────────────────

func normTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// normalizeCommandTimes 抹平 JSON 往返带来的 Location/单调时钟差异，
// 使零值与非零值时间都能用 DeepEqual 比较。
func normalizeCommandTimes(cmd command) {
	switch x := cmd.(type) {
	case *sendCmd:
		x.msg.CreatedAt = normTime(x.msg.CreatedAt)
	case *askCmd:
		x.expires = normTime(x.expires)
	}
}

func TestCommandEncodeDecodeRoundTrip(t *testing.T) {
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sendMsg := Message{
		ID:         "m1",
		Role:       RoleUser,
		Text:       "hello",
		Name:       "alice",
		ToolCalls:  []ToolCall{{ID: "call1", Name: "tool", Arguments: json.RawMessage(`{"a":1}`)}},
		ToolCallID: "call1",
		Delivery:   DeliveryInsertOnly,
		Strict:     true,
		Request: ExecutionRequest{
			Agent:    Opt[AgentRef]{Mode: OptPinned, Value: "a1"},
			LLM:      Opt[LLMRef]{Mode: OptPinned, Value: LLMRef{Provider: "p", Model: "m"}},
			Thinking: Opt[ThinkingConfig]{Mode: OptPinned, Value: ThinkingConfig{Effort: "high", Budget: 10}},
			Role:     Opt[RoleRef]{Mode: OptInherit},
			Tools:    Opt[ToolSelector]{Mode: OptPinned, Value: ToolSelector{Allow: []string{"x"}, Deny: []string{"y"}}},
		},
		Mentions:  []string{"u1", "u2"},
		CreatedAt: fixed,
	}

	cases := []struct {
		name string
		cmd  command
	}{
		{"send-zero", &sendCmd{commandBase: commandBase{ID: "c1", Kind: cmdSend}}},
		{"send-full", &sendCmd{commandBase: commandBase{ID: "c2", Kind: cmdSend}, msg: sendMsg}},
		{"stop-graceful", &stopCmd{commandBase: commandBase{ID: "c3", Kind: cmdStop}}},
		{"stop-immediate", &stopCmd{commandBase: commandBase{ID: "c4", Kind: cmdStop}, mode: StopImmediate}},
		{"resume-turn", &resumeTurnCmd{commandBase: commandBase{ID: "c5", Kind: cmdResumeTurn}, turnID: "turn_1"}},
		{"retry", &retryCmd{commandBase: commandBase{ID: "c6", Kind: cmdRetry}, turnID: "turn_2", actor: Actor{
			Agent: "a2", LLM: LLMRef{Model: "m2"}, Thinking: ThinkingConfig{Effort: "low"},
			Role: "r", Tools: ToolSelector{Allow: []string{"t"}}, ModelPolicy: "auto",
		}}},
		{"inbox-promote", &inboxCmd{commandBase: commandBase{ID: "c7", Kind: cmdInboxPromote}, ids: []string{"i1", "i2"}}},
		{"inbox-discard", &inboxCmd{commandBase: commandBase{ID: "c8", Kind: cmdInboxDiscard}, itemID: "i3"}},
		{"inbox-revert", &inboxCmd{commandBase: commandBase{ID: "c9", Kind: cmdInboxRevert}, itemID: "i4"}},
		{"inbox-update", &inboxCmd{commandBase: commandBase{ID: "c10", Kind: cmdInboxUpdate}, itemID: "i5", text: "edited"}},
		{"tool-detach", &toolCmd{commandBase: commandBase{ID: "c11", Kind: cmdToolDetach}, turnID: "t1", callID: "c1"}},
		{"tool-cancel", &toolCmd{commandBase: commandBase{ID: "c12", Kind: cmdToolCancel}, turnID: "t2", callID: "c2", mode: CancelAbortMode}},
		{"tool-result", &toolResultCmd{commandBase: commandBase{ID: "c13", Kind: cmdToolResult}, turnID: "t3", callID: "c3", content: `{"ok":true}`, isError: true}},
		{"task-cancel", &taskCmd{commandBase: commandBase{ID: "c14", Kind: cmdTaskCancel}, taskID: "task1"}},
		{"ask-open", &askCmd{commandBase: commandBase{ID: "c15", Kind: cmdAskOpen}, askID: "ask1", callID: "call1", question: "yes?", expires: fixed, autoAnswer: "auto"}},
		{"ask-answer", &askCmd{commandBase: commandBase{ID: "c16", Kind: cmdAskAnswer}, askID: "ask2", text: "yes"}},
		{"ask-cancel", &askCmd{commandBase: commandBase{ID: "c17", Kind: cmdAskCancel}, askID: "ask3"}},
		{"member-add", &memberCmd{commandBase: commandBase{ID: "c18", Kind: cmdAddMember}, target: Target{
			Agent: "a3", Role: "r3", LLM: LLMRef{Provider: "p3", Model: "m3"},
			Thinking: ThinkingConfig{Effort: "medium"}, Tools: ToolSelector{Allow: []string{"z"}},
		}, memberOpts: memberOptions{Transcript: TranscriptSummary}}},
		{"member-remove", &memberCmd{commandBase: commandBase{ID: "c19", Kind: cmdRemoveMember}, memberID: "p2"}},
		{"member-update", &memberCmd{commandBase: commandBase{ID: "c20", Kind: cmdUpdateMember}, memberID: "p3", patch: ParticipantPatch{
			Agent: ptrAgent("a4"), Role: ptrRole("r4"), LLM: ptrLLM(LLMRef{Model: "m4"}),
			Tools: &ToolSelector{Deny: []string{"bad"}}, Name: ptrString("bob"),
		}}},
		{"archive", &lifecycleCmd{commandBase: commandBase{ID: "c21", Kind: cmdArchive}}},
		{"delete", &lifecycleCmd{commandBase: commandBase{ID: "c22", Kind: cmdDelete}}},
		{"artifact-put", &artifactCmd{
			commandBase: commandBase{ID: "c23", Kind: cmdArtifactPut},
			name:        "report.md", uri: "file:///out/report.md", size: 128, sha256: "abc123",
			meta: map[string]string{"mime": "text/markdown"},
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantKind := string(tc.cmd.kind())
			kind, payload, err := encodeCommand(tc.cmd)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if kind != wantKind {
				t.Fatalf("kind = %q, want %q", kind, wantKind)
			}
			got, err := decodeCommand(kind, payload)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if reflect.TypeOf(got) != reflect.TypeOf(tc.cmd) {
				t.Fatalf("decoded type = %T, want %T", got, tc.cmd)
			}
			if dc, ok := got.(durableCommand); ok {
				dc.setCommandID(tc.cmd.commandID())
				dc.setDurableID("")
			}
			normalizeCommandTimes(tc.cmd)
			normalizeCommandTimes(got)
			if !reflect.DeepEqual(got, tc.cmd) {
				t.Fatalf("roundtrip mismatch:\n got = %#v\nwant = %#v", got, tc.cmd)
			}
		})
	}
}

func ptrAgent(v AgentRef) *AgentRef { return &v }
func ptrRole(v RoleRef) *RoleRef    { return &v }
func ptrLLM(v LLMRef) *LLMRef       { return &v }
func ptrString(v string) *string    { return &v }

func TestEncodeCommandInternalIsNotDurable(t *testing.T) {
	internal := []command{
		&turnDoneCmd{commandBase: commandBase{ID: "d1", Kind: cmdTurnDone}},
		&turnUpdateCmd{commandBase: commandBase{ID: "u1", Kind: cmdTurnUpdate}},
		&taskPollCmd{commandBase: commandBase{ID: "p1", Kind: cmdTaskPoll}},
		&taskPollDoneCmd{commandBase: commandBase{ID: "p2", Kind: cmdTaskPollDone}},
		&askCmd{commandBase: commandBase{ID: "at1", Kind: cmdAskTimeout}, askID: "a1"},
	}
	for _, cmd := range internal {
		if _, _, err := encodeCommand(cmd); !errors.Is(err, errNotDurable) {
			t.Fatalf("%T encode err = %v, want errNotDurable", cmd, err)
		}
	}
	if _, err := decodeCommand("nope", json.RawMessage(`{}`)); err == nil {
		t.Fatal("decode unknown kind should error")
	}
}

// ── 2. MemoryStore 命令日志 ──────────────────────────────────────────

func TestMemoryStoreCommandLog(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	rec := func(id, kind, payload string) CommandRecord {
		return CommandRecord{ID: id, ChatID: "chat1", Kind: kind, Payload: json.RawMessage(payload), CreatedAt: time.Unix(1, 0).UTC()}
	}

	if recs, err := store.LoadCommands(ctx, scope, "chat1"); err != nil || recs != nil {
		t.Fatalf("empty LoadCommands = %v, %v", recs, err)
	}
	if err := store.AppendCommand(ctx, scope, "chat1", rec("cmd_1", "send", `{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCommand(ctx, scope, "chat1", rec("cmd_2", "stop", `{"b":2}`)); err != nil {
		t.Fatal(err)
	}
	// 同 ID 重复 append 幂等：不重复排队、不覆盖原始载荷。
	if err := store.AppendCommand(ctx, scope, "chat1", rec("cmd_1", "send", `{"a":999}`)); err != nil {
		t.Fatal(err)
	}

	recs, err := store.LoadCommands(ctx, scope, "chat1")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].ID != "cmd_1" || recs[1].ID != "cmd_2" {
		t.Fatalf("order = %+v", recs)
	}
	if string(recs[0].Payload) != `{"a":1}` {
		t.Fatalf("duplicate overwrote payload: %s", recs[0].Payload)
	}

	// Load 返回副本：外部修改不穿透 Store。
	recs[0].Payload[2] = 'X'
	again, _ := store.LoadCommands(ctx, scope, "chat1")
	if string(again[0].Payload) != `{"a":1}` {
		t.Fatalf("LoadCommands not isolated: %s", again[0].Payload)
	}

	// Tx 的 clone/commit 必须保留命令日志（不与事件日志混用）。
	if err := store.Tx(ctx, scope, "chat1", func(Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if after, _ := store.LoadCommands(ctx, scope, "chat1"); len(after) != 2 {
		t.Fatalf("commands lost after Tx clone: %+v", after)
	}

	// Remove 幂等；不存在也成功。
	if err := store.RemoveCommand(ctx, scope, "chat1", "cmd_1"); err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveCommand(ctx, scope, "chat1", "cmd_1"); err != nil {
		t.Fatalf("remove missing = %v", err)
	}
	recs, _ = store.LoadCommands(ctx, scope, "chat1")
	if len(recs) != 1 || recs[0].ID != "cmd_2" {
		t.Fatalf("after remove = %+v", recs)
	}

	// scope / chat 隔离。
	other := Scope{Tenant: "t2"}
	if got, _ := store.LoadCommands(ctx, other, "chat1"); got != nil {
		t.Fatalf("scope isolation broken: %+v", got)
	}
	if got, _ := store.LoadCommands(ctx, scope, "chat2"); got != nil {
		t.Fatalf("chat isolation broken: %+v", got)
	}
	if err := store.AppendCommand(ctx, other, "chat1", rec("cmd_x", "send", `{}`)); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.LoadCommands(ctx, scope, "chat1"); len(got) != 1 {
		t.Fatalf("cross-scope append leaked: %+v", got)
	}
}

// ── 3. resume 重放已 accepted 的 send ────────────────────────────────

func TestResumeReplaysAcceptedSend(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	a1, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := a1.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	id := c1.ID()
	if err := a1.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	msg := Message{ID: "m_saved", Role: RoleUser, Text: "replay me", Delivery: DeliveryAuto, CreatedAt: time.Unix(10, 0).UTC()}
	kind, payload, err := encodeCommand(&sendCmd{commandBase: commandBase{ID: "cmd_saved", Kind: cmdSend}, msg: msg})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCommand(ctx, scope, id, CommandRecord{
		ID: "cmd_saved", ChatID: id, Kind: kind, Payload: payload, CreatedAt: time.Unix(10, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{ID: "m_reply", Role: RoleAssistant, Text: "ok"}}})
	a2, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())

	c2, err := a2.ResumeChat(ctx, id, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		st := c2.State()
		return st.Turns == 1 && st.Idle
	})

	calls := runner.Calls()
	if len(calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(calls))
	}
	if !messagesContain(calls[0].Messages, "m_saved", "replay me") {
		t.Fatalf("runner request missing replayed message: %+v", calls[0].Messages)
	}
	snap := c2.Snapshot()
	if !messagesContain(snap.Messages, "m_saved", "replay me") {
		t.Fatalf("history missing replayed message: %+v", snap.Messages)
	}
	if !messagesContain(snap.Messages, "m_reply", "ok") {
		t.Fatalf("history missing assistant reply: %+v", snap.Messages)
	}
	waitFor(t, time.Second, func() bool {
		recs, _ := store.LoadCommands(ctx, scope, id)
		return len(recs) == 0
	})
}

func messagesContain(msgs []Message, id, text string) bool {
	for _, m := range msgs {
		if id != "" && m.ID == id && m.Text == text {
			return true
		}
		if id == "" && m.Text == text {
			return true
		}
	}
	return false
}

// ── 4. 已消费的 send 重放不重复开轮 ─────────────────────────────────

func TestResumeReplaySendDuplicateDoesNotDoubleRun(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	chatID := "chat_dup"

	snap := Snapshot{
		ChatID:   chatID,
		Revision: 1,
		Chat: ChatState{
			ChatID: chatID, Status: ChatIdle, Mode: ChatModeSingle,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{{ID: "m_dup", Role: RoleUser, Text: "already consumed", Delivery: DeliveryAuto}},
	}
	if err := store.Tx(ctx, scope, chatID, func(tx Tx) error { return tx.SaveSnapshot(snap) }); err != nil {
		t.Fatal(err)
	}

	kind, payload, err := encodeCommand(&sendCmd{
		commandBase: commandBase{ID: "cmd_dup", Kind: cmdSend},
		msg:         Message{ID: "m_dup", Role: RoleUser, Text: "already consumed", Delivery: DeliveryAuto},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCommand(ctx, scope, chatID, CommandRecord{
		ID: "cmd_dup", ChatID: chatID, Kind: kind, Payload: payload, CreatedAt: time.Unix(1, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "should not run"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.ResumeChat(ctx, chatID, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		recs, _ := store.LoadCommands(ctx, scope, chatID)
		return len(recs) == 0
	})
	if n := len(runner.Calls()); n != 0 {
		t.Fatalf("duplicate replay ran %d turns", n)
	}
	got := c.Snapshot()
	if got.Chat.Turns != 0 {
		t.Fatalf("turns = %d, want 0", got.Chat.Turns)
	}
	if len(got.Inbox) != 0 {
		t.Fatalf("inbox = %+v, want empty", got.Inbox)
	}
	if n := len(got.Messages); n != 1 {
		t.Fatalf("messages = %d, want 1 (no duplicate)", n)
	}
}

// ── 5. Store 写失败 → 拒绝且不入 mailbox ────────────────────────────

type appendFailStore struct {
	*MemoryStore
	err error
}

func (s *appendFailStore) AppendCommand(context.Context, Scope, string, CommandRecord) error {
	return s.err
}

func TestEnqueueStoreFailureRejectsWithoutMailbox(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("append failed")
	store := &appendFailStore{MemoryStore: NewMemoryStore(), err: boom}
	scope := Scope{Tenant: "t"}

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}

	r, err := c.Send(Text("must not run"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Accepted || r.Code != CodeStoreFailure {
		t.Fatalf("receipt = %+v, want rejected CodeStoreFailure", r)
	}
	if r.CommandID == "" {
		t.Fatalf("receipt missing command id: %+v", r)
	}
	// 拒绝的命令不得进入 mailbox：不会产生 turn 或 inbox。
	if st := c.State(); st.Turns != 0 || st.Inbox != 0 {
		t.Fatalf("chat state after reject = %+v", st)
	}
	if items := c.InboxList(""); len(items) != 0 {
		t.Fatalf("inbox after reject = %+v", items)
	}
	if recs, _ := store.LoadCommands(ctx, scope, c.ID()); recs != nil {
		t.Fatalf("rejected command left a splice row: %+v", recs)
	}
}

// ── 6. 普通 Store 自动关闭 durable mailbox ──────────────────────────

// plainStore 只实现 Store 的两个方法，刻意不实现 CommandStore。
type plainStore struct {
	mem *MemoryStore
}

var _ Store = (*plainStore)(nil)

func (p *plainStore) LoadChat(ctx context.Context, scope Scope, chatID string) (LoadedChat, error) {
	return p.mem.LoadChat(ctx, scope, chatID)
}

func (p *plainStore) Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error {
	return p.mem.Tx(ctx, scope, chatID, fn)
}

func TestDurableDisabledForPlainStore(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryStore()
	store := &plainStore{mem: mem}
	scope := Scope{Tenant: "t"}

	if _, ok := any(store).(CommandStore); ok {
		t.Fatal("plainStore unexpectedly implements CommandStore")
	}

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}

	r, err := c.Send(Text("plain send"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Accepted {
		t.Fatalf("send rejected: %+v", r)
	}
	waitFor(t, time.Second, func() bool {
		st := c.State()
		return st.Turns == 1 && st.Idle
	})
	if n := len(runner.Calls()); n != 1 {
		t.Fatalf("runner calls = %d, want 1", n)
	}
	if recs, _ := mem.LoadCommands(ctx, scope, c.ID()); recs != nil {
		t.Fatalf("plain store produced command log: %+v", recs)
	}
}

// ── 7. Delete 清空命令日志 ──────────────────────────────────────────

func TestDeleteClearsCommandLog(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	chatID := c.ID()

	// 模拟崩溃前遗留的 splice 行（未经过本进程 loop）。
	for _, id := range []string{"stale_1", "stale_2"} {
		if err := store.AppendCommand(ctx, scope, chatID, CommandRecord{
			ID: id, ChatID: chatID, Kind: string(cmdSend), Payload: json.RawMessage(`{}`), CreatedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	r, err := c.Delete()
	if err != nil {
		t.Fatal(err)
	}
	if !r.Accepted {
		t.Fatalf("delete rejected: %+v", r)
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("chat loop did not stop after delete")
	}
	recs, err := store.LoadCommands(ctx, scope, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("command log after delete = %+v, want empty", recs)
	}
}
