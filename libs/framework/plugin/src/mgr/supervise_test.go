package mgr

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// TestMgrSuperviseHelperProcess 是插件进程替身：仅当被宿主以子进程方式拉起
// （环境变量 CHONKPILOT_MGR_HELPER=1）时生效，按 EXIT/SLEEP 模拟崩溃 / 干净退出 / 卡死。
// 作为普通测试运行时直接返回（父测试进程不设置该环境变量）。
func TestMgrSuperviseHelperProcess(t *testing.T) {
	if os.Getenv("CHONKPILOT_MGR_HELPER") != "1" {
		return
	}
	if os.Getenv("CHONKPILOT_MGR_HELPER_SLEEP") == "1" {
		time.Sleep(30 * time.Second)
	}
	if os.Getenv("CHONKPILOT_MGR_HELPER_EXIT") == "1" {
		os.Exit(1)
	}
	os.Exit(0)
}

func writeTestPlugin(t *testing.T, root, id string) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	ini := "[plugin]\ncmd=\"" + exe + "\"\nargs=\"-test.run=TestMgrSuperviseHelperProcess\"\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.ini"), []byte(ini), 0o644); err != nil {
		t.Fatalf("write ini: %v", err)
	}
}

func newSupervisorPlugin(t *testing.T, root, id string, backoff, maxBackoff, maxFails, grace int) *Plugin {
	t.Helper()
	meta, err := loadPluginMeta(filepath.Join(root, id), id)
	if err != nil {
		t.Fatalf("loadPluginMeta: %v", err)
	}
	mf := &Manifest{ID: id}
	mf.Runtime.Restart.BackoffMS = backoff
	mf.Runtime.Restart.MaxBackoffMS = maxBackoff
	mf.Runtime.Restart.MaxFails = maxFails
	mf.Runtime.Stop.GraceMS = grace
	return &Plugin{
		ID:       id,
		Root:     filepath.Join(root, id),
		Meta:     meta,
		Manifest: mf,
		status:   StatusDiscovered,
		enabled:  true,
		helloSig: make(chan struct{}),
	}
}

// newSupervisorManager 构造并登记一个已启动（Started）的 Manager，便于直接驱动守护逻辑。
func newSupervisorManager(t *testing.T, opts Options) *Manager {
	t.Helper()
	m := New(opts)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.mu.Lock()
	m.started = true
	m.mu.Unlock()
	t.Cleanup(func() { m.Stop() })
	return m
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func pluginStatus(p *Plugin) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

// 崩溃：进程非零退出 → 注销 MCP + topics；按 backoff/maxFails 重启；超过 maxFails → error。
func TestSuperviseCrashCleansRegistrationAndRestarts(t *testing.T) {
	t.Setenv("CHONKPILOT_MGR_HELPER", "1")
	t.Setenv("CHONKPILOT_MGR_HELPER_EXIT", "1")

	root := t.TempDir()
	writeTestPlugin(t, root, "demo")
	p := newSupervisorPlugin(t, root, "demo", 5, 10, 2, 200)

	reg := topics.NewRegistry()
	if err := reg.Register(topics.Spec{Topic: "demo.a", Scope: topics.ScopeGlobal}, "plugin:demo"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	unregs := 0
	unregCh := make(chan struct{}, 32)
	m := newSupervisorManager(t, Options{
		DataDir: t.TempDir(),
		Logf:    func(string, ...any) {},
		Topics:  reg,
		UnregisterMCP: func(name string) {
			mu.Lock()
			unregs++
			mu.Unlock()
			select {
			case unregCh <- struct{}{}:
			default:
			}
		},
	})
	m.mu.Lock()
	m.plugins[p.ID] = p
	m.order = append(m.order, p.ID)
	m.mu.Unlock()

	m.startSupervise(p)

	select {
	case <-unregCh:
	case <-time.After(5 * time.Second):
		t.Fatal("崩溃后未调用 UnregisterMCP")
	}
	waitFor(t, "崩溃后插件 topic 注销", 2*time.Second, func() bool {
		_, ok := reg.Lookup("demo.a")
		return !ok
	})
	waitFor(t, "状态收敛到 error", 5*time.Second, func() bool {
		return pluginStatus(p) == StatusError
	})
	mu.Lock()
	got := unregs
	mu.Unlock()
	if got < 1 {
		t.Fatalf("UnregisterMCP 调用次数 = %d", got)
	}
}

// 干净退出且 enabled=true：不得直接 StatusStopped，应按重启策略重新拉起（restarts ≥ 2）。
func TestSuperviseCleanExitEnabledRestarts(t *testing.T) {
	t.Setenv("CHONKPILOT_MGR_HELPER", "1")
	t.Setenv("CHONKPILOT_MGR_HELPER_EXIT", "0")

	root := t.TempDir()
	writeTestPlugin(t, root, "demo")
	p := newSupervisorPlugin(t, root, "demo", 20, 40, 100, 200)

	unregCh := make(chan struct{}, 32)
	m := newSupervisorManager(t, Options{
		DataDir: t.TempDir(),
		Logf:    func(string, ...any) {},
		UnregisterMCP: func(string) {
			select {
			case unregCh <- struct{}{}:
			default:
			}
		},
	})
	m.mu.Lock()
	m.plugins[p.ID] = p
	m.order = append(m.order, p.ID)
	m.mu.Unlock()

	m.startSupervise(p)

	select {
	case <-unregCh:
	case <-time.After(5 * time.Second):
		t.Fatal("干净退出后未调用 UnregisterMCP")
	}
	waitFor(t, "重新拉起（restarts ≥ 2）", 5*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.restarts >= 2
	})
	if st := pluginStatus(p); st == StatusStopped {
		t.Fatalf("enabled 插件干净退出不应进入 stopped（status=%s）", st)
	}
}

// 卡死进程：Stop 取消 → 宽限后 Kill → 等待守护 goroutine 退出，Stop 不得永久阻塞。
func TestStopWaitsForSupervisorGoroutine(t *testing.T) {
	t.Setenv("CHONKPILOT_MGR_HELPER", "1")
	t.Setenv("CHONKPILOT_MGR_HELPER_SLEEP", "1")

	root := t.TempDir()
	writeTestPlugin(t, root, "demo")
	p := newSupervisorPlugin(t, root, "demo", 5, 10, 100, 50)

	m := newSupervisorManager(t, Options{DataDir: t.TempDir(), Logf: func(string, ...any) {}})
	m.mu.Lock()
	m.plugins[p.ID] = p
	m.order = append(m.order, p.ID)
	m.mu.Unlock()
	m.startSupervise(p)

	waitFor(t, "子进程已拉起", 5*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.pid != 0
	})

	drained := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(drained)
	}()

	start := time.Now()
	m.Stop()
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("Stop 耗时 %s（应受宽限 + 超时约束）", elapsed)
	}
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 返回后守护 goroutine 仍未退出")
	}
}

// 未启动时 startSupervise 不得登记 goroutine（Stop 的 WaitGroup 语义）。
func TestStartSuperviseAfterStopIsNoop(t *testing.T) {
	root := t.TempDir()
	writeTestPlugin(t, root, "demo")
	p := newSupervisorPlugin(t, root, "demo", 5, 10, 3, 100)

	m := New(Options{DataDir: t.TempDir(), Logf: func(string, ...any) {}})
	m.startSupervise(p)
	waitFor(t, "supervising 复位", time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.supervising
	})
	m.Stop()
}

func TestCleanupPluginRegistrationIdempotent(t *testing.T) {
	reg := topics.NewRegistry()
	if err := reg.Register(topics.Spec{Topic: "demo.a", Scope: topics.ScopeGlobal}, "plugin:demo"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	calls := 0
	m := New(Options{
		Logf:   func(string, ...any) {},
		Topics: reg,
		UnregisterMCP: func(string) {
			mu.Lock()
			calls++
			mu.Unlock()
		},
	})
	p := &Plugin{ID: "demo", Manifest: &Manifest{}}
	m.cleanupPluginRegistration(p)
	m.cleanupPluginRegistration(p)
	if _, ok := reg.Lookup("demo.a"); ok {
		t.Fatal("topic 应已注销")
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 2 {
		t.Fatalf("UnregisterMCP 调用 = %d（每次 cleanup 一次；宿主侧需幂等）", got)
	}
}
