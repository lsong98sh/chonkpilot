// 后台等待改造白盒（2026-11-06，统一异步执行专题稿 §10.1）：
//   - waitSpawnedRebuild 由「20ms→500ms 轮询 closing」改为「sharedChanged 广播 + stopCh + 90s 定时器」；
//   - waitEndpointReady 由「200ms Sleep 忙等」改为「后台探测 goroutine + 指数退避 timer」。
package mcpgateway

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// TestWaitSpawnedRebuildWakesOnBroadcast：closing 复位并广播 sharedChanged → 等待立即返回
// （不依赖轮询间隔）。
func TestWaitSpawnedRebuildWakesOnBroadcast(t *testing.T) {
	prov := &proxyProvider{name: "x", stopCh: make(chan struct{})}
	prov.closing.Store(true)
	g := &Gateway{}
	go func() {
		time.Sleep(20 * time.Millisecond)
		prov.closing.Store(false)
		prov.broadcastShared()
	}()
	start := time.Now()
	if !g.waitSpawnedRebuild(prov) {
		t.Fatal("closing 复位后 waitSpawnedRebuild 应返回 true")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("等待耗时 %v：应被 sharedChanged 立即唤醒（不得依赖轮询）", d)
	}
}

// TestWaitSpawnedRebuildStopsOnProviderClose：provider Close（stopCh 关闭）→ 等待立即返回 false。
func TestWaitSpawnedRebuildStopsOnProviderClose(t *testing.T) {
	prov := &proxyProvider{name: "x", stopCh: make(chan struct{})}
	prov.closing.Store(true)
	g := &Gateway{}
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(prov.stopCh)
	}()
	start := time.Now()
	if g.waitSpawnedRebuild(prov) {
		t.Fatal("provider 已 Close 时 waitSpawnedRebuild 应返回 false")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("等待耗时 %v：应被 stopCh 立即唤醒", d)
	}
}

// TestWaitEndpointReadySucceedsWithListener：已有可连端点 → 探测成功返回 nil。
func TestWaitEndpointReadySucceedsWithListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := waitEndpointReady(ctx, "http://"+ln.Addr().String()+"/mcp", nil); err != nil {
		t.Fatalf("waitEndpointReady: %v", err)
	}
}

// TestWaitEndpointReadyCtxCancel：端点不可连 + ctx 取消 → 立即返回 ctx.Err()（后台探测
// goroutine 不得让调用方卡在固定睡眠上）。
func TestWaitEndpointReadyCtxCancel(t *testing.T) {
	// 绑定并立即关闭，取一个"确定无人监听"的端口（避免固定端口被占用导致语义不确定）。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = waitEndpointReady(ctx, "http://"+addr+"/mcp", nil)
	if err == nil {
		t.Fatal("不可连端点 + ctx 取消应返回错误")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("ctx 取消后等待耗时 %v（应近即时返回）", d)
	}
}

// TestWaitEndpointReadyProcessExited：自持子进程已退出 → 立即失败（保留「子进程退出即失败」判据）。
func TestWaitEndpointReadyProcessExited(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	exited := &atomic.Bool{}
	exited.Store(true)
	start := time.Now()
	err = waitEndpointReady(context.Background(), "http://"+addr+"/mcp", exited)
	if err == nil {
		t.Fatal("子进程已退出时应返回错误")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("子进程退出后等待耗时 %v（应近即时失败）", d)
	}
}
