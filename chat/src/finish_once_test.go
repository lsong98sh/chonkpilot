// 终态只写一次（第 2 条 C）：finish / fail 的幂等短路。
package chat

import (
	"context"
	"errors"
	"testing"
)

// countingLifecycle 只统计 AfterTurn 次数（其余节点 no-op）。
type countingLifecycle struct{ afterTurn int }

func (c *countingLifecycle) Register(Hook, int, FailPolicy) {}

func (c *countingLifecycle) BeforeTurn(context.Context, *ExecContext, *TurnInfo) (Action, error) {
	return ActionContinue, nil
}
func (c *countingLifecycle) AfterTurn(context.Context, *ExecContext, *TurnResult) error {
	c.afterTurn++
	return nil
}
func (c *countingLifecycle) BeforeStep(context.Context, *ExecContext, *StepRequest) (Action, error) {
	return ActionContinue, nil
}
func (c *countingLifecycle) AfterStep(context.Context, *ExecContext, *StepResult) error { return nil }
func (c *countingLifecycle) BeforeTool(context.Context, *ExecContext, *ToolCall) (Action, error) {
	return ActionContinue, nil
}
func (c *countingLifecycle) AfterTool(context.Context, *ExecContext, *ToolResult) error { return nil }

func countTurnEvents(store *fakeTurnStore, typ TurnEventType) int {
	n := 0
	for _, ev := range store.events {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func countSinkEvents(sink *fakeSink, typ EventType) int {
	n := 0
	for _, ev := range sink.events {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

// TestRuntimeFinishOnlyOnce：连续 finish 两次 → turn_end / AfterTurn / turn_complete 各一次；
// 之后 fail 也短路（不重复落终态 / 发事件）。
func TestRuntimeFinishOnlyOnce(t *testing.T) {
	store := &fakeTurnStore{}
	sink := &fakeSink{}
	lc := &countingLifecycle{}
	rt := &Runtime{
		deps:        withDepsDefaults(Deps{Store: store, Sink: sink, Lifecycle: lc, Logger: discardLogger()}),
		p:           TurnParams{InstanceID: "ins", SessionID: "s1", TurnID: "t1"},
		state:       NewTurnState("s1", "t1"),
		resumeNotes: map[string]string{},
	}
	o := runOpts{turnID: "t1", persist: true, emit: true}

	res1, err := rt.finish(context.Background(), o, TurnStatusComplete, "stop", "hello", nil, nil, Usage{})
	if err != nil {
		t.Fatalf("first finish: %v", err)
	}
	if rt.state.Status != TurnStatusComplete || res1.FinalText != "hello" {
		t.Fatalf("state=%+v res=%+v", rt.state, res1)
	}

	res2, err := rt.finish(context.Background(), o, TurnStatusComplete, "stop", "hello", nil, nil, Usage{})
	if err != nil {
		t.Fatalf("second finish 应幂等：%v", err)
	}
	if res2.FinalText != "hello" || rt.state.Status != TurnStatusComplete {
		t.Fatalf("second finish res=%+v state=%+v", res2, rt.state)
	}

	// 不同终态 → 也短路（不改写已完成状态）。
	if _, err := rt.finish(context.Background(), o, TurnStatusInterrupted, "interrupted", "", nil, nil, Usage{}); err != nil {
		t.Fatalf("终态后 finish 应短路：%v", err)
	}
	if rt.state.Status != TurnStatusComplete {
		t.Fatalf("终态不得被改写：%+v", rt.state)
	}

	// fail 同样短路。
	boom := errors.New("late failure")
	if _, err := rt.fail(context.Background(), o, boom); !errors.Is(err, boom) {
		t.Fatalf("fail 应原样返回错误：%v", err)
	}

	if n := countTurnEvents(store, TurnEventEnd); n != 1 {
		t.Fatalf("turn_end 落库次数=%d want 1: %+v", n, store.events)
	}
	if n := countSinkEvents(sink, EventTurnComplete); n != 1 {
		t.Fatalf("turn_complete 事件次数=%d want 1: %v", n, sink.types())
	}
	if lc.afterTurn != 1 {
		t.Fatalf("AfterTurn 次数=%d want 1", lc.afterTurn)
	}
}
