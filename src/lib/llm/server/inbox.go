// INBOX 方法面（中途插话 / 等下一轮的统一发送入口）。
//
// 设计见 `docs/agent-chat/中途插话设计方案.md` §3.3 / §5.1.1 / §6.2.3：
//   - 所有发送先落 prjusr `inbox_items`（status=pending），由 llm-server 按当前相位分类：
//     `toolPending`/`awaitJoin` → `insert`（立即插入并消费）；`streaming`/无运行轮 → `next_turn`；
//   - 消费 = 落 `messages` + 置 `consumed`（本文件负责调度，落库走既有 session 数据面）；
//   - 撤回 → `discarded`；`next_turn → insert` 提升仅当该会话处于可插入相位。
//
// 消息面（61 冻结）：仅 `llm-inbox-add/list/discard/promote` 四条方法面；持久化经
// `data-inbox-append/list/update` 内部面（llm-server 不直连 prjusr 库）。
//
// lane 分类（2026-11-16 inbox 架构整理，见 `session/inbox.LaneOfType`）：
//   - 持久 lane：用户意图 `next_turn` / `insert` → 落 `inbox_items`；重启后按 pending 只恢复
//     user 类型（按会话懒加载），空闲会话恢复后继续消费；
//   - 易失 lane：`tool_result` / `notify` / `control` / `runtime` → 不落本表；事实已在 messages /
//     turn / task 状态里（或已过期），启动清空、不回放。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/chonkpilot/chonkpilot-data/facade"
	sessioninbox "github.com/lsong98sh/chonkpilot-agent/session/inbox"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// inboxAddReq 是 llm-inbox-add 载荷（61 §4.3）。
type inboxAddReq struct {
	InstanceID     string `json:"instance_id"`
	WorkDir        string `json:"work_dir,omitempty"`
	DataDir        string `json:"data_dir,omitempty"`
	Session        string `json:"session"`
	Turn           string `json:"turn,omitempty"`
	LLM            string `json:"llm,omitempty"`
	Content        string `json:"content"`
	Think          any    `json:"think,omitempty"`
	Effort         any    `json:"effort,omitempty"`
	ScenarioID     string `json:"scenario_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// Source = 入队来源（可选）。`mobile`（H5/远程接入）与空（桌面）语义一致：
	// 均可排队 / 插话；仅用于前端标识来源。
	Source string `json:"source,omitempty"`
	// Insert = 用户显式「插话」意向（2026-11-01）：true → 登记 `type=insert` pending，
	// 当前会话处于可插入相位（有在飞工具）时把**全部意向项一次性批量插入**；否则保持 pending
	// 等相位。缺省 / false → `next_turn` 排队等本轮结束。
	Insert bool `json:"insert,omitempty"`
}

// inboxIDReq 是 discard / revert / promote 载荷（promote 支持 ids[] 多选）。
type inboxIDReq struct {
	InstanceID string   `json:"instance_id"`
	ID         string   `json:"id"`
	IDs        []string `json:"ids,omitempty"`
}

// inboxListReq 是 llm-inbox-list 载荷。
type inboxListReq struct {
	InstanceID string `json:"instance_id"`
	WorkDir    string `json:"work_dir,omitempty"`
	DataDir    string `json:"data_dir,omitempty"`
	Session    string `json:"session"`
	Status     string `json:"status,omitempty"`
}

// ── 数据面助手（data-inbox-*）────────────────────────────────────────────

// inboxAppend 写入一条待处理发送，返回 id。
//
// 只允许持久 lane（`next_turn` / `insert`）：`inbox_items` 是用户意图队列；工具回执 / 通知 /
// 控制 / 运行时事件属于易失 lane，不得持久化（启动不回放）。数据面也会校验，这里是服务层防线。
func (s *Server) inboxAppend(instanceID string, scope facade.Scope, req facade.InboxAppendRequest) (string, error) {
	if !sessioninbox.IsDurableType(req.Type) {
		return "", fmt.Errorf("inbox: type must be durable（next_turn|insert），got %q", req.Type)
	}
	req.InstanceID = instanceID
	req.Scope = scope
	req.DialogID = s.dialogForWrite(instanceID, req.SessionID, scope)
	if s.cfg != nil {
		// 本地有界单事务（§2.4 白名单）：门面直调，避免总线派发线程内 Emit().Wait()。
		res, err := s.cfg.InboxAppend(req)
		if err != nil {
			return "", err
		}
		return res.ID, nil
	}
	payload := map[string]any{
		"session":         req.SessionID,
		"turn_id":         req.TurnID,
		"type":            req.Type,
		"llm":             req.LLM,
		"content":         req.Content,
		"think":           req.Think,
		"effort":          req.Effort,
		"scenario_id":     req.ScenarioID,
		"idempotency_key": req.IdempotencyKey,
		"source":          req.Source,
	}
	if req.DialogID != "" {
		payload["dialog_id"] = req.DialogID
	}
	res, err := dataRequest(s.bus, "data-inbox-append", map[string]any{
		"instance_id": instanceID,
		"work_dir":    scope.WorkDir,
		"data_dir":    scope.DataDir,
		"data":        payload,
	})
	if err != nil {
		return "", err
	}
	return str(res["id"]), nil
}

// inboxList 读 inbox 项（status 缺省 = pending，按 created_at 升序）。
//
// 只返回**持久 lane**（`next_turn` / `insert`，见 session/inbox.LaneOfType）：`inbox_items`
// 是用户意图的唯一持久队列；工具回执 / 通知 / 控制 / 运行时事件均不落本表（易失，启动清空）。
func (s *Server) inboxList(instanceID, sessionID, status string) ([]facade.InboxItem, error) {
	scope := s.scopeForSession(instanceID, sessionID)
	req := facade.InboxListRequest{
		InstanceID: instanceID,
		Scope:      scope,
		DialogID:   s.ensureDialogIndex(instanceID, sessionID, scope),
		SessionID:  sessionID,
		Status:     status,
	}
	if s.cfg != nil {
		res, err := s.cfg.InboxList(req)
		if err != nil {
			if strings.Contains(err.Error(), "dialog_required") {
				return nil, nil
			}
			return nil, err
		}
		return durableInboxItems(res.Items), nil
	}
	payload := map[string]any{"session": sessionID, "status": status}
	if req.DialogID != "" {
		payload["dialog_id"] = req.DialogID
	}
	res, err := dataRequest(s.bus, "data-inbox-list", map[string]any{
		"instance_id": instanceID,
		"work_dir":    scope.WorkDir,
		"data_dir":    scope.DataDir,
		"data":        payload,
	})
	if err != nil {
		// 一树一库：会话行 / 对话未知（`dialog_required`）→ 该会话必然没有 inbox 项：
		// 按空返回，不把该错误抛给前端（避免「加载消息失败」噪声）。
		// （`dialog_id` 恒必填 —— 旧布局已退场，见 61 §0.6。）
		if strings.Contains(err.Error(), "dialog_required") {
			return nil, nil
		}
		return nil, err
	}
	raw, _ := res["items"].([]any)
	items := make([]facade.InboxItem, 0, len(raw))
	for _, v := range raw {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		item := facade.InboxItem{
			ID:             str(m["id"]),
			SessionID:      sessionID,
			TurnID:         str(m["turn_id"]),
			Type:           str(m["type"]),
			LLM:            str(m["llm"]),
			Content:        str(m["content"]),
			ScenarioID:     str(m["scenario_id"]),
			Status:         str(m["status"]),
			IdempotencyKey: str(m["idempotency_key"]),
			CreatedAt:      str(m["created_at"]),
			Source:         str(m["source"]),
		}
		items = append(items, item)
	}
	return durableInboxItems(items), nil
}

// durableInboxItems 只保留持久 lane 类型（未知 / 易失类型不进入用户队列视图）。
func durableInboxItems(items []facade.InboxItem) []facade.InboxItem {
	out := make([]facade.InboxItem, 0, len(items))
	for _, it := range items {
		if sessioninbox.IsDurableType(it.Type) {
			out = append(out, it)
		}
	}
	return out
}

// inboxUpdate 更新 inbox 项（空字段 = 不改；content 非空 = 就地覆盖正文，
// 供 NEXTRUN-1 §3.5「同轮多次调用只保留最后一条」）。
func (s *Server) inboxUpdate(instanceID, id, status, typ, content string) error {
	scope := facade.Scope{}
	req := facade.InboxUpdateRequest{
		InstanceID: instanceID,
		ID:         id,
		Status:     status,
		Type:       typ,
		Content:    content,
	}
	// 一树一库：按内存索引回查该 inbox 项所属会话 → 补 dialog_id（未知则不写键）。
	if item, ok := s.inboxLookup(id); ok {
		scope = s.scopeForSession(instanceID, item.SessionID)
		req.Scope = scope
		req.DialogID = s.ensureDialogIndex(instanceID, item.SessionID, scope)
	}
	if s.cfg != nil {
		// 本地有界单事务（§2.4 白名单）：门面直调，避免总线派发线程内 Emit().Wait()。
		_, err := s.cfg.InboxUpdate(req)
		return err
	}
	payload := map[string]any{"id": id, "status": status, "type": typ, "content": content}
	if req.DialogID != "" {
		payload["dialog_id"] = req.DialogID
	}
	_, err := dataRequest(s.bus, "data-inbox-update", map[string]any{
		"instance_id": instanceID,
		"work_dir":    scope.WorkDir,
		"data_dir":    scope.DataDir,
		"data":        payload,
	})
	return err
}

// ── 内存索引（promote/discard 仅携带 id，需回查 session / type）─────────────
//
// LLM-P4（inboxIndex 分桶 / 有界）：
//   - **分桶**：`inboxPending[session] = {id → type}` 只装 pending 项 → `inboxHasPending`
//     由「遍历全部 inbox 项」变为「只看该会话的 pending 项」（长跑进程下 O(总项数) → O(本会话项数)）；
//   - **有界**：终态项（consumed / discarded）按 FIFO 只保留最近 `inboxTerminalKeep` 条，
//     超出即从主索引淘汰最旧条目（幂等消费/撤回守卫只对近期项有意义；重启后索引本就从空建立，
//     淘汰后的行为与该情形等价：`inboxLookup` 未命中）。

// inboxTerminalKeep 是终态项在主索引中的保留条数上限（超出淘汰最旧；见文件内说明）。
const inboxTerminalKeep = 1024

// inboxRemember 写入/刷新索引项（状态与类型取 item 当前值）。
//
// instanceID 只用于**会话分桶键**：同一窗口两个 workdir 的同名 session 各自一桶（见 runKey）。
func (s *Server) inboxRemember(instanceID string, item facade.InboxItem) {
	if item.ID == "" {
		return
	}
	s.inboxMu.Lock()
	if s.inboxIndex == nil {
		s.inboxIndex = map[string]facade.InboxItem{}
	}
	if s.inboxPending == nil {
		s.inboxPending = map[string]map[string]string{}
	}
	if s.inboxBucketOf == nil {
		s.inboxBucketOf = map[string]string{}
	}
	s.inboxRememberLocked(instanceID, item)
	s.inboxMu.Unlock()
}

// inboxRememberLocked 索引写入的加锁实现（调用方持 s.inboxMu）。
func (s *Server) inboxRememberLocked(instanceID string, item facade.InboxItem) {
	prev, existed := s.inboxIndex[item.ID]
	s.inboxIndex[item.ID] = item
	// 只有持久 lane（next_turn / insert）进入 pending 桶：易失项（tool_result / notify /
	// control / runtime）不参与「用户队列是否有待消费项」判定，也永不被 next_turn 消费。
	if item.Status == sessioninbox.StatusPending && sessioninbox.IsDurableType(item.Type) {
		key := s.inboxBucketOf[item.ID]
		if key == "" {
			key = s.runKey(instanceID, item.SessionID)
		}
		bucket := s.inboxPending[key]
		if bucket == nil {
			bucket = map[string]string{}
			s.inboxPending[key] = bucket
		}
		bucket[item.ID] = item.Type
		s.inboxBucketOf[item.ID] = key
		return
	}
	// 终态：移出 pending 桶；**首次**进入终态时登记 FIFO（重复 remember 不重复登记）。
	s.inboxDropPendingLocked(item.ID)
	if !existed || prev.Status == sessioninbox.StatusPending {
		s.inboxTerminal = append(s.inboxTerminal, item.ID)
		s.inboxTrimTerminalLocked()
	}
}

// inboxDropPendingLocked 从 pending 桶移除一项（桶空则删桶）。
func (s *Server) inboxDropPendingLocked(id string) {
	key := s.inboxBucketOf[id]
	if key == "" {
		return
	}
	delete(s.inboxBucketOf, id)
	bucket := s.inboxPending[key]
	if bucket == nil {
		return
	}
	delete(bucket, id)
	if len(bucket) == 0 {
		delete(s.inboxPending, key)
	}
}

// inboxTrimTerminalLocked 淘汰最旧的终态条目（主索引有界）。
func (s *Server) inboxTrimTerminalLocked() {
	for len(s.inboxTerminal) > inboxTerminalKeep {
		oldest := s.inboxTerminal[0]
		s.inboxTerminal = s.inboxTerminal[1:]
		if cur, ok := s.inboxIndex[oldest]; ok && cur.Status != sessioninbox.StatusPending {
			delete(s.inboxIndex, oldest)
		}
	}
	// 长跑下 FIFO 与索引同步增长/裁短：两者规模同阶，切片残留不影响正确性（容量由 GC 回收）。
	if len(s.inboxTerminal) == 0 {
		s.inboxTerminal = nil
	}
}

func (s *Server) inboxLookup(id string) (facade.InboxItem, bool) {
	s.inboxMu.Lock()
	item, ok := s.inboxIndex[id]
	s.inboxMu.Unlock()
	return item, ok
}

// inboxSetStatus 同步内存索引中的状态（consumed / discarded）。
func (s *Server) inboxSetStatus(id, status string) {
	s.inboxMu.Lock()
	if it, ok := s.inboxIndex[id]; ok {
		it.Status = status
		s.inboxRememberLocked("", it)
	}
	if status != sessioninbox.StatusPending {
		delete(s.inboxQueued, id) // 终态 → 不再需要「已投递待消费」标记
	}
	s.inboxMu.Unlock()
}

// inboxHasPending 报告该会话是否有待消费的**持久 lane** inbox 项（next_turn 或 insert 意向）。
// 内存索引分桶直取；避免无项时也发起数据面请求（测试/关停期间不必要地打开 prjusr 库）。
func (s *Server) inboxHasPending(instanceID, sessionID string) bool {
	s.inboxMu.Lock()
	defer s.inboxMu.Unlock()
	return len(s.inboxPending[s.runKey(instanceID, sessionID)]) > 0
}

// pendingInboxCount 返回该会话 durable pending 项数（懒恢复后从数据面读）。
// ok=false = 数据面不可用 / 读取失败：调用方不得据此判定空闲（保守按"非 idle"处理）。
func (s *Server) pendingInboxCount(instanceID, sessionID string) (int, bool) {
	if instanceID == "" || sessionID == "" {
		return 0, false
	}
	s.inboxEnsureDurableLoaded(instanceID, sessionID)
	items, err := s.inboxList(instanceID, sessionID, sessioninbox.StatusPending)
	if err != nil {
		logf("[chonkpilot-server] pendingInboxCount(%s): %v\n", sessionID, err)
		return 0, false
	}
	return len(items), true
}

// inboxHasPendingSource 报告该会话是否有指定来源的 pending 项（source="" = 任意外观来源）。
// 消费循环的「再跑一轮」用它，避免只消费子集时被其它来源的 pending 空转。
func (s *Server) inboxHasPendingSource(instanceID, sessionID, source string) bool {
	if source == "" {
		return s.inboxHasPending(instanceID, sessionID)
	}
	s.inboxMu.Lock()
	defer s.inboxMu.Unlock()
	for id := range s.inboxPending[s.runKey(instanceID, sessionID)] {
		if it, ok := s.inboxIndex[id]; ok && it.Source == source {
			return true
		}
	}
	return false
}

// inboxEnsureDurableLoaded 是启动后的**按会话懒恢复**：把该会话的 durable pending
// （next_turn / insert）从 prjusr `inbox_items` 读回内存索引。每个 (instance, session) 只加载一次
// （失败 → 撤销标记，留待下次重试）：
//   - 只恢复用户意图（持久 lane）；工具回执 / 通知 / 控制 / 运行时事件均为易失项，**不恢复、不回放**；
//   - 按会话懒加载，避免启动时全库扫描所有对话；
//   - 恢复后由调用方按需触发 `consumeNextTurn`（空闲会话不得把用户消息搁死）。
func (s *Server) inboxEnsureDurableLoaded(instanceID, sessionID string) {
	if sessionID == "" || (s.bus == nil && s.cfg == nil) {
		return // 无数据面（纯单测的最小 Server）→ 无可恢复来源
	}
	key := s.runKey(instanceID, sessionID)
	s.inboxMu.Lock()
	if s.inboxLoaded == nil {
		s.inboxLoaded = map[string]bool{}
	}
	if s.inboxLoaded[key] {
		s.inboxMu.Unlock()
		return
	}
	s.inboxLoaded[key] = true // 先占位：并发调用只加载一次
	s.inboxMu.Unlock()

	items, err := s.inboxList(instanceID, sessionID, sessioninbox.StatusPending)
	if err != nil {
		// 读取失败（锁 / 损坏）→ 允许下次重试；本次不从内存索引误判「无 pending」。
		s.inboxMu.Lock()
		delete(s.inboxLoaded, key)
		s.inboxMu.Unlock()
		logf("[chonkpilot-server] inbox 懒恢复失败（session=%s）: %v\n", sessionID, err)
		return
	}
	for _, it := range items {
		s.inboxRemember(instanceID, it) // inboxList 已过滤：这里只会是 durable 类型
	}
}

// ── 方法面 handler ──────────────────────────────────────────────────────

// onInboxAdd 统一发送入口（2026-11-01 语义调整）：
//   - 无运行轮 → `next_turn` 落库后立即消费，起新一轮；
//   - 有运行轮 + `insert=true`（用户显式「插话」）→ 登记 `insert` 意向（pending），
//     相位可插入时把该会话**全部意向项一次性批量插入**；否则等相位事件（工具派发 /
//     回执清空）到达时投递；
//   - 有运行轮 + 缺省 → `next_turn` 排队，本轮结束自动消费。
//
// 不再按相位自动插话（原 ClassifyAdd 行为）：插话是用户显式动作。
func (s *Server) onInboxAdd(_ context.Context, _ string, v *mq.Value) error {
	var req inboxAddReq
	if err := json.Unmarshal(v.Payload, &req); err != nil {
		v.Result = map[string]any{"ok": false, "id": "", "type": "next_turn"}
		return nil
	}
	if strings.TrimSpace(req.InstanceID) == "" || strings.TrimSpace(req.Session) == "" ||
		strings.TrimSpace(req.Content) == "" {
		v.Result = map[string]any{"ok": false, "id": "", "type": "next_turn"}
		return nil
	}
	if req.WorkDir != "" {
		s.rememberScope(req.InstanceID, req.Session, "", facade.Scope{WorkDir: req.WorkDir, DataDir: req.DataDir})
	}
	// INPUTVAL-1：后端复验单条输入长度（超限明确拒绝，不静默截断）。
	if n := len([]rune(req.Content)); n > maxChatInputChars {
		v.Result = map[string]any{"ok": false, "id": "", "type": "next_turn",
			"error": fmt.Sprintf("消息超长（%d 字符，上限 %d）", n, maxChatInputChars)}
		return nil
	}
	// 用户排队输入 = 用户动作 → 重置 next_run 连续计数（NEXTRUN-1 §3.3.3）。
	s.resetNextRunCount(req.InstanceID, req.Session)

	tc := s.turnBySessionForAdd(req.InstanceID, req.Session)
	typ := string(sessioninbox.NextTurn)
	turnID := ""
	// 插话意向只在**有运行轮**时有效（无轮 = 直接起新一轮）。
	if req.Insert && tc != nil {
		typ = string(sessioninbox.Insert)
		turnID = tc.req.Turn
	}

	scope := s.scopeForSession(req.InstanceID, req.Session)
	id, err := s.inboxAppend(req.InstanceID, scope, facade.InboxAppendRequest{
		SessionID: req.Session, TurnID: turnID, Type: typ,
		LLM: req.LLM, Content: req.Content, Think: req.Think, Effort: req.Effort,
		ScenarioID: req.ScenarioID, IdempotencyKey: req.IdempotencyKey, Source: req.Source,
	})
	if err != nil {
		logf("[chonkpilot-server] llm-inbox-add 落库失败（session=%s）: %v\n", req.Session, err)
		v.Result = map[string]any{"ok": false, "id": "", "type": "next_turn"}
		return nil
	}
	item := facade.InboxItem{
		ID: id, SessionID: req.Session, TurnID: turnID, Type: typ,
		LLM: req.LLM, Content: req.Content, ScenarioID: req.ScenarioID,
		Status: sessioninbox.StatusPending, IdempotencyKey: req.IdempotencyKey, Source: req.Source,
	}
	s.inboxRemember(req.InstanceID, item)
	s.publishInboxChanged(req.InstanceID, req.Session, "added", []string{id})
	// 落库期间目标轮可能已收尾（`turnBySessionForAdd` 取到 tc 后才写库）：此时轮末消费可能
	// 已经跑过、看不到本条 → 按「无运行轮」补发一次消费（否则 next_turn / insert 会滞留）。
	live := tc != nil && s.turnBySessionForAdd(req.InstanceID, req.Session) == tc
	if typ == string(sessioninbox.Insert) {
		if live {
			// 相位满足 → 该会话全部意向项一次性批量投递（本次新增项也在其中）。
			s.flushInsertIntents(tc)
		} else {
			go s.consumeNextTurn(req.InstanceID, req.Session)
		}
		v.Result = map[string]any{"ok": true, "id": id, "type": typ}
		return nil
	}
	// 未进入插入帧（排队 / 无运行轮）：等本轮结束或无轮时由 consumeNextTurn 消费。
	v.Result = map[string]any{"ok": true, "id": id, "type": typ}
	if !live {
		// 无运行轮（或落库期间已收尾）→ 立即以该条起新一轮（设计 §3.3「done / 无 turn → 立即消费」）。
		go s.consumeNextTurn(req.InstanceID, req.Session)
	}
	return nil
}

// onInboxList 读回 inbox 项（队列指示器 / 重启拉回）。
//
// 启动后首次读到某会话时**懒恢复** durable pending（next_turn / insert）；易失项（工具回执 /
// 通知 / 控制 / 运行时事件）不落本表、不恢复。恢复后若会话空闲且仍有 pending，立即触发消费
// （否则重启前的用户消息会永远停在队列里）。
func (s *Server) onInboxList(_ context.Context, _ string, v *mq.Value) error {
	var req inboxListReq
	if err := json.Unmarshal(v.Payload, &req); err != nil {
		v.Result = map[string]any{"ok": false, "items": []any{}}
		return nil
	}
	if req.WorkDir != "" {
		s.rememberScope(req.InstanceID, req.Session, "", facade.Scope{WorkDir: req.WorkDir, DataDir: req.DataDir})
	}
	s.inboxEnsureDurableLoaded(req.InstanceID, req.Session)
	items, err := s.inboxList(req.InstanceID, req.Session, req.Status)
	if err != nil {
		logf("[chonkpilot-server] llm-inbox-list 失败（session=%s）: %v\n", req.Session, err)
		v.Result = map[string]any{"ok": false, "items": []any{}}
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		s.inboxRemember(req.InstanceID, it)
		m := map[string]any{
			"id": it.ID, "type": it.Type, "content": it.Content,
			"status": it.Status, "created_at": it.CreatedAt,
		}
		if it.TurnID != "" {
			m["turn_id"] = it.TurnID
		}
		if it.LLM != "" {
			m["llm"] = it.LLM
		}
		if it.ScenarioID != "" {
			m["scenario_id"] = it.ScenarioID
		}
		// 来源标识（NEXTRUN-1 §3.4）：`llm` = 模型 `next_run` 登记（前端可显示「自动接续」）。
		if it.Source != "" {
			m["source"] = it.Source
		}
		out = append(out, m)
	}
	v.Result = map[string]any{"ok": true, "items": out}
	// 恢复 / 打开会话后，空闲会话继续消费 durable pending（运行中的轮次由轮末消费接手；
	// 子会话 / 群聊由各自调度器驱动，consumeNextTurnPass 内部会按 kind 跳过）。
	if (req.Status == "" || req.Status == sessioninbox.StatusPending) &&
		s.inboxHasPending(req.InstanceID, req.Session) && !s.sessionBusy(req.InstanceID, req.Session) {
		go s.consumeNextTurn(req.InstanceID, req.Session)
	}
	return nil
}

// onInboxDiscard 撤回 / 删除一条 inbox 项（置 discarded，不入 messages）。
func (s *Server) onInboxDiscard(_ context.Context, _ string, v *mq.Value) error {
	var req inboxIDReq
	_ = json.Unmarshal(v.Payload, &req)
	if req.ID == "" {
		v.Result = map[string]any{"ok": false}
		return nil
	}
	// 删除只作用于 pending：已 consumed（消息已落库）/ 已 discarded 的项不再变更，
	// 避免「撤回已发送消息」造成镜像与历史不一致。
	if cur, ok := s.inboxLookup(req.ID); ok && !sessioninbox.CanDiscard(cur.Status) {
		v.Result = map[string]any{"ok": false}
		return nil
	}
	if err := s.inboxUpdate(req.InstanceID, req.ID, sessioninbox.StatusDiscarded, "", ""); err != nil {
		logf("[chonkpilot-server] llm-inbox-discard 失败（id=%s）: %v\n", req.ID, err)
		v.Result = map[string]any{"ok": false}
		return nil
	}
	s.inboxSetStatus(req.ID, sessioninbox.StatusDiscarded)
	s.inboxUnqueue(req.ID)
	item, _ := s.inboxLookup(req.ID)
	s.publishInboxChanged(req.InstanceID, item.SessionID, "discarded", []string{req.ID})
	v.Result = map[string]any{"ok": true}
	return nil
}

// onInboxPromote 登记「插话」意向（`next_turn → insert`，2026-11-01）：
//   - 支持 `id` 或 `ids[]`（多选插话）；
//   - 相位可插入 → 该会话**全部**意向项一次性批量插入；否则保持 pending 等相位；
//   - 无运行轮 → 起新一轮消费全部 pending（重启后「继续」）。
func (s *Server) onInboxPromote(_ context.Context, _ string, v *mq.Value) error {
	var req inboxIDReq
	_ = json.Unmarshal(v.Payload, &req)
	ids := req.IDs
	if req.ID != "" && !slices.Contains(ids, req.ID) {
		ids = append([]string{req.ID}, ids...)
	}
	if len(ids) == 0 {
		v.Result = map[string]any{"ok": false, "type": "next_turn"}
		return nil
	}
	okAll := true
	anyInsert := false
	sessionID := ""
	for _, id := range ids {
		item, ok := s.inboxLookup(id)
		if !ok || item.Status != sessioninbox.StatusPending {
			// 已消费 / 已撤回 → 不可再登记意向（消息已落库或已明确丢弃）。
			okAll = false
			continue
		}
		sessionID = item.SessionID
		// 用户显式插话 = 用户动作 → 重置 next_run 连续计数（NEXTRUN-1 §3.3.3）。
		s.resetNextRunCount(req.InstanceID, item.SessionID)
		if item.Type == string(sessioninbox.Insert) {
			anyInsert = true // 已是意向 → 幂等
			continue
		}
		if err := s.inboxUpdate(req.InstanceID, id, "", string(sessioninbox.Promote(sessioninbox.NextTurn)), ""); err != nil {
			logf("[chonkpilot-server] llm-inbox-promote 失败（id=%s）: %v\n", id, err)
			okAll = false
			continue
		}
		item.Type = string(sessioninbox.Insert)
		s.inboxRemember(req.InstanceID, item)
		anyInsert = true
	}
	if sessionID == "" {
		for _, id := range ids {
			if it, ok := s.inboxLookup(id); ok {
				sessionID = it.SessionID
				break
			}
		}
	}
	if sessionID == "" {
		v.Result = map[string]any{"ok": false, "type": "next_turn"}
		return nil
	}
	s.publishInboxChanged(req.InstanceID, sessionID, "promoted", ids)
	tc := s.turnBySessionForAdd(req.InstanceID, sessionID)
	if tc == nil {
		// 无运行轮（重启后用户点「继续」）：以该会话全部 pending 项起新一轮（仍不自动发送——
		// 由用户显式动作触发）。返回 ok 表示已受理。
		go s.consumeNextTurn(req.InstanceID, sessionID)
		v.Result = map[string]any{"ok": true, "type": string(sessioninbox.Insert)}
		return nil
	}
	// 相位满足 → 全部意向项批量投递（不满足则由下一次相位事件在可插入窗口投递）。
	s.flushInsertIntents(tc)
	typ := string(sessioninbox.NextTurn)
	if anyInsert {
		typ = string(sessioninbox.Insert)
	}
	v.Result = map[string]any{"ok": okAll, "type": typ}
	return nil
}

// onInboxRevert 取消插话意向（`insert → next_turn`，仍 pending；2026-11-01）：
// 仅当该项仍 pending 且为 insert 意向时生效（已消费 / 已删除 → 不可取消）。
func (s *Server) onInboxRevert(_ context.Context, _ string, v *mq.Value) error {
	var req inboxIDReq
	_ = json.Unmarshal(v.Payload, &req)
	if req.ID == "" {
		v.Result = map[string]any{"ok": false, "type": string(sessioninbox.NextTurn)}
		return nil
	}
	item, ok := s.inboxLookup(req.ID)
	if !ok || item.Status != sessioninbox.StatusPending || item.Type != string(sessioninbox.Insert) {
		v.Result = map[string]any{"ok": false, "type": string(sessioninbox.NextTurn)}
		return nil
	}
	if err := s.inboxUpdate(req.InstanceID, req.ID, "", string(sessioninbox.Degrade(sessioninbox.Insert)), ""); err != nil {
		logf("[chonkpilot-server] llm-inbox-revert 失败（id=%s）: %v\n", req.ID, err)
		v.Result = map[string]any{"ok": false, "type": string(sessioninbox.Insert)}
		return nil
	}
	item.Type = string(sessioninbox.NextTurn)
	s.inboxRemember(req.InstanceID, item)
	s.inboxUnqueue(req.ID)
	s.publishInboxChanged(req.InstanceID, item.SessionID, "reverted", []string{req.ID})
	v.Result = map[string]any{"ok": true, "type": string(sessioninbox.NextTurn)}
	return nil
}

// flushInsertIntents 把握手会话的全部 pending `insert` 意向一次性投递给运行轮（2026-11-01 批量插话）：
//   - 相位不可插入 / 无运行轮 → 不动（等下一次相位事件或轮末降级为 next_turn）；
//   - 已投递过的项（`inboxQueued`）跳过，避免同一相位内重复投递；
//   - 运行轮侧按 FIFO 连续消费 → 同一插入帧内逐条落 messages、一次 LLM 请求（见 agent Chat 消息 loop）。
//
// 触发点 = 相位事件（工具派发 / 回执清空 / inbox-add·promote），**无定时轮询**。
func (s *Server) flushInsertIntents(tc *turnCtx) {
	if tc == nil || !tc.insertable() {
		return
	}
	sessionID := tc.req.Session
	s.inboxMu.Lock()
	if s.inboxQueued == nil {
		s.inboxQueued = map[string]bool{}
	}
	bucket := s.inboxPending[s.runKey(tc.req.InstanceID, sessionID)]
	items := make([]facade.InboxItem, 0, len(bucket))
	for id, typ := range bucket {
		if typ != string(sessioninbox.Insert) || s.inboxQueued[id] {
			continue
		}
		if it, ok := s.inboxIndex[id]; ok {
			items = append(items, it)
		}
	}
	// 排序 = (created_at, id)：内存 remember 的项（onInboxAdd 直记 / 测试夹具）可能不带
	// CreatedAt；主键 = `I`+UTC秒+微秒+随机（字典序即时间序）→ tie-break 保证合并顺序
	// 确定（FIFO），不随 map 遍历随机。
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt < items[j].CreatedAt
		}
		return items[i].ID < items[j].ID
	})
	for _, it := range items {
		s.inboxQueued[it.ID] = true
	}
	s.inboxMu.Unlock()
	if len(items) == 0 {
		return
	}
	for _, it := range items {
		if !tc.pushInbox(it) {
			// 队列满 / 轮次刚关 → 撤回本次投递标记，等下一次相位事件重新投递。
			s.inboxUnqueue(it.ID)
			break
		}
	}
}

// inboxUnqueue 摘除「已投递待消费」标记（消费 / 撤回 / 取消意向时调用）。
func (s *Server) inboxUnqueue(id string) {
	if id == "" {
		return
	}
	s.inboxMu.Lock()
	delete(s.inboxQueued, id)
	s.inboxMu.Unlock()
}

// publishInboxChanged 广播 inbox 变更（桌面 / H5 两端实时刷新；61 `session-inbox-changed`）。
func (s *Server) publishInboxChanged(instanceID, session, action string, ids []string) {
	if session == "" {
		return
	}
	payload := map[string]any{
		"instance_id": instanceID, "session": session, "action": action, "ids": ids,
	}
	if sc := s.scopeForSession(instanceID, session); sc.WorkDir != "" {
		payload["work_dir"] = sc.WorkDir
		if sc.DataDir != "" {
			payload["data_dir"] = sc.DataDir
		}
	}
	s.publish("inbox-changed", payload)
}

// turnBySessionForAdd 定位该会话的运行轮（带 instance 归属）。
func (s *Server) turnBySessionForAdd(instanceID, sessionID string) *turnCtx {
	s.mu.Lock()
	tc := s.turnBySessionLocked(instanceID, sessionID)
	s.mu.Unlock()
	return tc
}

// consumeNextTurn 本轮结束后消费 `next_turn` 项：起新一轮 + 逐条落 messages + Kick。
//
// 仅主会话自动续轮（子会话 / 群聊由各自调度器驱动）。失败（会话仍忙 / 无项）→ 保持 pending，
// 等下一次轮次结束或用户「继续」。
//
// 单会话串行：同一会话同时只允许一个消费者（否则两个 goroutine 会各起一轮、重复携带同一批
// 输入 → 「两条 next_turn 合并为两次请求」）。消费期间新到的 pending 由 pass 收尾交接。
func (s *Server) consumeNextTurn(instanceID, sessionID string) {
	s.consumeNextTurnLoop(instanceID, sessionID, "")
}

// consumeQueuedSends 只消费 `source=queuedSendSource`（`session_send(queue=true)`）的排队项。
// 用于非正常终态（error / interrupted）：外部续推意图仍应执行，但不能顺带把用户排队项
// 在失败轮后提前启动（用户项沿用既有语义，等下一次正常收尾）。
func (s *Server) consumeQueuedSends(instanceID, sessionID string) {
	s.consumeNextTurnLoop(instanceID, sessionID, queuedSendSource)
}

// discardQueuedSends 丢弃针对某轮的外部续推排队项（用户显式取消 → 不再自动续跑）。
func (s *Server) discardQueuedSends(instanceID, sessionID, turnID string) {
	items, err := s.inboxList(instanceID, sessionID, sessioninbox.StatusPending)
	if err != nil {
		logf("[chonkpilot-server] discardQueuedSends(%s): %v\n", sessionID, err)
		return
	}
	for _, it := range items {
		if it.Source != queuedSendSource || it.TurnID != turnID {
			continue
		}
		if err := s.inboxUpdate(instanceID, it.ID, sessioninbox.StatusDiscarded, "", ""); err != nil {
			logf("[chonkpilot-server] discardQueuedSends 丢弃失败（id=%s）: %v\n", it.ID, err)
			continue
		}
		s.inboxSetStatus(it.ID, sessioninbox.StatusDiscarded)
	}
}

// consumeNextTurnLoop 串行消费指定来源（source="" = 全部 durable pending）。
func (s *Server) consumeNextTurnLoop(instanceID, sessionID, source string) {
	for pass := 0; pass < 4; pass++ {
		if !s.consumeNextTurnPass(instanceID, sessionID, source) {
			return
		}
	}
}

// consumeNextTurnPass 执行一次消费；返回 true = 消费期间又有**同来源**的新 pending 且会话已空闲，
// 需要再跑一轮。
func (s *Server) consumeNextTurnPass(instanceID, sessionID, source string) (again bool) {
	if sessionID == "" {
		return false
	}
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return false // 关停中：不再起新轮 / 写库
	}
	// 单会话单消费者：拿不到消费权 → 由当前消费者负责收尾（它会看到新入项）。
	s.inboxMu.Lock()
	if s.inboxConsuming == nil {
		s.inboxConsuming = map[string]bool{}
	}
	if s.inboxConsuming[sessionID] {
		s.inboxMu.Unlock()
		return false
	}
	s.inboxConsuming[sessionID] = true
	s.inboxMu.Unlock()
	progress := false
	defer func() {
		s.inboxMu.Lock()
		delete(s.inboxConsuming, sessionID)
		s.inboxMu.Unlock()
		again = progress && s.inboxHasPendingSource(instanceID, sessionID, source) && !s.sessionBusy(instanceID, sessionID)
	}()
	// 重启后内存索引为空：先做一次按会话懒恢复（只装载 durable pending），再判是否有待消费项。
	// 否则 `inboxHasPending` 会把「库里有用户消息」误判为「无 pending」而搁死。
	s.inboxEnsureDurableLoaded(instanceID, sessionID)
	// 无待消费项（内存索引）→ 不发起数据面请求（避免无谓打开 prjusr 库 / 关停期噪音）。
	if !s.inboxHasPending(instanceID, sessionID) {
		return false
	}
	if kind := s.sessionRow(instanceID, sessionID).Kind; kind != "" {
		return false
	}
	items, err := s.inboxList(instanceID, sessionID, sessioninbox.StatusPending)
	if err != nil {
		logf("[chonkpilot-server] consumeNextTurn: inbox 读取失败（session=%s）: %v\n", sessionID, err)
		return false
	}
	// 读回的行先入内存索引：后续撤回（discard）会同步内存状态，下面两次 pending 复核才能看见。
	for _, it := range items {
		s.inboxRemember(instanceID, it)
	}
	batch := make([]facade.InboxItem, 0, len(items))
	for _, it := range items {
		// 来源过滤（source=="" = 全部）：非正常终态后只消费外部续推排队项。
		if source != "" && it.Source != source {
			continue
		}
		// insert 项的目标轮已结束 → 降级为 next_turn（设计 §3.3「类型互转」）。
		if it.Type == string(sessioninbox.Insert) {
			_ = s.inboxUpdate(instanceID, it.ID, "", string(sessioninbox.Degrade(sessioninbox.Insert)), "")
			it.Type = string(sessioninbox.NextTurn)
			s.inboxRemember(instanceID, it)
		}
		if it.Type == string(sessioninbox.NextTurn) {
			batch = append(batch, it)
		}
	}
	if len(batch) == 0 {
		return false
	}
	// 撤回优先（Q6/删除语义）：起轮前再读一次 pending 快照 —— list 与本批写库之间可能发生 discard，
	// 非 pending 的行**绝不**再落 messages。
	pendingSet := map[string]bool{}
	if cur, err := s.inboxList(instanceID, sessionID, sessioninbox.StatusPending); err == nil {
		for _, it := range cur {
			pendingSet[it.ID] = true
		}
	} else {
		logf("[chonkpilot-server] consumeNextTurn: 复核 pending 失败（session=%s）: %v\n", sessionID, err)
		return false // 无法复核 → 保守不发（保持 pending，等下次）
	}
	// 失效判定（NEXTRUN-1 §4）：LLM 登记项的 `turn_id` 必须等于会话**最新 turn**，否则丢弃
	// （崩溃 / 被用户新轮抢占后不复活）。用户项不受此约束（沿用既有语义）。
	latestTurn := s.sessionStoreFor(instanceID, sessionID).LatestTurnID(sessionID)
	// 外部续推排队项（session_send(queue=true)）与 LLM next_run 同口径：只对登记时的目标轮
	// 生效；目标轮已被新轮取代 / 会话被用户抢占 → discarded，绝不把过期指令跑起来。
	valid := batch[:0]
	for _, it := range batch {
		if it.Source == queuedSendSource && it.TurnID != "" && latestTurn != "" && it.TurnID != latestTurn {
			if err := s.inboxUpdate(instanceID, it.ID, sessioninbox.StatusDiscarded, "", ""); err != nil {
				logf("[chonkpilot-server] queued send 过期丢弃失败（id=%s）: %v\n", it.ID, err)
			} else {
				s.inboxSetStatus(it.ID, sessioninbox.StatusDiscarded)
			}
			progress = true
			continue
		}
		valid = append(valid, it)
	}
	batch = valid
	if len(batch) == 0 {
		return false
	}
	req := StartReq{InstanceID: instanceID, Session: sessionID, Turn: newID()}
	s.applySessionScope(&req, instanceID, sessionID)
	if llm := batch[0].LLM; llm != "" {
		req.LLMModel = llm
	}
	if sc := batch[0].ScenarioID; sc != "" {
		req.ScenarioID = sc
	}
	if t := str(batch[0].Think); t != "" {
		req.Think = t
	}
	if e := str(batch[0].Effort); e != "" {
		req.Effort = e
	}
	res := s.acceptStart(req)
	if ok, _ := res["accepted"].(bool); !ok {
		return false // 会话忙 / 实例未注册 → 保持 pending
	}
	turnID, _ := res["turn"].(string)
	st := s.sessionStoreFor(instanceID, sessionID)
	for _, it := range batch {
		// 逐条最后复核：复核快照之后、本条写库之前仍可能被撤回（内存由 discard 同步更新）。
		if !pendingSet[it.ID] {
			continue
		}
		if cur, ok := s.inboxLookup(it.ID); ok && !sessioninbox.Consumable(cur.Status) {
			continue
		}
		// NEXTRUN-1：LLM 登记项失效（turn_id ≠ 最新 turn）→ discarded，不落消息、不起轮。
		kind := "text"
		if it.Source == "llm" {
			if latestTurn != "" && it.TurnID != latestTurn {
				_ = s.inboxUpdate(instanceID, it.ID, sessioninbox.StatusDiscarded, "", "")
				s.inboxSetStatus(it.ID, sessioninbox.StatusDiscarded)
				progress = true
				continue
			}
			kind = "next_run" // 来源可识别：落库消息 kind=next_run（仍是新 turn 边界的 user 消息）
		}
		// 逐条落 messages（前端展示不合并）；同一轮内合并为一次 LLM 请求（Kick 触发一次）。
		if _, err := st.AppendFullKeyed(turnID, ChatMsg{Role: "user", Kind: kind, Content: it.Content}, ""); err != nil {
			logf("[chonkpilot-server] consumeNextTurn: 落库失败（id=%s）: %v\n", it.ID, err)
			continue
		}
		// 先落 message、再置 consumed（Q6）；置位失败仅告警，下次 pending 复核会再看到该行
		// （at-least-once：宁可重发一次，也不静默丢用户输入）。
		if err := s.inboxUpdate(instanceID, it.ID, sessioninbox.StatusConsumed, "", ""); err != nil {
			logf("[chonkpilot-server] consumeNextTurn: 置 consumed 失败（id=%s）: %v\n", it.ID, err)
			continue
		}
		s.inboxSetStatus(it.ID, sessioninbox.StatusConsumed)
		// 消费即落 messages → 广播 inbox 变更，两端刷新（2026-11-01；逐条 = 与运行轮内插入
		// 消费的广播同形）。缺此广播时前端镜像只在 `turn-start`
		// 刷新，且那里读到的可能仍是 pending → 已消费项残留成幽灵待发项。
		s.publishInboxChanged(instanceID, sessionID, "consumed", []string{it.ID})
		progress = true
	}
	s.mu.Lock()
	sess := s.lookupTurnLocked(instanceID, turnID)
	s.mu.Unlock()
	if sess != nil {
		sess.Kick() // 以库内既有上下文跑一次 LLM 循环（无新输入、不重复落库）
	}
	return false
}
