// 前置打点钩子（2026-09-27）白盒：注册方经 tools/register 的可选字段 pre_hook_subject 声明钩子主题，
// gateway 在执行**任意**工具前向其同步发一次请求；钩子失败 → 拒绝该工具调用（工具不执行）；
// **无钩子声明时零开销**（不发任何消息）。
package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// declarePreHook 直接向注册表声明一个前置钩子（toolName 仅作占位，测试路由仍走 fakeProvider）。
func declarePreHook(t *testing.T, g *Gateway, toolName, subject string) {
	t.Helper()
	rt := &registeredTool{
		Tool:           &mcp.Tool{Name: toolName, InputSchema: map[string]any{"type": "object"}},
		PreHookSubject: subject,
		Scope:          scopeGlobal,
		Owner:          "test",
	}
	if err := g.regProv.RegisterTool(rt); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
}

// declareServerPreHook 给已登记的 fake provider 追加 **server 级** 前置钩子声明
// （等价于 servers/register 的 mcp_server.pre_hook_subject）。
func declareServerPreHook(t *testing.T, g *Gateway, providerID, subject string) {
	t.Helper()
	declareServerPreHookScope(t, g, providerID, subject, "")
}

// declareServerPreHookScope 同 declareServerPreHook，可指定作用域（""/self = 仅声明方工具；
// global = 全工具面 —— history 的打点钩子必须覆盖其它 server 的写文件工具）。
func declareServerPreHookScope(t *testing.T, g *Gateway, providerID, subject, scope string) {
	t.Helper()
	ps, ok := g.reg.provider(provKey("proxied", scopeGlobal, providerID))
	if !ok || ps == nil {
		t.Fatalf("provider %s 未登记", providerID)
	}
	g.reg.mu.Lock()
	if ps.entry == nil {
		ps.entry = &ServerEntry{ID: providerID, Name: providerID}
	}
	ps.entry.PreHookSubject = subject
	ps.entry.PreHookScope = scope
	g.reg.addServerHookLocked(ps)
	g.reg.mu.Unlock()
}

// TestPreHookZeroOverheadWhenUnregistered：无任何 pre_hook_subject 声明 → 工具调用**不发**钩子消息。
func TestPreHookZeroOverheadWhenUnregistered(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("test-hook"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return nil, nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })

	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "ext_slow", "arguments": map[string]any{}})
	select {
	case <-p.started:
	case <-time.After(3 * time.Second):
		t.Fatal("工具未启动")
	}
	close(p.release)
	if o := <-out; o.err != nil {
		t.Fatalf("tools/call: %v", o.err)
	}
	if n := hookCalls.Load(); n != 0 {
		t.Fatalf("无钩子声明时不应发钩子消息，got %d", n)
	}
}

// TestPreHookSuccessAllowsCall：钩子成功（不写回 error）→ 工具正常执行；2026-11-06 起
// doCall **立即返回 pending**（钩子 + 工具都在后台），终态经 mcp-tasks-report 交付。
func TestPreHookSuccessAllowsCall(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")
	declareServerPreHook(t, g, "ext", "test-hook-ok")

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("test-hook-ok"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return json.Marshal(map[string]any{"ok": true})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "ext_slow", "instance_id": "ins-ph", "tool_call_id": "call-ph",
	})
	taskID := gwPendingTaskID(t, res) // 钩子调用 = 后台任务（pending 立即返回）
	select {
	case <-p.started:
	case <-time.After(3 * time.Second):
		t.Fatal("钩子成功后工具未启动")
	}
	close(p.release)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" || r["result_summary"] != "done:slow" {
			t.Fatalf("钩子成功后 report = %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("钩子成功后终态未回报")
	}
	if n := hookCalls.Load(); n != 1 {
		t.Fatalf("钩子应被调用一次，got %d", n)
	}
}

// TestPreHookFailureRejectsCall：钩子失败（返回 error）→ 工具不执行；doCall 立即返回 pending，
// 失败经 mcp-tasks-report{state:error, result_summary} 交付（真实失败，正常上报）。
func TestPreHookFailureRejectsCall(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")
	declareServerPreHook(t, g, "ext", "test-hook-fail")

	sub, err := bus.Subscribe(Op("test-hook-fail"), func(_ context.Context, _ []byte) ([]byte, error) {
		return nil, errors.New("打点失败")
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "ext_slow", "instance_id": "ins-b", "tool_call_id": "call-b",
	})
	taskID := gwPendingTaskID(t, res)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "error" {
			t.Fatalf("钩子失败应回报 state=error: %v", r)
		}
		if s, _ := r["result_summary"].(string); !strings.Contains(s, "pre-hook") {
			t.Fatalf("钩子失败 result_summary 应说明钩子拒绝: %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("钩子失败未回报终态")
	}
	if n := p.callCount("ext_slow"); n != 0 {
		t.Fatalf("被拒的工具不得执行，calls=%d", n)
	}
}

// TestPreHookTimeoutIndependentOfCallTimeout：前置钩子使用独立的 `PreHookTimeout`，
// **不受 `CallTimeout` 约束**（2026-10-31）：CallTimeout=100ms、PreHookTimeout=1s，
// 钩子耗时 400ms（尊重 ctx）→ 工具照常执行并回报 done。
func TestPreHookTimeoutIndependentOfCallTimeout(t *testing.T) {
	bus, g := newTestGW(t, 100*time.Millisecond)
	g.params.PreHookTimeout = time.Second
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")
	declareServerPreHook(t, g, "ext", "test-hook-slow")

	sub, err := bus.Subscribe(Op("test-hook-slow"), func(ctx context.Context, _ []byte) ([]byte, error) {
		select {
		case <-ctx.Done(): // 旧实现（复用 CallTimeout）会在 100ms 命中这里
			return nil, ctx.Err()
		case <-time.After(400 * time.Millisecond):
			return json.Marshal(map[string]any{"ok": true})
		}
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "ext_slow", "instance_id": "ins-slow", "tool_call_id": "call-slow",
	})
	taskID := gwPendingTaskID(t, res)
	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("钩子未受 CallTimeout 约束时应正常放行并启动工具")
	}
	close(p.release)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" {
			t.Fatalf("钩子在 PreHookTimeout 内完成 → report = %v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("钩子放行后终态未回报")
	}
}

// TestPreHookTimeoutRejectsCall：超过 `PreHookTimeout` → 工具不执行，失败经 report 交付；
// 拒绝时点跟随 PreHookTimeout（不是 CallTimeout）。
func TestPreHookTimeoutRejectsCall(t *testing.T) {
	bus, g := newTestGW(t, 3*time.Second)
	g.params.PreHookTimeout = 150 * time.Millisecond
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")
	declareServerPreHook(t, g, "ext", "test-hook-timeout")

	sub, err := bus.Subscribe(Op("test-hook-timeout"), func(ctx context.Context, _ []byte) ([]byte, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return json.Marshal(map[string]any{"ok": true})
		}
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	start := time.Now()
	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "ext_slow", "instance_id": "ins-to", "tool_call_id": "call-to",
	})
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("有 prehook 时 doCall 应立即返回 pending，实际耗时 %v", time.Since(start))
	}
	taskID := gwPendingTaskID(t, res)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "error" {
			t.Fatalf("超过 PreHookTimeout 应回报 error: %v", r)
		}
	case <-time.After(900 * time.Millisecond):
		t.Fatal("超过 PreHookTimeout 未回报失败")
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("拒绝时点应跟随 PreHookTimeout（150ms），实际耗时 %v", d)
	}
	if n := p.callCount("ext_slow"); n != 0 {
		t.Fatalf("被拒的工具不得执行，calls=%d", n)
	}
}

// TestPreHookPayloadCarriesTouchFiles：前置钩子载荷带 `touch_files`（默认真值 = 保守按涉及），
// 供 `plugin-history` 判定是否打检查点（2026-09-28）。
func TestPreHookPayloadCarriesTouchFiles(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")
	declareServerPreHook(t, g, "ext", "test-hook-touch")

	var got atomic.Value
	sub, err := bus.Subscribe(Op("test-hook-touch"), func(_ context.Context, payload []byte) ([]byte, error) {
		var m map[string]any
		if json.Unmarshal(payload, &m) == nil {
			got.Store(m)
		}
		return json.Marshal(map[string]any{"ok": true})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "ext_slow", "instance_id": "ins-touch", "tool_call_id": "call-touch",
	})
	taskID := gwPendingTaskID(t, res)
	select {
	case <-p.started:
	case <-time.After(3 * time.Second):
		t.Fatal("工具未启动")
	}
	close(p.release)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" {
			t.Fatalf("钩子载荷用例终态 report = %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("终态未回报")
	}
	m, _ := got.Load().(map[string]any)
	if m == nil {
		t.Fatal("前置钩子未收到载荷")
	}
	if m["tool"] != "ext_slow" {
		t.Fatalf("载荷 tool 不符：%v", m["tool"])
	}
	// 第三方（Origin=user）→ 缺省保守按「涉及」（true）
	if v, ok := m["touch_files"].(bool); !ok || !v {
		t.Fatalf("载荷应带 touch_files=true（第三方保守按涉及），实际=%v", m["touch_files"])
	}
}

// TestResolveTouchFiles：「涉及文件变动」缺省映射 + 显式覆盖优先级（用户口径 2026-09-28）。
func TestResolveTouchFiles(t *testing.T) {
	_, g := newTestGW(t, 2*time.Second)
	self := &ServerEntry{ID: "self", Name: "内置能力源", Category: "core", Origin: OriginBuiltin}
	dirNode := &ServerEntry{ID: "mydir", Category: "dir", Origin: OriginBuiltin}
	third := &ServerEntry{ID: "ext", Origin: OriginUser}

	// self 内置：白名单内（filesys_run / script_run）→ 涉及；其余内置 → 不涉及
	if !g.resolveTouchFiles("filesys_run", "filesys_run", self, nil) {
		t.Fatal("filesys_run 应涉及文件变动")
	}
	if !g.resolveTouchFiles("script_run", "script_run", self, nil) {
		t.Fatal("script_run 应涉及文件变动")
	}
	for _, n := range []string{"file_read", "file_find", "file_diff", "web_fetch", "browser_run", "desktop_run"} {
		if g.resolveTouchFiles(n, n, self, nil) {
			t.Fatalf("self 内置工具 %s 缺省应不涉及文件变动", n)
		}
	}
	// dir 节点 / 第三方 / 无法判定 → 保守按涉及
	if !g.resolveTouchFiles("mydir_x", "x", dirNode, nil) {
		t.Fatal("dir 节点工具缺省应保守按涉及")
	}
	if !g.resolveTouchFiles("ext_y", "y", third, nil) {
		t.Fatal("第三方工具缺省应保守按涉及")
	}
	if !g.resolveTouchFiles("z", "z", nil, nil) {
		t.Fatal("无法判定来源时应保守按涉及")
	}

	// 契约 `_meta.touch_files` 优先于来源启发式（tool.md `touch_files:` 声明生效）
	routeTrue := &toolRoute{Name: "file_read", Tool: &mcp.Tool{Meta: mcp.Meta{"touch_files": true}}}
	if !g.resolveTouchFiles("file_read", "file_read", self, routeTrue) {
		t.Fatal("契约 touch_files=true 应覆盖来源缺省（不涉及）")
	}
	routeFalse := &toolRoute{Name: "filesys_run", Tool: &mcp.Tool{Meta: mcp.Meta{"touch_files": false}}}
	if g.resolveTouchFiles("filesys_run", "filesys_run", self, routeFalse) {
		t.Fatal("契约 touch_files=false 应覆盖来源缺省（涉及）")
	}

	// 显式覆盖优先（两侧都能翻转）
	g.SetAsyncOverrides(map[string]ToolAsyncOverride{
		"file_read": {TouchFilesSet: true, TouchFiles: true},
		"ext_y":     {TouchFilesSet: true, TouchFiles: false},
	})
	if !g.resolveTouchFiles("file_read", "file_read", self, nil) {
		t.Fatal("显式 touch_files=true 应生效（覆盖「不涉及」缺省）")
	}
	if g.resolveTouchFiles("ext_y", "y", third, nil) {
		t.Fatal("显式 touch_files=false 应生效（覆盖「涉及」缺省）")
	}
	// 覆盖表存在但该项未显式设置 touch_files → 仍按缺省
	g.SetAsyncOverrides(map[string]ToolAsyncOverride{"filesys_run": {Mode: "sync"}})
	if !g.resolveTouchFiles("filesys_run", "filesys_run", self, nil) {
		t.Fatal("未显式设置 touch_files 时应回落缺省（filesys_run 涉及）")
	}
}

// TestPreHookUnregisterStopsEmission：注销声明钩子的工具 → 钩子引用计数归零、后续调用不再发消息。
func TestPreHookUnregisterStopsEmission(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	p := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, p, "slow")
	declarePreHook(t, g, "hook-tool-c", "test-hook-c")
	if !g.regProv.HasPreHooks() {
		t.Fatal("声明后应存在前置钩子")
	}
	g.regProv.UnregisterTool(scopeGlobal, "hook-tool-c")
	if g.regProv.HasPreHooks() {
		t.Fatal("注销后不应残留前置钩子")
	}

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("test-hook-c"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return nil, nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })

	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "ext_slow", "arguments": map[string]any{}})
	select {
	case <-p.started:
	case <-time.After(3 * time.Second):
		t.Fatal("工具未启动")
	}
	close(p.release)
	if o := <-out; o.err != nil {
		t.Fatalf("tools/call: %v", o.err)
	}
	if n := hookCalls.Load(); n != 0 {
		t.Fatalf("注销后不应再发钩子消息，got %d", n)
	}
}

// TestPreHookScopedToDeclaringServer（B7 回归）：**只对声明 server 的工具生效** ——
// 同一 gateway 上，未声明 pre_hook_subject 的 server 的工具调用不触发任何钩子
// （修复前：任一注册方声明 → 对任意工具执行全部钩子）。
func TestPreHookScopedToDeclaringServer(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	pHist := newFakeProvider("hist", OriginUser)
	addFakeProvider(t, g, pHist, "status")
	pOther := newFakeProvider("other", OriginUser)
	addFakeProvider(t, g, pOther, "slow")
	declareServerPreHook(t, g, "hist", "history-pre-tool-hook")

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("history-pre-tool-hook"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return json.Marshal(map[string]any{"ok": true})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })

	// 未声明的 server（other_slow）：不应触发钩子，且正常完成（同步等待结果）。
	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "other_slow", "arguments": map[string]any{}})
	select {
	case <-pOther.started:
	case <-time.After(3 * time.Second):
		t.Fatal("非声明 server 的工具未启动")
	}
	close(pOther.release)
	if o := <-out; o.err != nil {
		t.Fatalf("tools/call: %v", o.err)
	}
	if n := hookCalls.Load(); n != 0 {
		t.Fatalf("未声明 server 的工具不应触发钩子，got %d", n)
	}

	// 声明的 server（hist_status）：触发一次（钩子存在 → 立即 pending + 后台执行）。
	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "hist_status", "instance_id": "ins-sc", "tool_call_id": "call-sc",
	})
	_ = gwPendingTaskID(t, res)
	select {
	case <-pHist.started:
	case <-time.After(3 * time.Second):
		t.Fatal("声明 server 的工具未启动")
	}
	close(pHist.release)
	deadline := time.Now().Add(3 * time.Second)
	for hookCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hookCalls.Load(); n != 1 {
		t.Fatalf("声明 server 的工具应触发一次钩子，got %d", n)
	}
}

// TestPreHookGlobalScopeCoversOtherServers（B7，2026-11-29）：`pre_hook_scope:"global"` 的
// server 级钩子对**其它 server** 的工具调用同样生效（history 要求在任意写文件工具执行前打点），
// 而缺省 self 作用域不会（见 TestPreHookScopedToDeclaringServer）。两条语义并存由声明方显式选择。
func TestPreHookGlobalScopeCoversOtherServers(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	pHist := newFakeProvider("hist", OriginUser)
	addFakeProvider(t, g, pHist, "status")
	pFile := newFakeProvider("file", OriginUser)
	addFakeProvider(t, g, pFile, "slow")
	declareServerPreHookScope(t, g, "hist", "history-pre-tool-hook", "global")

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("history-pre-tool-hook"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return json.Marshal(map[string]any{"ok": true})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })

	// 其它 server（file_slow）的工具：global 钩子必须触发（hook 在 → pending + 后台）。
	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "file_slow", "instance_id": "ins-g", "tool_call_id": "call-g",
	})
	_ = gwPendingTaskID(t, res)
	select {
	case <-pFile.started:
	case <-time.After(3 * time.Second):
		t.Fatal("其它 server 的工具未启动")
	}
	close(pFile.release)
	deadline := time.Now().Add(3 * time.Second)
	for hookCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hookCalls.Load(); n != 1 {
		t.Fatalf("global 钩子应对其它 server 的工具触发一次，got %d", n)
	}
}

// TestPreHookServerLevel：**server 级**声明（`mcp_server.pre_hook_subject`，S5/2026-11-27）与
// kind=tool 逐工具声明同效：登记 provider → HasPreHooks/主题可见，任意工具执行前调用一次；
// 移除 provider → 计数归零（不残留"幽灵钩子"）。
func TestPreHookServerLevel(t *testing.T) {
	bus, g := newTestGW(t, 2*time.Second)
	p := newFakeProvider("hist", OriginUser)
	p.tools = []*mcp.Tool{{Name: "status", Description: "status", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}
	ps := &providerState{
		key: provKey("proxied", scopeGlobal, "plugin-history"),
		entry: &ServerEntry{
			ID: "plugin-history", Name: "plugin-history", Enabled: true, Origin: OriginUser,
			PreHookSubject: "history-pre-tool-hook",
		},
		prov: p, status: "connected", cb: newBreaker(1, 30*time.Second, false), scope: scopeGlobal,
	}
	if err := g.reg.registerProvider(ps, p.tools, ""); err != nil {
		t.Fatalf("register provider: %v", err)
	}
	close(p.release) // 工具立即返回
	if !g.hasPreHooks() {
		t.Fatal("server 级 pre_hook_subject 应使 HasPreHooks=true")
	}
	route, ok := g.reg.findFor("plugin-history_status", "ins-sh", "")
	if !ok {
		t.Fatal("history 工具路由缺失")
	}
	if got := g.preHookSubjectsFor(route); len(got) != 1 || got[0] != "history-pre-tool-hook" {
		t.Fatalf("preHookSubjectsFor(history) = %v", got)
	}

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("history-pre-tool-hook"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return json.Marshal(map[string]any{"ok": true})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "plugin-history_status", "instance_id": "ins-sh", "tool_call_id": "call-sh",
	})
	_ = gwPendingTaskID(t, res)
	select {
	case r := <-reportCh:
		if r["state"] != "done" {
			t.Fatalf("report = %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("工具终态未回报")
	}
	if n := hookCalls.Load(); n != 1 {
		t.Fatalf("server 级钩子应被调用一次，got %d", n)
	}

	g.reg.removeProvider(ps.key)
	if g.hasPreHooks() {
		t.Fatal("provider 移除后钩子计数应归零")
	}
	if len(g.reg.PreHookSubjects()) != 0 {
		t.Fatalf("移除后主题应清空: %v", g.reg.PreHookSubjects())
	}
}

// TestPreHookServerSpecParsedToGateway：真实链路（servers/register → 连接 → 工具路由 →
// doCall）验证 `mcp_server.pre_hook_subject` 生效。用一个进程内 Streamable HTTP MCP server
// 冒充插件自带的 server（与生产 plugin.mcp.register 同形）。
func TestPreHookServerSpecParsedToGateway(t *testing.T) {
	bus, g := newTestGW(t, 10*time.Second)

	ms := mcp.NewServer(&mcp.Implementation{Name: "hist", Version: "1"}, nil)
	ms.AddTool(&mcp.Tool{
		Name: "history_status", Description: "status",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return ms }, nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	if err := g.registerServer(&call{}, regMsg{
		Name: "plugin-history",
		ServerSpec: &regServerSpec{
			URL:            ts.URL,
			Transport:      "http",
			Namespace:      "-",
			Origin:         OriginBuiltin,
			PreHookSubject: "history-pre-tool-hook",
		},
	}); err != nil {
		t.Fatalf("servers/register: %v", err)
	}
	if !g.hasPreHooks() {
		t.Fatal("servers/register 的 pre_hook_subject 未进入 HasPreHooks")
	}

	var hookCalls atomic.Int64
	sub, err := bus.Subscribe(Op("history-pre-tool-hook"), func(_ context.Context, _ []byte) ([]byte, error) {
		hookCalls.Add(1)
		return json.Marshal(map[string]any{"ok": true})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub() })
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "history_status", "instance_id": "ins-spec", "tool_call_id": "call-spec",
	})
	_ = gwPendingTaskID(t, res)
	select {
	case r := <-reportCh:
		if r["state"] != "done" {
			t.Fatalf("report = %v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("工具终态未回报")
	}
	if n := hookCalls.Load(); n != 1 {
		t.Fatalf("server 级钩子应被调用一次，got %d", n)
	}

	if err := g.unregisterServer(&call{}, regMsg{Name: "plugin-history"}); err != nil {
		t.Fatalf("servers/unregister: %v", err)
	}
	if g.hasPreHooks() {
		t.Fatal("unregister 后钩子计数应归零")
	}
}
