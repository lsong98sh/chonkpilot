// boltTx 是 agent.Tx 的 bbolt 实现：所有写操作直接在同一个 bbolt 写事务内进行，
// 由 bbolt 保证「提交前不可见 + 失败整体回滚」。粘性错误与 agent.MemoryStore 一致：
// 任一方法失败后，后续方法与提交都返回该错误（"commit nothing"）。
package agentstore

import (
	"errors"
	"fmt"

	"github.com/chonkpilot/chonkpilot-data"
	agent "github.com/lsong98sh/chonkpilot-agent/agent"
)

var _ agent.Tx = (*boltTx)(nil)

// boltTx 是一次 Tx 内的状态。rev/status/snapshotJSON 是 meta 的暂存副本：
// 事务内的读（Revision）与冲突检查都基于暂存值，提交时一次性写回 meta。
type boltTx struct {
	tx     *data.Tx
	chatID string
	// retention 是所属 Store 的事件保留条数（<=0 = 无限）。
	retention int

	rev           uint64
	status        agent.ChatStatus
	schemaVersion int
	// snapshotJSON 是当前快照的 snapshotWire JSON；空 = 无快照。
	snapshotJSON string

	// metaDirty：本事务改过 meta（或 meta 本不存在，需惰性创建）。
	metaDirty bool

	inboxOrdInit bool
	inboxNextOrd uint64

	// err 是粘性错误：任一操作失败后，fn 即使吞掉错误并返回 nil，也不提交。
	err error
}

// newBoltTx 读入当前 meta（不存在则按惰性创建的空 chat 初始化）。
func newBoltTx(tx *data.Tx, chatID string, retention int) (*boltTx, error) {
	t := &boltTx{
		tx:            tx,
		chatID:        chatID,
		retention:     retention,
		status:        agent.ChatCreated,
		schemaVersion: agent.SnapshotSchemaVersion,
	}
	m, found, err := readMeta(tx)
	if err != nil {
		return nil, err
	}
	if found {
		t.rev = m.revision
		t.snapshotJSON = m.snapshot
		t.schemaVersion = m.schemaVersion
		if t.schemaVersion <= 0 {
			t.schemaVersion = agent.SnapshotSchemaVersion
		}
		t.status = m.status
		if t.status == "" {
			t.status = agent.ChatCreated
		}
		return t, nil
	}
	// 惰性创建：与 MemoryStore 的空事务一致（Status=Created、revision=0）。
	t.metaDirty = true
	return t, nil
}

// Revision 返回当前（含事务内已追加事件的）revision。
func (t *boltTx) Revision() uint64 { return t.rev }

func (t *boltTx) abort(err error) error {
	if t.err == nil {
		t.err = err
	}
	return t.err
}

// AppendEvents 追加事件；每个 Seq 必须严格等于 revision+1、revision+2……。
// 否则返回 agent.ErrRevisionConflict，且整个事务不提交。
func (t *boltTx) AppendEvents(events ...agent.StoredEvent) error {
	if t.err != nil {
		return t.err
	}
	if len(events) == 0 {
		return nil
	}
	base := t.rev
	for i, e := range events {
		want := base + uint64(i) + 1
		if e.Seq != want {
			return t.abort(fmt.Errorf("%w: chat %s revision %d, event %d has seq %d, want %d",
				agent.ErrRevisionConflict, t.chatID, base, i, e.Seq, want))
		}
	}
	for _, e := range events {
		if err := t.tx.Put(eventsBucket, eventKey(e.Seq), encodeEvent(e)); err != nil {
			return t.abort(err)
		}
	}
	t.rev = base + uint64(len(events))
	t.metaDirty = true
	if err := t.trimRetained(); err != nil {
		return t.abort(err)
	}
	return nil
}

// trimRetained 在 AppendEvents 之后把事件日志裁到最近 retention 条（同一 bbolt
// 写事务，随事务原子提交/回滚）。
//
// 时机说明（G2）：裁剪不依赖同一事务里将来的 SaveSnapshot——被裁掉的前缀总已被
// 之前事务提交的快照覆盖（生产路径 Chat.emit 每个事件都写快照）；resume/fork
// 只读快照。删除只动 agent_events 桶，meta（revision）不写回、不回退；保留
// seq >= rev-n+1，因此本事务刚写入的新事件不会被裁掉。
func (t *boltTx) trimRetained() error {
	if t.retention <= 0 {
		return nil
	}
	n := uint64(t.retention)
	if t.rev <= n {
		return nil
	}
	cutoff := t.rev - n + 1 // 保留 seq >= cutoff
	// ForEach 回调内不得改表：先收集 key，再删除。
	var stale []string
	if err := t.tx.ForEach(eventsBucket, func(key string, _ data.Record) error {
		if parseOrdKey(key) < cutoff {
			stale = append(stale, key)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, key := range stale {
		if err := t.tx.Delete(eventsBucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
			return err
		}
	}
	return nil
}

// SaveSnapshot 保存快照。SchemaVersion 0 归一为当前版本；高于当前版本 →
// agent.ErrSchemaUnsupported（回滚）。revision 只增不减：低于当前 revision →
// agent.ErrRevisionConflict（回滚）；高于当前 revision 时抬高 revision（与
// MemoryStore 的「快照抬高 revision」一致）。非空 Chat.Status 更新 chat 状态。
func (t *boltTx) SaveSnapshot(s agent.Snapshot) error {
	if t.err != nil {
		return t.err
	}
	if s.SchemaVersion > agent.SnapshotSchemaVersion {
		return t.abort(fmt.Errorf("%w: chat %s snapshot schema %d > supported %d",
			agent.ErrSchemaUnsupported, t.chatID, s.SchemaVersion, agent.SnapshotSchemaVersion))
	}
	if s.SchemaVersion == 0 {
		s.SchemaVersion = agent.SnapshotSchemaVersion
	}
	if s.Revision < t.rev {
		return t.abort(fmt.Errorf("%w: chat %s snapshot revision %d < current revision %d",
			agent.ErrRevisionConflict, t.chatID, s.Revision, t.rev))
	}
	raw, err := encodeSnapshot(s)
	if err != nil {
		return t.abort(err)
	}
	t.snapshotJSON = string(raw)
	if s.Revision > t.rev {
		t.rev = s.Revision
	}
	if s.Chat.Status != "" {
		t.status = s.Chat.Status
	}
	t.schemaVersion = s.SchemaVersion
	t.metaDirty = true
	return nil
}

// UpsertTurn 按 TurnID 写入或覆盖 TurnRow（与 revision/事件日志无关）。
func (t *boltTx) UpsertTurn(turn agent.TurnRow) error {
	if t.err != nil {
		return t.err
	}
	if err := t.tx.Put(turnsBucket, turn.TurnID, encodeTurn(turn)); err != nil {
		return t.abort(err)
	}
	return nil
}

// CommitInbox 按 ids（缺省用 Message.ID）写入/覆盖 Inbox 条目。首次出现的条目
// 追加 ord（末位），重复提交是幂等 upsert：ord 不变、保留已有 Status/SessionID/
// BlockedFor；CreatedAt 为空时沿用旧值。
func (t *boltTx) CommitInbox(ids []string, msgs []agent.Message) error {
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
		if err := t.putInbox(id, msg); err != nil {
			return t.abort(err)
		}
	}
	return nil
}

func (t *boltTx) putInbox(id string, msg agent.Message) error {
	curKey, _, cur, exists, err := findInboxByID(t.tx, id)
	if err != nil {
		return err
	}

	item := agent.InboxItem{
		ID:        id,
		ChatID:    t.chatID,
		Message:   msg,
		Delivery:  msg.Delivery,
		Request:   msg.Request,
		Mentions:  msg.Mentions,
		CreatedAt: msg.CreatedAt,
	}
	if item.Message.ID == "" {
		item.Message.ID = id
	}

	var ord uint64
	var key string
	if exists {
		ord = curOrdFromKey(curKey)
		key = curKey
		item.SessionID = cur.SessionID
		item.Status = cur.Status
		item.BlockedFor = cur.BlockedFor
		if item.CreatedAt.IsZero() {
			item.CreatedAt = cur.CreatedAt
		}
	} else {
		ord, err = t.nextInboxOrd()
		if err != nil {
			return err
		}
		key = ordKey(ord)
		item.Status = agent.InboxQueued
	}

	rec, err := encodeInboxRow(ord, item)
	if err != nil {
		return err
	}
	return t.tx.Put(inboxBucket, key, rec)
}

// RemoveInbox 按 ID 删除 Inbox 条目；不存在不报错；ord 不回填（其余条目相对顺序不变）。
func (t *boltTx) RemoveInbox(id string) error {
	if t.err != nil {
		return t.err
	}
	key, _, _, found, err := findInboxByID(t.tx, id)
	if err != nil {
		return t.abort(err)
	}
	if !found {
		return nil
	}
	if err := t.tx.Delete(inboxBucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
		return t.abort(err)
	}
	return nil
}

// commit 写回 meta（仅当本事务改过 meta 或需惰性创建）。
func (t *boltTx) commit() error {
	if t.err != nil {
		return t.err
	}
	if !t.metaDirty {
		return nil
	}
	m := metaRow{
		chatID:        t.chatID,
		schemaVersion: t.schemaVersion,
		revision:      t.rev,
		status:        t.status,
		snapshot:      t.snapshotJSON,
		updatedAt:     nowUTC(),
	}
	return t.tx.Put(metaBucket, metaKey, encodeMeta(m))
}

// ── 事务内辅助 ──────────────────────────────────────────────────────

// findInboxByID 扫描 agent_inbox 找同 ID 行（key = ord 键）。
func findInboxByID(tx *data.Tx, id string) (key string, ord uint64, item agent.InboxItem, found bool, err error) {
	var foundKey string
	err = tx.ForEach(inboxBucket, func(k string, rec data.Record) error {
		if recordString(rec, "id") != id {
			return nil
		}
		o, it, derr := decodeInboxRow(rec)
		if derr != nil {
			return derr
		}
		foundKey, ord, item = k, o, it
		return errStopScan
	})
	if errors.Is(err, errStopScan) {
		return foundKey, ord, item, true, nil
	}
	return "", 0, agent.InboxItem{}, false, err
}

func curOrdFromKey(key string) uint64 { return parseOrdKey(key) }

// nextInboxOrd 惰性初始化（扫描当前最大 ord），此后单调递增。
func (t *boltTx) nextInboxOrd() (uint64, error) {
	if !t.inboxOrdInit {
		n, err := nextOrd(t.tx, inboxBucket)
		if err != nil {
			return 0, err
		}
		t.inboxNextOrd = n
		t.inboxOrdInit = true
	}
	ord := t.inboxNextOrd
	t.inboxNextOrd++
	return ord, nil
}
