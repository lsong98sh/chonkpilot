package agent

// Store 端口的共享构件：错误值、进程内 chat 记录（事件日志 + 快照 + pending
// 派生物）以及深拷贝辅助。Memory 实现见 memory_store.go；Disk 实现复用
// 同一端口与语义（见 docs/agent-runtime-optimization.md §5.8）。

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrStoreNotFound 表示 scope + chatID 对应的 chat 不在 Store 中。
var ErrStoreNotFound = errors.New("store: chat not found")

// ErrRevisionConflict 表示事件 Seq 与 Store 当前 revision 不连续。
// 事务整体不提交。
var ErrRevisionConflict = errors.New("store: revision conflict")

// ErrSchemaUnsupported 表示快照 schema 版本高于当前运行时支持的版本。
// 事务整体不提交；调用方需升级运行时（不能靠迁移弥补"未来版本"）。
var ErrSchemaUnsupported = errors.New("store: snapshot schema unsupported")

// ErrSchemaMigration 表示缺少 from 版本的迁移函数：快照无法从旧版本升到当前
// 版本。调用方需补齐迁移表或回退运行时，不得静默按当前版本读取。
var ErrSchemaMigration = errors.New("store: schema migration missing")

// errSnapshotNil 是迁移入口收到 nil 快照时的错误（不 panic，便于调用方区分）。
var errSnapshotNil = errors.New("store: nil snapshot")

// SnapshotMigration 把 from 版本快照就地升级到 from+1；不得改变已提交历史语义，
// 只补字段/规范化。它必须是纯内存转换，不依赖网络/Store。
//
// MigrateSnapshot 在调用后把 SchemaVersion 置为 from+1；实现里再显式赋值也允许
// （幂等）。实现必须容忍 nil 快照（返回 error，不得 panic）。
type SnapshotMigration func(s *Snapshot) error

// DefaultSnapshotMigrations 是内置迁移表（键 = from 版本），调用方不要修改它
// （包级只读契约）；需要额外迁移时传自己的 map。
//
// 当前含 0 → 1 与 1 → 2：
//   - 0 → 1：旧快照没有 schema 字段（或为 0），补齐 SchemaVersion；
//   - 1 → 2：落库布局升级为组件行（persisted_state.go）。快照 wire 字段不变，
//     迁移函数只标注版本；旧二进制读到 v2 会得到 ErrSchemaUnsupported。
var DefaultSnapshotMigrations = map[int]SnapshotMigration{
	0: func(s *Snapshot) error {
		if s == nil {
			return errSnapshotNil
		}
		s.SchemaVersion = 1
		return nil
	},
	1: func(s *Snapshot) error {
		if s == nil {
			return errSnapshotNil
		}
		s.SchemaVersion = 2
		return nil
	},
}

// MigrateSnapshot 从 s.SchemaVersion 逐级升到 SnapshotSchemaVersion（就地修改）。
//
//   - 等于当前版本：no-op（幂等：已当前版本的快照不会重复执行迁移）；
//   - 高于当前版本：ErrSchemaUnsupported（运行时太旧，不能靠迁移弥补）；
//   - 缺少 from 版本迁移函数（含 nil 函数）：ErrSchemaMigration，绝不静默跳过；
//   - migrations 为 nil 时使用 DefaultSnapshotMigrations；
//   - 成功后 s.SchemaVersion == SnapshotSchemaVersion；nil snapshot 返回 error。
func MigrateSnapshot(s *Snapshot, migrations map[int]SnapshotMigration) error {
	if s == nil {
		return errSnapshotNil
	}
	if s.SchemaVersion == SnapshotSchemaVersion {
		return nil
	}
	if s.SchemaVersion > SnapshotSchemaVersion {
		return fmt.Errorf("%w: snapshot schema %d > supported %d",
			ErrSchemaUnsupported, s.SchemaVersion, SnapshotSchemaVersion)
	}
	if migrations == nil {
		migrations = DefaultSnapshotMigrations
	}
	for from := s.SchemaVersion; from < SnapshotSchemaVersion; from++ {
		if from < 0 {
			return fmt.Errorf("%w: snapshot schema %d < 0", ErrSchemaMigration, from)
		}
		fn := migrations[from]
		if fn == nil {
			return fmt.Errorf("%w: snapshot schema %d -> %d", ErrSchemaMigration, from, from+1)
		}
		if err := fn(s); err != nil {
			return fmt.Errorf("%w: snapshot schema %d -> %d: %w",
				ErrSchemaMigration, from, from+1, err)
		}
		s.SchemaVersion = from + 1
	}
	return nil
}

// memChatKey 是 Store 的隔离键：同一 chatID 在不同 Scope 下互不可见。
type memChatKey struct {
	scope  Scope
	chatID string
}

// memChatRecord 是一个 chat 的权威进程内状态。
//
// 存储口径与 agentstore 的组件行一致（schema v2，见 persisted_state.go）：
//   - meta 是非列表状态；messages / turns(steps,requests) / asks / tasks /
//     artifacts 是组件，按追加序或 ID upsert；
//   - events 是事件日志；turnRows / inbox 是历史投影表（UpsertTurn/CommitInbox），
//     运行时 Chat 不消费；
//   - commands 是 durable mailbox 的 splice 行，与状态/事件完全分离。
type memChatRecord struct {
	scope    Scope
	chatID   string
	revision uint64
	status   ChatStatus
	events   []StoredEvent

	meta      *Snapshot
	messages  []Message
	turns     []TurnState // Steps/Request 恒为空（分别在 steps/requests 中）
	steps     map[int][]StepState
	requests  map[int]*RequestEnvelope
	asks      map[string]AskState
	tasks     map[string]TaskState
	artifacts map[string]ArtifactState

	turnRows   map[string]TurnRow
	inbox      map[string]InboxItem
	inboxOrder []string
	// commands 是 durable mailbox 的 splice 行（accepted 未处理完的命令），
	// 与事件日志/快照完全分离，不占 revision。commandOrder 保持 append 顺序。
	commands     map[string]CommandRecord
	commandOrder []string
}

func newMemChatRecord(scope Scope, chatID string) *memChatRecord {
	return &memChatRecord{
		scope:     scope,
		chatID:    chatID,
		status:    ChatCreated,
		steps:     make(map[int][]StepState),
		requests:  make(map[int]*RequestEnvelope),
		asks:      make(map[string]AskState),
		tasks:     make(map[string]TaskState),
		artifacts: make(map[string]ArtifactState),
		turnRows:  make(map[string]TurnRow),
		inbox:     make(map[string]InboxItem),
		commands:  make(map[string]CommandRecord),
	}
}

// persistedState 生成组件视图；与记录共享底层数据，Snapshot() 负责深拷贝。
func (r *memChatRecord) persistedState() PersistedState {
	var meta Snapshot
	if r.meta != nil {
		meta = *r.meta
	}
	out := PersistedState{Meta: meta, Messages: r.messages}
	out.Turns = make([]PersistedTurn, len(r.turns))
	for i, turn := range r.turns {
		out.Turns[i] = PersistedTurn{Turn: turn, Steps: r.steps[i], Request: r.requests[i]}
	}
	out.Asks = make([]AskState, 0, len(r.asks))
	for _, a := range r.asks {
		out.Asks = append(out.Asks, a)
	}
	out.Tasks = make([]TaskState, 0, len(r.tasks))
	for _, x := range r.tasks {
		out.Tasks = append(out.Tasks, x)
	}
	if len(r.artifacts) > 0 {
		out.Artifacts = make([]ArtifactState, 0, len(r.artifacts))
		for _, a := range r.artifacts {
			out.Artifacts = append(out.Artifacts, a)
		}
	}
	return out
}

// hasState 报告记录是否已物化出快照（空 chat 的 LoadChat 返回 nil Snapshot）。
func (r *memChatRecord) hasState() bool {
	return r.meta != nil || len(r.messages) > 0 || len(r.turns) > 0 ||
		len(r.asks) > 0 || len(r.tasks) > 0 || len(r.artifacts) > 0
}

// loaded 生成对外副本；所有可变字段均深拷贝，调用方无法穿透到 Store。
func (r *memChatRecord) loaded() LoadedChat {
	var snap *Snapshot
	if r.hasState() {
		// 组件 → 完整快照只走 PersistedState.Snapshot()（唯一组装实现）。
		s := r.persistedState().Snapshot()
		snap = &s
	}
	out := LoadedChat{
		ChatID:        r.chatID,
		SchemaVersion: SnapshotSchemaVersion,
		Scope:         r.scope,
		Revision:      r.revision,
		Status:        r.status,
		Snapshot:      snap,
		Events:        stCopyEvents(r.events),
	}
	// 快照的 SchemaVersion 保持记录里的原值：LoadChat 会在组装结果上执行迁移
	// （见 G3），因此这里不能"预先标注"当前版本，否则旧快照会被当成已迁移。
	if len(r.inbox) == 0 && len(r.inboxOrder) == 0 {
		return out
	}
	out.Inbox = make([]InboxItem, 0, len(r.inbox))
	seen := make(map[string]struct{}, len(r.inbox))
	for _, id := range r.inboxOrder {
		item, ok := r.inbox[id]
		if !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out.Inbox = append(out.Inbox, stCopyInboxItem(item))
	}
	// 防御：不在插入顺序表中的条目（正常流程不会出现）追加在末尾。
	for id, item := range r.inbox {
		if _, ok := seen[id]; ok {
			continue
		}
		out.Inbox = append(out.Inbox, stCopyInboxItem(item))
	}
	return out
}

// ── 深拷贝 ───────────────────────────────────────────────────────────

func stCopyStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string(nil), in...)
}

// stCopyStringMap 深拷贝字符串映射；nil 保持 nil（JSON omitempty 语义）。
func stCopyStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// stCopyArtifactState 深拷贝产物状态（Meta 不共享底层 map）。
func stCopyArtifactState(in ArtifactState) ArtifactState {
	out := in
	out.Meta = stCopyStringMap(in.Meta)
	return out
}

// stCopyArtifacts 深拷贝产物切片；nil 保持 nil。
func stCopyArtifacts(in []ArtifactState) []ArtifactState {
	if in == nil {
		return nil
	}
	out := make([]ArtifactState, len(in))
	for i := range in {
		out[i] = stCopyArtifactState(in[i])
	}
	return out
}

func stCopyStoredEvent(e StoredEvent) StoredEvent {
	out := e
	if len(e.Payload) > 0 {
		out.Payload = make(json.RawMessage, len(e.Payload))
		copy(out.Payload, e.Payload)
	}
	return out
}

func stCopyEvents(in []StoredEvent) []StoredEvent {
	if in == nil {
		return nil
	}
	out := make([]StoredEvent, len(in))
	for i := range in {
		out[i] = stCopyStoredEvent(in[i])
	}
	return out
}

func stCopyToolSelector(in ToolSelector) ToolSelector {
	out := in
	out.Allow = stCopyStrings(in.Allow)
	out.Deny = stCopyStrings(in.Deny)
	return out
}

// stCopyTarget 深拷贝参与者描述（Tools 的 Allow/Deny 不与源共享底层数组）。
func stCopyTarget(in Target) Target {
	out := in
	out.Tools = stCopyToolSelector(in.Tools)
	return out
}

// stCopyTargets 深拷贝 targets 切片；nil 保持 nil（JSON omitempty 语义）。
func stCopyTargets(in []Target) []Target {
	if in == nil {
		return nil
	}
	out := make([]Target, len(in))
	for i := range in {
		out[i] = stCopyTarget(in[i])
	}
	return out
}

func stCopyActor(in Actor) Actor {
	out := in
	out.Tools = stCopyToolSelector(in.Tools)
	return out
}

func stCopyRequest(in ExecutionRequest) ExecutionRequest {
	out := in
	out.Tools.Value = stCopyToolSelector(in.Tools.Value)
	return out
}

func stCopyMessage(in Message) Message {
	out := in
	if in.ToolCalls != nil {
		out.ToolCalls = make([]ToolCall, len(in.ToolCalls))
		for i, tc := range in.ToolCalls {
			cloned := tc
			if len(tc.Arguments) > 0 {
				cloned.Arguments = make(json.RawMessage, len(tc.Arguments))
				copy(cloned.Arguments, tc.Arguments)
			}
			out.ToolCalls[i] = cloned
		}
	}
	out.Mentions = stCopyStrings(in.Mentions)
	out.Request = stCopyRequest(in.Request)
	if in.Meta != nil {
		out.Meta = make(map[string]any, len(in.Meta))
		for k, v := range in.Meta {
			out.Meta[k] = v
		}
	}
	return out
}

func stCopyInboxItem(in InboxItem) InboxItem {
	out := in
	out.Message = stCopyMessage(in.Message)
	out.Request = stCopyRequest(in.Request)
	out.Mentions = stCopyStrings(in.Mentions)
	return out
}

// stCopyCommandRecord 深拷贝命令日志行，Payload 不与 Store 共享底层字节。
func stCopyCommandRecord(in CommandRecord) CommandRecord {
	out := in
	if len(in.Payload) > 0 {
		out.Payload = make(json.RawMessage, len(in.Payload))
		copy(out.Payload, in.Payload)
	}
	return out
}

func stCopyTurnState(in TurnState) TurnState {
	out := in
	out.Steps = append([]StepState(nil), in.Steps...)
	out.Inflight = append([]ToolCallState(nil), in.Inflight...)
	if in.Retry != nil {
		retry := *in.Retry
		out.Retry = &retry
	}
	if in.Request != nil {
		req := *in.Request
		req.Tools = stCopyStrings(in.Request.Tools)
		out.Request = &req
	}
	out.Actor = stCopyActor(in.Actor)
	return out
}

func stCopyChatState(in ChatState) ChatState {
	out := in
	out.Members = append([]ParticipantState(nil), in.Members...)
	return out
}

func stCopyPendingWrite(in PendingWrite) PendingWrite {
	out := in
	if len(in.Payload) > 0 {
		out.Payload = make(json.RawMessage, len(in.Payload))
		copy(out.Payload, in.Payload)
	}
	return out
}

func stCopyPendingWrites(in []PendingWrite) []PendingWrite {
	if in == nil {
		return nil
	}
	out := make([]PendingWrite, len(in))
	for i := range in {
		out[i] = stCopyPendingWrite(in[i])
	}
	return out
}

func stCopySnapshot(in *Snapshot) *Snapshot {
	if in == nil {
		return nil
	}
	out := *in
	out.Chat = stCopyChatState(in.Chat)
	out.Targets = stCopyTargets(in.Targets)
	if in.Messages != nil {
		out.Messages = make([]Message, len(in.Messages))
		for i := range in.Messages {
			out.Messages[i] = stCopyMessage(in.Messages[i])
		}
	}
	if in.Turns != nil {
		out.Turns = make([]TurnState, len(in.Turns))
		for i := range in.Turns {
			out.Turns[i] = stCopyTurnState(in.Turns[i])
		}
	}
	out.Inflight = append([]ToolCallState(nil), in.Inflight...)
	out.Tasks = append([]TaskState(nil), in.Tasks...)
	out.Asks = append([]AskState(nil), in.Asks...)
	out.Pending = stCopyPendingWrites(in.Pending)
	out.Artifacts = stCopyArtifacts(in.Artifacts)
	if in.Inbox != nil {
		out.Inbox = make([]InboxItem, len(in.Inbox))
		for i := range in.Inbox {
			out.Inbox[i] = stCopyInboxItem(in.Inbox[i])
		}
	}
	return &out
}
