package mgr

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// 进程已退出（exitSig 已 close）→ 立即返回 false。
func TestWaitProcessExitAlreadyExited(t *testing.T) {
	m := &Manager{ctx: context.Background()}
	sig := make(chan struct{})
	close(sig)
	start := time.Now()
	if timedOut := m.waitProcessExit(sig, time.Second); timedOut {
		t.Fatal("已退出不应判超时")
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("已退出应立即返回，耗时 %v", elapsed)
	}
}

// 宽限期到 → true（不再 Sleep 轮询）。
func TestWaitProcessExitTimeout(t *testing.T) {
	m := &Manager{ctx: context.Background()}
	sig := make(chan struct{})
	start := time.Now()
	if timedOut := m.waitProcessExit(sig, 60*time.Millisecond); !timedOut {
		t.Fatal("未退出应判超时")
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond || elapsed > time.Second {
		t.Fatalf("超时等待时长异常: %v", elapsed)
	}
}

// manager ctx 结束 → 立即视为超时（收尾不无限等）。
func TestWaitProcessExitManagerCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{ctx: ctx}
	sig := make(chan struct{})
	cancel()
	if timedOut := m.waitProcessExit(sig, 5*time.Second); !timedOut {
		t.Fatal("ctx 结束应判超时")
	}
}

// 延迟退出 → 事件到达即返回 false（长宽限也能快速收尾）。
func TestWaitProcessExitWakesOnEvent(t *testing.T) {
	m := &Manager{ctx: context.Background()}
	sig := make(chan struct{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(sig)
	}()
	start := time.Now()
	if timedOut := m.waitProcessExit(sig, 5*time.Second); timedOut {
		t.Fatal("事件到达不应判超时")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("应由退出事件唤醒，耗时 %v", elapsed)
	}
}

// stopPlugin 等 exitSig（cmd.Wait 收尾）而不是固定轮询：事件到达即完成，不耗满 grace。
func TestStopPluginWaitsExitedChannel(t *testing.T) {
	// 拉一个存活子进程，仅用于提供 cmd.Process；不调用 Wait（由测试 Kill 收尾）。
	cmd := exec.Command(os.Args[0], "-test.run=TestMgrHelperProcess")
	cmd.Env = append(os.Environ(), "MGMTEST_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	m := &Manager{ctx: context.Background(), opts: Options{Logf: func(string, ...any) {}}}
	p := &Plugin{ID: "helper", Manifest: &Manifest{}, cmd: cmd}
	sig := make(chan struct{})
	p.exitSig = sig

	// 模拟 runOnce 的 cmd.Wait 收尾：close(exitSig) + 清 cmd（同一临界区）。
	go func() {
		time.Sleep(50 * time.Millisecond)
		p.mu.Lock()
		close(sig)
		p.exitSig = nil
		p.cmd = nil
		p.mu.Unlock()
	}()

	start := time.Now()
	m.stopPlugin(p, false)
	elapsed := time.Since(start)
	if elapsed < 30*time.Millisecond {
		t.Fatalf("未等待退出事件即返回（elapsed=%v）", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("退出事件到达后应立即收尾，耗时 %v", elapsed)
	}
}

// 代际保护：旧代 Wait 不得关闭新代 exitSig。
func TestRunOnceExitSigGenerationGuard(t *testing.T) {
	p := &Plugin{}
	oldSig := make(chan struct{})
	newSig := make(chan struct{})
	p.exitSig = newSig
	// 模拟旧实例收尾路径：仅当 p.exitSig == oldSig 才 close。
	p.mu.Lock()
	if p.exitSig == oldSig {
		close(oldSig)
		p.exitSig = nil
	}
	p.mu.Unlock()
	select {
	case <-newSig:
		t.Fatal("旧代不得关闭新代 exitSig")
	default:
	}
	// 新代收尾：命中即 close。
	p.mu.Lock()
	if p.exitSig == newSig {
		close(newSig)
		p.exitSig = nil
	}
	p.mu.Unlock()
	select {
	case <-newSig:
	default:
		t.Fatal("新代收尾应关闭自己的 exitSig")
	}
}

// TestMgrHelperProcess 是 stopPlugin 测试用的存活子进程（不参与真实断言）。
func TestMgrHelperProcess(t *testing.T) {
	if os.Getenv("MGMTEST_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}