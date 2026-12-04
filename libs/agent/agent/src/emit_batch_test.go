package agent

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// txCountStore 记录 Tx 调用次数，用于验证"每条命令一次事务"。
type txCountStore struct {
	*MemoryStore
	tx atomic.Int64
}

func (s *txCountStore) Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error {
	s.tx.Add(1)
	return s.MemoryStore.Tx(ctx, scope, chatID, fn)
}

// TestEmitBatchesPerCommand 锁定 per-command checkpoint：
// 一条命令内产生的多个事件必须在同一事务里落盘（send 命令通常产生
// chat_busy / turn_started / message_committed 等多个事件）。
func TestEmitBatchesPerCommand(t *testing.T) {
	store := &txCountStore{MemoryStore: NewMemoryStore()}
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "hi"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	// 建会话本身会 emit chat_created（1 次事务）；从这里开始计数。
	store.tx.Store(0)

	if r, err := c.Send(Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	// send 命令 + turn_done 命令 = 2 次事务。若按事件逐条写，这里会 ≥ 6。
	if got := store.tx.Load(); got != 2 {
		t.Fatalf("Tx calls = %d, want 2 (one per command)", got)
	}

	// 最后一次快照必须包含本轮全部结果（批量写入没有丢事件/丢状态）。
	loaded, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Snapshot == nil || len(loaded.Snapshot.Messages) != 2 {
		t.Fatalf("persisted snapshot messages = %+v", loaded.Snapshot)
	}
	if loaded.Snapshot.Revision != c.Snapshot().Revision {
		t.Fatalf("persisted revision = %d, memory = %d", loaded.Snapshot.Revision, c.Snapshot().Revision)
	}
}
