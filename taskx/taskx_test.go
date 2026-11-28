package taskx

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const waitTimeout = 2 * time.Second

var errBoom = errors.New("boom")

type errInfo struct {
	err   error
	cause Cause
}

// testHandler 记录回调并把裁决委托给测试函数。
type testHandler[T any] struct {
	completes chan T
	errors    chan errInfo
	attempts  chan int
	ticks     chan struct{}

	attemptVerdict func(attempt int, err error) Verdict
	tickVerdict    func() Verdict
}

func newTestHandler[T any]() *testHandler[T] {
	return &testHandler[T]{
		completes: make(chan T, 16),
		errors:    make(chan errInfo, 16),
		attempts:  make(chan int, 16),
		ticks:     make(chan struct{}, 16),
	}
}

func (h *testHandler[T]) OnAttemptError(_ context.Context, attempt int, err error) Verdict {
	h.attempts <- attempt
	if h.attemptVerdict != nil {
		return h.attemptVerdict(attempt, err)
	}
	return Fail
}

func (h *testHandler[T]) OnTick(context.Context) Verdict {
	select {
	case h.ticks <- struct{}{}:
	default:
	}
	if h.tickVerdict != nil {
		return h.tickVerdict()
	}
	return Continue
}

func (h *testHandler[T]) OnComplete(_ context.Context, v T) { h.completes <- v }

func (h *testHandler[T]) OnError(_ context.Context, err error, cause Cause) {
	h.errors <- errInfo{err: err, cause: cause}
}

func waitValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitTimeout):
		t.Fatal("超过 2s 未收到预期回调")
		var zero T
		return zero
	}
}

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitTimeout):
		t.Fatal("超过 2s 未收到同步信号")
	}
}

func assertNoValue[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s：不应发生，却收到 %v", what, v)
	default:
	}
}

// TestLifecycle 覆盖正常完成、内部重试后成功、重试耗尽、AttemptLimits 护栏。
func TestLifecycle(t *testing.T) {
	cases := []struct {
		name              string
		retries           int
		limits            int
		failTimes         int // <0 表示每次都失败
		wantAttempts      int32
		wantAttemptErrors int
		wantComplete      bool
		wantValue         int
		wantCause         Cause
	}{
		{name: "正常完成", retries: 0, failTimes: 0, wantAttempts: 1, wantAttemptErrors: 0, wantComplete: true, wantValue: 7},
		{name: "重试后成功", retries: 3, failTimes: 2, wantAttempts: 3, wantAttemptErrors: 2, wantComplete: true, wantValue: 7},
		{name: "重试耗尽", retries: 2, failTimes: -1, wantAttempts: 3, wantAttemptErrors: 2, wantCause: CauseExhausted},
		{name: "AttemptLimits护栏", retries: 10, limits: 2, failTimes: -1, wantAttempts: 2, wantAttemptErrors: 1, wantCause: CauseExhausted},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := NewFakeClock()
			h := newTestHandler[int]()
			h.attemptVerdict = func(int, error) Verdict { return Retry }

			var calls atomic.Int32
			action := func(context.Context, *Job[int]) (int, error) {
				n := calls.Add(1)
				if tc.failTimes < 0 || int(n) <= tc.failTimes {
					return 0, errBoom
				}
				return 7, nil
			}

			Go(context.Background(), Spec{
				Retries:       tc.retries,
				AttemptLimits: tc.limits,
				Timer:         clock,
			}, h, action)

			if tc.wantComplete {
				if got := waitValue(t, h.completes); got != tc.wantValue {
					t.Fatalf("OnComplete 值 = %d，期望 %d", got, tc.wantValue)
				}
				assertNoValue(t, h.errors, "成功路径的 OnError")
			} else {
				info := waitValue(t, h.errors)
				if info.cause != tc.wantCause {
					t.Fatalf("Cause = %v，期望 %v", info.cause, tc.wantCause)
				}
				if !errors.Is(info.err, errBoom) {
					t.Fatalf("OnError err = %v，期望包含 errBoom", info.err)
				}
				assertNoValue(t, h.completes, "失败路径的 OnComplete")
			}

			if got := calls.Load(); got != tc.wantAttempts {
				t.Fatalf("action 调用次数 = %d，期望 %d", got, tc.wantAttempts)
			}
			for i := 1; i <= tc.wantAttemptErrors; i++ {
				if got := waitValue(t, h.attempts); got != i {
					t.Fatalf("OnAttemptError attempt = %d，期望 %d", got, i)
				}
			}
			assertNoValue(t, h.attempts, "额外的 OnAttemptError")
		})
	}
}

// TestDetachThenCancel 覆盖转异步终态，以及之后 Cancel 仍生效且不再 OnError。
func TestDetachThenCancel(t *testing.T) {
	clock := NewFakeClock()
	h := newTestHandler[int]()
	h.attemptVerdict = func(int, error) Verdict { return Detach }

	hook := make(chan error, 4)
	var calls atomic.Int32
	action := func(context.Context, *Job[int]) (int, error) {
		calls.Add(1)
		return 0, errBoom
	}

	j := Go(context.Background(), Spec{
		Async:   true,
		Retries: 2,
		Timer:   clock,
		OnCancel: func(cause error) {
			hook <- cause
		},
	}, h, action)

	if got := waitValue(t, h.completes); got != 0 {
		t.Fatalf("转异步占位值 = %d，期望零值 0", got)
	}
	if !j.Detached() {
		t.Fatal("Detached() = false，期望 true")
	}
	if calls.Load() != 1 {
		t.Fatalf("action 调用次数 = %d，期望 1", calls.Load())
	}
	assertNoValue(t, h.errors, "转异步时的 OnError")

	sentinel := errors.New("cancel-after-detach")
	j.CancelWith(sentinel)
	if !j.Cancelled() || !errors.Is(j.Cause(), sentinel) {
		t.Fatalf("转异步后取消未生效：Cancelled=%v Cause=%v", j.Cancelled(), j.Cause())
	}
	if got := waitValue(t, hook); !errors.Is(got, sentinel) {
		t.Fatalf("取消钩子原因 = %v，期望 %v", got, sentinel)
	}

	// 第二次取消不改变首次 cause，也不再回调/报错。
	j.CancelWith(errors.New("second"))
	if !errors.Is(j.Cause(), sentinel) {
		t.Fatalf("first-cause-wins 失效：Cause=%v", j.Cause())
	}
	assertNoValue(t, h.completes, "转异步后的第二次 OnComplete")
	assertNoValue(t, h.errors, "转异步后的 OnError")
	assertNoValue(t, hook, "重复触发的取消钩子")
}

// TestCancelBeforeExecution 覆盖 Go 后立即取消。
func TestCancelBeforeExecution(t *testing.T) {
	h := newTestHandler[int]()
	action := func(ctx context.Context, _ *Job[int]) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}

	j := Go(context.Background(), Spec{}, h, action)
	j.Cancel()

	info := waitValue(t, h.errors)
	if info.cause != CauseCancelled {
		t.Fatalf("Cause = %v，期望 CauseCancelled", info.cause)
	}
	if !errors.Is(info.err, ErrCancelledByUser) {
		t.Fatalf("OnError err = %v，期望 ErrCancelledByUser", info.err)
	}
	if !j.Cancelled() || !errors.Is(j.Cause(), ErrCancelledByUser) {
		t.Fatalf("Cancel 后状态不对：Cancelled=%v Cause=%v", j.Cancelled(), j.Cause())
	}
	assertNoValue(t, h.completes, "取消路径的 OnComplete")
	assertNoValue(t, h.attempts, "取消路径的 OnAttemptError")
}

// TestCancelWhileRunning 覆盖执行中取消。
func TestCancelWhileRunning(t *testing.T) {
	h := newTestHandler[int]()
	started := make(chan struct{})
	action := func(ctx context.Context, _ *Job[int]) (int, error) {
		close(started)
		<-ctx.Done()
		return 0, ctx.Err()
	}

	j := Go(context.Background(), Spec{}, h, action)
	waitSignal(t, started)
	j.Cancel()

	info := waitValue(t, h.errors)
	if info.cause != CauseCancelled || !errors.Is(info.err, ErrCancelledByUser) {
		t.Fatalf("取消终态不对：cause=%v err=%v", info.cause, info.err)
	}
	assertNoValue(t, h.completes, "取消路径的 OnComplete")
	assertNoValue(t, h.attempts, "取消路径的 OnAttemptError")
}

// TestCancelDuringBackoff 覆盖退避等待中取消应立即收口。
func TestCancelDuringBackoff(t *testing.T) {
	clock := NewFakeClock()
	h := newTestHandler[int]()
	h.attemptVerdict = func(int, error) Verdict { return Retry }

	action := func(context.Context, *Job[int]) (int, error) { return 0, errBoom }

	j := Go(context.Background(), Spec{
		Retries: 5,
		Timer:   clock,
		Backoff: func(int) time.Duration { return 10 * time.Minute },
	}, h, action)

	if got := waitValue(t, h.attempts); got != 1 {
		t.Fatalf("首次 OnAttemptError attempt = %d，期望 1", got)
	}
	// 退避定时器由假时钟持有且未推进；Cancel 必须立即结束，而不是等 10 分钟。
	j.Cancel()

	info := waitValue(t, h.errors)
	if info.cause != CauseCancelled || !errors.Is(info.err, ErrCancelledByUser) {
		t.Fatalf("退避中取消终态不对：cause=%v err=%v", info.cause, info.err)
	}
	assertNoValue(t, h.attempts, "取消后的 OnAttemptError")
	assertNoValue(t, h.completes, "取消后的 OnComplete")
}

// TestSuccessPriority 覆盖 action 已返回成功、取消同时到达时仍交付真实结果。
func TestSuccessPriority(t *testing.T) {
	clock := NewFakeClock()
	h := &successPriorityHandler{
		completes:   make(chan int, 4),
		errors:      make(chan errInfo, 4),
		tickEntered: make(chan struct{}, 1),
		releaseTick: make(chan struct{}),
	}
	started := make(chan struct{})
	releaseAction := make(chan struct{})
	action := func(_ context.Context, job *Job[int]) (int, error) {
		job.Arm(time.Second)
		close(started)
		<-releaseAction
		return 42, nil
	}

	j := Go(context.Background(), Spec{Timer: clock}, h, action)

	// 让测试能得知「action 结果已投递到内部 done」。
	sent := make(chan struct{}, 1)
	fn := func() { sent <- struct{}{} }
	j.resultSentHook.Store(&fn)

	waitSignal(t, started)
	if !clock.WaitTimers(1, waitTimeout) {
		t.Fatal("定时器未安装")
	}
	clock.Advance(time.Second)
	waitSignal(t, h.tickEntered)

	// action 成功返回，结果进入缓冲 done；此时再取消，壳从 OnTick 返回后必须优先交付成功。
	close(releaseAction)
	waitSignal(t, sent)
	j.Cancel()
	close(h.releaseTick)

	if got := waitValue(t, h.completes); got != 42 {
		t.Fatalf("OnComplete 值 = %d，期望 42", got)
	}
	assertNoValue(t, h.errors, "成功优先路径的 OnError")
}

type successPriorityHandler struct {
	completes   chan int
	errors      chan errInfo
	tickEntered chan struct{}
	releaseTick chan struct{}
}

func (h *successPriorityHandler) OnAttemptError(context.Context, int, error) Verdict { return Fail }

func (h *successPriorityHandler) OnTick(context.Context) Verdict {
	h.tickEntered <- struct{}{}
	<-h.releaseTick
	return Continue
}

func (h *successPriorityHandler) OnComplete(_ context.Context, v int) { h.completes <- v }

func (h *successPriorityHandler) OnError(_ context.Context, err error, cause Cause) {
	h.errors <- errInfo{err: err, cause: cause}
}

// TestIdleTickContinue 覆盖 Arm 到点、OnTick 一次、Continue 重设同一点。
func TestIdleTickContinue(t *testing.T) {
	clock := NewFakeClock()
	h := newTestHandler[int]()
	armed := make(chan struct{}, 1)
	action := func(ctx context.Context, job *Job[int]) (int, error) {
		job.Arm(time.Second)
		armed <- struct{}{}
		<-ctx.Done()
		return 0, ctx.Err()
	}

	j := Go(context.Background(), Spec{Timer: clock}, h, action)
	waitSignal(t, armed)
	if !clock.WaitTimers(1, waitTimeout) {
		t.Fatal("首次定时器未安装")
	}
	clock.Advance(time.Second)
	waitSignal(t, h.ticks)

	// Continue 应重设同一点：再等到点。
	if !clock.WaitTimers(1, waitTimeout) {
		t.Fatal("Continue 后未重设定时器")
	}
	clock.Advance(time.Second)
	waitSignal(t, h.ticks)

	j.Cancel()
	info := waitValue(t, h.errors)
	if info.cause != CauseCancelled {
		t.Fatalf("清理取消 cause = %v，期望 CauseCancelled", info.cause)
	}
}

// TestOnTickVerdicts 覆盖 OnTick 的 Fail / Retry / Detach / Cancel。
func TestOnTickVerdicts(t *testing.T) {
	t.Run("Fail", func(t *testing.T) {
		clock := NewFakeClock()
		h := newTestHandler[int]()
		h.tickVerdict = func() Verdict { return Fail }
		armed := make(chan struct{}, 1)
		action := func(ctx context.Context, job *Job[int]) (int, error) {
			job.Arm(time.Second)
			armed <- struct{}{}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		Go(context.Background(), Spec{Timer: clock}, h, action)
		waitSignal(t, armed)
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		info := waitValue(t, h.errors)
		if info.cause != CauseHandler || !errors.Is(info.err, ErrTickFailed) {
			t.Fatalf("Fail 裁决终态不对：cause=%v err=%v", info.cause, info.err)
		}
		assertNoValue(t, h.completes, "Fail 裁决的 OnComplete")
	})

	t.Run("Retry", func(t *testing.T) {
		clock := NewFakeClock()
		h := newTestHandler[int]()
		var ticks atomic.Int32
		h.tickVerdict = func() Verdict {
			if ticks.Add(1) == 1 {
				return Retry
			}
			return Fail
		}
		starts := make(chan struct{}, 2)
		var calls atomic.Int32
		action := func(ctx context.Context, job *Job[int]) (int, error) {
			calls.Add(1)
			job.Arm(time.Second)
			starts <- struct{}{}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		Go(context.Background(), Spec{Retries: 1, Timer: clock}, h, action)

		waitSignal(t, starts)
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("首次定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		// Tick Retry 不消耗尝试号，但会起新的 attempt；预算为 2，所以还能再来一次。
		waitSignal(t, starts)
		if calls.Load() != 2 {
			t.Fatalf("action 调用次数 = %d，期望 2", calls.Load())
		}
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("第二次定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		info := waitValue(t, h.errors)
		if info.cause != CauseHandler || !errors.Is(info.err, ErrTickFailed) {
			t.Fatalf("第二次 Tick 终态不对：cause=%v err=%v", info.cause, info.err)
		}
	})

	t.Run("RetryBudgetExhausted", func(t *testing.T) {
		clock := NewFakeClock()
		h := newTestHandler[int]()
		h.tickVerdict = func() Verdict { return Retry }
		armed := make(chan struct{}, 1)
		action := func(ctx context.Context, job *Job[int]) (int, error) {
			job.Arm(time.Second)
			armed <- struct{}{}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		// Retries=0 → limit=1；第一次 Tick Retry 即无预算。
		Go(context.Background(), Spec{Timer: clock}, h, action)
		waitSignal(t, armed)
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		info := waitValue(t, h.errors)
		if info.cause != CauseExhausted || !errors.Is(info.err, ErrExhausted) {
			t.Fatalf("Tick Retry 预算耗尽终态不对：cause=%v err=%v", info.cause, info.err)
		}
	})

	t.Run("Detach", func(t *testing.T) {
		clock := NewFakeClock()
		h := newTestHandler[int]()
		h.tickVerdict = func() Verdict { return Detach }
		armed := make(chan struct{}, 1)
		exited := make(chan struct{})
		action := func(ctx context.Context, job *Job[int]) (int, error) {
			defer close(exited)
			job.Arm(time.Second)
			armed <- struct{}{}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		j := Go(context.Background(), Spec{Async: true, Timer: clock}, h, action)
		waitSignal(t, armed)
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		if got := waitValue(t, h.completes); got != 0 {
			t.Fatalf("转异步占位值 = %d，期望 0", got)
		}
		if !j.Detached() {
			t.Fatal("Detached() = false，期望 true")
		}
		j.Cancel()
		waitSignal(t, exited)
		if !j.Cancelled() {
			t.Fatal("转异步后 Cancel 未生效")
		}
		assertNoValue(t, h.errors, "转异步后的 OnError")
	})

	t.Run("DetachDisabled", func(t *testing.T) {
		clock := NewFakeClock()
		h := newTestHandler[int]()
		h.tickVerdict = func() Verdict { return Detach }
		armed := make(chan struct{}, 1)
		action := func(ctx context.Context, job *Job[int]) (int, error) {
			job.Arm(time.Second)
			armed <- struct{}{}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		j := Go(context.Background(), Spec{Async: false, Timer: clock}, h, action)
		waitSignal(t, armed)
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		info := waitValue(t, h.errors)
		if info.cause != CauseHandler || !errors.Is(info.err, ErrTickFailed) {
			t.Fatalf("Async=false 时 Detach 应按 Fail：cause=%v err=%v", info.cause, info.err)
		}
		if j.Detached() {
			t.Fatal("Async=false 不应转异步")
		}
	})

	t.Run("Cancel", func(t *testing.T) {
		clock := NewFakeClock()
		h := newTestHandler[int]()
		h.tickVerdict = func() Verdict { return Cancel }
		armed := make(chan struct{}, 1)
		action := func(ctx context.Context, job *Job[int]) (int, error) {
			job.Arm(time.Second)
			armed <- struct{}{}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		j := Go(context.Background(), Spec{Timer: clock}, h, action)
		waitSignal(t, armed)
		if !clock.WaitTimers(1, waitTimeout) {
			t.Fatal("定时器未安装")
		}
		clock.Advance(time.Second)
		waitSignal(t, h.ticks)

		info := waitValue(t, h.errors)
		if info.cause != CauseCancelled || !errors.Is(info.err, ErrCancelledByHandler) {
			t.Fatalf("Cancel 裁决终态不对：cause=%v err=%v", info.cause, info.err)
		}
		if !errors.Is(j.Cause(), ErrCancelledByHandler) {
			t.Fatalf("Cause() = %v，期望 ErrCancelledByHandler", j.Cause())
		}
	})
}

// TestFirstCauseWins 覆盖重复取消只保留首次 cause。
func TestFirstCauseWins(t *testing.T) {
	h := newTestHandler[int]()
	started := make(chan struct{})
	action := func(ctx context.Context, _ *Job[int]) (int, error) {
		close(started)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	j := Go(context.Background(), Spec{}, h, action)
	hook := make(chan error, 1)
	j.SetCancelHook(func(cause error) { hook <- cause })
	waitSignal(t, started)

	a := errors.New("cause-a")
	b := errors.New("cause-b")
	j.CancelWith(a)
	j.CancelWith(b)

	if !errors.Is(j.Cause(), a) {
		t.Fatalf("Cause() = %v，期望首次 cause a", j.Cause())
	}
	info := waitValue(t, h.errors)
	if !errors.Is(info.err, a) {
		t.Fatalf("OnError err = %v，期望 a", info.err)
	}
	if got := waitValue(t, hook); !errors.Is(got, a) {
		t.Fatalf("SetCancelHook 收到 %v，期望 a", got)
	}
	assertNoValue(t, hook, "重复触发的 SetCancelHook")
}

// TestContextDeadline 覆盖调用方 ctx deadline 作为总超时来源。
func TestContextDeadline(t *testing.T) {
	h := newTestHandler[int]()
	action := func(ctx context.Context, _ *Job[int]) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	Go(ctx, Spec{}, h, action)

	info := waitValue(t, h.errors)
	if info.cause != CauseTimeout || !errors.Is(info.err, context.DeadlineExceeded) {
		t.Fatalf("deadline 终态不对：cause=%v err=%v", info.cause, info.err)
	}
	assertNoValue(t, h.completes, "超时路径的 OnComplete")
}

// TestConcurrentCancelAndReport 覆盖并发 Cancel / Report 下终态恰一次。
func TestConcurrentCancelAndReport(t *testing.T) {
	h := newTestHandler[int]()
	started := make(chan struct{})
	action := func(ctx context.Context, _ *Job[int]) (int, error) {
		close(started)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	j := Go(context.Background(), Spec{}, h, action)
	waitSignal(t, started)

	causes := []error{errors.New("c1"), errors.New("c2"), ErrCancelledByUser}
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				j.Cancel()
			case 1:
				j.CancelWith(causes[i%len(causes)])
			default:
				for k := 0; k < 20; k++ {
					j.Report()
				}
			}
		}(i)
	}
	wg.Wait()

	info := waitValue(t, h.errors)
	if info.cause != CauseCancelled {
		t.Fatalf("Cause = %v，期望 CauseCancelled", info.cause)
	}
	found := false
	for _, c := range causes {
		if errors.Is(info.err, c) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("OnError err = %v，不是任何一次取消原因", info.err)
	}
	assertNoValue(t, h.completes, "并发后的 OnComplete")
	assertNoValue(t, h.errors, "并发后的第二次 OnError")
}

// TestContextKey 验证泛型 extraData 键。
func TestContextKey(t *testing.T) {
	phase := NewKey[string]("chat.phase")
	emitted := NewKey[int]("chat.emitted")
	ctx := With(With(context.Background(), phase, "stream"), emitted, 3)

	if got, ok := Get(ctx, phase); !ok || got != "stream" {
		t.Fatalf("Get(phase) = %q,%v", got, ok)
	}
	if got, ok := Get(ctx, emitted); !ok || got != 3 {
		t.Fatalf("Get(emitted) = %d,%v", got, ok)
	}
	// Key 按 name（同 T）取值相等：域层以包级 Key 变量为准，同名即同一键。
	if got, ok := Get(ctx, NewKey[string]("chat.phase")); !ok || got != "stream" {
		t.Fatalf("同 name 的 Key 应命中：got=%q ok=%v", got, ok)
	}
}
