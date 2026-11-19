package lifecycle

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

type fakePlugin struct {
	id       string
	deps     []string
	startErr error
	events   *eventLog
	scope    *Scope
}

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(s string) {
	l.mu.Lock()
	l.events = append(l.events, s)
	l.mu.Unlock()
}

func (l *eventLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

func (p *fakePlugin) ID() string        { return p.id }
func (p *fakePlugin) Depends() []string { return p.deps }
func (p *fakePlugin) Start(_ context.Context, sc *Scope) error {
	p.scope = sc
	p.events.add("start:" + p.id)
	return p.startErr
}
func (p *fakePlugin) Stop(context.Context) error {
	p.events.add("stop:" + p.id)
	return nil
}

func TestKernelTopologicalStart(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	c := &fakePlugin{id: "c", deps: []string{"b"}, events: log}
	a := &fakePlugin{id: "a", events: log}
	b := &fakePlugin{id: "b", deps: []string{"a"}, events: log}
	for _, p := range []Plugin{c, a, b} {
		if err := k.Add(p); err != nil {
			t.Fatalf("Add(%s): %v", p.ID(), err)
		}
	}
	if k.Started() {
		t.Fatal("Started 初始应为 false")
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(log.snapshot(), ","); got != "start:a,start:b,start:c" {
		t.Fatalf("start order = %q", got)
	}
	if !k.Started() {
		t.Fatal("Started 应为 true")
	}
	if a.scope == nil || a.scope == b.scope {
		t.Fatal("每个插件应拿到独立子 Scope")
	}
	// 幂等 Start
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("重复 Start: %v", err)
	}
	if got := len(log.snapshot()); got != 3 {
		t.Fatalf("重复 Start 不应重复启动，events=%v", log.snapshot())
	}
}

func TestKernelUnknownDependency(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	if err := k.Add(&fakePlugin{id: "a", deps: []string{"ghost"}, events: log}); err != nil {
		t.Fatal(err)
	}
	err := k.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("Start = %v，期望 unknown dependency 错误", err)
	}
	if k.Started() {
		t.Fatal("失败时不应标记 Started")
	}
}

func TestKernelCycleDetected(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	_ = k.Add(&fakePlugin{id: "a", deps: []string{"b"}, events: log})
	_ = k.Add(&fakePlugin{id: "b", deps: []string{"a"}, events: log})
	err := k.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("Start = %v，期望 cycle 错误", err)
	}
}

func TestKernelRollbackOnStartFailure(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	a := &fakePlugin{id: "a", events: log}
	b := &fakePlugin{id: "b", deps: []string{"a"}, startErr: errors.New("boom"), events: log}
	if err := k.Add(a); err != nil {
		t.Fatal(err)
	}
	if err := k.Add(b); err != nil {
		t.Fatal(err)
	}
	err := k.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Start = %v", err)
	}
	got := strings.Join(log.snapshot(), ",")
	if got != "start:a,start:b,stop:a" {
		t.Fatalf("rollback events = %q", got)
	}
	if !a.scope.Stopped() {
		t.Fatal("失败时已启动插件的子 Scope 应停止")
	}
	if k.Started() {
		t.Fatal("失败时 Kernel 不应 Started")
	}
}

func TestKernelStopReverseAndIdempotent(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	a := &fakePlugin{id: "a", events: log}
	b := &fakePlugin{id: "b", deps: []string{"a"}, events: log}
	for _, p := range []Plugin{a, b} {
		if err := k.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	log.events = nil
	log.mu.Unlock()

	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := strings.Join(log.snapshot(), ","); got != "stop:b,stop:a" {
		t.Fatalf("stop order = %q", got)
	}
	if !a.scope.Stopped() || !b.scope.Stopped() {
		t.Fatal("插件子 Scope 应停止")
	}
	if !k.Scope().Stopped() {
		t.Fatal("Kernel 根 Scope 应停止")
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("重复 Stop: %v", err)
	}
	if err := k.Start(context.Background()); err == nil {
		t.Fatal("已停止的 Kernel 不应允许重新 Start")
	}
}

func TestKernelStopWithoutStartStopsRoot(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	a := &fakePlugin{id: "a", events: log}
	if err := k.Add(a); err != nil {
		t.Fatal(err)
	}
	disposed := false
	k.Scope().Defer(func(context.Context) error {
		disposed = true
		return nil
	})

	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop（未 Start）: %v", err)
	}
	if !disposed {
		t.Fatal("未 Start 直接 Stop 时 root disposer 必须执行")
	}
	if got := strings.Join(log.snapshot(), ","); got != "stop:a" {
		t.Fatalf("未 Start 直接 Stop 也应调用已登记插件 Stop，events=%q", got)
	}
	if !k.Scope().Stopped() {
		t.Fatal("Kernel 根 Scope 应停止")
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("重复 Stop: %v", err)
	}
	if got := strings.Join(log.snapshot(), ","); got != "stop:a" {
		t.Fatalf("重复 Stop 不应重复停止插件，events=%q", got)
	}
}

func TestKernelStopAfterStartFailureNoDuplicate(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	a := &fakePlugin{id: "a", events: log}
	b := &fakePlugin{id: "b", deps: []string{"a"}, startErr: errors.New("boom"), events: log}
	for _, p := range []Plugin{a, b} {
		if err := k.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	disposed := false
	k.Scope().Defer(func(context.Context) error {
		disposed = true
		return nil
	})

	if err := k.Start(context.Background()); err == nil {
		t.Fatal("Start 应失败")
	}
	if got := strings.Join(log.snapshot(), ","); got != "start:a,start:b,stop:a" {
		t.Fatalf("rollback events = %q", got)
	}

	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop（Start 失败后）: %v", err)
	}
	if !disposed {
		t.Fatal("Start 失败后 Stop 必须执行 root disposer")
	}
	if got := strings.Join(log.snapshot(), ","); got != "start:a,start:b,stop:a" {
		t.Fatalf("Start 失败后 Stop 不应重复停止插件，events=%q", got)
	}
	if !k.Scope().Stopped() {
		t.Fatal("Kernel 根 Scope 应停止")
	}
}

func TestKernelAddRejectsDuplicateAndAfterStart(t *testing.T) {
	log := &eventLog{}
	k := NewKernel("k")
	if err := k.Add(&fakePlugin{id: "a", events: log}); err != nil {
		t.Fatal(err)
	}
	if err := k.Add(&fakePlugin{id: "a", events: log}); err == nil {
		t.Fatal("重复 ID 应报错")
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := k.Add(&fakePlugin{id: "b", events: log}); err == nil {
		t.Fatal("Start 后 Add 应报错")
	}
	_ = k.Stop(context.Background())
}
