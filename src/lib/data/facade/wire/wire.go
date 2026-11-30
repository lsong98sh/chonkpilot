// Package wire 是 **消息面载荷（61 绑定）↔ 门面领域 DTO** 的翻译层，专供
// session / turn / message 三域（`data-session-*` 家族）使用。
//
// 为什么单独一层（G-33：wire 形状与门面 DTO 是两件事，不合并）：
//   - 门面 DTO 用领域字段（`messages`/`turn`/平铺工具调用），消息面用**绑定形状**
//     （`history` JSON 字符串、`snapshot_turn`、`tool_calls[].function{name,arguments}`、
//     `{call,result,async}`、视图行的固定键集）；
//   - 三处消费方都讲同一套 wire：① persist 的 `data-session-*` MQ handler（信封层）
//     ② gui 桥 `dataCall`（同进程门面优先）③ browser 入口 `dataViaPersist`（同构）。
//     把翻译收在本包 = **一份翻译**，三条路径的应答载荷因此**逐字一致**（零分叉）。
//
// 归属：本包在 data 组件内（`chonkpilot-data/facade/wire`）——即 23 §7「翻译留在门面实现侧」
// 的实现侧；门面定义包（`facade`）本身不引入任何 wire 知识。
//
// 边界：本包只做「字段搬运 + 形状改写」，不含业务规则（不查库、不判定、不生成摘要）。
package wire

import (
	"encoding/json"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/facade"
)

// ── 会话（session 域）──────────────────────────────────────────────

// SessionFromWire 把消息面会话行转成门面 DTO（`history`/`snapshot_turn` 两列 → 领域快照）。
// 行缺 `history` 键 = 该会话从未写过快照 → DTO 的 Snapshot 为 nil（保真"无快照"语义）。
//
// 子聊天字段（kind / lifecycle / agent / scenario_id / llm，单聊方案 §3.2）逐列搬运。
// **历史数据回退口径**：行缺 `kind` 键（2026-10-15 新增字段之前落库的行）且 `parent_id` 非空
// ⇒ 视为 `sub_session`（保守：旧行只可能是 `dsl_run` 派生的子会话，不影响新功能）。
func SessionFromWire(row map[string]any) facade.Session {
	s := facade.Session{
		ID:           str(row["session_id"]),
		DialogID:     str(row["dialog_id"]),
		Title:        str(row["title"]),
		ParentID:     str(row["parent_id"]),
		CreatedAt:    str(row["created_at"]),
		UpdatedAt:    str(row["updated_at"]),
		LastActivity: str(row["last_activity"]),
		Kind:         str(row["kind"]),
		Lifecycle:    str(row["lifecycle"]),
		Agent:        str(row["agent"]),
		ScenarioID:   str(row["scenario_id"]),
		LLM:          str(row["llm"]),
		Purpose:      str(row["purpose"]),
		Goal:         str(row["goal"]),
		Playbook:     str(row["playbook"]),
		Convergence:  str(row["convergence"]),
		Origin:       str(row["origin"]),
	}
	if s.Kind == "" && s.ParentID != "" {
		s.Kind = facade.SessionKindSubSession
	}
	if _, ok := row["history"]; ok {
		var hist []data.ChatMsg
		if raw := str(row["history"]); raw != "" {
			_ = json.Unmarshal([]byte(raw), &hist)
		}
		snap := data.SnapshotToFacade(s.ID, data.Snapshot{
			History: hist, SnapshotTurn: str(row["snapshot_turn"]),
		})
		s.Snapshot = &snap
	}
	return s
}

// SessionToWire 把门面会话 DTO 转回消息面行（快照 → `history` JSON 字符串 + `snapshot_turn`）。
// 非空字段才写键（与既有 `RecordView` 的"存在即带"口径一致）——**普通顶层会话（五列皆空）
// 的行形状与既有逐字节一致**（单聊方案 §3.2「仅非空才写键」）。
func SessionToWire(s facade.Session) map[string]any {
	row := map[string]any{"session_id": s.ID}
	put(row, "dialog_id", s.DialogID)
	put(row, "title", s.Title)
	put(row, "parent_id", s.ParentID)
	put(row, "created_at", s.CreatedAt)
	put(row, "updated_at", s.UpdatedAt)
	put(row, "last_activity", s.LastActivity)
	put(row, "kind", s.Kind)
	put(row, "lifecycle", s.Lifecycle)
	put(row, "agent", s.Agent)
	put(row, "scenario_id", s.ScenarioID)
	put(row, "llm", s.LLM)
	put(row, "purpose", s.Purpose)
	// 群聊「目标 / 剧本 / 收敛条件」（SUBCHAT-3 阶段 F）：非空才写键 → 非群聊会话行逐字节一致。
	put(row, "goal", s.Goal)
	put(row, "playbook", s.Playbook)
	put(row, "convergence", s.Convergence)
	put(row, "origin", s.Origin)
	// 任务完成通知未读点（仅 true 写键 → 旧载荷/旧客户端不受影响）。
	if s.NotifyUnread {
		row["notify_unread"] = true
	}
	// 工作区会话行状态（列表派生自 dialogs 目录；仅非空/true 才写键 → 旧客户端无感）。
	if s.Pinned {
		row["pinned"] = true
	}
	if s.Archived {
		row["archived"] = true
	}
	put(row, "last_status", s.LastStatus)
	if s.IdleUnread {
		row["idle_unread"] = true
	}
	put(row, "user_activity_at", s.UserActivityAt)
	if s.Snapshot != nil {
		kern := data.SnapshotFromFacade(*s.Snapshot)
		b, err := json.Marshal(kern.History)
		if err != nil {
			b = []byte("null")
		}
		row["history"] = string(b)
		row["snapshot_turn"] = kern.SnapshotTurn
	}
	return row
}

// SessionListPayload 是 `data-session-list` 的**结果 DTO**（61 绑定形状，字段不可增删改）。
type SessionListPayload struct {
	List []any `json:"list"`
}

// SessionListResult 组装 `data-session-list` 结果载荷 `{list:[会话行…]}`。
func SessionListResult(list []facade.Session) SessionListPayload {
	out := make([]any, 0, len(list))
	for _, s := range list {
		out = append(out, SessionToWire(s))
	}
	return SessionListPayload{List: out}
}

// SessionGetPayload 是 `data-session-get` 的结果 DTO（`data` = 会话行 | null）。
type SessionGetPayload struct {
	Data any `json:"data"`
}

// SessionGetResult 组装 `data-session-get` 结果载荷 `{data: 会话行|null}`（不存在 = null）。
func SessionGetResult(found bool, s facade.Session) SessionGetPayload {
	if !found {
		return SessionGetPayload{Data: nil}
	}
	return SessionGetPayload{Data: SessionToWire(s)}
}

// SessionIDPayload 是 `{session_id}` 结果 DTO（latest / active-get 共用）。
type SessionIDPayload struct {
	SessionID string `json:"session_id"`
}

// SessionIDResult 组装 `{session_id: …}`（latest / active-get 共用）。
func SessionIDResult(sessionID string) SessionIDPayload {
	return SessionIDPayload{SessionID: sessionID}
}

// SessionLatestPayload 是 `data-session-latest` 结果 DTO（`dialog_id` 非空才写键）。
type SessionLatestPayload struct {
	SessionID string `json:"session_id"`
	DialogID  string `json:"dialog_id,omitempty"`
}

// SessionLatestResult 组装 `data-session-latest` 结果（`dialog_id` 非空才写键 → 旧载荷不变）。
func SessionLatestResult(sessionID, dialogID string) SessionLatestPayload {
	return SessionLatestPayload{SessionID: sessionID, DialogID: dialogID}
}

// ── 轮次（turn 域）────────────────────────────────────────────────

// TurnFromWire 把消息面轮次行转成门面 DTO（`summary`/`finish_reason` 用指针保"有键/无键"）。
func TurnFromWire(row map[string]any) facade.Turn {
	t := facade.Turn{
		ID:        str(row["turn_id"]),
		SessionID: str(row["session_id"]),
		Status:    str(row["status"]),
		CreatedAt: str(row["created_at"]),
		UpdatedAt: str(row["updated_at"]),
	}
	if v, ok := row["summary"]; ok {
		s := str(v)
		t.Summary = &s
	}
	if v, ok := row["finish_reason"]; ok {
		s := str(v)
		t.FinishReason = &s
	}
	// P3 预存 token（存在即带；缺键 = 该轮无预存值 → nil，消费方回退实时估算）
	if v, ok := row["full_tokens"]; ok && v != nil {
		n := intOf(v)
		t.FullTokens = &n
	}
	if v, ok := row["brief_tokens"]; ok && v != nil {
		n := intOf(v)
		t.BriefTokens = &n
	}
	return t
}

// TurnToWire 把门面轮次 DTO 转回消息面行。
func TurnToWire(t facade.Turn) map[string]any {
	row := map[string]any{"turn_id": t.ID}
	put(row, "session_id", t.SessionID)
	put(row, "status", t.Status)
	if t.Summary != nil {
		row["summary"] = *t.Summary
	}
	if t.FinishReason != nil {
		row["finish_reason"] = *t.FinishReason
	}
	if t.FullTokens != nil {
		row["full_tokens"] = *t.FullTokens
	}
	if t.BriefTokens != nil {
		row["brief_tokens"] = *t.BriefTokens
	}
	put(row, "created_at", t.CreatedAt)
	put(row, "updated_at", t.UpdatedAt)
	return row
}

// TurnHistoryBody 是 `data-session-history` 的 `messages` 内层 DTO。
type TurnHistoryBody struct {
	Turns    []any `json:"turns"`
	Messages []any `json:"messages"`
	HasMore  bool  `json:"has_more"`
}

// TurnHistoryPayload 是 `data-session-history` 的结果 DTO。
type TurnHistoryPayload struct {
	Messages TurnHistoryBody `json:"messages"`
}

// TurnHistoryResult 组装 `data-session-history` 结果载荷
// `{messages:{turns:[…], messages:[…], has_more:bool}}`（既有外形，逐字不变）。
func TurnHistoryResult(resp facade.TurnHistoryResponse) TurnHistoryPayload {
	turns := make([]any, 0, len(resp.Turns))
	for _, t := range resp.Turns {
		turns = append(turns, TurnToWire(t))
	}
	msgs := make([]any, 0, len(resp.Messages))
	for _, m := range resp.Messages {
		msgs = append(msgs, MessageViewToWire(m))
	}
	return TurnHistoryPayload{Messages: TurnHistoryBody{
		Turns: turns, Messages: msgs, HasMore: resp.HasMore,
	}}
}

// ── 消息（message 域）─────────────────────────────────────────────

// MessageViewToWire 把消息视图 DTO 转回消息面视图行：
//   - 工具卡片（ToolPair=true）→ **固定键集**（既有外形：arguments/simplified/result_simplified/
//     result_success/… 全带，空值也带）；
//   - 普通消息 → 非空字段才带键（与既有 `RecordView` 口径一致）。
func MessageViewToWire(v facade.MessageView) map[string]any {
	if v.ToolPair {
		row := map[string]any{
			"role":              v.Role,
			"type":              "tool_pair",
			"message_id":        v.MessageID,
			"turn_id":           v.TurnID,
			"tool_call_id":      v.ToolCallID,
			"task_id":           v.TaskID,
			"tool":              v.Tool,
			"arguments":         v.Arguments,
			"brief":             v.Brief,
			"result_success":    v.ResultSuccess != nil && *v.ResultSuccess,
			"simplified":        v.Simplified,
			"result_simplified": v.ResultSimplified,
			"status":            v.Status,
			"created_at":        v.CreatedAt,
			"result":            v.Result,
		}
		if v.HasMore != nil {
			row["has_more"] = *v.HasMore
		}
		if len(v.Meta) > 0 {
			row["_meta"] = v.Meta
		}
		return row
	}
	row := map[string]any{
		"role":       v.Role,
		"message_id": v.MessageID,
		"content":    v.Content,
	}
	put(row, "type", v.Type)
	put(row, "turn_id", v.TurnID)
	put(row, "session_id", v.SessionID)
	put(row, "kind", v.Kind)
	put(row, "brief", v.Brief)
	put(row, "tool_call_id", v.ToolCallID)
	put(row, "tool_call_status", v.ToolCallStatus)
	put(row, "reasoning", v.Reasoning)
	put(row, "created_at", v.CreatedAt)
	// 群聊发言标识（SUBCHAT-3 阶段 E / 群聊方案 §10 C2·C6）：非空才带 → 非群聊消息行的视图
	// 与既有逐字节一致（`mentions` 恒为数组，不用 null）。
	put(row, "sender_agent", v.SenderAgent)
	if len(v.Mentions) > 0 {
		row["mentions"] = strSliceAny(v.Mentions)
	}
	if len(v.ToolCalls) > 0 {
		// 存储/消息面形状 = JSON 字符串（工具调用嵌套 function{name,arguments}）
		if b, err := json.Marshal(messagesToolCalls(v.ToolCalls)); err == nil {
			row["tool_calls"] = string(b)
		}
	}
	if len(v.Meta) > 0 {
		row["_meta"] = v.Meta
	}
	if v.HasMore != nil {
		row["has_more"] = *v.HasMore
	}
	return row
}

// messagesToolCalls 把门面平铺工具调用翻回内核嵌套形态（供 JSON 落消息面形状）。
func messagesToolCalls(calls []facade.ToolCall) []data.ToolCall {
	out := make([]data.ToolCall, 0, len(calls))
	for _, tc := range calls {
		out = append(out, data.ToolCallFromFacade(tc))
	}
	return out
}

// MessagesPayload 是 `{messages:[…]}` 结果 DTO（load-messages / context 共用）。
type MessagesPayload struct {
	Messages []data.ChatMsg `json:"messages"`
}

// MessageLoadResult 组装 `{messages:[消息…]}`（load-messages / context 共用；
// 消息面形状 = 内核 ChatMsg 的 JSON：`tool_calls[].function{name,arguments}` 嵌套 + `_meta`）。
func MessageLoadResult(msgs []facade.Message) MessagesPayload {
	out := make([]data.ChatMsg, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, data.MessageFromFacade(m))
	}
	return MessagesPayload{Messages: out}
}

// TurnTokenToWire 把轮次 token 伴随项转回消息面行（键 turn_id/full/brief；缺值省略键，
// 与既有"存在即带"口径一致；消费方缺值回退实时估算）。
func TurnTokenToWire(t facade.TurnToken) map[string]any {
	row := map[string]any{"turn_id": t.TurnID}
	if t.Full != nil {
		row["full"] = *t.Full
	}
	if t.Brief != nil {
		row["brief"] = *t.Brief
	}
	return row
}

// ContextPayload 是 `data-session-context` 结果 DTO（`turn_tokens` 只增伴随数组，空则不写键）。
type ContextPayload struct {
	Messages   []data.ChatMsg `json:"messages"`
	TurnTokens []any          `json:"turn_tokens,omitempty"`
}

// ContextResult 组装 `data-session-context` 结果载荷：`{messages:[…], turn_tokens:[…]}`。
// turn_tokens 为**只增**伴随数组（P3，2026-09-25）；为空时**不写该键**（与旧载荷逐字节等价）。
func ContextResult(msgs []facade.Message, tokens []facade.TurnToken) ContextPayload {
	base := MessageLoadResult(msgs)
	res := ContextPayload{Messages: base.Messages}
	if len(tokens) == 0 {
		return res
	}
	arr := make([]any, 0, len(tokens))
	for _, t := range tokens {
		arr = append(arr, TurnTokenToWire(t))
	}
	res.TurnTokens = arr
	return res
}

// MessageContentPayload 是 `{contents:{键: 正文}}` 结果 DTO（未命中的键不出现）。
type MessageContentPayload struct {
	Contents map[string]string `json:"contents"`
}

// MessageContentResult 组装 `{contents:{键: 正文}}`（未命中的键省略）。
func MessageContentResult(contents map[string]string) MessageContentPayload {
	out := make(map[string]string, len(contents))
	for k, v := range contents {
		out[k] = v
	}
	return MessageContentPayload{Contents: out}
}

// ── 群聊两表（group 域：参与者名单 / 大轮次投递对象；data-session-group-*）──────
//
// SUBCHAT-3 阶段 E（2026-10-16）。落库形状 = prjusr 两桶（`group_participants` /
// `group_round_targets`，见 internal/session/group.go）；本处只做「行 ↔ 领域 DTO」字段搬运。

// GroupParticipantRow 是参与者名单行 DTO。
type GroupParticipantRow struct {
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	Role      string `json:"role"`
	Seq       int    `json:"seq"`
}

// GroupParticipantsPayload 是 `data-session-group-participants-load` 结果 DTO。
type GroupParticipantsPayload struct {
	List []GroupParticipantRow `json:"list"`
}

// GroupParticipantsResult 组装 `data-session-group-participants-load` 结果载荷
// `{list:[{session_id, agent, role, seq}]}`（按名单固定顺序升序）。
func GroupParticipantsResult(list []facade.GroupParticipant) GroupParticipantsPayload {
	out := make([]GroupParticipantRow, 0, len(list))
	for _, p := range list {
		out = append(out, GroupParticipantRow{
			SessionID: p.SessionID, Agent: p.Agent, Role: p.Role, Seq: p.Seq,
		})
	}
	return GroupParticipantsPayload{List: out}
}

// GroupRoundTargetsPayload 是 `data-session-group-round-targets-load` 结果 DTO。
//
// S-7（DATA-OPT-1 P3）：行直接复用门面类型 `facade.GroupRoundTarget`（字段与 json tag 逐字一致）。
type GroupRoundTargetsPayload struct {
	List []facade.GroupRoundTarget `json:"list"`
}

// GroupRoundTargetsResult 组装 `data-session-group-round-targets-load` 结果载荷
// `{list:[{session_id, round, agents:[…]}]}`（按轮次升序）。
func GroupRoundTargetsResult(list []facade.GroupRoundTarget) GroupRoundTargetsPayload {
	if list == nil {
		list = []facade.GroupRoundTarget{}
	}
	return GroupRoundTargetsPayload{List: list}
}

// MessageAppendFromWire 解析 `data-session-append-message` 载荷 → 门面入参。
//
// 兼容既有两种形态（61 §3.2a）：`{turn_id, msg:{…}}`（嵌套）与扁平形态（字段直接在载荷上）。
// msg 的工具调用形状 = 消息面嵌套 `function{name,arguments}`（经内核 ChatMsg 归一为门面平铺）。
// **群聊发言标识（SUBCHAT-3 阶段 E，2026-10-16 增）**：`sender_agent` / `mentions` 在
// msg 内（嵌套）或载荷顶层（扁平）均可 —— 两者都是「消息自身的领域字段」，不进内核 ChatMsg
// （LLM 请求不含它们），故直取后落到 MessageAppendRequest 同名入参。
func MessageAppendFromWire(m map[string]any) facade.MessageAppendRequest {
	req := facade.MessageAppendRequest{TurnID: str(m["turn_id"]), Key: str(m["key"]), DialogID: str(m["dialog_id"])}
	nested, _ := m["msg"].(map[string]any)
	if len(nested) == 0 {
		nested = m
	}
	raw, err := json.Marshal(nested)
	if err != nil {
		return req
	}
	var p struct {
		data.ChatMsg
		SessionID      string `json:"session_id,omitempty"`
		Brief          string `json:"brief,omitempty"`
		ToolCallStatus string `json:"tool_call_status,omitempty"`
		AskID          string `json:"ask_id,omitempty"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return req
	}
	req.Message = data.MessageToFacade(p.ChatMsg)
	req.SessionID = p.SessionID
	req.Brief = p.Brief
	req.ToolCallStatus = p.ToolCallStatus
	// ask 关联 id：优先 msg 内，回落载荷顶层（MOD-1 M6b）。
	req.AskID = p.AskID
	if req.AskID == "" {
		req.AskID = str(m["ask_id"])
	}
	// 群聊发言标识：优先 msg 内，回落载荷顶层（两者同现时 msg 内为准）。
	req.SenderAgent = str(nested["sender_agent"])
	if req.SenderAgent == "" {
		req.SenderAgent = str(m["sender_agent"])
	}
	req.Mentions = strList(nested["mentions"])
	if req.Mentions == nil {
		req.Mentions = strList(m["mentions"])
	}
	return req
}

// ── 通用回复 ─────────────────────────────────────────────────────

// OKPayload 是 `{ok:true}` 结果 DTO（写类动作共用；`dialog_id` 仅 ensure-session 自举回带时写）。
type OKPayload struct {
	OK       bool   `json:"ok"`
	DialogID string `json:"dialog_id,omitempty"`
}

// OKResult 组装 `{ok:true}`（写类动作共用）。
func OKResult() OKPayload { return OKPayload{OK: true} }

// CleanupPayload 是 `{ok:true, count:n}` 结果 DTO（cleanup-stale）。
type CleanupPayload struct {
	OK    bool `json:"ok"`
	Count int  `json:"count"`
}

// CleanupResult 组装 `{ok:true, count:n}`（cleanup-stale）。
func CleanupResult(count int) CleanupPayload {
	return CleanupPayload{OK: true, Count: count}
}

// OKIDPayload 是 `{ok, id}` 结果 DTO（config kv save / inbox append·commit /
// session append-message / memory extract-save 共用；`id` **恒在**，不省略）。
type OKIDPayload struct {
	OK bool   `json:"ok"`
	ID string `json:"id"`
}

// OKDeletedPayload 是 `{ok, deleted:n}` 结果 DTO（data-turn-event-cleanup）。
type OKDeletedPayload struct {
	OK      bool `json:"ok"`
	Deleted int  `json:"deleted"`
}

// ListPayload 是 `{list:[…]}` 结果 DTO（config kv list / user-config list 共用）。
type ListPayload struct {
	List any `json:"list"`
}

// DataPayload 是 `{data: …}` 结果 DTO（config kv load / user-config load 共用；缺值 = null）。
type DataPayload struct {
	Data any `json:"data"`
}

// PathPayload 是 `{ok, path}` 结果 DTO（data-knowledge-create / -mkdir）。
type PathPayload struct {
	OK   bool   `json:"ok"`
	Path string `json:"path"`
}

// SnapshotPayload 是 `{snapshot: …}` 结果 DTO（data-snapshot-get）。
// **不得 omitempty**：无快照时必须仍输出 `"snapshot": null`（调用方据此回退 BuildHistory）。
type SnapshotPayload struct {
	Snapshot any `json:"snapshot"`
}

// InboxItemsPayload 是 `{ok, items:[…]}` 结果 DTO（data-inbox-list；items = 行 map 数组）。
type InboxItemsPayload struct {
	OK    bool `json:"ok"`
	Items any  `json:"items"`
}

// SessionForkPayload 是 `data-session-fork` 结果 DTO（`ok` + 派生出的会话 / 对话 id，三键恒在）。
type SessionForkPayload struct {
	OK        bool   `json:"ok"`
	DialogID  string `json:"dialog_id"`
	SessionID string `json:"session_id"`
}

// KnowledgeImportPayload 是 `data-knowledge-import` 结果 DTO（`errors` 非空才写键）。
type KnowledgeImportPayload struct {
	OK     bool  `json:"ok"`
	Paths  []any `json:"paths"`
	Errors []any `json:"errors,omitempty"`
}

// ── 小工具 ───────────────────────────────────────────────────────

func put(row map[string]any, key, val string) {
	if val != "" {
		row[key] = val
	}
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	s := string(b)
	if len(s) > 0 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func strList(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			return ss
		}
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		out = append(out, str(e))
	}
	return out
}

func intOf(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case json.Number:
		i, err := t.Int64()
		if err != nil {
			return 0
		}
		return int(i)
	}
	return 0
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true"
	}
	return false
}
