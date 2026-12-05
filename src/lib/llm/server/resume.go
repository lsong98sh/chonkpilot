// resume.go —— 异常中断恢复（2026-12-01，用户设计口径：resume ≠ continue）。
//
// 语义边界：
//   - 用户主动取消（`finish_reason=cancelled`）→ **不可恢复**（只有纯推理中断用「继续」）；
//   - 断网 / 强制退出等**非主动停止**（启动清理或引擎 abort 落 `interrupted`）→ 主会话聊天窗口
//     出现「恢复」入口；点击后按**单会话**恢复（多会话各自点，不批量）。
//
// 恢复 = 同一 turn 的续跑（不是新轮、不是「继续」）：
//  1. 定向修复：崩溃遗留的 running 轮次/遗留 tool_pair 就地收敛为 interrupted（只修该轮）；
//  2. 预演：只读工具（gateway `_meta.read_only`）按原参数**自动重跑**并回填结果；
//     非只读工具**不重跑**，结果改写为「已中断，结果未知，请按需重试」；
//  3. 复用原 turn（置 running）并注入 `Kind=resume` 用户消息驱动 LLM 续跑。
//
// 预演在后台 goroutine 执行（绝不阻塞总线同步派发线程）；进度经 `session-resume-progress`
// 事件推送（started / tools / llm / error）；预演阶段可被 llm-cancel 取消。
package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/chonkpilot/chonkpilot-data/persist"
	mcpgateway "github.com/lsong98sh/chonkpilot-agent/gateway"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// finishReasonUserCancel 是**用户主动取消**落库的 finish_reason（status 仍 interrupted，UI 语义不变）：
// 恢复判定据此排除「用户意图停止」（取消不可恢复）。
const finishReasonUserCancel = "cancelled"

const (
	// resumeReadToolTimeout 是只读工具自动重跑的单次上限：远超普通读操作，且不会无限挂住预演
	//（超时 → 该工具标记 interrupted + 请重试）。
	resumeReadToolTimeout = 60 * time.Second
	// resumeToolConcurrency 是只读工具重跑的并发上限（读操作彼此独立；有界并发避免打爆 gateway）。
	resumeToolConcurrency = 4
	// resumeNonReadOnlyText 是非只读工具**不重跑**时写给 LLM 的结果文案（用户口径：interrupted,
	// please retry）：明确「结果未知 + 需按需重试 + 不可逆操作先确认状态」。
	resumeNonReadOnlyText = "（工具执行已中断，结果未知；interrupted, please retry —— 请按需重试该工具调用，不可逆操作请先确认当前状态）"
)

// resumeGuard 是恢复预演的可取消标记（预演阶段尚无 turnCtx；取消同时置 aborted 供过渡期
// （Reopen → turnCtx 登记之间）二次确认，杜绝「取消已应答但轮次仍起跑」）。
type resumeGuard struct {
	instanceID string
	sessionID  string
	cancel     context.CancelFunc
	aborted    atomic.Bool
}

// resumeReq 是 llm-resume / llm-resume-status 的载荷。
type resumeReq struct {
	InstanceID string
	Session    string
	Turn       string
	DialogID   string
	WorkDir    string
	DataDir    string
}

func parseResumeReq(raw map[string]any) resumeReq {
	return resumeReq{
		InstanceID: str(raw["instance_id"]),
		Session:    str(raw["session"]),
		Turn:       str(raw["turn"]),
		DialogID:   str(raw["dialog_id"]),
		WorkDir:    str(raw["work_dir"]),
		DataDir:    str(raw["data_dir"]),
	}
}

func (r resumeReq) scope() facade.Scope {
	if r.WorkDir == "" {
		return facade.Scope{}
	}
	return facade.Scope{WorkDir: r.WorkDir, DataDir: r.DataDir}
}

// resumeAssessment 是可恢复性判定结果（服务端权威）。
type resumeAssessment struct {
	OK        bool
	Resumable bool
	Running   bool
	Turn      string
	Reason    string
	ToolCount int
	Repaired  bool
	// 以下仅供恢复执行复用（不进入消息面应答）。
	DialogID string
	Scope    facade.Scope
	Pairs    []resumePair
}

// onLLMResumeStatus 恢复可用性查询（前端打开会话 / 历史加载后询问）：
// 只读判定 + 崩溃遗留 running 的**定向修复**；不建轮、不改变正在运行的会话。
func (s *Server) onLLMResumeStatus(_ context.Context, _ string, v *mq.Value) error {
	var raw map[string]any
	_ = json.Unmarshal(v.Payload, &raw)
	req := parseResumeReq(raw)
	as := s.assessResume(req)
	v.Result = map[string]any{
		"ok": true, "resumable": as.Resumable, "running": as.Running,
		"turn": as.Turn, "reason": as.Reason, "tool_count": as.ToolCount, "repaired": as.Repaired,
	}
	return nil
}

// onLLMResume 恢复受理：快速校验 + 占位（busy + 预演取消句柄）后**异步**执行预演与续跑。
func (s *Server) onLLMResume(_ context.Context, _ string, v *mq.Value) error {
	if s.isStopped() {
		v.Result = map[string]any{"accepted": false, "error": "server stopped"}
		return nil
	}
	var raw map[string]any
	_ = json.Unmarshal(v.Payload, &raw)
	req := parseResumeReq(raw)
	if req.InstanceID == "" || req.Session == "" {
		v.Result = map[string]any{"accepted": false, "error": "instance_id and session required"}
		return nil
	}
	as := s.assessResume(req)
	if !as.Resumable {
		v.Result = map[string]any{"accepted": false, "turn": as.Turn, "error": "not resumable: " + as.Reason}
		return nil
	}
	// 运行态归属（SCOPE-1）：该会话已被另一个窗口持有 → 拒绝（与 llm-start 同口径）。
	if owner, ok := s.claimSessionOwner(req.InstanceID, req.Session); !ok {
		v.Result = map[string]any{"accepted": false, "error": ownerConflictText + owner}
		return nil
	}
	ctx, cancel := context.WithCancel(withInstance(context.Background(), req.InstanceID))
	key := s.runKey(req.InstanceID, req.Session)
	s.mu.Lock()
	if s.stopped { // 关停闸门（Add 必须与 Wait 互斥于同一把锁，见 Stop 注释）
		s.mu.Unlock()
		cancel()
		v.Result = map[string]any{"accepted": false, "error": "server stopped"}
		return nil
	}
	if turn, exists := s.busy[key]; exists {
		s.mu.Unlock()
		cancel()
		v.Result = map[string]any{"accepted": false, "turn": turn, "error": "session busy: " + turn}
		return nil
	}
	s.busy[key] = as.Turn
	s.resumeCancels[key] = &resumeGuard{instanceID: req.InstanceID, sessionID: req.Session, cancel: cancel}
	s.turnWG.Add(1) // 预演 goroutine 计入 turnWG（Stop 取消后等待其收尾；Add 在 s.mu 内）
	s.mu.Unlock()

	if req.WorkDir != "" {
		s.rememberScope(req.InstanceID, req.Session, as.Turn, as.Scope)
	}
	go func() {
		defer s.turnWG.Done()
		s.runResume(ctx, req, as)
	}()
	v.Result = map[string]any{"accepted": true, "turn": as.Turn}
	return nil
}

// assessResume 是恢复判定的唯一实现（状态查询与恢复受理共用；避免两处真相）：
//   - 主会话（无 parent、kind 空）、无运行轮次；
//   - 末轮 status=interrupted（崩溃遗留 running 先定向修复）且 finish_reason != cancelled；
//   - 该轮存在 ≥1 个非终态工具对（纯推理中断 →「继续」，不给恢复）。
func (s *Server) assessResume(req resumeReq) resumeAssessment {
	out := resumeAssessment{OK: true}
	if req.InstanceID == "" || req.Session == "" {
		out.Reason = "bad_request"
		return out
	}
	scope := req.scope()
	if scope.Empty() {
		scope = s.scopeForSession(req.InstanceID, req.Session)
	}
	out.Scope = scope
	// 运行中（含预演占位）→ 不提供恢复（已在跑）。
	key := s.runKey(req.InstanceID, req.Session)
	s.mu.Lock()
	busyTurn, busy := s.busy[key]
	_, preflight := s.resumeCancels[key]
	s.mu.Unlock()
	if busy || preflight {
		out.Running = true
		out.Turn = busyTurn
		out.Reason = "running"
		return out
	}
	// 主会话守卫（恢复只针对主会话；子会话/群聊由各自调度器驱动）。
	row := s.sessionRow(req.InstanceID, req.Session)
	if row.ParentID != "" || row.Kind != "" {
		out.Reason = "not_main_session"
		return out
	}
	dialogID := req.DialogID
	if dialogID == "" {
		dialogID = s.ensureDialogIndex(req.InstanceID, req.Session, scope)
	}
	if dialogID == "" {
		out.Reason = "no_dialog"
		return out
	}
	out.DialogID = dialogID
	st := s.newSessionStore(req.InstanceID, scope)
	// 备忘：一树一库下后续 history/load-messages/append 需按 session/turn 自动补 dialog_id。
	st.idx.setDialog(req.Session, dialogID)
	last, ok := st.LatestTurn(req.Session)
	if ok {
		st.idx.setTurnSession(last.ID, req.Session)
	}
	if !ok {
		out.Reason = "no_turn"
		return out
	}
	// 崩溃遗留 running：定向修复该轮（只修本轮，绝不整库清理——可能有别的会话在跑）。
	if last.Status == "running" {
		if err := st.RepairStaleTurn(req.Session, last.ID); err != nil {
			logf("[chonkpilot-server] resume: 修复遗留轮次失败 session=%s turn=%s: %v\n", req.Session, last.ID, err)
			out.Reason = "repair_failed"
			return out
		}
		out.Repaired = true
		last.Status = "interrupted"
		if last.FinishReason == nil || *last.FinishReason == "" || *last.FinishReason == "running" {
			r := "interrupted"
			last.FinishReason = &r
		}
	}
	out.Turn = last.ID
	if last.Status != "interrupted" {
		out.Reason = "not_interrupted"
		return out
	}
	if last.FinishReason != nil && *last.FinishReason == finishReasonUserCancel {
		out.Reason = "user_cancelled"
		return out
	}
	pairs := planResumePairs(st.LoadMsgRows(last.ID), func(name string) bool {
		return toolMetaFromMap(s.gc.ToolMeta(name)).ReadOnly
	})
	out.Pairs = pairs
	out.ToolCount = len(pairs)
	if len(pairs) == 0 {
		out.Reason = "reasoning_only"
		return out
	}
	out.Resumable = true
	return out
}

// resumePair 是预演计划中的一项（一个被中断的工具调用）。
type resumePair struct {
	ToolCallID string
	Tool       string
	Args       map[string]any
	ReadOnly   bool
	// Node 是任务树中的同名 interrupted 节点（存在则恢复后回填终态，保持任务面板一致）。
	Node *TaskNode
}

// resumePendingStatus 判断工具行是否「非终态」——恢复预演只处理这些：
// interrupted（启动清理/引擎中断）/ pending / running / provisional（崩溃时在飞）。
// 空状态 = 旧数据（无状态列，按已完成处理）；cancelled/failed/completed 不动。
func resumePendingStatus(status string) bool {
	switch status {
	case "interrupted", "pending", "running", "provisional":
		return true
	}
	return false
}

// planResumePairs 从该轮消息行计算预演计划（纯函数；readOnlyOf 由调用方注入工具能力解析）：
// 工具名/参数取 assistant.tool_calls（按 tool_call_id 配对），状态取 role=tool 行的
// tool_call_status。缺 call 信息 → 名字为空 → **按非只读处理**（fail-closed，不重跑）。
func planResumePairs(rows []data.ChatMsg, readOnlyOf func(string) bool) []resumePair {
	type callInfo struct {
		name string
		args map[string]any
	}
	calls := make(map[string]callInfo)
	for _, m := range rows {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if c.ID == "" {
				continue
			}
			var args map[string]any
			if strings.TrimSpace(c.Function.Arguments) != "" {
				_ = json.Unmarshal([]byte(c.Function.Arguments), &args)
			}
			calls[c.ID] = callInfo{name: c.Function.Name, args: args}
		}
	}
	out := make([]resumePair, 0, 4)
	seen := make(map[string]bool, 4)
	for _, m := range rows {
		if m.Role != "tool" || m.ToolCallID == "" || seen[m.ToolCallID] {
			continue
		}
		if !resumePendingStatus(m.ToolCallStatus) {
			continue
		}
		seen[m.ToolCallID] = true
		ci := calls[m.ToolCallID]
		p := resumePair{ToolCallID: m.ToolCallID, Tool: ci.name, Args: ci.args}
		p.ReadOnly = ci.name != "" && readOnlyOf(ci.name)
		out = append(out, p)
	}
	return out
}

// runResume 执行恢复预演 + 复用原 turn 续跑（后台 goroutine；不阻塞总线派发线程）。
func (s *Server) runResume(ctx context.Context, req resumeReq, as resumeAssessment) {
	key := s.runKey(req.InstanceID, req.Session)
	guard := s.resumeGuardOf(key)
	if guard == nil {
		return // Stop / exitInstance 已在 goroutine 起跑前摘除句柄：不再写库
	}
	store := s.newSessionStore(req.InstanceID, as.Scope)
	if as.DialogID != "" {
		store.idx.setDialog(req.Session, as.DialogID)
		store.idx.setTurnSession(as.Turn, req.Session)
	}
	turn := as.Turn
	// 预演取消句柄的移除点 = turnCtx 已登记（之后由 llm-cancel 的常规路径负责）。
	cancelEntryCleared := false
	defer func() {
		s.mu.Lock()
		if g := s.resumeCancels[key]; g != nil {
			delete(s.resumeCancels, key)
			g.cancel()
		}
		// 未进入 turnCtx（预演失败 / 被取消）→ 释放占位 busy + 运行态归属
		//（turnCtx 路径由 loop 收尾的 releaseOwnerIfIdle 负责）。
		freed := false
		if !cancelEntryCleared && s.busy[key] == turn {
			delete(s.busy, key)
			freed = true
		}
		s.mu.Unlock()
		if freed {
			s.releaseOwnerIfIdle(req.InstanceID, req.Session)
		}
	}()

	total := len(as.Pairs)
	s.publishResumeProgress(req, turn, "started", 0, total, "")
	if len(as.Pairs) > 0 {
		s.attachResumeNodes(req, as, as.Pairs)
		done, ok := s.applyResumePairs(ctx, req, as, store, as.Pairs)
		if !ok {
			// 预演被取消（用户停止）：落「用户取消」终态，不建轮。
			_ = store.CompleteTurnTokens(turn, "interrupted", finishReasonUserCancel, nil, nil)
			s.publishResumeProgress(req, turn, "error", done, total, "cancelled")
			s.publishResumeComplete(req, turn, "interrupted", finishReasonUserCancel, "")
			return
		}
	}
	if ctx.Err() != nil || guard.aborted.Load() {
		_ = store.CompleteTurnTokens(turn, "interrupted", finishReasonUserCancel, nil, nil)
		s.publishResumeProgress(req, turn, "error", total, total, "cancelled")
		s.publishResumeComplete(req, turn, "interrupted", finishReasonUserCancel, "")
		return
	}
	// 复用原 turn：置 running + 清 finish_reason，然后按恢复轮重建 turnCtx 并注入 Kind=resume。
	if err := store.ReopenTurn(turn); err != nil {
		logf("[chonkpilot-server] resume: ReopenTurn 失败 session=%s turn=%s: %v\n", req.Session, turn, err)
		s.publishResumeProgress(req, turn, "error", total, total, err.Error())
		s.publishResumeComplete(req, turn, "interrupted", "interrupted", err.Error())
		return
	}
	s.publishResumeProgress(req, turn, "llm", total, total, "")
	tc := s.recoverTurnCtx(req.InstanceID, req.Session, turn, as.Scope)
	if tc == nil {
		s.publishResumeProgress(req, turn, "error", total, total, "launch failed")
		s.publishResumeComplete(req, turn, "interrupted", "interrupted", "launch failed")
		return
	}
	// 过渡期竞态：取消可能恰好落在 Reopen 与 turnCtx 登记之间（llm-cancel 当时未命中 tc）。
	// 此时按用户取消收口（status interrupted + finish_reason cancelled），不让轮次起跑。
	if guard.aborted.Load() {
		s.complete(tc, "interrupted", finishReasonUserCancel, "")
		tc.Close()
		s.publishResumeProgress(req, turn, "error", total, total, "cancelled")
		return
	}
	// 从此刻起取消由 llm-cancel 的常规 turn 路径处理。
	cancelEntryCleared = true
	s.mu.Lock()
	delete(s.resumeCancels, key) // 之后由 llm-cancel 的常规 turn 路径取消 tc
	s.mu.Unlock()
	tc.FeedResume(assembleResumeText)
}

// applyResumePairs 逐项执行预演（只读重跑 / 非只读改写），返回已完成项数与「是否未被取消」。
// 只读并发有界（resumeToolConcurrency）；每完成一项推送进度。
func (s *Server) applyResumePairs(ctx context.Context, req resumeReq, as resumeAssessment,
	store *sessionStore, pairs []resumePair) (int, bool) {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		done    int
		sem     = make(chan struct{}, resumeToolConcurrency)
		results = make([]resumePairResult, len(pairs))
	)
	for i, p := range pairs {
		i, p := i, p
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			results[i] = s.applyResumePair(ctx, req, as, store, p)
			mu.Lock()
			done++
			n := done
			mu.Unlock()
			s.publishResumeProgress(req, as.Turn, "tools", n, len(pairs), "")
		}()
	}
	wg.Wait()
	// 回填任务节点终态（串行：tasks.* 广播/层写入不做并发）。
	for _, r := range results {
		if r.NodeTaskID == "" {
			continue
		}
		state, summary := TaskStateDone, r.Text
		if r.Failed {
			state, summary = TaskStateError, r.Text
		}
		s.tasks.done(r.NodeTaskID, state, summary, "")
	}
	if ctx.Err() != nil {
		return done, false
	}
	return done, true
}

// resumePairResult 是单项预演结果（任务节点回填用）。
type resumePairResult struct {
	NodeTaskID string
	Text       string
	Failed     bool
}

// applyResumePair 处理单个被中断工具：
//   - 只读 → gateway 按原参数重跑（同步完成才回填；异步/失败 → 保持 interrupted + 请重试）；
//   - 非只读 → 不重跑，结果改写为 resumeNonReadOnlyText（interrupted）。
func (s *Server) applyResumePair(ctx context.Context, req resumeReq, as resumeAssessment,
	store *sessionStore, p resumePair) resumePairResult {
	res := resumePairResult{}
	if ctx.Err() != nil {
		return res // 预演已取消：不写结果、不回填任务节点
	}
	if p.Node != nil {
		res.NodeTaskID = p.Node.TaskID
	}
	if p.ReadOnly && p.Tool != "" {
		callCtx, cancel := context.WithTimeout(ctx, resumeReadToolTimeout)
		gwCtx := mcpgateway.Context{
			WorkDir: as.Scope.WorkDir, DataDir: as.Scope.DataDir,
			Session: req.Session, Turn: as.Turn, InstanceID: req.InstanceID,
			ToolCallID: p.ToolCallID, TopSession: req.Session,
		}
		raw, taskID, err := s.gc.Call(callCtx, p.Tool, cloneToolArgs(p.Args), gwCtx)
		cancel()
		if ctx.Err() != nil {
			res.NodeTaskID = ""
			return res // 用户取消：不落任何结果（预演收尾统一落 interrupted+cancelled）
		}
		if err == nil && taskID == "" {
			text := resultTextFromMap(raw)
			failed, _ := raw["isError"].(bool)
			status := "completed"
			if failed {
				status = "failed"
			}
			if resultStatus(raw) == "cancelled" {
				// 超时裁决取消：结果照常回填，状态按 cancelled（不再当作已完成）。
				status = "cancelled"
			}
			s.persistResumeToolResult(req, store, as.Turn, p, text, status)
			res.Text, res.Failed = text, status != "completed"
			return res
		}
		// 异步 / 失败：不等待后台（恢复是同步预演），交给 LLM 按需重试。
		logf("[chonkpilot-server] resume: 只读工具重跑未同步完成 turn=%s tool=%s id=%s err=%v task=%q\n",
			as.Turn, p.Tool, p.ToolCallID, err, taskID)
	}
	s.persistResumeToolResult(req, store, as.Turn, p, resumeNonReadOnlyText, "interrupted")
	res.Text, res.Failed = resumeNonReadOnlyText, true
	return res
}

// persistResumeToolResult 回填该工具行的结果（复用 (turn_id, tool_call_id) 行；不新增行）。
func (s *Server) persistResumeToolResult(req resumeReq, store *sessionStore, turn string,
	p resumePair, text, status string) {
	content := persist.ToolContent{
		Call:   &persist.ToolCallContent{ToolCallID: p.ToolCallID, Name: p.Tool, Arguments: p.Args},
		Result: &persist.ToolResultContent{Content: text, Status: status},
	}
	b, _ := json.Marshal(content)
	msg := map[string]any{
		"role": "tool", "content": string(b),
		"tool_call_id": p.ToolCallID, "tool_call_status": status,
	}
	if meta := s.gc.ToolMeta(p.Tool); len(meta) > 0 {
		msg["_meta"] = meta
	}
	if _, err := store.AppendMsgMap(turn, msg, ""); err != nil {
		logf("[chonkpilot-server] resume: 工具结果落库失败 turn=%s tool_call_id=%s: %v\n",
			turn, p.ToolCallID, err)
	}
}

// attachResumeNodes 一次性取该会话的 interrupted 任务节点（按 tool_call_id 配对），
// 并登记回内存任务视图（预演完成后回填终态，任务面板与消息一致）。
func (s *Server) attachResumeNodes(req resumeReq, as resumeAssessment, pairs []resumePair) {
	payload := map[string]any{"top_session": req.Session}
	if as.Scope.WorkDir != "" {
		payload["work_dir"] = as.Scope.WorkDir
	}
	if as.Scope.DataDir != "" {
		payload["data_dir"] = as.Scope.DataDir
	}
	if as.DialogID != "" {
		payload["dialog_id"] = as.DialogID
	}
	res, err := dataRequest(s.bus, msgkeys.TopicDataTasktreeList, map[string]any{
		"instance_id": req.InstanceID, "data": payload,
	})
	if err != nil {
		return // 任务节点回填是增强项：失败不阻断恢复
	}
	raw, _ := res["nodes"].([]any)
	byCall := make(map[string]*TaskNode, len(raw))
	for _, it := range raw {
		m, _ := it.(map[string]any)
		if m == nil || str(m["session_id"]) != req.Session || str(m["status"]) != TaskStateInterrupted {
			continue
		}
		id := str(m["tool_call_id"])
		if id == "" {
			continue
		}
		if n := nodeFromDBRec(m, req.InstanceID); n != nil {
			byCall[id] = n
		}
	}
	for i := range pairs {
		n := byCall[pairs[i].ToolCallID]
		if n == nil || n.Tool == "" {
			continue
		}
		// 只读工具会真正重跑 → 复用原节点置 running（完成时落 done，任务面板与消息一致）。
		// 非只读工具**不重跑**、不改节点（保持 interrupted，由 LLM 按需重试时另起节点）。
		if !pairs[i].ReadOnly {
			continue
		}
		pairs[i].Node = n
		s.tasks.restoreStale(n)
		s.tasks.retryReset(n.TaskID)
	}
}

// liveTurnIDs 返回该实例**本进程正在运行**的轮次（启动清理的排除集）。
func (s *Server) liveTurnIDs(instanceID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.turns))
	for _, tc := range s.turns {
		if tc != nil && tc.req.InstanceID == instanceID && tc.req.Turn != "" {
			out = append(out, tc.req.Turn)
		}
	}
	return out
}

// resumeGuardOf 取该会话的恢复预演取消句柄（无 → nil）。
func (s *Server) resumeGuardOf(key string) *resumeGuard {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumeCancels[key]
}

// publishResumeProgress 推送恢复进度（session-resume-progress；前端横幅显示 processed/total）。
func (s *Server) publishResumeProgress(req resumeReq, turn, phase string, processed, total int, errText string) {
	payload := map[string]any{
		"instance_id": req.InstanceID, "session": req.Session, "turn": turn,
		"resume_phase": phase, "processed": processed, "total": total,
	}
	if errText != "" {
		payload["error"] = errText
	}
	s.publish(msgkeys.TopicSessionResumeProgress, payload)
}

// publishResumeComplete 发 llm-complete 终态（预演失败/取消时没有 turnCtx，必须显式收口：
// 前端据此清 busy）。字段与 finish() 的最小公共集一致。
func (s *Server) publishResumeComplete(req resumeReq, turn, status, finishReason, message string) {
	ev := map[string]any{
		"instance_id": req.InstanceID, "session": req.Session, "turn": turn,
		"status": status, "finish_reason": finishReason, "parents": []string{},
	}
	if message != "" {
		ev["message"] = message
	}
	s.publish("llm-complete", ev)
}
