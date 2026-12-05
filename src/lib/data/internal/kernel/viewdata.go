// 会话/消息视图与工具消息契约 helper（原 persist/view.go + persist_session.go 的 helper
// 逐字下移；原 persist.go 的 svalOf 并入 Sval）。
//
// 存储形态（12-数据层）：messages 表 role=tool 的 content = {call,result,async} JSON。
// messages 表主键 = NewMessageKey（自带时间序）。
package kernel

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
)

// ToolPair status 常量（tool_pair 消息生命周期）。
const (
	ToolStatusPending     = "pending"
	ToolStatusRunning     = "running"
	ToolStatusProvisional = "provisional"
	ToolStatusCompleted   = "completed"
	ToolStatusFailed      = "failed"
	ToolStatusCancelled   = "cancelled"   // 用户主动取消（同步工具被强杀 / 后台任务被 task-stop）
	ToolStatusInterrupted = "interrupted" // 进程异常/应用关闭中断（abort），可手动重试
)

// ── role=tool 消息 content 结构（{call,result,async}）──
//
// messages 表 role=tool 的 content = ToolContent JSON：call 承载"发起内容"（工具名/参数/
// tool_call_id），result 承载"结果"，async 承载"转异步"（何时转后台/后台任务 id/pending）。

// ToolContent 是 role=tool 消息 content 的 JSON 结构。
type ToolContent struct {
	Call   *ToolCallContent   `json:"call,omitempty"`   // 发起内容
	Result *ToolResultContent `json:"result,omitempty"` // 结果
	Async  *ToolAsyncContent  `json:"async,omitempty"`  // 转异步（何时转后台/后台任务 id/pending）
}

// ToolCallContent 是工具发起内容。
type ToolCallContent struct {
	ToolCallID string `json:"tool_call_id,omitempty"` // LLM 生成的 tool-call id
	Name       string `json:"name,omitempty"`         // 工具名
	Arguments  any    `json:"arguments,omitempty"`    // 参数（JSON 对象）
}

// ToolResultContent 是工具结果。
type ToolResultContent struct {
	Content string `json:"content,omitempty"` // 结果内容
	Status  string `json:"status,omitempty"`  // 生命周期状态（completed/failed/cancelled/...）
}

// ToolAsyncContent 是"转异步/转后台"信息。
type ToolAsyncContent struct {
	Pending bool   `json:"pending,omitempty"`  // 是否已转后台挂起
	TaskID  string `json:"task_id,omitempty"`  // 后台任务 id
	MovedAt string `json:"moved_at,omitempty"` // 何时转后台（RFC3339）
}

// ParseToolContent 解析 role=tool 消息 content（{call,result,async}）。无法识别 → ok=false。
func ParseToolContent(content string) (ToolContent, bool) {
	if strings.TrimSpace(content) == "" {
		return ToolContent{}, false
	}
	var tc ToolContent
	if json.Unmarshal([]byte(content), &tc) == nil && (tc.Call != nil || tc.Result != nil || tc.Async != nil) {
		return tc, true
	}
	return ToolContent{}, false
}

// ToolBrief 生成工具消息 brief（chat 窗口 tool_pair 标题）：
// 优先使用 gateway 注入的调用展示名 `tool_call_display_name`（与 tasktree 的 TaskDisplay 同源），
// 缺省回退「工具名 + 关键参数摘要」。
func ToolBrief(tc ToolContent) string {
	if tc.Call == nil || tc.Call.Name == "" {
		return ""
	}
	if m, ok := tc.Call.Arguments.(map[string]any); ok {
		if s, ok := m["tool_call_display_name"].(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	argsJSON := ""
	if tc.Call.Arguments != nil {
		if b, err := json.Marshal(tc.Call.Arguments); err == nil {
			argsJSON = string(b)
		}
	}
	return tc.Call.Name + "(" + CompactArgs(argsJSON) + ")"
}

// ReasoningBrief 生成 assistant 消息 brief（简化的思维链内容 = 前 3 行）。
func ReasoningBrief(reasoning string) string {
	preview, _ := TruncateLines(reasoning, 3)
	return preview
}

// ToolLLMContentStatus 按行级 `tool_call_status` 提取 role=tool 记录给 LLM 重放用的*结果文本*：
// {call,result,async} → result.content；无法解析（纯文本）→ 原样返回。未完成的工具按状态给出
// **明确占位文案**（中途插话设计 §3.8：运行中 / 已中断 / 已取消的工具不得投影为空串——插入轮与
// 重启后的「继续」都会带上未完成的工具行，空串会让 LLM 误判为"工具返回了空结果"）。
//
// 存储形态（content = {call,result,async} JSON）是给视图/前端消费的，不能直接喂回 LLM
// （LLM 需要的是裸结果文本，与 tool_call_id 配对）；故读取侧在此归一。
//
// status 为空（旧数据 / 无状态列）→ 与旧行为逐字节一致。
func ToolLLMContentStatus(content, status string) string {
	if tc, ok := ParseToolContent(content); ok {
		if tc.Result != nil {
			if strings.TrimSpace(tc.Result.Content) != "" {
				return tc.Result.Content
			}
			return toolPlaceholder(status)
		}
		return toolPlaceholder(status)
	}
	if strings.TrimSpace(content) == "" {
		return toolPlaceholder(status)
	}
	return content
}

// toolPlaceholder 返回未完成 / 空结果工具给 LLM 的占位文案（见设计 §3.8 状态表）。
func toolPlaceholder(status string) string {
	switch status {
	case "running", "pending", "provisional":
		return "（工具执行中，结果稍后返回）"
	case "interrupted":
		return "（工具已中断，未获得结果；如需重试请使用「重试」）"
	case "cancelled":
		return "（工具已取消）"
	case "failed":
		return "（工具执行失败）"
	case "completed":
		return "（工具执行完成，无文本输出）"
	default:
		return ""
	}
}

// ToolViewFields 从消息记录提取 tool 视图字段（{call,result,async} 结构）。返回 argsJSON
// 为空串表示无参数。
func ToolViewFields(m data.Record) (toolCallID, taskID, name, argsJSON, result, status string) {
	tc, _ := ParseToolContent(Sval(m["content"]))
	if tc.Call != nil {
		toolCallID, name = tc.Call.ToolCallID, tc.Call.Name
		if tc.Call.Arguments != nil {
			if b, err := json.Marshal(tc.Call.Arguments); err == nil {
				argsJSON = string(b)
			}
		}
	}
	if tc.Result != nil {
		result, status = tc.Result.Content, tc.Result.Status
	}
	if tc.Async != nil {
		taskID = tc.Async.TaskID
	}
	if toolCallID == "" {
		toolCallID = Sval(m["tool_call_id"])
	}
	if status == "" {
		status = Sval(m["tool_call_status"])
	}
	return
}

// Sval 把 Record 值转字符串（Record 由 json.Unmarshal 产生：string/float64/bool/nil；
// 数字归一为十进制字面量，其余按 fmt.Sprint）。
func Sval(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// RecordView 把 data.Record 转为可序列化 map：剥离 _key；keyField 缺失时用桶主键补。
func RecordView(r data.Record, keyField string) map[string]any {
	out := make(map[string]any, len(r))
	for k, v := range r {
		if k == data.KeyField {
			continue
		}
		out[k] = v
	}
	if keyField != "" {
		if _, ok := out[keyField]; !ok {
			if k, ok := r[data.KeyField]; ok {
				out[keyField] = k
			}
		}
	}
	return out
}

// ── 会话列表 helper（data-session-list / latest / active-get 共用）──

// SessionActivity 返回会话活动时间（last_activity 优先，回落 updated_at）。
func SessionActivity(s map[string]any) string {
	if a := Sval(s["last_activity"]); a != "" {
		return a
	}
	return Sval(s["updated_at"])
}

// LatestTopSession 返回**最近活动**的顶层会话记录（无则 nil）。
// 下推顶层维度：Where{parent_id:""} 命中 sessions_by_top 索引前缀 "\x00"（顶层会话恒写 parent_id=""）；
// 「最近活动」口径与 SessionList 一致（SessionActivity：last_activity 优先、回落 updated_at），故取回
// 顶层集合后按该口径取最大者（而非仅按 created_at 取「最新创建」——与列表排序口径统一）。
// OrderBy created_at desc 仅用于命中索引路由，不决定最终选中项。
//
// ⚠️ 复杂度 O(N)（N = 顶层会话数）：sessions_by_top 索引的排序列为 created_at，而选中口径是
// SessionActivity（last_activity/updated_at），二者不一致 → OrderDesc 使 skipSort=false，无法借索引序
// 提前收敛；且**不能**加 Limit 截断（O(1) 首行 ≠ 最近活动行，截断会选错）。故此处必然全量物化顶层
// 集合 + 内存扫描取最大，每次 SessionLatest / SessionActiveGet 回落（活动态失效）均付此代价。
// 未引入「按 last_activity 排序」的专用索引（需贯穿全部会话写入口维护，超出最小修复范围）；N 由用户
// 顶层会话数上限约束（远小于全表规模），现状可接受。
func LatestTopSession(prj *data.DB) (data.Record, error) {
	recs, _, err := prj.Table("sessions").Query(data.Query{
		Where: data.Record{"parent_id": ""}, OrderBy: "created_at", OrderDesc: true,
	})
	if err != nil {
		return nil, err
	}
	var best data.Record
	bestAct := ""
	for _, r := range recs {
		act := SessionActivity(r)
		if best == nil || act > bestAct {
			best, bestAct = r, act
		}
	}
	return best, nil
}

// ── 历史分页 helper（data-session-history）──

// TurnIDOf 取 turn 记录 id（turn_id 优先，回落桶主键）。
func TurnIDOf(r data.Record) string {
	if id := Sval(r["turn_id"]); id != "" {
		return id
	}
	return Sval(r[data.KeyField])
}

// TurnStatsByMap 统计一个 turn 的消息数与内容字节（基于按 turn 分组的全量消息）。
func TurnStatsByMap(byTurn map[string][]data.Record, turnID string) (int, int) {
	cnt, sz := 0, 0
	for _, m := range byTurn[turnID] {
		cnt++
		sz += len(Sval(m["content"]))
		sz += len(Sval(m["brief"]))
	}
	return cnt, sz
}

// ── 消息全文（data-session-content）──

// MessageContentsByKey 按 key 批量取消息全文：message:<id> → messages 表 content（须属
// 该会话）；tool_call:<id> → 该会话 role=tool 消息 content 解析出的完整参数 JSON；
// tool_result:<tool_call_id> → 该会话 role=tool 消息 **content 原文**（{call,result,async} JSON
// 字符串，2026-09-18 为「异步结果读 message 表」新增的 key 形态——调用方解析 result/async 段）。
// 返回 {<key>: <内容字符串>}；找不到的 key 省略。
func MessageContentsByKey(prj *data.DB, sessionID string, keys []string) map[string]any {
	out := map[string]any{}
	need := map[string]bool{}
	for _, k := range keys {
		switch {
		case strings.HasPrefix(k, "tool_call:"):
			need[strings.TrimPrefix(k, "tool_call:")] = true
		case strings.HasPrefix(k, "tool_result:"):
			need[strings.TrimPrefix(k, "tool_result:")] = true
		}
	}
	// R8-A-4：改「整会话一次性全量读入内存后再按 tool_call_id 过滤」（峰值内存 = 全会话消息）
	// 为**按需批量 IN 查询**：Where{session_id} + tool_call_id IN (...) 一次取回全部命中行，
	// 每个 id 的命中集仍按 created_at 升序；不再逐 id 发起 Query（SQL backend 下即 N+1）。
	byCall := map[string][]data.Record{}
	if len(need) > 0 {
		ids := make([]string, 0, len(need))
		for id := range need {
			ids = append(ids, id)
		}
		recs, err := prj.Table("messages").QueryIn("tool_call_id", ids, data.Record{"session_id": sessionID}, "created_at", 0)
		if err == nil {
			for _, rec := range recs {
				id := Sval(rec["tool_call_id"])
				byCall[id] = append(byCall[id], rec)
			}
		}
	}
	for _, k := range keys {
		switch {
		case strings.HasPrefix(k, "message:"):
			id := strings.TrimPrefix(k, "message:")
			var rec data.Record
			ok, _ := prj.Table("messages").Get(id, &rec)
			if ok && Sval(rec["session_id"]) == sessionID {
				out[k] = Sval(rec["content"])
			}
		case strings.HasPrefix(k, "tool_call:"):
			id := strings.TrimPrefix(k, "tool_call:")
			recs := byCall[id]
			if len(recs) > 0 {
				// {call,result,async} 取 call.arguments。
				_, _, _, argsJSON, _, _ := ToolViewFields(recs[0])
				out[k] = argsJSON
			}
		case strings.HasPrefix(k, "tool_result:"):
			id := strings.TrimPrefix(k, "tool_result:")
			for _, rec := range byCall[id] {
				if Sval(rec["role"]) != "tool" {
					continue
				}
				out[k] = Sval(rec["content"])
				break
			}
		}
	}
	return out
}

// ── 消息视图（data-session-history；tool_pair 展开 / reasoning 截断）──

// MetaOfRecord 取消息记录上的工具 `_meta`（I-60）：map 直取；字符串形态（兼容）尝试 JSON 解析；
// 无/非法 → nil。
func MetaOfRecord(rec data.Record) map[string]any {
	switch v := rec["_meta"].(type) {
	case map[string]any:
		if len(v) > 0 {
			return v
		}
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(v), &m) == nil && len(m) > 0 {
			return m
		}
	}
	return nil
}

// CompactArgs 生成工具参数单行摘要（对齐旧 formatToolCallArgsCompact）。
//
// 按 **JSON 原始键序**取前 3 个参数（此前按 map 迭代 → 每次顺序可能不同，
// 落库 brief / 视图 simplified 抖动）：流式 token 解码，不依赖 map 迭代序。
func CompactArgs(argsStr string) string {
	dec := json.NewDecoder(strings.NewReader(argsStr))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return ""
	}
	var parts []string
	for dec.More() && len(parts) < 3 {
		kt, err := dec.Token()
		if err != nil {
			return ""
		}
		k, _ := kt.(string)
		var v any
		if err := dec.Decode(&v); err != nil {
			return ""
		}
		if s, ok := v.(string); ok && len(s) > 80 {
			parts = append(parts, fmt.Sprintf("%s=...</%d chars>", k, len(s)))
		} else {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if dec.More() {
		return strings.Join(parts, ", ") + ", ..."
	}
	return strings.Join(parts, ", ")
}

// SummarizeResult 生成工具结果单行摘要。
func SummarizeResult(result string) string {
	if result == "" {
		return "failed"
	}
	for _, line := range strings.SplitN(result, "\n", 2) {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if len(trimmed) > 100 {
				return trimmed[:100] + "..."
			}
			return trimmed
		}
	}
	return "ok"
}

// TruncateLines 返回前 maxLines 行（截断标记 hasMore）。
func TruncateLines(s string, maxLines int) (string, bool) {
	if s == "" {
		return "", false
	}
	lines := strings.SplitN(s, "\n", maxLines+1)
	if len(lines) <= maxLines {
		return s, false
	}
	return strings.Join(lines[:maxLines], "\n"), true
}

// RFC3339FixedNano 固定 9 位纳秒 RFC3339：保证同轮消息 created_at 字符串排序 = 时间序
// （RFC3339Nano 裁剪尾零导致同秒不同位数排序不稳；对齐 server AppendFull）。
// 单一定义在根包 data（table.go 的 Upsert 隐式时间戳同用），此处别名转发供 internal 各域引用。
const RFC3339FixedNano = data.RFC3339FixedNano

// NewMessageKey 生成 messages 表主键：M + UTC 时间戳(yyyyMMddHHmmss, 14 位) + 微秒(6 位)
// + 4 位随机数 = 25 字符（如 M202609121015307123450842）。key 自带时间序（可区间扫描）；
// 读取/排序仍以 created_at 为准，兼容旧 key（m-<rand>）。
// rand 失败返回错误（不静默降级为常量后缀 —— 否则同微秒内 key 恒相同 → 碰撞；口径同 auth/projectid）。
func NewMessageKey() (string, error) {
	now := time.Now().UTC()
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("kernel: gen message key: %w", err)
	}
	n := (int(b[0])<<8 | int(b[1])) % 10000
	return fmt.Sprintf("M%s%06d%04d", now.Format("20060102150405"), now.Nanosecond()/1000, n), nil
}

// NewInboxKey 生成 inbox_items 表主键：I + UTC 时间戳 + 微秒 + 4 位随机数（同 NewMessageKey 口径，
// 自带时间序；读取/排序仍以 created_at 为准）。
func NewInboxKey() (string, error) {
	now := time.Now().UTC()
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("kernel: gen inbox key: %w", err)
	}
	n := (int(b[0])<<8 | int(b[1])) % 10000
	return fmt.Sprintf("I%s%06d%04d", now.Format("20060102150405"), now.Nanosecond()/1000, n), nil
}

// InboxMessageKey 返回 inbox 提交的**确定性消息主键**（同一 inbox 恒同键）：
// data-inbox-commit 的重试幂等依据（消息行已存在 → 只补置 consumed，不重复落库）。
func InboxMessageKey(inboxID string) string {
	return "M-INBOX-" + inboxID
}

// FindToolMessageKey 在同轮消息中找 role=tool 且 tool_call_id 匹配的既有行主键（未命中 → ""）。
// 供 append-message 让同一工具调用的 running 行与终态**复用同一行**（就地回填，不产生重复
// tool_pair）：重启后重试路径内存无主键时据此回填。
func FindToolMessageKey(prj *data.DB, turnID, toolCallID string) string {
	if prj == nil || turnID == "" || toolCallID == "" {
		return ""
	}
	recs, _, err := prj.Table("messages").Query(data.Query{
		// role=tool 与注释/语义对齐（此前 Where 漏带 role）：同轮同 tool_call_id 的既有行取工具行。
		Where: data.Record{"turn_id": turnID, "tool_call_id": toolCallID, "role": "tool"},
		// OrderBy 命中 messages_by_turn（A-05：无 OrderBy 禁索引路由 → 回退全桶扫描）。
		OrderBy: "created_at", Limit: 1,
	})
	if err != nil || len(recs) == 0 {
		return ""
	}
	return Sval(recs[0][data.KeyField])
}

// MsgRowToChat 把 messages 表行转 ChatMsg（tool_calls JSON 还原；role=tool 的 content 由
// {call,result,async} 归一为裸结果文本；role 空 = 非法行）。
func MsgRowToChat(rec data.Record) (data.ChatMsg, bool) {
	m := data.ChatMsg{Role: Sval(rec["role"])}
	if m.Role == "" {
		return m, false
	}
	if m.Role == "tool" {
		// role=tool 存储形态为 {call,result,async} JSON；LLM 重放需要裸结果文本 → 归一。
		// 未完成 / 空结果的工具按状态给明确占位（设计 §3.8），不得投影为空串。
		m.Content = ToolLLMContentStatus(Sval(rec["content"]), Sval(rec["tool_call_status"]))
	} else {
		m.Content = Sval(rec["content"])
	}
	m.Kind = Sval(rec["kind"])
	m.ToolCallID = Sval(rec["tool_call_id"])
	// 行级工具状态随投影回带（恢复预演据此区分「已完成 / 已中断」；普通消息空串省略）。
	m.ToolCallStatus = Sval(rec["tool_call_status"])
	m.Reasoning = Sval(rec["reasoning"])
	m.Meta = MetaOfRecord(rec) // 工具 meta 子集（若落库）随 ChatMsg 回带（load-messages/context）
	if tc := rec["tool_calls"]; tc != nil {
		var b []byte
		switch v := tc.(type) {
		case string:
			b = []byte(v)
		default:
			b, _ = json.Marshal(v)
		}
		var calls []data.ToolCall
		if json.Unmarshal(b, &calls) == nil {
			m.ToolCalls = calls
		}
	}
	return m, true
}
