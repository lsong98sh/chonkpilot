package taskx

import (
	"sync"
	"time"
)

// FakeClock 是测试用可控时间源，实现 TimerFactory。
// 调用 Advance 推进时间并让到期定时器触发；WaitTimers 用于同步「壳已安装定时器」。
//
// 该文件只编译进测试（_test.go），生产包不依赖它。
type FakeClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*fakeTimer
	changed chan struct{}
}

// NewFakeClock 创建一个从 2000-01-01 起步的假时钟。
func NewFakeClock() *FakeClock {
	return &FakeClock{
		now:     time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		changed: make(chan struct{}, 1),
	}
}

// New 实现 TimerFactory。
func (c *FakeClock) New(d time.Duration) Timer {
	c.mu.Lock()
	t := &fakeTimer{clock: c, deadline: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	c.mu.Unlock()
	c.signal()
	return t
}

// Advance 推进 d 并触发所有到期定时器。
func (c *FakeClock) Advance(d time.Duration) {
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

// WaitTimers 等待至少 n 个尚未停止/未到点的定时器被创建；超时返回 false。
func (c *FakeClock) WaitTimers(n int, timeout time.Duration) bool {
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

func (c *FakeClock) signal() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

type fakeTimer struct {
	clock    *FakeClock
	deadline time.Time
	ch       chan time.Time
	fired    bool
	stopped  bool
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
