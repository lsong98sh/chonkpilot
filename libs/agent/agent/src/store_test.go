package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func msTestLoad(t *testing.T, st *MemoryStore, scope Scope, chatID string) LoadedChat {
	t.Helper()
	lc, err := st.LoadChat(context.Background(), scope, chatID)
	if err != nil {
		t.Fatalf("LoadChat(%q): %v", chatID, err)
	}
	return lc
}

// msTestTurn 直接读取进程内 turns 表；LoadedChat 不暴露 turns。
func msTestTurn(t *testing.T, st *MemoryStore, scope Scope, chatID, turnID string) (TurnRow, bool) {
	t.Helper()
	st.mu.RLock()
	defer st.mu.RUnlock()
	rec := st.chats[memChatKey{scope: scope, chatID: chatID}]
	if rec == nil {
		return TurnRow{}, false
	}
	row, ok := rec.turnRows[turnID]
	return row, ok
}

func msTestInboxIDs(lc LoadedChat) []string {
	out := make([]string, len(lc.Inbox))
	for i, it := range lc.Inbox {
		out[i] = it.ID
	}
	return out
}

func TestMemoryStoreLazyCreateAndLoad(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1", Project: "p1", User: "u1"}
	st := NewMemoryStore()

	if _, err := st.LoadChat(ctx, scope, "chat-1"); !errors.Is(err, ErrStoreNotFound) {
		t.Fatalf("LoadChat absent = %v, want ErrStoreNotFound", err)
	}
	if got := st.ChatCount(); got != 0 {
		t.Fatalf("ChatCount = %d, want 0", got)
	}

	// 失败的事务不留下惰性记录。
	boom := errors.New("boom")
	if err := st.Tx(ctx, scope, "chat-1", func(Tx) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Tx error = %v, want boom", err)
	}
	if _, err := st.LoadChat(ctx, scope, "chat-1"); !errors.Is(err, ErrStoreNotFound) {
		t.Fatalf("after failed Tx LoadChat = %v, want ErrStoreNotFound", err)
	}
	if got := st.ChatCount(); got != 0 {
		t.Fatalf("ChatCount after failed Tx = %d, want 0", got)
	}

	// 空事务惰性创建：Status=ChatCreated、revision=0。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if got := tx.Revision(); got != 0 {
			t.Fatalf("new chat Revision = %d, want 0", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("lazy create Tx: %v", err)
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.ChatID != "chat-1" {
		t.Fatalf("ChatID = %q, want chat-1", lc.ChatID)
	}
	if lc.Scope != scope {
		t.Fatalf("Scope = %+v, want %+v", lc.Scope, scope)
	}
	if lc.Status != ChatCreated {
		t.Fatalf("Status = %q, want %q", lc.Status, ChatCreated)
	}
	if lc.Revision != 0 {
		t.Fatalf("Revision = %d, want 0", lc.Revision)
	}
	if len(lc.Events) != 0 {
		t.Fatalf("Events = %d, want 0", len(lc.Events))
	}
	if len(lc.Inbox) != 0 {
		t.Fatalf("Inbox = %d, want 0", len(lc.Inbox))
	}
	if got := st.ChatCount(); got != 1 {
		t.Fatalf("ChatCount = %d, want 1", got)
	}

	// 同一 chatID、不同 Scope 是另一条记录。
	other := Scope{Tenant: "t2", Project: "p1", User: "u1"}
	if err := st.Tx(ctx, other, "chat-1", func(Tx) error { return nil }); err != nil {
		t.Fatalf("other scope Tx: %v", err)
	}
	if got := st.ChatCount(); got != 2 {
		t.Fatalf("ChatCount after other scope = %d, want 2", got)
	}

	// 已存在的 chat 再开事务不会新增记录；nil fn 也不创建。
	if err := st.Tx(ctx, scope, "chat-1", nil); err != nil {
		t.Fatalf("nil fn Tx: %v", err)
	}
	if got := st.ChatCount(); got != 2 {
		t.Fatalf("ChatCount after nil Tx = %d, want 2", got)
	}
}

func TestMemoryStoreAppendEventsAndLoad(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1"}
	st := NewMemoryStore()

	payload := []byte(`{"reason":"seed"}`)
	err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if got := tx.Revision(); got != 0 {
			t.Fatalf("Revision = %d, want 0", got)
		}
		err := tx.AppendEvents(
			StoredEvent{Seq: 1, Type: EventChatCreated, Payload: payload},
			StoredEvent{Seq: 2, Type: EventMessage, TurnID: "turn-1"},
			StoredEvent{Seq: 3, Type: EventTurnStarted, TurnID: "turn-1"},
		)
		if err != nil {
			return err
		}
		if got := tx.Revision(); got != 3 {
			t.Fatalf("Revision after append = %d, want 3", got)
		}
		// 追加后修改调用方缓冲不应影响 Store。
		payload[1] = 'X'
		return nil
	})
	if err != nil {
		t.Fatalf("Tx: %v", err)
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 3 {
		t.Fatalf("Revision = %d, want 3", lc.Revision)
	}
	if len(lc.Events) != 3 {
		t.Fatalf("Events = %d, want 3", len(lc.Events))
	}
	wantTypes := []EventType{EventChatCreated, EventMessage, EventTurnStarted}
	for i, e := range lc.Events {
		if e.Seq != uint64(i+1) {
			t.Fatalf("event %d Seq = %d, want %d", i, e.Seq, i+1)
		}
		if e.Type != wantTypes[i] {
			t.Fatalf("event %d Type = %q, want %q", i, e.Type, wantTypes[i])
		}
	}
	if lc.Events[1].TurnID != "turn-1" {
		t.Fatalf("event 1 TurnID = %q, want turn-1", lc.Events[1].TurnID)
	}
	if got := string(lc.Events[0].Payload); got != `{"reason":"seed"}` {
		t.Fatalf("Payload = %q, want original bytes", got)
	}

	// 空 append 是 no-op。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if got := tx.Revision(); got != 3 {
			t.Fatalf("Revision = %d, want 3", got)
		}
		if err := tx.AppendEvents(); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("empty AppendEvents Tx: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 3 || len(lc.Events) != 3 {
		t.Fatalf("after empty append revision=%d events=%d, want 3/3", lc.Revision, len(lc.Events))
	}

	// 修改已加载的 payload 也不应影响 Store。
	lc.Events[0].Payload[0] = 'Y'
	if got := string(msTestLoad(t, st, scope, "chat-1").Events[0].Payload); got != `{"reason":"seed"}` {
		t.Fatalf("store payload mutated through LoadChat: %q", got)
	}
}

func TestMemoryStoreRevisionConflictRollsBack(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1"}
	st := NewMemoryStore()

	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(
			StoredEvent{Seq: 1, Type: EventChatCreated},
			StoredEvent{Seq: 2, Type: EventChatBusy},
		)
	}); err != nil {
		t.Fatalf("seed Tx: %v", err)
	}

	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		// 期望 3，给 5：冲突。
		err := tx.AppendEvents(StoredEvent{Seq: 5, Type: EventChatIdle})
		if !errors.Is(err, ErrRevisionConflict) {
			t.Fatalf("AppendEvents(seq 5) = %v, want ErrRevisionConflict", err)
		}
		// 事务已标记失败：后续正确编号也不得生效，即便 fn 返回 nil。
		if err := tx.AppendEvents(StoredEvent{Seq: 3, Type: EventChatIdle}); !errors.Is(err, ErrRevisionConflict) {
			t.Fatalf("AppendEvents after conflict = %v, want ErrRevisionConflict", err)
		}
		return nil
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("Tx after conflict = %v, want ErrRevisionConflict", err)
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 2 || len(lc.Events) != 2 {
		t.Fatalf("after conflict revision=%d events=%d, want 2/2", lc.Revision, len(lc.Events))
	}

	// 多事件中有一条不连续：整批都不写。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(
			StoredEvent{Seq: 3, Type: EventMessage},
			StoredEvent{Seq: 5, Type: EventMessage},
		)
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("multi append conflict = %v, want ErrRevisionConflict", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 2 || len(lc.Events) != 2 {
		t.Fatalf("after multi conflict revision=%d events=%d, want 2/2", lc.Revision, len(lc.Events))
	}

	// 新事务用正确 Seq 可以继续推进。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(StoredEvent{Seq: 3, Type: EventChatIdle})
	}); err != nil {
		t.Fatalf("recovery Tx: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 3 || len(lc.Events) != 3 {
		t.Fatalf("after recovery revision=%d events=%d, want 3/3", lc.Revision, len(lc.Events))
	}
	if lc.Events[2].Type != EventChatIdle {
		t.Fatalf("last event Type = %q, want %q", lc.Events[2].Type, EventChatIdle)
	}
}

func TestMemoryStoreFnErrorRollsBack(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1"}
	st := NewMemoryStore()

	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if err := tx.AppendEvents(StoredEvent{Seq: 1, Type: EventChatCreated}); err != nil {
			return err
		}
		if err := tx.SaveSnapshot(Snapshot{
			ChatID:   "chat-1",
			Revision: 1,
			Chat:     ChatState{ChatID: "chat-1", Status: ChatIdle},
		}); err != nil {
			return err
		}
		if err := tx.UpsertTurn(TurnRow{TurnID: "turn-1", Status: TurnRunning, Revision: 1}); err != nil {
			return err
		}
		return tx.CommitInbox([]string{"inbox-1"}, []Message{{
			ID: "inbox-1", Role: RoleUser, Text: "first", CreatedAt: time.Unix(100, 0),
		}})
	}); err != nil {
		t.Fatalf("seed Tx: %v", err)
	}

	boom := errors.New("rollback")
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if err := tx.AppendEvents(StoredEvent{Seq: 2, Type: EventTurnStarted}); err != nil {
			return err
		}
		if err := tx.SaveSnapshot(Snapshot{
			ChatID:   "chat-1",
			Revision: 2,
			Chat:     ChatState{ChatID: "chat-1", Status: ChatBusy},
		}); err != nil {
			return err
		}
		if err := tx.UpsertTurn(TurnRow{TurnID: "turn-1", Status: TurnComplete, Revision: 2}); err != nil {
			return err
		}
		if err := tx.UpsertTurn(TurnRow{TurnID: "turn-2", Status: TurnPending, Revision: 2}); err != nil {
			return err
		}
		if err := tx.CommitInbox([]string{"inbox-2"}, []Message{{
			ID: "inbox-2", Role: RoleUser, Text: "second", CreatedAt: time.Unix(200, 0),
		}}); err != nil {
			return err
		}
		if err := tx.RemoveInbox("inbox-1"); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("Tx = %v, want boom", err)
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 1 || len(lc.Events) != 1 {
		t.Fatalf("after rollback revision=%d events=%d, want 1/1", lc.Revision, len(lc.Events))
	}
	if lc.Status != ChatIdle {
		t.Fatalf("Status = %q, want %q", lc.Status, ChatIdle)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 1 || lc.Snapshot.Chat.Status != ChatIdle {
		t.Fatalf("Snapshot after rollback = %+v, want revision 1 / idle", lc.Snapshot)
	}
	if len(lc.Inbox) != 1 || lc.Inbox[0].ID != "inbox-1" || lc.Inbox[0].Message.Text != "first" {
		t.Fatalf("Inbox after rollback = %+v, want original inbox-1", lc.Inbox)
	}
	if row, ok := msTestTurn(t, st, scope, "chat-1", "turn-1"); !ok || row.Status != TurnRunning || row.Revision != 1 {
		t.Fatalf("turn-1 after rollback = %+v ok=%v, want running/rev1", row, ok)
	}
	if _, ok := msTestTurn(t, st, scope, "chat-1", "turn-2"); ok {
		t.Fatal("turn-2 should not be persisted after rollback")
	}
}

func TestMemoryStoreSnapshotDeepCopyAndRevision(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1"}
	st := NewMemoryStore()

	snap := Snapshot{
		ChatID:   "chat-1",
		Revision: 7,
		Chat: ChatState{
			ChatID: "chat-1",
			Status: ChatIdle,
			Mode:   ChatModeGroup,
			Members: []ParticipantState{
				{ID: "m1", Agent: "a1", Status: MemberActive},
			},
		},
		Turns: []TurnState{{
			TurnID: "turn-1",
			Status: TurnRunning,
			Steps:  []StepState{{Index: 0, Status: StepRunning}},
			Inflight: []ToolCallState{
				{CallID: "call-1", Phase: ToolRunning},
			},
			Retry: &RetryState{Attempt: 1, Max: 3, Phase: RetryScheduled},
			Actor: Actor{Tools: ToolSelector{Allow: []string{"read"}, Deny: []string{"write"}}},
		}},
		Inflight: []ToolCallState{{CallID: "chat-call", Phase: ToolPending}},
		Inbox: []InboxItem{{
			ID:       "inbox-1",
			Message:  Message{Text: "hi", ToolCalls: []ToolCall{{ID: "tc-1", Arguments: json.RawMessage(`{"a":1}`)}}, Mentions: []string{"m1"}},
			Mentions: []string{"m1"},
			Status:   InboxQueued,
		}},
		Idle: true,
	}

	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.SaveSnapshot(snap)
	}); err != nil {
		t.Fatalf("SaveSnapshot Tx: %v", err)
	}

	// 入参的后续修改绝不回写 Store。
	snap.Turns[0].Status = TurnComplete
	snap.Turns[0].Steps[0].Status = StepComplete
	snap.Turns[0].Inflight[0].Phase = ToolSettled
	snap.Turns[0].Retry.Attempt = 9
	snap.Turns[0].Actor.Tools.Allow[0] = "mutated"
	snap.Chat.Members[0].Status = MemberRemoved
	snap.Inflight[0].Phase = ToolSettled
	snap.Inbox[0].Message.Text = "mutated"
	snap.Inbox[0].Message.ToolCalls[0].Arguments[0] = 'X'
	snap.Inbox[0].Message.Mentions[0] = "mutated"
	snap.Inbox[0].Mentions[0] = "mutated"

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 7 {
		t.Fatalf("chat Revision = %d, want 7 (snapshot raises revision)", lc.Revision)
	}
	if lc.Status != ChatIdle {
		t.Fatalf("Status = %q, want %q", lc.Status, ChatIdle)
	}
	if lc.Snapshot == nil {
		t.Fatal("Snapshot is nil")
	}
	if lc.Snapshot.Revision != 7 {
		t.Fatalf("Snapshot.Revision = %d, want 7", lc.Snapshot.Revision)
	}
	if lc.Snapshot.Turns[0].Status != TurnRunning || lc.Snapshot.Turns[0].Steps[0].Status != StepRunning {
		t.Fatalf("turn state mutated through snapshot input: %+v", lc.Snapshot.Turns[0])
	}
	if lc.Snapshot.Turns[0].Inflight[0].Phase != ToolRunning {
		t.Fatalf("turn inflight mutated: %+v", lc.Snapshot.Turns[0].Inflight)
	}
	if lc.Snapshot.Turns[0].Retry == nil || lc.Snapshot.Turns[0].Retry.Attempt != 1 {
		t.Fatalf("retry mutated: %+v", lc.Snapshot.Turns[0].Retry)
	}
	if got := lc.Snapshot.Turns[0].Actor.Tools.Allow[0]; got != "read" {
		t.Fatalf("actor tools mutated: %q", got)
	}
	if lc.Snapshot.Chat.Members[0].Status != MemberActive {
		t.Fatalf("members mutated: %+v", lc.Snapshot.Chat.Members)
	}
	if lc.Snapshot.Inflight[0].Phase != ToolPending {
		t.Fatalf("chat inflight mutated: %+v", lc.Snapshot.Inflight)
	}
	if lc.Snapshot.Inbox[0].Message.Text != "hi" || lc.Snapshot.Inbox[0].Mentions[0] != "m1" {
		t.Fatalf("snapshot inbox mutated: %+v", lc.Snapshot.Inbox[0])
	}
	if got := string(lc.Snapshot.Inbox[0].Message.ToolCalls[0].Arguments); got != `{"a":1}` {
		t.Fatalf("tool args mutated: %s", got)
	}

	// 修改 LoadChat 返回的快照，再加载必须仍是原值。
	lc.Snapshot.Chat.Status = ChatBusy
	lc.Snapshot.Chat.Members[0].Status = MemberRemoved
	lc.Snapshot.Turns[0].Steps[0].Status = StepFailed
	lc.Snapshot.Turns[0].Retry.Attempt = 5
	lc.Snapshot.Inbox[0].Message.Text = "changed"
	if got := msTestLoad(t, st, scope, "chat-1").Snapshot; got.Chat.Status != ChatIdle ||
		got.Chat.Members[0].Status != MemberActive ||
		got.Turns[0].Steps[0].Status != StepRunning ||
		got.Turns[0].Retry.Attempt != 1 ||
		got.Inbox[0].Message.Text != "hi" {
		t.Fatalf("store mutated through LoadChat snapshot: %+v", got)
	}

	// 更低 Revision 的快照不回退 revision；空 Status 不改状态。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.SaveSnapshot(Snapshot{
			ChatID:   "chat-1",
			Revision: 3,
			Chat:     ChatState{ChatID: "chat-1", Status: ChatBusy},
		})
	}); err != nil {
		t.Fatalf("lower revision SaveSnapshot: %v", err)
	}
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.SaveSnapshot(Snapshot{ChatID: "chat-1", Revision: 1})
	}); err != nil {
		t.Fatalf("zero status SaveSnapshot: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 7 {
		t.Fatalf("Revision after lower snapshots = %d, want 7", lc.Revision)
	}
	if lc.Status != ChatBusy {
		t.Fatalf("Status after lower snapshots = %q, want %q", lc.Status, ChatBusy)
	}

	// 快照抬高 revision 后，事件 Seq 必须从 8 开始。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(StoredEvent{Seq: 7, Type: EventStateChanged})
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("seq 7 after snapshot = %v, want ErrRevisionConflict", err)
	}
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(StoredEvent{Seq: 8, Type: EventStateChanged})
	}); err != nil {
		t.Fatalf("seq 8 after snapshot: %v", err)
	}
	if got := msTestLoad(t, st, scope, "chat-1").Revision; got != 8 {
		t.Fatalf("Revision = %d, want 8", got)
	}
}

func TestMemoryStoreInboxCommitRemoveOrder(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1"}
	st := NewMemoryStore()
	base := time.Unix(1000, 0)

	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.CommitInbox(
			[]string{"a", "b", "c"},
			[]Message{
				{ID: "a", Role: RoleUser, Text: "text-a", CreatedAt: base},
				{ID: "b", Role: RoleUser, Text: "text-b", CreatedAt: base.Add(time.Second)},
				{ID: "c", Role: RoleUser, Text: "text-c", CreatedAt: base.Add(2 * time.Second)},
			},
		)
	}); err != nil {
		t.Fatalf("CommitInbox: %v", err)
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if got := fmt.Sprint(msTestInboxIDs(lc)); got != "[a b c]" {
		t.Fatalf("inbox order = %s, want [a b c]", got)
	}
	for i, it := range lc.Inbox {
		if it.ChatID != "chat-1" {
			t.Fatalf("item %d ChatID = %q, want chat-1", i, it.ChatID)
		}
		if it.Status != InboxQueued {
			t.Fatalf("item %d Status = %q, want %q", i, it.Status, InboxQueued)
		}
		if it.Message.ID != it.ID {
			t.Fatalf("item %d Message.ID = %q, want %q", i, it.Message.ID, it.ID)
		}
	}
	if lc.Inbox[1].Message.Text != "text-b" || !lc.Inbox[1].CreatedAt.Equal(base.Add(time.Second)) {
		t.Fatalf("item b = %+v, want text-b at %v", lc.Inbox[1], base.Add(time.Second))
	}

	// 重复提交是幂等 upsert：不重复、不改变顺序、保留已有状态。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.CommitInbox([]string{"a", "b"}, []Message{
			{ID: "a", Role: RoleUser, Text: "text-a2"},
			{ID: "b", Role: RoleUser, Text: "text-b"},
		})
	}); err != nil {
		t.Fatalf("re-commit: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if got := fmt.Sprint(msTestInboxIDs(lc)); got != "[a b c]" {
		t.Fatalf("inbox order after re-commit = %s, want [a b c]", got)
	}
	if lc.Inbox[0].Message.Text != "text-a2" {
		t.Fatalf("text after re-commit = %q, want text-a2", lc.Inbox[0].Message.Text)
	}
	if lc.Inbox[1].Message.Text != "text-b" {
		t.Fatalf("item b text = %q, want text-b", lc.Inbox[1].Message.Text)
	}
	if !lc.Inbox[0].CreatedAt.Equal(base) {
		t.Fatalf("re-commit should preserve CreatedAt, got %v", lc.Inbox[0].CreatedAt)
	}

	// messages 自带 ID、ids 留空时以 Message.ID 为键。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.CommitInbox(nil, []Message{{ID: "d", Role: RoleUser, Text: "text-d"}})
	}); err != nil {
		t.Fatalf("CommitInbox via Message.ID: %v", err)
	}

	// 删除不影响顺序，缺失 ID 不报错。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if err := tx.RemoveInbox("b"); err != nil {
			return err
		}
		return tx.RemoveInbox("missing")
	}); err != nil {
		t.Fatalf("RemoveInbox: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if got := fmt.Sprint(msTestInboxIDs(lc)); got != "[a c d]" {
		t.Fatalf("inbox order after remove = %s, want [a c d]", got)
	}
	if _, err := st.LoadChat(ctx, scope, "chat-1"); err != nil {
		t.Fatalf("LoadChat after remove: %v", err)
	}
}

func TestMemoryStoreUpsertTurn(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t1"}
	st := NewMemoryStore()

	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if err := tx.UpsertTurn(TurnRow{TurnID: "turn-1", Session: "s1", Status: TurnRunning, Revision: 1}); err != nil {
			return err
		}
		return tx.UpsertTurn(TurnRow{TurnID: "turn-2", Status: TurnPending, Revision: 1})
	}); err != nil {
		t.Fatalf("UpsertTurn: %v", err)
	}

	row, ok := msTestTurn(t, st, scope, "chat-1", "turn-1")
	if !ok || row.Status != TurnRunning || row.Session != "s1" || row.Revision != 1 {
		t.Fatalf("turn-1 = %+v ok=%v, want running/s1/rev1", row, ok)
	}

	// 同 TurnID 覆盖，不影响其它 turn。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.UpsertTurn(TurnRow{TurnID: "turn-1", Session: "s1", Attempt: 2, Status: TurnComplete, Revision: 4})
	}); err != nil {
		t.Fatalf("UpsertTurn overwrite: %v", err)
	}
	row, ok = msTestTurn(t, st, scope, "chat-1", "turn-1")
	if !ok || row.Status != TurnComplete || row.Attempt != 2 || row.Revision != 4 {
		t.Fatalf("turn-1 after overwrite = %+v ok=%v, want complete/attempt2/rev4", row, ok)
	}
	if row2, ok2 := msTestTurn(t, st, scope, "chat-1", "turn-2"); !ok2 || row2.Status != TurnPending {
		t.Fatalf("turn-2 = %+v ok=%v, want untouched pending", row2, ok2)
	}
}

func TestMemoryStoreConcurrentTx(t *testing.T) {
	const workers = 100
	ctx := context.Background()
	scope := Scope{Tenant: "t1", Project: "p1"}
	st := NewMemoryStore()

	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			turnID := fmt.Sprintf("turn-%d", i)
			errs[i] = st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
				seq := tx.Revision() + 1
				if err := tx.AppendEvents(StoredEvent{
					Seq: seq, Type: EventMessage, TurnID: turnID,
				}); err != nil {
					return err
				}
				if err := tx.UpsertTurn(TurnRow{
					TurnID: turnID, Status: TurnComplete, Revision: seq,
				}); err != nil {
					return err
				}
				return tx.CommitInbox([]string{turnID}, []Message{{
					ID: turnID, Role: RoleUser, Text: turnID, CreatedAt: time.Unix(int64(seq), 0),
				}})
			})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d Tx: %v", i, err)
		}
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != workers {
		t.Fatalf("Revision = %d, want %d", lc.Revision, workers)
	}
	if len(lc.Events) != workers {
		t.Fatalf("Events = %d, want %d", len(lc.Events), workers)
	}
	if len(lc.Inbox) != workers {
		t.Fatalf("Inbox = %d, want %d", len(lc.Inbox), workers)
	}
	seen := make(map[uint64]bool, workers)
	for i, e := range lc.Events {
		if e.Seq != uint64(i+1) {
			t.Fatalf("event %d Seq = %d, want %d (no gaps, no reordering)", i, e.Seq, i+1)
		}
		if seen[e.Seq] {
			t.Fatalf("duplicate Seq %d", e.Seq)
		}
		seen[e.Seq] = true
	}
	if got := st.ChatCount(); got != 1 {
		t.Fatalf("ChatCount = %d, want 1", got)
	}

	// 并发读与写交错：读到的状态必须自洽（revision == len(events)）。
	var readers sync.WaitGroup
	readErr := make([]error, 8)
	for i := 0; i < len(readErr); i++ {
		readers.Add(1)
		go func(i int) {
			defer readers.Done()
			for j := 0; j < 25; j++ {
				got, err := st.LoadChat(ctx, scope, "chat-1")
				if err != nil {
					readErr[i] = err
					return
				}
				if got.Revision != uint64(len(got.Events)) {
					readErr[i] = fmt.Errorf("revision %d != events %d", got.Revision, len(got.Events))
					return
				}
			}
		}(i)
	}
	readers.Wait()
	for i, err := range readErr {
		if err != nil {
			t.Fatalf("reader %d: %v", i, err)
		}
	}
}
