// Package lifecycle 提供可复用的资源生命周期原语（Scope / Kernel）。
//
// Scope 是一个有父子关系、可取消、可等待、可注册逆序 disposer 的生命周期域：
//
//	root := lifecycle.NewScope("app")
//	root.Defer(func(ctx context.Context) error { bus.Close(); return nil }) // 先注册 → 最后执行
//	root.Go(func(ctx context.Context) error { ... })                       // 登记 goroutine
//	child := root.Child("workspace")                                       // 父停 → 停子
//	child.Defer(func(context.Context) error { ws.Stop(); return nil })
//	_ = root.Stop(ctx)                                                     // 幂等
//
// 停止顺序：cancel 自身 ctx → 按**子 scope 逆创建序**停止 → 等待 Go goroutine
// （受 ctx 超时）→ 按**注册逆序（LIFO）**执行 disposer（受 ctx）→ 聚合错误
// （errors.Join）。Stop 幂等；并发 Stop 的后续调用等待首个 Stop 完成并复用结果。
//
// Kernel 在 Scope 之上提供拓扑排序的插件启停编排：进程内模块（bus/workspace/persist/
// files/agent 等）以 Plugin 形式接入，由 Kernel 按依赖序启动、逆序停止。
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
)

// Scope 是一个生命周期域（并发安全）。
//
// 字段说明：
//   - ctx/cancel：域上下文；Stop 第一步即 cancel（父 ctx 取消也会传播到子域）。
//   - stopDone：Stop 完成后 close（并发 Stop 的等待锚点）。
//   - Done() 返回 ctx.Done()（取消信号，不等待 goroutine 收尾；完整收尾用 Wait）。
type Scope struct {
	name   string
	parent *Scope
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	stopping bool
	stopped  bool
	children []*Scope
	defers   []deferEntry
	nextDef  uint64
	errs     []error // 全部错误（含 goroutine 返回 / panic）
	firstErr error   // 首个错误（Err() 返回它）
	stopErr  error   // Stop 的聚合结果（Stop() 返回它）

	wg       sync.WaitGroup
	stopDone chan struct{}
}

type deferEntry struct {
	id uint64
	fn func(context.Context) error
}

// NewScope 创建根 Scope（自带 context.WithCancel(context.Background())）。
func NewScope(name string) *Scope {
	ctx, cancel := context.WithCancel(context.Background())
	return &Scope{
		name:     name,
		ctx:      ctx,
		cancel:   cancel,
		stopDone: make(chan struct{}),
	}
}

// Child 创建并登记子 Scope（父 Stop 会停子）。
//
// 子域的 ctx 派生自父 ctx：父 cancel（含 Stop）会立即传播；即使调用方未显式
// 停止子域，父 Stop 仍会按逆创建序调用子域的 Stop（执行其 disposer / 等 Go）。
func (s *Scope) Child(name string) *Scope {
	ctx, cancel := context.WithCancel(s.ctx)
	c := &Scope{
		name:     name,
		parent:   s,
		ctx:      ctx,
		cancel:   cancel,
		stopDone: make(chan struct{}),
	}
	s.mu.Lock()
	s.children = append(s.children, c)
	s.mu.Unlock()
	return c
}

// Context 返回域上下文（Stop / 父停止时 Done）。
func (s *Scope) Context() context.Context { return s.ctx }

// Done 返回域上下文结束信号（Stop 第一步 cancel 即关闭；不等待 goroutine 收尾）。
// 需要等待完整收尾请用 Wait。
func (s *Scope) Done() <-chan struct{} { return s.ctx.Done() }

// Name 返回域名称（诊断用）。
func (s *Scope) Name() string { return s.name }

// Stopped 报告 Stop 是否已发起（含已完成）；一旦为 true 不会再接受 Go / Defer。
func (s *Scope) Stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping || s.stopped
}

// Err 返回域内记录的首个错误（Go 返回 / panic / 停止阶段的错误在 Stop 完成后可见）。
func (s *Scope) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstErr
}

// Go 登记一个受域管理的 goroutine。
//
// 返回 false = 域已停止（或正在停止），fn 不会执行。
// fn 返回非 nil error 或 panic（recover 成 error，附堆栈）→ 记录首个错误；
// Stop 会等待全部已登记的 goroutine 退出（受传入 ctx 超时约束）。
func (s *Scope) Go(fn func(context.Context) error) bool {
	if fn == nil {
		return false
	}
	s.mu.Lock()
	if s.stopping || s.stopped {
		s.mu.Unlock()
		return false
	}
	s.wg.Add(1) // 在锁内登记：Stop 置 stopping 后不会再 Add
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				s.recordErr(fmt.Errorf("scope %q: panic: %v\n%s", s.name, r, debug.Stack()))
			}
		}()
		if err := fn(s.ctx); err != nil {
			s.recordErr(err)
		}
	}()
	return true
}

// Defer 注册一个 disposer：Stop 时按**注册逆序（LIFO）**执行。
//
// 返回注销函数（可选调用）：注销后该 disposer 不再执行；域已停止时返回 no-op。
func (s *Scope) Defer(fn func(context.Context) error) func() {
	if fn == nil {
		return func() {}
	}
	s.mu.Lock()
	if s.stopping || s.stopped {
		s.mu.Unlock()
		return func() {}
	}
	s.nextDef++
	id := s.nextDef
	s.defers = append(s.defers, deferEntry{id: id, fn: fn})
	s.mu.Unlock()

	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, e := range s.defers {
			if e.id == id {
				s.defers = append(s.defers[:i], s.defers[i+1:]...)
				return
			}
		}
	}
}

// Stop 停止本域并收尾（幂等）。
//
// 执行顺序：
//  1. cancel 本域 ctx；
//  2. 按子域**逆创建序**调用 Child.Stop（各自执行自己的收尾）；
//  3. 等待本域 Go goroutine 退出（受 ctx 超时约束）；
//  4. 按**注册逆序**执行 disposer（受 ctx 超时约束，超时后跳过剩余）；
//  5. 聚合上述错误（errors.Join）并缓存；后续 Stop 调用直接返回同一结果。
//
// 并发调用：首个调用执行收尾，其余调用等待 stopDone（受各自 ctx）后复用结果。
func (s *Scope) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.stopped {
		err := s.stopErr
		s.mu.Unlock()
		return err
	}
	if s.stopping {
		done := s.stopDone
		s.mu.Unlock()
		select {
		case <-done:
			s.mu.Lock()
			err := s.stopErr
			s.mu.Unlock()
			return err
		case <-ctx.Done():
			return fmt.Errorf("scope %q: wait for stop: %w", s.name, ctx.Err())
		}
	}
	s.stopping = true
	children := append([]*Scope(nil), s.children...)
	s.mu.Unlock()

	// 1) cancel 自身（父子传播）。
	s.cancel()

	var errs []error

	// 2) 子域逆创建序停止。
	for i := len(children) - 1; i >= 0; i-- {
		if err := children[i].Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	// 3) 等待本域 Go goroutine（WaitGroup.Wait 不感知 ctx → 用 channel + select）。
	waitDone := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-ctx.Done():
		errs = append(errs, fmt.Errorf("scope %q: wait goroutines: %w", s.name, ctx.Err()))
	}

	// 4) disposer LIFO（每次弹出栈顶；ctx 到期即停止并记录）。
	for {
		if ctx.Err() != nil {
			errs = append(errs, fmt.Errorf("scope %q: defer disposers: %w", s.name, ctx.Err()))
			break
		}
		s.mu.Lock()
		n := len(s.defers)
		var e deferEntry
		if n > 0 {
			e = s.defers[n-1]
			s.defers = s.defers[:n-1]
		}
		s.mu.Unlock()
		if n == 0 {
			break
		}
		if err := e.fn(ctx); err != nil {
			errs = append(errs, fmt.Errorf("scope %q: disposer: %w", s.name, err))
		}
	}

	// 5) 聚合 + 发布完成信号。
	s.mu.Lock()
	errs = append(errs, s.errs...)
	if s.firstErr == nil && len(errs) > 0 {
		s.firstErr = errs[0]
	}
	s.stopErr = errors.Join(errs...)
	s.stopping = false
	s.stopped = true
	close(s.stopDone)
	s.mu.Unlock()

	// 从父域登记表移除（避免父域长期持有已停子域）。
	if s.parent != nil {
		s.parent.mu.Lock()
		for i, c := range s.parent.children {
			if c == s {
				s.parent.children = append(s.parent.children[:i], s.parent.children[i+1:]...)
				break
			}
		}
		s.parent.mu.Unlock()
	}
	return s.stopErr
}

// Wait 等待本域 Stop 完成并返回其结果；ctx 到期仍未完成 → 返回 ctx.Err()。
//
// 注意：本方法不会触发 Stop；请先调用 Stop（或在其他 goroutine 中调用）。
// 域从未停止且 ctx 无 deadline 时会一直等待。
func (s *Scope) Wait(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-s.stopDone:
		s.mu.Lock()
		err := s.stopErr
		s.mu.Unlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Scope) recordErr(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.errs = append(s.errs, err)
	s.mu.Unlock()
}
