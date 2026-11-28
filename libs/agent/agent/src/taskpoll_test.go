package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── 测试替身 ─────────────────────────────────────────────────────────

// fakeTaskPoller 按脚本返回结果并计数（PollTask 必须非阻塞，与真实宿主一致）。
type fakeTaskPoller struct {
	mu    sync.Mutex
	calls int
	fn    func(n int) (TaskPollResult, error)
}

func (p *fakeTaskPoller) PollTask(ctx context.Context, task TaskState) (TaskPollResult, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	return p.fn(n)
}

func (p *fakeTaskPoller) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// pollWaitRunner 模拟 task_status 的非阻塞形态：上报 waiting{Kind:task} 后阻塞在
// req.Input，收到工具回执才收口（参考 chat_e2e_test.go 的 taskWaitRunner；这里带上
// TaskID/TaskCallID，以便 Chat 建立任务投影并武装 poll timer）。
type pollWaitRunner struct {
	started chan struct{}
	once    sync.Once

	mu     sync.Mutex
	inputs []TurnInput
}

func (r *pollWaitRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolWaiting, Interruptible: true, CancelMode: CancelCooperativeMode,
		Wait: WaitSpec{Kind: WaitTask, Ref: "task1"},
	}})
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateTask, Wait: WaitSpec{Kind: WaitTask, Ref: "task1"},
		Status: TurnAwaitingTask, TaskID: "task1", TaskCallID: "c1", TaskStatus: TaskRunning, Reason: "task_wait",
	})
	var in TurnInput
	select {
	case in = <-req.Input:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}
	r.mu.Lock()
	r.inputs = append(r.inputs, in)
	r.mu.Unlock()

	outcome := ToolDone
	if in.Result != nil && in.Result.IsError {
		outcome = ToolError
	}
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: outcome, Reason: "task_result",
	}})
	text := "ok"
	if in.Result != nil {
		text = in.Result.Content
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: text}}}, nil
}

func (r *pollWaitRunner) lastInput() (TurnInput, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.inputs) == 0 {
		return TurnInput{}, false
	}
	return r.inputs[len(r.inputs)-1], true
}

// newPollChat 装配一个带 poller 的 Agent/Chat；poller 为 nil 时模拟「不主动轮询」。
func newPollChat(t *testing.T, poller TaskPoller, interval time.Duration) (*Agent, *Chat) {
	t.Helper()
	runner := &pollWaitRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner, TaskPoller: poller, TaskPollInterval: interval}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = a.Shutdown(ctx)
	})
	return a, c
}

// waitIdle 等一轮跑完并返回快照（避免调用方重复读多次快照观察到不同步状态）。
func waitIdle(t *testing.T, c *Chat) Snapshot {
	t.Helper()
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })
	return c.Snapshot()
}

// ── 用例 ─────────────────────────────────────────────────────────────

// TestTaskPollUntilDone：running(poll_after) → 重查 → done；终态后 timer 清理由
// poll 计数不再增长证明。
func TestTaskPollUntilDone(t *testing.T) {
	poller := &fakeTaskPoller{fn: func(n int) (TaskPollResult, error) {
		if n <= 2 {
			return TaskPollResult{Status: TaskRunning, PollAfter: 10 * time.Millisecond}, nil
		}
		return TaskPollResult{Status: TaskDone, Content: `{"ok":true,"state":"done","result":"42"}`}, nil
	}}
	_, c := newPollChat(t, poller, 5*time.Millisecond)

	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	snap := waitIdle(t, c)

	if got := snap.Turns[0].Status; got != TurnComplete {
		t.Fatalf("turn = %s, want complete", got)
	}
	if len(snap.Tasks) != 1 || snap.Tasks[0].Status != TaskDone {
		t.Fatalf("tasks = %+v, want done", snap.Tasks)
	}
	if n := poller.count(); n < 3 {
		t.Fatalf("poll calls = %d, want >= 3", n)
	}
	// 终态后不得再排 timer：等一个大于 poll_after 的窗口，计数必须稳定。
	base := poller.count()
	time.Sleep(30 * time.Millisecond)
	if n := poller.count(); n != base {
		t.Fatalf("poll calls kept growing after done: %d -> %d", base, n)
	}
}

// TestTaskPollMissingSynthesizesTaskLost：poller 报 Missing → 任务 error/task_lost，
// 等待调用以错误回执收口，turn 继续到 complete。
func TestTaskPollMissingSynthesizesTaskLost(t *testing.T) {
	poller := &fakeTaskPoller{fn: func(int) (TaskPollResult, error) {
		return TaskPollResult{Missing: true}, nil
	}}
	_, c := newPollChat(t, poller, 5*time.Millisecond)

	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	snap := waitIdle(t, c)

	if snap.Tasks[0].Status != TaskError || snap.Tasks[0].Error != "task_lost" {
		t.Fatalf("task = %+v, want error/task_lost", snap.Tasks[0])
	}
	if got := snap.Turns[0].Status; got != TurnComplete {
		t.Fatalf("turn = %s, want complete", got)
	}
	// 等待调用已 settle 为 error，且 Reason=task_lost（不留悬空 tool_call）。
	var settled bool
	for _, tc := range snap.Turns[0].Inflight {
		if tc.CallID == "c1" {
			settled = tc.Phase == ToolSettled && tc.Outcome == ToolError && tc.Reason == "task_lost"
		}
	}
	if !settled {
		t.Fatalf("inflight = %+v, want settled/error/task_lost", snap.Turns[0].Inflight)
	}
	if !strings.Contains(lastAssistantText(snap), "TASK_LOST") {
		t.Fatalf("tool receipt missing TASK_LOST: %q", lastAssistantText(snap))
	}
	if len(snap.Pending) != 0 {
		t.Fatalf("pending = %+v, want empty", snap.Pending)
	}
}

// TestTaskPollErrorSettlesTask：poller 返回 error 与 Missing 等价（实现选择：统一合成
// task_lost —— 查询失败无法确认任务存在，继续等待只会永久悬挂）。
func TestTaskPollErrorSettlesTask(t *testing.T) {
	poller := &fakeTaskPoller{fn: func(int) (TaskPollResult, error) {
		return TaskPollResult{}, errors.New("poller unavailable")
	}}
	_, c := newPollChat(t, poller, 5*time.Millisecond)

	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	snap := waitIdle(t, c)

	if snap.Tasks[0].Status != TaskError || snap.Tasks[0].Error != "task_lost" {
		t.Fatalf("task = %+v, want error/task_lost", snap.Tasks[0])
	}
	if got := snap.Turns[0].Status; got != TurnComplete {
		t.Fatalf("turn = %s, want complete", got)
	}
	if !strings.Contains(lastAssistantText(snap), "TASK_LOST") {
		t.Fatalf("tool receipt missing TASK_LOST: %q", lastAssistantText(snap))
	}
}

// TestTaskPollCancelStopsTimers：TaskCancel 后 timer 停止，poll 不再发生。
func TestTaskPollCancelStopsTimers(t *testing.T) {
	poller := &fakeTaskPoller{fn: func(int) (TaskPollResult, error) {
		return TaskPollResult{Status: TaskRunning, PollAfter: 5 * time.Millisecond}, nil
	}}
	_, c := newPollChat(t, poller, 5*time.Millisecond)

	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Tasks) == 1 && s.Tasks[0].Status == TaskRunning && poller.count() >= 1
	})
	if r, err := c.TaskCancel("task1"); err != nil || !r.Accepted {
		t.Fatalf("cancel: %+v %v", r, err)
	}
	snap := waitIdle(t, c)
	if snap.Tasks[0].Status != TaskCancelled {
		t.Fatalf("task = %+v, want cancelled", snap.Tasks[0])
	}
	// 先让取消瞬间仍在飞的查询落地，再观察窗口内计数必须稳定。
	time.Sleep(50 * time.Millisecond)
	base := poller.count()
	time.Sleep(50 * time.Millisecond)
	if n := poller.count(); n != base {
		t.Fatalf("poll calls grew after cancel: %d -> %d", base, n)
	}
}

// TestTaskPollNoPollerKeepsLegacy：未配置 poller 时不主动轮询，task_done 仍能唤醒
// （沿用 taskwait 测试的语义）。
func TestTaskPollNoPollerKeepsLegacy(t *testing.T) {
	_, c := newPollChat(t, nil, 5*time.Millisecond)

	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Tasks) == 1 && s.Tasks[0].Status == TaskRunning && s.Chat.ActiveTurn != ""
	})
	snap := c.Snapshot()
	var sawTask, sawToolWait bool
	for _, pw := range snap.Pending {
		switch pw.Kind {
		case PendingTask:
			sawTask = pw.Ref == "task1"
		case PendingToolWait:
			sawToolWait = pw.Ref == "c1"
		}
	}
	if !sawTask || !sawToolWait {
		t.Fatalf("pending = %+v, want task1 + c1 waits", snap.Pending)
	}
	if r, err := c.SubmitToolResult(snap.Chat.ActiveTurn, "c1", `{"ok":true,"state":"done","result":"42"}`, false); err != nil || !r.Accepted {
		t.Fatalf("submit: %+v %v", r, err)
	}
	snap = waitIdle(t, c)
	if snap.Tasks[0].Status != TaskDone {
		t.Fatalf("task = %+v, want done", snap.Tasks[0])
	}
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn = %s, want complete", snap.Turns[0].Status)
	}
}

func lastAssistantText(s Snapshot) string {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role == RoleAssistant {
			return s.Messages[i].Text
		}
	}
	return ""
}
