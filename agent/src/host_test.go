package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// hostTaskRunner 是宿主桥接测试用的脚本化 Runner：上报一次 task 等待
// （TurnUpdateTool waiting + TurnUpdateTask，带 TaskID/TaskCallID 以建立
// 任务投影与 call 绑定），随后阻塞等待 TurnInput（异步工具回执）。
type hostTaskRunner struct {
	started chan struct{}
	once    sync.Once
	taskID  string
	callID  string
	status  TaskStatus

	mu     sync.Mutex
	inputs []TurnInput
}

func newHostTaskRunner(taskID, callID string) *hostTaskRunner {
	return &hostTaskRunner{
		started: make(chan struct{}),
		taskID:  taskID,
		callID:  callID,
		status:  TaskRunning,
	}
}

func (r *hostTaskRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: r.callID, Phase: ToolWaiting, Interruptible: true, CancelMode: CancelCooperativeMode,
		Wait: WaitSpec{Kind: WaitTask, Ref: r.taskID},
	}})
	req.OnUpdate(TurnUpdate{
		Kind:       TurnUpdateTask,
		TaskID:     r.taskID,
		TaskCallID: r.callID,
		TaskStatus: r.status,
		Wait:       WaitSpec{Kind: WaitTask, Ref: r.taskID},
		Status:     TurnAwaitingTask,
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
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: r.callID, Phase: ToolSettled, Outcome: ToolDone, Reason: "task_result",
	}})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "task settled"}}}, nil
}

func (r *hostTaskRunner) got() []TurnInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]TurnInput(nil), r.inputs...)
}

func newHostTestAgent(t *testing.T, runner TurnRunner) (*Agent, *Chat) {
	t.Helper()
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatalf("agent init: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}
	return a, c
}

func startHostTaskTurn(t *testing.T, c *Chat, runner *hostTaskRunner) {
	t.Helper()
	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Tasks) == 1 && s.Tasks[0].Status == TaskRunning && s.Turns[0].Status == TurnAwaitingTask
	})
}

func TestAgentSubmitTaskResultRoutesByID(t *testing.T) {
	runner := newHostTaskRunner("task_1", "call_1")
	a, c := newHostTestAgent(t, runner)
	startHostTaskTurn(t, c, runner)

	task, chatID, ok := a.FindTask("task_1")
	if !ok || chatID != c.ID() {
		t.Fatalf("find task = %+v chat=%q ok=%v", task, chatID, ok)
	}
	if task.CallID != "call_1" || task.TurnID == "" || task.TurnID != c.Snapshot().Turns[0].TurnID {
		t.Fatalf("task binding = %+v", task)
	}

	r, err := a.SubmitTaskResult("task_1", `{"ok":true,"state":"done","result_summary":"42"}`, false)
	if err != nil || !r.Accepted {
		t.Fatalf("submit = %+v err=%v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	snap := c.Snapshot()
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn = %s", snap.Turns[0].Status)
	}
	if len(snap.Tasks) != 1 || snap.Tasks[0].Status != TaskDone {
		t.Fatalf("task after result = %+v", snap.Tasks)
	}
	got := runner.got()
	if len(got) != 1 || got[0].Kind != TurnInputToolResult || got[0].Result == nil ||
		got[0].Result.CallID != "call_1" || got[0].Result.IsError {
		t.Fatalf("runner inputs = %+v", got)
	}

	if _, err := a.SubmitTaskResult("task_1", "again", false); !errors.Is(err, ErrTaskSettled) {
		t.Fatalf("duplicate submit err = %v, want ErrTaskSettled", err)
	}
	if _, err := a.SubmitTaskResult("task_unknown", "x", false); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown submit err = %v, want ErrTaskNotFound", err)
	}
}

func TestAgentCancelTaskRoutesByID(t *testing.T) {
	runner := newHostTaskRunner("task_1", "call_1")
	a, c := newHostTestAgent(t, runner)
	startHostTaskTurn(t, c, runner)

	r, err := a.CancelTask("task_1")
	if err != nil || !r.Accepted {
		t.Fatalf("cancel = %+v err=%v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	snap := c.Snapshot()
	if len(snap.Tasks) != 1 || snap.Tasks[0].Status != TaskCancelled {
		t.Fatalf("task after cancel = %+v", snap.Tasks)
	}
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn = %s", snap.Turns[0].Status)
	}
	got := runner.got()
	if len(got) != 1 || got[0].Kind != TurnInputToolResult || got[0].Result == nil ||
		got[0].Result.CallID != "call_1" || !got[0].Result.IsError {
		t.Fatalf("runner inputs = %+v", got)
	}
	if got[0].Result.Content != `{"ok":false,"state":"cancelled"}` {
		t.Fatalf("cancel content = %q", got[0].Result.Content)
	}

	// 终态重复取消：幂等拒绝（Accepted=false），不返回 error。
	r, err = a.CancelTask("task_1")
	if err != nil || r.Accepted || r.Code != CodeInvalid {
		t.Fatalf("duplicate cancel = %+v err=%v", r, err)
	}
	if _, err := a.CancelTask("task_unknown"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown cancel err = %v, want ErrTaskNotFound", err)
	}
}

func TestAgentAnswerAskRoutesByID(t *testing.T) {
	a, c := newHostTestAgent(t, nil)

	if r, err := c.OpenAsk("ask_h", "", "continue?", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open ask = %+v err=%v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })

	ask, chatID, ok := a.FindAsk("ask_h")
	if !ok || chatID != c.ID() || ask.Status != AskPending || ask.Question != "continue?" {
		t.Fatalf("find ask = %+v chat=%q ok=%v", ask, chatID, ok)
	}

	r, err := a.AnswerAsk("ask_h", "because")
	if err != nil || !r.Accepted {
		t.Fatalf("answer = %+v err=%v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskAnswered)) == 1 })
	ask, _, ok = a.FindAsk("ask_h")
	if !ok || ask.Status != AskAnswered || ask.Answer != "because" {
		t.Fatalf("ask after answer = %+v ok=%v", ask, ok)
	}

	// 已 resolved 的重复回答：幂等拒绝。
	r, err = a.AnswerAsk("ask_h", "again")
	if err != nil || r.Accepted || r.Code != CodeInvalid {
		t.Fatalf("duplicate answer = %+v err=%v", r, err)
	}

	// CancelAsk 只对 pending 生效。
	if r, err := c.OpenAsk("ask_c", "", "sure?", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open ask_c = %+v err=%v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })
	if r, err := a.CancelAsk("ask_c"); err != nil || !r.Accepted {
		t.Fatalf("cancel ask = %+v err=%v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskCancelled)) == 1 })
	if r, err := a.AnswerAsk("ask_c", "late"); err != nil || r.Accepted || r.Code != CodeInvalid {
		t.Fatalf("answer cancelled ask = %+v err=%v", r, err)
	}
}

func TestAgentFindTaskAsk(t *testing.T) {
	runner := newHostTaskRunner("task_b", "call_b")
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatalf("agent init: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })

	idle, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatalf("create idle chat: %v", err)
	}
	busy, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatalf("create busy chat: %v", err)
	}
	startHostTaskTurn(t, busy, runner)

	// 跨 Chat 定位：任务在 busy，idle 不参与。
	task, chatID, ok := a.FindTask("task_b")
	if !ok || chatID != busy.ID() || chatID == idle.ID() {
		t.Fatalf("cross-chat find = %+v chat=%q ok=%v", task, chatID, ok)
	}

	if task, chatID, ok := a.FindTask("nope"); ok || chatID != "" || task.ID != "" {
		t.Fatalf("unknown task = %+v chat=%q ok=%v", task, chatID, ok)
	}
	if ask, chatID, ok := a.FindAsk("nope"); ok || chatID != "" || ask.ID != "" {
		t.Fatalf("unknown ask = %+v chat=%q ok=%v", ask, chatID, ok)
	}
	if _, err := a.AnswerAsk("nope", "x"); !errors.Is(err, ErrAskNotFound) {
		t.Fatalf("unknown answer err = %v", err)
	}
	if _, err := a.CancelAsk("nope"); !errors.Is(err, ErrAskNotFound) {
		t.Fatalf("unknown cancel ask err = %v", err)
	}

	// 让等待中的 turn 收口，避免清理时 runner 堵塞。
	if _, err := a.CancelTask("task_b"); err != nil {
		t.Fatalf("cancel task_b: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return busy.State().Idle })
}
