// 超时裁决外壳（taskx pilot）的假时钟测试：正常完成 / 到点 awaiting / detach / cancel /
// 成功优先（到点复核终态）。语义与 doCall 的 timeoutVerdict 一一对应。
package mcpgateway

import (
	"context"
	"sync"
	"testing"
	"time"

	taskx "github.com/lsong98sh/chonkpilot-util/taskx"
)

// fakeClock 是测试用 TimerFactory（假时钟；与 taskx 包内测试同口径，不能跨包复用）。
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*fakeTimer
	changed chan struct{}
}

type fakeTimer struct {
	clock    *fakeClock
	deadline time.Time
	ch       chan time.Time
	fired    bool
	stopped  bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		now:     time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		changed: make(chan struct{}, 1),
	}
}

func (c *fakeClock) New(d time.Duration) taskx.Timer {
	c.mu.Lock()
	t := &fakeTimer{clock: c, deadline: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	c.mu.Unlock()
	c.signal()
	return t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	if d > 0 {
		c.now = c.now.Add(d)
	}
	now := c.now
	var fired []*fakeTimer
	for _, t := range c.timers {
		if !t.fired && !t.stopped && !t.deadline.After(now) {
			t.fired = true
			fired = append(fired, t)
		}
	}
	c.mu.Unlock()
	for _, t := range fired {
		t.ch <- now
	}
	c.signal()
}

func (c *fakeClock) WaitTimers(n int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		c.mu.Lock()
		active := 0
		for _, t := range c.timers {
			if !t.fired && !t.stopped {
				active++
			}
		}
		c.mu.Unlock()
		if active >= n {
			return true
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			return false
		}
		select {
		case <-c.changed:
		case <-time.After(remain):
			return false
		}
	}
}

func (c *fakeClock) signal() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

func (t *fakeTimer) Stop() bool {
	c := t.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.fired || t.stopped {
		return false
	}
	t.stopped = true
	c.signal()
	return true
}

// blockingAction 返回一个「Arm 超时点后阻塞到外部放行 / ctx 取消」的 action。
func blockingAction(clock *fakeClock, release <-chan struct{}, result callDelivery) taskx.Action[callDelivery] {
	return func(ctx context.Context, job *taskx.Job[callDelivery]) (callDelivery, error) {
		job.Arm(time.Minute)
		select {
		case <-release:
			return result, nil
		case <-ctx.Done():
			return callDelivery{}, ctx.Err()
		}
	}
}

func TestTimeoutArbiterNormalComplete(t *testing.T) {
	clock := newFakeClock()
	release := make(chan struct{})
	tickCalled := false
	decisions, stop := runTimeoutArbiter(context.Background(), clock,
		blockingAction(clock, release, callDelivery{result: map[string]any{"status": "done"}}),
		func() timeoutDecision {
			tickCalled = true
			return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: map[string]any{"status": "awaiting"}}}
		})
	defer stop()
	if !clock.WaitTimers(1, 2*time.Second) {
		t.Fatal("超时定时器未安装")
	}
	close(release)
	d := <-decisions
	if d.result["status"] != "done" {
		t.Fatalf("正常完成应交付真实结果: %+v", d)
	}
	if tickCalled {
		t.Fatal("结果先到不应触达到点裁决")
	}
}

func TestTimeoutArbiterAwaiting(t *testing.T) {
	clock := newFakeClock()
	decisions, stop := runTimeoutArbiter(context.Background(), clock,
		blockingAction(clock, nil, callDelivery{}),
		func() timeoutDecision {
			return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: map[string]any{"status": "awaiting"}}}
		})
	defer stop()
	if !clock.WaitTimers(1, 2*time.Second) {
		t.Fatal("超时定时器未安装")
	}
	clock.Advance(time.Minute)
	d := <-decisions
	if d.result["status"] != "awaiting" {
		t.Fatalf("超时应交付 awaiting: %+v", d)
	}
}

func TestTimeoutArbiterDetach(t *testing.T) {
	clock := newFakeClock()
	decisions, stop := runTimeoutArbiter(context.Background(), clock,
		blockingAction(clock, nil, callDelivery{}),
		func() timeoutDecision {
			return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: map[string]any{"status": "pending"}}}
		})
	defer stop()
	if !clock.WaitTimers(1, 2*time.Second) {
		t.Fatal("超时定时器未安装")
	}
	clock.Advance(time.Minute)
	d := <-decisions
	if d.result["status"] != "pending" {
		t.Fatalf("detach 应交付 pending: %+v", d)
	}
}

func TestTimeoutArbiterCancel(t *testing.T) {
	clock := newFakeClock()
	// 超时点直接取消（cancel_on_timeout）：域层交付 cancelled 结果。
	decisions, stop := runTimeoutArbiter(context.Background(), clock,
		blockingAction(clock, nil, callDelivery{}),
		func() timeoutDecision {
			return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: map[string]any{"status": "cancelled"}}}
		})
	defer stop()
	if !clock.WaitTimers(1, 2*time.Second) {
		t.Fatal("超时定时器未安装")
	}
	clock.Advance(time.Minute)
	d := <-decisions
	if d.result["status"] != "cancelled" {
		t.Fatalf("cancel 应交付 cancelled: %+v", d)
	}
}

// TestTimeoutArbiterCancelByCtx：调用方 ctx 取消（用户取消 / 关停）→ 交付明确错误，不悬挂。
func TestTimeoutArbiterCancelByCtx(t *testing.T) {
	clock := newFakeClock()
	ctx, cancel := context.WithCancel(context.Background())
	aux, stop := runTimeoutArbiter(ctx, clock,
		blockingAction(clock, nil, callDelivery{}),
		func() timeoutDecision { return timeoutDecision{verdict: taskx.Detach} })
	defer stop()
	if !clock.WaitTimers(1, 2*time.Second) {
		t.Fatal("超时定时器未安装")
	}
	cancel()
	select {
	case d := <-aux:
		if d.code != -32000 || d.errMsg == "" {
			t.Fatalf("ctx 取消应交付明确错误: %+v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后未交付")
	}
}

// TestTimeoutArbiterTerminalAtTick（成功优先）：到点同刻状态已终态 → 交付真实结果，不进入 awaiting。
func TestTimeoutArbiterTerminalAtTick(t *testing.T) {
	clock := newFakeClock()
	state := "running"
	decisions, stop := runTimeoutArbiter(context.Background(), clock,
		blockingAction(clock, nil, callDelivery{}),
		func() timeoutDecision {
			if state == "terminal" {
				return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: map[string]any{"status": "done"}}}
			}
			return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: map[string]any{"status": "awaiting"}}}
		})
	defer stop()
	if !clock.WaitTimers(1, 2*time.Second) {
		t.Fatal("超时定时器未安装")
	}
	state = "terminal" // 到点前完成
	clock.Advance(time.Minute)
	d := <-decisions
	if d.result["status"] != "done" {
		t.Fatalf("到点复核终态应交付真实结果（成功优先）: %+v", d)
	}
}