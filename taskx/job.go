package taskx

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Job 是单次调用的句柄。Go 立即返回，调用方无需 Wait；
// Report / Arm / Cancel 均可在任意 goroutine 调用。
type Job[T any] struct {
	spec   Spec
	h      Handler[T]
	action Action[T]

	ctx    context.Context
	cancel context.CancelCauseFunc

	// mu 保护取消/终态/钩子状态。handler 回调期间不持锁。
	mu         sync.Mutex
	cause      error
	terminated bool
	detached   bool
	hook       func(error)
	hookFired  bool

	// activity 只由 Report 原子递增，不做业务判断、不改变定时器。
	activity atomic.Uint64

	// 设点请求由 Action 侧写入，壳的事件循环取用。
	armMu   sync.Mutex
	armDur  time.Duration
	armSet  bool
	armWake chan struct{}

	// 仅由壳的 goroutine 访问。
	timer Timer

	// resultSentHook 仅供同包测试同步「action 结果已投递」时机；生产恒为 nil。
	resultSentHook atomic.Pointer[func()]
}

// Go 启动单次调用外壳并立即返回 Job。
//
// 外壳自身及每次 attempt 各占一个独立 goroutine；Handler 回调都在壳的
// goroutine 中串行发生。spec.Timer 为 nil 时使用 SystemTimer()。
func Go[T any](ctx context.Context, spec Spec, h Handler[T], action Action[T]) *Job[T] {
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil {
		panic("taskx: nil Handler")
	}
	if action == nil {
		panic("taskx: nil Action")
	}
	if spec.Timer == nil {
		spec.Timer = SystemTimer()
	}
	j := &Job[T]{
		spec:    spec,
		h:       h,
		action:  action,
		hook:    spec.OnCancel,
		armWake: make(chan struct{}, 1),
	}
	j.ctx, j.cancel = context.WithCancelCause(ctx)
	go j.run()
	return j
}

// Report 上报一次活动（非阻塞、幂等）。只更新内部活动标记，
// 不改变定时器、不触发任何回调或业务判断。
func (j *Job[T]) Report() { j.activity.Add(1) }

// Arm 重设定时器：d>0 时在 d 后由壳调用 OnTick；d<=0 等于 StopTimer。
// 通常由域层在 Action 内调用；壳已终结（含已转异步）后为 no-op。
func (j *Job[T]) Arm(d time.Duration) {
	j.mu.Lock()
	active := !j.terminated
	j.mu.Unlock()
	if !active {
		return
	}
	j.armMu.Lock()
	j.armDur = d
	j.armSet = true
	j.armMu.Unlock()
	select {
	case j.armWake <- struct{}{}:
	default:
	}
}

// StopTimer 取消尚未到点的定时器（等价于 Arm(0)）。
func (j *Job[T]) StopTimer() { j.Arm(0) }

// Cancel 取消调用，原因固定为 ErrCancelledByUser。
func (j *Job[T]) Cancel() { j.CancelWith(ErrCancelledByUser) }

// CancelWith 取消调用：首次 cause 生效，后续调用为 no-op；终态后（未转异步）也是 no-op。
//
// 取消会取消 Action 的 ctx，并触发一次取消钩子。转异步之后句柄仍可取消，
// 只是不再产生 OnError。cause 为 nil 时按 context.Canceled 处理。
func (j *Job[T]) CancelWith(cause error) {
	if cause == nil {
		cause = context.Canceled
	}
	j.mu.Lock()
	if j.cause != nil || (j.terminated && !j.detached) {
		j.mu.Unlock()
		return
	}
	j.cause = cause
	j.mu.Unlock()

	j.cancel(cause)
	j.fireCancelHook(cause)
}

// Cause 返回当前取消原因；未取消时返回 nil。
// 调用方 ctx 自身取消/超时时也会反映对应 cause（context.Canceled / DeadlineExceeded）。
func (j *Job[T]) Cause() error {
	j.mu.Lock()
	c := j.cause
	j.mu.Unlock()
	if c != nil {
		return c
	}
	if j.ctx.Err() == nil {
		return nil
	}
	if cc := context.Cause(j.ctx); cc != nil {
		return cc
	}
	return j.ctx.Err()
}

// Cancelled 返回调用是否已取消（含调用方 ctx 取消）。
func (j *Job[T]) Cancelled() bool { return j.Cause() != nil }

// Detached 返回外壳是否已转异步终结。
func (j *Job[T]) Detached() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.detached
}

// SetCancelHook 设置取消钩子（幂等，只触发一次）。
// 应在 Cancel 之前设置；若已触发取消则忽略，不补发。
func (j *Job[T]) SetCancelHook(h func(error)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.hookFired {
		return
	}
	j.hook = h
}

func (j *Job[T]) fireCancelHook(cause error) {
	j.mu.Lock()
	if j.hookFired {
		j.mu.Unlock()
		return
	}
	j.hookFired = true
	h := j.hook
	j.mu.Unlock()
	if h != nil {
		// 不阻塞 Cancel：钩子可能做关闭进程/连接等慢操作。
		go h(cause)
	}
}

// ---- 内部实现 ----

type attemptResult[T any] struct {
	value T
	err   error
}

type outcomeKind uint8

const (
	outcomeComplete outcomeKind = iota
	outcomeError
	outcomeRetry
	outcomeDetached
)

type attemptOutcome[T any] struct {
	kind  outcomeKind
	value T
	err   error
	cause Cause
	wait  time.Duration
	// keepChild 表示 action 可能仍在运行，转异步时必须保留其子 ctx 以便后续 Cancel 触达。
	keepChild bool
}

// run 是壳的主循环：预检取消 → 一次 attempt → 处置结果 → 下一次 attempt。
func (j *Job[T]) run() {
	attempts := 0
	for {
		if err := j.stopErr(); err != nil {
			j.terminateError(err, causeOfStop(err))
			return
		}
		attempts++
		out := j.runAttempt(attempts)
		switch out.kind {
		case outcomeComplete:
			j.terminateComplete(out.value)
			return
		case outcomeError:
			j.terminateError(out.err, out.cause)
			return
		case outcomeDetached:
			j.terminateDetached()
			return
		case outcomeRetry:
			if !j.sleep(out.wait) {
				err := j.stopErr()
				if err == nil {
					err = context.Canceled
				}
				j.terminateError(err, causeOfStop(err))
				return
			}
		}
	}
}

// runAttempt 执行一次 action，并在事件循环中处理 timer/设点/取消/结果。
// 返回 outcomeRetry 表示预算允许、由外层等待退避后再起一次 attempt。
func (j *Job[T]) runAttempt(attempts int) attemptOutcome[T] {
	actx, cancel := context.WithCancelCause(j.ctx)
	done := make(chan attemptResult[T], 1) // 带缓冲：Action 永不因投递而阻塞
	handoff := false
	defer func() {
		// 转异步时保留子 ctx，让后台 action 仍能被后续 Cancel 触达。
		if !handoff {
			cancel(nil)
		}
	}()

	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- attemptResult[T]{err: fmt.Errorf("taskx: action panic: %v", p)}
			}
		}()
		v, err := j.action(actx, j)
		done <- attemptResult[T]{value: v, err: err}
		j.notifyResultSent()
	}()

	finish := func(out attemptOutcome[T]) attemptOutcome[T] {
		if out.kind == outcomeDetached && out.keepChild {
			handoff = true
		}
		return out
	}

	var tickC <-chan time.Time
	var tickDur time.Duration

	for {
		if d, ok := j.takeArm(); ok {
			tickC, tickDur = j.resetTimer(d)
		}
		// 两段式：先非阻塞看结果，保证「成功优先」。
		if r, ok := recvResult(done); ok {
			return finish(j.attemptOutcome(r, attempts))
		}

		select {
		case r := <-done:
			return finish(j.attemptOutcome(r, attempts))
		case <-j.ctx.Done():
			if r, ok := recvResult(done); ok {
				return finish(j.attemptOutcome(r, attempts))
			}
			err := j.stopErr()
			if err == nil {
				err = context.Canceled
			}
			return outcomeErrorOf[T](err, causeOfStop(err))
		case <-j.armWake:
			// 回到循环顶部取设点请求。
		case <-tickC:
			tickC = nil
			if r, ok := recvResult(done); ok {
				return finish(j.attemptOutcome(r, attempts))
			}
			switch j.h.OnTick(j.ctx) {
			case Continue:
				// 重设同一点；d<=0（不会发生）时等域层下一次 Arm。
				if tickDur > 0 {
					tickC, tickDur = j.resetTimer(tickDur)
				}
			case Fail:
				if err := j.stopErr(); err != nil {
					return outcomeErrorOf[T](err, causeOfStop(err))
				}
				return outcomeErrorOf[T](ErrTickFailed, CauseHandler)
			case Retry:
				if attempts >= j.limit() {
					if err := j.stopErr(); err != nil {
						return outcomeErrorOf[T](err, causeOfStop(err))
					}
					return outcomeErrorOf[T](ErrExhausted, CauseExhausted)
				}
				j.stopTimer()
				return attemptOutcome[T]{kind: outcomeRetry, wait: j.backoff(attempts)}
			case Detach:
				if err := j.stopErr(); err != nil {
					return outcomeErrorOf[T](err, causeOfStop(err))
				}
				if !j.spec.Async {
					return outcomeErrorOf[T](ErrTickFailed, CauseHandler)
				}
				return finish(attemptOutcome[T]{kind: outcomeDetached, keepChild: true})
			case Cancel:
				j.CancelWith(ErrCancelledByHandler)
				return outcomeErrorOf[T](ErrCancelledByHandler, CauseCancelled)
			default:
				return outcomeErrorOf[T](ErrTickFailed, CauseHandler)
			}
		}
	}
}

// attemptOutcome 把一次 attempt 的结果（成功 / 失败 / 裁决）转换为外部动作。
func (j *Job[T]) attemptOutcome(r attemptResult[T], attempts int) attemptOutcome[T] {
	if r.err == nil {
		return attemptOutcome[T]{kind: outcomeComplete, value: r.value}
	}
	// 取消优先于内部失败，但成功已经在上方先行。
	if err := j.stopErr(); err != nil {
		return outcomeErrorOf[T](err, causeOfStop(err))
	}
	if attempts >= j.limit() {
		cause := CauseFailed
		if j.spec.Retries > 0 {
			cause = CauseExhausted
		}
		return outcomeErrorOf[T](r.err, cause)
	}
	switch j.h.OnAttemptError(j.ctx, attempts, r.err) {
	case Fail:
		if err := j.stopErr(); err != nil {
			return outcomeErrorOf[T](err, causeOfStop(err))
		}
		return outcomeErrorOf[T](r.err, causeOfFailure(r.err))
	case Retry:
		return attemptOutcome[T]{kind: outcomeRetry, wait: j.backoff(attempts)}
	case Continue:
		// OnAttemptError 的 Continue 语义：不等待退避，立即再试。
		return attemptOutcome[T]{kind: outcomeRetry}
	case Detach:
		if err := j.stopErr(); err != nil {
			return outcomeErrorOf[T](err, causeOfStop(err))
		}
		if !j.spec.Async {
			return outcomeErrorOf[T](r.err, causeOfFailure(r.err))
		}
		return attemptOutcome[T]{kind: outcomeDetached}
	case Cancel:
		j.CancelWith(ErrCancelledByHandler)
		return outcomeErrorOf[T](ErrCancelledByHandler, CauseCancelled)
	default:
		return outcomeErrorOf[T](r.err, causeOfFailure(r.err))
	}
}

func outcomeErrorOf[T any](err error, cause Cause) attemptOutcome[T] {
	return attemptOutcome[T]{kind: outcomeError, err: err, cause: cause}
}

func recvResult[T any](done <-chan attemptResult[T]) (attemptResult[T], bool) {
	select {
	case r := <-done:
		return r, true
	default:
		return attemptResult[T]{}, false
	}
}

func (j *Job[T]) notifyResultSent() {
	if fn := j.resultSentHook.Load(); fn != nil {
		(*fn)()
	}
}

// stopErr 返回外壳应采用的停止原因：显式 Cancel 优先，其次是调用方 ctx 的 cause。
func (j *Job[T]) stopErr() error {
	j.mu.Lock()
	c := j.cause
	j.mu.Unlock()
	if c != nil {
		return c
	}
	if j.ctx.Err() == nil {
		return nil
	}
	if cc := context.Cause(j.ctx); cc != nil {
		return cc
	}
	return j.ctx.Err()
}

func causeOfStop(err error) Cause {
	if errors.Is(err, context.DeadlineExceeded) {
		return CauseTimeout
	}
	return CauseCancelled
}

func causeOfFailure(err error) Cause {
	if errors.Is(err, context.DeadlineExceeded) {
		return CauseTimeout
	}
	return CauseFailed
}

// limit 返回实际尝试次数上限：min(1+Retries, AttemptLimits)。
// 计算避免 Retries 过大时的整数溢出。
func (j *Job[T]) limit() int {
	retries := j.spec.Retries
	if retries < 0 {
		retries = 0
	}
	limit := 1
	if retries > 0 {
		if retries >= math.MaxInt-1 {
			limit = math.MaxInt
		} else {
			limit = 1 + retries
		}
	}
	if j.spec.AttemptLimits > 0 && j.spec.AttemptLimits < limit {
		limit = j.spec.AttemptLimits
	}
	return limit
}

func (j *Job[T]) backoff(attempt int) time.Duration {
	if j.spec.Backoff == nil {
		return 0
	}
	if d := j.spec.Backoff(attempt); d > 0 {
		return d
	}
	return 0
}

// sleep 使用单一定时器等待退避；取消可立即打断。
func (j *Job[T]) sleep(d time.Duration) bool {
	if j.stopErr() != nil {
		return false
	}
	if d <= 0 {
		return true
	}
	t := j.spec.Timer.New(d)
	select {
	case <-t.C():
		return true
	case <-j.ctx.Done():
		t.Stop()
		return false
	}
}

func (j *Job[T]) takeArm() (time.Duration, bool) {
	j.armMu.Lock()
	defer j.armMu.Unlock()
	if !j.armSet {
		return 0, false
	}
	d := j.armDur
	j.armSet = false
	j.armDur = 0
	return d, true
}

// resetTimer 只在壳 goroutine 中调用。
func (j *Job[T]) resetTimer(d time.Duration) (<-chan time.Time, time.Duration) {
	j.stopTimer()
	if d <= 0 {
		return nil, 0
	}
	t := j.spec.Timer.New(d)
	j.timer = t
	return t.C(), d
}

// stopTimer 只在壳 goroutine 中调用。
func (j *Job[T]) stopTimer() {
	if j.timer != nil {
		j.timer.Stop()
		j.timer = nil
	}
}

func (j *Job[T]) beginTerminal(detached bool) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.terminated {
		return false
	}
	j.terminated = true
	j.detached = detached
	return true
}

func (j *Job[T]) terminateComplete(v T) {
	if !j.beginTerminal(false) {
		return
	}
	j.stopTimer()
	j.h.OnComplete(j.ctx, v)
}

func (j *Job[T]) terminateDetached() {
	if !j.beginTerminal(true) {
		return
	}
	j.stopTimer()
	var zero T
	j.h.OnComplete(j.ctx, zero)
}

func (j *Job[T]) terminateError(err error, cause Cause) {
	if !j.beginTerminal(false) {
		return
	}
	j.stopTimer()
	if err == nil {
		err = context.Canceled
	}
	j.h.OnError(j.ctx, err, cause)
}
