package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

// newSyncChat 构造一个内存模式、单成员、已启动的 Chat（G12 便捷层测试用）。
func newSyncChat(t *testing.T, runner TurnRunner) (*Agent, *Chat) {
	t.Helper()
	a, err := Init(Config{Runner: runner, MailboxSize: 64}, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		_ = a.Shutdown(context.Background())
		t.Fatalf("create chat: %v", err)
	}
	return a, c
}

func shutdownAgent(t *testing.T, a *Agent) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

func syncTestContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// errorRunner 让轮以 Runner 错误收口（不是 ctx 取消，因此映射为 turn_failed）。
type errorRunner struct{ err error }

func (r errorRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	return TurnResult{}, r.err
}

func TestAskReturnsReply(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, c := newSyncChat(t, runner)
	defer shutdownAgent(t, a)

	ctx, cancel := syncTestContext(t)
	defer cancel()
	rep, err := c.Ask(ctx, Text("hello"))
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	if rep.Status != TurnComplete {
		t.Fatalf("status: %s", rep.Status)
	}
	if rep.Text != "ok" {
		t.Fatalf("text: %q", rep.Text)
	}
	if rep.TurnID == "" {
		t.Fatal("empty turn id")
	}
	if len(rep.Messages) != 1 {
		t.Fatalf("messages: %+v", rep.Messages)
	}
	if rep.Messages[0].Role != RoleAssistant || rep.Messages[0].Text != "ok" {
		t.Fatalf("message: %+v", rep.Messages[0])
	}
	if got := c.State().Turns; got != 1 {
		t.Fatalf("turns: %d", got)
	}
}

func TestAskTurnFailed(t *testing.T) {
	a, c := newSyncChat(t, errorRunner{err: errors.New("boom")})
	defer shutdownAgent(t, a)

	ctx, cancel := syncTestContext(t)
	defer cancel()
	rep, err := c.Ask(ctx, Text("hello"))
	if !errors.Is(err, ErrTurnFailed) {
		t.Fatalf("err: %v", err)
	}
	if rep.Status != TurnError {
		t.Fatalf("status: %s", rep.Status)
	}
	if rep.TurnID == "" {
		t.Fatal("empty turn id")
	}
}

type askOutcome struct {
	rep Reply
	err error
}

func TestAskQueuedBehindBusy(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, c := newSyncChat(t, runner)
	defer shutdownAgent(t, a)

	if _, err := c.Send(Text("first")); err != nil {
		t.Fatalf("send first: %v", err)
	}
	select {
	case <-runner.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first turn did not start")
	}
	firstID := c.Snapshot().Turns[0].TurnID

	ctx, cancel := syncTestContext(t)
	defer cancel()
	resCh := make(chan askOutcome, 1)
	go func() {
		rep, err := c.Ask(ctx, Text("second"))
		resCh <- askOutcome{rep: rep, err: err}
	}()

	// 等第二条消息进入 pending Inbox，确保它确实排在阻塞轮之后。
	waitFor(t, 2*time.Second, func() bool { return c.Snapshot().Chat.Inbox == 1 })
	close(runner.release)

	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatalf("ask: %v", res.err)
		}
		if res.rep.TurnID == "" {
			t.Fatal("empty turn id")
		}
		if res.rep.TurnID == firstID {
			t.Fatalf("ask returned first turn %s", firstID)
		}
		if res.rep.Status != TurnComplete {
			t.Fatalf("status: %s", res.rep.Status)
		}
		if res.rep.Text != "ok" {
			t.Fatalf("text: %q", res.rep.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Ask hung")
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })
	if got := c.State().Turns; got != 2 {
		t.Fatalf("turns: %d", got)
	}
}

func TestAskContextCancel(t *testing.T) {
	runner := &cancelRunner{started: make(chan struct{})}
	a, c := newSyncChat(t, runner)
	defer shutdownAgent(t, a)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Ask(ctx, Text("never returns"))
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Ask took %s after ctx deadline", elapsed)
	}
}

func TestWaitTurnCompletedImmediate(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	a, c := newSyncChat(t, runner)
	defer shutdownAgent(t, a)

	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatalf("send: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	turnID := c.Snapshot().Turns[0].TurnID

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	state, err := c.WaitTurn(ctx, turnID)
	if err != nil {
		t.Fatalf("wait turn: %v", err)
	}
	if state.TurnID != turnID || state.Status != TurnComplete {
		t.Fatalf("state: %+v", state)
	}
}

type turnOutcome struct {
	state TurnState
	err   error
}

func TestWaitTurnRunning(t *testing.T) {
	t.Run("released", func(t *testing.T) {
		runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
		a, c := newSyncChat(t, runner)
		defer shutdownAgent(t, a)

		if _, err := c.Send(Text("first")); err != nil {
			t.Fatalf("send: %v", err)
		}
		select {
		case <-runner.started:
		case <-time.After(2 * time.Second):
			t.Fatal("turn did not start")
		}
		turnID := c.Snapshot().Turns[0].TurnID

		ctx, cancel := syncTestContext(t)
		defer cancel()
		ch := make(chan turnOutcome, 1)
		go func() {
			state, err := c.WaitTurn(ctx, turnID)
			ch <- turnOutcome{state: state, err: err}
		}()
		close(runner.release)
		select {
		case res := <-ch:
			if res.err != nil {
				t.Fatalf("wait turn: %v", res.err)
			}
			if res.state.Status != TurnComplete {
				t.Fatalf("state: %+v", res.state)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("WaitTurn hung")
		}
	})

	t.Run("ctx cancel", func(t *testing.T) {
		runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
		a, c := newSyncChat(t, runner)
		defer shutdownAgent(t, a)

		if _, err := c.Send(Text("first")); err != nil {
			t.Fatalf("send: %v", err)
		}
		select {
		case <-runner.started:
		case <-time.After(2 * time.Second):
			t.Fatal("turn did not start")
		}
		turnID := c.Snapshot().Turns[0].TurnID

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := c.WaitTurn(ctx, turnID)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err: %v", err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("WaitTurn did not honor ctx")
		}
		close(runner.release)
		waitFor(t, 2*time.Second, func() bool { return c.State().Idle })
	})
}

func TestWaitTurnUnknown(t *testing.T) {
	a, c := newSyncChat(t, NewRecordingRunner())
	defer shutdownAgent(t, a)

	if _, err := c.WaitTurn(context.Background(), ""); !errors.Is(err, ErrTurnGone) {
		t.Fatalf("empty id err: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.WaitTurn(ctx, "turn_missing")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("WaitTurn did not honor ctx")
	}
}

func TestWaitIdle(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, c := newSyncChat(t, runner)
	defer shutdownAgent(t, a)

	if _, err := c.Send(Text("first")); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case <-runner.started:
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not start")
	}

	ctx, cancel := syncTestContext(t)
	defer cancel()
	idleCh := make(chan error, 1)
	go func() { idleCh <- c.WaitIdle(ctx) }()
	close(runner.release)
	select {
	case err := <-idleCh:
		if err != nil {
			t.Fatalf("wait idle: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WaitIdle hung")
	}

	// 已 idle：应立即返回。
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	if err := c.WaitIdle(ctx2); err != nil {
		t.Fatalf("already idle: %v", err)
	}
}

func TestRunOnceAlias(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "alias"}}})
	a, c := newSyncChat(t, runner)
	defer shutdownAgent(t, a)

	ctx, cancel := syncTestContext(t)
	defer cancel()
	rep, err := c.RunOnce(ctx, Text("hello"))
	if err != nil {
		t.Fatalf("run once: %v", err)
	}
	if rep.Status != TurnComplete || rep.Text != "alias" || rep.TurnID == "" {
		t.Fatalf("reply: %+v", rep)
	}
	if len(rep.Messages) != 1 || rep.Messages[0].Role != RoleAssistant {
		t.Fatalf("messages: %+v", rep.Messages)
	}
}
