// agent 运行时 Store 的 bbolt 编解码（M-P2.1）。
//
// 存储口径（schema v1，见 store.go 顶部说明）：
//   - 每一行都是 data.Record（map[string]any）；uint64 revision/seq/ord 与 int 一律以
//     **十进制字符串**落库，读回 strconv.ParseUint/ParseInt —— 避开 JSON number 的
//     float64 精度问题；
//   - 时间统一 RFC3339Nano 字符串（time.Time 的 JSON 口径），读回 time.Parse；
//   - json.RawMessage（事件 payload / 工具参数）以字符串保存再还原。
//
// agent 的 Snapshot/Message 有几处 `json:"-"`（Message.Delivery/Strict/Request、
// TurnState.Interruptibility）：它们是运行时语义（发送选项、可抢占性），直接
// encoding/json 会静默丢失。故快照/Inbox 行用 wire 包装：基础 JSON 承载所有导出字段，
// 少量 aux 并列数组承载这些 "-" 字段，读回按索引还原（内存 Store 的深拷贝语义）。
package agentstore

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	agent "github.com/lsong98sh/chonkpilot-agent/agent"
)

// ── Record 字段读写 ─────────────────────────────────────────────────

// recordString 取字符串列；缺失/非字符串 → 空串。
func recordString(rec data.Record, key string) string {
	if rec == nil {
		return ""
	}
	if v, ok := rec[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// recordUint 读十进制字符串列；缺失 → 0。数字值（float64/int64）也兼容。
func recordUint(rec data.Record, key string) (uint64, error) {
	if rec == nil {
		return 0, nil
	}
	v, ok := rec[key]
	if !ok || v == nil {
		return 0, nil
	}
	switch x := v.(type) {
	case string:
		if x == "" {
			return 0, nil
		}
		n, err := strconv.ParseUint(x, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("agentstore: 列 %s=%q 不是 uint64: %w", key, x, err)
		}
		return n, nil
	case float64:
		if x < 0 {
			return 0, fmt.Errorf("agentstore: 列 %s=%v 为负", key, x)
		}
		return uint64(x), nil
	case int64:
		if x < 0 {
			return 0, fmt.Errorf("agentstore: 列 %s=%d 为负", key, x)
		}
		return uint64(x), nil
	default:
		return 0, fmt.Errorf("agentstore: 列 %s 类型 %T 无法解析为 uint64", key, v)
	}
}

// recordInt 读十进制字符串列；缺失 → 0。
func recordInt(rec data.Record, key string) (int, error) {
	n, err := recordUint(rec, key)
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

func encUint(n uint64) string { return strconv.FormatUint(n, 10) }
func encInt(n int) string     { return strconv.Itoa(n) }

// eventKey/ordKey 是定宽 20 位十进制键：字节序 = 数值序（bbolt 按 key 升序扫描）。
func eventKey(seq uint64) string { return fmt.Sprintf("%020d", seq) }
func ordKey(ord uint64) string   { return fmt.Sprintf("%020d", ord) }
func parseOrdKey(key string) uint64 {
	n, err := strconv.ParseUint(key, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// encTime 用 RFC3339Nano（保留时区偏移；零值 = "0001-01-01T00:00:00Z"）。
func encTime(t time.Time) string { return t.Format(time.RFC3339Nano) }

func decTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("agentstore: 时间 %q 非 RFC3339Nano: %w", s, err)
	}
	return t, nil
}

// ── meta ────────────────────────────────────────────────────────────

const (
	metaBucket = "agent_meta"
	metaKey    = "chat"
)

// metaRow 是 agent_meta 的单行（每个 chat 库一行）。
type metaRow struct {
	chatID        string
	schemaVersion int
	revision      uint64
	status        agent.ChatStatus
	// snapshot 是 snapshotWire 的 JSON；空 = 尚无快照。
	// stateVersion >= 1 时它只承载 meta（列表在组件行里）。
	snapshot      string
	stateVersion  int
	messagesCount uint64
	turnsCount    uint64
	updatedAt     time.Time
}

func encodeMeta(m metaRow) data.Record {
	schemaVersion := m.schemaVersion
	if schemaVersion <= 0 {
		schemaVersion = agent.SnapshotSchemaVersion
	}
	status := m.status
	if status == "" {
		status = agent.ChatCreated
	}
	return data.Record{
		"chat_id":        m.chatID,
		"schema_version": encInt(schemaVersion),
		"revision":       encUint(m.revision),
		"status":         string(status),
		"snapshot":       m.snapshot,
		"state_version":  encInt(m.stateVersion),
		"messages_count": encUint(m.messagesCount),
		"turns_count":    encUint(m.turnsCount),
		"updated_at":     encTime(m.updatedAt),
	}
}

func decodeMeta(rec data.Record) (metaRow, error) {
	// 保留原始值：0/缺失 = 旧快照，交给 LoadChat 做迁移（G3）；不能在这里
	// 归一为当前版本，否则读路径会跳过迁移。
	schemaVersion, err := recordInt(rec, "schema_version")
	if err != nil {
		return metaRow{}, err
	}
	revision, err := recordUint(rec, "revision")
	if err != nil {
		return metaRow{}, err
	}
	updatedAt, err := decTime(recordString(rec, "updated_at"))
	if err != nil {
		return metaRow{}, err
	}
	stateVersion, err := recordInt(rec, "state_version")
	if err != nil {
		return metaRow{}, err
	}
	messagesCount, err := recordUint(rec, "messages_count")
	if err != nil {
		return metaRow{}, err
	}
	turnsCount, err := recordUint(rec, "turns_count")
	if err != nil {
		return metaRow{}, err
	}
	return metaRow{
		chatID:        recordString(rec, "chat_id"),
		schemaVersion: schemaVersion,
		revision:      revision,
		status:        agent.ChatStatus(recordString(rec, "status")),
		snapshot:      recordString(rec, "snapshot"),
		stateVersion:  stateVersion,
		messagesCount: messagesCount,
		turnsCount:    turnsCount,
		updatedAt:     updatedAt,
	}, nil
}

// ── events ──────────────────────────────────────────────────────────

const eventsBucket = "agent_events"

func encodeEvent(e agent.StoredEvent) data.Record {
	return data.Record{
		"seq":     encUint(e.Seq),
		"type":    string(e.Type),
		"turn_id": e.TurnID,
		"payload": string(e.Payload),
		"at":      encTime(e.At),
	}
}

func decodeEvent(rec data.Record) (agent.StoredEvent, error) {
	seq, err := recordUint(rec, "seq")
	if err != nil {
		return agent.StoredEvent{}, err
	}
	at, err := decTime(recordString(rec, "at"))
	if err != nil {
		return agent.StoredEvent{}, err
	}
	var payload json.RawMessage
	if s := recordString(rec, "payload"); s != "" {
		payload = json.RawMessage(s)
	}
	return agent.StoredEvent{
		Seq:     seq,
		Type:    agent.EventType(recordString(rec, "type")),
		TurnID:  recordString(rec, "turn_id"),
		Payload: payload,
		At:      at,
	}, nil
}

// ── turns ───────────────────────────────────────────────────────────

const turnsBucket = "agent_turns"

func encodeTurn(t agent.TurnRow) data.Record {
	return data.Record{
		"turn_id":  t.TurnID,
		"session":  t.Session,
		"attempt":  encInt(t.Attempt),
		"retry_of": t.RetryOf,
		"status":   string(t.Status),
		"revision": encUint(t.Revision),
	}
}

func decodeTurn(rec data.Record) (agent.TurnRow, error) {
	attempt, err := recordInt(rec, "attempt")
	if err != nil {
		return agent.TurnRow{}, err
	}
	revision, err := recordUint(rec, "revision")
	if err != nil {
		return agent.TurnRow{}, err
	}
	return agent.TurnRow{
		TurnID:   recordString(rec, "turn_id"),
		Session:  recordString(rec, "session"),
		Attempt:  attempt,
		RetryOf:  recordString(rec, "retry_of"),
		Status:   agent.TurnStatus(recordString(rec, "status")),
		Revision: revision,
	}, nil
}

// ── inbox ───────────────────────────────────────────────────────────

const inboxBucket = "agent_inbox"

// messageAux 承载 Message 里 `json:"-"` 的三个运行时字段。
type messageAux struct {
	Delivery agent.Delivery         `json:"delivery,omitempty"`
	Strict   bool                   `json:"strict,omitempty"`
	Request  agent.ExecutionRequest `json:"request"`
}

func auxOfMessage(m agent.Message) messageAux {
	return messageAux{Delivery: m.Delivery, Strict: m.Strict, Request: m.Request}
}

func applyMessageAux(m *agent.Message, a messageAux) {
	m.Delivery = a.Delivery
	m.Strict = a.Strict
	m.Request = a.Request
}

// inboxWire 是 InboxItem 的落库形态：基础被展平（含 InboxItem 自身的
// Delivery/Request 字段），MessageAux 还原内层 Message 的 "-" 字段。
type inboxWire struct {
	agent.InboxItem
	MessageAux messageAux `json:"message_aux"`
}

func encodeInboxItem(it agent.InboxItem) ([]byte, error) {
	w := inboxWire{InboxItem: it, MessageAux: auxOfMessage(it.Message)}
	return json.Marshal(w)
}

func decodeInboxItem(raw []byte) (agent.InboxItem, error) {
	var w inboxWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return agent.InboxItem{}, fmt.Errorf("agentstore: inbox 行解码失败: %w", err)
	}
	applyMessageAux(&w.InboxItem.Message, w.MessageAux)
	return w.InboxItem, nil
}

func encodeInboxRow(ord uint64, it agent.InboxItem) (data.Record, error) {
	item, err := encodeInboxItem(it)
	if err != nil {
		return nil, err
	}
	return data.Record{
		"id":   it.ID,
		"ord":  encUint(ord),
		"item": string(item),
	}, nil
}

func decodeInboxRow(rec data.Record) (ord uint64, item agent.InboxItem, err error) {
	ord, err = recordUint(rec, "ord")
	if err != nil {
		return 0, agent.InboxItem{}, err
	}
	raw := recordString(rec, "item")
	if raw == "" {
		return 0, agent.InboxItem{}, fmt.Errorf("agentstore: inbox 行缺少 item")
	}
	item, err = decodeInboxItem([]byte(raw))
	if err != nil {
		return 0, agent.InboxItem{}, err
	}
	if item.ID == "" {
		item.ID = recordString(rec, "id")
	}
	return ord, item, nil
}

// ── snapshot ────────────────────────────────────────────────────────

// snapshotWire 是 Snapshot 的落库形态：导出字段全部由内嵌 Snapshot 的 JSON 承载，
// aux 数组按索引还原 `json:"-"` 字段。
type snapshotWire struct {
	agent.Snapshot
	MessagesAux      []messageAux `json:"messages_aux,omitempty"`
	InboxMessagesAux []messageAux `json:"inbox_messages_aux,omitempty"`
	TurnsAux         []turnAux    `json:"turns_aux,omitempty"`
}

type turnAux struct {
	Interruptibility agent.Interruptibility `json:"interruptibility,omitempty"`
}

// encodeSnapshot 序列化快照（每次写入独立字节，天然深拷贝）。
func encodeSnapshot(s agent.Snapshot) ([]byte, error) {
	w := snapshotWire{Snapshot: s}
	if len(s.Messages) > 0 {
		w.MessagesAux = make([]messageAux, len(s.Messages))
		for i, m := range s.Messages {
			w.MessagesAux[i] = auxOfMessage(m)
		}
	}
	if len(s.Inbox) > 0 {
		w.InboxMessagesAux = make([]messageAux, len(s.Inbox))
		for i, it := range s.Inbox {
			w.InboxMessagesAux[i] = auxOfMessage(it.Message)
		}
	}
	if len(s.Turns) > 0 {
		w.TurnsAux = make([]turnAux, len(s.Turns))
		for i, t := range s.Turns {
			w.TurnsAux[i] = turnAux{Interruptibility: t.Interruptibility}
		}
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, fmt.Errorf("agentstore: 快照编码失败: %w", err)
	}
	return raw, nil
}

// decodeSnapshot 反序列化为调用方独占的深副本（encoding/json 分配新内存）。
func decodeSnapshot(raw []byte) (*agent.Snapshot, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var w snapshotWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("agentstore: 快照解码失败: %w", err)
	}
	s := w.Snapshot
	for i := range s.Messages {
		if i < len(w.MessagesAux) {
			applyMessageAux(&s.Messages[i], w.MessagesAux[i])
		}
	}
	for i := range s.Inbox {
		if i < len(w.InboxMessagesAux) {
			applyMessageAux(&s.Inbox[i].Message, w.InboxMessagesAux[i])
		}
	}
	for i := range s.Turns {
		if i < len(w.TurnsAux) {
			s.Turns[i].Interruptibility = w.TurnsAux[i].Interruptibility
		}
	}
	return &s, nil
}

// ── commands ────────────────────────────────────────────────────────

const commandsBucket = "agent_commands"

func encodeCommandRow(ord uint64, rec agent.CommandRecord) data.Record {
	return data.Record{
		"id":         rec.ID,
		"ord":        encUint(ord),
		"chat_id":    rec.ChatID,
		"kind":       rec.Kind,
		"payload":    string(rec.Payload),
		"created_at": encTime(rec.CreatedAt),
	}
}

func decodeCommandRow(rec data.Record) (ord uint64, out agent.CommandRecord, err error) {
	ord, err = recordUint(rec, "ord")
	if err != nil {
		return 0, agent.CommandRecord{}, err
	}
	createdAt, err := decTime(recordString(rec, "created_at"))
	if err != nil {
		return 0, agent.CommandRecord{}, err
	}
	var payload json.RawMessage
	if s := recordString(rec, "payload"); s != "" {
		payload = json.RawMessage(s)
	}
	return ord, agent.CommandRecord{
		ID:        recordString(rec, "id"),
		ChatID:    recordString(rec, "chat_id"),
		Kind:      recordString(rec, "kind"),
		Payload:   payload,
		CreatedAt: createdAt,
	}, nil
}
