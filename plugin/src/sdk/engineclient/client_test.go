package engineclient

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 就绪事件唤醒：spawn 后后台探测到 ready → Ensure 及时返回（不固定 Sleep 300ms）。
func TestEnsureReadyEvent(t *testing.T) {
	var ready atomic.Bool
	var spawns atomic.Int32
	c := New(Options{StartTimeout: 2 * time.Second, Socket: "sock"})
	c.spawnFn = func() error {
		spawns.Add(1)
		go func() {
			time.Sleep(20 * time.Millisecond)
			ready.Store(true) // 模拟引擎开始监听
		}()
		return nil
	}
	c.pingFn = func(context.Context) error {
		if ready.Load() {
			return nil
		}
		return errors.New("not ready")
	}

	start := time.Now()
	if err := c.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("应由 ready 事件唤醒，耗时 %v", elapsed)
	}
	if got := spawns.Load(); got != 1 {
		t.Fatalf("spawn 次数 = %d, want 1", got)
	}
}

// 并发 Ensure → 只 spawn 一次（共享 startup；锁内二次 ping + starting 检查）。
func TestEnsureConcurrentSingleSpawn(t *testing.T) {
	var ready atomic.Bool
	var spawns atomic.Int32
	c := New(Options{StartTimeout: 2 * time.Second, Socket: "sock"})
	c.spawnFn = func() error {
		spawns.Add(1)
		go func() {
			time.Sleep(20 * time.Millisecond)
			ready.Store(true)
		}()
		return nil
	}
	c.pingFn = func(context.Context) error {
		if ready.Load() {
			return nil
		}
		return errors.New("not ready")
	}

	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.Ensure(context.Background())
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Ensure[%d]: %v", i, err)
		}
	}
	if got := spawns.Load(); got != 1 {
		t.Fatalf("并发 Ensure 应只 spawn 一次，实际 %d", got)
	}
}

// StartTimeout 到点 → 明确错误（单 timer，不无限等）。
func TestEnsureStartTimeout(t *testing.T) {
	c := New(Options{StartTimeout: 250 * time.Millisecond, Socket: "sock"})
	c.spawnFn = func() error { return nil }
	c.pingFn = func(context.Context) error { return errors.New("not ready") }

	start := time.Now()
	err := c.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "引擎未就绪") {
		t.Fatalf("超时应回「引擎未就绪」: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时等待异常: %v", elapsed)
	}
}

// spawn 失败 → 直接返回 spawn 错误（不进入等待）。
func TestEnsureSpawnError(t *testing.T) {
	c := New(Options{StartTimeout: 2 * time.Second, Socket: "sock"})
	c.spawnFn = func() error { return errors.New("引擎缺失") }
	c.pingFn = func(context.Context) error { return errors.New("not ready") }

	if err := c.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), "引擎缺失") {
		t.Fatalf("spawn 失败应原样返回: %v", err)
	}
}

// ctx 取消 → 等待及时返回 ctx 错误。
func TestEnsureContextCanceled(t *testing.T) {
	c := New(Options{StartTimeout: 300 * time.Millisecond, Socket: "sock"})
	c.spawnFn = func() error { return nil }
	c.pingFn = func(context.Context) error { return errors.New("not ready") }

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err := c.Ensure(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回 context.Canceled: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("ctx 取消应及时返回，耗时 %v", elapsed)
	}
}

// 已就绪（首次 ping 成功）→ 不 spawn。
func TestEnsureAlreadyReady(t *testing.T) {
	var spawns atomic.Int32
	c := New(Options{StartTimeout: time.Second, Socket: "sock"})
	c.spawnFn = func() error { spawns.Add(1); return nil }
	c.pingFn = func(context.Context) error { return nil }
	if err := c.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if spawns.Load() != 0 {
		t.Fatal("已就绪不应 spawn")
	}
}