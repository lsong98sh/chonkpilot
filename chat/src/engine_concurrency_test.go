package chat

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// ── 并发测试用最小线程安全桩 ─────────────────────────────────────────────

type concCtx struct{}

func (concCtx) Build(context.Context, ContextRequest) (Context, error) {
	return Context{SystemPrompt: "sys", Messages: []Message{{Role: "user", Content: "hi"}}}, nil
}

type concLLM struct{}

func (concLLM) Step(context.Context, StepRequest, StepOptions) (<-chan StepEvent, error) {
	ch := make(chan StepEvent, 1)
	ch <- StepEvent{Type: StepEventDone, Finish: "stop"}
	close(ch)
	return ch, nil
}

type concStore struct {
	mu sync.Mutex
	n  int
}

func (s *concStore) SaveMessage(context.Context, Message) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return nil
}

func (s *concStore) CommitInbox(context.Context, string, Message) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return nil
}

func (s *concStore) SavePendingTool(context.Context, ToolCall, string) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return nil
}

func (s *concStore) AppendEvent(context.Context, TurnEvent) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return nil
}

type concSink struct{}

func (concSink) Emit(context.Context, Event) {}

type concCatalog struct{}

func (concCatalog) Servers(context.Context, string) ([]ServerInfo, error) { return nil, nil }
func (concCatalog) Tools(context.Context, string) ([]ToolSpec, error)     { return nil, nil }

type concClock struct{}

func (concClock) Now() time.Time                         { return time.Now() }
func (concClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// TestEngineConcurrentTurns 是批次 6 的核心验收：**同一 Engine 并发 ≥8 轮（不同 session）**，
// 轮内状态必须完全局部化（`-race` 下无数据竞争，且各轮终态身份不回串）。
func TestEngineConcurrentTurns(t *testing.T) {
	e := New(Deps{
		Context: concCtx{},
		Store:   &concStore{},
		Sink:    concSink{},
		LLM:     concLLM{},
		Clock:   concClock{},
		Config:  RuntimeConfig{MaxSteps: 4},
	})

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			session := fmt.Sprintf("s-%d", i)
			turn := fmt.Sprintf("t-%d", i)
			res, err := e.RunTurnParams(context.Background(), TurnParams{
				InstanceID: "ins", SessionID: session, TurnID: turn,
			})
			if err != nil {
				errs <- fmt.Errorf("run %d: %w", i, err)
				return
			}
			if res.SessionID != session || res.TurnID != turn {
				errs <- fmt.Errorf("run %d 身份回串: got session=%q turn=%q", i, res.SessionID, res.TurnID)
			}
			if res.Finish != "stop" {
				errs <- fmt.Errorf("run %d finish=%q want stop", i, res.Finish)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
