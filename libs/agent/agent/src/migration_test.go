package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestMigrateSnapshotNoopAndHighVersion 覆盖：已当前版本 no-op；未来版本拒绝且不改写。
func TestMigrateSnapshotNoopAndHighVersion(t *testing.T) {
	s := &Snapshot{ChatID: "c1", SchemaVersion: SnapshotSchemaVersion}
	if err := MigrateSnapshot(s, DefaultSnapshotMigrations); err != nil {
		t.Fatalf("MigrateSnapshot(current) = %v, want nil", err)
	}
	if s.SchemaVersion != SnapshotSchemaVersion {
		t.Fatalf("current version mutated to %d", s.SchemaVersion)
	}

	// nil map 等价于 DefaultSnapshotMigrations：对未来版本仍要拒绝。
	future := &Snapshot{ChatID: "c1", SchemaVersion: SnapshotSchemaVersion + 1}
	err := MigrateSnapshot(future, nil)
	if !errors.Is(err, ErrSchemaUnsupported) {
		t.Fatalf("MigrateSnapshot(v%d) = %v, want ErrSchemaUnsupported", SnapshotSchemaVersion+1, err)
	}
	if future.SchemaVersion != SnapshotSchemaVersion+1 {
		t.Fatalf("future snapshot mutated to %d", future.SchemaVersion)
	}
}

// TestMigrateSnapshotMissingMigration 覆盖：缺迁移 → ErrSchemaMigration（不静默）；
// nil 函数等价于缺迁移；nil 快照返回 error（不 panic）。
func TestMigrateSnapshotMissingMigration(t *testing.T) {
	legacy := &Snapshot{ChatID: "c1", SchemaVersion: 0}
	if err := MigrateSnapshot(legacy, map[int]SnapshotMigration{}); !errors.Is(err, ErrSchemaMigration) {
		t.Fatalf("MigrateSnapshot(v0, empty map) = %v, want ErrSchemaMigration", err)
	}
	if legacy.SchemaVersion != 0 {
		t.Fatalf("failed migration mutated schema = %d, want 0", legacy.SchemaVersion)
	}

	if err := MigrateSnapshot(legacy, map[int]SnapshotMigration{0: nil}); !errors.Is(err, ErrSchemaMigration) {
		t.Fatalf("MigrateSnapshot(v0, nil fn) = %v, want ErrSchemaMigration", err)
	}

	if err := MigrateSnapshot(nil, DefaultSnapshotMigrations); err == nil {
		t.Fatal("MigrateSnapshot(nil) = nil, want error")
	}
}

// TestMigrateSnapshotCustomChain 覆盖：自定义迁移只执行一次、版本推进到当前；
// 重复调用（已当前版本）不再执行迁移（幂等）。
func TestMigrateSnapshotCustomChain(t *testing.T) {
	calls := 0
	migrations := map[int]SnapshotMigration{
		0: func(s *Snapshot) error {
			calls++
			s.ChatID = "migrated"
			s.Messages = append(s.Messages, Message{ID: "m1", Role: RoleUser, Text: "hello"})
			return nil
		},
		1: func(s *Snapshot) error {
			calls++
			return nil
		},
	}

	s := &Snapshot{ChatID: "orig", SchemaVersion: 0}
	if err := MigrateSnapshot(s, migrations); err != nil {
		t.Fatalf("MigrateSnapshot(v0) = %v", err)
	}
	if calls != 2 {
		t.Fatalf("migration calls = %d, want 2 (0->1, 1->2)", calls)
	}
	if s.SchemaVersion != SnapshotSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", s.SchemaVersion, SnapshotSchemaVersion)
	}
	if s.ChatID != "migrated" || len(s.Messages) != 1 || s.Messages[0].ID != "m1" {
		t.Fatalf("migration effects missing: %+v", s)
	}

	if err := MigrateSnapshot(s, migrations); err != nil {
		t.Fatalf("MigrateSnapshot(current) = %v", err)
	}
	if calls != 2 {
		t.Fatalf("idempotent re-run executed migration again: calls = %d", calls)
	}
}

// TestMemoryStoreLoadMigratesLegacySnapshot 覆盖 MemoryStore 读路径：v0 快照在
// 深拷贝上迁移到当前版本、字段保留；内部记录不被就地改动；未来版本拒绝。
func TestMemoryStoreLoadMigratesLegacySnapshot(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	st := NewMemoryStore()
	created := time.Unix(1700000000, 123456789).UTC()

	// 直接构造内部记录：快照 vi 版本 0（包内测试可访问），并带消息/Turn/Pending。
	legacy := &Snapshot{
		ChatID:        "chat_legacy",
		SchemaVersion: 0,
		Revision:      7,
		Chat:          ChatState{ChatID: "chat_legacy", Status: ChatIdle, Round: 2},
		Messages:      []Message{{ID: "m1", Role: RoleUser, Text: "hello", CreatedAt: created}},
		Turns:         []TurnState{{TurnID: "turn-1", Status: TurnComplete}},
		Pending:       []PendingWrite{{ID: "p1", Kind: PendingToolWait, Ref: "call-1"}},
	}
	legacyKey := memChatKey{scope: scope, chatID: "chat_legacy"}
	st.mu.Lock()
	rec := newMemChatRecord(scope, "chat_legacy")
	rec.revision = 7
	rec.status = ChatIdle
	seed := SplitSnapshot(*legacy)
	rec.meta = &seed.Meta
	rec.messages = append([]Message(nil), seed.Messages...)
	rec.turns, rec.steps, rec.requests = copyPersistedTurns(seed.Turns)
	st.chats[legacyKey] = rec
	st.mu.Unlock()

	lc := msTestLoad(t, st, scope, "chat_legacy")
	if lc.SchemaVersion != SnapshotSchemaVersion {
		t.Fatalf("LoadedChat.SchemaVersion = %d, want %d", lc.SchemaVersion, SnapshotSchemaVersion)
	}
	if lc.Snapshot == nil || lc.Snapshot.SchemaVersion != SnapshotSchemaVersion {
		t.Fatalf("Snapshot = %+v, want schema %d", lc.Snapshot, SnapshotSchemaVersion)
	}
	if lc.Revision != 7 || lc.Status != ChatIdle {
		t.Fatalf("revision/status = %d/%q, want 7/idle", lc.Revision, lc.Status)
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

	// 迁移只发生在返回的深拷贝上：内部记录仍是 v0、字段未被改写。
	st.mu.RLock()
	stored := st.chats[legacyKey].meta
	st.mu.RUnlock()
	if stored == nil || stored.SchemaVersion != 0 {
		t.Fatalf("internal snapshot mutated: %+v", stored)
	}
	if stored.Chat.Round != 2 {
		t.Fatalf("internal snapshot chat mutated: %+v", stored.Chat)
	}

	// 未来版本：读路径拒绝，不返回部分结果。
	futureKey := memChatKey{scope: scope, chatID: "chat_future"}
	st.mu.Lock()
	frec := newMemChatRecord(scope, "chat_future")
	frec.meta = &Snapshot{ChatID: "chat_future", SchemaVersion: SnapshotSchemaVersion + 1}
	st.chats[futureKey] = frec
	st.mu.Unlock()
	if _, err := st.LoadChat(ctx, scope, "chat_future"); !errors.Is(err, ErrSchemaUnsupported) {
		t.Fatalf("LoadChat(future) = %v, want ErrSchemaUnsupported", err)
	}

	// 无快照的 chat 仍带当前版本、不报错。
	if err := st.Tx(ctx, scope, "chat_empty", func(Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	empty := msTestLoad(t, st, scope, "chat_empty")
	if empty.SchemaVersion != SnapshotSchemaVersion || empty.Snapshot != nil {
		t.Fatalf("empty chat LoadedChat = %+v", empty)
	}
}
