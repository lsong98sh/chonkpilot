package run

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// ── finish / auto-continue / retry（P3.1 步骤 4） ────────────────────

// retryFrames 取出所有带 Retry 的 update 帧（不管 Kind）。
func retryFrames(updates []agent.TurnUpdate) []agent.RetryState {
	out := make([]agent.RetryState, 0, 1)
	for _, u := range updates {
		if u.Retry != nil {
			out = append(out, *u.Retry)
		}
	}
	return out
}

func TestAutoContinueLength(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "part", Finish: FinishLength, Usage: agent.Usage{TotalTokens: 3}},
		{Text: "done", Finish: FinishStop, Usage: agent.Usage{TotalTokens: 4}},
	}}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn, AutoContinue: true, AutoContinueMax: 2})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "c1",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m"}},
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	if res.Err != "" {
		t.Errorf("TurnResult.Err = %q, want empty", res.Err)
	}
	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "part"},
		wantMessage{role: agent.RoleUser, text: ContinuePrompt},
		wantMessage{role: agent.RoleAssistant, text: "done"},
	)
	if res.Usage.TotalTokens != 7 {
		t.Errorf("TurnResult.Usage = %+v, want total 7", res.Usage)
	}

	if got := step.calls(); got != 2 {
		t.Fatalf("Step calls = %d, want 2", got)
	}
	// 第二次 Step 的上下文必须包含 partial assistant 与「继续」。
	reqs := step.requests()
	if len(reqs) != 2 {
		t.Fatalf("StepRequests = %d, want 2", len(reqs))
	}
	second := reqs[1].Messages
	if len(second) != 2 || second[0].Text != "part" || second[1].Role != agent.RoleUser || second[1].Text != ContinuePrompt {
		t.Fatalf("second StepRequest.Messages = %+v, want [assistant part, user 继续]", second)
	}

	// 两步各自 running -> complete；续写不计额外的收口语义。
	requireSteps(t, updates(),
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
		stepEvent{1, agent.StepRunning}, stepEvent{1, agent.StepComplete},
	)
}

func TestAutoContinueMaxExceeded(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "part", Finish: FinishLength},
	}}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn, AutoContinue: true, AutoContinueMax: 1})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "c2",
		OnUpdate: onUpdate,
	})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("RunTurn err = %v, want ErrIncomplete", err)
	}
	if res.Err != ErrIncomplete.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, ErrIncomplete.Error())
	}
	// 续写 1 次后预算用尽：两条 partial assistant + 一条 continue。
	requireMessages(t, res.Messages,
		wantMessage{role: agent.RoleAssistant, text: "part"},
		wantMessage{role: agent.RoleUser, text: ContinuePrompt},
		wantMessage{role: agent.RoleAssistant, text: "part"},
	)
	if got := step.calls(); got != 2 {
		t.Fatalf("Step calls = %d, want 2 (1 + 1 continue)", got)
	}
	if got := stepsOf(updates()); len(got) != 4 {
		t.Fatalf("step events = %+v, want 4 (two complete steps)", got)
	}
}

func TestAutoContinueDisabled(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{name: "switch_off", cfg: Config{AutoContinue: false, AutoContinueMax: 3}},
		{name: "budget_zero", cfg: Config{AutoContinue: true, AutoContinueMax: 0}},
		{name: "budget_negative", cfg: Config{AutoContinue: true, AutoContinueMax: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := &scriptedStep{replies: []StepReply{{Text: "part", Finish: FinishLength}}}
			cfg := tc.cfg
			cfg.Step = step.fn

			onUpdate, updates := collectUpdates()
			r := New(cfg)
			res, err := r.RunTurn(context.Background(), agent.TurnRequest{
				TurnID:   "c3",
				OnUpdate: onUpdate,
			})
			if !errors.Is(err, ErrIncomplete) {
				t.Fatalf("RunTurn err = %v, want ErrIncomplete", err)
			}
			if res.Err != ErrIncomplete.Error() {
				t.Errorf("TurnResult.Err = %q, want %q", res.Err, ErrIncomplete.Error())
			}
			// 不追加「继续」：只有截断步自己的 assistant 消息。
			requireMessages(t, res.Messages, wantMessage{role: agent.RoleAssistant, text: "part"})
			if got := step.calls(); got != 1 {
				t.Fatalf("Step calls = %d, want 1", got)
			}
			requireSteps(t, updates(), stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete})
		})
	}
}

func TestFinishError(t *testing.T) {
	t.Parallel()

	step := &scriptedStep{replies: []StepReply{
		{Text: "half", Finish: FinishError, Usage: agent.Usage{TotalTokens: 2}},
	}}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "c4",
		OnUpdate: onUpdate,
	})
	if err == nil {
		t.Fatal("RunTurn err = nil, want finish=error")
	}
	if err.Error() != finishErrorReason {
		t.Errorf("RunTurn err = %q, want %q", err.Error(), finishErrorReason)
	}
	if res.Err != finishErrorReason {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, finishErrorReason)
	}
	// 已产生的 partial assistant 保留。
	requireMessages(t, res.Messages, wantMessage{role: agent.RoleAssistant, text: "half"})
	if res.Usage.TotalTokens != 2 {
		t.Errorf("TurnResult.Usage = %+v, want total 2", res.Usage)
	}

	// running -> failed（不伪造 complete），Reason 为稳定原因码。
	got := updates()
	requireSteps(t, got, stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepFailed})
	for _, u := range got {
		if u.Kind == agent.TurnUpdateStep && u.Step.Status == agent.StepFailed && u.Reason != finishErrorReason {
			t.Fatalf("failed reason = %q, want %q", u.Reason, finishErrorReason)
		}
	}
}

func TestRetryStateReported(t *testing.T) {
	t.Parallel()

	want := agent.RetryState{Attempt: 1, Max: 2, Phase: agent.RetryScheduled, LastError: "timeout"}
	step := &scriptedStep{replies: []StepReply{
		{Text: "ok", Finish: FinishStop, Retry: &want},
	}}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step.fn})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "c5",
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	requireMessages(t, res.Messages, wantMessage{role: agent.RoleAssistant, text: "ok"})

	got := updates()
	retries := retryFrames(got)
	if len(retries) != 1 {
		t.Fatalf("retry frames = %d %+v, want exactly 1", len(retries), retries)
	}
	if retries[0] != want {
		t.Fatalf("retry frame = %+v, want %+v", retries[0], want)
	}
	// 独立帧（Kind 零值）+ 正常 step 事件：Chat 在 Kind 分派前处理 Retry。
	for _, u := range got {
		if u.Retry != nil && u.Kind != "" {
			t.Fatalf("retry frame Kind = %q, want zero Kind (separate frame)", u.Kind)
		}
	}
	requireSteps(t, got, stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete})

	// 上报按值拷贝：适配器后续改写自己的 RetryState 不影响已上报帧。
	want.Phase = agent.RetryExhausted
	if retries := retryFrames(got); retries[0].Phase != agent.RetryScheduled {
		t.Fatalf("retry frame mutated through pointer: %+v", retries[0])
	}
}

func TestContinueDelayContextCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stepped := make(chan struct{})
	step := &scriptedStep{replies: []StepReply{{Text: "part", Finish: FinishLength}}}
	stepFn := func(ctx context.Context, req StepRequest) (StepReply, error) {
		reply, err := step.fn(ctx, req)
		// 只在第一次返回后放行取消 goroutine：宽限期远大于取消延迟，取消必然发生在
		// waitContinue 内（若实现退化为裸 sleep，本用例会等满 10s 超时被判定挂起）。
		select {
		case <-stepped:
		default:
			close(stepped)
		}
		return reply, err
	}

	go func() {
		<-stepped
		cancel()
	}()

	onUpdate, updates := collectUpdates()
	r := New(Config{
		Step:              stepFn,
		AutoContinue:      true,
		AutoContinueMax:   2,
		AutoContinueDelay: 10 * time.Second,
	})
	res, err := r.RunTurn(ctx, agent.TurnRequest{
		TurnID:   "c6",
		OnUpdate: onUpdate,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunTurn err = %v, want context.Canceled", err)
	}
	if res.Err != context.Canceled.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, context.Canceled.Error())
	}
	// 取消发生在续写之前：不再进入下一次 Step。
	if got := step.calls(); got != 1 {
		t.Fatalf("Step calls = %d, want 1 (no step after cancel)", got)
	}
	// 已产生的 partial assistant 保留（「继续」在等待前已追加，按设计保留）。
	if len(res.Messages) == 0 || res.Messages[0].Role != agent.RoleAssistant || res.Messages[0].Text != "part" {
		t.Fatalf("TurnResult.Messages = %+v, want partial assistant first", res.Messages)
	}
	// 不伪造额外的 step 终态事件（截断步已 complete）。
	requireSteps(t, updates(), stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete})
}

func TestContinueDelayStop(t *testing.T) {
	t.Parallel()

	input := make(chan agent.TurnInput, 1)
	step := &scriptedStep{replies: []StepReply{{Text: "part", Finish: FinishLength}}}

	go func() {
		// 宽限期 10s，停止在 10ms 后投递，必然落在 waitContinue 内。
		time.Sleep(10 * time.Millisecond)
		input <- agent.TurnInput{Kind: agent.TurnInputStop, Reason: "user_stop"}
	}()

	r := New(Config{
		Step:              step.fn,
		AutoContinue:      true,
		AutoContinueMax:   2,
		AutoContinueDelay: 10 * time.Second,
	})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID: "c7",
		Input:  input,
	})
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("RunTurn err = %v, want ErrStopped", err)
	}
	if res.Err != ErrStopped.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, ErrStopped.Error())
	}
	if got := step.calls(); got != 1 {
		t.Fatalf("Step calls = %d, want 1", got)
	}
}
