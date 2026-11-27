// 本文件覆盖 P3.9 / G19：显式状态变更事件（state_changed）的全对象覆盖，
// 以及“同一 update 重复上报不产生重复事件”的去重语义。
package agent

import (
	"context"
	"sync"
	"testing"
	"time"
)

// objectStateRunner 按固定脚本推进 turn/step/tool/task/ask，并在询问处等待
// 外部答复（让测试可以驱动 pending -> answered）。
type objectStateRunner struct{}

func (r *objectStateRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StateStep(0, StepRunning)})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolDispatched, CancelMode: CancelAbortMode,
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolRunning, CancelMode: CancelAbortMode,
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolWaiting, Interruptible: true, CancelMode: CancelCooperativeMode,
		Wait: WaitSpec{Kind: WaitResult, Ref: "ext1"},
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDone, CancelMode: CancelCooperativeMode,
	}})
	// 重复的终态：终态不可翻转，不得产生第二个 state_changed。
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDone, CancelMode: CancelCooperativeMode,
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTask, TaskID: "task1", TaskCallID: "tc1", TaskStatus: TaskPending})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTask, TaskID: "task1", TaskStatus: TaskRunning})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTask, TaskID: "task1", TaskStatus: TaskDone, Status: TurnRunning})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateAsk, AskID: "ask1", AskCallID: "acall", AskQuestion: "q?"})
	// 等待测试投递 ask 答复（工具回执）。
	select {
	case <-req.Input:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StateStep(0, StepComplete)})
	// 重复的同状态 step 更新：from==to，不得重复发 state_changed。
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StateStep(0, StepComplete)})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

// StateStep 是测试内构造 StepState 的简写。
func StateStep(index int, status StepStatus) StepState {
	return StepState{Index: index, Status: status}
}

type sinkEventLog struct {
	mu  sync.Mutex
	evs []Event
}

func (l *sinkEventLog) add(ev Event) {
	l.mu.Lock()
	l.evs = append(l.evs, ev)
	l.mu.Unlock()
}

func (l *sinkEventLog) all() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.evs...)
}

// stateTransitions 收集某 scope 的 state_changed 转移（from -> to）。
func stateTransitions(evs []Event, scope string) map[[2]string]int {
	out := make(map[[2]string]int)
	for _, ev := range evs {
		if ev.Type != EventStateChanged {
			continue
		}
		sc, ok := ev.Data.(StateChanged)
		if !ok || sc.Scope != scope {
			continue
		}
		out[[2]string{sc.From, sc.To}]++
	}
	return out
}

func TestStateChangedEveryObject(t *testing.T) {
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: &objectStateRunner{}, MailboxSize: 128}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	// 等询问进入 pending，再以空答复收口（空答复不会排队下一轮）。
	waitFor(t, time.Second, func() bool {
		for _, ask := range c.Snapshot().Asks {
			if ask.ID == "ask1" && ask.Status == AskPending {
				return true
			}
		}
		return false
	})
	if _, err := c.AskAnswer("ask1", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	evs := log.all()

	// 每个对象至少一条 state_changed，且关键 from->to 与实际转移一致。
	want := map[string][][2]string{
		"chat": {
			{"idle", "busy"},
			{"busy", "idle"},
		},
		"turn": {
			{"pending", "running"},
			{"running", "awaiting_task"},
			{"awaiting_task", "running"},
			{"running", "awaiting_user"},
			{"awaiting_user", "running"},
			{"running", "complete"},
		},
		"step": {
			{"pending", "running"},
			{"running", "complete"},
		},
		"tool": {
			{"pending", "dispatched"},
			{"dispatched", "running"},
			{"running", "waiting"},
			{"waiting", "settled"},
		},
		"task": {
			{"", "pending"},
			{"pending", "running"},
			{"running", "done"},
		},
		"ask": {
			{"", "pending"},
			{"pending", "answered"},
		},
		"member": {
			{"active", "busy"},
			{"busy", "active"},
		},
	}
	for scope, trans := range want {
		got := stateTransitions(evs, scope)
		if len(got) == 0 {
			t.Fatalf("scope %s: no state_changed events", scope)
		}
		for _, tr := range trans {
			if got[tr] == 0 {
				t.Fatalf("scope %s: missing state_changed %q -> %q (got %v)", scope, tr[0], tr[1], got)
			}
		}
	}

	// 去重：重复的 step/tool 终态更新不得产生第二个 state_changed。
	if n := stateTransitions(evs, "step")[[2]string{"running", "complete"}]; n != 1 {
		t.Fatalf("step running->complete emitted %d times, want 1", n)
	}
	if n := stateTransitions(evs, "tool")[[2]string{"waiting", "settled"}]; n != 1 {
		t.Fatalf("tool waiting->settled emitted %d times, want 1", n)
	}
}

// ── Retry 生命周期（G19） ────────────────────────────────────────────

// retryScheduledRunner 先上报 scheduled，再用一次 step 进展表示重试成功。
type retryScheduledRunner struct {
	attempt int
}

func (r *retryScheduledRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateStep,
		Step: StateStep(0, StepRetrying),
		Retry: &RetryState{
			Attempt: r.attempt, Max: 3, Phase: RetryScheduled, LastError: "rate limited",
		},
	})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StateStep(0, StepRunning)})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func TestRetryLifecycleScheduledSucceeded(t *testing.T) {
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: &retryScheduledRunner{attempt: 2}, MailboxSize: 64}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}

	snap := c.Snapshot()
	turn := snap.Turns[0]
	if turn.Status != TurnComplete {
		t.Fatalf("turn status = %s, want complete", turn.Status)
	}
	if turn.Retry == nil || turn.Retry.Phase != RetrySucceeded {
		t.Fatalf("retry = %+v, want phase succeeded", turn.Retry)
	}
	if turn.Retry.Attempt != 2 {
		t.Fatalf("retry attempt = %d, want 2", turn.Retry.Attempt)
	}

	evs := log.all()
	var retryEvs []EventType
	for _, ev := range evs {
		switch ev.Type {
		case EventRetryScheduled, EventRetryStarted, EventRetryExhausted, EventRetrySucceeded:
			retryEvs = append(retryEvs, ev.Type)
		}
	}
	if len(retryEvs) != 2 || retryEvs[0] != EventRetryScheduled || retryEvs[1] != EventRetrySucceeded {
		t.Fatalf("retry events = %v, want [retry_scheduled retry_succeeded]", retryEvs)
	}

	// Turn 状态：running -> retrying -> running -> complete（pending->running 由开轮产生）。
	turnTrans := stateTransitions(evs, "turn")
	for _, tr := range [][2]string{
		{"pending", "running"},
		{"running", "retrying"},
		{"retrying", "running"},
		{"running", "complete"},
	} {
		if turnTrans[tr] == 0 {
			t.Fatalf("turn missing transition %q -> %q (got %v)", tr[0], tr[1], turnTrans)
		}
	}
	// retry state_changed 的 attempt 必须填写。
	retryTrans := stateTransitions(evs, "retry")
	if retryTrans[[2]string{"", "scheduled"}] != 1 || retryTrans[[2]string{"scheduled", "succeeded"}] != 1 {
		t.Fatalf("retry transitions = %v", retryTrans)
	}
	for _, ev := range evs {
		if ev.Type != EventStateChanged {
			continue
		}
		sc, ok := ev.Data.(StateChanged)
		if !ok || sc.Scope != "retry" {
			continue
		}
		if sc.Attempt != 2 {
			t.Fatalf("retry state_changed attempt = %d, want 2 (%+v)", sc.Attempt, sc)
		}
	}
}

// retryErrorRunner 上报 scheduled 后以错误结束本轮。
type retryErrorRunner struct{}

func (r *retryErrorRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateStep,
		Step: StateStep(0, StepRetrying),
		Retry: &RetryState{
			Attempt: 3, Max: 3, Phase: RetryScheduled, LastError: "boom",
		},
	})
	return TurnResult{}, errTestLLMFailed
}

var errTestLLMFailed = errTestError("llm failed")

type errTestError string

func (e errTestError) Error() string { return string(e) }

func TestRetryExhaustedOnTurnError(t *testing.T) {
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: &retryErrorRunner{}, MailboxSize: 64}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}

	turn := c.Snapshot().Turns[0]
	if turn.Status != TurnError {
		t.Fatalf("turn status = %s, want error", turn.Status)
	}
	if turn.Retry == nil || turn.Retry.Phase != RetryExhausted {
		t.Fatalf("retry = %+v, want phase exhausted", turn.Retry)
	}

	evs := log.all()
	if !containsEventType(evs, EventRetryExhausted) {
		t.Fatalf("missing retry_exhausted in %v", eventTypes(evs))
	}
	if got := stateTransitions(evs, "retry")[[2]string{"scheduled", "exhausted"}]; got != 1 {
		t.Fatalf("retry scheduled->exhausted emitted %d times, want 1", got)
	}
}

func containsEventType(evs []Event, want EventType) bool {
	for _, ev := range evs {
		if ev.Type == want {
			return true
		}
	}
	return false
}

// retryMultiScheduledRunner 连续上报两次 scheduled（attempt 1/2，无 running 帧），
// 再由一次 step 进展表示成功：验证 UI 能收到 1/N、2/N 两条 llm-retry。
type retryMultiScheduledRunner struct{}

func (retryMultiScheduledRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	for _, attempt := range []int{1, 2} {
		req.OnUpdate(TurnUpdate{
			Kind: TurnUpdateStep,
			Step: StateStep(0, StepRetrying),
			Retry: &RetryState{
				Attempt: attempt, Max: 3, Phase: RetryScheduled, LastError: "rate limited",
			},
		})
	}
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateStep, Step: StateStep(0, StepRunning)})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func TestRetryLifecycleMultiScheduled(t *testing.T) {
	log := &sinkEventLog{}
	a, err := Init(Config{Runner: retryMultiScheduledRunner{}, MailboxSize: 64}, log.add)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	var retryEvs []EventType
	for _, ev := range log.all() {
		switch ev.Type {
		case EventRetryScheduled, EventRetryStarted, EventRetryExhausted, EventRetrySucceeded:
			retryEvs = append(retryEvs, ev.Type)
		}
	}
	if len(retryEvs) != 3 || retryEvs[0] != EventRetryScheduled || retryEvs[1] != EventRetryScheduled || retryEvs[2] != EventRetrySucceeded {
		t.Fatalf("retry events = %v, want [scheduled scheduled succeeded]", retryEvs)
	}
	turn := c.Snapshot().Turns[0]
	if turn.Retry == nil || turn.Retry.Attempt != 2 || turn.Retry.Phase != RetrySucceeded {
		t.Fatalf("retry = %+v, want attempt 2 succeeded", turn.Retry)
	}
}
