// Package agentstore 是 agent 运行时（github.com/lsong98sh/chonkpilot-agent/agent）
// Store/Tx/CommandStore 端口的 bbolt 适配器（M-P2.1）。
//
// 物理布局：**每 Chat 一个 bbolt 库文件**（与主仓「一树一库」的对话库同思路，单 chat
// 写独占、不同 chat 天然并行）：
//
//	<root>/agent/<scopeHash>/chat-<hex(chatID)>.db
//
// scopeHash = hex(sha256(tenant+"\x00"+project+"\x00"+user))[:16]（隔离 + 防路径穿越）；
// chatID 以 hex 编入文件名。root 由 Open 传入（生产由宿主注入 prjusr 数据根）。
//
// 库内 schema v1（五个桶，行值都是 data.Record）：
//
//	agent_meta      单行 key="chat"：chat_id / schema_version / revision(十进制字符串) /
//	                status / snapshot(snapshotWire JSON) / updated_at(RFC3339Nano)
//	agent_events    key=<20 位零填充 seq>：seq / type / turn_id / payload(JSON 字符串) / at
//	agent_turns     key=turn_id：turn_id / session / attempt / retry_of / status / revision
//	agent_inbox     key=<20 位零填充 ord>：id / ord / item(inboxWire JSON)；ord 保序
//	agent_commands  key=<20 位零填充 ord>：id / ord / chat_id / kind / payload / created_at
//
// 事务语义镜像 agent.MemoryStore（见 agent/memory_store.go）：
//   - 事件日志是 source of truth，revision = 最后 Seq；AppendEvents 要求 Seq 连续；
//   - 快照是物化派生，SchemaVersion 0 归一为 agent.SnapshotSchemaVersion，高版本拒绝；
//   - schema migration（G3）：读路径把 meta.schema_version/快照自身版本逐级迁到当前
//     （缺失迁移 → agent.ErrSchemaMigration，高版本 → agent.ErrSchemaUnsupported），
//     迁移成功后在独立写事务里回写 meta（schema_version + snapshot wire）；
//   - 粘性错误：任一 Tx 方法失败后，后续方法与提交都返回该错误；
//   - fn 返回错误 / 粘性错误 → 整个 bbolt 写事务回滚（不会部分写入）；
//   - 事件保留（G2）：WithEventRetention(n) 时 AppendEvents 在同一写事务内裁到最近
//     n 条（不裁新事件）；也可用 PruneEvents(uptoSeq) 显式压缩到某 seq。删除只动
//     agent_events 桶，revision/快照永远不变（Seq 不回退/不重编号）。
//
// 每次 Tx = 一个 bbolt 写事务（durability=sync），不使用异步 writer。
//
// 生命周期：Store 缓存每个 chat 库的连接（map[path]*data.DB）。同 chat 的 Tx 由 bbolt
// 的写锁串行化；不同 chat 是不同文件，可并行。Close 关闭全部缓存连接；调用方须在
// Close 之后不再使用该 Store（测试里 os.RemoveAll 前必须先 Close，否则 Windows 上
// 会因 bbolt 文件锁失败）。
package agentstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	agent "github.com/lsong98sh/chonkpilot-agent/agent"
)

// ErrClosed 表示 Store 已 Close（此后任何方法都失败）。
var ErrClosed = errors.New("agentstore: store closed")

// Store 是 agent.Store + agent.CommandStore 的 bbolt 实现。
type Store struct {
	root string
	// retention 是每个 chat 的事件保留条数（<=0 = 无限保留，默认）。自动裁剪在
	// Tx.AppendEvents 的同一 bbolt 写事务内执行；显式压缩见 PruneEvents。
	retention int

	mu     sync.Mutex
	closed bool
	dbs    map[string]*data.DB
	// inflight 按库路径单飞：同 chat 并发首次访问只 Open 一次（bbolt 单文件进程内
	// 也互斥，重复 Open 会白等 BoltOpenTimeout）。
	inflight map[string]*openFlight
}

type openFlight struct {
	done chan struct{}
	db   *data.DB
	err  error
}

var (
	_ agent.Store             = (*Store)(nil)
	_ agent.CommandBatchStore = (*Store)(nil)
	_ agent.EventPruner       = (*Store)(nil)
)

// Option 配置 Store 的可选行为（Open 时传入）。
type Option func(*Store)

// WithEventRetention 只保留每个 chat 最近 n 条事件（G2 自动压缩）；n <= 0 = 无限保留。
//
// 裁剪发生在 Tx.AppendEvents 的同一 bbolt 写事务内：新事件写入后若超过 n，按 20 位
// seq 键的字节序删除最旧的（不会裁掉本事务刚写入的事件）。meta（revision）、快照、
// inbox、turns 均不受影响；快照是恢复锚点，resume/fork 只依赖它。
func WithEventRetention(n int) Option {
	return func(s *Store) {
		if n < 0 {
			n = 0
		}
		s.retention = n
	}
}

// Open 创建适配器；root 是数据根目录（库文件落在 <root>/agent/...）。不创建任何文件，
// 首个 Tx/AppendCommand 才惰性建库建桶。opts 为可选配置（如 WithEventRetention）。
func Open(root string, opts ...Option) (*Store, error) {
	if root == "" {
		return nil, errors.New("agentstore: root is required")
	}
	s := &Store{
		root:     filepath.Clean(root),
		dbs:      make(map[string]*data.DB),
		inflight: make(map[string]*openFlight),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// Close 关闭全部缓存的 bbolt 连接。幂等；此后 Store 不可再用。
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	dbs := s.dbs
	s.dbs = make(map[string]*data.DB)
	s.mu.Unlock()

	var errs []error
	for _, db := range dbs {
		if err := db.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ── 路径 ────────────────────────────────────────────────────────────

// scopeHash 把 tenant/project/user 折叠为 16 位 hex（sha256 前 8 字节）：
// 隔离维度进路径，同时杜绝原始值里的路径分隔符/大小写差异造成的穿越与冲突。
func scopeHash(scope agent.Scope) string {
	sum := sha256.Sum256([]byte(scope.Tenant + "\x00" + scope.Project + "\x00" + scope.User))
	return hex.EncodeToString(sum[:])[:16]
}

func (s *Store) chatPath(scope agent.Scope, chatID string) string {
	return filepath.Join(s.root, "agent", scopeHash(scope), "chat-"+hex.EncodeToString([]byte(chatID))+".db")
}

// dbFor 返回（必要时打开）该 chat 的库连接。惰性创建库文件。
func (s *Store) dbFor(scope agent.Scope, chatID string) (*data.DB, error) {
	path := s.chatPath(scope, chatID)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	if db, ok := s.dbs[path]; ok {
		s.mu.Unlock()
		return db, nil
	}
	if f, ok := s.inflight[path]; ok {
		s.mu.Unlock()
		<-f.done
		return f.db, f.err
	}
	f := &openFlight{done: make(chan struct{})}
	s.inflight[path] = f
	s.mu.Unlock()

	db, err := data.Open(path)

	s.mu.Lock()
	if err == nil && s.closed {
		// 打开期间被 Close：句柄自持自关，不放进缓存。
		_ = db.Close()
		db, err = nil, ErrClosed
	}
	f.db, f.err = db, err
	if err == nil {
		s.dbs[path] = db
	}
	delete(s.inflight, path)
	close(f.done)
	s.mu.Unlock()
	return f.db, f.err
}

// openExisting 尝试取已有库连接（文件不存在 → ok=false，不会创建文件/目录）。
func (s *Store) openExisting(scope agent.Scope, chatID string) (*data.DB, bool, error) {
	path := s.chatPath(scope, chatID)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	db, err := s.dbFor(scope, chatID)
	if err != nil {
		return nil, false, err
	}
	return db, true, nil
}

// ── LoadChat ────────────────────────────────────────────────────────

// LoadChat 在**只读事务**内读取 meta + 事件日志 + inbox，返回深副本。
// 库不存在或 meta 缺失（如失败事务留下的空库）→ agent.ErrStoreNotFound。
// Events 按 Seq 升序、Inbox 按 ord 升序。
//
// 读路径的 schema 处理（G3）：
//   - meta.schema_version 缺失/0 视为 0；高于当前版本 → agent.ErrSchemaUnsupported
//     （只读事务，不创建/不改写任何内容）；
//   - 低于当前版本 → 对解码后的快照调 agent.MigrateSnapshot（纯内存），缺少迁移
//     → agent.ErrSchemaMigration；成功后返回当前版本；
//   - 推荐写回：迁移结果在**独立写事务**里写回 meta（schema_version + snapshot wire），
//     保证下次读不再迁移；写回失败整体报错。若期间 meta 已被其它写者改动（revision
//     或快照字节变化）则放弃写回，本次仍返回已迁移的一致视图（下次读幂等重试）。
func (s *Store) LoadChat(ctx context.Context, scope agent.Scope, chatID string) (agent.LoadedChat, error) {
	if err := ctx.Err(); err != nil {
		return agent.LoadedChat{}, err
	}
	db, ok, err := s.openExisting(scope, chatID)
	if err != nil {
		return agent.LoadedChat{}, err
	}
	if !ok {
		return agent.LoadedChat{}, agent.ErrStoreNotFound
	}

	var (
		out agent.LoadedChat
		// writeBack 非 nil 表示读到的快照/版本是旧的，需要在写事务里回写迁移结果。
		writeBack *migrationWriteBack
	)
	err = db.View(func(tx *data.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, found, err := readMeta(tx)
		if err != nil {
			return err
		}
		if !found {
			return agent.ErrStoreNotFound
		}
		var snap *agent.Snapshot
		var needWriteBack bool
		if m.stateVersion >= stateLayoutVersion {
			ps, err := readPersistedState(tx, m)
			if err != nil {
				return err
			}
			s := ps.Snapshot()
			needWriteBack, err = migrateLoadedSnapshot(&s, m.schemaVersion)
			if err != nil {
				return err
			}
			snap = &s
		} else {
			legacy, err := decodeSnapshot([]byte(m.snapshot))
			if err != nil {
				return err
			}
			needWriteBack, err = migrateLoadedSnapshot(legacy, m.schemaVersion)
			if err != nil {
				return err
			}
			// 旧格式（单快照 blob）且已有快照：读时懒迁移到组件行。
			if m.snapshot != "" {
				needWriteBack = true
			}
			snap = legacy
		}
		events, err := readEvents(tx)
		if err != nil {
			return err
		}
		inbox, err := readInbox(tx)
		if err != nil {
			return err
		}
		status := m.status
		if status == "" {
			status = agent.ChatCreated
		}
		out = agent.LoadedChat{
			ChatID:        chatID,
			SchemaVersion: agent.SnapshotSchemaVersion,
			Scope:         scope,
			Revision:      m.revision,
			Status:        status,
			Snapshot:      snap,
			Events:        events,
			Inbox:         inbox,
		}
		if needWriteBack {
			writeBack = &migrationWriteBack{meta: m, snapshot: snap}
		}
		return nil
	})
	if err != nil {
		return agent.LoadedChat{}, err
	}
	if writeBack != nil {
		if err := writeBackMigratedMeta(db, writeBack); err != nil {
			return agent.LoadedChat{}, err
		}
	}
	return out, nil
}

// migrationWriteBack 保存"读到的旧 meta + 已迁移快照"，供独立写事务写回。
type migrationWriteBack struct {
	meta     metaRow
	snapshot *agent.Snapshot
}

// migrateLoadedSnapshot 把解码后的快照（调用方独占的深副本）迁移到当前版本，
// 返回是否需要写回 meta。
//
// 版本判定：
//   - meta 版本是 store 级声明，快照自身版本是 payload 的真实形态；两者任一高于
//     当前 → ErrSchemaUnsupported（不能靠迁移弥补未来版本）；
//   - 有快照时以快照自身的 SchemaVersion 为迁移起点（payload 自己声明形态）；
//   - 无快照时 meta 旧版本只需规范化 meta（快照字段本来就为空）。
func migrateLoadedSnapshot(snap *agent.Snapshot, metaVersion int) (writeBack bool, err error) {
	if metaVersion < 0 {
		metaVersion = 0
	}
	if metaVersion > agent.SnapshotSchemaVersion {
		return false, fmt.Errorf("%w: chat schema %d > supported %d",
			agent.ErrSchemaUnsupported, metaVersion, agent.SnapshotSchemaVersion)
	}
	if snap == nil {
		return metaVersion < agent.SnapshotSchemaVersion, nil
	}
	from := snap.SchemaVersion
	if from < 0 {
		from = 0
	}
	if from > agent.SnapshotSchemaVersion {
		return false, fmt.Errorf("%w: snapshot schema %d > supported %d",
			agent.ErrSchemaUnsupported, from, agent.SnapshotSchemaVersion)
	}
	if from < agent.SnapshotSchemaVersion {
		if err := agent.MigrateSnapshot(snap, agent.DefaultSnapshotMigrations); err != nil {
			return false, err
		}
	}
	return metaVersion < agent.SnapshotSchemaVersion || from < agent.SnapshotSchemaVersion, nil
}

// writeBackMigratedMeta 在独立写事务里把迁移后的 meta（schema_version + 快照 wire）
// 写回。写入前重读 meta 并比对 revision/快照字节：期间被其它写者改动则放弃写回
// （返回的视图仍是本次读到的一致结果，下次 Load 会幂等重试）。
func writeBackMigratedMeta(db *data.DB, wb *migrationWriteBack) error {
	return db.Update(func(tx *data.Tx) error {
		cur, found, err := readMeta(tx)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		if cur.revision != wb.meta.revision || cur.snapshot != wb.meta.snapshot {
			// 期间被其它写者改动：放弃写回（返回的视图仍是本次一致结果）。
			return nil
		}
		if wb.snapshot == nil {
			// 无快照：只归一 meta 版本。
			m := cur
			if m.schemaVersion < agent.SnapshotSchemaVersion {
				m.schemaVersion = agent.SnapshotSchemaVersion
			}
			return tx.Put(metaBucket, metaKey, encodeMeta(m))
		}
		snap := *wb.snapshot
		if snap.SchemaVersion < agent.SnapshotSchemaVersion {
			if err := agent.MigrateSnapshot(&snap, agent.DefaultSnapshotMigrations); err != nil {
				return err
			}
		}
		m := cur
		m.schemaVersion = agent.SnapshotSchemaVersion
		if snap.Revision > m.revision {
			m.revision = snap.Revision
		}
		if snap.Chat.Status != "" {
			m.status = snap.Chat.Status
		}
		if cur.stateVersion >= stateLayoutVersion {
			// 组件已就绪：只刷新 meta-only 快照。
			metaOnly := agent.SplitSnapshot(snap).Meta
			raw, err := encodeSnapshot(metaOnly)
			if err != nil {
				return err
			}
			m.snapshot = string(raw)
		} else {
			// 旧格式 → 组件化（一次性 O(n)）。
			split := agent.SplitSnapshot(snap)
			if err := clearStateBuckets(tx); err != nil {
				return err
			}
			if err := writeFullState(tx, split); err != nil {
				return err
			}
			raw, err := encodeSnapshot(split.Meta)
			if err != nil {
				return err
			}
			m.snapshot = string(raw)
			m.stateVersion = stateLayoutVersion
			m.messagesCount = uint64(len(split.Messages))
			m.turnsCount = uint64(len(split.Turns))
		}
		m.updatedAt = cur.updatedAt
		return tx.Put(metaBucket, metaKey, encodeMeta(m))
	})
}

// readMeta 读单行 meta；不存在 → found=false。
func readMeta(tx *data.Tx) (metaRow, bool, error) {
	var rec data.Record
	found, err := tx.Get(metaBucket, metaKey, &rec)
	if err != nil || !found {
		return metaRow{}, false, err
	}
	m, err := decodeMeta(rec)
	if err != nil {
		return metaRow{}, false, err
	}
	return m, true, nil
}

// readEvents 按 key（=20 位 seq）升序读全部事件。
func readEvents(tx *data.Tx) ([]agent.StoredEvent, error) {
	var out []agent.StoredEvent
	err := tx.ForEach(eventsBucket, func(_ string, rec data.Record) error {
		e, err := decodeEvent(rec)
		if err != nil {
			return err
		}
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readInbox 按 key（=20 位 ord）升序读全部未删除的 inbox 条目。
func readInbox(tx *data.Tx) ([]agent.InboxItem, error) {
	var out []agent.InboxItem
	err := tx.ForEach(inboxBucket, func(_ string, rec data.Record) error {
		_, item, err := decodeInboxRow(rec)
		if err != nil {
			return err
		}
		out = append(out, item)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ── 事件保留 / 压缩（G2） ────────────────────────────────────────────

// PruneEvents 是 agent.EventPruner 的实现：删除 seq <= uptoSeq 的事件。
//
// 语义与 agent.MemoryStore.PruneEvents 一致：
//   - 只动 agent_events 桶；meta（revision）、快照、inbox、turns、命令日志都不变；
//   - uptoSeq 超过当前 revision 时按 revision 截断（不报错），事件日志可为空，
//     恢复完全依赖快照锚点；
//   - 幂等：重复 prune 同一 uptoSeq 返回 0；
//   - chat 不存在（库/meta 缺失）→ agent.ErrStoreNotFound，且不创建库文件。
func (s *Store) PruneEvents(ctx context.Context, scope agent.Scope, chatID string, uptoSeq uint64) (int, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	db, ok, err := s.openExisting(scope, chatID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, agent.ErrStoreNotFound
	}
	removed := 0
	err = db.Update(func(tx *data.Tx) error {
		removed = 0
		if _, found, err := readMeta(tx); err != nil {
			return err
		} else if !found {
			return agent.ErrStoreNotFound
		}
		// 先收集再删除（ForEach 回调内不得改表）；key = 20 位零填充 seq，键序即数值序。
		var keys []string
		if err := tx.ForEach(eventsBucket, func(key string, rec data.Record) error {
			seq, err := recordUint(rec, "seq")
			if err != nil {
				return err
			}
			if seq > uptoSeq {
				return nil
			}
			keys = append(keys, key)
			return nil
		}); err != nil {
			return err
		}
		for _, key := range keys {
			if err := tx.Delete(eventsBucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
				return err
			}
		}
		removed = len(keys)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// ── Tx ─────────────────────────────────────────────────────────────

// Tx 在单个 bbolt 写事务内执行 fn。chat 不存在时惰性创建（Status=Created、revision=0）。
// fn 返回错误或事务内任一操作失败 → 整体回滚（含惰性创建）。
func (s *Store) Tx(ctx context.Context, scope agent.Scope, chatID string, fn func(agent.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if fn == nil {
		return nil
	}
	db, err := s.dbFor(scope, chatID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return db.Update(func(dtx *data.Tx) error {
		t, err := newBoltTx(dtx, chatID, s.retention)
		if err != nil {
			return err
		}
		if err := fn(t); err != nil {
			return err
		}
		if t.err != nil {
			return t.err
		}
		return t.commit()
	})
}

// ── CommandStore ────────────────────────────────────────────────────

// AppendCommand 追加一条 durable mailbox 命令。同一 ID 重复 append 幂等（保持首次顺序）；
// chat 不存在时也允许（命令日志与 meta/snapshot/revision 完全独立）。
func (s *Store) AppendCommand(ctx context.Context, scope agent.Scope, chatID string, rec agent.CommandRecord) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if rec.ID == "" {
		return errors.New("agentstore: empty command id")
	}
	db, err := s.dbFor(scope, chatID)
	if err != nil {
		return err
	}
	return db.Update(func(tx *data.Tx) error {
		found, _, err := findCommandByID(tx, rec.ID)
		if err != nil {
			return err
		}
		if found {
			return nil
		}
		ord, err := nextOrd(tx, commandsBucket)
		if err != nil {
			return err
		}
		if rec.ChatID == "" {
			rec.ChatID = chatID
		}
		return tx.Put(commandsBucket, ordKey(ord), encodeCommandRow(ord, rec))
	})
}

// LoadCommands 按 ord 升序返回命令日志副本；库/日志不存在 → nil, nil。
func (s *Store) LoadCommands(ctx context.Context, scope agent.Scope, chatID string) ([]agent.CommandRecord, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	db, ok, err := s.openExisting(scope, chatID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var out []agent.CommandRecord
	err = db.View(func(tx *data.Tx) error {
		return tx.ForEach(commandsBucket, func(_ string, rec data.Record) error {
			_, cmd, err := decodeCommandRow(rec)
			if err != nil {
				return err
			}
			out = append(out, cmd)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// RemoveCommand 删除命令日志行；不存在也成功（幂等）。
func (s *Store) RemoveCommand(ctx context.Context, scope agent.Scope, chatID, id string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	db, ok, err := s.openExisting(scope, chatID)
	if err != nil || !ok {
		return err
	}
	return db.Update(func(tx *data.Tx) error {
		found, key, err := findCommandByID(tx, id)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		if err := tx.Delete(commandsBucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
			return err
		}
		return nil
	})
}

// RemoveCommands 批量删除命令日志行：一次桶扫描 + 一次事务，不存在的 ID 忽略。
// 供 Chat 的命令日志清除 goroutine 按批调用（避免逐条 O(n) 扫描）。
func (s *Store) RemoveCommands(ctx context.Context, scope agent.Scope, chatID string, ids []string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	db, ok, err := s.openExisting(scope, chatID)
	if err != nil || !ok {
		return err
	}
	drop := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		drop[id] = struct{}{}
	}
	return db.Update(func(tx *data.Tx) error {
		var keys []string
		if err := tx.ForEach(commandsBucket, func(key string, rec data.Record) error {
			if _, hit := drop[recordString(rec, "id")]; hit {
				keys = append(keys, key)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, key := range keys {
			if err := tx.Delete(commandsBucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
				return err
			}
		}
		return nil
	})
}

// ClearCommands 清空该会话的全部命令日志（Delete 路径）：一次桶扫描 + 一次事务。
func (s *Store) ClearCommands(ctx context.Context, scope agent.Scope, chatID string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	db, ok, err := s.openExisting(scope, chatID)
	if err != nil || !ok {
		return err
	}
	return db.Update(func(tx *data.Tx) error {
		var keys []string
		if err := tx.ForEach(commandsBucket, func(key string, _ data.Record) error {
			keys = append(keys, key)
			return nil
		}); err != nil {
			return err
		}
		for _, key := range keys {
			if err := tx.Delete(commandsBucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
				return err
			}
		}
		return nil
	})
}

// findCommandByID 扫描命令日志找同 ID 行（返回其 ord 键）。
func findCommandByID(tx *data.Tx, id string) (bool, string, error) {
	var foundKey string
	err := tx.ForEach(commandsBucket, func(key string, rec data.Record) error {
		if recordString(rec, "id") == id {
			foundKey = key
			return errStopScan
		}
		return nil
	})
	if errors.Is(err, errStopScan) {
		return true, foundKey, nil
	}
	if err != nil {
		return false, "", err
	}
	return false, "", nil
}

// nextOrd 返回该 ord 桶的下一个空位（max(ord)+1；空桶 → 1）。
func nextOrd(tx *data.Tx, bucket string) (uint64, error) {
	var maxOrd uint64
	err := tx.ForEach(bucket, func(key string, _ data.Record) error {
		if n := parseOrdKey(key); n > maxOrd {
			maxOrd = n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return maxOrd + 1, nil
}

// errStopScan 是 ForEach 提前结束的哨兵（不向外暴露）。
var errStopScan = errors.New("agentstore: stop scan")

// nowUTC 是 meta.updated_at 的时间源。
func nowUTC() time.Time { return time.Now().UTC() }
