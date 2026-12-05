// resume_test.go —— 恢复（resume ≠ continue，2026-12-01）口径测试：
//   - 计划：只读/非只读分类、状态过滤（纯函数）；
//   - 判定：异常中断可恢复；用户取消不可恢复；崩溃遗留 running 定向修复；
//   - 预演：只读工具自动重跑并回填结果；非只读改写成「interrupted, please retry」。
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/persist"
)

// resumeRows 用 wire 形态构造消息行（tool_calls 嵌套 function{name,arguments}）。
func resumeRows(t *testing.T, raw []map[string]any) []data.ChatMsg {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []data.ChatMsg
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestPlanResumePairs 纯函数：只处理非终态工具行；只读按工具能力解析；缺 call 信息 → 非只读。
func TestPlanResumePairs(t *testing.T) {
	rows := resumeRows(t, []map[string]any{
		{"role": "user", "content": "开始"},
		{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c-read", "type": "function", "function": map[string]any{"name": "core_file_read", "arguments": `{"path":"a.txt"}`}},
			map[string]any{"id": "c-write", "type": "function", "function": map[string]any{"name": "core_file_write", "arguments": `{"path":"b.txt","content":"x"}`}},
			map[string]any{"id": "c-done", "type": "function", "function": map[string]any{"name": "core_file_read", "arguments": `{"path":"c.txt"}`}},
		}},
		{"role": "tool", "tool_call_id": "c-read", "tool_call_status": "interrupted", "content": "（工具已中断）"},
		{"role": "tool", "tool_call_id": "c-write", "tool_call_status": "running", "content": "（工具执行中）"},
		{"role": "tool", "tool_call_id": "c-done", "tool_call_status": "completed", "content": "ok"},
		{"role": "tool", "tool_call_id": "c-ghost", "tool_call_status": "interrupted", "content": "（工具已中断）"},
	})
	pairs := planResumePairs(rows, func(name string) bool { return name == "core_file_read" })
	if len(pairs) != 3 {
		t.Fatalf("计划项=%d want 3（interrupted/running/缺 call 的 interrupted；completed 不处理）：%+v", len(pairs), pairs)
	}
	byID := map[string]resumePair{}
	for _, p := range pairs {
		byID[p.ToolCallID] = p
	}
	if p := byID["c-read"]; !p.ReadOnly || p.Tool != "core_file_read" || p.Args["path"] != "a.txt" {
		t.Fatalf("只读工具分类/参数错：%+v", p)
	}
	if p := byID["c-write"]; p.ReadOnly || p.Tool != "core_file_write" {
		t.Fatalf("非只读工具不得按只读重跑：%+v", p)
	}
	if p, ok := byID["c-ghost"]; !ok || p.ReadOnly {
		t.Fatalf("缺 call 信息的工具行必须 fail-closed（非只读）：%+v ok=%v", p, ok)
	}
}

// appendResumeToolRow 落一条 role=tool 行（status 显式；running 时不写 result 段）。
func appendResumeToolRow(t *testing.T, st *sessionStore, turn, id, name string, args map[string]any, status string) {
	t.Helper()
	content := persist.ToolContent{Call: &persist.ToolCallContent{ToolCallID: id, Name: name, Arguments: args}}
	if status != "running" {
		content.Result = &persist.ToolResultContent{Content: "", Status: status}
	}
	b, _ := json.Marshal(content)
	if _, err := st.AppendMsgMap(turn, map[string]any{
		"role": "tool", "content": string(b), "tool_call_id": id, "tool_call_status": status,
	}, ""); err != nil {
		t.Fatal(err)
	}
}

// seedResumeInterrupted 落一轮「异常中断」现场：user + assistant(2 个 tool_call) + 两条 interrupted tool 行。
func seedResumeInterrupted(t *testing.T, st *sessionStore, session, turn string) {
	t.Helper()
	if err := st.EnsureSession(session); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureTurn(turn, session); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendFullKeyed(turn, ChatMsg{Role: "user", Kind: "text", Content: "执行任务"}, ""); err != nil {
		t.Fatal(err)
	}
	read := ToolCall{ID: "c-read", Name: "core_file_read", Arguments: `{"path":"a.txt"}`}
	write := ToolCall{ID: "c-write", Name: "core_file_write", Arguments: `{"path":"b.txt","content":"x"}`}
	if _, err := st.AppendFullKeyed(turn, ChatMsg{Role: "assistant", ToolCalls: []ToolCall{read, write}}, ""); err != nil {
		t.Fatal(err)
	}
	appendResumeToolRow(t, st, turn, "c-read", "core_file_read", map[string]any{"path": "a.txt"}, "interrupted")
	appendResumeToolRow(t, st, turn, "c-write", "core_file_write", map[string]any{"path": "b.txt", "content": "x"}, "interrupted")
}

// TestResumeAssessment：异常中断可恢复（含只读分类）；用户取消不可恢复；纯推理中断不可恢复。
func TestResumeAssessment(t *testing.T) {
	s := newTestServer(t, mockLLMServer())
	registerTestInstance(t, s)
	// 只读能力声明（fakeGateway tools/list 为空 → 测试直接注入缓存）。
	s.gc.mu.Lock()
	s.gc.tools = []ToolDef{{Name: "core_file_read", Meta: map[string]any{"read_only": true}}}
	s.gc.mu.Unlock()

	st := newSessionStore(s.bus, "ins-test")
	seedResumeInterrupted(t, st, "s-res", "t-res")

	as := s.assessResume(resumeReq{InstanceID: "ins-test", Session: "s-res"})
	if !as.Resumable || as.Reason != "" {
		t.Fatalf("异常中断应可恢复：%+v", as)
	}
	if as.Turn != "t-res" || as.ToolCount != 2 || as.DialogID == "" {
		t.Fatalf("判定结果错：%+v", as)
	}
	readOnly := map[string]bool{}
	for _, p := range as.Pairs {
		readOnly[p.ToolCallID] = p.ReadOnly
	}
	if !readOnly["c-read"] || readOnly["c-write"] {
		t.Fatalf("只读分类错：%+v", readOnly)
	}

	// 用户主动取消（finish_reason=cancelled）→ 不可恢复。
	if err := st.CompleteTurnTokens("t-res", "interrupted", finishReasonUserCancel, nil, nil); err != nil {
		t.Fatal(err)
	}
	as = s.assessResume(resumeReq{InstanceID: "ins-test", Session: "s-res"})
	if as.Resumable || as.Reason != "user_cancelled" {
		t.Fatalf("用户取消不得提供恢复：%+v", as)
	}

	// 纯推理中断（无被中断工具）→ 走「继续」，不提供恢复。
	if err := st.EnsureTurn("t-reasoning", "s-res"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendFullKeyed("t-reasoning", ChatMsg{Role: "user", Kind: "text", Content: "只想一想"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteTurnTokens("t-reasoning", "interrupted", "interrupted", nil, nil); err != nil {
		t.Fatal(err)
	}
	as = s.assessResume(resumeReq{InstanceID: "ins-test", Session: "s-res"})
	if as.Resumable || as.Reason != "reasoning_only" {
		t.Fatalf("纯推理中断应返回 reasoning_only（用继续）：%+v", as)
	}
}

// TestResumeStaleRunningRepaired：崩溃遗留 running（轮次 + 工具行）→ 定向修复后判为可恢复。
func TestResumeStaleRunningRepaired(t *testing.T) {
	s := newTestServer(t, mockLLMServer())
	registerTestInstance(t, s)
	s.gc.mu.Lock()
	s.gc.tools = []ToolDef{{Name: "core_file_read", Meta: map[string]any{"read_only": true}}}
	s.gc.mu.Unlock()

	st := newSessionStore(s.bus, "ins-test")
	if err := st.EnsureSession("s-stale"); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureTurn("t-stale", "s-stale"); err != nil { // EnsureTurn 默认 status=running
		t.Fatal(err)
	}
	if _, err := st.AppendFullKeyed("t-stale", ChatMsg{Role: "user", Kind: "text", Content: "跑个工具"}, ""); err != nil {
		t.Fatal(err)
	}
	read := ToolCall{ID: "c-stale", Name: "core_file_read", Arguments: `{"path":"a.txt"}`}
	if _, err := st.AppendFullKeyed("t-stale", ChatMsg{Role: "assistant", ToolCalls: []ToolCall{read}}, ""); err != nil {
		t.Fatal(err)
	}
	appendResumeToolRow(t, st, "t-stale", "c-stale", "core_file_read", map[string]any{"path": "a.txt"}, "running")

	as := s.assessResume(resumeReq{InstanceID: "ins-test", Session: "s-stale"})
	if !as.Repaired || !as.Resumable || as.ToolCount != 1 {
		t.Fatalf("崩溃遗留 running 应定向修复并可恢复：%+v", as)
	}
	last, ok := st.LatestTurn("s-stale")
	if !ok || last.Status != "interrupted" {
		t.Fatalf("修复后轮次应为 interrupted：%+v ok=%v", last, ok)
	}
	rows := st.LoadMsgRows("t-stale")
	found := false
	for _, m := range rows {
		if m.ToolCallID == "c-stale" {
			found = true
			if m.ToolCallStatus != "interrupted" {
				t.Fatalf("修复后工具行应为 interrupted：%+v", m)
			}
		}
	}
	if !found {
		t.Fatalf("未读到工具行：%+v", rows)
	}
}

// TestApplyResumePairsToolPolicy：只读自动重跑回填真实结果；非只读不重跑、结果改写为请重试。
func TestApplyResumePairsToolPolicy(t *testing.T) {
	s := newTestServer(t, mockLLMServer())
	registerTestInstance(t, s)
	s.gc.mu.Lock()
	s.gc.tools = []ToolDef{{Name: "core_file_read", Meta: map[string]any{"read_only": true}}}
	s.gc.mu.Unlock()

	st := newSessionStore(s.bus, "ins-test")
	seedResumeInterrupted(t, st, "s-apply", "t-apply")
	dialogID := s.ensureDialogIndex("ins-test", "s-apply")
	if dialogID == "" {
		t.Fatal("会话未解析出 dialog_id")
	}
	st.idx.setDialog("s-apply", dialogID)
	st.idx.setTurnSession("t-apply", "s-apply")

	as := resumeAssessment{Turn: "t-apply", DialogID: dialogID}
	pairs := planResumePairs(st.LoadMsgRows("t-apply"), func(name string) bool {
		return toolMetaFromMap(s.gc.ToolMeta(name)).ReadOnly
	})
	if len(pairs) != 2 {
		t.Fatalf("预演项=%d want 2：%+v", len(pairs), pairs)
	}
	done, ok := s.applyResumePairs(context.Background(), resumeReq{InstanceID: "ins-test", Session: "s-apply"}, as, st, pairs)
	if !ok || done != 2 {
		t.Fatalf("预演应完成 2 项：done=%d ok=%v", done, ok)
	}

	rows := st.LoadMsgRows("t-apply")
	status := map[string]string{}
	text := map[string]string{}
	for _, m := range rows {
		if m.Role == "tool" {
			status[m.ToolCallID] = m.ToolCallStatus
			text[m.ToolCallID] = m.Content
		}
	}
	if status["c-read"] != "completed" || !strings.Contains(text["c-read"], "file content") {
		t.Fatalf("只读工具应自动重跑并回填结果：status=%q text=%q", status["c-read"], text["c-read"])
	}
	if status["c-write"] != "interrupted" || !strings.Contains(text["c-write"], "please retry") {
		t.Fatalf("非只读工具不得重跑，应改写为请重试：status=%q text=%q", status["c-write"], text["c-write"])
	}
}

// TestLLMResumeEndToEnd：异常中断按【恢复】→ 预演（只读重跑 / 非只读改写）+ 同 turn 续跑 →
// LLM 收到 Kind=resume 输入与原工具结果 → 终态 complete；该轮不再是可恢复态。
func TestLLMResumeEndToEnd(t *testing.T) {
	rec := &llmRecorder{}
	llm := httptest.NewServer(http.HandlerFunc(rec.handler))
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	s.gc.mu.Lock()
	s.gc.tools = []ToolDef{{Name: "core_file_read", Meta: map[string]any{"read_only": true}}}
	s.gc.mu.Unlock()

	st := newSessionStore(s.bus, "ins-test")
	seedResumeInterrupted(t, st, "s-e2e", "t-e2e")

	log := watchSessionEvents(t, s.bus, "t-e2e")
	v := emitWait(t, s.bus, "session-resume", jb(map[string]any{
		"instance_id": "ins-test", "session": "s-e2e", "turn": "t-e2e",
	}))
	res, _ := v.Result.(map[string]any)
	if res == nil || res["accepted"] != true {
		t.Fatalf("恢复应受理：%+v", res)
	}
	evs := waitComplete(t, log, 15*time.Second)
	c := lastComplete(evs)
	if c == nil || c["status"] != "complete" {
		t.Fatalf("恢复轮应正常完成：%+v", evs)
	}

	// 落库：恢复输入以 Kind=resume 标注入（非新轮边界，≠ continue，历史重载不当作真实提问）。
	rows := st.LoadMsgRows("t-e2e")
	sawResume := false
	for _, m := range rows {
		if m.Role == "user" && m.Kind == assembleResumeKind {
			sawResume = true
		}
	}
	if !sawResume {
		t.Fatalf("恢复轮应落 Kind=resume 输入：%+v", rows)
	}
	// LLM 请求：只读工具真实结果已在上下文。
	reqs := rec.requests()
	if len(reqs) == 0 {
		t.Fatal("恢复轮未发起 LLM 请求")
	}
	var readContent string
	for _, m := range reqs[len(reqs)-1] {
		if m.Role == "tool" && m.ToolCallID == "c-read" {
			readContent = m.Content
		}
	}
	if !strings.Contains(readContent, "file content") {
		t.Fatalf("只读工具重跑结果应进入 LLM 上下文：%q", readContent)
	}
	// 落库：只读 completed；非只读 interrupted（请重试）。
	status := map[string]string{}
	for _, m := range rows {
		if m.Role == "tool" {
			status[m.ToolCallID] = m.ToolCallStatus
		}
	}
	if status["c-read"] != "completed" || status["c-write"] != "interrupted" {
		t.Fatalf("恢复后工具状态错：%+v", status)
	}
	// 终态 complete → 不再可恢复（横幅消失）。
	as := s.assessResume(resumeReq{InstanceID: "ins-test", Session: "s-e2e"})
	if as.Resumable || as.Reason != "not_interrupted" {
		t.Fatalf("完成后不应再可恢复：%+v", as)
	}
}
