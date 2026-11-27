// 本文件覆盖 G4 / P3.6：Stop 三态（graceful / immediate / after_turn）、
// 安全点触发，以及 Stop 后快照一致性（§5.11.3）。
package agent

import (
	"context"
	"sync"
	"testing"
	"time"
)

// ── 可控 runner ─────────────────────────────────────────────────────

// waitBlockedRunner 上报一个 waiting 工具（指定 CancelMode）后阻塞在 ctx 上；
// ctx 取消即以 ctx.Err() 返回。用于验证 cooperative / abort 的 immediate 路径。
type waitBlockedRunner struct {
	mode     CancelMode
	started  chan struct{}
	once     sync.Once
	reported chan struct{}
}

func (r *waitBlockedRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID:        "c1",
		Phase:         ToolWaiting,
		Interruptible: false,
		CancelMode:    r.mode,
		Wait:          WaitSpec{Kind: WaitResult, Ref: "ext1"},
	}})
	close(r.reported)
	<-ctx.Done()
	return TurnResult{}, ctx.Err()
}

// noneWaitRunner 上报 CancelMode=None 的 waiting 工具后阻塞，等待外部
// 释放（模拟不可抢占的副作用工具：Stop 不得伪造终态、不得强杀 ctx）。
type noneWaitRunner struct {
	started     chan struct{}
	released    chan struct{}
	releaseOnce sync.Once
	once        sync.Once
	consumed    chan TurnInput
}

func (r *noneWaitRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolWaiting, Interruptible: false, CancelMode: CancelNoneMode,
		Wait: WaitSpec{Kind: WaitResult, Ref: "ext1"},
	}})
	// Stop 输入必须到达 runner；ctx 在 none 场景不应被取消。
	select {
	case in := <-req.Input:
		if r.consumed != nil {
			r.consumed <- in
		}
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	select {
	case <-r.released:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDone, Reason: "natural",
	}})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "done"}}}, nil
}

// stepBoundaryRunner 上报 Step running → complete 后阻塞在 ctx 上：
// StepComplete 是安全点，StopGraceful 应立即停在本轮。
type stepBoundaryRunner struct {
	started chan struct{}
	once    sync.Once
}

func (r *stepBoundaryRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StepState{Index: 0, Status: StepRunning}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StepState{Index: 0, Status: StepComplete}})
	<-ctx.Done()
	return TurnResult{}, ctx.Err()
}

// ── 测试脚手架 ──────────────────────────────────────────────────────

func newStopTestChat(t *testing.T, runner TurnRunner, sink func(Event)) *Chat {
	t.Helper()
	var (
		a   *Agent
		err error
	)
	if sink != nil {
		a, err = Init(Config{Runner: runner, MailboxSize: 64}, sink)
	} else {
		a, err = Init(Config{Runner: runner, MailboxSize: 64}, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	return c
}

func waitStarted(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not start")
	}
}

func countEvents(rec *eventRecorder, typ EventType) int {
	n := 0
	for _, ev := range rec.snapshot() {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

// ── 用例 ────────────────────────────────────────────────────────────

// 1) waiting + cooperative：StopImmediate 直接 settled(cancelled)，不等 runner。
func TestStopImmediateCooperativeWaitingSettlesCancelled(t *testing.T) {
	rec := &eventRecorder{}
	runner := &waitBlockedRunner{
		mode: CancelCooperativeMode, started: make(chan struct{}), reported: make(chan struct{}),
	}
	c := newStopTestChat(t, runner, rec.sink)

	if _, err := c.Send(Text("long")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && len(s.Turns[0].Inflight) == 1 &&
			s.Turns[0].Inflight[0].Phase == ToolWaiting
	})
	revBefore := c.Snapshot().Revision

	if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	s := c.Snapshot()
	if s.Revision < revBefore {
		t.Fatalf("revision regressed: %d -> %d", revBefore, s.Revision)
	}
	if got := s.Turns[0].Status; got != TurnInterrupted {
		t.Fatalf("turn status = %s, want %s", got, TurnInterrupted)
	}
	tc := s.Turns[0].Inflight[0]
	if tc.Phase != ToolSettled || tc.Outcome != ToolCancelled {
		t.Fatalf("tool = %s/%s, want settled/cancelled", tc.Phase, tc.Outcome)
	}
	if tc.Reason != "stop_immediate" {
		t.Fatalf("tool reason = %q", tc.Reason)
	}
	if n := countEvents(rec, EventToolEnded); n != 1 {
		t.Fatalf("tool_call_ended = %d, want 1", n)
	}
	if !rec.has(EventTurnInterrupted) {
		t.Fatal("missing turn_interrupted event")
	}
}

// 2) abort：StopImmediate 不直接 settle，只取消 ctx；工具保持 waiting。
func TestStopImmediateAbortDoesNotSettle(t *testing.T) {
	runner := &waitBlockedRunner{
		mode: CancelAbortMode, started: make(chan struct{}), reported: make(chan struct{}),
	}
	c := newStopTestChat(t, runner, nil)

	if _, err := c.Send(Text("abort")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && len(s.Turns[0].Inflight) == 1
	})
	if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	s := c.Snapshot()
	if got := s.Turns[0].Status; got != TurnInterrupted {
		t.Fatalf("turn status = %s, want %s", got, TurnInterrupted)
	}
	if tc := s.Turns[0].Inflight[0]; tc.Phase != ToolWaiting {
		t.Fatalf("abort tool phase = %s, want waiting (runner did not settle)", tc.Phase)
	}
}

// 3) none：StopImmediate 不 settle、不取消 ctx；轮等工具自然结束，终态 interrupted。
func TestStopImmediateNoneWaitsNaturalEnd(t *testing.T) {
	runner := &noneWaitRunner{
		started:  make(chan struct{}),
		released: make(chan struct{}),
		consumed: make(chan TurnInput, 1),
	}
	t.Cleanup(func() { runner.releaseOnce.Do(func() { close(runner.released) }) })
	c := newStopTestChat(t, runner, nil)

	if _, err := c.Send(Text("side effect")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && len(s.Turns[0].Inflight) == 1
	})
	if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
		t.Fatal(err)
	}
	// Stop 只投递输入 + 标记 stopping；ctx 未被取消，轮仍 active。
	select {
	case in := <-runner.consumed:
		if in.Kind != TurnInputStop || in.Reason != "stop_immediate" {
			t.Fatalf("stop input = %+v", in)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not receive stop input")
	}
	time.Sleep(30 * time.Millisecond)
	if c.State().Idle {
		t.Fatal("none tool must not be forced to end by StopImmediate")
	}
	if s := c.Snapshot(); terminalTurnStatus(s.Turns[0].Status) {
		t.Fatalf("turn ended before natural tool end: %s", s.Turns[0].Status)
	}

	runner.releaseOnce.Do(func() { close(runner.released) })
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	s := c.Snapshot()
	if got := s.Turns[0].Status; got != TurnInterrupted {
		t.Fatalf("turn status = %s, want %s", got, TurnInterrupted)
	}
	tc := s.Turns[0].Inflight[0]
	if tc.Phase != ToolSettled || tc.Outcome != ToolDone {
		t.Fatalf("tool = %s/%s, want runner's settled/done (not fabricated)", tc.Phase, tc.Outcome)
	}
	if tc.Reason != "natural" {
		t.Fatalf("tool reason = %q, want natural", tc.Reason)
	}
}

// 4) StepComplete 安全点：StopGraceful 立即停在本轮，queued 保留。
func TestStopGracefulAtStepBoundary(t *testing.T) {
	runner := &stepBoundaryRunner{started: make(chan struct{})}
	c := newStopTestChat(t, runner, nil)

	if _, err := c.Send(Text("step")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && len(s.Turns[0].Steps) == 1 &&
			s.Turns[0].Steps[0].Status == StepComplete
	})
	if _, err := c.Send(Text("later", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })

	if _, err := c.Stop(WithMode(StopGraceful)); err != nil {
		t.Fatal(err)
	}
	// 仍有 queued 时 ChatState.Idle 为 false（派生要求 inbox 无 pending），
	// 因此等 ActiveTurn 清空而不是等 Idle。
	waitFor(t, 2*time.Second, func() bool { return c.Snapshot().Chat.ActiveTurn == "" })

	s := c.Snapshot()
	if got := s.Turns[0].Status; got != TurnInterrupted {
		t.Fatalf("turn status = %s, want %s", got, TurnInterrupted)
	}
	if s.Turns[0].Error != "stop_graceful" {
		t.Fatalf("turn reason = %q, want stop_graceful", s.Turns[0].Error)
	}
	if len(s.Turns) != 1 {
		t.Fatalf("turns = %d, want 1 (no next turn)", len(s.Turns))
	}
	if got := len(c.InboxList(InboxQueued)); got != 1 {
		t.Fatalf("queued = %d, want 1", got)
	}
}

// 5) 无安全点：StopGraceful 退化为自然结束后停（旧语义不回归）。
func TestStopGracefulNoBoundaryFallsBackToAfterTurn(t *testing.T) {
	runner := &sideEffectRunner{started: make(chan struct{}), release: make(chan struct{})}
	c := newStopTestChat(t, runner, nil)

	if _, err := c.Send(Text("write")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	if _, err := c.Send(Text("later", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	if _, err := c.Stop(WithMode(StopGraceful)); err != nil {
		t.Fatal(err)
	}
	close(runner.release)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn == "" && len(s.Turns) == 1 && len(s.Inbox) == 1
	})

	s := c.Snapshot()
	if got := s.Turns[0].Status; got != TurnComplete {
		t.Fatalf("turn status = %s, want %s (no boundary => natural end)", got, TurnComplete)
	}
	if len(s.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(s.Turns))
	}
	if got := len(c.InboxList(InboxQueued)); got != 1 {
		t.Fatalf("queued = %d, want 1", got)
	}
}

// 6) StopAfterTurn：本轮自然完成，queued 保留，不自动起下一轮。
func TestStopAfterTurnCompletesNaturally(t *testing.T) {
	runner := &gateOnceRunner{started: make(chan struct{}), release: make(chan struct{})}
	c := newStopTestChat(t, runner, nil)

	if _, err := c.Send(Text("one")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	if _, err := c.Send(Text("two", QueueOnly())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(c.InboxList(InboxQueued)) == 1 })
	if _, err := c.Stop(WithMode(StopAfterTurn)); err != nil {
		t.Fatal(err)
	}
	close(runner.release)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn == "" && len(s.Turns) == 1
	})

	s := c.Snapshot()
	if got := s.Turns[0].Status; got != TurnComplete {
		t.Fatalf("turn status = %s, want %s", got, TurnComplete)
	}
	if got := len(c.InboxList(InboxQueued)); got != 1 {
		t.Fatalf("queued = %d, want 1 (no auto next turn)", got)
	}
	time.Sleep(30 * time.Millisecond)
	if got := len(c.Snapshot().Turns); got != 1 {
		t.Fatalf("turns = %d, want 1 (no auto next turn)", got)
	}
}

// 7) Stop 幂等：连续两次 StopImmediate 不重复 settle / 事件。
func TestStopIdempotent(t *testing.T) {
	rec := &eventRecorder{}
	runner := &waitBlockedRunner{
		mode: CancelCooperativeMode, started: make(chan struct{}), reported: make(chan struct{}),
	}
	c := newStopTestChat(t, runner, rec.sink)

	if _, err := c.Send(Text("idem")); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, runner.started)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && len(s.Turns[0].Inflight) == 1 &&
			s.Turns[0].Inflight[0].Phase == ToolWaiting
	})

	for i := 0; i < 2; i++ {
		if _, err := c.Stop(WithMode(StopImmediate)); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	if n := countEvents(rec, EventToolEnded); n != 1 {
		t.Fatalf("tool_call_ended = %d, want exactly 1", n)
	}
	if n := countEvents(rec, EventTurnInterrupted); n != 1 {
		t.Fatalf("turn_interrupted = %d, want exactly 1", n)
	}
	s := c.Snapshot()
	if got := s.Turns[0].Status; got != TurnInterrupted {
		t.Fatalf("turn status = %s", got)
	}
	if tc := s.Turns[0].Inflight[0]; tc.Phase != ToolSettled || tc.Outcome != ToolCancelled {
		t.Fatalf("tool = %s/%s", tc.Phase, tc.Outcome)
	}
}
