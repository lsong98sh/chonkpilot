// 工具异步四模式白盒测试（package mcpgateway 内部；2026-11-15 manual 新语义）：
// 覆盖 sync/async/auto/manual 四条路径 + manual 阈值后继续同步等待（detach/cancel/不操作）
// + auto 不重跑（上游调用次数=1）+ 执行硬上限 + 超时不计熔断失败 + kill/respawn。
//
// 通过 fake Provider 直接注册进 registry（不走真实下游进程），可精确断言调用次数与
// Invalidate（作废/重建）次数；另附 proxyProvider.Invalidate 真实 stdio 子进程重建用例。
package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ─── stdio helper（真实子进程重建用例用；go test 二进制自 re-exec）───

// TestMain 在 GATEWAY_STDIO_HELPER=1 时把本进程作为 stdio MCP server 运行（pid 工具）。
func TestMain(m *testing.M) {
	if os.Getenv("GATEWAY_STDIO_HELPER") == "1" {
		runStdioHelper()
		return
	}
	os.Exit(m.Run())
}

// runStdioHelper 以 stdio 暴露 pid 工具（回显本进程 pid，用于断言重建换了进程）；
// slow 工具（回显 "<pid>:<ms>"）用于按 workdir 隔离的并发用例（GATEWAY_STDIO_SLOW_MS 定延时，
// 缺省 500ms）。
// GATEWAY_STDIO_PROBE（目录）非空时先落盘探针（cwd + 展开后的 env 值），
// 供 TestSpawnedStdioCwdAndEnvExpansion 断言 stdio 子进程 cwd/env 生效（见 provider_test.go）。
func runStdioHelper() {
	if dir := os.Getenv("GATEWAY_STDIO_PROBE"); dir != "" {
		writeSpawnProbe(dir)
	}
	ms := mcp.NewServer(&mcp.Implementation{Name: "stdio-helper", Version: "1.0.0"}, nil)
	ms.AddTool(
		&mcp.Tool{Name: "pid", Description: "pid", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strconv.Itoa(os.Getpid())}}}, nil
		})
	ms.AddTool(
		&mcp.Tool{Name: "slow", Description: "slow", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			d := 500 * time.Millisecond
			if v, err := strconv.Atoi(os.Getenv("GATEWAY_STDIO_SLOW_MS")); err == nil && v > 0 {
				d = time.Duration(v) * time.Millisecond
			}
			time.Sleep(d)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
				Text: strconv.Itoa(os.Getpid()) + ":" + strconv.Itoa(int(d.Milliseconds()))}}}, nil
		})
	ms.AddTool(
		&mcp.Tool{Name: "selfkill", Description: "selfkill", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			// 回包后自杀：用于断言「进程自退 → 实例立即移出、下一次调用重新 spawn」
			// （动态池清理路径 ②；见 pool_test.go）。
			go func() {
				time.Sleep(50 * time.Millisecond)
				os.Exit(0)
			}()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strconv.Itoa(os.Getpid())}}}, nil
		})
	if err := ms.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
}

// ─── fake Provider ─────────────────────────────────────

// fakeProvider 是可控的下游 provider：Call 计数 + 阻塞在 release 上（或随 ctx 取消返回）。
type fakeProvider struct {
	id     string
	origin string // builtin / user
	tools  []*mcp.Tool
	// line = 模拟执行线（配置⑤ 用例按线断言终止动作）："mem"（in-memory 协作式）/
	// "spawned"（⑥⑦⑨ kill+respawn）/ "remote"（⑧⑩ 仅断请求）；空 = 与既有用例一致（仅计数）。
	line string

	mu           sync.Mutex
	calls        map[string]int
	invalidates  int
	killed       bool  // Terminate 中执行了 kill（spawned 线）
	disconnected bool  // Terminate 中仅断请求（remote 线）
	rebuilt      bool  // Invalidate/Terminate 返回值（默认 true）
	invErr       error // Invalidate/Terminate 错误（默认 nil；模拟 respawn 失败）
	callErr      error // Call 错误（默认 nil；模拟上游调用失败）
	started      chan string
	release      chan struct{}
}

func newFakeProvider(id, origin string) *fakeProvider {
	return &fakeProvider{
		id: id, origin: origin, calls: map[string]int{}, rebuilt: true,
		started: make(chan string, 16), release: make(chan struct{}),
	}
}

func (p *fakeProvider) Name() string { return "fake:" + p.id }

func (p *fakeProvider) ListTools(context.Context) ([]*mcp.Tool, error) { return p.tools, nil }

func (p *fakeProvider) Call(ctx context.Context, tool string, _ map[string]any) (*mcp.CallToolResult, error) {
	p.mu.Lock()
	p.calls[tool]++
	err := p.callErr
	p.mu.Unlock()
	select {
	case p.started <- tool:
	default:
	}
	if err != nil {
		return nil, err
	}
	select {
	case <-p.release:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done:" + tool}}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// setCallErr 注入 Call 错误（模拟上游调用失败）。
func (p *fakeProvider) setCallErr(err error) {
	p.mu.Lock()
	p.callErr = err
	p.mu.Unlock()
}

// Terminate 是取消的执行线入口（onTaskCancel 调用）：按 line 模拟终止动作并计数
// （mem = 协作式 no-op；spawned = kill + respawn；remote = 仅断请求）。
func (p *fakeProvider) Terminate(context.Context, string, string) (bool, error) {
	p.mu.Lock()
	p.invalidates++
	switch p.line {
	case "spawned":
		p.killed = true
	case "remote":
		p.disconnected = true
	}
	err := p.invErr
	rebuilt := p.rebuilt
	p.mu.Unlock()
	if err != nil {
		return false, err
	}
	return rebuilt, nil
}

// Invalidate 保留（监控/重建路径仍用）；委托 Terminate 共用计数（既有 invalidateCount() 语义不变）。
func (p *fakeProvider) Invalidate(ctx context.Context) (bool, error) {
	return p.Terminate(ctx, "", "")
}

func (p *fakeProvider) Close() error { return nil }

func (p *fakeProvider) callCount(tool string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[tool]
}

func (p *fakeProvider) invalidateCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.invalidates
}

// terminationAction 返回取消时实际执行的终止动作（供配置⑤ 用例按执行线断言）。
func (p *fakeProvider) terminationAction() (killed, disconnected bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killed, p.disconnected
}

// ─── 装配 ─────────────────────────────────────────────

func newTestGW(t *testing.T, callTimeout time.Duration) (*testTransport, *Gateway) {
	t.Helper()
	tr := newTestTransport()
	g, err := New(Params{Transport: tr, Hooks: tr.Hooks(), CallTimeout: callTimeout, MaxTasks: 8, Logf: t.Logf})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := g.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = g.Stop(context.Background())
		_ = tr.Close()
	})
	return tr, g
}

// addFakeProvider 把 fake provider 注册进 registry（工具暴露名 = <id>_<name>）。
func addFakeProvider(t *testing.T, g *Gateway, p *fakeProvider, toolNames ...string) {
	t.Helper()
	p.tools = nil
	for _, n := range toolNames {
		p.tools = append(p.tools, &mcp.Tool{Name: n, Description: n, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}})
	}
	ps := &providerState{
		key:    provKey("proxied", scopeGlobal, p.id),
		entry:  &ServerEntry{ID: p.id, Name: p.id, Enabled: true, Origin: p.origin},
		prov:   p,
		status: "connected",
		cb:     newBreaker(1, 30*time.Second, false), // 阈值=1，便于断言“超时不计失败”
		scope:  scopeGlobal,
	}
	if err := g.reg.registerProvider(ps, p.tools, ""); err != nil {
		t.Fatalf("register fake provider: %v", err)
	}
}

// setToolMeta 覆盖已注册工具的 _meta（测试需按用例设 async/timeout）。
func setToolMeta(t *testing.T, g *Gateway, exposedName string, meta map[string]any) {
	t.Helper()
	rt, ok := g.reg.find(exposedName)
	if !ok {
		t.Fatalf("tool %s not found", exposedName)
	}
	rt.Tool.Meta = meta
}

// ─── 总线辅助 ──────────────────────────────────────────

func gwSubj(method string) string { return "mcp-" + strings.ReplaceAll(method, "/", "-") }

func gwCall(t *testing.T, tr *testTransport, method string, payload map[string]any) map[string]any {
	t.Helper()
	if method == "tools/call" {
		if _, ok := payload["instance_id"]; !ok {
			payload["instance_id"] = "ins-test"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := tr.Call(ctx, Op(gwSubj(method)), mustJSON(t, payload))
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// gwCallErr 返回方法错误（不 Fatal）。
func gwCallErr(tr *testTransport, method string, payload map[string]any) error {
	if method == "tools/call" {
		if _, ok := payload["instance_id"]; !ok {
			payload["instance_id"] = "ins-test"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tr.Call(ctx, Op(gwSubj(method)), raw)
	return err
}

// gwCallAsync 在独立 goroutine 发起调用（用于会阻塞的 tools/call），返回结果通道。
type gwOutcome struct {
	res map[string]any
	err error
}

func gwCallAsync(tr *testTransport, method string, payload map[string]any) <-chan gwOutcome {
	if method == "tools/call" {
		if _, ok := payload["instance_id"]; !ok {
			payload["instance_id"] = "ins-test"
		}
	}
	ch := make(chan gwOutcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		raw, err := json.Marshal(payload)
		if err != nil {
			ch <- gwOutcome{err: err}
			return
		}
		out, err := tr.Call(ctx, Op(gwSubj(method)), raw)
		var res map[string]any
		if len(out) > 0 {
			_ = json.Unmarshal(out, &res)
		}
		ch <- gwOutcome{res: res, err: err}
	}()
	return ch
}

// mustJSON 序列化测试载荷（失败即 Fatal）。
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return raw
}

func gwText(res map[string]any) string {
	if content, ok := res["content"].([]any); ok && len(content) > 0 {
		if c, ok := content[0].(map[string]any); ok {
			if text, ok := c["text"].(string); ok {
				return text
			}
		}
	}
	return ""
}

func gwPendingTaskID(t *testing.T, res map[string]any) string {
	t.Helper()
	if sc, ok := res["structuredContent"].(map[string]any); ok {
		if id, ok := sc["task_id"].(string); ok && id != "" {
			return id
		}
	}
	t.Fatalf("result not pending: %v", res)
	return ""
}

// subTimeout 订阅「工具超时待裁决」出站通知。
func subTimeout(t *testing.T, tr *testTransport) chan map[string]any {
	t.Helper()
	ch := make(chan map[string]any, 8)
	tr.on(eventToolsTimeout, func(m map[string]any) { ch <- m })
	return ch
}

// waitTimeoutEvent 等待一条 mcp-tools-timeout。
func waitTimeoutEvent(t *testing.T, ch chan map[string]any) map[string]any {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(5 * time.Second):
		t.Fatalf("no mcp-tools-timeout within 5s")
	}
	return nil
}

// strList 归一 options 取值：执行池快照内为 []string（经 MQ 序列化后为 []any）——测试两种形态通用。
func strList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// poolStatus 读执行池任务状态快照（取代已移除的 `tasks/status` 方法面；白盒测试专用）。
// 2026-09-19（缺口 2）：执行池按 instance 分桶 → 测试辅助跨桶直取（gw task id 全局唯一）。
func poolStatus(t *testing.T, g *Gateway, taskID string) map[string]any {
	t.Helper()
	g.tm.mu.Lock()
	defer g.tm.mu.Unlock()
	for _, b := range g.tm.execs {
		if tk, ok := b[taskID]; ok {
			return taskStatusMap(tk)
		}
	}
	t.Fatalf("task %s not found in exec pool", taskID)
	return nil
}

// poolResult 读执行池任务结果文本（取代已移除的 `tasks/result` 方法面；白盒测试专用）。
func poolResult(t *testing.T, g *Gateway, taskID string) string {
	t.Helper()
	g.tm.mu.Lock()
	defer g.tm.mu.Unlock()
	var tk *ExecTask
	for _, b := range g.tm.execs {
		if cand, ok := b[taskID]; ok {
			tk = cand
			break
		}
	}
	if tk == nil || tk.Result == nil {
		t.Fatalf("task %s 无结果（found=%v）", taskID, tk != nil)
	}
	for _, c := range tk.Result.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

// awaitTerminal 轮询**执行池**直到终态（取代已移除的 `tasks/status` 轮询）。
func awaitTerminal(t *testing.T, g *Gateway, taskID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if res := tryPoolStatus(g, taskID); res != nil {
			if st, _ := res["state"].(string); st == "done" || st == "error" || st == "cancelled" {
				return res
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s not terminal within 5s", taskID)
	return nil
}

// tryPoolStatus 跨桶取任务状态快照（未命中 → nil；测试辅助，不 Fatal）。
func tryPoolStatus(g *Gateway, taskID string) map[string]any {
	g.tm.mu.Lock()
	defer g.tm.mu.Unlock()
	for _, b := range g.tm.execs {
		if tk, ok := b[taskID]; ok {
			return taskStatusMap(tk)
		}
	}
	return nil
}

// ─── 用例 ─────────────────────────────────────────────

// TestTimeoutZeroMeansNoLimit：工具 `_meta.timeout = 0`（= 无上限）→ **不设超时/裁决点**，
// 即使远超 CallTimeout 也不发 mcp-tools-timeout（永远等，用户可取消）；放行上游后交付结果
// （用户口径 2026-09-27：0/-1 = 无上限；未声明 = 回落全局）。
func TestTimeoutZeroMeansNoLimit(t *testing.T) {
	bus, g := newTestGW(t, 300*time.Millisecond) // CallTimeout 小 → 若无上限未生效会很快发裁决
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": float64(0)})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-1", "tool_call_id": "call-z",
	})
	select {
	case ev := <-evCh:
		t.Fatalf("timeout=0（无上限）不应发裁决，却收到: %v", ev)
	case <-time.After(900 * time.Millisecond): // 远超 CallTimeout=300ms
	}
	close(fk.release) // 放行上游
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if got := gwText(o.res); got != "done:slow" {
			t.Fatalf("无上限调用应交付结果, got %q（res=%v）", got, o.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("无上限调用未返回")
	}
	if n := fk.callCount("slow"); n != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", n)
	}
}

// TestTimeoutNoLimitAbsoluteNotOverridable：工具 `_meta.timeout = 0`（= 无上限）**绝对优先、不可被
// 覆盖** —— 即便调用级 `arguments.timeout = 5`（正数）也不得覆盖 → **不设超时点、不发
// mcp-tools-timeout**，阻塞至完成（用户口径 2026-09-27：「无上限」必须是绝对的）。
func TestTimeoutNoLimitAbsoluteNotOverridable(t *testing.T) {
	bus, g := newTestGW(t, 300*time.Millisecond) // CallTimeout 小 → 若无上限未生效会很快发裁决
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": float64(0)})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-1", "tool_call_id": "call-ov",
		"arguments": map[string]any{"timeout": float64(5)}, // 调用级正数：不得覆盖无上限
	})
	select {
	case ev := <-evCh:
		t.Fatalf("工具 timeout=0（无上限）不应被调用级 timeout=5 覆盖，却收到裁决: %v", ev)
	case <-time.After(900 * time.Millisecond): // 远超 CallTimeout=300ms
	}
	close(fk.release) // 放行上游
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if got := gwText(o.res); got != "done:slow" {
			t.Fatalf("无上限调用应交付结果, got %q（res=%v）", got, o.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("无上限调用未返回")
	}
	if n := fk.callCount("slow"); n != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", n)
	}
}

// TestTimeoutPositiveCallLevelOverridesToolMeta：执行硬上限优先级 —— 工具
// `_meta.timeout = 60` + 调用级 `arguments.timeout = 0.2` → 取调用级 0.2（最高）。
// sync 模式下到时取消并返回超时错误（-32000）；不发 mcp-tools-timeout。
func TestTimeoutPositiveCallLevelOverridesToolMeta(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": float64(60)})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-1", "tool_call_id": "call-pos",
		"arguments": map[string]any{"timeout": float64(0.2)},
	})
	select {
	case o := <-out:
		if o.err == nil {
			t.Fatalf("调用级 timeout=0.2 应到时取消并返回超时错误，got res=%v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("调用级 timeout=0.2 未生效（调用未返回）")
	}
	select {
	case ev := <-evCh:
		t.Fatalf("sync 硬上限取消不应发 mcp-tools-timeout，却收到: %v", ev)
	case <-time.After(200 * time.Millisecond):
	}
	if st := awaitTerminal(t, g, soleTaskID(t, g)); st["state"] != "cancelled" {
		t.Fatalf("硬上限取消后任务 state = %v, want cancelled", st["state"])
	}
}

// TestSyncHardLimitCancels：仅同步（sync）+ 执行硬上限 0.1s → 到时取消并返回超时错误
// （-32000），**不发** mcp-tools-timeout；终态 cancelled（上游只调用一次）。
func TestSyncHardLimitCancels(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": 0.1})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-1", "tool_call_id": "call-1",
	})
	select {
	case o := <-out:
		if o.err == nil {
			t.Fatalf("sync 到执行硬上限应返回超时错误，got res=%v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sync 到执行硬上限后调用未返回")
	}
	select {
	case ev := <-evCh:
		t.Fatalf("sync 硬上限取消不应发 mcp-tools-timeout，却收到: %v", ev)
	case <-time.After(200 * time.Millisecond):
	}
	if st := awaitTerminal(t, g, soleTaskID(t, g)); st["state"] != "cancelled" {
		t.Fatalf("硬上限取消后任务 state = %v, want cancelled", st["state"])
	}
	if n := fk.callCount("slow"); n != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", n)
	}
}

// TestManualThresholdKeepsRunningInPool：manual 到阈值 → 继续同步等待（只发可转异步通知）；
// 任务仍 running，转异步后解绑（detach 成功）。
func TestManualThresholdKeepsRunningInPool(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "fk_slow", "tool_call_id": "call-aw"})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	if ev["blocking"] != true || ev["mode"] != "manual" {
		t.Fatalf("manual 阈值事件应为 blocking=true/mode=manual: %v", ev)
	}

	st := poolStatus(t, g, taskID)
	if st["state"] != "running" {
		t.Fatalf("池快照 state = %v, want running", st["state"])
	}

	// 转异步（detach）→ 原调用返回 pending。
	if _, err := g.DetachExec("ins-test", "call-aw"); err != nil {
		t.Fatalf("DetachExec: %v", err)
	}
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if got := gwPendingTaskID(t, o.res); got != taskID {
			t.Fatalf("detach 后应返回 pending %q (res=%v)", taskID, o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("detach 后原调用未返回 pending")
	}
	close(fk.release)
}

// TestManualTimeoutDetach：manual 到超时点 → 发 mcp-tools-timeout（blocking=true,
// options=[detach,cancel]）但**原调用继续阻塞**；detach → 原调用返回 pending，
// 任务后台完成并经 mcp-tasks-report 回报。
func TestManualTimeoutDetach(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "srv")
	setToolMeta(t, g, "fk_srv", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)

	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_srv", "tool_call_id": "call-manual",
	})
	ev := waitTimeoutEvent(t, evCh)
	opts, _ := ev["options"].([]any)
	if len(opts) != 2 || opts[0] != "detach" || opts[1] != "cancel" {
		t.Fatalf("manual options = %v, want [detach,cancel]", ev["options"])
	}
	if ev["blocking"] != true {
		t.Fatalf("manual 阈值事件 blocking 应为 true: %v", ev)
	}
	taskID, _ := ev["task_id"].(string)

	// 阈值后仍在同步等待（不得提前返回）。
	select {
	case o := <-out:
		t.Fatalf("manual 到阈值后不应返回，却收到: %v", o.res)
	case <-time.After(250 * time.Millisecond):
	}
	st0 := poolStatus(t, g, taskID)
	if st0["state"] != "running" {
		t.Fatalf("阈值后 state = %v, want running", st0["state"])
	}

	// 转后台（2026-09-18：`tools/background` 方法面移除 → 进程内 DetachExec）
	bgTaskID, err := g.DetachExec("ins-test", "call-manual")
	if err != nil {
		t.Fatalf("DetachExec: %v", err)
	}
	if bgTaskID != taskID {
		t.Fatalf("DetachExec task_id = %q, want %q", bgTaskID, taskID)
	}
	select {
	case out := <-out:
		if out.err != nil {
			t.Fatalf("call err: %v", out.err)
		}
		if got := gwPendingTaskID(t, out.res); got != taskID {
			t.Fatalf("detach 后应返回 pending %q (res=%v)", taskID, out.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("detach 后同步调用未返回 pending")
	}
	close(fk.release)
	st := awaitTerminal(t, g, taskID)
	if st["state"] != "done" {
		t.Fatalf("后台任务 state = %v, want done", st["state"])
	}
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" {
			t.Fatalf("report = %v, want task_id=%s state=done", r, taskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no mcp-tasks-report within 3s")
	}
	if n := fk.callCount("srv"); n != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", n)
	}
}

// TestManualThresholdCancel：manual 到阈值 → 原调用仍阻塞；cancel（进程内 CancelExec）
// → 任务 cancelled 终态 + 原调用返回 cancelled + provider 被作废/重建（Invalidate 一次）。
func TestManualThresholdCancel(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "fk_slow", "tool_call_id": "call-cancel"})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	// 阈值后仍在等待，取消才唤醒。
	select {
	case o := <-out:
		t.Fatalf("manual 到阈值后不应返回，却收到: %v", o.res)
	case <-time.After(200 * time.Millisecond):
	}

	// 取消（2026-09-18：`tasks/cancel` 方法面移除 → 进程内 CancelExec）
	ok, err := g.CancelExec("ins-test", taskID)
	if err != nil || !ok {
		t.Fatalf("CancelExec: ok=%v err=%v", ok, err)
	}
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if o.res["isError"] != true {
			t.Fatalf("取消后同步调用应 isError: %v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后原调用未返回")
	}
	if st := awaitTerminal(t, g, taskID); st["state"] != "cancelled" {
		t.Fatalf("task state = %v, want cancelled", st["state"])
	}
	if n := fk.invalidateCount(); n != 1 {
		t.Fatalf("provider Invalidate 次数 = %d, want 1", n)
	}
}

// TestManualThresholdCancelReports：manual 到阈值 → 原调用仍阻塞；用户取消 → 原调用返回
// cancelled，且 mcp-tasks-report{state:cancelled, tool_call_id} 恰好一次。
func TestManualThresholdCancelReports(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)

	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-rc", "session": "s-rc", "turn": "t-rc",
		"tool_call_id": "call-rc",
	})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	select {
	case o := <-out:
		t.Fatalf("manual 到阈值后不应返回，却收到: %v", o.res)
	case <-time.After(200 * time.Millisecond):
	}
	if ok, err := g.CancelExec("ins-rc", taskID); err != nil || !ok {
		t.Fatalf("CancelExec: ok=%v err=%v", ok, err)
	}
	// 原调用交付取消结果。
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if sc, _ := o.res["structuredContent"].(map[string]any); sc == nil || sc["status"] != "cancelled" {
			t.Fatalf("取消后应带 structuredContent.status=cancelled: %v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后原调用未返回")
	}
	// 回报：state=cancelled + tool_call_id
	select {
	case r := <-reportCh:
		if r["state"] != "cancelled" {
			t.Fatalf("report.state = %v, want cancelled (%v)", r["state"], r)
		}
		if r["tool_call_id"] != "call-rc" {
			t.Fatalf("report.tool_call_id = %v, want call-rc (%v)", r["tool_call_id"], r)
		}
		if r["task_id"] != taskID || r["instance_id"] != "ins-rc" {
			t.Fatalf("report 标识不符: %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no mcp-tasks-report within 3s")
	}
	// ③ 仅回报一次
	select {
	case r := <-reportCh:
		t.Fatalf("取消终态不应重复回报: %v", r)
	case <-time.After(500 * time.Millisecond):
	}
}

// TestDetachedTaskCancelable：detached（后台）任务仍可被 CancelExec 取消（用户硬约束）。
func TestDetachedTaskCancelable(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "bg")
	setToolMeta(t, g, "fk_bg", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "fk_bg", "tool_call_id": "call-bg"})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	// detach → 转后台
	if bgTaskID, err := g.DetachExec("ins-test", "call-bg"); err != nil || bgTaskID != taskID {
		t.Fatalf("DetachExec: task=%q err=%v（want %q）", bgTaskID, err, taskID)
	}
	select {
	case <-out:
	case <-time.After(5 * time.Second):
		t.Fatalf("detach 后同步调用未返回")
	}
	// 后台运行中取消
	if ok, err := g.CancelExec("ins-test", taskID); err != nil || !ok {
		t.Fatalf("后台任务 CancelExec: ok=%v err=%v", ok, err)
	}
	if st := awaitTerminal(t, g, taskID); st["state"] != "cancelled" {
		t.Fatalf("后台任务 state = %v, want cancelled", st["state"])
	}
	if n := fk.invalidateCount(); n != 1 {
		t.Fatalf("后台取消后 provider Invalidate 次数 = %d, want 1", n)
	}
}

// TestAutoThresholdNoRerun：auto 到 async-threshold → 只调用上游一次（任务转移，不重跑）；
// 结果经后台任务交付。
func TestAutoThresholdNoRerun(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "auto")
	setToolMeta(t, g, "fk_auto", map[string]any{"async": "auto", "async-threshold": 0.1})

	res := gwCall(t, bus, "tools/call", map[string]any{"name": "fk_auto", "tool_call_id": "call-auto"})
	taskID := gwPendingTaskID(t, res)
	if n := fk.callCount("auto"); n != 1 {
		t.Fatalf("auto 转后台时上游调用次数 = %d, want 1（不得重跑）", n)
	}
	close(fk.release)
	st := awaitTerminal(t, g, taskID)
	if st["state"] != "done" {
		t.Fatalf("auto 后台任务 state = %v, want done", st["state"])
	}
	if n := fk.callCount("auto"); n != 1 {
		t.Fatalf("auto 完成后上游调用次数 = %d, want 1（不重跑）", n)
	}
	if got := poolResult(t, g, taskID); got != "done:auto" {
		t.Fatalf("auto 后台结果 = %q, want done:auto", got)
	}
}

// TestTimeoutNotCountedAsBreakerFailure：到转异步阈值（未失败）不计熔断失败（慢 ≠ 坏）。
func TestTimeoutNotCountedAsBreakerFailure(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	ps, _ := g.reg.provider(provKey("proxied", scopeGlobal, "fk"))
	if ps.cb.threshold != 1 {
		t.Fatalf("测试前提：熔断阈值应为 1，got %d", ps.cb.threshold)
	}
	evCh := subTimeout(t, bus)
	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "fk_slow", "tool_call_id": "call-to"})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)

	if st := ps.cb.stateName(); st != "closed" {
		t.Fatalf("到阈值后熔断器应为 closed（超时不计失败），got %s", st)
	}
	// 收尾：detach 转后台，验证正常完成仍 closed
	if _, err := g.DetachExec("ins-test", "call-to"); err != nil {
		t.Fatalf("DetachExec: %v", err)
	}
	<-out
	close(fk.release)
	if st := awaitTerminal(t, g, taskID); st["state"] != "done" {
		t.Fatalf("后台任务 state = %v, want done", st["state"])
	}
	if st := ps.cb.stateName(); st != "closed" {
		t.Fatalf("完成后熔断器应为 closed，got %s", st)
	}
}

// TestThirdPartyDefaultAuto：第三方（Origin=user）工具未声明 async → 缺省 auto；
// 到 async-threshold 自动转后台。调用级 async=async 可覆盖。
func TestThirdPartyDefaultAuto(t *testing.T) {
	bus, g := newTestGW(t, 300*time.Millisecond)
	fk := newFakeProvider("ext", OriginUser)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "ext_slow", map[string]any{"async-threshold": 0.1})
	evCh := subTimeout(t, bus)

	// 缺省 auto：到阈值自动转后台 → pending（不发 mcp-tools-timeout）。
	out := gwCallAsync(bus, "tools/call", map[string]any{"name": "ext_slow", "tool_call_id": "call-ext"})
	var res map[string]any
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		res = o.res
	case <-time.After(2 * time.Second):
		t.Fatal("第三方缺省 auto 到阈值未返回 pending")
	}
	taskID := gwPendingTaskID(t, res)
	select {
	case ev := <-evCh:
		t.Fatalf("auto 自动转后台不应发 mcp-tools-timeout，却收到: %v", ev)
	case <-time.After(200 * time.Millisecond):
	}
	close(fk.release)
	if st := awaitTerminal(t, g, taskID); st["state"] != "done" {
		t.Fatalf("后台任务 state = %v, want done", st["state"])
	}

	// 调用级 async=async → 立即 pending
	fk2 := newFakeProvider("ext2", OriginUser)
	addFakeProvider(t, g, fk2, "slow")
	res2 := gwCall(t, bus, "tools/call", map[string]any{
		"name": "ext2_slow", "tool_call_id": "call-ext-2", "arguments": map[string]any{"async": "async"},
	})
	taskID2 := gwPendingTaskID(t, res2)
	close(fk2.release)
	if st := awaitTerminal(t, g, taskID2); st["state"] != "done" {
		t.Fatalf("调用级覆盖后任务 state = %v, want done", st["state"])
	}
}

// TestContractNeverOverridableByCallAlways（INBOX Q1，2026-10-18）：契约显式 async=sync
// **可被调用级 `async=async` 覆盖** → 立即 pending（不再等超时裁决）——中途插话要求
// 执行层全量强制异步，否则插话不成立。
func TestContractNeverOverridableByCallAlways(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	// 契约显式 sync（builtin，非第三方缺省）
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "fk_slow", "tool_call_id": "call-lock", "arguments": map[string]any{"async": "async"},
	})
	taskID := gwPendingTaskID(t, res)
	close(fk.release)
	if st := awaitTerminal(t, g, taskID); st["state"] != "done" {
		t.Fatalf("调用级 async 覆盖后任务 state = %v, want done", st["state"])
	}
}

// ─── 执行硬上限（gateway 计时取消）───

// TestHardTimeoutPerLine：执行硬上限（sync 模式 `_meta.timeout = 0.1`）→ 到时取消并按**执行线**
// 下达终止动作（决策 42 §2 (241)/(242)）：
//   - 类⑤ 内嵌 mcp-server 执行器（in-memory）→ **协作式** no-op（真停在执行体侧，见 B3）；
//   - 类⑥ stdio / 类⑦ http spawned / 类⑨ sse spawned → **强语义** kill + respawn；
//   - 类⑧ http / 类⑩ sse **纯远程** → **仅断请求**（「尽力」，不能杀对端进程）。
//
// 返回超时错误（-32000）、**不发** mcp-tools-timeout；任务终态 cancelled；上游仅调用一次。
func TestHardTimeoutPerLine(t *testing.T) {
	cases := []struct {
		name        string
		line        string // mem / spawned / remote
		wantKilled  bool
		wantDisconn bool
	}{
		{"类⑤ 内嵌 mcp-server 执行器（in-memory 协作式）", "mem", false, false},
		{"类⑥ stdio spawned（强：kill+respawn）", "spawned", true, false},
		{"类⑦ http spawned（强）", "spawned", true, false},
		{"类⑨ sse spawned（强）", "spawned", true, false},
		{"类⑧ http 纯远程（尽力：仅断请求）", "remote", false, true},
		{"类⑩ sse 纯远程（尽力）", "remote", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bus, g := newTestGW(t, 5*time.Second)
			fk := newFakeProvider("fk", OriginBuiltin)
			fk.line = tc.line
			addFakeProvider(t, g, fk, "slow")
			setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": 0.1})
			evCh := subTimeout(t, bus)

			// **无任何用户动作**：到 0.1s 自动取消 → 调用返回超时错误。
			out := gwCallAsync(bus, "tools/call", map[string]any{
				"name": "fk_slow", "instance_id": "ins-ht", "tool_call_id": "call-ht",
			})
			select {
			case o := <-out:
				if o.err == nil {
					t.Fatalf("执行硬上限应返回超时错误，got res=%v", o.res)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("执行硬上限未在到点取消（调用未返回）")
			}
			// 硬上限 = 取消（非裁决）→ **不发** mcp-tools-timeout。
			select {
			case ev := <-evCh:
				t.Fatalf("执行硬上限不应发 mcp-tools-timeout，却收到: %v", ev)
			case <-time.After(300 * time.Millisecond):
			}

			// 任务**自动终态 cancelled**（无需 CancelExec）。
			if st := awaitTerminal(t, g, soleTaskID(t, g)); st["state"] != "cancelled" {
				t.Fatalf("执行硬上限后任务 state = %v, want cancelled", st["state"])
			}
			// 终止动作按执行线恰一次。
			if n := fk.invalidateCount(); n != 1 {
				t.Fatalf("[%s] 终止动作次数 = %d, want 1", tc.line, n)
			}
			killed, disconn := fk.terminationAction()
			if killed != tc.wantKilled || disconn != tc.wantDisconn {
				t.Fatalf("[%s] 终止动作 killed=%v disconnected=%v, want killed=%v disconnected=%v",
					tc.line, killed, disconn, tc.wantKilled, tc.wantDisconn)
			}
			if n := fk.callCount("slow"); n != 1 {
				t.Fatalf("上游调用次数 = %d, want 1（硬上限取消不重跑）", n)
			}
		})
	}
}

// TestHardTimeoutNotSetNoCancel：未声明执行硬上限（auto + async-threshold）→ 到阈值只转后台，
// **不取消**（无终止动作）；后台完成经 report 交付。
func TestHardTimeoutNotSetNoCancel(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "auto", "async-threshold": 0.1})
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "tool_call_id": "call-nohard",
	})
	var res map[string]any
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		res = o.res
	case <-time.After(2 * time.Second):
		t.Fatal("auto 到阈值应立即返回 pending")
	}
	taskID := gwPendingTaskID(t, res)
	if n := fk.invalidateCount(); n != 0 {
		t.Fatalf("未设执行硬上限不应触发终止动作，got %d", n)
	}
	close(fk.release)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" {
			t.Fatalf("report = %v, want task_id=%s state=done", r, taskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no mcp-tasks-report within 3s")
	}
}

// soleTaskID 取执行池内**唯一**任务 id（每子测试独立 GW，仅一个在飞任务）。
func soleTaskID(t *testing.T, g *Gateway) string {
	t.Helper()
	g.tm.mu.Lock()
	defer g.tm.mu.Unlock()
	for _, b := range g.tm.execs {
		for id := range b {
			return id
		}
	}
	t.Fatalf("执行池为空（无任务）")
	return ""
}

// ─── proxyProvider.Invalidate：真实 stdio 子进程 kill + respawn ───

// TestProxyProviderInvalidateRespawns：Invalidate 恒 kill + respawn → 换新子进程（pid 变化）。
// 注：runtime 为单个 token（不再 strings.Fields 切分），测试二进制路径即使含空格也能拉起。
func TestProxyProviderInvalidateRespawns(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("skip：测试二进制路径不可用（%v）", err)
	}
	p, err := newProxyProvider(&ServerEntry{
		ID: "h", Runtime: exe, Transport: "stdio", Origin: OriginBuiltin,
		// 本用例只验证 Invalidate 的 kill+respawn（单共享槽）；隔离维度关闭，避免要求 work_dir。
		Isolate: boolPtr(false),
		Env:     []string{"GATEWAY_STDIO_HELPER=1"},
	}, 5*time.Second, 0, t.Logf, nil)
	if err != nil {
		t.Fatalf("newProxyProvider: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	pid1 := callPID(t, p)
	rebuilt, err := p.Invalidate(ctx)
	if err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	if !rebuilt {
		t.Fatalf("Invalidate 应重建（rebuilt=true）")
	}
	pid2 := callPID(t, p)
	if pid1 == "" || pid2 == "" || pid1 == pid2 {
		t.Fatalf("子进程未重建：pid1=%q pid2=%q", pid1, pid2)
	}
	t.Logf("stdio 子进程重建: pid %s → %s", pid1, pid2)
}

// TestSpawnArgvPreservesSpaces：runtime+args 逐个作为 exec 参数透传，**不做任何 shell/引号解析**
// —— 含空格的可执行路径 / 参数各自保持为单个完整 argv 元素（旧 strings.Fields 会切碎）。
func TestSpawnArgvPreservesSpaces(t *testing.T) {
	e := &ServerEntry{
		ID:      "sp",
		Runtime: `C:\Program Files\X\y.exe`,
		Args:    []string{"--config", `C:\Program Files\conf\a b.json`, "-n", "hello world"},
	}
	argv, err := spawnArgv(e)
	if err != nil {
		t.Fatalf("spawnArgv: %v", err)
	}
	want := []string{`C:\Program Files\X\y.exe`, "--config", `C:\Program Files\conf\a b.json`, "-n", "hello world"}
	if len(argv) != len(want) {
		t.Fatalf("argv 长度 = %d, want %d: %#v", len(argv), len(want), argv)
	}
	for i := range want {
		if argv[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q（不得切分/去引号）", i, argv[i], want[i])
		}
	}
	// 实际构造 exec.Cmd：Args 原样保留（含空格路径不被切碎）
	cmd := exec.Command(argv[0], argv[1:]...)
	if len(cmd.Args) != len(want) {
		t.Fatalf("exec.Cmd.Args 长度 = %d, want %d: %#v", len(cmd.Args), len(want), cmd.Args)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Fatalf("exec.Cmd.Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
}

// TestCancelRespawnFailureBroadcasts：取消引发的 respawn 失败 → 发 mcp-gateway-changed
// {kind:server, name:<server>, status:"failed", reason}（I-58；instance_id = 触发实例）。
func TestCancelRespawnFailureBroadcasts(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	fk.invErr = fmt.Errorf("respawn boom")
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)
	chCh := make(chan map[string]any, 4)
	bus.on(eventMCPChanged, func(m map[string]any) { chCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-x", "tool_call_id": "call-rf",
	})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	if ok, err := g.CancelExec("ins-x", taskID); err != nil || !ok {
		t.Fatalf("CancelExec: ok=%v err=%v", ok, err)
	}
	<-out
	if n := fk.invalidateCount(); n != 1 {
		t.Fatalf("取消后 Invalidate 次数 = %d, want 1", n)
	}
	select {
	case m := <-chCh:
		if m["kind"] != "server" || m["name"] != "fk" || m["status"] != "failed" {
			t.Fatalf("mcp-gateway-changed = %v, want kind=server name=fk status=failed", m)
		}
		if m["instance_id"] != "ins-x" {
			t.Fatalf("instance_id = %v, want ins-x", m["instance_id"])
		}
		if r, _ := m["reason"].(string); r == "" {
			t.Fatalf("failed 应带 reason: %v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no mcp-gateway-changed within 3s")
	}
}

// callPID 调用 stdio helper 的 pid 工具并返回 pid 文本。
func callPID(t *testing.T, p *proxyProvider) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := p.Call(ctx, "pid", map[string]any{})
	if err != nil {
		t.Fatalf("call pid: %v", err)
	}
	if len(res.Content) == 0 {
		t.Fatalf("pid 无内容: %v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("pid 内容类型 = %T", res.Content[0])
	}
	return strings.TrimSpace(tc.Text)
}

// actualCallIDProvider 模拟「实际登记 call_id 带 #n 后缀」的 provider：
// 在调用开始即回调实际 id（执行池写入 ExecTask.CallID）。
type actualCallIDProvider struct {
	*fakeProvider
	actual string
}

func (p *actualCallIDProvider) CallWithID(ctx context.Context, tool string, args map[string]any, onRegistered func(string)) (*mcp.CallToolResult, string, error) {
	if onRegistered != nil {
		onRegistered(p.actual)
	}
	res, err := p.fakeProvider.Call(ctx, tool, args)
	return res, p.actual, err
}

// TestExecTaskCallIDUsesActualRegisteredID：provider 冲突加 `#n` 后，ExecTask.CallID 写回实际 id
// （取消阶梯 / CancelCall 用同一标识）。
func TestExecTaskCallIDUsesActualRegisteredID(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("idp", OriginBuiltin)
	fk.tools = []*mcp.Tool{{Name: "run", Description: "run", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}
	prov := &actualCallIDProvider{fakeProvider: fk, actual: "call-x#2"}
	ps := &providerState{
		key:    provKey("proxied", scopeGlobal, "idp"),
		entry:  &ServerEntry{ID: "idp", Name: "idp", Enabled: true, Origin: OriginBuiltin},
		prov:   prov,
		status: "connected",
		cb:     newBreaker(1, 30*time.Second, false),
		scope:  scopeGlobal,
	}
	if err := g.reg.registerProvider(ps, fk.tools, ""); err != nil {
		t.Fatalf("registerProvider: %v", err)
	}
	setToolMeta(t, g, "idp_run", map[string]any{"async": "async"})

	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "idp_run", "tool_call_id": "call-x",
	})
	taskID := gwPendingTaskID(t, res)
	select {
	case <-fk.started:
	case <-time.After(3 * time.Second):
		t.Fatal("async 任务未启动")
	}
	g.tm.mu.Lock()
	got := ""
	for _, b := range g.tm.execs {
		if tk, ok := b[taskID]; ok {
			got = tk.CallID
		}
	}
	g.tm.mu.Unlock()
	if got != "call-x#2" {
		t.Fatalf("ExecTask.CallID = %q，want 实际登记 id call-x#2", got)
	}
	close(fk.release)
	if st := awaitTerminal(t, g, taskID); st["state"] != "done" {
		t.Fatalf("task state = %v，want done", st["state"])
	}
}

// ─── P0：方法面错误码（非法 schema / 未知方法） ───

func TestHandleRejectsInvalidToolSchema(t *testing.T) {
	_, g := newTestGW(t, 5*time.Second)
	raw := mustJSON(t, map[string]any{
		"name": "bad", "handler_subject": "noop", "schema": `{"type":"object"`,
	})
	_, err := g.Handle(context.Background(), "tools/register", raw)
	var me *MethodError
	if !errors.As(err, &me) || me.Code != -32602 {
		t.Fatalf("非法 schema 应返回 -32602，got %v", err)
	}
	if _, ok := g.reg.find("bad"); ok {
		t.Fatalf("非法 schema 的工具不得注册")
	}
}

func TestHandleUnknownMethodReturns32601(t *testing.T) {
	_, g := newTestGW(t, 5*time.Second)
	_, err := g.Handle(context.Background(), "tools/unknown", []byte(`{}`))
	var me *MethodError
	if !errors.As(err, &me) || me.Code != -32601 {
		t.Fatalf("未知方法应返回 -32601，got %v", err)
	}
}

// ─── P0：异步回报携带完整 content + structuredContent ───

func TestReportTaskDoneCarriesFullResultShape(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	ch := make(chan map[string]any, 1)
	bus.on(eventTaskReport, func(m map[string]any) { ch <- m })

	g.reportTaskDone(&ExecTask{
		ID: "ex-full", Tool: "t", State: llmtypes.TaskStateDone,
		Result: &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "first"},
				&mcp.TextContent{Text: "second"},
			},
			StructuredContent: map[string]any{"k": "v"},
		},
	})
	select {
	case r := <-ch:
		content, ok := r["content"].([]any)
		if !ok || len(content) != 2 {
			t.Fatalf("report.content 应为完整 2 段数组，got %v", r["content"])
		}
		first, _ := content[0].(map[string]any)
		if first["text"] != "first" {
			t.Fatalf("content[0] = %v", content[0])
		}
		sc, _ := r["structuredContent"].(map[string]any)
		if sc == nil || sc["k"] != "v" {
			t.Fatalf("report.structuredContent 丢失：%v", r)
		}
		if r["resultType"] != "complete" {
			t.Fatalf("resultType = %v，want complete", r["resultType"])
		}
		if r["result_summary"] != "first" {
			t.Fatalf("result_summary = %v，want first（既有字段兼容）", r["result_summary"])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到 task report")
	}
}

// ─── 批次3：调用级旧键 _async/_timeout 退役（普通参数透传） ───

type argCaptureProvider struct {
	*fakeProvider
	mu   sync.Mutex
	last map[string]any
}

func (p *argCaptureProvider) Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	cp := make(map[string]any, len(args))
	for k, v := range args {
		cp[k] = v
	}
	p.mu.Lock()
	p.last = cp
	p.mu.Unlock()
	return p.fakeProvider.Call(ctx, tool, args)
}

func (p *argCaptureProvider) lastArgs() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// TestLegacyCallKeysPassThroughAsArgs：`_async` / `_timeout` 不再被读取/剥离，
// 作为普通工具参数原样透传（也不改变 sync 模式与执行硬上限）。
func TestLegacyCallKeysPassThroughAsArgs(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("argp", OriginBuiltin)
	fk.tools = []*mcp.Tool{{Name: "run", Description: "run", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}}
	prov := &argCaptureProvider{fakeProvider: fk}
	ps := &providerState{
		key:    provKey("proxied", scopeGlobal, "argp"),
		entry:  &ServerEntry{ID: "argp", Name: "argp", Enabled: true, Origin: OriginBuiltin},
		prov:   prov,
		status: "connected",
		cb:     newBreaker(1, 30*time.Second, false),
		scope:  scopeGlobal,
	}
	if err := g.reg.registerProvider(ps, fk.tools, ""); err != nil {
		t.Fatalf("registerProvider: %v", err)
	}
	setToolMeta(t, g, "argp_run", map[string]any{"async": "sync", "timeout": float64(0)})

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "argp_run",
		"arguments": map[string]any{
			"_async":   "async", // 旧键：不得改变 mode（仍 sync 阻塞）
			"_timeout": 0.001,   // 旧键：不得成为执行硬上限
			"x":        1,
		},
	})
	select {
	case <-fk.started:
	case <-time.After(3 * time.Second):
		t.Fatal("sync 任务未启动")
	}
	got := prov.lastArgs()
	for _, k := range []string{"_async", "_timeout", "x"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("旧键/普通参数 %q 应原样透传下游，args=%v", k, got)
		}
	}
	if got["_async"] != "async" || got["_timeout"] != 0.001 {
		t.Fatalf("旧键值被改写：%v", got)
	}
	// 仍处于 sync 等待（未被 _async 切到异步、未被 _timeout 取消）。
	select {
	case o := <-out:
		t.Fatalf("sync 调用不应在放行前返回：%v", o)
	case <-time.After(100 * time.Millisecond):
	}
	close(fk.release)
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if o.res["isError"] == true {
			t.Fatalf("_timeout 不应作为硬上限触发超时：%v", o.res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("放行后 sync 调用未返回")
	}
}

// ─── 批次3：servers/register 只接受 mcp_server 规格 ───

func TestServersRegisterRequiresMCPServerSpec(t *testing.T) {
	_, g := newTestGW(t, 5*time.Second)
	raw := mustJSON(t, map[string]any{
		"name": "legacy", "url": "http://127.0.0.1:1/mcp", "transport": "http",
	})
	_, err := g.Handle(context.Background(), "servers/register", raw)
	var me *MethodError
	if !errors.As(err, &me) || me.Code != -32602 {
		t.Fatalf("无 mcp_server 的 servers/register 应返回 -32602，got %v", err)
	}
	if _, ok := g.reg.provider(provKey("proxied", scopeGlobal, "legacy")); ok {
		t.Fatalf("非法注册不得留下 provider")
	}
}
