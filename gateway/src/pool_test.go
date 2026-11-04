// 动态实例池白盒测试（package mcpgateway 内部；L6 改「动态池 · 不保留 free 池」，2026-10-28）：
//   - 同键并发调用超过 maxConcurrent → 排队；前一个结束 → **复用同一实例**（不新增 spawn）；
//   - 调用结束且无同键等待 → **1s（±容差）内**销毁进程；下一次调用重新 spawn；
//   - 不同 workdir 各自实例数独立、互不排队；
//   - isolate=false → 共享单槽，行为与改前一致；缺 workdir → 回落共享槽 + warn；
//   - 进程自退（EOF / 退出码）→ 立即移出该键，下一次调用重新 spawn；
//   - `call_id → inflight{实例}` 精确（progress 归位依据）；
//   - 同 workdir 不同 instance 共享同一池键；作用域终止按 workdir 整键清。
//
// 下游 = 测试二进制自 re-exec 的 stdio MCP server（pid / slow / selfkill 工具，见 async_test.go
// runStdioHelper）。
package mcpgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ─── 测试辅助 ─────────────────────────────────────────

// newIsolateTestProvider 建一个 stdio 下游 provider（测试二进制自 re-exec）。
// isolate=nil 时按 entry 的 transport 推断；maxConcurrent<=0 → entry 缺省（5）；
// handoff<=0 → 缺省 1s（交接护栏）。
func newIsolateTestProvider(t *testing.T, isolate *bool, maxConcurrent int, handoff time.Duration, logf func(string, ...any), handlers ...NotifyHandlers) *proxyProvider {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("skip：测试二进制路径不可用（%v）", err)
	}
	if logf == nil {
		logf = t.Logf
	}
	p, err := newProxyProvider(&ServerEntry{
		ID: "iso", Runtime: exe, Transport: "stdio", Isolate: isolate,
		MaxConcurrent: maxConcurrent,
		Env:           []string{"GATEWAY_STDIO_HELPER=1"},
	}, 30*time.Second, 0, logf, nil, handlers...)
	if err != nil {
		t.Fatalf("newProxyProvider: %v", err)
	}
	if handoff > 0 {
		p.handoffWait = handoff
	}
	t.Cleanup(func() { _ = p.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.connect(ctx); err != nil { // 共享槽（控制面）建连
		t.Fatalf("connect: %v", err)
	}
	return p
}

// callFrom 从指定 workdir 调用下游工具，返回 "<pid>:<ms|空>" 原文与耗时。
// wd 为空 = 调用上下文不带 work_dir（回落共享槽路径）。
func callFrom(t *testing.T, p *proxyProvider, tool, wd string) (string, time.Duration) {
	t.Helper()
	text, elapsed, err := callFromErr(p, tool, wd)
	if err != nil {
		t.Fatalf("call %s（workdir=%q）: %v", tool, wd, err)
	}
	return text, elapsed
}

// callFromErr 同 callFrom 但不 Fatal（可安全用于测试 goroutine；instance 维度缺省）。
func callFromErr(p *proxyProvider, tool, wd string) (string, time.Duration, error) {
	return callScopedErr(p, tool, wd, "")
}

// callScopedErr 在调用上下文注入 (instance_id, work_dir) 后调用下游工具，返回原文与耗时。
// （动态池键 = (workdir, exe)：instance 只用于 in-flight 登记与 progress 归属。）
func callScopedErr(p *proxyProvider, tool, wd, inst string) (string, time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if wd != "" || inst != "" {
		ctx = withTurnContext(ctx, Context{WorkDir: wd, InstanceID: inst})
	}
	start := time.Now()
	res, err := p.Call(ctx, tool, map[string]any{})
	elapsed := time.Since(start)
	if err != nil {
		return "", elapsed, err
	}
	if len(res.Content) == 0 {
		return "", elapsed, fmt.Errorf("call %s 无内容: %v", tool, res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return "", elapsed, fmt.Errorf("call %s 内容类型 = %T", tool, res.Content[0])
	}
	return strings.TrimSpace(tc.Text), elapsed, nil
}

// callWithID 用指定 call_id 调用下游工具（progress 归位用例）。
func callWithID(p *proxyProvider, tool, wd, callID string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ctx = withTurnContext(ctx, Context{WorkDir: wd})
	ctx = withCallID(ctx, callID)
	res, err := p.Call(ctx, tool, map[string]any{})
	if err != nil {
		return "", err
	}
	if len(res.Content) == 0 {
		return "", fmt.Errorf("call %s 无内容", tool)
	}
	return strings.TrimSpace(res.Content[0].(*mcp.TextContent).Text), nil
}

// pidFrom 取指定 workdir（空 = 无 workdir）调用 pid 工具的子进程 pid。
func pidFrom(t *testing.T, p *proxyProvider, wd string) string {
	t.Helper()
	text, _ := callFrom(t, p, "pid", wd)
	return pidOf(text)
}

// pidScoped 取指定 (instance, workdir) 调用 pid 工具的子进程 pid。
func pidScoped(t *testing.T, p *proxyProvider, wd, inst string) string {
	t.Helper()
	text, _, err := callScopedErr(p, "pid", wd, inst)
	if err != nil {
		t.Fatalf("pid 调用（instance=%q workdir=%q）: %v", inst, wd, err)
	}
	return pidOf(text)
}

// keyLive 返回指定 workdir 键的存活实例数（键不存在 → 0）。
func keyLive(p *proxyProvider, wd string) int {
	p.mu.Lock()
	k := p.keys[wd]
	p.mu.Unlock()
	if k == nil {
		return 0
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.live)
}

// keyIdle 返回指定 workdir 键的空闲实例数（>0 = 交接护栏内待复用）。
func keyIdle(p *proxyProvider, wd string) int {
	p.mu.Lock()
	k := p.keys[wd]
	p.mu.Unlock()
	if k == nil {
		return 0
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.idle)
}

// totalLive 返回全部动态池键的存活实例总数。
func totalLive(p *proxyProvider) int {
	p.mu.Lock()
	keys := make([]*keyPool, 0, len(p.keys))
	for _, k := range p.keys {
		keys = append(keys, k)
	}
	p.mu.Unlock()
	n := 0
	for _, k := range keys {
		k.mu.Lock()
		n += len(k.live)
		k.mu.Unlock()
	}
	return n
}

// waitKeyLive 轮询等待指定键的实例数达到 want（最多 timeout）。
func waitKeyLive(t *testing.T, p *proxyProvider, wd string, want int, timeout time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < timeout {
		if keyLive(p, wd) == want {
			return time.Since(start)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("work_dir %q 实例数未达期望：got %d, want %d（%s 内）", wd, keyLive(p, wd), want, timeout)
	return 0
}

// ─── ① 同键并发超上限 → 排队；前一个结束 → 复用同一实例 ───

func TestDynamicPoolQueueHandoffReuse(t *testing.T) {
	const slow = 400 * time.Millisecond
	t.Setenv("GATEWAY_STDIO_SLOW_MS", fmt.Sprint(slow.Milliseconds()))
	p := newIsolateTestProvider(t, boolPtr(true), 2, time.Second, t.Logf)
	const wd = `E:\proj\queue`
	base := p.spawnSeq.Load() // 共享槽（控制面）不计入 spawnSeq

	var peak atomic.Int32
	stopSample := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopSample:
				return
			case <-time.After(10 * time.Millisecond):
				if n := int32(keyLive(p, wd)); n > peak.Load() {
					peak.Store(n)
				}
			}
		}
	}()

	var wg sync.WaitGroup
	results := make([]string, 3)
	errs := make([]error, 3)
	start := time.Now()
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], _, errs[i] = callFromErr(p, "slow", wd)
		}(i)
	}
	wg.Wait()
	close(stopSample)
	total := time.Since(start)

	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发调用[%d]失败: %v", i, err)
		}
	}
	if n := int(peak.Load()); n > 2 {
		t.Fatalf("同键实例数峰值 %d 超过 maxConcurrent=2（应按需涨到上限即排队）", n)
	}
	if n := int(peak.Load()); n < 2 {
		t.Fatalf("同键实例数峰值 %d < 2：并发调用未并行起第二个实例", n)
	}
	// 3 个调用只应有 2 个实例（第 3 个由前一个结束后**复用**，不新增 spawn）
	if spawns := p.spawnSeq.Load() - base; spawns != 2 {
		t.Fatalf("实例创建次数 = %d，want 2（第 3 个调用必须复用已释放实例）", spawns)
	}
	seen := map[string]int{}
	for _, r := range results {
		seen[pidOf(r)]++
	}
	if len(seen) != 2 {
		t.Fatalf("3 个调用应只落在 2 个子进程上，got %v（结果=%v）", seen, results)
	}
	var reused bool
	for _, n := range seen {
		if n == 2 {
			reused = true
		}
	}
	if !reused {
		t.Fatalf("应有 2 个调用复用同一实例（pid 相同），got %v", seen)
	}
	// 排队证据：3 个调用 / 2 实例 → 至少跑两轮
	if total < 2*slow-slow/5 {
		t.Fatalf("总耗时 %v 过短：第 3 个调用未排队（应 ≥ ≈2×%v）", total, slow)
	}
	t.Logf("同键并发 3 调用（maxConcurrent=2）：峰值实例 %d，创建 %d 次，总耗时 %v，pid 分布 %v",
		peak.Load(), p.spawnSeq.Load()-base, total, seen)
}

// ─── ② 调用结束且无同键等待 → 1s 交接护栏后销毁进程 ───

func TestInstanceDestroyedAfterHandoffGrace(t *testing.T) {
	p := newIsolateTestProvider(t, boolPtr(true), 0, time.Second, t.Logf)
	const wd = `E:\proj\grace`
	base := p.spawnSeq.Load()

	pid1 := pidFrom(t, p, wd)
	if n := keyLive(p, wd); n != 1 {
		t.Fatalf("调用结束后实例应仍在交接护栏内（live=1），got %d", n)
	}
	if n := keyIdle(p, wd); n != 1 {
		t.Fatalf("调用结束后实例应为空闲（idle=1），got %d", n)
	}
	// 1s 交接护栏内不销毁；超时后销毁 → 该键实例清空
	elapsed := waitKeyLive(t, p, wd, 0, 5*time.Second)
	if elapsed < 900*time.Millisecond {
		t.Fatalf("实例在 %v 后即被销毁（应等满 1s 交接护栏）", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("实例销毁过晚：%v（1s 护栏 + 容差）", elapsed)
	}
	// 下一次调用重新 spawn（新进程）
	pid2 := pidFrom(t, p, wd)
	if pid1 == pid2 {
		t.Fatalf("实例销毁后应重新 spawn 新进程：pid 仍为 %s", pid2)
	}
	if spawns := p.spawnSeq.Load() - base; spawns != 2 {
		t.Fatalf("实例创建次数 = %d，want 2（销毁后再 spawn）", spawns)
	}
	t.Logf("交接护栏 %v 后销毁（pid %s → %s，创建 %d 次）", elapsed, pid1, pid2, p.spawnSeq.Load()-base)
}

// ─── ③ 不同 workdir 各自实例数独立、互不排队 ───

func TestDifferentWorkdirsDoNotQueueEachOther(t *testing.T) {
	const slow = 700 * time.Millisecond
	t.Setenv("GATEWAY_STDIO_SLOW_MS", fmt.Sprint(slow.Milliseconds()))
	// 每键上限 1：若不同 workdir 共用同一上限/队列，B 会被 A 的在飞调用阻塞
	// （交接护栏放宽到 5s：本用例考察键隔离，不考察 1s 销毁，避免 -race 下计时抖动）
	p := newIsolateTestProvider(t, boolPtr(true), 1, 5*time.Second, t.Logf)
	const wdA = `E:\proj\aa`
	const wdB = `E:\proj\bb`

	// 预热 B：先建 B 的实例（随后进入 1s 交接护栏 → B 的第二次调用直接复用，不受建连耗时干扰）
	bWarm := pidFrom(t, p, wdB)

	aDone := make(chan struct{})
	var aPid string
	var aErr error
	go func() {
		defer close(aDone)
		var text string
		text, _, aErr = callFromErr(p, "slow", wdA)
		aPid = pidOf(text)
	}()
	// 等 A 的实例真正起来（保证 A 的调用已在飞）
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && keyLive(p, wdA) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if keyLive(p, wdA) == 0 {
		t.Fatalf("A 的实例未建立")
	}

	start := time.Now()
	bPid := pidFrom(t, p, wdB)
	bElapsed := time.Since(start)
	select {
	case <-aDone:
		t.Logf("A 在 B 返回前已结束（无法比较阻塞，仍校验实例独立）")
	default:
		if bElapsed > slow*3/4 {
			t.Fatalf("B 的调用耗时 %v（>%v）：被 A 的在飞调用阻塞（不同 workdir 应各自排队）", bElapsed, slow*3/4)
		}
	}
	<-aDone
	if aErr != nil {
		t.Fatalf("A 调用失败: %v", aErr)
	}
	if aPid == bPid || bWarm != bPid {
		t.Fatalf("不同 workdir 应各持独立实例（B 的两次调用应复用 B 实例）：A=%s B(warm)=%s B=%s", aPid, bWarm, bPid)
	}
	if n := keyLive(p, wdA); n > 1 {
		t.Fatalf("A 键实例数 %d 超过上限 1", n)
	}
	t.Logf("两 workdir 互不排队：A pid=%s，B pid=%s（B 耗时 %v）", aPid, bPid, bElapsed)
}

// ─── ④ isolate=false：仅一条共享连接（行为与改前一致） ───

func TestIsolateFalseSharesSingleConn(t *testing.T) {
	p := newIsolateTestProvider(t, boolPtr(false), 0, time.Second, t.Logf)
	if p.isolate {
		t.Fatalf("isolate=false 显式设置应生效（p.isolate=true）")
	}
	pidA := pidFrom(t, p, `E:\proj\aa`)
	pidB := pidFrom(t, p, `E:\proj\bb`)
	pidShared := pidFrom(t, p, "")
	if pidA != pidB || pidA != pidShared {
		t.Fatalf("isolate=false 应全 server 共享单连接：A=%s B=%s shared=%s", pidA, pidB, pidShared)
	}
	if n := totalLive(p); n != 0 {
		t.Fatalf("isolate=false 不应建动态池键，got %d", n)
	}
	t.Logf("isolate=false：A/B/无 workdir 均命中同一子进程 pid=%s，动态池=%d", pidA, totalLive(p))
}

// ─── ⑤ 进程自退（EOF / 退出码）→ 立即移出、下一次调用重新 spawn ───

func TestInstanceExitedRemovedAndRespawn(t *testing.T) {
	p := newIsolateTestProvider(t, boolPtr(true), 0, time.Second, t.Logf)
	const wd = `E:\proj\crash`
	base := p.spawnSeq.Load()

	pid1 := pidFrom(t, p, wd)
	// selfkill：回包后自杀（进程自退 = 清理路径 ②）
	if _, _, err := callFromErr(p, "selfkill", wd); err != nil {
		t.Logf("selfkill 调用返回错误（进程提前退出，可接受）: %v", err)
	}
	elapsed := waitKeyLive(t, p, wd, 0, 5*time.Second)
	if elapsed > 2*time.Second {
		t.Fatalf("进程自退后实例移除过慢：%v", elapsed)
	}
	// 下一次调用重新 spawn（新进程），且调用成功
	pid2 := pidFrom(t, p, wd)
	if pid1 == pid2 {
		t.Fatalf("进程自退后应重新 spawn 新进程：pid 仍为 %s", pid2)
	}
	if spawns := p.spawnSeq.Load() - base; spawns < 2 {
		t.Fatalf("实例创建次数 = %d，want ≥2（自退移出 → 重新 spawn）", spawns)
	}
	t.Logf("进程自退：%v 内移出（pid %s → %s）", elapsed, pid1, pid2)
}

// ─── ⑥ call_id → inflight{实例} 精确（progress 归位依据） ───

func TestInflightCallBindsInstanceAndProgress(t *testing.T) {
	var mu sync.Mutex
	var events []ProgressEvent
	p := newIsolateTestProvider(t, boolPtr(true), 0, time.Second, t.Logf,
		NotifyHandlers{Progress: func(ev ProgressEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}})
	const wd = `E:\proj\progress`
	t.Setenv("GATEWAY_STDIO_SLOW_MS", "300")

	var pid string
	var callErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		pid, callErr = callWithID(p, "slow", wd, "call-prog")
	}()

	// 等登记出现在飞调用：call_id → inflight{实例, 调用}
	var infl *inflightCall
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		p.callMu.Lock()
		infl = p.calls["call-prog"]
		p.callMu.Unlock()
		if infl != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if infl == nil {
		t.Fatalf("call-prog 未登记为在飞调用")
	}
	if infl.slot == nil || infl.slot.kpool == nil {
		t.Fatalf("inflight 未绑定动态池实例：slot=%v", infl.slot)
	}
	if got := infl.slot.kpool.workdir; got != wd {
		t.Fatalf("inflight 实例归属 work_dir = %q, want %q", got, wd)
	}
	if !strings.HasPrefix(infl.slotID, wd+"#") {
		t.Fatalf("slot_id = %q，应形如 %q", infl.slotID, wd+"#<gen>")
	}

	// progress 按 progressToken(=call_id) 归位到该调用，并带出实例标识
	p.routeProgress("call-prog", &mcp.ProgressNotificationParams{Progress: 5, Total: 10, Message: "half"})
	<-done
	if callErr != nil {
		t.Fatalf("slow 调用失败: %v", callErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("progress 事件数 = %d，want 1：%v", len(events), events)
	}
	ev := events[0]
	if ev.CallID != "call-prog" || ev.SlotID != infl.slotID || ev.Tool != "slow" {
		t.Fatalf("progress 未按 call_id 归位到具体实例：%+v（want call-prog / %s / slow）", ev, infl.slotID)
	}
	t.Logf("progress 归位：call_id=%s slot_id=%s（pid %s）", ev.CallID, ev.SlotID, pid)
}

// ─── ⑦ isolate=true 但 workdir 缺失 → 回落共享连接 + warn（不报错） ───

func TestIsolateMissingWorkdirFallsBackShared(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	p := newIsolateTestProvider(t, boolPtr(true), 0, time.Second, logf)

	shared := pidFrom(t, p, "")
	again := pidFrom(t, p, "") // 第二次不应重复告警
	if shared != again {
		t.Fatalf("缺 workdir 应回落同一共享连接：%s vs %s", shared, again)
	}
	if n := totalLive(p); n != 0 {
		t.Fatalf("缺 workdir 不应建动态池键，got %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	warnCount := 0
	for _, l := range logs {
		if strings.Contains(l, "no work_dir") && strings.Contains(l, "fallback to shared conn") {
			warnCount++
		}
	}
	if warnCount != 1 {
		t.Fatalf("warn 应恰好一次（回落后不刷屏），got %d：%v", warnCount, logs)
	}
	t.Logf("缺 workdir：回落共享连接 pid=%s，warn=%d 条", shared, warnCount)
}

// ─── ⑧ 旧配置（无 isolate 字段）：按 transport 推断，stdio 走隔离 ───

func TestIsolateDefaultInferredByTransport(t *testing.T) {
	cases := []struct {
		name string
		e    ServerEntry
		want bool
	}{
		{"旧配置 stdio（仅 runtime）", ServerEntry{ID: "s", Runtime: "x"}, true},
		{"旧配置 stdio（显式 transport）", ServerEntry{ID: "s", Runtime: "x", Transport: "stdio"}, true},
		{"旧配置 http（仅 url）", ServerEntry{ID: "h", URL: "http://x"}, false},
		{"旧配置 http（显式）", ServerEntry{ID: "h", URL: "http://x", Transport: "http"}, false},
		{"旧配置 sse", ServerEntry{ID: "e", URL: "http://x", Transport: "sse"}, false},
		{"显式 true（http）", ServerEntry{ID: "h", URL: "http://x", Isolate: boolPtr(true)}, true},
		{"显式 false（stdio）", ServerEntry{ID: "s", Runtime: "x", Isolate: boolPtr(false)}, false},
	}
	for _, c := range cases {
		if got := c.e.IsolateEnabled(); got != c.want {
			t.Fatalf("%s：IsolateEnabled()=%v, want %v", c.name, got, c.want)
		}
	}

	// 旧配置（无 isolate 键）的 stdio server：运行期确按 workdir 分键（不同 workdir 不同实例）
	p := newIsolateTestProvider(t, nil, 0, time.Second, t.Logf)
	if !p.isolate {
		t.Fatalf("旧配置 stdio 应推断为隔离（p.isolate=false）")
	}
	pidA := pidFrom(t, p, `E:\proj\aa`)
	pidB := pidFrom(t, p, `E:\proj\bb`)
	if pidA == pidB {
		t.Fatalf("旧配置 stdio 应隔离：不同 workdir 同 pid=%s", pidA)
	}
	t.Logf("旧配置 stdio：A=%s B=%s（隔离生效）", pidA, pidB)
}

// ─── ⑨ 同 workdir 不同 instance 共享同一池键；作用域终止按 workdir 整键清 ───

func TestSameWorkdirInstancesShareKeyAndScopedClear(t *testing.T) {
	// 交接护栏放宽到 5s：本用例考察「键 = (workdir, exe)」与作用域终止，不考察 1s 销毁。
	p := newIsolateTestProvider(t, boolPtr(true), 1, 5*time.Second, t.Logf)
	const wd = `E:\proj\shared`
	const wdOther = `E:\proj\other`

	pidA := pidScoped(t, p, wd, "ins-a")
	// 同 workdir 的另一次调用（不同 instance）：键相同 → 交接护栏内直接复用同一实例
	pidB := pidScoped(t, p, wd, "ins-b")
	if pidA != pidB {
		t.Fatalf("同 workdir（键 = (workdir, exe)）应复用同一实例：A=%s B=%s", pidA, pidB)
	}
	if n := keyLive(p, wd); n != 1 {
		t.Fatalf("同 workdir 应只有 1 个键（实例数 1），got %d", n)
	}
	pidOther := pidScoped(t, p, wdOther, "ins-a")

	// 作用域终止：只清该 workdir 键，其他 workdir 不受影响
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ok, err := p.InvalidateScoped(ctx, "ins-a", wd)
	if err != nil || !ok {
		t.Fatalf("InvalidateScoped(work_dir): ok=%v err=%v", ok, err)
	}
	if n := keyLive(p, wd); n != 0 {
		t.Fatalf("作用域终止后该 workdir 实例应清空，got %d", n)
	}
	if got := pidScoped(t, p, wdOther, "ins-a"); got != pidOther {
		t.Fatalf("其他 workdir 的实例不应被影响：pid %s → %s", pidOther, got)
	}
	newA := pidScoped(t, p, wd, "ins-a")
	if newA == pidA {
		t.Fatalf("该 workdir 应重新 spawn：pid 仍为 %s", newA)
	}
	t.Logf("同 workdir 两 instance 复用同一实例（pid %s）；作用域终止后重建 pid %s，其他 workdir pid %s 未受影响",
		pidA, newA, pidOther)
}

// ─── ⑩ servers.list `isolate=` 解析 + Invalidate 覆盖全池 ───

func TestParseServersListIsolateAndInvalidatePool(t *testing.T) {
	entries, err := parseServersList([]byte(
		"mcp.alias=sa\nsa.runtime=node\nsa.args=a.js\nsa.isolate=true\n" +
			"mcp.alias=sb\nsb.runtime=node\nsb.args=b.js\nsb.isolate=false\n" +
			"mcp.alias=sc\nsc.runtime=node\nsc.args=c.js\n"))
	if err != nil {
		t.Fatalf("parseServersList: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("want 3 entries, got %d", len(entries))
	}
	if !entries[0].IsolateEnabled() || entries[0].Isolate == nil {
		t.Fatalf("sa 应显式 isolate=true：%+v", entries[0])
	}
	if entries[1].IsolateEnabled() || entries[1].Isolate == nil {
		t.Fatalf("sb 应显式 isolate=false：%+v", entries[1])
	}
	if entries[2].Isolate != nil || !entries[2].IsolateEnabled() {
		t.Fatalf("sc 缺 isolate 字段 → nil 并按 transport 推断（stdio→true）：%+v", entries[2])
	}

	// Invalidate（取消 → kill + respawn）须覆盖动态池全部键
	p := newIsolateTestProvider(t, boolPtr(true), 0, time.Second, t.Logf)
	pidA := pidFrom(t, p, `E:\proj\aa`)
	pidB := pidFrom(t, p, `E:\proj\bb`)
	if n := totalLive(p); n != 2 {
		t.Fatalf("应有 2 个键各 1 实例，got %d", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rebuilt, err := p.Invalidate(ctx)
	if err != nil || !rebuilt {
		t.Fatalf("Invalidate: rebuilt=%v err=%v", rebuilt, err)
	}
	if n := totalLive(p); n != 0 {
		t.Fatalf("Invalidate 后动态池应清空，got %d", n)
	}
	newA := pidFrom(t, p, `E:\proj\aa`)
	newB := pidFrom(t, p, `E:\proj\bb`)
	if newA == pidA || newB == pidB {
		t.Fatalf("Invalidate 应重建全部 workdir 实例：A %s→%s, B %s→%s", pidA, newA, pidB, newB)
	}
	t.Logf("Invalidate 覆盖全池：A %s→%s, B %s→%s，清空后按 workdir 懒建", pidA, newA, pidB, newB)
}

// ─── ⑪ servers/register 载荷承载 isolate（含旧载荷兼容）───

func TestRegisterSpecCarriesIsolate(t *testing.T) {
	var on regMsg
	if err := json.Unmarshal([]byte(`{"name":"a","mcp_server":{"runtime":"node","args":["a.js"],"isolate":false}}`), &on); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if on.ServerSpec == nil || on.ServerSpec.Isolate == nil || *on.ServerSpec.Isolate {
		t.Fatalf("mcp_server.isolate=false 应落到 *bool：%+v", on.ServerSpec)
	}
	var legacy regMsg
	if err := json.Unmarshal([]byte(`{"name":"a","mcp_server":{"runtime":"node","args":["a.js"]}}`), &legacy); err != nil {
		t.Fatalf("unmarshal legacy: %v", err)
	}
	// 旧载荷（无 isolate 键）→ nil → 按 transport 推断（stdio → 隔离）
	entry := ServerEntry{ID: "a", Runtime: "node", Args: []string{"a.js"}, Isolate: legacy.ServerSpec.Isolate}
	if !entry.IsolateEnabled() {
		t.Fatalf("旧载荷 stdio 应推断为隔离：%+v", entry)
	}
	t.Logf("register 载荷：isolate=false → %v；旧载荷（无键） stdio → IsolateEnabled=%v", *on.ServerSpec.Isolate, entry.IsolateEnabled())
}

// ─── ⑫ 纯远程（proxied）取消 = 协作式 no-op（不重建共享连接）───

// TestProxiedTerminateDoesNotRebuildSharedConn：纯远程（proxied，无自持子进程）的 Terminate
// 不得走 Invalidate（断连 + initialize 握手）——取消已由执行池 ctx 送达（HTTP 请求中止 +
// notifications/cancelled）。同步重建会阻塞 mq 同步派发线程，并发取消还会把共享槽置空
// → 后续调用 "no transport connection"（2026-10-19 G-68 第二步 L4 回归实测）。
func TestProxiedTerminateDoesNotRebuildSharedConn(t *testing.T) {
	p, err := newProxyProvider(&ServerEntry{
		ID: "remote", URL: "http://127.0.0.1:1/mcp", Transport: "http",
	}, 5*time.Second, 0, t.Logf, nil)
	if err != nil {
		t.Fatalf("newProxyProvider: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	before := p.shared.Load()
	start := time.Now()
	rebuilt, err := p.Terminate(context.Background(), "ins-a", `E:\proj\wd`)
	elapsed := time.Since(start)
	if err != nil || !rebuilt {
		t.Fatalf("proxied Terminate: rebuilt=%v err=%v", rebuilt, err)
	}
	if p.shared.Load() != before {
		t.Fatal("proxied Terminate 重建了共享连接槽（应协作式 no-op）")
	}
	if p.shared.Load().conn == nil {
		t.Fatal("proxied Terminate 后共享槽 conn 被清空（后续调用会报 no transport connection）")
	}
	if elapsed > time.Second {
		t.Fatalf("proxied Terminate 耗时 %v（取消路径不得同步重建/握手）", elapsed)
	}
	t.Logf("proxied Terminate：no-op，共享槽保持不变（%v）", elapsed)
}

// pidOf 从 "<pid>[:<ms>]" 取 pid 部分。
func pidOf(s string) string {
	if i := strings.Index(s, ":"); i >= 0 {
		return s[:i]
	}
	return s
}
