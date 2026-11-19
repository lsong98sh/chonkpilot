package lifecycle

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestScopeChildStopReverseCreationOrder(t *testing.T) {
	root := NewScope("root")
	var mu sync.Mutex
	var order []string
	record := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}

	mk := func(name string) *Scope {
		c := root.Child(name)
		c.Defer(func(context.Context) error {
			record(name + "-stop")
			return nil
		})
		return c
	}
	mk("a")
	mk("b")
	root.Defer(func(context.Context) error {
		record("root-stop")
		return nil
	})

	if err := root.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	want := []string{"b-stop", "a-stop", "root-stop"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

func TestScopeStopCancelsChildContext(t *testing.T) {
	root := NewScope("root")
	child := root.Child("child")
	select {
	case <-child.Done():
		t.Fatal("child context 不应在 Stop 前结束")
	default:
	}
	if err := root.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-child.Done():
	default:
		t.Fatal("父 Stop 后子 context 应已取消")
	}
	if !child.Stopped() {
		t.Fatal("父 Stop 应停子 scope")
	}
}

func TestScopeDeferLIFOAndUnregister(t *testing.T) {
	s := NewScope("s")
	var order []string
	s.Defer(func(context.Context) error { order = append(order, "a"); return nil })
	s.Defer(func(context.Context) error { order = append(order, "b"); return nil })
	unreg := s.Defer(func(context.Context) error { order = append(order, "c"); return nil })
	unreg() // 注销 c

	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := strings.Join(order, ","); got != "b,a" {
		t.Fatalf("disposer order = %q, want b,a", got)
	}
}

func TestScopeGoWaitsAndCancelsContext(t *testing.T) {
	s := NewScope("s")
	sawCancel := make(chan struct{})
	release := make(chan struct{})
	if !s.Go(func(ctx context.Context) error {
		<-ctx.Done()
		close(sawCancel)
		<-release
		return nil
	}) {
		t.Fatal("Go 应返回 true")
	}

	stopCh := make(chan error, 1)
	go func() { stopCh <- s.Stop(context.Background()) }()

	<-sawCancel // Stop 已 cancel，但 goroutine 仍未退出
	select {
	case <-stopCh:
		t.Fatal("Stop 不得在 Go goroutine 退出前返回")
	default:
	}
	close(release)
	select {
	case err := <-stopCh:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 未在 Go goroutine 退出后返回")
	}
}

func TestScopeStopIdempotentConcurrent(t *testing.T) {
	s := NewScope("s")
	var mu sync.Mutex
	n := 0
	s.Defer(func(context.Context) error {
		mu.Lock()
		n++
		mu.Unlock()
		return nil
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Stop(context.Background()); err != nil {
				t.Errorf("Stop: %v", err)
			}
		}()
	}
	wg.Wait()
	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("重复 Stop: %v", err)
	}
	mu.Lock()
	got := n
	mu.Unlock()
	if got != 1 {
		t.Fatalf("disposer 执行 %d 次，期望 1", got)
	}
	if !s.Stopped() {
		t.Fatal("Stopped 应为 true")
	}
}

func TestScopeStopTimeout(t *testing.T) {
	s := NewScope("s")
	block := make(chan struct{})
	if !s.Go(func(context.Context) error {
		<-block
		return nil
	}) {
		t.Fatal("Go 应返回 true")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := s.Stop(ctx)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, 期望 deadline exceeded", err)
	}
	close(block) // 放行后台 goroutine，避免泄漏
	if s.Err() == nil {
		t.Fatal("Err 应记录超时错误")
	}
}

func TestScopeGoAfterStopReturnsFalse(t *testing.T) {
	s := NewScope("s")
	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if s.Go(func(context.Context) error { return nil }) {
		t.Fatal("已停止的 scope 不得再接受 Go")
	}
	noop := s.Defer(func(context.Context) error { t.Fatal("不应执行"); return nil })
	noop()
}

func TestScopeGoErrorAndPanicRecovered(t *testing.T) {
	s := NewScope("s")
	if !s.Go(func(context.Context) error { return errors.New("boom-err") }) {
		t.Fatal("Go 应返回 true")
	}
	if !s.Go(func(context.Context) error { panic("boom-panic") }) {
		t.Fatal("Go 应返回 true")
	}
	err := s.Stop(context.Background())
	if err == nil {
		t.Fatal("Stop 应聚合 Go 错误")
	}
	if !strings.Contains(err.Error(), "boom-err") || !strings.Contains(err.Error(), "boom-panic") {
		t.Fatalf("聚合错误缺少内容: %v", err)
	}
	if s.Err() == nil {
		t.Fatal("Err 应记录首个错误")
	}
}

func TestScopeWait(t *testing.T) {
	s := NewScope("s")
	done := make(chan struct{})
	go func() {
		_ = s.Stop(context.Background())
		close(done)
	}()
	<-done
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if s.Name() != "s" {
		t.Fatalf("Name = %q", s.Name())
	}
}
