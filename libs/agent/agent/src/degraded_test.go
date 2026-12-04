package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// toggleTxStore 在 fail=true 后让所有 Tx 失败，用于验证"持久化失败 → 会话降级"。
type toggleTxStore struct {
	*MemoryStore
	fail atomic.Bool
	boom error
}

func (s *toggleTxStore) Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error {
	if s.fail.Load() {
		return s.boom
	}
	return s.MemoryStore.Tx(ctx, scope, chatID, fn)
}

// TestPersistFailureDegradesChatToReadOnly 锁定 fail-closed 语义：
//   - 首次 Tx 失败后会话进入 degraded（只读），并在飞轮被取消；
//   - 后续变更类命令在 enqueue 就以 CodeStoreFailure 拒绝，不再写命令日志；
//   - 降级不静默：Degraded() 能给出原因。
func TestPersistFailureDegradesChatToReadOnly(t *testing.T) {
	boom := errors.New("disk full")
	store := &toggleTxStore{MemoryStore: NewMemoryStore(), boom: boom}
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
	if err := c.Degraded(); err != nil {
		t.Fatalf("fresh chat degraded: %v", err)
	}

	store.fail.Store(true)

	// 这条命令在入队时仍被接受；失败发生在 loop 内的事件持久化。
	r, err := c.Send(Text("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Accepted {
		t.Fatalf("first send = %+v, want accepted (failure happens in loop)", r)
	}

	waitFor(t, 2*time.Second, func() bool { return c.Degraded() != nil })
	if c.Degraded() == nil {
		t.Fatal("chat not degraded after persist failure")
	}
	// 降级必须对快照消费者可见（前端据此提示并禁用输入）。
	if st := c.State(); !st.Degraded || st.DegradedReason == "" {
		t.Fatalf("ChatState degraded not exposed: %+v", st)
	}

	// 降级后：变更类命令在 enqueue 直接拒绝，且不写命令日志。
	before, _ := store.LoadCommands(context.Background(), scope, c.ID())
	r2, err := c.Send(Text("again"))
	if err != nil {
		t.Fatal(err)
	}
	if r2.Accepted || r2.Code != CodeStoreFailure {
		t.Fatalf("send after degrade = %+v, want rejected CodeStoreFailure", r2)
	}
	after, _ := store.LoadCommands(context.Background(), scope, c.ID())
	if len(after) > len(before) {
		t.Fatalf("rejected command wrote a command log row: before=%d after=%d", len(before), len(after))
	}

	// 内存态保留首个用户消息（不落盘但对外可见），恢复靠重启 + 命令重放。
	if got := c.Snapshot().Messages; len(got) == 0 {
		t.Fatal("in-memory message lost after degrade")
	}
}
