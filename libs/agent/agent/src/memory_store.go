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
	_ Store             = (*MemoryStore)(nil)
	_ Tx                = (*memTx)(nil)
	_ CommandBatchStore = (*MemoryStore)(nil)
	_ EventPruner       = (*MemoryStore)(nil)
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
// chat 不存在时惰性创建（Status=ChatCreated、revision=0）。事务直接作用于权威
// 记录，并用 undo log 实现回滚：每个写操作登记撤销函数，fn 返回错误或任一操作
// 失败时按逆序撤销，成功则提交。相比整记录深拷贝，每命令只付 O(变化) 的拷贝
// （schema v2 组件化存储，见 persisted_state.go）。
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

	rec, exists := m.chats[key]
	if !exists {
		rec = newMemChatRecord(scope, chatID)
	}
	tx := &memTx{store: m, rec: rec, created: !exists, retention: m.retention}
	if err := fn(tx); err != nil {
		tx.rollback()
		return err
	}
	if tx.err != nil {
		tx.rollback()
		return tx.err
	}
	if tx.trimPending {
		tx.trimRetained()
	}
	if !exists {
		m.chats[key] = rec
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

// RemoveCommands 批量删除命令日志行；不存在的 ID 忽略（幂等）。
func (m *MemoryStore) RemoveCommands(ctx context.Context, scope Scope, chatID string, ids []string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.chats[memChatKey{scope: scope, chatID: chatID}]
	if !ok {
		return nil
	}
	drop := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		drop[id] = struct{}{}
	}
	for id := range drop {
		delete(r.commands, id)
	}
	kept := r.commandOrder[:0]
	for _, id := range r.commandOrder {
		if _, gone := drop[id]; !gone {
			kept = append(kept, id)
		}
	}
	r.commandOrder = kept
	return nil
}

// ClearCommands 清空命令日志（Delete 路径）；幂等。
func (m *MemoryStore) ClearCommands(ctx context.Context, scope Scope, chatID string) error {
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
	clear(r.commands)
	r.commandOrder = nil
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

// memTx 是 MemoryStore 的事务句柄：直接修改权威记录，并用 undo log 支持回滚。
// 只登记本事务实际触碰的分量，因此每命令成本与变化量成正比（schema v2）。
// 调用方不得在 fn 返回后继续使用。
type memTx struct {
	store *MemoryStore
	rec   *memChatRecord
	// created 表示事务开始时 chat 不存在；仅成功时插入。
	created bool
	// retention 是所属 Store 的事件保留条数（<=0 = 无限）。
	retention int
	// err 是粘性错误：事务内任何操作失败后，即使 fn 吞掉错误并返回 nil，
	// Tx 也不会提交（"commit nothing"）。
	err error
	// undo 是逆序撤销函数栈。
	undo []func()
	// trimPending 表示本事务追加过事件，提交时按保留策略裁剪。
	trimPending bool
}

func (t *memTx) addUndo(fn func()) { t.undo = append(t.undo, fn) }

func (t *memTx) rollback() {
	for i := len(t.undo) - 1; i >= 0; i-- {
		t.undo[i]()
	}
	t.undo = nil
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
	oldLen, oldRev := len(t.rec.events), t.rec.revision
	for _, e := range events {
		t.rec.events = append(t.rec.events, stCopyStoredEvent(e))
	}
	t.rec.revision = base + uint64(len(events))
	t.trimPending = true
	t.addUndo(func() {
		for i := oldLen; i < len(t.rec.events); i++ {
			t.rec.events[i] = StoredEvent{}
		}
		t.rec.events = t.rec.events[:oldLen]
		t.rec.revision = oldRev
	})
	return nil
}

// trimRetained 按保留策略裁掉最旧的事件（提交时调用，随事务结果生效）。
//
// 时机说明（G2）：裁剪在事务成功提交前发生，**不依赖**同一事务里将来的
// SaveSnapshot。快照是恢复锚点，这里从不触碰 snapshot/revision：
//   - 生产路径每条命令的事件与状态在同一事务里提交，因此被裁掉的前缀总已被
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

// stateRefs 是记录全部组件引用的快照；整快照替换失败时按引用恢复。
type stateRefs struct {
	meta      *Snapshot
	messages  []Message
	turns     []TurnState
	steps     map[int][]StepState
	requests  map[int]*RequestEnvelope
	asks      map[string]AskState
	tasks     map[string]TaskState
	artifacts map[string]ArtifactState
	revision  uint64
	status    ChatStatus
}

func (t *memTx) captureState() stateRefs {
	return stateRefs{
		meta:      t.rec.meta,
		messages:  t.rec.messages,
		turns:     t.rec.turns,
		steps:     t.rec.steps,
		requests:  t.rec.requests,
		asks:      t.rec.asks,
		tasks:     t.rec.tasks,
		artifacts: t.rec.artifacts,
		revision:  t.rec.revision,
		status:    t.rec.status,
	}
}

func (t *memTx) restoreState(r stateRefs) {
	t.rec.meta = r.meta
	t.rec.messages = r.messages
	t.rec.turns = r.turns
	t.rec.steps = r.steps
	t.rec.requests = r.requests
	t.rec.asks = r.asks
	t.rec.tasks = r.tasks
	t.rec.artifacts = r.artifacts
	t.rec.revision = r.revision
	t.rec.status = r.status
}

// SaveSnapshot 保存整快照（整体替换组件）。revision 只增不减；非空 Chat.Status
// 更新 chat 状态。SchemaVersion 为 0 时归一为当前版本；高于当前版本时返回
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

	undo := t.captureState()
	t.addUndo(func() { t.restoreState(undo) })

	split := SplitSnapshot(s)
	meta := stCopySnapshot(&split.Meta)
	meta.SchemaVersion = s.SchemaVersion
	t.rec.meta = meta
	t.rec.messages = copyMessages(split.Messages)
	t.rec.turns, t.rec.steps, t.rec.requests = copyPersistedTurns(split.Turns)
	t.rec.asks = copyAskMap(split.Asks)
	t.rec.tasks = copyTaskMap(split.Tasks)
	t.rec.artifacts = copyArtifactMap(split.Artifacts)

	if s.Revision > t.rec.revision {
		t.rec.revision = s.Revision
	}
	if s.Chat.Status != "" {
		t.rec.status = s.Chat.Status
	}
	return nil
}

// CommitSnapshotDelta 提交一条命令的增量：meta + 新消息 + 变更 turn/step/request
// + asks/tasks/artifacts。先做全部连续性校验，再落变更（失败整体回滚）。
func (t *memTx) CommitSnapshotDelta(d SnapshotDelta) error {
	if t.err != nil {
		return t.err
	}
	if d.Meta.SchemaVersion > SnapshotSchemaVersion {
		return t.abort(fmt.Errorf("%w: chat %s snapshot schema %d > supported %d",
			ErrSchemaUnsupported, t.rec.chatID, d.Meta.SchemaVersion, SnapshotSchemaVersion))
	}
	if d.Revision < t.rec.revision {
		return t.abort(fmt.Errorf("%w: chat %s delta revision %d < current %d",
			ErrRevisionConflict, t.rec.chatID, d.Revision, t.rec.revision))
	}
	wantMsgs := len(t.rec.messages) + len(d.Messages)
	if d.MessagesCount != wantMsgs {
		return t.abort(fmt.Errorf("memory store: chat %s message continuity: %d + %d != %d",
			t.rec.chatID, len(t.rec.messages), len(d.Messages), d.MessagesCount))
	}
	if d.TurnsCount < len(t.rec.turns) {
		return t.abort(fmt.Errorf("memory store: chat %s turn continuity: %d < %d",
			t.rec.chatID, d.TurnsCount, len(t.rec.turns)))
	}
	for _, td := range d.Turns {
		if td.Index < 0 || td.Index > len(t.rec.turns) || td.Index >= d.TurnsCount {
			return t.abort(fmt.Errorf("memory store: chat %s turn delta index %d out of range (have %d, total %d)",
				t.rec.chatID, td.Index, len(t.rec.turns), d.TurnsCount))
		}
	}

	oldMeta, oldRev, oldStatus := t.rec.meta, t.rec.revision, t.rec.status
	t.addUndo(func() {
		t.rec.meta = oldMeta
		t.rec.revision = oldRev
		t.rec.status = oldStatus
	})

	meta := stCopySnapshot(&d.Meta)
	if meta == nil {
		meta = &Snapshot{}
	}
	if meta.SchemaVersion == 0 {
		meta.SchemaVersion = SnapshotSchemaVersion
	}
	t.rec.meta = meta

	if len(d.Messages) > 0 {
		oldLen := len(t.rec.messages)
		for _, m := range d.Messages {
			t.rec.messages = append(t.rec.messages, stCopyMessage(m))
		}
		t.addUndo(func() {
			for i := oldLen; i < len(t.rec.messages); i++ {
				t.rec.messages[i] = Message{}
			}
			t.rec.messages = t.rec.messages[:oldLen]
		})
	}
	for _, td := range d.Turns {
		t.applyTurnDelta(td)
	}
	for _, a := range d.Asks {
		t.putAsk(a)
	}
	for _, x := range d.Tasks {
		t.putTask(x)
	}
	for _, a := range d.Artifacts {
		t.putArtifact(a)
	}

	t.rec.revision = d.Revision
	if d.Meta.Chat.Status != "" {
		t.rec.status = d.Meta.Chat.Status
	}
	return nil
}

func (t *memTx) applyTurnDelta(td TurnDelta) {
	stored := td.Turn
	stored.Steps = nil
	stored.Request = nil
	if td.Index == len(t.rec.turns) {
		t.rec.turns = append(t.rec.turns, stored)
		idx := td.Index
		t.addUndo(func() {
			t.rec.turns = t.rec.turns[:idx]
			delete(t.rec.steps, idx)
			delete(t.rec.requests, idx)
		})
	} else {
		old := t.rec.turns[td.Index]
		idx := td.Index
		t.addUndo(func() { t.rec.turns[idx] = old })
		t.rec.turns[td.Index] = stored
	}
	if len(td.Steps) > 0 {
		t.upsertSteps(td.Index, td.Steps)
	}
	if td.Request != nil {
		idx := td.Index
		old, had := t.rec.requests[idx]
		t.addUndo(func() {
			if had {
				t.rec.requests[idx] = old
			} else {
				delete(t.rec.requests, idx)
			}
		})
		t.rec.requests[idx] = stCopyTurnRequest(td.Request)
	}
}

// upsertSteps 按 Step.Index 追加或覆盖；撤销时恢复整条步骤切片。
func (t *memTx) upsertSteps(idx int, steps []StepState) {
	old, had := t.rec.steps[idx]
	oldCopy := append([]StepState(nil), old...)
	t.addUndo(func() {
		if had {
			t.rec.steps[idx] = oldCopy
		} else {
			delete(t.rec.steps, idx)
		}
	})
	next := append([]StepState(nil), old...)
	for _, st := range steps {
		found := false
		for i := range next {
			if next[i].Index == st.Index {
				next[i] = st
				found = true
				break
			}
		}
		if !found {
			next = append(next, st)
		}
	}
	t.rec.steps[idx] = next
}

func (t *memTx) putAsk(a AskState) {
	old, had := t.rec.asks[a.ID]
	t.addUndo(func() {
		if had {
			t.rec.asks[a.ID] = old
		} else {
			delete(t.rec.asks, a.ID)
		}
	})
	t.rec.asks[a.ID] = a
}

func (t *memTx) putTask(x TaskState) {
	old, had := t.rec.tasks[x.ID]
	t.addUndo(func() {
		if had {
			t.rec.tasks[x.ID] = old
		} else {
			delete(t.rec.tasks, x.ID)
		}
	})
	t.rec.tasks[x.ID] = x
}

func (t *memTx) putArtifact(a ArtifactState) {
	old, had := t.rec.artifacts[a.Name]
	t.addUndo(func() {
		if had {
			t.rec.artifacts[a.Name] = old
		} else {
			delete(t.rec.artifacts, a.Name)
		}
	})
	t.rec.artifacts[a.Name] = stCopyArtifactState(a)
}

// UpsertTurn 按 TurnID 写入或覆盖 TurnRow（历史投影表，与组件状态无关）。
func (t *memTx) UpsertTurn(turn TurnRow) error {
	if t.err != nil {
		return t.err
	}
	old, had := t.rec.turnRows[turn.TurnID]
	t.addUndo(func() {
		if had {
			t.rec.turnRows[turn.TurnID] = old
		} else {
			delete(t.rec.turnRows, turn.TurnID)
		}
	})
	t.rec.turnRows[turn.TurnID] = turn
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
		old := cur
		t.addUndo(func() { t.rec.inbox[id] = old })
		item.SessionID = cur.SessionID
		item.Status = cur.Status
		item.BlockedFor = cur.BlockedFor
		if item.CreatedAt.IsZero() {
			item.CreatedAt = cur.CreatedAt
		}
	} else {
		oldLen := len(t.rec.inboxOrder)
		t.addUndo(func() {
			delete(t.rec.inbox, id)
			t.rec.inboxOrder = t.rec.inboxOrder[:oldLen]
		})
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
	item, ok := t.rec.inbox[id]
	if !ok {
		return nil
	}
	idx := -1
	for i, v := range t.rec.inboxOrder {
		if v == id {
			idx = i
			break
		}
	}
	t.addUndo(func() {
		t.rec.inbox[id] = item
		if idx >= 0 {
			order := append(t.rec.inboxOrder, "")
			copy(order[idx+1:], order[idx:])
			order[idx] = id
			t.rec.inboxOrder = order
		}
	})
	delete(t.rec.inbox, id)
	if idx >= 0 {
		t.rec.inboxOrder = append(t.rec.inboxOrder[:idx], t.rec.inboxOrder[idx+1:]...)
	}
	return nil
}

// ── 组件拷贝辅助 ──────────────────────────────────────────────────────

func copyMessages(in []Message) []Message {
	if in == nil {
		return nil
	}
	out := make([]Message, len(in))
	for i := range in {
		out[i] = stCopyMessage(in[i])
	}
	return out
}

func copyPersistedTurns(in []PersistedTurn) ([]TurnState, map[int][]StepState, map[int]*RequestEnvelope) {
	turns := make([]TurnState, len(in))
	steps := make(map[int][]StepState, len(in))
	requests := make(map[int]*RequestEnvelope, len(in))
	for i, pt := range in {
		t := stCopyTurnState(pt.Turn)
		t.Steps = nil
		t.Request = nil
		turns[i] = t
		if len(pt.Steps) > 0 {
			steps[i] = append([]StepState(nil), pt.Steps...)
		}
		if pt.Request != nil {
			requests[i] = stCopyTurnRequest(pt.Request)
		}
	}
	return turns, steps, requests
}

func copyAskMap(in []AskState) map[string]AskState {
	out := make(map[string]AskState, len(in))
	for _, a := range in {
		out[a.ID] = a
	}
	return out
}

func copyTaskMap(in []TaskState) map[string]TaskState {
	out := make(map[string]TaskState, len(in))
	for _, x := range in {
		out[x.ID] = x
	}
	return out
}

func copyArtifactMap(in []ArtifactState) map[string]ArtifactState {
	out := make(map[string]ArtifactState, len(in))
	for _, a := range in {
		out[a.Name] = stCopyArtifactState(a)
	}
	return out
}
