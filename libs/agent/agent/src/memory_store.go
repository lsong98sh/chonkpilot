package agent

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// MemoryStore 是 StorageMemory 的 Store 实现：事件日志、快照与派生物都在
// 进程内，不产生任何 DB 写入。它与 Disk 实现同一端口、同一语义，因此临时
// 会话 / 测试 / subagent 不降级功能（见 docs/agent-runtime-optimization.md §5.8）。
//
// Tx 串行化并原子提交：
//   - 全库一把 RWMutex；LoadChat 只读，Tx 独占。
//   - 事务在 chat 记录的 staged 副本上工作；fn 或任一操作出错即丢弃副本，
//     不会出现"部分写入"。
type MemoryStore struct {
	mu    sync.RWMutex
	chats map[memChatKey]*memChatRecord
	// retention 是事件保留条数（<=0 表示无限保留，默认）。自动裁剪只在
	// AppendEvents 内执行，见 memTx.trimRetained；显式压缩见 PruneEvents。
	retention int
}

var (
	_ Store        = (*MemoryStore)(nil)
	_ Tx           = (*memTx)(nil)
	_ CommandStore = (*MemoryStore)(nil)
	_ EventPruner  = (*MemoryStore)(nil)
)

// MemoryStoreOption 配置 MemoryStore 的可选行为。
type MemoryStoreOption func(*MemoryStore)

// WithEventRetention 只保留最近 n 条事件（G2 自动压缩）；n <= 0 = 无限保留。
//
// 裁剪发生在 AppendEvents 成功之后（同一 staged 记录、同一提交），不会裁掉
// 本事务刚追加的新事件。SaveSnapshot 不触发裁剪（避免与事件写入的时序竞态）。
func WithEventRetention(n int) MemoryStoreOption {
	return func(m *MemoryStore) {
		if n < 0 {
			n = 0
		}
		m.retention = n
	}
}

// NewMemoryStore 创建空的进程内 Store。不传选项 = 无限保留事件（历史行为）。
func NewMemoryStore(opts ...MemoryStoreOption) *MemoryStore {
	m := &MemoryStore{chats: make(map[memChatKey]*memChatRecord)}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// LoadChat 返回 chat 的只读副本。快照、事件与 Inbox 均深拷贝；Inbox 保持插入
// 顺序。chat 不存在时返回 ErrStoreNotFound。
//
// 读路径的 schema 处理（G3）：深拷贝后再对快照调 MigrateSnapshot（内部记录绝不
// 被就地改动）。旧版本快照在内存里迁移到当前版本返回；缺少迁移 → ErrSchemaMigration；
// 高于当前版本 → ErrSchemaUnsupported。LoadedChat.SchemaVersion 恒为当前版本。
func (m *MemoryStore) LoadChat(ctx context.Context, scope Scope, chatID string) (LoadedChat, error) {
	if err := ctx.Err(); err != nil {
		return LoadedChat{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.chats[memChatKey{scope: scope, chatID: chatID}]
	if !ok {
		return LoadedChat{}, ErrStoreNotFound
	}
	out := rec.loaded()
	if out.Snapshot != nil {
		if err := MigrateSnapshot(out.Snapshot, DefaultSnapshotMigrations); err != nil {
			return LoadedChat{}, err
		}
	}
	out.SchemaVersion = SnapshotSchemaVersion
	return out, nil
}

// Tx 在 chat 上执行一个串行化、原子的事务。
//
// chat 不存在时惰性创建（Status=ChatCreated、revision=0），CreateChat 因此
// 可以只通过 AppendEvents 落第一个事件。fn 返回错误、或事务内任一操作失败，
// 都表示不提交任何改动；此时惰性创建的 chat 也不会留下。
func (m *MemoryStore) Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if fn == nil {
		return nil
	}

	key := memChatKey{scope: scope, chatID: chatID}
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, exists := m.chats[key]
	staged := newMemChatRecord(scope, chatID)
	if exists {
		staged = cur.clone()
	}

	tx := &memTx{rec: staged, retention: m.retention}
	if err := fn(tx); err != nil {
		return err
	}
	if tx.err != nil {
		return tx.err
	}

	if exists {
		*cur = *staged
	} else {
		m.chats[key] = staged
	}
	return nil
}

// ChatCount 返回 Store 中 chat 记录数（按 scope+chatID 隔离）。供测试与诊断使用。
func (m *MemoryStore) ChatCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.chats)
}

// AppendCommand 追加一条 durable mailbox 命令。同一 ID 重复 append 是幂等的
// （不重复排队、不改变原始顺序）；按首次 append 顺序保存。chat 不存在时惰性
// 创建记录（与 Tx 一致）。命令日志不占 revision/Seq。
func (m *MemoryStore) AppendCommand(ctx context.Context, scope Scope, chatID string, rec CommandRecord) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if rec.ID == "" {
		return fmt.Errorf("memory store: empty command id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	key := memChatKey{scope: scope, chatID: chatID}
	r, ok := m.chats[key]
	if !ok {
		r = newMemChatRecord(scope, chatID)
		m.chats[key] = r
	}
	if _, dup := r.commands[rec.ID]; dup {
		return nil
	}
	if rec.ChatID == "" {
		rec.ChatID = chatID
	}
	r.commands[rec.ID] = stCopyCommandRecord(rec)
	r.commandOrder = append(r.commandOrder, rec.ID)
	return nil
}

// LoadCommands 按 append 顺序返回命令日志副本；为空返回 nil。
func (m *MemoryStore) LoadCommands(ctx context.Context, scope Scope, chatID string) ([]CommandRecord, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.chats[memChatKey{scope: scope, chatID: chatID}]
	if !ok || len(r.commands) == 0 {
		return nil, nil
	}
	out := make([]CommandRecord, 0, len(r.commands))
	for _, id := range r.commandOrder {
		rec, ok := r.commands[id]
		if !ok {
			continue
		}
		out = append(out, stCopyCommandRecord(rec))
	}
	// 防御：不在顺序表中的行（正常流程不会出现）追加在末尾。
	seen := make(map[string]struct{}, len(out))
	for _, rec := range out {
		seen[rec.ID] = struct{}{}
	}
	for id, rec := range r.commands {
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, stCopyCommandRecord(rec))
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// RemoveCommand 删除命令日志行；不存在时幂等成功。
func (m *MemoryStore) RemoveCommand(ctx context.Context, scope Scope, chatID, id string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.chats[memChatKey{scope: scope, chatID: chatID}]
	if !ok {
		return nil
	}
	if _, ok := r.commands[id]; !ok {
		return nil
	}
	delete(r.commands, id)
	for i, v := range r.commandOrder {
		if v == id {
			r.commandOrder = append(r.commandOrder[:i], r.commandOrder[i+1:]...)
			break
		}
	}
	return nil
}

// PruneEvents 是 EventPruner 的实现：删除 Seq <= uptoSeq 的事件（G2 显式压缩）。
//
// 语义：
//   - 只动事件日志；revision、快照、inbox、turns、命令日志都不变；
//   - uptoSeq 超过当前 revision 时按 revision 截断（不报错），即"裁剪到底"。
//     此时事件日志可为空，恢复完全依赖快照锚点；
//   - 幂等：重复 prune 同一 uptoSeq 返回 0；
//   - chat 不存在 → ErrStoreNotFound（与 LoadChat 一致）。
func (m *MemoryStore) PruneEvents(ctx context.Context, scope Scope, chatID string, uptoSeq uint64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.chats[memChatKey{scope: scope, chatID: chatID}]
	if !ok {
		return 0, ErrStoreNotFound
	}
	events, removed := pruneRetainedEvents(rec.events, uptoSeq)
	if removed > 0 {
		rec.events = events
	}
	return removed, nil
}

// pruneRetainedEvents 返回删除 seq <= uptoSeq 后的事件后缀与删除条数。
// 事件按 Seq 升序且连续，故用二分定位第一个保留事件；uptoSeq >= revision
// 自然退化为清空。返回的新切片不与入参共享底层数组。
func pruneRetainedEvents(events []StoredEvent, uptoSeq uint64) ([]StoredEvent, int) {
	cut := sort.Search(len(events), func(i int) bool { return events[i].Seq > uptoSeq })
	if cut == 0 {
		return events, 0
	}
	return append([]StoredEvent(nil), events[cut:]...), cut
}

// memTx 是 MemoryStore 的事务句柄；调用方不得在 fn 返回后继续使用。
type memTx struct {
	rec *memChatRecord
	// retention 是所属 Store 的事件保留条数（<=0 = 无限）。
	retention int
	// err 是粘性错误：事务内任何操作失败后，即使 fn 吞掉错误并返回 nil，
	// Tx 也不会提交（"commit nothing"）。
	err error
}

func (t *memTx) Revision() uint64 { return t.rec.revision }

func (t *memTx) abort(err error) error {
	if t.err == nil {
		t.err = err
	}
	return t.err
}

// AppendEvents 追加事件；每个 Seq 必须严格等于 revision+1、revision+2……。
// 否则返回 ErrRevisionConflict，且整个事务不提交。Payload 按字节拷贝。
func (t *memTx) AppendEvents(events ...StoredEvent) error {
	if t.err != nil {
		return t.err
	}
	if len(events) == 0 {
		return nil
	}
	base := t.rec.revision
	for i, e := range events {
		want := base + uint64(i) + 1
		if e.Seq != want {
			return t.abort(fmt.Errorf("%w: chat %s revision %d, event %d has seq %d, want %d",
				ErrRevisionConflict, t.rec.chatID, base, i, e.Seq, want))
		}
	}
	for _, e := range events {
		t.rec.events = append(t.rec.events, stCopyStoredEvent(e))
	}
	t.rec.revision = base + uint64(len(events))
	t.trimRetained()
	return nil
}

// trimRetained 按保留策略裁掉最旧的事件（在 staged 记录上，随事务原子提交）。
//
// 时机说明（G2）：裁剪在 AppendEvents 之后立即发生，**不依赖**同一事务里将来
// 的 SaveSnapshot。快照是恢复锚点，这里从不触碰 snapshot/revision：
//   - 生产路径 Chat.emit 每个事件都在同一事务里写快照，因此被裁掉的前缀总已被
//     之前事务提交的快照覆盖；resume/fork 只读快照，不重放事件；
//   - 只保留最后 n 条，本事务刚追加的新事件永远不会被裁掉。
func (t *memTx) trimRetained() {
	if t.retention <= 0 {
		return
	}
	overflow := len(t.rec.events) - t.retention
	if overflow <= 0 {
		return
	}
	// 复制尾部：不与旧底层数组共享，被裁事件的内存可回收。
	t.rec.events = append([]StoredEvent(nil), t.rec.events[overflow:]...)
}

// SaveSnapshot 保存快照的深拷贝。revision 只增不减；非空 Chat.Status 更新
// chat 状态。SchemaVersion 为 0 时归一为当前版本；高于当前版本时返回
// ErrSchemaUnsupported 且整个事务不提交。
func (t *memTx) SaveSnapshot(s Snapshot) error {
	if t.err != nil {
		return t.err
	}
	if s.SchemaVersion > SnapshotSchemaVersion {
		return t.abort(fmt.Errorf("%w: chat %s snapshot schema %d > supported %d",
			ErrSchemaUnsupported, t.rec.chatID, s.SchemaVersion, SnapshotSchemaVersion))
	}
	if s.SchemaVersion == 0 {
		s.SchemaVersion = SnapshotSchemaVersion
	}
	snap := stCopySnapshot(&s)
	t.rec.snapshot = snap
	if snap.Revision > t.rec.revision {
		t.rec.revision = snap.Revision
	}
	if snap.Chat.Status != "" {
		t.rec.status = snap.Chat.Status
	}
	return nil
}

// UpsertTurn 按 TurnID 写入或覆盖 TurnRow。
func (t *memTx) UpsertTurn(turn TurnRow) error {
	if t.err != nil {
		return t.err
	}
	t.rec.turns[turn.TurnID] = turn
	return nil
}

// CommitInbox 按 ID 写入 / 覆盖 Inbox 条目。Insertion order 只在首次出现时
// 追加，因此重复提交是幂等的；已存在条目的状态（queued/claimed/...）被保留。
func (t *memTx) CommitInbox(ids []string, msgs []Message) error {
	if t.err != nil {
		return t.err
	}
	for i := range msgs {
		msg := msgs[i]
		id := msg.ID
		if i < len(ids) && ids[i] != "" {
			id = ids[i]
		}
		if id == "" {
			continue
		}
		t.putInbox(id, msg)
	}
	return nil
}

func (t *memTx) putInbox(id string, msg Message) {
	cur, exists := t.rec.inbox[id]
	item := InboxItem{
		ID:        id,
		ChatID:    t.rec.chatID,
		Message:   stCopyMessage(msg),
		Delivery:  msg.Delivery,
		Request:   stCopyRequest(msg.Request),
		Mentions:  stCopyStrings(msg.Mentions),
		CreatedAt: msg.CreatedAt,
	}
	if item.Message.ID == "" {
		item.Message.ID = id
	}
	if exists {
		item.SessionID = cur.SessionID
		item.Status = cur.Status
		item.BlockedFor = cur.BlockedFor
		if item.CreatedAt.IsZero() {
			item.CreatedAt = cur.CreatedAt
		}
	} else {
		item.Status = InboxQueued
		t.rec.inboxOrder = append(t.rec.inboxOrder, id)
	}
	t.rec.inbox[id] = item
}

// RemoveInbox 按 ID 删除 Inbox 条目；不存在时不报错。
func (t *memTx) RemoveInbox(id string) error {
	if t.err != nil {
		return t.err
	}
	if _, ok := t.rec.inbox[id]; !ok {
		return nil
	}
	delete(t.rec.inbox, id)
	for i, v := range t.rec.inboxOrder {
		if v == id {
			t.rec.inboxOrder = append(t.rec.inboxOrder[:i], t.rec.inboxOrder[i+1:]...)
			break
		}
	}
	return nil
}
