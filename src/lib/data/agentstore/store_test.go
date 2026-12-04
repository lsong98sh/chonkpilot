package agentstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	agent "github.com/lsong98sh/chonkpilot-agent/agent"
)

// ── 测试助手 ────────────────────────────────────────────────────────

// newTestStore 开一个临时 root 的 Store；Cleanup 先 Close 再让 t.TempDir 删除目录
// （Windows 上 bbolt 文件锁未释放时 RemoveAll 会失败）。
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("RemoveAll: %v", err)
		}
	})
	return st, dir
}

func mustLoad(t *testing.T, st *Store, scope agent.Scope, chatID string) agent.LoadedChat {
	t.Helper()
	lc, err := st.LoadChat(context.Background(), scope, chatID)
	if err != nil {
		t.Fatalf("LoadChat(%q): %v", chatID, err)
	}
	return lc
}

// loadTurns 直接读 agent_turns 桶（LoadedChat 不暴露 turns 表）。
func loadTurns(t *testing.T, st *Store, scope agent.Scope, chatID string) map[string]agent.TurnRow {
	t.Helper()
	db, ok, err := st.openExisting(scope, chatID)
	if err != nil || !ok {
		t.Fatalf("loadTurns open (ok=%v): %v", ok, err)
	}
	out := make(map[string]agent.TurnRow)
	err = db.View(func(tx *data.Tx) error {
		return tx.ForEach(turnsBucket, func(_ string, rec data.Record) error {
			row, err := decodeTurn(rec)
			if err != nil {
				return err
			}
			out[row.TurnID] = row
			return nil
		})
	})
	if err != nil {
		t.Fatalf("loadTurns scan: %v", err)
	}
	return out
}

func inboxIDs(items []agent.InboxItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func mustEncodeSnapshot(t *testing.T, s agent.Snapshot) []byte {
	t.Helper()
	raw, err := encodeSnapshot(s)
	if err != nil {
		t.Fatalf("encodeSnapshot: %v", err)
	}
	return raw
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("条件在 %v 内未满足", timeout)
	}
}

var (
	testScope = agent.Scope{Tenant: "t1", Project: "p1", User: "u1"}
	baseTime  = time.Unix(1700000000, 123456789)
)

// ── 1. missing / schema ────────────────────────────────────────────

func TestOpenLoadMissingAndSchema(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)

	// 库不存在 → ErrStoreNotFound，且 LoadChat 不得创建文件/目录。
	if _, err := st.LoadChat(ctx, testScope, "chat-1"); !errors.Is(err, agent.ErrStoreNotFound) {
		t.Fatalf("LoadChat missing = %v, want ErrStoreNotFound", err)
	}
	if _, err := os.Stat(st.chatPath(testScope, "chat-1")); !os.IsNotExist(err) {
		t.Fatalf("LoadChat 创建了库文件: stat err = %v", err)
	}

	// SchemaVersion 0 归一为当前版本；快照 + status 落库。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.SaveSnapshot(agent.Snapshot{
			ChatID:   "chat-1",
			Revision: 0,
			Chat:     agent.ChatState{ChatID: "chat-1", Status: agent.ChatIdle},
		})
	}); err != nil {
		t.Fatalf("SaveSnapshot v0: %v", err)
	}
	lc := mustLoad(t, st, testScope, "chat-1")
	if lc.SchemaVersion != agent.SnapshotSchemaVersion {
		t.Fatalf("LoadedChat.SchemaVersion = %d, want %d", lc.SchemaVersion, agent.SnapshotSchemaVersion)
	}
	if lc.Snapshot == nil || lc.Snapshot.SchemaVersion != agent.SnapshotSchemaVersion {
		t.Fatalf("Snapshot = %+v, want schema %d", lc.Snapshot, agent.SnapshotSchemaVersion)
	}
	if lc.Status != agent.ChatIdle || lc.Revision != 0 {
		t.Fatalf("status/rev = %q/%d, want idle/0", lc.Status, lc.Revision)
	}

	// 高版本 schema → ErrSchemaUnsupported，且事务整体回滚（旧快照/状态不变）。
	err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.SaveSnapshot(agent.Snapshot{
			ChatID:        "chat-1",
			SchemaVersion: agent.SnapshotSchemaVersion + 1,
			Revision:      1,
			Chat:          agent.ChatState{ChatID: "chat-1", Status: agent.ChatBusy},
		})
	})
	if !errors.Is(err, agent.ErrSchemaUnsupported) {
		t.Fatalf("future schema = %v, want ErrSchemaUnsupported", err)
	}
	lc = mustLoad(t, st, testScope, "chat-1")
	if lc.Status != agent.ChatIdle || lc.Revision != 0 || lc.SchemaVersion != agent.SnapshotSchemaVersion {
		t.Fatalf("回滚后 status/rev/schema = %q/%d/%d", lc.Status, lc.Revision, lc.SchemaVersion)
	}

	// 失败事务留下的空库仍视为“不存在”。
	boom := errors.New("boom")
	if err := st.Tx(ctx, testScope, "chat-2", func(agent.Tx) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Tx boom = %v", err)
	}
	if _, err := st.LoadChat(ctx, testScope, "chat-2"); !errors.Is(err, agent.ErrStoreNotFound) {
		t.Fatalf("after failed Tx LoadChat = %v, want ErrStoreNotFound", err)
	}
}

// ── 2. events / revision / conflict ───────────────────────────────

func TestEventRevisionAndConflict(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	payload := []byte(`{"reason":"seed"}`)

	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if got := tx.Revision(); got != 0 {
			t.Fatalf("new chat Revision = %d, want 0", got)
		}
		err := tx.AppendEvents(
			agent.StoredEvent{Seq: 1, Type: agent.EventChatCreated, Payload: payload, At: baseTime},
			agent.StoredEvent{Seq: 2, Type: agent.EventMessage, TurnID: "turn-1", At: baseTime.Add(time.Second)},
			agent.StoredEvent{Seq: 3, Type: agent.EventTurnStarted, TurnID: "turn-1", At: baseTime.Add(2 * time.Second)},
		)
		if err != nil {
			return err
		}
		if got := tx.Revision(); got != 3 {
			t.Fatalf("Revision after append = %d, want 3", got)
		}
		payload[1] = 'X' // 调用方缓冲的后续修改不得影响 Store
		return tx.SaveSnapshot(agent.Snapshot{
			ChatID: "chat-1", Revision: 3,
			Chat: agent.ChatState{ChatID: "chat-1", Status: agent.ChatIdle},
		})
	}); err != nil {
		t.Fatalf("seed Tx: %v", err)
	}

	lc := mustLoad(t, st, testScope, "chat-1")
	if lc.Revision != 3 || lc.Status != agent.ChatIdle {
		t.Fatalf("revision/status = %d/%q, want 3/idle", lc.Revision, lc.Status)
	}
	if len(lc.Events) != 3 {
		t.Fatalf("Events = %d, want 3", len(lc.Events))
	}
	wantTypes := []agent.EventType{agent.EventChatCreated, agent.EventMessage, agent.EventTurnStarted}
	for i, e := range lc.Events {
		if e.Seq != uint64(i+1) || e.Type != wantTypes[i] {
			t.Fatalf("event %d = %d/%q", i, e.Seq, e.Type)
		}
		if !e.At.Equal(baseTime.Add(time.Duration(i) * time.Second)) {
			t.Fatalf("event %d At = %v", i, e.At)
		}
	}
	if lc.Events[1].TurnID != "turn-1" {
		t.Fatalf("event 1 TurnID = %q", lc.Events[1].TurnID)
	}
	if got := string(lc.Events[0].Payload); got != `{"reason":"seed"}` {
		t.Fatalf("Payload = %q", got)
	}

	// 跳号 + 粘性：后续正确编号也不生效；即使 fn 吞掉错误返回 nil，事务仍失败。
	err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if err := tx.AppendEvents(agent.StoredEvent{Seq: 5, Type: agent.EventChatIdle}); !errors.Is(err, agent.ErrRevisionConflict) {
			t.Fatalf("AppendEvents(seq 5) = %v", err)
		}
		if err := tx.AppendEvents(agent.StoredEvent{Seq: 4, Type: agent.EventChatIdle}); !errors.Is(err, agent.ErrRevisionConflict) {
			t.Fatalf("粘性 AppendEvents = %v", err)
		}
		return nil
	})
	if !errors.Is(err, agent.ErrRevisionConflict) {
		t.Fatalf("Tx after conflict = %v, want ErrRevisionConflict", err)
	}

	// 多事件中一条不连续 → 整批不写。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.AppendEvents(
			agent.StoredEvent{Seq: 4, Type: agent.EventMessage},
			agent.StoredEvent{Seq: 6, Type: agent.EventMessage},
		)
	}); !errors.Is(err, agent.ErrRevisionConflict) {
		t.Fatalf("multi conflict = %v", err)
	}
	// 重复 seq 也是冲突。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.AppendEvents(agent.StoredEvent{Seq: 3, Type: agent.EventChatIdle})
	}); !errors.Is(err, agent.ErrRevisionConflict) {
		t.Fatalf("duplicate seq = %v", err)
	}

	lc = mustLoad(t, st, testScope, "chat-1")
	if lc.Revision != 3 || len(lc.Events) != 3 {
		t.Fatalf("after conflicts revision/events = %d/%d", lc.Revision, len(lc.Events))
	}

	// 正确编号可继续推进；空 append 是 no-op。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if err := tx.AppendEvents(); err != nil {
			return err
		}
		return tx.AppendEvents(agent.StoredEvent{Seq: 4, Type: agent.EventChatIdle})
	}); err != nil {
		t.Fatalf("recovery Tx: %v", err)
	}
	lc = mustLoad(t, st, testScope, "chat-1")
	if lc.Revision != 4 || len(lc.Events) != 4 || lc.Events[3].Type != agent.EventChatIdle {
		t.Fatalf("after recovery revision/events = %d/%d last=%q", lc.Revision, len(lc.Events), lc.Events[len(lc.Events)-1].Type)
	}

	// LoadChat 返回的 payload 是深拷贝。
	lc.Events[0].Payload[0] = 'Y'
	if got := string(mustLoad(t, st, testScope, "chat-1").Events[0].Payload); got != `{"reason":"seed"}` {
		t.Fatalf("payload mutated through LoadChat: %q", got)
	}
}

// ── 3. fn error / sticky error 回滚 ──────────────────────────────

func TestTxFnErrorAndStickyErrorRollsBack(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)

	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if err := tx.AppendEvents(agent.StoredEvent{Seq: 1, Type: agent.EventChatCreated}); err != nil {
			return err
		}
		if err := tx.SaveSnapshot(agent.Snapshot{
			ChatID: "chat-1", Revision: 1,
			Chat: agent.ChatState{ChatID: "chat-1", Status: agent.ChatIdle},
		}); err != nil {
			return err
		}
		if err := tx.UpsertTurn(agent.TurnRow{TurnID: "turn-1", Status: agent.TurnRunning, Revision: 1}); err != nil {
			return err
		}
		return tx.CommitInbox([]string{"inbox-1"}, []agent.Message{{
			ID: "inbox-1", Role: agent.RoleUser, Text: "first", CreatedAt: baseTime,
		}})
	}); err != nil {
		t.Fatalf("seed Tx: %v", err)
	}

	// fn 返回错误 → 全部回滚。
	boom := errors.New("rollback")
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if err := tx.AppendEvents(agent.StoredEvent{Seq: 2, Type: agent.EventTurnStarted}); err != nil {
			return err
		}
		if err := tx.SaveSnapshot(agent.Snapshot{
			ChatID: "chat-1", Revision: 2,
			Chat: agent.ChatState{ChatID: "chat-1", Status: agent.ChatBusy},
		}); err != nil {
			return err
		}
		if err := tx.UpsertTurn(agent.TurnRow{TurnID: "turn-1", Status: agent.TurnComplete, Revision: 2}); err != nil {
			return err
		}
		if err := tx.UpsertTurn(agent.TurnRow{TurnID: "turn-2", Status: agent.TurnPending, Revision: 2}); err != nil {
			return err
		}
		if err := tx.CommitInbox([]string{"inbox-2"}, []agent.Message{{
			ID: "inbox-2", Role: agent.RoleUser, Text: "second", CreatedAt: baseTime.Add(time.Second),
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

	lc := mustLoad(t, st, testScope, "chat-1")
	if lc.Revision != 1 || len(lc.Events) != 1 {
		t.Fatalf("after rollback revision/events = %d/%d", lc.Revision, len(lc.Events))
	}
	if lc.Status != agent.ChatIdle || lc.Snapshot == nil || lc.Snapshot.Revision != 1 || lc.Snapshot.Chat.Status != agent.ChatIdle {
		t.Fatalf("snapshot after rollback = %+v (status %q)", lc.Snapshot, lc.Status)
	}
	if got := inboxIDs(lc.Inbox); !reflect.DeepEqual(got, []string{"inbox-1"}) {
		t.Fatalf("inbox after rollback = %v", got)
	}
	turns := loadTurns(t, st, testScope, "chat-1")
	if row, ok := turns["turn-1"]; !ok || row.Status != agent.TurnRunning || row.Revision != 1 {
		t.Fatalf("turn-1 after rollback = %+v ok=%v", row, ok)
	}
	if _, ok := turns["turn-2"]; ok {
		t.Fatal("turn-2 should not be persisted")
	}

	// 吞掉 SchemaUnsupported（粘性）后 fn 返回 nil → 仍不提交。
	err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		_ = tx.SaveSnapshot(agent.Snapshot{
			ChatID: "chat-1", SchemaVersion: agent.SnapshotSchemaVersion + 1, Revision: 2,
			Chat: agent.ChatState{ChatID: "chat-1", Status: agent.ChatBusy},
		})
		_ = tx.UpsertTurn(agent.TurnRow{TurnID: "turn-9", Status: agent.TurnPending, Revision: 2})
		return nil
	})
	if !errors.Is(err, agent.ErrSchemaUnsupported) {
		t.Fatalf("swallowed sticky schema = %v", err)
	}
	lc = mustLoad(t, st, testScope, "chat-1")
	if lc.Status != agent.ChatIdle {
		t.Fatalf("status after sticky = %q", lc.Status)
	}
	if _, ok := loadTurns(t, st, testScope, "chat-1")["turn-9"]; ok {
		t.Fatal("turn-9 should not be persisted after sticky error")
	}

	// 吞掉 revision 冲突（粘性）后也失败。
	err = st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		_ = tx.AppendEvents(agent.StoredEvent{Seq: 9, Type: agent.EventChatIdle})
		return nil
	})
	if !errors.Is(err, agent.ErrRevisionConflict) {
		t.Fatalf("swallowed sticky conflict = %v", err)
	}
	if got := mustLoad(t, st, testScope, "chat-1").Revision; got != 1 {
		t.Fatalf("revision after sticky conflict = %d", got)
	}
}

// ── 4. snapshot round-trip + deep copy ───────────────────────────

// fullSnapshot 覆盖 messages/turns/tasks/asks/inflight/inbox/pending/members 及
// Message 的运行时字段（Delivery/Strict/Request）与 Turn.Interruptibility。
func fullSnapshot() agent.Snapshot {
	pinned := agent.ExecutionRequest{
		LLM:   agent.Opt[agent.LLMRef]{Mode: agent.OptPinned, Value: agent.LLMRef{Provider: "p", Model: "m"}},
		Tools: agent.Opt[agent.ToolSelector]{Mode: agent.OptPinned, Value: agent.ToolSelector{Allow: []string{"read"}, Deny: []string{"write"}}},
	}
	return agent.Snapshot{
		ChatID:        "chat-1",
		SchemaVersion: agent.SnapshotSchemaVersion,
		Revision:      7,
		Chat: agent.ChatState{
			ChatID: "chat-1", Status: agent.ChatBusy, Mode: agent.ChatModeGroup,
			Round: 2, Inbox: 1, ActiveTurn: "turn-1", Turns: 1, Tasks: 1, Asks: 1, Revision: 7,
			Members: []agent.ParticipantState{
				{ID: "m1", Agent: "a1", Role: "r1", Status: agent.MemberActive, JoinedAt: baseTime},
				{ID: "m2", Agent: "a2", Status: agent.MemberBusy},
			},
		},
		Messages: []agent.Message{
			{
				ID: "msg-1", Role: agent.RoleUser, Text: "hello",
				Delivery: agent.DeliveryInsertOnly, Strict: true, Request: pinned,
				Mentions: []string{"m1"}, CreatedAt: baseTime,
			},
			{
				ID: "msg-2", Role: agent.RoleAssistant, Text: "calling", CreatedAt: baseTime.Add(time.Second),
				ToolCalls: []agent.ToolCall{{ID: "tc-1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)}},
			},
			{
				ID: "msg-3", Role: agent.RoleTool, Text: "result", ToolCallID: "tc-1", CreatedAt: baseTime.Add(2 * time.Second),
			},
		},
		Turns: []agent.TurnState{{
			TurnID: "turn-1", SessionID: "s1", Participant: "m1", Status: agent.TurnRunning,
			Step: 1, Steps: []agent.StepState{{Index: 0, Status: agent.StepToolBatch, Model: "m"}},
			Wait:     agent.WaitSpec{Kind: agent.WaitResult, Ref: "tc-1", Deadline: baseTime.Add(time.Minute)},
			Inflight: []agent.ToolCallState{{CallID: "tc-1", Phase: agent.ToolWaiting, Interruptible: true, CancelMode: agent.CancelCooperativeMode}},
			// 非零 Interruptibility（json:"-"）必须经 aux 保留。
			Interruptibility: agent.NotInterruptible,
			Retry:            &agent.RetryState{Attempt: 1, Max: 3, NextAt: baseTime.Add(3 * time.Second), LastError: "e", Budget: 5 * time.Second, Phase: agent.RetryScheduled},
			Actor: agent.Actor{
				Agent: "a1", LLM: agent.LLMRef{Provider: "p", Model: "m"}, Thinking: agent.ThinkingConfig{Effort: "high", Budget: 100},
				Role: "r1", Tools: agent.ToolSelector{Allow: []string{"read"}, Deny: []string{"write"}}, ModelPolicy: "auto",
			},
			Error: "none", StartedAt: baseTime, EndedAt: time.Time{},
		}},
		Tasks: []agent.TaskState{{
			ID: "task-1", CallID: "tc-1", Participant: "m1", TurnID: "turn-1",
			Status: agent.TaskRunning, Wait: agent.WaitSpec{Kind: agent.WaitTask, Ref: "task-1"}, UpdatedAt: baseTime,
		}},
		Asks: []agent.AskState{{
			ID: "ask-1", TurnID: "turn-1", CallID: "tc-1", Question: "ok?",
			Status: agent.AskPending, AutoAnswer: "yes", Expires: baseTime.Add(time.Hour), CreatedAt: baseTime,
		}},
		Inflight: []agent.ToolCallState{{CallID: "chat-call", Phase: agent.ToolPending, CancelMode: agent.CancelNoneMode}},
		Inbox: []agent.InboxItem{{
			ID: "inbox-1", ChatID: "chat-1", SessionID: "s1",
			Message: agent.Message{
				ID: "inbox-1", Role: agent.RoleUser, Text: "later",
				Delivery: agent.DeliveryQueueOnly, Strict: true, Request: pinned,
				Mentions: []string{"m1"}, CreatedAt: baseTime,
			},
			Delivery: agent.DeliveryQueueOnly, Request: pinned, Mentions: []string{"m1"},
			Status: agent.InboxQueued, BlockedFor: "turn-1", CreatedAt: baseTime,
		}},
		Pending: []agent.PendingWrite{{
			ID: "pw-1", ChatID: "chat-1", TurnID: "turn-1", Step: 1, Kind: agent.PendingToolWait,
			Ref: "tc-1", Payload: json.RawMessage(`{"wait":"result"}`), CreatedAt: baseTime,
		}},
		Idle: false,
	}
}

func TestSnapshotRoundTripDeepCopy(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)

	snap := fullSnapshot()
	want := mustEncodeSnapshot(t, snap)

	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.SaveSnapshot(snap)
	}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	// 入参的后续修改绝不回写 Store。
	snap.Turns[0].Status = agent.TurnComplete
	snap.Turns[0].Steps[0].Status = agent.StepComplete
	snap.Turns[0].Retry.Attempt = 9
	snap.Turns[0].Actor.Tools.Allow[0] = "mutated"
	snap.Turns[0].Interruptibility = agent.AllInterruptible
	snap.Chat.Members[0].Status = agent.MemberRemoved
	snap.Messages[0].Text = "mutated"
	snap.Messages[0].Request.Tools.Value.Allow[0] = "mutated"
	snap.Messages[1].ToolCalls[0].Arguments[0] = 'X'
	snap.Inbox[0].Message.Text = "mutated"
	snap.Inbox[0].Message.Request.Tools.Value.Allow[0] = "mutated"
	snap.Inbox[0].Delivery = agent.DeliveryAuto
	snap.Pending[0].Payload[0] = 'X'

	lc := mustLoad(t, st, testScope, "chat-1")
	if lc.Snapshot == nil {
		t.Fatal("Snapshot nil")
	}
	if got := mustEncodeSnapshot(t, *lc.Snapshot); !bytes.Equal(got, want) {
		t.Fatalf("快照未逐字段往返:\n got %s\nwant %s", got, want)
	}
	if lc.Revision != 7 || lc.Status != agent.ChatBusy {
		t.Fatalf("revision/status = %d/%q", lc.Revision, lc.Status)
	}

	// 显式断言 json:"-" 字段经 aux 还原。
	got := lc.Snapshot
	if got.Messages[0].Delivery != agent.DeliveryInsertOnly || !got.Messages[0].Strict {
		t.Fatalf("Message.Delivery/Strict lost: %+v", got.Messages[0])
	}
	if got.Messages[0].Request.LLM.Value.Model != "m" || got.Messages[0].Request.Tools.Value.Allow[0] != "read" {
		t.Fatalf("Message.Request lost: %+v", got.Messages[0].Request)
	}
	if got.Turns[0].Interruptibility != agent.NotInterruptible {
		t.Fatalf("Turn.Interruptibility = %d", got.Turns[0].Interruptibility)
	}
	if got.Inbox[0].Message.Delivery != agent.DeliveryQueueOnly || got.Inbox[0].Message.Request.Tools.Value.Allow[0] != "read" {
		t.Fatalf("Inbox.Message aux lost: %+v", got.Inbox[0].Message)
	}
	if got.Inbox[0].Delivery != agent.DeliveryQueueOnly || got.Inbox[0].Request.LLM.Value.Model != "m" {
		t.Fatalf("InboxItem Delivery/Request lost: %+v", got.Inbox[0])
	}

	// 修改 LoadChat 返回的快照不影响下一次 Load。
	lc.Snapshot.Chat.Status = agent.ChatIdle
	lc.Snapshot.Chat.Members[0].Status = agent.MemberRemoved
	lc.Snapshot.Messages[0].Text = "changed"
	lc.Snapshot.Messages[0].Request.Tools.Value.Allow[0] = "changed"
	lc.Snapshot.Turns[0].Retry.Attempt = 5
	lc.Snapshot.Inbox[0].Message.Text = "changed"
	if again := mustLoad(t, st, testScope, "chat-1"); again.Snapshot == nil || !bytes.Equal(mustEncodeSnapshot(t, *again.Snapshot), want) {
		t.Fatalf("store mutated through LoadChat: %+v", again.Snapshot)
	}

	// 快照抬高 revision；随后事件必须从 8 开始；更低 revision 的快照被拒（冲突）。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.AppendEvents(agent.StoredEvent{Seq: 7, Type: agent.EventStateChanged})
	}); !errors.Is(err, agent.ErrRevisionConflict) {
		t.Fatalf("seq 7 after snapshot = %v", err)
	}
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.AppendEvents(agent.StoredEvent{Seq: 8, Type: agent.EventStateChanged})
	}); err != nil {
		t.Fatalf("seq 8 after snapshot: %v", err)
	}
	if got := mustLoad(t, st, testScope, "chat-1").Revision; got != 8 {
		t.Fatalf("Revision = %d, want 8", got)
	}
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.SaveSnapshot(agent.Snapshot{ChatID: "chat-1", Revision: 3})
	}); !errors.Is(err, agent.ErrRevisionConflict) {
		t.Fatalf("lower revision snapshot = %v, want ErrRevisionConflict", err)
	}
	if got := mustLoad(t, st, testScope, "chat-1"); got.Revision != 8 || got.Status != agent.ChatBusy {
		t.Fatalf("after lower snapshot rev/status = %d/%q", got.Revision, got.Status)
	}

	// 空 status 的快照不改状态。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		cp := fullSnapshot()
		cp.Revision = 8
		cp.Chat.Status = ""
		return tx.SaveSnapshot(cp)
	}); err != nil {
		t.Fatalf("snapshot with empty status: %v", err)
	}
	if got := mustLoad(t, st, testScope, "chat-1"); got.Status != agent.ChatBusy {
		t.Fatalf("Status after empty-status snapshot = %q", got.Status)
	}
}

// ── 5. inbox / turn rows（与 MemoryStore 可见结果一致）────────────

func TestInboxAndTurnRows(t *testing.T) {
	ctx := context.Background()
	boltStore, _ := newTestStore(t)
	mem := agent.NewMemoryStore()

	run := func(st agent.Store) {
		t.Helper()
		mustTx := func(fn func(agent.Tx) error) {
			t.Helper()
			if err := st.Tx(ctx, testScope, "chat-1", fn); err != nil {
				t.Fatalf("Tx: %v", err)
			}
		}
		mustTx(func(tx agent.Tx) error {
			return tx.CommitInbox(
				[]string{"a", "b", "c"},
				[]agent.Message{
					{ID: "a", Role: agent.RoleUser, Text: "text-a", CreatedAt: baseTime},
					{ID: "b", Role: agent.RoleUser, Text: "text-b", CreatedAt: baseTime.Add(time.Second)},
					{ID: "c", Role: agent.RoleUser, Text: "text-c", CreatedAt: baseTime.Add(2 * time.Second)},
				},
			)
		})
		// 幂等 upsert：不重复、顺序不变、保留状态与 CreatedAt。
		mustTx(func(tx agent.Tx) error {
			return tx.CommitInbox([]string{"a", "b"}, []agent.Message{
				{ID: "a", Role: agent.RoleUser, Text: "text-a2"},
				{ID: "b", Role: agent.RoleUser, Text: "text-b"},
			})
		})
		// Message.ID 兜底。
		mustTx(func(tx agent.Tx) error {
			return tx.CommitInbox(nil, []agent.Message{{ID: "d", Role: agent.RoleUser, Text: "text-d"}})
		})
		// 删除不影响其它顺序；缺失 ID 不报错。
		mustTx(func(tx agent.Tx) error {
			if err := tx.RemoveInbox("b"); err != nil {
				return err
			}
			return tx.RemoveInbox("missing")
		})
		// UpsertTurn：插入 + 同 ID 覆盖。
		mustTx(func(tx agent.Tx) error {
			if err := tx.UpsertTurn(agent.TurnRow{TurnID: "turn-1", Session: "s1", Status: agent.TurnRunning, Revision: 1}); err != nil {
				return err
			}
			return tx.UpsertTurn(agent.TurnRow{TurnID: "turn-2", Status: agent.TurnPending, Revision: 1})
		})
		mustTx(func(tx agent.Tx) error {
			return tx.UpsertTurn(agent.TurnRow{TurnID: "turn-1", Session: "s1", Attempt: 2, Status: agent.TurnComplete, Revision: 4})
		})
	}
	run(boltStore)
	run(mem)

	boltLC := mustLoad(t, boltStore, testScope, "chat-1")
	memLC, err := mem.LoadChat(ctx, testScope, "chat-1")
	if err != nil {
		t.Fatalf("memory LoadChat: %v", err)
	}

	if got, want := inboxIDs(boltLC.Inbox), inboxIDs(memLC.Inbox); !reflect.DeepEqual(got, want) {
		t.Fatalf("inbox ids = %v, want %v", got, want)
	}
	if got, want := inboxIDs(boltLC.Inbox), []string{"a", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("inbox ids = %v, want %v", got, want)
	}
	for i := range boltLC.Inbox {
		got, want := boltLC.Inbox[i], memLC.Inbox[i]
		if got.ChatID != "chat-1" || got.Status != agent.InboxQueued {
			t.Fatalf("inbox %d = %+v", i, got)
		}
		if got.Message.Text != want.Message.Text || got.Message.ID != want.Message.ID {
			t.Fatalf("inbox %d message = %+v, want %+v", i, got.Message, want.Message)
		}
		if !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("inbox %d CreatedAt = %v, want %v", i, got.CreatedAt, want.CreatedAt)
		}
		if got.Status != want.Status || got.SessionID != want.SessionID || got.BlockedFor != want.BlockedFor {
			t.Fatalf("inbox %d 状态列 = %+v, want %+v", i, got, want)
		}
	}
	if !boltLC.Inbox[0].CreatedAt.Equal(baseTime) {
		t.Fatalf("re-commit should preserve CreatedAt: %v", boltLC.Inbox[0].CreatedAt)
	}

	gotTurns := loadTurns(t, boltStore, testScope, "chat-1")
	if row, ok := gotTurns["turn-1"]; !ok || row.Status != agent.TurnComplete || row.Attempt != 2 || row.Revision != 4 || row.Session != "s1" {
		t.Fatalf("turn-1 = %+v ok=%v", row, ok)
	}
	if row, ok := gotTurns["turn-2"]; !ok || row.Status != agent.TurnPending || row.Revision != 1 {
		t.Fatalf("turn-2 = %+v ok=%v", row, ok)
	}

	// 全部移除后 Inbox 为空；删除不改变 revision（此处从未写事件/snapshot）。
	if err := boltStore.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		for _, id := range []string{"a", "c", "d"} {
			if err := tx.RemoveInbox(id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("RemoveInbox all: %v", err)
	}
	if got := mustLoad(t, boltStore, testScope, "chat-1"); len(got.Inbox) != 0 || got.Revision != 0 || got.Status != agent.ChatCreated {
		t.Fatalf("after remove all: inbox=%d rev=%d status=%q", len(got.Inbox), got.Revision, got.Status)
	}
}

// ── 6. command log ───────────────────────────────────────────────

func TestCommandLog(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	closed := false
	closeStore := func() {
		if !closed {
			closed = true
			if err := st.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		}
	}
	defer func() {
		closeStore()
		_ = os.RemoveAll(dir)
	}()

	at := baseTime
	recs := []agent.CommandRecord{
		{ID: "c1", Kind: "send", Payload: json.RawMessage(`{"text":"one"}`), CreatedAt: at},
		{ID: "c2", Kind: "stop", Payload: json.RawMessage(`{}`), CreatedAt: at.Add(time.Second)},
	}
	for _, r := range recs {
		if err := st.AppendCommand(ctx, testScope, "chat-1", r); err != nil {
			t.Fatalf("AppendCommand(%s): %v", r.ID, err)
		}
	}
	// 同 ID 重复 append → 幂等（不重复、不改载荷、不改顺序）。
	if err := st.AppendCommand(ctx, testScope, "chat-1", agent.CommandRecord{
		ID: "c1", Kind: "send", Payload: json.RawMessage(`{"text":"changed"}`),
	}); err != nil {
		t.Fatalf("duplicate AppendCommand: %v", err)
	}
	got, err := st.LoadCommands(ctx, testScope, "chat-1")
	if err != nil {
		t.Fatalf("LoadCommands: %v", err)
	}
	if len(got) != 2 || got[0].ID != "c1" || got[1].ID != "c2" {
		t.Fatalf("commands order = %+v", got)
	}
	if string(got[0].Payload) != `{"text":"one"}` {
		t.Fatalf("duplicate append changed payload: %s", got[0].Payload)
	}
	if got[0].ChatID != "chat-1" {
		t.Fatalf("ChatID default = %q", got[0].ChatID)
	}
	if !got[0].CreatedAt.Equal(at) {
		t.Fatalf("CreatedAt = %v, want %v", got[0].CreatedAt, at)
	}

	// 命令日志与 revision 无关：空 Tx 建 chat 后 revision 仍为 0。
	if err := st.Tx(ctx, testScope, "chat-1", func(agent.Tx) error { return nil }); err != nil {
		t.Fatalf("empty Tx: %v", err)
	}
	if lc := mustLoad(t, st, testScope, "chat-1"); lc.Revision != 0 || len(lc.Events) != 0 {
		t.Fatalf("command log affected revision: %d/%d", lc.Revision, len(lc.Events))
	}

	// Remove 幂等 + 顺序保持。
	if err := st.RemoveCommand(ctx, testScope, "chat-1", "c2"); err != nil {
		t.Fatalf("RemoveCommand: %v", err)
	}
	if err := st.RemoveCommand(ctx, testScope, "chat-1", "c2"); err != nil {
		t.Fatalf("RemoveCommand missing: %v", err)
	}
	got, err = st.LoadCommands(ctx, testScope, "chat-1")
	if err != nil {
		t.Fatalf("LoadCommands: %v", err)
	}
	if len(got) != 1 || got[0].ID != "c1" {
		t.Fatalf("commands after remove = %+v", got)
	}

	// scope + chat 隔离：同名 ID 互不可见。
	other := agent.Scope{Tenant: "t2", Project: "p1", User: "u1"}
	if err := st.AppendCommand(ctx, other, "chat-1", agent.CommandRecord{ID: "c9", Kind: "send"}); err != nil {
		t.Fatalf("other scope AppendCommand: %v", err)
	}
	if err := st.AppendCommand(ctx, testScope, "chat-2", agent.CommandRecord{ID: "c8", Kind: "send"}); err != nil {
		t.Fatalf("other chat AppendCommand: %v", err)
	}
	if got, _ := st.LoadCommands(ctx, testScope, "chat-2"); len(got) != 1 || got[0].ID != "c8" {
		t.Fatalf("chat-2 commands = %+v", got)
	}
	if got, _ := st.LoadCommands(ctx, other, "chat-1"); len(got) != 1 || got[0].ID != "c9" {
		t.Fatalf("other scope commands = %+v", got)
	}
	// 不存在的 scope/chat → nil, nil（不创建库）。
	if got, err := st.LoadCommands(ctx, testScope, "chat-none"); err != nil || got != nil {
		t.Fatalf("LoadCommands missing = %v, %v", got, err)
	}

	// Close 后重开同一 root 仍可读。
	closeStore()
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	st = st2
	closed = false
	got, err = st.LoadCommands(ctx, testScope, "chat-1")
	if err != nil {
		t.Fatalf("LoadCommands after reopen: %v", err)
	}
	if len(got) != 1 || got[0].ID != "c1" {
		t.Fatalf("commands after reopen = %+v", got)
	}
	if lc := mustLoad(t, st, testScope, "chat-1"); lc.Revision != 0 || lc.Status != agent.ChatCreated {
		t.Fatalf("chat after reopen rev/status = %d/%q", lc.Revision, lc.Status)
	}
}

// ── 7. agent 端到端 resume ──────────────────────────────────────

func TestAgentResumeWithBoltStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	st1, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	a1, err := agent.Init(agent.Config{
		Store:  st1,
		Runner: agent.NewRecordingRunner(agent.TurnResult{Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "first"}}}),
		Logger: quietLogger(),
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	c, err := a1.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{
		Scope: testScope, Storage: agent.StorageExternal,
	})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if _, err := c.Send(agent.Text("hello")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitFor(t, 10*time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	id := c.ID()
	if err := a1.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	// adapter.Close 与 Agent.Shutdown 分离：Shutdown 后关库。
	if err := st1.Close(); err != nil {
		t.Fatalf("store Close: %v", err)
	}

	// 同一 root 新建 Store + Agent，恢复后继续。
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := st2.Close(); err != nil {
			t.Errorf("store2 Close: %v", err)
		}
		_ = os.RemoveAll(dir)
	}()

	lc, err := st2.LoadChat(ctx, testScope, id)
	if err != nil {
		t.Fatalf("LoadChat before resume: %v", err)
	}
	if lc.Snapshot == nil || lc.Revision == 0 || len(lc.Events) == 0 {
		t.Fatalf("persisted chat 不完整: rev=%d events=%d snap=%v", lc.Revision, len(lc.Events), lc.Snapshot != nil)
	}

	a2, err := agent.Init(agent.Config{
		Store:  st2,
		Runner: agent.NewRecordingRunner(agent.TurnResult{Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "second"}}}),
		Logger: quietLogger(),
	}, nil)
	if err != nil {
		t.Fatalf("Init2: %v", err)
	}
	defer func() {
		if err := a2.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown2: %v", err)
		}
	}()
	c2, err := a2.ResumeChat(ctx, id, agent.WithScope(testScope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	snap := c2.Snapshot()
	if len(snap.Messages) != 2 {
		t.Fatalf("restored messages = %d, want 2: %+v", len(snap.Messages), snap.Messages)
	}
	if len(snap.Turns) != 1 || snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("restored turns = %+v", snap.Turns)
	}
	if c2.State().Status != agent.ChatIdle {
		t.Fatalf("restored status = %q", c2.State().Status)
	}
	if _, err := c2.Send(agent.Text("again")); err != nil {
		t.Fatalf("Send after resume: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !(c2.State().Idle && c2.State().Turns == 2) {
		time.Sleep(5 * time.Millisecond)
	}
	if st := c2.State(); !st.Idle || st.Turns != 2 {
		t.Fatalf("second turn not completed: state=%+v degraded=%v snapshot=%+v", st, c2.Degraded(), c2.Snapshot())
	}
	if got := c2.Snapshot(); len(got.Messages) != 4 {
		t.Fatalf("messages after second turn = %d, want 4", len(got.Messages))
	}
}

// ── 8. 不同 chat 并发事务 ───────────────────────────────────────

func TestConcurrentTxDifferentChats(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)

	const (
		workers = 50
		chats   = 2
	)
	chatIDs := []string{"chat-a", "chat-b"}

	var wg sync.WaitGroup
	errCh := make(chan error, workers*chats)
	for _, chatID := range chatIDs {
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(chatID string, i int) {
				defer wg.Done()
				err := st.Tx(ctx, testScope, chatID, func(tx agent.Tx) error {
					seq := tx.Revision() + 1
					if err := tx.AppendEvents(agent.StoredEvent{
						Seq: seq, Type: agent.EventMessage, TurnID: fmt.Sprintf("%s-turn-%d", chatID, i),
						Payload: json.RawMessage(fmt.Sprintf(`{"i":%d}`, i)),
					}); err != nil {
						return err
					}
					return tx.UpsertTurn(agent.TurnRow{
						TurnID: fmt.Sprintf("%s-turn-%d", chatID, i), Status: agent.TurnComplete, Revision: seq,
					})
				})
				if err != nil {
					errCh <- fmt.Errorf("%s worker %d: %w", chatID, i, err)
				}
			}(chatID, i)
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Tx: %v", err)
	}

	for _, chatID := range chatIDs {
		lc := mustLoad(t, st, testScope, chatID)
		if lc.Revision != workers || len(lc.Events) != workers {
			t.Fatalf("%s revision/events = %d/%d, want %d/%d", chatID, lc.Revision, len(lc.Events), workers, workers)
		}
		seen := make(map[uint64]bool, workers)
		for i, e := range lc.Events {
			if e.Seq != uint64(i+1) {
				t.Fatalf("%s event %d Seq = %d, want %d", chatID, i, e.Seq, i+1)
			}
			if seen[e.Seq] {
				t.Fatalf("%s duplicate Seq %d", chatID, e.Seq)
			}
			seen[e.Seq] = true
		}
		if turns := loadTurns(t, st, testScope, chatID); len(turns) != workers {
			t.Fatalf("%s turns = %d, want %d", chatID, len(turns), workers)
		}
	}
}

// ── 9. G2 事件保留 / 压缩 ───────────────────────────────────────

// boltSeedEvents 写入 n 条事件；每条与快照同事务（镜像生产路径 agent Chat.emit）。
func boltSeedEvents(t *testing.T, st *Store, scope agent.Scope, chatID string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		seq := uint64(i)
		if err := st.Tx(context.Background(), scope, chatID, func(tx agent.Tx) error {
			if err := tx.AppendEvents(agent.StoredEvent{
				Seq: seq, Type: agent.EventMessage, At: baseTime.Add(time.Duration(i) * time.Second),
			}); err != nil {
				return err
			}
			return tx.SaveSnapshot(agent.Snapshot{
				ChatID: chatID, Revision: seq,
				Chat: agent.ChatState{ChatID: chatID, Status: agent.ChatIdle},
			})
		}); err != nil {
			t.Fatalf("seed event %d: %v", i, err)
		}
	}
}

// wantEventSeq 断言事件 Seq 严格升序、连续覆盖 [from, to]；from=0 表示空日志。
func wantEventSeq(t *testing.T, events []agent.StoredEvent, from, to uint64) {
	t.Helper()
	if from == 0 && to == 0 {
		if len(events) != 0 {
			t.Fatalf("events = %d, want 0", len(events))
		}
		return
	}
	if want := int(to-from) + 1; len(events) != want {
		t.Fatalf("events = %d, want %d (seq %d..%d)", len(events), want, from, to)
	}
	for i, ev := range events {
		if got := uint64(i) + from; ev.Seq != got {
			t.Fatalf("event[%d].Seq = %d, want %d", i, ev.Seq, got)
		}
	}
}

// TestBoltPruneEventsKeepsRevisionAndSnapshot：显式 prune 只裁事件；revision/快照
// 不变；越界 upto 截到 revision；Close/Open 后仍然如此。
func TestBoltPruneEventsKeepsRevisionAndSnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	closed := false
	closeStore := func() {
		if !closed {
			closed = true
			if err := st.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		}
	}
	defer func() {
		closeStore()
		_ = os.RemoveAll(dir)
	}()

	boltSeedEvents(t, st, testScope, "chat-1", 10)

	removed, err := st.PruneEvents(ctx, testScope, "chat-1", 5)
	if err != nil {
		t.Fatalf("PruneEvents(5): %v", err)
	}
	if removed != 5 {
		t.Fatalf("removed = %d, want 5", removed)
	}
	lc := mustLoad(t, st, testScope, "chat-1")
	if lc.Revision != 10 {
		t.Fatalf("Revision = %d, want 10 (never rewinds)", lc.Revision)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 10 || lc.Status != agent.ChatIdle {
		t.Fatalf("snapshot/status changed by prune: %+v / %q", lc.Snapshot, lc.Status)
	}
	wantEventSeq(t, lc.Events, 6, 10)

	// 幂等；upto=0 no-op；不存在 chat → ErrStoreNotFound（不建库）。
	if removed, err = st.PruneEvents(ctx, testScope, "chat-1", 5); err != nil || removed != 0 {
		t.Fatalf("second PruneEvents(5) = %d, %v; want 0, nil", removed, err)
	}
	if removed, err = st.PruneEvents(ctx, testScope, "chat-1", 0); err != nil || removed != 0 {
		t.Fatalf("PruneEvents(0) = %d, %v; want 0, nil", removed, err)
	}
	if removed, err = st.PruneEvents(ctx, testScope, "chat-none", 5); !errors.Is(err, agent.ErrStoreNotFound) || removed != 0 {
		t.Fatalf("PruneEvents(missing) = %d, %v; want 0, ErrStoreNotFound", removed, err)
	}
	if _, err := os.Stat(st.chatPath(testScope, "chat-none")); !os.IsNotExist(err) {
		t.Fatalf("PruneEvents created db for missing chat: %v", err)
	}

	// 新事件从 revision+1 继续；窗口保留。
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if got := tx.Revision(); got != 10 {
			t.Fatalf("Tx.Revision after prune = %d, want 10", got)
		}
		if err := tx.AppendEvents(
			agent.StoredEvent{Seq: 11, Type: agent.EventChatIdle},
			agent.StoredEvent{Seq: 12, Type: agent.EventChatIdle},
		); err != nil {
			return err
		}
		return tx.SaveSnapshot(agent.Snapshot{
			ChatID: "chat-1", Revision: 12,
			Chat: agent.ChatState{ChatID: "chat-1", Status: agent.ChatIdle},
		})
	}); err != nil {
		t.Fatalf("append after prune: %v", err)
	}
	wantEventSeq(t, mustLoad(t, st, testScope, "chat-1").Events, 6, 12)

	// 越界：截到 revision（事件为空，快照锚点保留）。
	removed, err = st.PruneEvents(ctx, testScope, "chat-1", 99)
	if err != nil {
		t.Fatalf("PruneEvents(99): %v", err)
	}
	if removed != 7 {
		t.Fatalf("removed = %d, want 7", removed)
	}
	lc = mustLoad(t, st, testScope, "chat-1")
	wantEventSeq(t, lc.Events, 0, 0)
	if lc.Revision != 12 || lc.Snapshot == nil || lc.Snapshot.Revision != 12 {
		t.Fatalf("after prune-to-revision rev/snap = %d/%+v", lc.Revision, lc.Snapshot)
	}

	// Close/Open 后事件仍为空、revision/快照仍在，可继续写 seq 13。
	closeStore()
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	st = st2
	closed = false
	lc = mustLoad(t, st, testScope, "chat-1")
	wantEventSeq(t, lc.Events, 0, 0)
	if lc.Revision != 12 || lc.Snapshot == nil || lc.Snapshot.Revision != 12 {
		t.Fatalf("after reopen rev/snap = %d/%+v", lc.Revision, lc.Snapshot)
	}
	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		return tx.AppendEvents(agent.StoredEvent{Seq: 13, Type: agent.EventMessage})
	}); err != nil {
		t.Fatalf("append after reopen: %v", err)
	}
	wantEventSeq(t, mustLoad(t, st, testScope, "chat-1").Events, 13, 13)
}

// TestBoltEventRetentionOption：WithEventRetention(n) 在 AppendEvents 同一事务内
// 裁到最近 n 条；不裁新事件；Close/Open 后窗口持久化，重开后继续滑动。
func TestBoltEventRetentionOption(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir, WithEventRetention(3))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	closed := false
	closeStore := func() {
		if !closed {
			closed = true
			if err := st.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		}
	}
	defer func() {
		closeStore()
		_ = os.RemoveAll(dir)
	}()

	boltSeedEvents(t, st, testScope, "chat-1", 10)
	lc := mustLoad(t, st, testScope, "chat-1")
	if lc.Revision != 10 {
		t.Fatalf("Revision = %d, want 10", lc.Revision)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 10 {
		t.Fatalf("snapshot = %+v, want revision 10", lc.Snapshot)
	}
	wantEventSeq(t, lc.Events, 8, 10)

	if err := st.Tx(ctx, testScope, "chat-1", func(tx agent.Tx) error {
		if err := tx.AppendEvents(agent.StoredEvent{Seq: 11, Type: agent.EventMessage}); err != nil {
			return err
		}
		return tx.SaveSnapshot(agent.Snapshot{
			ChatID: "chat-1", Revision: 11,
			Chat: agent.ChatState{ChatID: "chat-1", Status: agent.ChatIdle},
		})
	}); err != nil {
		t.Fatalf("append with retention: %v", err)
	}
	wantEventSeq(t, mustLoad(t, st, testScope, "chat-1").Events, 9, 11)

	// 重开（不带 retention）：已裁掉的前缀不会复活。
	closeStore()
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	st = st2
	closed = false
	lc = mustLoad(t, st, testScope, "chat-1")
	wantEventSeq(t, lc.Events, 9, 11)
	if lc.Revision != 11 || lc.Snapshot == nil || lc.Snapshot.Revision != 11 {
		t.Fatalf("after reopen rev/snap = %d/%+v", lc.Revision, lc.Snapshot)
	}
}

// TestBoltPruneThenResumeAndFork：自动保留 + prune 到底（事件为空）后，
// Close/Open + 新 Agent ResumeChat 与 ForkChat 仍从快照恢复。
func TestBoltPruneThenResumeAndFork(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st1, err := Open(dir, WithEventRetention(4))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	a1, err := agent.Init(agent.Config{
		Store: st1,
		Runner: agent.NewRecordingRunner(
			agent.TurnResult{Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "ok-1"}}},
			agent.TurnResult{Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "ok-2"}}},
		),
		Logger: quietLogger(),
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	c, err := a1.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{
		Scope: testScope, Storage: agent.StorageExternal,
	})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	chatID := c.ID()
	for i := 1; i <= 2; i++ {
		if r, err := c.Send(agent.Text(fmt.Sprintf("turn-%d", i))); err != nil || !r.Accepted {
			t.Fatalf("send %d: %+v %v", i, r, err)
		}
		waitFor(t, 10*time.Second, func() bool {
			s := c.State()
			return s.Turns == i && s.Idle
		})
	}

	pre := mustLoad(t, st1, testScope, chatID)
	if pre.Snapshot == nil || pre.Revision == 0 {
		t.Fatalf("missing snapshot/revision: %+v", pre)
	}
	if len(pre.Events) != 4 {
		t.Fatalf("retained events = %d, want 4", len(pre.Events))
	}
	preRevision := pre.Revision

	removed, err := st1.PruneEvents(ctx, testScope, chatID, preRevision)
	if err != nil {
		t.Fatalf("PruneEvents: %v", err)
	}
	if removed != len(pre.Events) {
		t.Fatalf("removed = %d, want %d", removed, len(pre.Events))
	}
	pruned := mustLoad(t, st1, testScope, chatID)
	wantEventSeq(t, pruned.Events, 0, 0)
	if pruned.Revision != preRevision || pruned.Snapshot == nil || pruned.Snapshot.Revision != preRevision {
		t.Fatalf("prune changed anchors: rev=%d snap=%+v", pruned.Revision, pruned.Snapshot)
	}
	if err := a1.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := st1.Close(); err != nil {
		t.Fatalf("store Close: %v", err)
	}

	// Close/Open 重开：事件仍为空，快照/revision 仍在。
	st2, err := Open(dir, WithEventRetention(4))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := st2.Close(); err != nil {
			t.Errorf("store2 Close: %v", err)
		}
		_ = os.RemoveAll(dir)
	}()
	if got := mustLoad(t, st2, testScope, chatID); len(got.Events) != 0 || got.Revision != preRevision {
		t.Fatalf("after reopen events/rev = %d/%d, want 0/%d", len(got.Events), got.Revision, preRevision)
	}

	a2, err := agent.Init(agent.Config{
		Store:  st2,
		Runner: agent.NewRecordingRunner(agent.TurnResult{Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "again"}}}),
		Logger: quietLogger(),
	}, nil)
	if err != nil {
		t.Fatalf("Init2: %v", err)
	}
	defer func() {
		if err := a2.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown2: %v", err)
		}
	}()
	c2, err := a2.ResumeChat(ctx, chatID, agent.WithScope(testScope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	restored := c2.Snapshot()
	if len(restored.Messages) != 4 || len(restored.Turns) != 2 {
		t.Fatalf("restored messages/turns = %d/%d, want 4/2", len(restored.Messages), len(restored.Turns))
	}
	for _, turn := range restored.Turns {
		if turn.Status != agent.TurnComplete {
			t.Fatalf("restored turn = %+v, want complete", turn)
		}
	}

	// Fork 只依赖快照。
	forked, err := a2.ForkChat(ctx, chatID, agent.ForkPoint{TurnID: restored.Turns[0].TurnID, MessageIndex: 2})
	if err != nil {
		t.Fatalf("ForkChat: %v", err)
	}
	if fs := forked.Snapshot(); len(fs.Messages) != 2 || len(fs.Turns) != 1 {
		t.Fatalf("fork messages/turns = %d/%d, want 2/1", len(fs.Messages), len(fs.Turns))
	}

	// 原 chat 继续：新事件从 revision+1 起，窗口保持 N 条。
	if r, err := c2.Send(agent.Text("after-prune")); err != nil || !r.Accepted {
		t.Fatalf("send after prune: %+v %v", r, err)
	}
	waitFor(t, 10*time.Second, func() bool {
		s := c2.State()
		return s.Turns == 3 && s.Idle
	})
	post := mustLoad(t, st2, testScope, chatID)
	if post.Revision <= preRevision {
		t.Fatalf("new events did not advance revision: %d -> %d", preRevision, post.Revision)
	}
	if len(post.Events) == 0 || len(post.Events) > 4 {
		t.Fatalf("retained events = %d, want 1..4", len(post.Events))
	}
	if last := post.Events[len(post.Events)-1].Seq; last != post.Revision {
		t.Fatalf("last retained seq = %d, want revision %d", last, post.Revision)
	}
	if got := c2.Snapshot().Messages; len(got) != 6 {
		t.Fatalf("messages after post-prune turn = %d, want 6", len(got))
	}
}

// TestConcurrentAppendWithRetention：不同 chat 并发 + 同 chat 由 bbolt 串行；
// 事件条数稳定（<=N）、seq 连续、revision == 追加总数，无 race。
func TestConcurrentAppendWithRetention(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStoreRetention(t, 5)

	const (
		chats   = 3
		workers = 20
	)
	chatIDs := make([]string, chats)
	for i := range chatIDs {
		chatIDs[i] = fmt.Sprintf("chat-%d", i)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, chats*workers)
	for _, chatID := range chatIDs {
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(chatID string, i int) {
				defer wg.Done()
				err := st.Tx(ctx, testScope, chatID, func(tx agent.Tx) error {
					seq := tx.Revision() + 1
					return tx.AppendEvents(agent.StoredEvent{
						Seq: seq, Type: agent.EventMessage, At: baseTime.Add(time.Duration(i) * time.Millisecond),
					})
				})
				if err != nil {
					errCh <- fmt.Errorf("%s worker %d: %w", chatID, i, err)
				}
			}(chatID, i)
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Tx: %v", err)
	}

	for _, chatID := range chatIDs {
		lc := mustLoad(t, st, testScope, chatID)
		if lc.Revision != workers {
			t.Fatalf("%s revision = %d, want %d", chatID, lc.Revision, workers)
		}
		// 保留窗口 = min(revision, 5)，且一定是 revision 结尾的连续后缀。
		want := uint64(5)
		if uint64(workers) < want {
			want = uint64(workers)
		}
		wantEventSeq(t, lc.Events, lc.Revision-want+1, lc.Revision)
	}
}

// newTestStoreRetention 与 newTestStore 相同，但带事件保留配置。
func newTestStoreRetention(t *testing.T, n int) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir, WithEventRetention(n))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("RemoveAll: %v", err)
		}
	})
	return st, dir
}

// ── schema migration（G3） ──────────────────────────────────────────

// mustWriteRawMeta 直接写一行 meta（绕过 encodeMeta 的版本归一，用于构造旧版本库）。
func mustWriteRawMeta(t *testing.T, st *Store, scope agent.Scope, chatID string, rec data.Record) {
	t.Helper()
	db, err := st.dbFor(scope, chatID)
	if err != nil {
		t.Fatalf("dbFor: %v", err)
	}
	if err := db.Update(func(tx *data.Tx) error {
		return tx.Put(metaBucket, metaKey, rec)
	}); err != nil {
		t.Fatalf("write raw meta: %v", err)
	}
}

// mustReadRawMeta 读回 meta 的原始行（含 _key），用于断言迁移是否写回。
func mustReadRawMeta(t *testing.T, st *Store, scope agent.Scope, chatID string) data.Record {
	t.Helper()
	db, ok, err := st.openExisting(scope, chatID)
	if err != nil || !ok {
		t.Fatalf("openExisting (ok=%v): %v", ok, err)
	}
	var rec data.Record
	if err := db.View(func(tx *data.Tx) error {
		found, err := tx.Get(metaBucket, metaKey, &rec)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("meta missing")
		}
		return nil
	}); err != nil {
		t.Fatalf("read raw meta: %v", err)
	}
	return rec
}

// TestBoltLoadMigratesLegacySnapshot 覆盖 bbolt 读路径：
//   - meta.schema_version "0" + v0 snapshot wire → LoadChat 返回当前版本且字段保留；
//   - 迁移结果写回 meta（schema_version "1"、snapshot wire 升到 1）；
//   - 再次 Load 不再迁移（meta/快照字节稳定）；
//   - 无快照的旧 meta（"0"）也把 meta 版本写回当前。
func TestBoltLoadMigratesLegacySnapshot(t *testing.T) {
	st, _ := newTestStore(t)
	const chatID = "chat-legacy"

	created := time.Unix(1700000000, 42).UTC()
	legacySnap := mustEncodeSnapshot(t, agent.Snapshot{
		ChatID:   chatID,
		Revision: 3,
		Chat:     agent.ChatState{ChatID: chatID, Status: agent.ChatIdle, Round: 2},
		Messages: []agent.Message{{ID: "m1", Role: agent.RoleUser, Text: "hello", CreatedAt: created}},
		Turns:    []agent.TurnState{{TurnID: "turn-1", Status: agent.TurnComplete}},
		Pending:  []agent.PendingWrite{{ID: "p1", Kind: agent.PendingToolWait, Ref: "call-1"}},
	})
	// 注意：直接用 data.Record 写 "0"，不能用 encodeMeta（它会把 0 归一为当前版本）。
	mustWriteRawMeta(t, st, testScope, chatID, data.Record{
		"chat_id":        chatID,
		"schema_version": "0",
		"revision":       "3",
		"status":         string(agent.ChatIdle),
		"snapshot":       string(legacySnap),
		"updated_at":     encTime(baseTime),
	})

	lc := mustLoad(t, st, testScope, chatID)
	if lc.SchemaVersion != agent.SnapshotSchemaVersion {
		t.Fatalf("LoadedChat.SchemaVersion = %d, want %d", lc.SchemaVersion, agent.SnapshotSchemaVersion)
	}
	if lc.Snapshot == nil || lc.Snapshot.SchemaVersion != agent.SnapshotSchemaVersion {
		t.Fatalf("Snapshot = %+v, want schema %d", lc.Snapshot, agent.SnapshotSchemaVersion)
	}
	if lc.Revision != 3 || lc.Status != agent.ChatIdle {
		t.Fatalf("revision/status = %d/%q, want 3/idle", lc.Revision, lc.Status)
	}
	if len(lc.Snapshot.Messages) != 1 || lc.Snapshot.Messages[0].Text != "hello" {
		t.Fatalf("legacy messages lost: %+v", lc.Snapshot.Messages)
	}
	if len(lc.Snapshot.Turns) != 1 || lc.Snapshot.Turns[0].TurnID != "turn-1" {
		t.Fatalf("legacy turns lost: %+v", lc.Snapshot.Turns)
	}
	if len(lc.Snapshot.Pending) != 1 || lc.Snapshot.Pending[0].Ref != "call-1" {
		t.Fatalf("legacy pending lost: %+v", lc.Snapshot.Pending)
	}

	// 写回：meta.schema_version 升到当前，snapshot wire 也升到当前。
	after := mustReadRawMeta(t, st, testScope, chatID)
	if got, err := recordInt(after, "schema_version"); err != nil || got != agent.SnapshotSchemaVersion {
		t.Fatalf("写回 schema_version = %d (err=%v), want %d", got, err, agent.SnapshotSchemaVersion)
	}
	if got := recordString(after, "snapshot"); !strings.Contains(got, `"schema_version":2`) {
		t.Fatalf("写回 snapshot wire 未升版本: %s", got)
	}
	// v2 写回：列表已迁移到组件行，meta 快照只承载非列表状态。
	metaSnap, err := decodeSnapshot([]byte(recordString(after, "snapshot")))
	if err != nil || metaSnap == nil {
		t.Fatalf("写回 meta 快照解码失败: %v", err)
	}
	if len(metaSnap.Messages) != 0 || len(metaSnap.Turns) != 0 {
		t.Fatalf("写回 meta 快照仍含列表: messages=%d turns=%d", len(metaSnap.Messages), len(metaSnap.Turns))
	}
	if got, err := recordInt(after, "state_version"); err != nil || got != 1 {
		t.Fatalf("写回 state_version = %d (err=%v), want 1", got, err)
	}
	if got, err := recordUint(after, "messages_count"); err != nil || got != 1 {
		t.Fatalf("写回 messages_count = %d (err=%v), want 1", got, err)
	}
	if got, err := recordUint(after, "turns_count"); err != nil || got != 1 {
		t.Fatalf("写回 turns_count = %d (err=%v), want 1", got, err)
	}
	if got := recordString(after, "updated_at"); got != encTime(baseTime) {
		t.Fatalf("迁移改写了 updated_at: %q", got)
	}

	// 再次 Load：已当前版本，不再迁移（meta/快照字节稳定）。
	again := mustLoad(t, st, testScope, chatID)
	if again.SchemaVersion != agent.SnapshotSchemaVersion || again.Snapshot == nil ||
		again.Snapshot.SchemaVersion != agent.SnapshotSchemaVersion {
		t.Fatalf("second Load = %+v", again)
	}
	stable := mustReadRawMeta(t, st, testScope, chatID)
	if !reflect.DeepEqual(after, stable) {
		t.Fatalf("second Load rewrote meta:\nfirst=%v\nsecond=%v", after, stable)
	}

	// 无快照的旧 meta（"0"）：只需写回 meta 版本，不报错。
	const emptyID = "chat-legacy-empty"
	mustWriteRawMeta(t, st, testScope, emptyID, data.Record{
		"chat_id":        emptyID,
		"schema_version": "0",
		"revision":       "0",
		"status":         string(agent.ChatCreated),
		"snapshot":       "",
		"updated_at":     encTime(baseTime),
	})
	empty := mustLoad(t, st, testScope, emptyID)
	if empty.SchemaVersion != agent.SnapshotSchemaVersion || empty.Snapshot != nil {
		t.Fatalf("empty legacy LoadedChat = %+v", empty)
	}
	if got, err := recordInt(mustReadRawMeta(t, st, testScope, emptyID), "schema_version"); err != nil || got != agent.SnapshotSchemaVersion {
		t.Fatalf("empty legacy 写回 schema_version = %d (err=%v), want %d", got, err, agent.SnapshotSchemaVersion)
	}
}

// TestBoltLoadRejectsFutureSchema 覆盖 bbolt 读路径：meta.schema_version "2"
// → ErrSchemaUnsupported，且不创建/改写任何内容（meta 行逐字段不变）。
func TestBoltLoadRejectsFutureSchema(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	const chatID = "chat-future"

	futureSnap := mustEncodeSnapshot(t, agent.Snapshot{
		ChatID:        chatID,
		SchemaVersion: agent.SnapshotSchemaVersion + 1,
		Revision:      2,
		Chat:          agent.ChatState{ChatID: chatID, Status: agent.ChatIdle},
	})
	original := data.Record{
		"_key":           metaKey, // tx.Get 回填 _key，这里预置以便逐字段比对
		"chat_id":        chatID,
		"schema_version": fmt.Sprintf("%d", agent.SnapshotSchemaVersion+1),
		"revision":       "2",
		"status":         string(agent.ChatIdle),
		"snapshot":       string(futureSnap),
		"updated_at":     encTime(baseTime),
	}
	mustWriteRawMeta(t, st, testScope, chatID, original)

	if _, err := st.LoadChat(ctx, testScope, chatID); !errors.Is(err, agent.ErrSchemaUnsupported) {
		t.Fatalf("LoadChat(future schema) = %v, want ErrSchemaUnsupported", err)
	}
	if got := mustReadRawMeta(t, st, testScope, chatID); !reflect.DeepEqual(got, original) {
		t.Fatalf("future-schema Load 改写了 meta:\nbefore=%v\nafter=%v", original, got)
	}

	// 再次确认：未来版本不会被"归一"写回为当前版本。
	if got, err := recordInt(mustReadRawMeta(t, st, testScope, chatID), "schema_version"); err != nil || got != agent.SnapshotSchemaVersion+1 {
		t.Fatalf("schema_version = %d (err=%v), want %d", got, err, agent.SnapshotSchemaVersion+1)
	}
}

func TestBoltArtifactSnapshotRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st1, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	a1, err := agent.Init(agent.Config{Store: st1, Logger: quietLogger()}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	c, err := a1.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{
		Scope: testScope, Storage: agent.StorageExternal,
	})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	chatID := c.ID()

	if r, err := c.PutArtifact("report.md", "file:///out/report-v1.md",
		agent.WithArtifactSize(128), agent.WithArtifactSHA256("sha-v1"),
		agent.WithArtifactMeta(map[string]string{"mime": "text/markdown", "origin": "tool"})); err != nil || !r.Accepted {
		t.Fatalf("put v1: %+v %v", r, err)
	}
	waitFor(t, 10*time.Second, func() bool { return len(c.ArtifactList()) == 1 })
	if r, err := c.PutArtifact("report.md", "file:///out/report-v2.md",
		agent.WithArtifactSize(256), agent.WithArtifactSHA256("sha-v2"),
		agent.WithArtifactMeta(map[string]string{"mime": "text/markdown", "origin": "tool"})); err != nil || !r.Accepted {
		t.Fatalf("put v2: %+v %v", r, err)
	}
	if r, err := c.PutArtifact("a.md", "file:///out/a.md"); err != nil || !r.Accepted {
		t.Fatalf("put a.md: %+v %v", r, err)
	}
	waitFor(t, 10*time.Second, func() bool {
		list := c.ArtifactList()
		if len(list) != 2 {
			return false
		}
		return list[1].Version == 2
	})

	// 关闭前：快照 wire（内嵌 Snapshot，无手工字段清单）必须已带 artifacts。
	pre := mustLoad(t, st1, testScope, chatID)
	if pre.Snapshot == nil || len(pre.Snapshot.Artifacts) != 2 {
		t.Fatalf("pre-close snapshot artifacts = %+v", pre.Snapshot)
	}
	if pre.Snapshot.Chat.Artifacts != 2 {
		t.Fatalf("pre-close ChatState.Artifacts = %d", pre.Snapshot.Chat.Artifacts)
	}

	if err := a1.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := st1.Close(); err != nil {
		t.Fatalf("store Close: %v", err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := st2.Close(); err != nil {
			t.Errorf("store2 Close: %v", err)
		}
		_ = os.RemoveAll(dir)
	}()

	// codec 读回：排序、版本、URI/Size/SHA256/Meta 保真（Meta 为独立 map）。
	lc := mustLoad(t, st2, testScope, chatID)
	if lc.Snapshot == nil || len(lc.Snapshot.Artifacts) != 2 {
		t.Fatalf("decoded artifacts = %+v", lc.Snapshot)
	}
	decoded := lc.Snapshot.Artifacts
	if decoded[0].Name != "a.md" || decoded[0].Version != 1 || decoded[0].URI != "file:///out/a.md" {
		t.Fatalf("decoded[0] = %+v", decoded[0])
	}
	rep := decoded[1]
	if rep.Name != "report.md" || rep.Version != 2 || rep.URI != "file:///out/report-v2.md" ||
		rep.Size != 256 || rep.SHA256 != "sha-v2" {
		t.Fatalf("decoded report = %+v", rep)
	}
	if rep.Meta["mime"] != "text/markdown" || rep.Meta["origin"] != "tool" {
		t.Fatalf("decoded report meta = %+v", rep.Meta)
	}

	// 修改解码结果不得影响库内快照：重新 LoadChat 仍是原值。
	decoded[1].Meta["mime"] = "mutated"
	if again := mustLoad(t, st2, testScope, chatID); again.Snapshot.Artifacts[1].Meta["mime"] != "text/markdown" {
		t.Fatalf("mutation leaked into store: %+v", again.Snapshot.Artifacts[1].Meta)
	}

	// Resume 后 Chat 可用同一快照重建 artifacts（恢复路径也走 codec）。
	a2, err := agent.Init(agent.Config{Store: st2, Logger: quietLogger()}, nil)
	if err != nil {
		t.Fatalf("Init2: %v", err)
	}
	defer func() {
		if err := a2.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown2: %v", err)
		}
	}()
	c2, err := a2.ResumeChat(ctx, chatID, agent.WithScope(testScope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	restored := c2.ArtifactList()
	if len(restored) != 2 {
		t.Fatalf("restored artifacts = %+v", restored)
	}
	got := restored[1]
	if got.Version != 2 || got.URI != "file:///out/report-v2.md" || got.Meta["origin"] != "tool" {
		t.Fatalf("restored report = %+v", got)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatalf("restored updated_at is zero")
	}
}

// TestBoltComponentDeltaRoundTrip 覆盖 schema v2 组件行的增量写入与组装：
// 命令级 delta 落盘后，LoadChat 组装的快照必须与内存快照字节一致，
// 且 meta 只保留非列表状态（列表在组件行里）。
func TestBoltComponentDeltaRoundTrip(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	runner := agent.NewRecordingRunner(agent.TurnResult{
		Messages: []agent.Message{{Role: agent.RoleAssistant, Text: "hi"}},
	})
	a, err := agent.Init(agent.Config{Store: st, Runner: runner, Logger: quietLogger()}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}

	c, err := a.CreateChat([]agent.Target{{Agent: "default"}}, agent.ChatOptions{
		Scope: testScope, Storage: agent.StorageExternal,
	})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}

	if r, err := c.Send(agent.Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}
	waitFor(t, 5*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	if r, err := c.OpenAsk("ask1", "", "continue?", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open ask = %+v, %v", r, err)
	}
	waitFor(t, 5*time.Second, func() bool { return len(c.AskList(agent.AskPending)) == 1 })
	if r, err := a.AnswerAsk("ask1", "yes"); err != nil || !r.Accepted {
		t.Fatalf("answer ask = %+v, %v", r, err)
	}
	waitFor(t, 5*time.Second, func() bool { return len(c.AskList(agent.AskAnswered)) == 1 })

	if r, err := c.PutArtifact("report.md", "file:///out/report.md"); err != nil || !r.Accepted {
		t.Fatalf("artifact = %+v, %v", r, err)
	}
	waitFor(t, 5*time.Second, func() bool { return len(c.ArtifactList()) == 1 })

	lc := mustLoad(t, st, testScope, c.ID())
	if lc.Snapshot == nil {
		t.Fatal("LoadChat returned nil snapshot")
	}
	gotRaw := mustEncodeSnapshot(t, *lc.Snapshot)
	wantRaw := mustEncodeSnapshot(t, c.Snapshot())
	if !bytes.Equal(gotRaw, wantRaw) {
		t.Fatalf("assembled snapshot != memory snapshot: got=%s want=%s", gotRaw, wantRaw)
	}

	// meta 只承载非列表状态；水位与组件行一致。
	raw := mustReadRawMeta(t, st, testScope, c.ID())
	if got, err := recordInt(raw, "state_version"); err != nil || got != 1 {
		t.Fatalf("state_version = %d (err=%v), want 1", got, err)
	}
	snap := c.Snapshot()
	if got, err := recordUint(raw, "messages_count"); err != nil || got != uint64(len(snap.Messages)) {
		t.Fatalf("messages_count = %d (err=%v), want %d", got, err, len(snap.Messages))
	}
	if got, err := recordUint(raw, "turns_count"); err != nil || got != uint64(len(snap.Turns)) {
		t.Fatalf("turns_count = %d (err=%v), want %d", got, err, len(snap.Turns))
	}
	metaSnap, err := decodeSnapshot([]byte(recordString(raw, "snapshot")))
	if err != nil || metaSnap == nil {
		t.Fatalf("meta snapshot decode: %v", err)
	}
	if len(metaSnap.Messages) != 0 || len(metaSnap.Turns) != 0 {
		t.Fatalf("meta snapshot must not carry lists: messages=%d turns=%d",
			len(metaSnap.Messages), len(metaSnap.Turns))
	}

	// 组件行数与快照消息数一致：证明命令级 delta 没有重写历史。
	db, ok, err := st.openExisting(testScope, c.ID())
	if err != nil || !ok {
		t.Fatalf("openExisting: ok=%v err=%v", ok, err)
	}
	rows := 0
	if err := db.View(func(tx *data.Tx) error {
		return tx.ForEach(stateMessagesBucket, func(_ string, _ data.Record) error {
			rows++
			return nil
		})
	}); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if rows != len(snap.Messages) {
		t.Fatalf("message rows = %d, want %d", rows, len(snap.Messages))
	}

	// 重开 Agent resume：组件行必须完整还原（含 ask/artifact）。
	if err := a.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	a2, err := agent.Init(agent.Config{Store: st, Runner: runner, Logger: quietLogger()}, nil)
	if err != nil {
		t.Fatalf("Init2: %v", err)
	}
	defer a2.Shutdown(ctx)
	c2, err := a2.ResumeChat(ctx, c.ID(), agent.WithScope(testScope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	restored := c2.Snapshot()
	if restored.Revision < snap.Revision {
		t.Fatalf("resumed revision = %d, want >= %d", restored.Revision, snap.Revision)
	}
	// 时间经 JSON 往返会丢失单调时钟读数，用快照 wire 比较列表内容。
	gotPart := mustEncodeSnapshot(t, agent.Snapshot{
		Messages: restored.Messages, Turns: restored.Turns,
		Asks: restored.Asks, Artifacts: restored.Artifacts,
	})
	wantPart := mustEncodeSnapshot(t, agent.Snapshot{
		Messages: snap.Messages, Turns: snap.Turns,
		Asks: snap.Asks, Artifacts: snap.Artifacts,
	})
	if !bytes.Equal(gotPart, wantPart) {
		t.Fatalf("resume mismatch: got=%s want=%s", gotPart, wantPart)
	}
}

// BenchmarkBoltLoadChatLongHistory 记录长历史下的恢复组装成本（一次性 O(历史)）。
func BenchmarkBoltLoadChatLongHistory(b *testing.B) {
	ctx := context.Background()
	dir := b.TempDir()
	st, err := Open(dir)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })

	msgs := make([]agent.Message, 1000)
	for i := range msgs {
		msgs[i] = agent.Message{ID: fmt.Sprintf("m%d", i), Role: agent.RoleUser, Text: "history message"}
	}
	turns := make([]agent.TurnState, 50)
	for i := range turns {
		steps := make([]agent.StepState, 5)
		for j := range steps {
			steps[j] = agent.StepState{Index: j, Status: agent.StepComplete}
		}
		turns[i] = agent.TurnState{TurnID: fmt.Sprintf("turn-%d", i), Status: agent.TurnComplete, Steps: steps}
	}
	snap := agent.Snapshot{
		ChatID:        "bench-chat",
		SchemaVersion: agent.SnapshotSchemaVersion,
		Revision:      1234,
		Chat:          agent.ChatState{ChatID: "bench-chat", Status: agent.ChatIdle, Revision: 1234},
		Messages:      msgs,
		Turns:         turns,
	}
	if err := st.Tx(ctx, testScope, "bench-chat", func(tx agent.Tx) error {
		return tx.SaveSnapshot(snap)
	}); err != nil {
		b.Fatalf("seed: %v", err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lc, err := st.LoadChat(ctx, testScope, "bench-chat")
		if err != nil {
			b.Fatalf("LoadChat: %v", err)
		}
		if len(lc.Snapshot.Messages) != len(msgs) || len(lc.Snapshot.Turns) != len(turns) {
			b.Fatalf("assembled size mismatch")
		}
	}
}

// TestBoltDeltaBootstrapsLegacySnapshot 覆盖旧格式尚未懒迁移时的增量提交：
// 事务内先组件化（一次性 O(n)），再按正确基准应用 delta。
func TestBoltDeltaBootstrapsLegacySnapshot(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	const chatID = "chat-delta-legacy"

	legacy := mustEncodeSnapshot(t, agent.Snapshot{
		ChatID:        chatID,
		SchemaVersion: agent.SnapshotSchemaVersion,
		Revision:      2,
		Chat:          agent.ChatState{ChatID: chatID, Status: agent.ChatIdle, Revision: 2},
		Messages: []agent.Message{
			{ID: "m1", Role: agent.RoleUser, Text: "one"},
			{ID: "m2", Role: agent.RoleAssistant, Text: "two"},
		},
		Turns: []agent.TurnState{{TurnID: "turn-1", Status: agent.TurnComplete}},
	})
	mustWriteRawMeta(t, st, testScope, chatID, data.Record{
		"chat_id":        chatID,
		"schema_version": fmt.Sprintf("%d", agent.SnapshotSchemaVersion),
		"revision":       "2",
		"status":         string(agent.ChatIdle),
		"snapshot":       string(legacy),
		"updated_at":     encTime(baseTime),
	})

	if err := st.Tx(ctx, testScope, chatID, func(tx agent.Tx) error {
		return tx.(agent.DeltaTx).CommitSnapshotDelta(agent.SnapshotDelta{
			Revision:      3,
			Meta:          agent.Snapshot{ChatID: chatID, SchemaVersion: agent.SnapshotSchemaVersion, Revision: 3, Chat: agent.ChatState{ChatID: chatID, Status: agent.ChatIdle, Revision: 3}},
			Messages:      []agent.Message{{ID: "m3", Role: agent.RoleUser, Text: "three"}},
			MessagesCount: 3,
			TurnsCount:    1,
			Turns:         []agent.TurnDelta{{Index: 0, Turn: agent.TurnState{TurnID: "turn-1", Status: agent.TurnComplete}}},
		})
	}); err != nil {
		t.Fatalf("delta on legacy: %v", err)
	}

	lc := mustLoad(t, st, testScope, chatID)
	if lc.Snapshot == nil || len(lc.Snapshot.Messages) != 3 || len(lc.Snapshot.Turns) != 1 {
		t.Fatalf("assembled = %+v", lc.Snapshot)
	}
	raw := mustReadRawMeta(t, st, testScope, chatID)
	if got, err := recordInt(raw, "state_version"); err != nil || got != 1 {
		t.Fatalf("state_version = %d (err=%v), want 1", got, err)
	}
}
