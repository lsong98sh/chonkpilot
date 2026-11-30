// B5：工具执行前置门禁（approval → sandbox）的宿主装配测试。
//
// 覆盖：默认 allow / deny / rewrite / ask（确认卡 + 执行/拒绝）/ 超时 / 审批缓存命中与失效 /
// fail-closed（配置非法、沙箱越界）。
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/policies"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// gateTestTurn 构造只含门禁所需字段的 turnCtx（不启 loop）。
func gateTestTurn(s *Server, workDir string, prj map[string]string) *turnCtx {
	return &turnCtx{
		server: s,
		req:    StartReq{InstanceID: "ins-test", Session: "s-gate", Turn: "t-gate", WorkDir: workDir},
		gate:   s.newToolGate(prj),
	}
}

// TestToolGateDefaultAllow：零配置 → 一律 allow（既有行为不变）。
func TestToolGateDefaultAllow(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	tc := gateTestTurn(s, t.TempDir(), nil)
	if d := tc.toolGateCheck("file_write", map[string]any{"path": "a.txt"}); d.Action != gateAllow {
		t.Fatalf("默认应放行: %+v", d)
	}
	// 沙箱门禁默认关闭（不改变既有写入面）。
	if d := tc.toolGateCheck("file_write", map[string]any{"path": filepath.Join(t.TempDir(), "x")}); d.Action != gateAllow {
		t.Fatalf("沙箱未启用应放行: %+v", d)
	}
}

// TestToolGateDenyRules：deny 规则 + 配置非法（fail-closed）。
func TestToolGateDenyRules(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	tc := gateTestTurn(s, t.TempDir(), map[string]string{
		approvalRulesKey: `[{"tool":"danger_tool","action":"deny","reason":"禁止执行"}]`,
	})
	d := tc.toolGateCheck("danger_tool", nil)
	if d.Action != gateDeny || !strings.Contains(d.Reason, "禁止执行") {
		t.Fatalf("deny = %+v", d)
	}
	if d := tc.toolGateCheck("file_read", nil); d.Action != gateAllow {
		t.Fatalf("未命中规则应放行: %+v", d)
	}
	// 非法配置 → 全部拒绝（fail-closed）。
	bad := gateTestTurn(s, t.TempDir(), map[string]string{approvalRulesKey: `[{"tool":"x","action":"explode"}]`})
	if d := bad.toolGateCheck("file_read", nil); d.Action != gateDeny || !strings.Contains(d.Reason, "配置无效") {
		t.Fatalf("非法规则应拒绝: %+v", d)
	}
	badRisk := gateTestTurn(s, t.TempDir(), map[string]string{approvalAskRiskKey: "nightmare"})
	if d := badRisk.toolGateCheck("file_read", nil); d.Action != gateDeny {
		t.Fatalf("非法风险阈值应拒绝: %+v", d)
	}
}

// TestToolGateRewrite：rewrite 规则改写参数后放行。
func TestToolGateRewrite(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	tc := gateTestTurn(s, t.TempDir(), map[string]string{
		approvalRulesKey: `[{"tool":"file_write","action":"rewrite","args":{"encoding":"utf-8"}}]`,
	})
	d := tc.toolGateCheck("file_write", map[string]any{"path": "a.txt"})
	if d.Action != gateAllow || d.Args["encoding"] != "utf-8" {
		t.Fatalf("rewrite = %+v", d)
	}
}

// TestToolGateRewriteSandbox：rewrite 后的参数同样受沙箱约束（改写不能成为越界通道）。
func TestToolGateRewriteSandbox(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	work := t.TempDir()
	outside := filepath.Join(work, "..", "escape.txt")
	tc := gateTestTurn(s, work, map[string]string{
		sandboxEnforceKey: "true",
		approvalRulesKey: `[{"tool":"file_write","action":"rewrite","args":` +
			`{"path":` + strconv.Quote(outside) + `}}]`,
	})
	d := tc.toolGateCheck("file_write", map[string]any{"path": filepath.Join(work, "in.txt")})
	if d.Action != gateDeny || !strings.Contains(d.Reason, "不在可写根内") {
		t.Fatalf("rewrite 越界应拒绝: %+v", d)
	}
}

// TestToolGateAskCache：ask → 用户同意后写缓存；同约束命中缓存直接放行；约束变化/过期 → 重新提问。
func TestToolGateAskCache(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	work := t.TempDir()
	tc := gateTestTurn(s, work, map[string]string{
		approvalRulesKey:      `[{"tool":"file_write","action":"ask"}]`,
		approvalCacheScopeKey: "session",
		approvalCacheTTLKey:   "600",
		approvalAskTimeoutKey: "30",
	})
	args := map[string]any{"path": filepath.Join(work, "a", "b.txt")}
	d := tc.toolGateCheck("file_write", args)
	if d.Action != gateAsk || d.Cache != policies.ApprovalCacheSession || d.CacheKey == "" {
		t.Fatalf("首次应 ask: %+v", d)
	}
	// 模拟用户同意 → 写缓存。
	s.approvalCacheStore(tc.req.WorkDir, tc.req.Session, "", d.Cache, d.CacheKey, d.CacheTTL)
	if got := tc.toolGateCheck("file_write", map[string]any{"path": filepath.Join(work, "c.txt")}); got.Action != gateAllow {
		t.Fatalf("同可写根约束应命中缓存: %+v", got)
	}
	// 不同约束（路径不在同一可写根）→ 未命中。
	if got := tc.toolGateCheck("file_write", map[string]any{"path": filepath.Join(work, "..", "other.txt")}); got.Action != gateAsk {
		t.Fatalf("不同路径约束不应命中缓存: %+v", got)
	}
	// TTL 过期 → 未命中。
	s.approvalCacheStore(tc.req.WorkDir, tc.req.Session, "", d.Cache, d.CacheKey, time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	if got := tc.toolGateCheck("file_write", args); got.Action != gateAsk {
		t.Fatalf("过期缓存应失效: %+v", got)
	}
}

// TestToolGateSandbox：sandbox.enforce 打开 → 可写根外拒绝、根内放行；未打开 → 不拦截。
func TestToolGateSandbox(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	work := t.TempDir()
	tc := gateTestTurn(s, work, map[string]string{sandboxEnforceKey: "true"})
	in := filepath.Join(work, "out.txt")
	if d := tc.toolGateCheck("file_write", map[string]any{"path": in}); d.Action != gateAllow {
		t.Fatalf("根内应放行: %+v", d)
	}
	outside := filepath.Join(work, "..", "escape.txt")
	d := tc.toolGateCheck("file_write", map[string]any{"path": outside})
	if d.Action != gateDeny || !strings.Contains(d.Reason, "不在可写根内") {
		t.Fatalf("根外应拒绝: %+v", d)
	}
	// 注：只读工具的放行依赖工具声明的 `read_only`（policies 层已覆盖；host 测试的 fake
	// gateway 未声明能力 → 默认按非只读处理）。
	// 门禁关闭（默认）→ 同一调用放行。
	off := gateTestTurn(s, work, nil)
	if d := off.toolGateCheck("file_write", map[string]any{"path": outside}); d.Action != gateAllow {
		t.Fatalf("门禁关闭应放行: %+v", d)
	}
}

// toolCallLLM 是确定性 LLM：首步发出一个工具调用，收到 tool 结果后收口（done）。
func toolCallLLM(tool string, args map[string]any, callID string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []ChatMsg `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "tool" {
				llmSSE(w, []string{sseChunk(map[string]any{"content": "done"}, "stop")})
				return
			}
		}
		llmSSE(w, []string{
			sseChunk(map[string]any{"content": "calling"}, ""),
			sseChunk(map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": callID, "type": "function",
				"function": map[string]any{"name": tool, "arguments": string(jb(args))},
			}}}, "tool_calls"),
		})
	}))
}

// gatewayCalled 报告 fake gateway 是否收到过该 tool_call 的派发。
func gatewayCalled(toolCallID string) bool {
	fakeGWCallCtxMu.Lock()
	defer fakeGWCallCtxMu.Unlock()
	_, ok := fakeGWCallCtx[toolCallID]
	return ok
}

// toolResultText 返回该 turn 中 role=tool 的消息正文。
func lastToolResultText(t *testing.T, s *Server, turn string) string {
	t.Helper()
	msgs := newSessionStore(s.bus, "ins-test").LoadMessages(turn)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "tool" {
			return msgs[i].Content
		}
	}
	t.Fatalf("未找到 tool 结果消息：%+v", msgs)
	return ""
}

// runGateTurn 起一轮并发送触发文本（等待终态由调用方决定）。
func runGateTurn(t *testing.T, s *Server, session, turn, content string) []map[string]any {
	t.Helper()
	startTurn(t, s, session, turn)
	s.bus.Publish("session-send", jb(map[string]any{
		"instance_id": "ins-test", "session": session, "turn": turn,
		"type": "text-user", "content": content,
	}))
	return collectTurn(t, s.bus, turn, 20*time.Second)
}

// TestToolGateFullChainDeny：deny 规则 → 工具不派发、结果回喂失败文本、轮次正常收口。
func TestToolGateFullChainDeny(t *testing.T) {
	llm := toolCallLLM("danger_tool", map[string]any{"target": "x"}, "tc-deny")
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	saveTestPrjConfig(t, s, approvalRulesKey, `[{"tool":"danger_tool","action":"deny","reason":"策略禁止"}]`)

	evs := runGateTurn(t, s, "s-gate-deny", "t-gate-deny", "run")
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("轮次应正常收口：%+v", evs)
	}
	if gatewayCalled("tc-deny") {
		t.Fatal("deny 后不得派发到 gateway")
	}
	if got := lastToolResultText(t, s, "t-gate-deny"); !strings.Contains(got, "策略禁止") {
		t.Fatalf("tool 结果应含拒绝理由：%q", got)
	}
}

// TestToolGateFullChainAskAllow：ask → 确认卡 → 允许 → 工具执行 → 收口 + 缓存写入。
func TestToolGateFullChainAskAllow(t *testing.T) {
	llm := toolCallLLM("confirm_tool", map[string]any{"path": "a.txt"}, "tc-allow")
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	saveTestPrjConfig(t, s, approvalRulesKey, `[{"tool":"confirm_tool","action":"ask","reason":"需要确认"}]`)
	saveTestPrjConfig(t, s, approvalCacheScopeKey, "session")

	var (
		askMu  sync.Mutex
		askID  string
		askEvs []map[string]any
	)
	sub, err := s.bus.On("session-ask", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		_ = json.Unmarshal(v.Payload, &m)
		askMu.Lock()
		askID, _ = m["ask_id"].(string)
		askMu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()

	startTurn(t, s, "s-gate-ask", "t-gate-ask")
	s.bus.Publish("session-send", jb(map[string]any{
		"instance_id": "ins-test", "session": "s-gate-ask", "turn": "t-gate-ask",
		"type": "text-user", "content": "run",
	}))
	deadline := time.Now().Add(10 * time.Second)
	for {
		askMu.Lock()
		id := askID
		askMu.Unlock()
		if id != "" {
			askID = id
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("未收到审批确认卡（events=%+v）", askEvs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gatewayCalled("tc-allow") {
		t.Fatal("审批通过前不得派发到 gateway")
	}
	s.bus.Publish("session-ask-reply", jb(map[string]any{
		"instance_id": "ins-test", "ask_id": askID, "answer": approvalOptionAllow,
	}))
	evs := collectTurn(t, s.bus, "t-gate-ask", 20*time.Second)
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("审批通过后轮次应正常收口：%+v", evs)
	}
	if !gatewayCalled("tc-allow") {
		t.Fatal("审批通过后应派发到 gateway")
	}
	if got := lastToolResultText(t, s, "t-gate-ask"); !strings.Contains(got, "file content") {
		t.Fatalf("tool 结果应为网关结果：%q", got)
	}
	// 审批缓存：同工具同约束的下一次调用直接放行。
	d := s.newToolGate(map[string]string{
		approvalRulesKey:      `[{"tool":"confirm_tool","action":"ask"}]`,
		approvalCacheScopeKey: "session",
	}).toolGateCheckForTest(s, "s-gate-ask", "t-gate-ask", "confirm_tool", map[string]any{"path": "a.txt"})
	if d.Action != gateAllow {
		t.Fatalf("同意后应命中审批缓存: %+v", d)
	}
}

// toolGateCheckForTest 以指定 session 构造一次门禁判定（缓存键按 session 区分）。
func (g *toolGate) toolGateCheckForTest(s *Server, session, turn, tool string, args map[string]any) toolGateDecision {
	tc := &turnCtx{
		server: s,
		req:    StartReq{InstanceID: "ins-test", Session: session, Turn: turn, WorkDir: testWorkDir},
		gate:   g,
	}
	return tc.toolGateCheck(tool, args)
}

// TestToolGateFullChainAskDeny：ask → 拒绝 → 不执行、结果回喂拒绝文本。
func TestToolGateFullChainAskDeny(t *testing.T) {
	llm := toolCallLLM("confirm_tool", map[string]any{"path": "a.txt"}, "tc-allow")
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	saveTestPrjConfig(t, s, approvalRulesKey, `[{"tool":"confirm_tool","action":"ask"}]`)

	var (
		askMu sync.Mutex
		askID string
	)
	sub, err := s.bus.On("session-ask", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		_ = json.Unmarshal(v.Payload, &m)
		askMu.Lock()
		askID, _ = m["ask_id"].(string)
		askMu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()

	startTurn(t, s, "s-gate-no", "t-gate-no")
	s.bus.Publish("session-send", jb(map[string]any{
		"instance_id": "ins-test", "session": "s-gate-no", "turn": "t-gate-no",
		"type": "text-user", "content": "run",
	}))
	deadline := time.Now().Add(10 * time.Second)
	for {
		askMu.Lock()
		id := askID
		askMu.Unlock()
		if id != "" {
			askID = id
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("未收到审批确认卡")
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.bus.Publish("session-ask-reply", jb(map[string]any{
		"instance_id": "ins-test", "ask_id": askID, "answer": approvalOptionDeny,
	}))
	evs := collectTurn(t, s.bus, "t-gate-no", 20*time.Second)
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("拒绝后轮次应正常收口：%+v", evs)
	}
	if gatewayCalled("tc-no") {
		t.Fatal("拒绝后不得派发到 gateway")
	}
	if got := lastToolResultText(t, s, "t-gate-no"); !strings.Contains(got, "审批未通过") {
		t.Fatalf("tool 结果应含拒绝说明：%q", got)
	}
}

// TestToolGateFullChainAskTimeout：ask 超时 → 拒绝（fail-closed）。
func TestToolGateFullChainAskTimeout(t *testing.T) {
	llm := toolCallLLM("confirm_tool", nil, "tc-to")
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	saveTestPrjConfig(t, s, approvalRulesKey, `[{"tool":"confirm_tool","action":"ask","timeout_sec":1}]`)

	evs := runGateTurn(t, s, "s-gate-to", "t-gate-to", "run")
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("超时拒绝后轮次应正常收口：%+v", evs)
	}
	if gatewayCalled("tc-to") {
		t.Fatal("审批超时后不得派发到 gateway")
	}
	if got := lastToolResultText(t, s, "t-gate-to"); !strings.Contains(got, "超时") {
		t.Fatalf("tool 结果应含超时说明：%q", got)
	}
}
