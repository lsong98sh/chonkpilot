// 适配器单元测试：chat 端口 → 内部执行器（StepFunc/ToolExecutor）。
package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/chat/chatest"
)

func TestDrainChatStepAggregatesAndStreams(t *testing.T) {
	call := chat.ToolCall{ID: "c1", Name: "f", Arguments: `{"x":1}`}
	ch := make(chan chat.StepEvent, 8)
	ch <- chat.StepEvent{Type: chat.StepEventDelta, Text: "he"}
	ch <- chat.StepEvent{Type: chat.StepEventReasoning, Text: "why"}
	ch <- chat.StepEvent{Type: chat.StepEventToolCall, ToolCall: &call} // 被 done 聚合列表覆盖（去重）
	ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "length", ToolCalls: []chat.ToolCall{call},
		Usage: chat.Usage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7}}
	close(ch)

	var deltas []runpub.StepDelta
	reply, err := drainChatStep(ch, func(d runpub.StepDelta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if reply.Text != "he" || reply.Reasoning != "why" {
		t.Fatalf("reply text/reasoning = %q/%q", reply.Text, reply.Reasoning)
	}
	if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].ID != "c1" || string(reply.ToolCalls[0].Arguments) != `{"x":1}` {
		t.Fatalf("tool calls = %+v", reply.ToolCalls)
	}
	if reply.Usage.InputTokens != 3 || reply.Usage.OutputTokens != 4 || reply.Usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v", reply.Usage)
	}
	if reply.Finish != runpub.FinishLength {
		t.Fatalf("finish = %q", reply.Finish)
	}
	if len(deltas) != 2 || deltas[0].Text != "he" || deltas[1].Reasoning != "why" {
		t.Fatalf("deltas = %+v", deltas)
	}
}

func TestDrainChatStepErrors(t *testing.T) {
	t.Run("closed without done", func(t *testing.T) {
		ch := make(chan chat.StepEvent, 1)
		ch <- chat.StepEvent{Type: chat.StepEventDelta, Text: "part"}
		close(ch)
		reply, err := drainChatStep(ch, nil)
		if err == nil || !strings.Contains(err.Error(), "before done") {
			t.Fatalf("err = %v", err)
		}
		if reply.Text != "part" {
			t.Fatalf("partial text lost: %+v", reply)
		}
	})
	t.Run("done error", func(t *testing.T) {
		boom := errors.New("boom")
		ch := make(chan chat.StepEvent, 1)
		ch <- chat.StepEvent{Type: chat.StepEventDone, Err: boom}
		close(ch)
		if _, err := drainChatStep(ch, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		ch := make(chan chat.StepEvent, 1)
		ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "interrupted"}
		close(ch)
		if _, err := drainChatStep(ch, nil); err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("finish error", func(t *testing.T) {
		ch := make(chan chat.StepEvent, 1)
		ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "error"}
		close(ch)
		reply, err := drainChatStep(ch, nil)
		if err != nil || reply.Finish != runpub.FinishError {
			t.Fatalf("reply=%+v err=%v", reply, err)
		}
	})
}

func TestChatStepRequestFromAgent(t *testing.T) {
	specs := []chat.ToolSpec{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	req := runpub.StepRequest{
		TurnID: "turn_1",
		Model:  "m1",
		Messages: []agent.Message{
			{Role: agent.RoleUser, Text: "hi"},
			{Role: agent.RoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c1", Name: "a", Arguments: []byte(`{"n":1}`)}}},
			{Role: agent.RoleTool, ToolCallID: "c1", Text: "42"},
		},
		Tools: []string{"a", "c"},
	}
	got := chatStepRequestFromAgent(req, specs, "inst", "sess")
	if got.InstanceID != "inst" || got.SessionID != "sess" || got.TurnID != "turn_1" || got.Model != "m1" {
		t.Fatalf("identity = %+v", got)
	}
	if len(got.Messages) != 3 || got.Messages[0].Content != "hi" || got.Messages[2].ToolCallID != "c1" {
		t.Fatalf("messages = %+v", got.Messages)
	}
	if len(got.Messages[1].ToolCalls) != 1 || got.Messages[1].ToolCalls[0].Arguments != `{"n":1}` {
		t.Fatalf("tool call args = %+v", got.Messages[1].ToolCalls)
	}
	if len(got.Tools) != 2 || got.Tools[0].Name != "a" || got.Tools[1].Name != "c" {
		t.Fatalf("tools = %+v", got.Tools)
	}
	// names 为空 = 全量下发；不存在的名字被忽略。
	if all := chatToolSpecsForNames(specs, nil); len(all) != 3 {
		t.Fatalf("all specs = %d", len(all))
	}
	if got := chatToolSpecsForNames(specs, []string{"missing"}); len(got) != 0 {
		t.Fatalf("missing name leaked: %+v", got)
	}
}

func TestAgentStepFuncCallsLLMAndForwardsDeltas(t *testing.T) {
	call := chat.ToolCall{ID: "c1", Name: "f", Arguments: `{}`}
	inner := chatest.NewLLM([]chat.StepEvent{
		{Type: chat.StepEventDelta, Text: "he"},
		{Type: chat.StepEventReasoning, Text: "r"},
		{Type: chat.StepEventToolCall, ToolCall: &call},
		{Type: chat.StepEventDone, Finish: "tool_calls", ToolCalls: []chat.ToolCall{call},
			Usage: chat.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}},
	})
	step := newAgentStepFuncWithRetry(inner, []chat.ToolSpec{{Name: "f"}}, "inst", "sess", nil, 0)
	var deltas []runpub.StepDelta
	reply, err := step(context.Background(), runpub.StepRequest{
		TurnID: "turn_1", Model: "m", Tools: []string{"f"},
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
		OnDelta:  func(d runpub.StepDelta) { deltas = append(deltas, d) },
	})
	if err != nil {
		t.Fatalf("step: %v", err)
	}
	if reply.Text != "he" || reply.Reasoning != "r" || len(reply.ToolCalls) != 1 {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Finish != runpub.FinishStop {
		t.Fatalf("finish = %q", reply.Finish)
	}
	if len(deltas) != 2 || deltas[0].Text != "he" || deltas[1].Reasoning != "r" {
		t.Fatalf("deltas = %+v", deltas)
	}
	reqs := inner.Requests()
	if len(reqs) != 1 || reqs[0].TurnID != "turn_1" || reqs[0].Messages[0].Content != "hi" {
		t.Fatalf("llm request = %+v", reqs)
	}
	if len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "f" {
		t.Fatalf("llm tools = %+v", reqs[0].Tools)
	}
}

// retryLLM 在 Step 内触发一次可见重试回调。
type retryLLM struct{}

func (retryLLM) Step(_ context.Context, _ chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	if opts.OnRetry != nil {
		opts.OnRetry(2, 30*time.Millisecond)
	}
	ch := make(chan chat.StepEvent, 1)
	ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "stop"}
	close(ch)
	return ch, nil
}

func TestAgentStepFuncReportsRetry(t *testing.T) {
	step := newAgentStepFuncWithRetry(retryLLM{}, nil, "i", "s", nil, 0)
	reply, err := step(context.Background(), runpub.StepRequest{TurnID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Retry == nil || reply.Retry.Attempt != 2 || reply.Retry.Phase != agent.RetryScheduled {
		t.Fatalf("retry = %+v", reply.Retry)
	}
	if reply.Retry.NextAt.IsZero() {
		t.Fatalf("retry next_at missing: %+v", reply.Retry)
	}
	if _, err := newAgentStepFuncWithRetry(nil, nil, "i", "s", nil, 0)(context.Background(), runpub.StepRequest{}); err == nil {
		t.Fatal("nil LLMClient must error")
	}
}

// agentExecStubInvoker 是端口级 ToolInvoker 桩。
type agentExecStubInvoker struct {
	out   chat.ToolOutcome
	err   error
	calls []chat.ToolCall
}

func (s *agentExecStubInvoker) Dispatch(_ context.Context, call chat.ToolCall) (chat.ToolOutcome, error) {
	s.calls = append(s.calls, call)
	return s.out, s.err
}
func (*agentExecStubInvoker) Cancel(context.Context, string, string) (bool, error)   { return false, nil }
func (*agentExecStubInvoker) Detach(context.Context, string, string) (string, error) { return "", nil }

func TestAgentToolExecutorMapsOutcomes(t *testing.T) {
	call := agent.ToolCall{ID: "c1", Name: "f", Arguments: []byte(`{"a":1}`)}

	syncInv := &agentExecStubInvoker{out: chat.ToolOutcome{Result: chat.ToolResult{
		CallID: "c1", Content: "42", Meta: map[string]any{"artifact": "a1"},
	}}}
	out, err := newAgentToolExecutor(syncInv).Dispatch(context.Background(), call)
	if err != nil || out.Pending || out.Content != "42" || out.IsError {
		t.Fatalf("sync outcome = %+v err=%v", out, err)
	}
	if out.Meta["artifact"] != "a1" {
		t.Fatalf("sync outcome meta = %+v, want artifact=a1（ToolResult.Meta 透传）", out.Meta)
	}
	if len(syncInv.calls) != 1 || syncInv.calls[0].Arguments != `{"a":1}` {
		t.Fatalf("invoker call = %+v", syncInv.calls)
	}

	pendingInv := &agentExecStubInvoker{out: chat.ToolOutcome{Pending: true}}
	out, err = newAgentToolExecutor(pendingInv).Dispatch(context.Background(), call)
	if err != nil || !out.Pending {
		t.Fatalf("pending outcome = %+v err=%v", out, err)
	}

	errInv := &agentExecStubInvoker{out: chat.ToolOutcome{Result: chat.ToolResult{Content: "bad", IsError: true}}}
	out, err = newAgentToolExecutor(errInv).Dispatch(context.Background(), call)
	if err != nil || !out.IsError || out.Content != "bad" {
		t.Fatalf("error outcome = %+v err=%v", out, err)
	}

	boom := errors.New("dispatch failed")
	if _, err := newAgentToolExecutor(&agentExecStubInvoker{err: boom}).Dispatch(context.Background(), call); !errors.Is(err, boom) {
		t.Fatalf("dispatch err = %v", err)
	}
	if _, err := newAgentToolExecutor(nil).Dispatch(context.Background(), call); err == nil {
		t.Fatal("nil invoker must error")
	}
}

// retryOptsLLM 捕获 StepOptions，验证报文级重试配置透传。
type retryOptsLLM struct{ got chat.StepOptions }

func (l *retryOptsLLM) Step(_ context.Context, _ chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	l.got = opts
	ch := make(chan chat.StepEvent, 2)
	ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "stop"}
	close(ch)
	return ch, nil
}

func TestAgentStepFuncPassesRetryConfig(t *testing.T) {
	n := 2
	inner := &retryOptsLLM{}
	step := newAgentStepFuncWithRetry(inner, nil, "i", "s", &n, 1500*time.Millisecond)
	if _, err := step(context.Background(), runpub.StepRequest{}); err != nil {
		t.Fatalf("step: %v", err)
	}
	if inner.got.MaxRetries == nil || *inner.got.MaxRetries != 2 {
		t.Fatalf("MaxRetries = %v, want 2", inner.got.MaxRetries)
	}
	if inner.got.RetryBudget != 1500*time.Millisecond {
		t.Fatalf("RetryBudget = %v", inner.got.RetryBudget)
	}
}

// retryLiveLLM 在 done 之前回调两次 OnRetry（模拟两次失败重试）。
type retryLiveLLM struct{}

func (retryLiveLLM) Step(_ context.Context, _ chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	ch := make(chan chat.StepEvent, 3)
	if opts.OnRetry != nil {
		opts.OnRetry(1, 2*time.Second)
		opts.OnRetry(2, 3*time.Second)
	}
	ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "stop"}
	close(ch)
	return ch, nil
}

func TestAgentStepFuncReportsRetriesLive(t *testing.T) {
	n := 3
	var states []agent.RetryState
	step := newAgentStepFuncWithRetry(retryLiveLLM{}, nil, "i", "s", &n, 0)
	_, err := step(context.Background(), runpub.StepRequest{
		OnRetry: func(r agent.RetryState) { states = append(states, r) },
		OnDelta: func(runpub.StepDelta) {},
	})
	if err != nil {
		t.Fatalf("step: %v", err)
	}
	if len(states) != 2 || states[0].Attempt != 1 || states[1].Attempt != 2 {
		t.Fatalf("live retry states = %+v, want attempts 1,2", states)
	}
	if states[0].Max != 3 || states[0].Phase != agent.RetryScheduled || states[1].NextAt.IsZero() {
		t.Fatalf("retry state shape = %+v", states[0])
	}
}
