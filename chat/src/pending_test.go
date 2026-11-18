// 异步工具回执续轮（MOD-1 M6f-2）：Pending 轮内无限等待 / tool_result 回填 /
// ctx 取消退出 / 等待期间插话。chat 层不存在等待回执超时。
package chat

import (
	"context"
	"strings"
	"testing"
	"time"
)

// ─── 测试桩 ─────────────────────────────────────────────────────────

func toolResultItem(id, callID, content string) InboxItem {
	return InboxItem{
		ID: id, Type: InboxTypeToolResult, Status: "pending",
		Result: &ToolResult{CallID: callID, Content: content},
	}
}

// stoppingWaiter 模拟「无法继续等待」的 Inbox（ok=false, err=nil）：引擎应显式失败，
// 不得忙循环。
type stoppingWaiter struct{}

func (stoppingWaiter) Poll(context.Context) (InboxItem, bool, error) { return InboxItem{}, false, nil }
func (stoppingWaiter) Wait(context.Context) (InboxItem, bool, error) { return InboxItem{}, false, nil }
func (stoppingWaiter) Requeue(context.Context, InboxItem) error      { return nil }

// ─── 用例 ───────────────────────────────────────────────────────────

// TestEnginePendingResult：Pending → 轮内等待 → 回执到达按同步路径续轮（只派发一次）。
func TestEnginePendingResult(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "after"}, done("stop")},
	}}
	tools := &fakeTools{pending: true}
	sink := &fakeSink{}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, tools, sink, store, RuntimeConfig{})
	rt.deps.Inbox = &fakeInbox{items: []InboxItem{toolResultItem("ib1", "c1", "ok")}}

	res, err := rt.RunTurn(context.Background(), "t1")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Finish != "stop" || res.FinalText != "after" || rt.State().Status != TurnStatusComplete {
		t.Fatalf("res=%+v state=%+v", res, rt.State())
	}
	if len(tools.calls) != 1 {
		t.Fatalf("Dispatch 次数=%d want 1", len(tools.calls))
	}
	if len(llm.reqs) != 2 {
		t.Fatalf("StepRequest 次数=%d want 2", len(llm.reqs))
	}
	last := llm.reqs[1].Messages
	if len(last) == 0 {
		t.Fatal("第 2 次请求无消息")
	}
	toolMsg := last[len(last)-1]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "c1" || toolMsg.Content != "ok" {
		t.Fatalf("第 2 次请求尾部 tool 消息错：%+v", toolMsg)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Result.Content != "ok" || res.ToolCalls[0].Result.IsError {
		t.Fatalf("工具记录错：%+v", res.ToolCalls)
	}
	var hasResult bool
	for _, e := range sink.events {
		hasResult = hasResult || e.Type == EventToolResult
	}
	if !hasResult {
		t.Fatalf("EventSink 缺 tool_result：%+v", sink.types())
	}
	if len(store.messages) != 3 || store.messages[1].Role != "tool" || store.messages[1].Content != "ok" {
		t.Fatalf("落库消息错：%+v", store.messages)
	}
}

// TestEnginePendingInsertThenResult：等待期间先插话（插入帧正常执行、CommitInbox 一次），
// 再收到原回执 → 插话已执行且回执被消费（插话不打断等待）。
func TestEnginePendingInsertThenResult(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "插话回答"}, done("stop")},
		{{Type: StepEventDelta, Text: "done"}, done("stop")},
	}}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, &fakeTools{pending: true}, &fakeSink{}, store, RuntimeConfig{})
	rt.deps.Inbox = &fakeInbox{items: []InboxItem{
		insertItem("ib1", "插话"),
		toolResultItem("ib2", "c1", "late-ok"),
	}}

	res, err := rt.RunTurn(context.Background(), "t1")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Finish != "stop" || res.FinalText != "插话回答done" || rt.State().Status != TurnStatusComplete {
		t.Fatalf("res=%+v state=%+v", res, rt.State())
	}
	if len(llm.reqs) != 3 {
		t.Fatalf("StepRequest 次数=%d want 3（主帧 / 插入帧 / 主帧续轮）", len(llm.reqs))
	}
	if n := countContent(llm.reqs[1].Messages, "插话"); n != 1 {
		t.Fatalf("插入帧请求应含插话消息：%+v", llm.reqs[1].Messages)
	}
	third := llm.reqs[2].Messages
	if len(third) == 0 || third[0].Role != "system" || third[0].Content != InsertResumeNote {
		t.Fatalf("续轮请求最前应为续接说明：%+v", third)
	}
	toolMsg := third[len(third)-1]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "c1" || toolMsg.Content != "late-ok" {
		t.Fatalf("续轮请求尾部回执错：%+v", toolMsg)
	}
	if len(store.inbox) != 1 || store.inbox[0] != "ib1" {
		t.Fatalf("CommitInbox=%+v want [ib1]", store.inbox)
	}
	if n := countContent(store.messages, "插话"); n != 1 {
		t.Fatalf("插话消息应落库一次：%+v", store.messages)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Result.Content != "late-ok" || res.ToolCalls[0].Result.IsError {
		t.Fatalf("工具记录应为真实回执：%+v", res.ToolCalls)
	}
	if res.Frames != 0 || len(rt.State().Frames) != 0 {
		t.Fatalf("帧栈应收敛：res.Frames=%d state=%+v", res.Frames, rt.State())
	}
}

// TestEngineNestedInsertPendingResult：插入帧**自身**的异步工具回执不得被 `skipInbox` 挡住
// （嵌套插入帧等待期间仍须取件；插话暂存交回外层循环消费）。
func TestEngineNestedInsertPendingResult(t *testing.T) {
	c1 := ToolCall{ID: "c1", Name: "f"}
	c2 := ToolCall{ID: "c2", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &c1}, done("tool_calls", c1)},
		{{Type: StepEventToolCall, ToolCall: &c2}, done("tool_calls", c2)},
		{{Type: StepEventDelta, Text: "insert-done"}, done("stop")},
		{{Type: StepEventDelta, Text: "main-done"}, done("stop")},
	}}
	tools := &fakeTools{pending: true}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, tools, &fakeSink{}, store, RuntimeConfig{})
	rt.deps.Inbox = &fakeInbox{items: []InboxItem{
		insertItem("ib1", "插话"),
		toolResultItem("ib2", "c2", "r2"),
		toolResultItem("ib3", "c1", "r1"),
	}}

	res, err := rt.RunTurn(context.Background(), "t1")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Finish != "stop" || res.FinalText != "insert-donemain-done" || rt.State().Status != TurnStatusComplete {
		t.Fatalf("res=%+v state=%+v", res, rt.State())
	}
	if len(tools.calls) != 2 {
		t.Fatalf("Dispatch 次数=%d want 2（不得重复派发）", len(tools.calls))
	}
	got := map[string]ToolResult{}
	for _, rec := range res.ToolCalls {
		got[rec.CallID] = rec.Result
	}
	if len(got) != 2 || got["c1"].Content != "r1" || got["c2"].Content != "r2" ||
		got["c1"].IsError || got["c2"].IsError {
		t.Fatalf("工具记录错（嵌套插入帧回执不得走占位）：%+v", res.ToolCalls)
	}
	if len(store.inbox) != 1 || store.inbox[0] != "ib1" {
		t.Fatalf("CommitInbox=%+v want [ib1]", store.inbox)
	}
	if res.Frames != 0 || len(rt.State().Frames) != 0 {
		t.Fatalf("帧栈应收敛：res.Frames=%d state=%+v", res.Frames, rt.State())
	}
}

// TestEnginePendingPlaceholderAndHeldResult：同一 step 两个异步调用——等待期间插入占位 tool 消息
// （就地回填、不重复），后发先至的回执先暂存、轮到该调用时取用（不丢弃、不超时）。
func TestEnginePendingPlaceholderAndHeldResult(t *testing.T) {
	c1 := ToolCall{ID: "c1", Name: "f"}
	c2 := ToolCall{ID: "c2", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &c1}, {Type: StepEventToolCall, ToolCall: &c2}, done("tool_calls", c1, c2)},
		{{Type: StepEventDelta, Text: "after"}, done("stop")},
	}}
	tools := &fakeTools{pending: true}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, tools, &fakeSink{}, store, RuntimeConfig{
		PendingPlaceholder: "（工具执行中，结果稍后返回）",
	})
	// 回执顺序与派发顺序相反（c2 先到）→ c2 必须被暂存并在其等待循环里取用。
	rt.deps.Inbox = &fakeInbox{items: []InboxItem{
		toolResultItem("ib2", "c2", "r2"),
		toolResultItem("ib1", "c1", "r1"),
	}}

	res, err := rt.RunTurn(context.Background(), "t1")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Finish != "stop" || res.FinalText != "after" || rt.State().Status != TurnStatusComplete {
		t.Fatalf("res=%+v state=%+v", res, rt.State())
	}
	if len(tools.calls) != 2 {
		t.Fatalf("Dispatch 次数=%d want 2（不得重复派发）", len(tools.calls))
	}
	if len(res.ToolCalls) != 2 || res.ToolCalls[0].Result.Content != "r1" || res.ToolCalls[1].Result.Content != "r2" {
		t.Fatalf("工具记录错（回执应各归其调用）：%+v", res.ToolCalls)
	}
	// 第 2 次请求：每个调用恰一条 tool 消息（占位被就地回填，不产生第二条）。
	last := llm.reqs[1].Messages
	var c1Msgs, c2Msgs int
	for _, m := range last {
		if m.Role != "tool" {
			continue
		}
		switch m.ToolCallID {
		case "c1":
			c1Msgs++
			if m.Content != "r1" {
				t.Fatalf("c1 占位未回填真实结果：%+v", m)
			}
		case "c2":
			c2Msgs++
			if m.Content != "r2" {
				t.Fatalf("c2 占位未回填真实结果：%+v", m)
			}
		}
	}
	if c1Msgs != 1 || c2Msgs != 1 {
		t.Fatalf("tool 消息数 c1=%d c2=%d want 各 1：%+v", c1Msgs, c2Msgs, last)
	}
}

// TestEnginePendingEventDriven：不推进时间 / 不轮询——引擎阻塞在 Inbox.Wait 后，
// Push 回执即唤醒并续轮。
func TestEnginePendingEventDriven(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "after"}, done("stop")},
	}}
	inbox := &fakeInbox{waiting: make(chan struct{}, 1)}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, &fakeTools{pending: true}, &fakeSink{}, store, RuntimeConfig{})
	rt.deps.Inbox = inbox

	type outcome struct {
		res TurnResult
		err error
	}
	doneCh := make(chan outcome, 1)
	go func() {
		res, err := rt.RunTurn(context.Background(), "t1")
		doneCh <- outcome{res: res, err: err}
	}()

	select {
	case <-inbox.waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("引擎未进入 Inbox.Wait（仍在轮询？）")
	}
	inbox.Push(toolResultItem("ib1", "c1", "ok"))

	select {
	case out := <-doneCh:
		if out.err != nil {
			t.Fatalf("RunTurn: %v", out.err)
		}
		if out.res.FinalText != "after" || rt.State().Status != TurnStatusComplete {
			t.Fatalf("res=%+v state=%+v", out.res, rt.State())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Push 未唤醒等待中的引擎")
	}
	if len(store.messages) != 3 || store.messages[1].Content != "ok" {
		t.Fatalf("回执应落库：%+v", store.messages)
	}
}

// TestEnginePendingIndefiniteWaitUntilCancel：无回执时一直等待（不产生超时终态）；
// 用户取消（ctx.Done）→ 整轮 interrupted。
func TestEnginePendingIndefiniteWaitUntilCancel(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "should-not-run"}, done("stop")},
	}}
	inbox := &fakeInbox{waiting: make(chan struct{}, 1)}
	tools := &fakeTools{pending: true}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, tools, &fakeSink{}, store, RuntimeConfig{})
	rt.deps.Inbox = inbox

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		res TurnResult
		err error
	}
	doneCh := make(chan outcome, 1)
	go func() {
		res, err := rt.RunTurn(ctx, "t1")
		doneCh <- outcome{res: res, err: err}
	}()

	select {
	case <-inbox.waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("引擎未进入 Inbox.Wait")
	}
	// 等待期间不推进任何时钟：不得自行结束（无超时）。
	select {
	case out := <-doneCh:
		t.Fatalf("无回执不应结束：res=%+v err=%v", out.res, out.err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()

	select {
	case out := <-doneCh:
		if out.err != nil {
			t.Fatalf("取消收尾不应返回错误：%v", out.err)
		}
		if rt.State().Status != TurnStatusInterrupted || out.res.Finish != "interrupted" {
			t.Fatalf("取消应收敛为 interrupted：res=%+v state=%+v", out.res, rt.State())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消未唤醒等待中的引擎")
	}
	if len(llm.reqs) != 1 {
		t.Fatalf("超时/取消后不得续轮：StepRequest 次数=%d", len(llm.reqs))
	}
	if len(tools.calls) != 1 {
		t.Fatalf("Dispatch 次数=%d want 1", len(tools.calls))
	}
	// 取消路径不写 tool 消息（无超时占位结果）。
	if len(store.messages) != 1 {
		t.Fatalf("取消时不应落 tool 消息：%+v", store.messages)
	}
}

// TestEnginePendingCancelBeforeResult：回执尚未到达即取消 → interrupted，不续轮。
func TestEnginePendingCancelBeforeResult(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "should-not-run"}, done("stop")},
	}}
	inbox := &fakeInbox{waiting: make(chan struct{}, 1)}
	rt := newEngine(t, llm, &fakeTools{pending: true}, &fakeSink{}, &fakeTurnStore{}, RuntimeConfig{})
	rt.deps.Inbox = inbox

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	go func() {
		_, err := rt.RunTurn(ctx, "t1")
		doneCh <- err
	}()
	select {
	case <-inbox.waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("引擎未进入 Inbox.Wait")
	}
	cancel()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消未退出等待")
	}
	if rt.State().Status != TurnStatusInterrupted || len(llm.reqs) != 1 {
		t.Fatalf("state=%+v steps=%d", rt.State(), len(llm.reqs))
	}
}

// TestEnginePendingStopsWithoutInput：Wait 返回 ok=false, err=nil（无法继续等待）→
// 本轮显式失败（不忙循环、不合成成功）。
func TestEnginePendingStopsWithoutInput(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
	}}
	rt := newEngine(t, llm, &fakeTools{pending: true}, &fakeSink{}, &fakeTurnStore{}, RuntimeConfig{})
	rt.deps.Inbox = stoppingWaiter{}

	_, err := rt.RunTurn(context.Background(), "t1")
	if err == nil || !strings.Contains(err.Error(), "inbox wait stopped without input") {
		t.Fatalf("应返回明确等待终止错误：%v", err)
	}
	if rt.State().Status != TurnStatusError {
		t.Fatalf("应收敛为 failed：%+v", rt.State())
	}
	if len(llm.reqs) != 1 {
		t.Fatalf("失败后不得续轮：StepRequest 次数=%d", len(llm.reqs))
	}
}

// TestEnginePendingNoInboxKeepsOldBehavior：无 Inbox → 立即返回 pending，无额外 step。
func TestEnginePendingNoInboxKeepsOldBehavior(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	llm := &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "should-not-run"}, done("stop")},
	}}
	store := &fakeTurnStore{}
	rt := newEngine(t, llm, &fakeTools{pending: true}, &fakeSink{}, store, RuntimeConfig{})

	res, err := rt.RunTurn(context.Background(), "t1")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Finish != "pending" || rt.State().Status != TurnStatusAwaitingTool {
		t.Fatalf("res=%+v state=%+v", res, rt.State())
	}
	if len(llm.reqs) != 1 {
		t.Fatalf("StepRequest 次数=%d want 1", len(llm.reqs))
	}
	if len(store.messages) != 1 { // 只有 assistant（tool_call）
		t.Fatalf("挂起时不应落 tool 消息：%+v", store.messages)
	}
}
