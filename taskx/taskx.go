package taskx

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrCancelledByUser 是 Cancel 使用的默认取消原因。
	ErrCancelledByUser = errors.New("taskx: cancelled by user")
	// ErrCancelledByHandler 是 Handler 返回 Cancel 裁决时使用的取消原因。
	ErrCancelledByHandler = errors.New("taskx: cancelled by handler")
	// ErrTickFailed 是 OnTick 返回 Fail（或 Detach 被 Async=false 拒绝）时的终态错误。
	ErrTickFailed = errors.New("taskx: tick verdict failed")
	// ErrExhausted 是尝试预算耗尽且没有更具体的 action 错误时使用的终态错误。
	ErrExhausted = errors.New("taskx: attempts exhausted")
)

// Spec 是单次调用的机制参数（只放机制，不放业务）。
type Spec struct {
	// Async 表示是否允许转异步。Handler 返回 Detach 时由外壳校验；
	// false 时 Detach 按 Fail 处理。
	Async bool
	// AttemptLimits 是尝试次数硬上限；<=0 表示不设上限。
	AttemptLimits int
	// Retries 是重试次数（不含首次）；<=0 表示不重试。
	// 实际尝试上限 = min(1+Retries, AttemptLimits)。
	Retries int
	// Timer 是唯一的定时器工厂；nil 时使用 SystemTimer()。
	// 注入假时钟即可在测试中推进时间。
	Timer TimerFactory
	// Backoff 可选，返回第 attempt 次失败后的等待时长；
	// nil 或返回值 <=0 表示立即重试。
	Backoff func(attempt int) time.Duration
	// OnCancel 可选，取消钩子；与 Job.SetCancelHook 二选一即可，
	// 用于让非 ctx-aware 资源（子进程、连接等）也能停止。
	// 钩子保证只触发一次，且在独立 goroutine 中执行，不阻塞 Cancel。
	OnCancel func(cause error)
}

// Verdict 是 Handler 对内部事件（尝试失败 / 定时器到点）的裁决。
type Verdict int

const (
	// Fail 终止调用，走 OnError。
	Fail Verdict = iota
	// Retry 在退避后重试（OnAttemptError 语义），或按当前退避重试（OnTick 语义）。
	Retry
	// Continue 继续等待：OnTick 下重设同一点；OnAttemptError 下立即重试。
	Continue
	// Detach 转异步；Async=false 时按 Fail 处理。
	Detach
	// Cancel 取消调用；原因固定为 ErrCancelledByHandler。
	Cancel
)

// Cause 是 OnError 的原因分类。
type Cause int

const (
	// CauseNone 保留值，OnError 不会使用。
	CauseNone Cause = iota
	// CauseTimeout 表示调用方 ctx 的 deadline 到期。
	CauseTimeout
	// CauseFailed 表示 action 失败且不再重试。
	CauseFailed
	// CauseCancelled 表示显式取消。
	CauseCancelled
	// CauseExhausted 表示重试/尝试预算耗尽。
	CauseExhausted
	// CauseHandler 表示 Handler 的裁决直接终结了调用（目前用于 OnTick Fail）。
	CauseHandler
)

// Handler 是外壳与域层的唯一回调面。
//
// OnAttemptError 与 OnTick 在壳的事件循环 goroutine 中串行调用；
// OnComplete 与 OnError 互斥且各恰好一次。
type Handler[T any] interface {
	// OnAttemptError 在每次内部尝试失败后调用（预算耗尽的那次除外）。
	// attempt 从 1 开始；返回 Retry 会按 Backoff 等待后重试。
	OnAttemptError(ctx context.Context, attempt int, err error) Verdict
	// OnTick 在定时器到点时调用（在壳的 goroutine 中，不在 timer goroutine 中）。
	OnTick(ctx context.Context) Verdict
	// OnComplete 是成功终态；转异步时收到 T 的零值（占位）。
	OnComplete(ctx context.Context, v T)
	// OnError 是失败/取消终态。
	OnError(ctx context.Context, err error, cause Cause)
}

// Action 是单次业务尝试。ctx 随 Cancel 或调用方 ctx 取消；
// job 可用来 Arm 定时器或 Report 活动。
type Action[T any] func(ctx context.Context, job *Job[T]) (T, error)

// TimerFactory 创建单一定时器。实现可由假时钟替代。
type TimerFactory interface {
	New(d time.Duration) Timer
}

// Timer 是外壳使用的最小时钟接口。
type Timer interface {
	// C 返回到点通知通道（建议容量为 1；外壳只读取一次）。
	C() <-chan time.Time
	// Stop 停止定时器；已到点或已停止时返回 false。
	Stop() bool
}

// SystemTimer 返回基于 time.Timer 的工厂。
// Go 1.23+ 的 timer.Stop 不再需要调用方手动 drain。
func SystemTimer() TimerFactory { return systemTimerFactory{} }

type systemTimerFactory struct{}

func (systemTimerFactory) New(d time.Duration) Timer {
	return &systemTimer{timer: time.NewTimer(d)}
}

type systemTimer struct {
	timer *time.Timer
}

func (t *systemTimer) C() <-chan time.Time { return t.timer.C }

func (t *systemTimer) Stop() bool { return t.timer.Stop() }
