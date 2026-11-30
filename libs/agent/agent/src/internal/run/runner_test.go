package run

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// collectUpdates 返回一个 OnUpdate 回调与读取已收集更新的函数。
// runner 的 update 是同步调用，但取消场景涉及其它 goroutine，故加锁。
func collectUpdates() (func(agent.TurnUpdate), func() []agent.TurnUpdate) {
	var (
		mu  sync.Mutex
		got []agent.TurnUpdate
	)
	onUpdate := func(u agent.TurnUpdate) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, u)
	}
	snapshot := func() []agent.TurnUpdate {
		mu.Lock()
		defer mu.Unlock()
		return append([]agent.TurnUpdate(nil), got...)
	}
	return onUpdate, snapshot
}

// withoutMessages 过滤轮内即时消息更新（TurnUpdateMessage），保留 step/tool/inbox 等
// 控制面更新；消息更新单独由 messagesOf 断言。
func withoutMessages(updates []agent.TurnUpdate) []agent.TurnUpdate {
	out := make([]agent.TurnUpdate, 0, len(updates))
	for _, u := range updates {
		if u.Kind != agent.TurnUpdateMessage {
			out = append(out, u)
		}
	}
	return out
}

// messagesOf 取出即时上报的消息（与 TurnResult.Messages 同 ID）。
func messagesOf(updates []agent.TurnUpdate) []agent.Message {
	var out []agent.Message
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateMessage && u.Message != nil {
			out = append(out, *u.Message)
		}
	}
	return out
}

// requireStepEvents 断言 update 序列只含 step 事件，且状态依次为 want。
func requireStepEvents(t *testing.T, updates []agent.TurnUpdate, want ...agent.StepStatus) {
	t.Helper()
	updates = withoutMessages(updates)
	if len(updates) != len(want) {
		t.Fatalf("updates = %d, want %d: %+v", len(updates), len(want), updates)
	}
	for i, u := range updates {
		if u.Kind != agent.TurnUpdateStep {
			t.Fatalf("update[%d].Kind = %q, want %q", i, u.Kind, agent.TurnUpdateStep)
		}
		if u.Step.Index != 0 {
			t.Fatalf("update[%d].Step.Index = %d, want 0", i, u.Step.Index)
		}
		if u.Step.Status != want[i] {
			t.Fatalf("update[%d].Step.Status = %q, want %q", i, u.Step.Status, want[i])
		}
	}
}

func TestRunSingleStep(t *testing.T) {
	t.Parallel()

	var gotReq StepRequest
	step := func(ctx context.Context, req StepRequest) (StepReply, error) {
		// 先留快照，再改自己的入参：副本语义要求不影响 Chat 的切片。
		gotReq = StepRequest{
			TurnID:   req.TurnID,
			Model:    req.Model,
			Messages: append([]agent.Message(nil), req.Messages...),
			Tools:    append([]string(nil), req.Tools...),
		}
		req.Messages[0].Text = "mutated"
		req.Tools[0] = "mutated"
		return StepReply{
			Text:      "hello",
			Reasoning: "internal-cot",
			Usage:     agent.Usage{InputTokens: 3, OutputTokens: 5, TotalTokens: 8},
		}, nil
	}

	onUpdate, updates := collectUpdates()
	msgs := []agent.Message{{Role: agent.RoleUser, Text: "hi"}}
	tools := []string{"shell"}
	r := New(Config{Step: step})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t1",
		Messages: msgs,
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m1"}},
		Tools:    tools,
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}

	// 事件顺序：running -> complete，且带本轮模型（消息更新另行即时上报）。
	got := withoutMessages(updates())
	requireStepEvents(t, got, agent.StepRunning, agent.StepComplete)
	if got[0].Step.Model != "m1" || got[1].Step.Model != "m1" {
		t.Fatalf("step model = %q/%q, want m1", got[0].Step.Model, got[1].Step.Model)
	}

	// StepRequest 端口字段。
	if gotReq.TurnID != "t1" {
		t.Errorf("StepRequest.TurnID = %q, want t1", gotReq.TurnID)
	}
	if gotReq.Model != "m1" {
		t.Errorf("StepRequest.Model = %q, want m1", gotReq.Model)
	}
	if !reflect.DeepEqual(gotReq.Messages, msgs) || !reflect.DeepEqual(gotReq.Tools, tools) {
		t.Errorf("StepRequest = %+v, want messages %+v tools %+v", gotReq, msgs, tools)
	}

	// 原切片未被 Step 改动。
	if msgs[0].Text != "hi" || tools[0] != "shell" {
		t.Fatalf("req slices mutated: messages %+v tools %+v", msgs, tools)
	}

	// TurnResult：一条 assistant 消息 + Usage 透传。
	if res.Err != "" {
		t.Errorf("TurnResult.Err = %q, want empty", res.Err)
	}
	wantUsage := agent.Usage{InputTokens: 3, OutputTokens: 5, TotalTokens: 8}
	if res.Usage != wantUsage {
		t.Errorf("TurnResult.Usage = %+v, want %+v", res.Usage, wantUsage)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("TurnResult.Messages = %d, want 1", len(res.Messages))
	}
	m := res.Messages[0]
	// Reasoning（internal-cot）不进入对话正文，但随 assistant 消息保存（与旧引擎同口径）。
	if m.Role != agent.RoleAssistant || m.Text != "hello" || len(m.ToolCalls) != 0 || m.Reasoning != "internal-cot" {
		t.Fatalf("assistant message = %+v, want role assistant text hello reasoning internal-cot no tool calls", m)
	}
}

// TestRunStepEventCarriesProviderUsage：step 事件携带 provider/model/单步 usage（含原始明细）；
// 内核不计算金额（只透传事实）。
func TestRunStepEventCarriesProviderUsage(t *testing.T) {
	t.Parallel()

	step := func(context.Context, StepRequest) (StepReply, error) {
		return StepReply{
			Text:  "hi",
			Usage: agent.Usage{InputTokens: 10, OutputTokens: 20, TotalTokens: 30},
			UsageRaw: map[string]any{
				"cached_tokens": 4,
			},
		}, nil
	}
	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step})
	if _, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t-u",
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
		Actor:    agent.Actor{LLM: agent.LLMRef{Provider: "prov", Model: "m1"}},
		OnUpdate: onUpdate,
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	var done *agent.StepState
	for _, u := range withoutMessages(updates()) {
		if u.Kind == agent.TurnUpdateStep && u.Step.Status == agent.StepComplete {
			st := u.Step
			done = &st
		}
	}
	if done == nil {
		t.Fatal("应上报 step complete")
	}
	if done.Provider != "prov" || done.Model != "m1" {
		t.Fatalf("provider/model = %q/%q", done.Provider, done.Model)
	}
	if done.Usage.InputTokens != 10 || done.Usage.OutputTokens != 20 || done.Usage.TotalTokens != 30 {
		t.Fatalf("usage = %+v", done.Usage)
	}
	if done.Usage.Raw["cached_tokens"] != 4 {
		t.Fatalf("raw usage 未透传: %+v", done.Usage.Raw)
	}
}

func TestRunStepError(t *testing.T) {
	t.Parallel()

	stepErr := errors.New("boom")
	step := func(ctx context.Context, req StepRequest) (StepReply, error) {
		return StepReply{}, stepErr
	}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t2",
		OnUpdate: onUpdate,
	})
	if err == nil {
		t.Fatal("RunTurn err = nil, want step error")
	}
	// 返回 error 原样，便于上层 errors.Is/比较。
	if !errors.Is(err, stepErr) {
		t.Fatalf("RunTurn err = %v, want %v", err, stepErr)
	}
	if res.Err != "boom" {
		t.Errorf("TurnResult.Err = %q, want boom", res.Err)
	}
	if len(res.Messages) != 0 {
		t.Errorf("TurnResult.Messages = %d, want 0", len(res.Messages))
	}

	got := updates()
	requireStepEvents(t, got, agent.StepRunning, agent.StepFailed)
	if got[1].Reason != "boom" {
		t.Errorf("failed reason = %q, want boom", got[1].Reason)
	}
}

func TestRunContextCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	go func() {
		<-started
		cancel()
	}()
	step := func(ctx context.Context, req StepRequest) (StepReply, error) {
		close(started)
		<-ctx.Done() // 模拟 LLM 流式读到取消
		return StepReply{}, ctx.Err()
	}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step})
	res, err := r.RunTurn(ctx, agent.TurnRequest{
		TurnID:   "t3",
		OnUpdate: onUpdate,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunTurn err = %v, want context.Canceled", err)
	}
	if res.Err != context.Canceled.Error() {
		t.Errorf("TurnResult.Err = %q, want %q", res.Err, context.Canceled.Error())
	}
	if len(res.Messages) != 0 {
		t.Errorf("TurnResult.Messages = %d, want 0", len(res.Messages))
	}

	got := updates()
	requireStepEvents(t, got, agent.StepRunning, agent.StepCancelled)
	if got[1].Reason != context.Canceled.Error() {
		t.Errorf("cancelled reason = %q, want %q", got[1].Reason, context.Canceled.Error())
	}
}

// TestRunToolCallsWithoutExecutor 覆盖 P3.1 步骤 2 取代的旧边界：
// 工具调用不再让 turn 失败（ErrToolsUnsupported 已退休）；没有 ToolExecutor
// 时合成 "[no tool executor]" 错误回执，turn 继续走到下一步。
func TestRunToolCallsWithoutExecutor(t *testing.T) {
	t.Parallel()

	call := agent.ToolCall{ID: "c1", Name: "shell", Arguments: json.RawMessage(`{"cmd":"ls"}`)}
	calls := 0
	step := func(ctx context.Context, req StepRequest) (StepReply, error) {
		calls++
		if calls == 1 {
			return StepReply{
				Text:      "let me check",
				ToolCalls: []agent.ToolCall{call},
				Usage:     agent.Usage{TotalTokens: 7},
			}, nil
		}
		return StepReply{Text: "final", Usage: agent.Usage{TotalTokens: 2}}, nil
	}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t4",
		Actor:    agent.Actor{LLM: agent.LLMRef{Model: "m4"}},
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil (tool call is not a turn failure)", err)
	}
	if res.Err != "" {
		t.Errorf("TurnResult.Err = %q, want empty", res.Err)
	}
	// 已产生的 assistant 消息保留（含工具调用），随后是合成的错误回执。
	if len(res.Messages) != 3 {
		t.Fatalf("TurnResult.Messages = %d, want 3: %+v", len(res.Messages), res.Messages)
	}
	m := res.Messages[0]
	if m.Role != agent.RoleAssistant || m.Text != "let me check" {
		t.Fatalf("assistant message = %+v, want role assistant text %q", m, "let me check")
	}
	if len(m.ToolCalls) != 1 || m.ToolCalls[0].ID != "c1" || m.ToolCalls[0].Name != "shell" {
		t.Fatalf("assistant tool calls = %+v, want c1/shell", m.ToolCalls)
	}
	toolMsg := res.Messages[1]
	if toolMsg.Role != agent.RoleTool || toolMsg.ToolCallID != "c1" || toolMsg.Text != noToolExecutorContent {
		t.Fatalf("tool message = %+v, want role tool call c1 text %q", toolMsg, noToolExecutorContent)
	}
	if res.Messages[2].Role != agent.RoleAssistant || res.Messages[2].Text != "final" {
		t.Fatalf("final message = %+v, want assistant %q", res.Messages[2], "final")
	}
	if res.Usage.TotalTokens != 9 {
		t.Errorf("TurnResult.Usage = %+v, want total 9", res.Usage)
	}

	// 两步各自 running -> complete，中间工具 running -> settled(error)；
	// 三条消息（assistant/tool/assistant）另行即时上报。
	all := updates()
	if em := messagesOf(all); len(em) != 3 || em[0].Text != "let me check" || em[1].Role != agent.RoleTool || em[2].Text != "final" {
		t.Fatalf("message updates = %+v, want 3（assistant/tool/assistant）", em)
	}
	got := withoutMessages(all)
	if len(got) != 6 {
		t.Fatalf("updates = %d %+v, want 6", len(got), got)
	}
	requireSteps(t, got,
		stepEvent{0, agent.StepRunning}, stepEvent{0, agent.StepComplete},
		stepEvent{1, agent.StepRunning}, stepEvent{1, agent.StepComplete},
	)
	settled := toolsOf(got)
	if len(settled) != 2 || settled[1].Phase != agent.ToolSettled || settled[1].Outcome != agent.ToolError {
		t.Fatalf("tool updates = %+v, want running -> settled(error)", settled)
	}
}

func TestRunMissingStep(t *testing.T) {
	t.Parallel()

	onUpdate, updates := collectUpdates()
	r := New(Config{})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t5",
		OnUpdate: onUpdate,
	})
	if err == nil {
		t.Fatal("RunTurn err = nil, want missing Step error")
	}
	if err.Error() != "run: Step required" {
		t.Fatalf("RunTurn err = %q, want \"run: Step required\"", err.Error())
	}
	if res.Err != "run: Step required" {
		t.Errorf("TurnResult.Err = %q, want \"run: Step required\"", res.Err)
	}
	// 没有 Step 就没有任何 step 进展可上报。
	if got := updates(); len(got) != 0 {
		t.Fatalf("updates = %+v, want none", got)
	}
}

func TestRunNilOnUpdate(t *testing.T) {
	t.Parallel()

	step := func(ctx context.Context, req StepRequest) (StepReply, error) {
		return StepReply{Text: "ok"}, nil
	}
	r := New(Config{Step: step})
	// OnUpdate 省略（nil）：不得 panic，其余语义不变。
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{TurnID: "t6"})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Text != "ok" {
		t.Fatalf("TurnResult.Messages = %+v, want one assistant %q", res.Messages, "ok")
	}
}

func TestRunEmptyReply(t *testing.T) {
	t.Parallel()

	step := func(ctx context.Context, req StepRequest) (StepReply, error) {
		return StepReply{}, nil
	}

	onUpdate, updates := collectUpdates()
	r := New(Config{Step: step})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "t7",
		OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v, want nil", err)
	}
	// 空回复不追加 assistant 消息（与旧引擎一致）。
	if len(res.Messages) != 0 {
		t.Fatalf("TurnResult.Messages = %+v, want empty", res.Messages)
	}
	if res.Err != "" {
		t.Errorf("TurnResult.Err = %q, want empty", res.Err)
	}

	got := updates()
	requireStepEvents(t, got, agent.StepRunning, agent.StepComplete)
}
