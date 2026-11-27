package agent

import (
	"context"
	"sync"
)

// asyncSink 把外部 EventSink 从 Chat loop 中解耦：loop 只做非阻塞入队，
// 真正的回调在独立 goroutine 中执行。这样慢回调不会卡住会话状态机。
//
// 队列不丢弃状态事件；队列的边界由宿主回调的消费速度决定。生产宿主的
// EventSink 应保持非阻塞（旧 chat.EventSink 也是这个契约），这里的异步
// 只是兜底，不是无限缓冲的借口。
type asyncSink struct {
	mu       sync.Mutex
	cond     *sync.Cond
	queue    []Event
	inFlight bool
	closed   bool
	sink     EventSink
	done     chan struct{}
}

func newAsyncSink(sink EventSink) *asyncSink {
	s := &asyncSink{sink: sink, done: make(chan struct{})}
	s.cond = sync.NewCond(&s.mu)
	go s.run()
	return s
}

func (s *asyncSink) emit(ev Event) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.queue = append(s.queue, ev)
	s.cond.Signal()
	s.mu.Unlock()
}

func (s *asyncSink) run() {
	defer close(s.done)
	for {
		s.mu.Lock()
		for len(s.queue) == 0 && !s.closed {
			s.cond.Wait()
		}
		if len(s.queue) == 0 && s.closed {
			s.mu.Unlock()
			return
		}
		ev := s.queue[0]
		s.queue = s.queue[1:]
		s.inFlight = true
		s.mu.Unlock()

		s.sink(ev)

		s.mu.Lock()
		s.inFlight = false
		s.cond.Broadcast()
		s.mu.Unlock()
	}
}

// Flush 等待队列清空且当前回调返回；用于测试/停机。
func (s *asyncSink) Flush(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.mu.Lock()
		for len(s.queue) > 0 || s.inFlight {
			s.cond.Wait()
		}
		s.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close 停止接收新事件，并排空已入队事件。
func (s *asyncSink) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
