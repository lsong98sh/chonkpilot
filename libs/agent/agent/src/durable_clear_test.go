package agent

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// batchClearStore 记录命令日志删除走的是逐条还是批量通道。
type batchClearStore struct {
	*MemoryStore

	mu      sync.Mutex
	single  int
	batches [][]string
	clears  int
}

func (s *batchClearStore) RemoveCommand(ctx context.Context, scope Scope, chatID, id string) error {
	s.mu.Lock()
	s.single++
	s.mu.Unlock()
	return s.MemoryStore.RemoveCommand(ctx, scope, chatID, id)
}

func (s *batchClearStore) RemoveCommands(ctx context.Context, scope Scope, chatID string, ids []string) error {
	s.mu.Lock()
	s.batches = append(s.batches, append([]string(nil), ids...))
	s.mu.Unlock()
	return s.MemoryStore.RemoveCommands(ctx, scope, chatID, ids)
}

func (s *batchClearStore) ClearCommands(ctx context.Context, scope Scope, chatID string) error {
	s.mu.Lock()
	s.clears++
	s.mu.Unlock()
	return s.MemoryStore.ClearCommands(ctx, scope, chatID)
}

func (s *batchClearStore) counts() (single int, batchIDs []string, clears int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.batches {
		batchIDs = append(batchIDs, b...)
	}
	return s.single, batchIDs, s.clears
}

// TestClearQueueTake 验证批量取出的正确性（取出的 id 不能被原地前移覆盖）。
func TestClearQueueTake(t *testing.T) {
	q := newClearQueue()
	const n = 300
	for i := 0; i < n; i++ {
		q.push(fmt.Sprintf("cmd_%03d", i))
	}
	var got []string
	for {
		ids := q.take(128)
		if len(ids) == 0 {
			break
		}
		got = append(got, ids...)
	}
	if len(got) != n {
		t.Fatalf("took %d ids, want %d", len(got), n)
	}
	for i, id := range got {
		if want := fmt.Sprintf("cmd_%03d", i); id != want {
			t.Fatalf("id[%d] = %q, want %q (order corrupted)", i, id, want)
		}
	}
}

// TestDurableClearUsesBatchPath 锁定：Store 支持批量能力时，loop 不再逐条
// RemoveCommand，而是由清除 goroutine 按批提交，且行最终被删干净。
func TestDurableClearUsesBatchPath(t *testing.T) {
	store := &batchClearStore{MemoryStore: NewMemoryStore()}
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Send(Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}

	waitFor(t, 3*time.Second, func() bool {
		recs, _ := store.LoadCommands(context.Background(), scope, c.ID())
		return len(recs) == 0
	})

	single, batchIDs, _ := store.counts()
	if single != 0 {
		t.Fatalf("single RemoveCommand calls = %d, want 0 (batch path)", single)
	}
	if len(batchIDs) == 0 {
		t.Fatal("no batch RemoveCommands call observed")
	}
}

// TestDeleteClearsCommandLogInOneCall 锁定 Delete 路径走 ClearCommands。
func TestDeleteClearsCommandLogInOneCall(t *testing.T) {
	store := &batchClearStore{MemoryStore: NewMemoryStore()}
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Send(Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}
	waitFor(t, 3*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	if r, err := c.Delete(); err != nil || !r.Accepted {
		t.Fatalf("delete = %+v, %v", r, err)
	}
	waitFor(t, 3*time.Second, func() bool {
		_, _, clears := store.counts()
		return clears > 0
	})
	if recs, _ := store.LoadCommands(context.Background(), scope, c.ID()); len(recs) != 0 {
		t.Fatalf("command log after delete = %+v", recs)
	}
}
