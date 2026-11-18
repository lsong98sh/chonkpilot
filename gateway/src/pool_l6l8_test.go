// L6 池化 / L7 取消阶梯 / L8 通知路由 / L4 协议 v1 的单元测试（2026-10-21）：
//   - 池配置解析与缺省值（纯函数）；
//   - pool_key=call：每次调用独占槽、结束即销毁（真实 stdio helper 子进程）；
//   - max_concurrent 排队超时 → error.kind=pool_timeout；
//   - CancelCall 阶梯：L0/L1 优雅结束、L2 关连接、L3 后 cascade-report（slot_killed）；
//   - progressToken=call_id 的进度路由（命中投递 / 未命中丢弃 + warn）与 elicitation 路由；
//   - structuredContent 透传（L4）。
package mcpgateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ─── 池配置解析（L6.1，纯函数）─────────────────────────

func TestServerEntryPoolConfigParseAndDefaults(t *testing.T) {
	data := []byte(strings.Join([]string{
		"mcp.alias=pooled",
		"pooled.runtime=node.exe",
		"pooled.pool_key=call",
		"pooled.max_concurrent=9",
		"pooled.grace_ms=500",
		"",
		"mcp.alias=plain",
		"plain.url=http://127.0.0.1:1/mcp",
	}, "\n"))
	entries, err := ParseServersList(data)
	if err != nil {
		t.Fatalf("ParseServersList: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	e := entries[0]
	if got := e.PoolKeyMode(); got != PoolKeyCall {
		t.Fatalf("PoolKeyMode = %q, want %q", got, PoolKeyCall)
	}
	if got := e.MaxConcurrentOrDefault(); got != 9 {
		t.Fatalf("MaxConcurrentOrDefault = %d, want 9", got)
	}
	if got := e.GraceOrDefault(); got != 500*time.Millisecond {
		t.Fatalf("GraceOrDefault = %v, want 500ms", got)
	}

	// 缺省：shared / 5 / 2000ms
	d := entries[1]
	if got := d.PoolKeyMode(); got != PoolKeyShared {
		t.Fatalf("缺省 PoolKeyMode = %q, want %q", got, PoolKeyShared)
	}
	if d.MaxConcurrentOrDefault() != defaultMaxConcurrent {
		t.Fatalf("缺省 max_concurrent = %d, want %d", d.MaxConcurrentOrDefault(), defaultMaxConcurrent)
	}
	if got := d.GraceOrDefault(); got != defaultGraceMs*time.Millisecond {
		t.Fatalf("缺省 GraceOrDefault = %v, want %dms", got, defaultGraceMs)
	}
	// 未知 pool_key → shared（安全默认）
	if got := (ServerEntry{PoolKey: "weird"}).PoolKeyMode(); got != PoolKeyShared {
		t.Fatalf("未知 pool_key 应归一 shared，got %q", got)
	}
}

// ─── pool_key=call：独占槽 + 结束即销毁（L6.3）──────────

func TestPoolKeyCallPerCallSlotDestroyedAfterCall(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("skip：测试二进制路径不可用（%v）", err)
	}
	p, err := newProxyProvider(&ServerEntry{
		ID: "callpool", Runtime: exe, Transport: "stdio", PoolKey: PoolKeyCall,
		Env: []string{"GATEWAY_STDIO_HELPER=1"},
	}, 30*time.Second, 0, t.Logf, nil)
	if err != nil {
		t.Fatalf("newProxyProvider: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	call := func(callID string) string {
		cctx, ccancel := context.WithTimeout(withCallID(context.Background(), callID), 60*time.Second)
		defer ccancel()
		res, err := p.Call(cctx, "pid", map[string]any{})
		if err != nil {
			t.Fatalf("call %s: %v", callID, err)
		}
		if len(res.Content) == 0 {
			t.Fatalf("call %s 无内容: %v", callID, res)
		}
		return strings.TrimSpace(res.Content[0].(*mcp.TextContent).Text)
	}
	pid1 := call("c-1")
	if n := callSlotCount(p); n != 0 {
		t.Fatalf("per-call 实例应在调用结束后销毁，callSlots=%d", n)
	}
	pid2 := call("c-1")
	if pid1 == pid2 {
		t.Fatalf("pool_key=call 应每次调用新建进程：%s == %s", pid1, pid2)
	}
	if n := callSlotCount(p); n != 0 {
		t.Fatalf("第二次调用后 per-call 表应仍为空，callSlots=%d", n)
	}
}

// callSlotCount 返回 per-call 独占实例数（pool_key=call）。
func callSlotCount(p *proxyProvider) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.callSlots)
}

// ─── max_concurrent 排队超时（L6.4）──────────────────────

func TestAcquireConcurrencyPoolTimeout(t *testing.T) {
	p := &proxyProvider{name: "conc", maxConcurrent: 1, queueTimeout: 30 * time.Millisecond}
	p.sem = make(chan struct{}, 1)
	p.sem <- struct{}{} // 占满配额

	_, err := p.Call(context.Background(), "t", nil)
	if got := ErrorKind(err); got != ErrKindPoolTimeout {
		t.Fatalf("排队超时 kind = %q, want %q（err=%v）", got, ErrKindPoolTimeout, err)
	}
	var ce *CallError
	if !errors.As(err, &ce) || !strings.Contains(ce.Error(), "1 concurrent") {
		t.Fatalf("pool_timeout 应带并发摘要：%v", err)
	}

	// 调用方 ctx 取消优先于排队超时
	cc, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Call(cc, "t", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx 取消应直接返回 context.Canceled，got %v", err)
	}

	// 释放配额后可正常获取
	<-p.sem
	release, err := p.acquireConcurrency(context.Background())
	if err != nil {
		t.Fatalf("释放配额后 acquire: %v", err)
	}
	release()
}

// ─── 假连接（通知/取消阶梯用例）────────────────────────

// fakeNotifyConn 是可控的下游会话：记录收到的 progressToken；tool=block 时**不可中断**
// （忽略 ctx 取消，模拟强杀前仍在跑的下游调用）；其余工具随 ctx 取消返回。
type fakeNotifyConn struct {
	mu       sync.Mutex
	started  chan string
	block    chan struct{}
	tokens   []string
	closes   int
	toolSeen []string
}

func newFakeNotifyConn() *fakeNotifyConn {
	return &fakeNotifyConn{started: make(chan string, 8), block: make(chan struct{})}
}

func (c *fakeNotifyConn) connect(context.Context) error { return nil }

func (c *fakeNotifyConn) ListTools(context.Context) ([]*mcp.Tool, error) { return nil, nil }

func (c *fakeNotifyConn) Call(ctx context.Context, tool string, _ map[string]any, _ mcp.Meta, token string) (*mcp.CallToolResult, error) {
	c.mu.Lock()
	c.tokens = append(c.tokens, token)
	c.toolSeen = append(c.toolSeen, tool)
	c.mu.Unlock()
	select {
	case c.started <- tool:
	default:
	}
	ok := func() (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	}
	if tool == "block" {
		<-c.block // 不可中断：只能靠进程树终止
		return ok()
	}
	select {
	case <-c.block:
		return ok()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *fakeNotifyConn) Close() error {
	c.mu.Lock()
	c.closes++
	c.mu.Unlock()
	return nil
}

func (c *fakeNotifyConn) lastToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tokens) == 0 {
		return ""
	}
	return c.tokens[len(c.tokens)-1]
}

// closesCount 返回 Close 调用次数（L2 断言用；加锁避免 -race）。
func (c *fakeNotifyConn) closesCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closes
}

// newFakeConnProvider 组装一个只连假连接的单 server provider（isolate=false → 全调用走共享槽）。
func newFakeConnProvider(conn providerConn, handlers NotifyHandlers, logf func(string, ...any)) *proxyProvider {
	p := &proxyProvider{
		name: "fake", kind: "proxied", entry: &ServerEntry{ID: "fake"},
		logf: logf, handlers: handlers, grace: 100 * time.Millisecond,
		calls: map[string]*inflightCall{}, keys: map[string]*keyPool{},
		callSlots: map[string]*connSlot{}, stopCh: make(chan struct{}),
	}
	p.sem = make(chan struct{}, defaultMaxConcurrent)
	s := &connSlot{conn: conn}
	s.touch()
	s.gen = p.genSeq.Add(1)
	p.shared.Store(s)
	return p
}

func waitStarted(t *testing.T, c *fakeNotifyConn, tool string) {
	t.Helper()
	select {
	case got := <-c.started:
		if got != tool {
			t.Fatalf("started tool = %q, want %q", got, tool)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("等待 %q 调用启动超时", tool)
	}
}

// ─── L8：progressToken = call_id 路由 ───────────────────

func TestProgressRoutesByCallID(t *testing.T) {
	conn := newFakeNotifyConn()
	var mu sync.Mutex
	var events []ProgressEvent
	var logs []string
	p := newFakeConnProvider(conn,
		NotifyHandlers{Progress: func(ev ProgressEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}},
		func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		})

	done := make(chan error, 1)
	go func() {
		_, err := p.Call(withCallID(context.Background(), "call-abc"), "pid", map[string]any{})
		done <- err
	}()
	waitStarted(t, conn, "pid")
	if got := conn.lastToken(); got != "call-abc" {
		t.Fatalf("下游收到的 progressToken = %q, want call_id=call-abc", got)
	}

	// 命中 token → 投递给该调用
	p.routeProgress("call-abc", &mcp.ProgressNotificationParams{Progress: 3, Total: 10, Message: "halfway"})
	mu.Lock()
	if len(events) != 1 || events[0].CallID != "call-abc" || events[0].Tool != "pid" || events[0].Progress != 3 {
		mu.Unlock()
		t.Fatalf("progress 未按 call_id 归位：%v", events)
	}
	mu.Unlock()

	// 未命中 token → 丢弃 + warn（不猜、不广播）
	p.routeProgress("call-unknown", &mcp.ProgressNotificationParams{Progress: 1})
	mu.Lock()
	if len(events) != 1 {
		mu.Unlock()
		t.Fatalf("未命中 token 不应投递，events=%d", len(events))
	}
	var warned bool
	for _, l := range logs {
		if strings.Contains(l, "call-unknown") && strings.Contains(l, "dropped") {
			warned = true
		}
	}
	mu.Unlock()
	if !warned {
		t.Fatalf("未命中 token 应 warn 丢弃：%v", logs)
	}

	close(conn.block)
	if err := <-done; err != nil {
		t.Fatalf("调用应成功返回：%v", err)
	}
	// 调用结束后再投递 → 未登记 → 丢弃
	p.routeProgress("call-abc", &mcp.ProgressNotificationParams{Progress: 2})
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("调用结束后 progress 不应投递，events=%d", len(events))
	}
}

// ─── L8：elicitation 路由 ───────────────────────────────

func TestElicitRoutesByCallID(t *testing.T) {
	conn := newFakeNotifyConn()
	var got string
	p := newFakeConnProvider(conn, NotifyHandlers{Elicit: func(callID string, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		got = callID
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"answer": req.Params.Message}}, nil
	}}, nil)

	// 已登记 call_id → 归位
	infl := &inflightCall{callID: "call-e", done: make(chan struct{})}
	p.calls["call-e"] = infl
	res, err := p.routeElicit("call-e", &mcp.ElicitRequest{Params: &mcp.ElicitParams{Message: "q"}})
	if err != nil || got != "call-e" || res.Action != "accept" || res.Content["answer"] != "q" {
		t.Fatalf("elicitation 未按 call_id 归位：got=%q res=%+v err=%v", got, res, err)
	}

	// 未登记 token → 仍投递（不伪造）但不绑定
	got = ""
	if _, err := p.routeElicit("call-x", &mcp.ElicitRequest{Params: &mcp.ElicitParams{Message: "q2"}}); err != nil {
		t.Fatalf("未登记 token 应仍投递：%v", err)
	}
	if got != "call-x" {
		t.Fatalf("未登记 token 应以原 token 投递（不猜），got %q", got)
	}

	// 未注入回调 → 明确不支持（且 clientOptions 不注册 handler、不声明能力）
	noHooks := newFakeConnProvider(conn, NotifyHandlers{}, nil)
	if _, err := noHooks.routeElicit("", &mcp.ElicitRequest{Params: &mcp.ElicitParams{}}); err == nil {
		t.Fatalf("未注入 Elicit 回调时应返回不支持错误")
	}
	if opts := clientOptions(nil); opts != nil {
		t.Fatalf("clientHooks=nil 时不应注册任何通知 handler，got %+v", opts)
	}
}

// ─── L7：取消阶梯 ───────────────────────────────────────

// TestCancelCallEscalatesWhenPeerReplyMissing（D-68）：对端不响应取消时必须继续走到
// L2 关连接 + 收口——**不能**因为「ctx 取消后本地调用立刻返回」就在 L1 判优雅结束
// （go-sdk 的 Await 在 ctx 撤销时直接返回 ctx.Err()，服务端可能仍在跑）。
func TestCancelCallEscalatesWhenPeerReplyMissing(t *testing.T) {
	conn := newFakeNotifyConn()
	p := newFakeConnProvider(conn, NotifyHandlers{}, nil)

	done := make(chan error, 1)
	go func() {
		_, err := p.Call(withCallID(context.Background(), "call-g"), "pid", map[string]any{})
		done <- err
	}()
	waitStarted(t, conn, "pid")

	rep, err := p.CancelCall(context.Background(), "call-g", 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CancelCall: %v", err)
	}
	if rep.Graceful {
		t.Fatalf("本地中止不是对端应答，不得判 L1 优雅结束：%+v", rep)
	}
	if !rep.ConnClosed {
		t.Fatalf("宽限到点应执行 L2 关连接：%+v", rep)
	}
	if rep.Killed {
		t.Fatalf("假连接无网关侧进程，不应伪造 L3 kill：%+v", rep)
	}
	if len(rep.Cascaded) != 0 {
		t.Fatalf("无同槽并发调用，不应有 cascade：%+v", rep.Cascaded)
	}
	if n := conn.closesCount(); n == 0 {
		t.Fatalf("L2 应关闭该槽连接，closes=%d", n)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("被取消调用应返回 context.Canceled，got %v", err)
	}
	// 幂等：未登记 call_id 无动作
	if rep2, err := p.CancelCall(context.Background(), "call-g", time.Second); err != nil || rep2.Graceful || rep2.ConnClosed {
		t.Fatalf("已收口调用的取消应幂等无动作：%+v err=%v", rep2, err)
	}
}

func TestCancelCallCascadeReportsSlotKilled(t *testing.T) {
	conn := newFakeNotifyConn()
	var mu sync.Mutex
	var logs []string
	p := newFakeConnProvider(conn, NotifyHandlers{}, func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	})

	mainDone := make(chan error, 1)
	victimDone := make(chan error, 1)
	go func() {
		_, err := p.Call(withCallID(context.Background(), "call-main"), "block", map[string]any{})
		mainDone <- err
	}()
	waitStarted(t, conn, "block")
	go func() {
		_, err := p.Call(withCallID(context.Background(), "call-victim"), "pid", map[string]any{})
		victimDone <- err
	}()
	waitStarted(t, conn, "pid")

	// L1 宽限 50ms（主调用不可中断）→ L2 关连接 → L3（无进程可杀）→ cascade-report
	rep, err := p.CancelCall(context.Background(), "call-main", 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CancelCall: %v", err)
	}
	if rep.Graceful {
		t.Fatalf("不可中断调用不应记 graceful：%+v", rep)
	}
	if !rep.ConnClosed {
		t.Fatalf("应执行 L2 关连接：%+v", rep)
	}
	if rep.Killed {
		t.Fatalf("无网关侧进程（假连接）不应伪造 L3 kill：%+v", rep)
	}
	if len(rep.Cascaded) != 1 || rep.Cascaded[0] != "call-victim" {
		t.Fatalf("cascade-report 应列出同槽受影响 call_id：%+v", rep.Cascaded)
	}
	if conn.closesCount() == 0 {
		t.Fatalf("L2 应关闭该槽连接")
	}

	// 连带被打断的调用以 slot_killed 结束并附受影响 call_id 列表（不假装干净）
	err = <-victimDone
	if got := ErrorKind(err); got != ErrKindSlotKilled {
		t.Fatalf("连带调用 kind = %q, want %q（err=%v）", got, ErrKindSlotKilled, err)
	}
	var ce *CallError
	if !errors.As(err, &ce) || len(ce.CallIDs) != 1 || ce.CallIDs[0] != "call-victim" {
		t.Fatalf("slot_killed 应附受影响 call_id：%+v", ce)
	}
	mu.Lock()
	var warned bool
	for _, l := range logs {
		if strings.Contains(l, "cascade") {
			warned = true
		}
	}
	mu.Unlock()
	if !warned {
		t.Fatalf("连带取消应 warn 报告：%v", logs)
	}

	close(conn.block) // 释放不可中断的主调用
	if err := <-mainDone; err != nil {
		t.Fatalf("主调用最终应正常返回：%v", err)
	}
}

// waitCallInFlight 等某 call_id 登记为在飞调用（10ms 轮询；测试侧定位用）。
func waitCallInFlight(t *testing.T, p *proxyProvider, callID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p.callMu.Lock()
		_, ok := p.calls[callID]
		p.callMu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待调用 %q 登记超时", callID)
}

// inflightSlot 取某在飞调用占用的连接槽（测试侧定位用）。
func inflightSlot(t *testing.T, p *proxyProvider, callID string) *connSlot {
	t.Helper()
	p.callMu.Lock()
	defer p.callMu.Unlock()
	c := p.calls[callID]
	if c == nil || c.slot == nil {
		t.Fatalf("调用 %q 未登记或没有槽", callID)
	}
	return c.slot
}

// TestReleaseInstanceDoesNotReuseCancellingSlot（D-68）：L0 标记「取消中」的池实例在调用结束
// 释放时**不得**回 idle / 移交，必须直接销毁——否则宽限窗口内的新调用会复用到待杀的进程。
func TestReleaseInstanceDoesNotReuseCancellingSlot(t *testing.T) {
	conn := newFakeNotifyConn()
	p := &proxyProvider{name: "t", calls: map[string]*inflightCall{}, keys: map[string]*keyPool{},
		callSlots: map[string]*connSlot{}, stopCh: make(chan struct{}), handoffWait: time.Second}
	wd := `E:\proj\cancel68`
	k := p.keyPool(wd)
	s := &connSlot{workdir: wd, kpool: k, key: k.key, conn: conn}
	s.inFlight.Store(1)
	k.live[s] = true

	markSlotCancelling(s) // 取消阶梯 L0
	p.releaseInstance(k, s)

	if !s.destroyed.Load() {
		t.Fatalf("取消中的实例释放时必须销毁（destroyed=false）")
	}
	k.mu.Lock()
	idle, live := len(k.idle), len(k.live)
	k.mu.Unlock()
	if idle != 0 || live != 0 {
		t.Fatalf("取消中的实例不得回到 idle/live：idle=%d live=%d", idle, live)
	}
}

// TestSharedSlotWaitsWhileCancelling（D-68）：共享槽被标记「取消中」时，并发调用**不得**复用
// 该槽——等换代（storeShared）后取新槽。
func TestSharedSlotWaitsWhileCancelling(t *testing.T) {
	p := &proxyProvider{name: "t", calls: map[string]*inflightCall{}, keys: map[string]*keyPool{},
		callSlots: map[string]*connSlot{}, stopCh: make(chan struct{})}
	old := &connSlot{conn: newFakeNotifyConn()}
	p.storeShared(old)
	markSlotCancelling(old)

	got := make(chan *connSlot, 1)
	go func() {
		s, _, err := p.slotFor(context.Background())
		if err != nil {
			t.Errorf("slotFor: %v", err)
		}
		got <- s
	}()
	time.Sleep(50 * time.Millisecond)
	select {
	case s := <-got:
		t.Fatalf("取消中的共享槽不得被复用：%p", s)
	default:
	}
	fresh := &connSlot{conn: newFakeNotifyConn()}
	p.storeShared(fresh) // 取消阶梯收口：共享槽换代
	select {
	case s := <-got:
		if s != fresh {
			t.Fatalf("换代后应取到新共享槽")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("换代后并发调用仍阻塞在「取消中」共享槽上")
	}
}

// TestCancelCallKillsSpawnedProcessAndNextCallGetsNewPid（D-68，真实 stdio 子进程）：
// 夹具不响应取消（handler 忽略 ctx）→ 宽限到点必须 kill 进程树并收口该池实例；且宽限窗口内
// 的并发调用不得复用该实例，取消后的下一次调用必须拿到**新进程**（pid 变化）。
func TestCancelCallKillsSpawnedProcessAndNextCallGetsNewPid(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("skip：测试二进制路径不可用（%v）", err)
	}
	p, err := newProxyProvider(&ServerEntry{
		ID: "cancel68", Runtime: exe, Transport: "stdio",
		Env: []string{"GATEWAY_STDIO_HELPER=1", "GATEWAY_STDIO_SLOW_MS=3000"},
	}, 30*time.Second, 0, t.Logf, nil)
	if err != nil {
		t.Fatalf("newProxyProvider: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	wd := `E:\proj\cancel68`
	pid1 := pidFrom(t, p, wd)

	callDone := make(chan struct{})
	go func() {
		_, _ = callWithID(p, "slow", wd, "call-slow68")
		close(callDone)
	}()
	waitCallInFlight(t, p, "call-slow68")
	slot := inflightSlot(t, p, "call-slow68")

	repCh := make(chan CancelReport, 1)
	go func() {
		rep, _ := p.CancelCall(context.Background(), "call-slow68", 800*time.Millisecond)
		repCh <- rep
	}()
	<-callDone // 本地调用已随 ctx 撤销返回（服务端仍在睡 = 忽略取消）
	if !slot.cancelling.Load() {
		t.Fatalf("L0 应把该槽标记「取消中 / 不可复用」")
	}

	// 宽限窗口内的并发调用：旧实例已释放但被标记取消中 → 必须新 spawn，不得复用同 pid。
	if pidDuring := pidFrom(t, p, wd); pidDuring == pid1 {
		t.Fatalf("宽限窗口内复用了正在取消的实例：pid=%s", pid1)
	}

	rep := <-repCh
	if rep.Graceful {
		t.Fatalf("对端未应答取消，不得判 graceful：%+v", rep)
	}
	if !rep.Killed {
		t.Fatalf("网关自持 stdio 进程应被 kill：%+v", rep)
	}
	if !rep.ConnClosed {
		t.Fatalf("L2 应关连接：%+v", rep)
	}
	// 收口后下一次调用必须拿到新进程（pid 变化 = kill+respawn 真发生）
	pid2 := pidFrom(t, p, wd)
	if pid2 == pid1 {
		t.Fatalf("取消后应重新 spawn 新进程：pid1=%s pid2=%s", pid1, pid2)
	}
}

// ─── L4：structuredContent 透传 ─────────────────────────

func TestCallResultMapStructuredContentPassthrough(t *testing.T) {
	res := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: "x"}},
		StructuredContent: map[string]any{"k": "v", "n": float64(1)},
	}
	m := callResultMap(res)
	sc, ok := m["structuredContent"].(map[string]any)
	if !ok || sc["k"] != "v" || sc["n"] != float64(1) {
		t.Fatalf("structuredContent 未透传：%v", m)
	}
	// 下游未提供时不伪造
	if _, exists := callResultMap(&mcp.CallToolResult{})["structuredContent"]; exists {
		t.Fatalf("无 structuredContent 时不应凭空生成")
	}
}

// ─── P0：call_id 冲突 → 实际登记 id（#n）可查且基名/全名定位正确 ───

func TestCallIDConflictReturnsActualAndCancelResolves(t *testing.T) {
	conn := newFakeNotifyConn()
	p := newFakeConnProvider(conn, NotifyHandlers{}, t.Logf)
	type callOut struct {
		id  string
		err error
	}
	outs := make(chan callOut, 2)
	start := func() {
		go func() {
			_, id, err := p.CallWithID(withCallID(context.Background(), "dup"), "pid", map[string]any{}, nil)
			outs <- callOut{id: id, err: err}
		}()
	}
	start()
	waitStarted(t, conn, "pid") // 第一个已完成登记
	start()
	waitStarted(t, conn, "pid")

	// 两个调用均登记：基名 + `#2`。
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.callMu.Lock()
		n := len(p.calls)
		keys := make([]string, 0, n)
		for k := range p.calls {
			keys = append(keys, k)
		}
		p.callMu.Unlock()
		if n == 2 {
			seen := map[string]bool{keys[0]: true, keys[1]: true}
			if !seen["dup"] || !seen["dup#2"] {
				t.Fatalf("冲突登记键 = %v，want dup 与 dup#2", keys)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("5s 内未登记两个调用（n=%d, keys=%v）", n, keys)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 全名优先：CancelCall("dup#2") 只作用于 #2，报告携带实际 id。
	rep, err := p.CancelCall(context.Background(), "dup#2", 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CancelCall(dup#2): %v", err)
	}
	if rep.CallID != "dup#2" {
		t.Fatalf("CancelCall 报告 call_id = %q，want dup#2", rep.CallID)
	}
	select {
	case o := <-outs:
		if o.id != "dup#2" {
			t.Fatalf("被取消调用返回 id = %q，want dup#2", o.id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消 #2 后调用未返回")
	}

	// 基名兜底：仅剩 "dup" 时 CancelCall("dup") 仍可定位（全名未命中 → 基名）。
	rep2, err := p.CancelCall(context.Background(), "dup", 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CancelCall(dup): %v", err)
	}
	if rep2.CallID != "dup" {
		t.Fatalf("CancelCall 基名解析 call_id = %q，want dup", rep2.CallID)
	}
	select {
	case o := <-outs:
		if o.id != "dup" {
			t.Fatalf("剩余调用返回 id = %q，want dup", o.id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消 dup 后调用未返回")
	}
}

// ─── P0：注册工具结果转换保留 structuredContent / base64 只解码一次 / 未知类型报错 ───

func TestToolResultFromReplyPreservesShape(t *testing.T) {
	raw := []byte(`{"content":[{"type":"text","text":"hi"},{"type":"image","data":"aGVsbG8=","mimeType":"image/png"}],"structuredContent":{"k":"v"}}`)
	res, err := toolResultFromReply(raw)
	if err != nil {
		t.Fatalf("toolResultFromReply: %v", err)
	}
	if len(res.Content) != 2 {
		t.Fatalf("content 数 = %d，want 2", len(res.Content))
	}
	img, ok := res.Content[1].(*mcp.ImageContent)
	if !ok {
		t.Fatalf("content[1] 类型 = %T，want *mcp.ImageContent", res.Content[1])
	}
	// JSON 的 base64 只解码一次：aGVsbG8= → hello
	if string(img.Data) != "hello" {
		t.Fatalf("image data = %q，want hello（应只解码一次）", img.Data)
	}
	sc, _ := res.StructuredContent.(map[string]any)
	if sc == nil || sc["k"] != "v" {
		t.Fatalf("structuredContent 丢失：%v", res.StructuredContent)
	}
	if _, err := toolResultFromReply([]byte(`{"content":[{"type":"video"}]}`)); err == nil {
		t.Fatalf("未知 content 类型应显式报错")
	}
}

// ─── P0：servers.list 数字/未知字段错误可见（带行号） ───

func TestParseServersListRejectsBadNumberAndUnknownField(t *testing.T) {
	_, err := ParseServersList([]byte("mcp.alias=a\na.timeout=abc\n"))
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("非法数字应带行号报错，got %v", err)
	}
	_, err = ParseServersList([]byte("mcp.alias=a\na.no_such_field=1\n"))
	if err == nil || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "未知字段") {
		t.Fatalf("未知字段应带行号报错，got %v", err)
	}
}
