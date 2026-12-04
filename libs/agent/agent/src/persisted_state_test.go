package agent

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
)

// deltaRecorder 包装 MemoryStore，记录每条命令提交的 SnapshotDelta。
type deltaRecorder struct {
	*MemoryStore
	mu     sync.Mutex
	deltas []SnapshotDelta
}

func (r *deltaRecorder) Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error {
	return r.MemoryStore.Tx(ctx, scope, chatID, func(tx Tx) error {
		return fn(&recordingTx{Tx: tx, rec: r})
	})
}

func (r *deltaRecorder) snapshotDeltas() []SnapshotDelta {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SnapshotDelta(nil), r.deltas...)
}

type recordingTx struct {
	Tx
	rec *deltaRecorder
}

func (t *recordingTx) CommitSnapshotDelta(d SnapshotDelta) error {
	t.rec.mu.Lock()
	t.rec.deltas = append(t.rec.deltas, d)
	t.rec.mu.Unlock()
	dt, ok := t.Tx.(DeltaTx)
	if !ok {
		panic("recordingTx: inner Tx does not implement DeltaTx")
	}
	return dt.CommitSnapshotDelta(d)
}

// assertPersistedEqualsMemory 断言 Store 组装出的快照与内存快照完全一致。
func assertPersistedEqualsMemory(t *testing.T, store *MemoryStore, scope Scope, c *Chat) {
	t.Helper()
	lc, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatalf("LoadChat: %v", err)
	}
	if lc.Snapshot == nil {
		t.Fatal("LoadChat returned nil snapshot")
	}
	got := cloneSnapshot(*lc.Snapshot)
	want := c.Snapshot()
	gv, wv := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := 0; i < gv.NumField(); i++ {
		name := gv.Type().Field(i).Name
		gf, wf := gv.Field(i).Interface(), wv.Field(i).Interface()
		if !reflect.DeepEqual(gf, wf) {
			t.Fatalf("snapshot field %s differs: got=%#v want=%#v", name, gf, wf)
		}
	}
}

// TestSnapshotDeltaRoundTrip 覆盖组件化持久化的往返一致性：
// 每条命令后 Store 组装结果必须与内存快照深度相等（消息/轮/步骤/ask/task/artifact/成员）。
func TestSnapshotDeltaRoundTrip(t *testing.T) {
	store := NewMemoryStore()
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
	assertPersistedEqualsMemory(t, store, scope, c)

	// 1) 一轮完整对话
	if r, err := c.Send(Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	assertPersistedEqualsMemory(t, store, scope, c)

	// 2) Ask 打开与回答
	if r, err := c.OpenAsk("ask1", "", "continue?", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open ask = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })
	assertPersistedEqualsMemory(t, store, scope, c)
	if r, err := a.AnswerAsk("ask1", "yes"); err != nil || !r.Accepted {
		t.Fatalf("answer ask = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.AskList(AskAnswered)) == 1 })
	assertPersistedEqualsMemory(t, store, scope, c)

	// 3) 产物
	if r, err := c.PutArtifact("report.md", "file:///out/report.md"); err != nil || !r.Accepted {
		t.Fatalf("artifact = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.ArtifactList()) == 1 })
	assertPersistedEqualsMemory(t, store, scope, c)

	// 4) 成员增删
	if r, err := c.AddParticipant(Target{Agent: "second"}); err != nil || !r.Accepted {
		t.Fatalf("add member = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.Snapshot().Chat.Members) == 2 })
	assertPersistedEqualsMemory(t, store, scope, c)
	if r, err := c.RemoveParticipant("p2"); err != nil || !r.Accepted {
		t.Fatalf("remove member = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.Snapshot().Chat.Members) == 1 })
	assertPersistedEqualsMemory(t, store, scope, c)

	// 5) 第二轮对话
	if r, err := c.Send(Text("again")); err != nil || !r.Accepted {
		t.Fatalf("send2 = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })
	assertPersistedEqualsMemory(t, store, scope, c)
}

// TestSnapshotDeltaWriteAmplification 锁定"每命令只写变化分量"：
// 预置 500 条历史后，单条命令的 delta 只含新增消息与至多 2 个 turn 行。
func TestSnapshotDeltaWriteAmplification(t *testing.T) {
	store := &deltaRecorder{MemoryStore: NewMemoryStore()}
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	history := make([]Message, 500)
	for i := range history {
		history[i] = Message{ID: "hist_" + itoa(i), Role: RoleUser, Text: "old message"}
	}
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "hi"}}})

	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{
		Storage: StorageExternal, Scope: scope, History: history,
	})
	if err != nil {
		t.Fatal(err)
	}

	store.mu.Lock()
	store.deltas = nil
	store.mu.Unlock()

	if r, err := c.Send(Text("one more")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	deltas := store.snapshotDeltas()
	if len(deltas) == 0 {
		t.Fatal("no delta committed")
	}
	for _, d := range deltas {
		if len(d.Messages) > 1 {
			t.Fatalf("delta wrote %d messages, want <= 1 (history must not be rewritten)", len(d.Messages))
		}
		if len(d.Turns) > 1 {
			t.Fatalf("delta wrote %d turn rows, want <= 1", len(d.Turns))
		}
	}
	assertPersistedEqualsMemory(t, store.MemoryStore, scope, c)
}

// TestCommitSnapshotDeltaRollback 校验增量提交的连续性与事务回滚：
// 校验失败时消息/轮/版本都不得被修改。
func TestCommitSnapshotDeltaRollback(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	const chatID = "chat_delta_rollback"

	meta := Snapshot{
		ChatID:        chatID,
		SchemaVersion: SnapshotSchemaVersion,
		Revision:      1,
		Chat:          ChatState{ChatID: chatID, Status: ChatIdle, Revision: 1},
	}
	if err := store.Tx(ctx, scope, chatID, func(tx Tx) error {
		dt, ok := tx.(DeltaTx)
		if !ok {
			t.Fatal("MemoryStore tx does not implement DeltaTx")
		}
		return dt.CommitSnapshotDelta(SnapshotDelta{
			Revision:      1,
			Meta:          meta,
			Messages:      []Message{{ID: "m1", Role: RoleUser, Text: "hi"}},
			MessagesCount: 1,
			TurnsCount:    0,
		})
	}); err != nil {
		t.Fatalf("first delta: %v", err)
	}

	// 不连续的消息水位：整个事务回滚，store 保持第一版。
	err := store.Tx(ctx, scope, chatID, func(tx Tx) error {
		return tx.(DeltaTx).CommitSnapshotDelta(SnapshotDelta{
			Revision:      2,
			Meta:          meta,
			Messages:      []Message{{ID: "m2", Role: RoleAssistant, Text: "late"}},
			MessagesCount: 99,
		})
	})
	if err == nil {
		t.Fatal("discontinuous delta accepted")
	}

	lc, loadErr := store.LoadChat(ctx, scope, chatID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if lc.Snapshot == nil || len(lc.Snapshot.Messages) != 1 || lc.Snapshot.Revision != 1 {
		t.Fatalf("rollback failed: %+v", lc.Snapshot)
	}
}

// TestPersistedStateAssembly 校验唯一组装器的排序与拆分/组装往返。
func TestPersistedStateAssembly(t *testing.T) {
	p := PersistedState{
		Meta: Snapshot{
			ChatID: "c", SchemaVersion: SnapshotSchemaVersion, Revision: 3,
			Chat: ChatState{ChatID: "c", Status: ChatIdle, Revision: 3},
		},
		Messages: []Message{{ID: "m1"}, {ID: "m2"}},
		Turns: []PersistedTurn{
			{Turn: TurnState{TurnID: "t1", Status: TurnComplete}, Steps: []StepState{{Index: 1}, {Index: 0}}},
			{Turn: TurnState{TurnID: "t2", Status: TurnRunning}},
		},
		Tasks:     []TaskState{{ID: "task-b"}, {ID: "task-a"}},
		Asks:      []AskState{{ID: "ask-b"}, {ID: "ask-a"}},
		Artifacts: []ArtifactState{{Name: "z.md"}, {Name: "a.md"}},
	}
	snap := p.Snapshot()
	if got := []string{snap.Tasks[0].ID, snap.Tasks[1].ID}; got[0] != "task-a" || got[1] != "task-b" {
		t.Fatalf("tasks not sorted: %v", got)
	}
	if got := []string{snap.Asks[0].ID, snap.Asks[1].ID}; got[0] != "ask-a" || got[1] != "ask-b" {
		t.Fatalf("asks not sorted: %v", got)
	}
	if got := []string{snap.Artifacts[0].Name, snap.Artifacts[1].Name}; got[0] != "a.md" || got[1] != "z.md" {
		t.Fatalf("artifacts not sorted: %v", got)
	}
	if got := []int{snap.Turns[0].Steps[0].Index, snap.Turns[0].Steps[1].Index}; got[0] != 0 || got[1] != 1 {
		t.Fatalf("steps not sorted: %v", got)
	}
	if snap.Turns[0].TurnID != "t1" || snap.Turns[1].TurnID != "t2" {
		t.Fatalf("turn order not preserved: %+v", snap.Turns)
	}

	// 拆分后重新组装：列表内容保持一致（顺序按组装规则）。
	back := SplitSnapshot(snap).Snapshot()
	if !reflect.DeepEqual(back.Messages, snap.Messages) ||
		!reflect.DeepEqual(back.Tasks, snap.Tasks) ||
		!reflect.DeepEqual(back.Asks, snap.Asks) ||
		!reflect.DeepEqual(back.Artifacts, snap.Artifacts) ||
		!reflect.DeepEqual(back.Turns, snap.Turns) {
		t.Fatalf("split->assemble mismatch:\n got=%+v\nwant=%+v", back, snap)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// TestCommandReplayBoundToCrashWindow 锁定：durable 命令重放规模只与
// "已接受但未处理完"的命令有关，与会话历史长度无关。
func TestCommandReplayBoundToCrashWindow(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	history := make([]Message, 1000)
	for i := range history {
		history[i] = Message{ID: "hist", Role: RoleUser, Text: "old"}
	}
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(ctx)
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{
		Storage: StorageExternal, Scope: scope, History: history,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCommand(ctx, scope, c.ID(), CommandRecord{
		ID: "pending_1", ChatID: c.ID(), Kind: "send", Payload: []byte(`{"text":"x"}`), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	recs, err := store.LoadCommands(ctx, scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("command log = %d rows, want 1 (history must not be replayed)", len(recs))
	}
}

// txCounterStore 统计 Tx 调用次数，用于验证启动期只做一次 checkpoint。
type txCounterStore struct {
	*MemoryStore
	mu sync.Mutex
	n  int
}

func (s *txCounterStore) Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.MemoryStore.Tx(ctx, scope, chatID, fn)
}

func (s *txCounterStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// TestStartupCheckpointIsSingleTx 锁定启动期事件合并为一个事务：
// 建会话/恢复不再"每个事件一次 O(历史) 快照写"。
func TestStartupCheckpointIsSingleTx(t *testing.T) {
	ctx := context.Background()
	store := &txCounterStore{MemoryStore: NewMemoryStore()}
	scope := Scope{Tenant: "t"}
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(ctx)
	history := make([]Message, 100)
	for i := range history {
		history[i] = Message{ID: "h", Role: RoleUser, Text: "old"}
	}
	before := store.count()
	if _, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{
		Storage: StorageExternal, Scope: scope, History: history,
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.count() - before; got != 1 {
		t.Fatalf("startup Tx calls = %d, want 1 (single checkpoint)", got)
	}
}

// TestSnapshotTurnCacheMatchesFullBuild 锁定 turn 缓存与全量 build 等价。
func TestSnapshotTurnCacheMatchesFullBuild(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c := newChat(a, "chat_cache", Scope{}, StorageMemory, ChatOptions{}, a.mem,
		[]Target{{Agent: "default"}})

	// 构造两轮 + 步骤，模拟多命令后的状态。
	c.messages = []Message{{ID: "m1", Text: "a"}, {ID: "m2", Text: "b"}}
	c.turns = []TurnState{
		{TurnID: "t1", Status: TurnComplete, Steps: []StepState{{Index: 0, Status: StepComplete}}},
		{TurnID: "t2", Status: TurnRunning, Steps: []StepState{{Index: 0, Status: StepRunning}}},
	}

	c.batch = &eventBatch{}
	c.dirtyTurns = map[int]struct{}{1: {}}
	pub := c.buildSnapshot(1) // 缓存首次建立 + 刷新脏轮
	c.batch = nil
	c.resetDirty()

	c.snapTurns = nil
	full := c.buildSnapshot(2)
	if !reflect.DeepEqual(pub.Turns, full.Turns) {
		t.Fatalf("cached turns != full build: cached=%+v full=%+v", pub.Turns, full.Turns)
	}
}
