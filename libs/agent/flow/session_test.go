package flow_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
	"github.com/lsong98sh/chonkpilot-agent/flow/flowtest"
)

func sessionEchoDef() *flow.Definition {
	return newDef("session",
		entryNode("e", fe("echo")),
		actNode("echo", "echo", fe("c")),
		completeNode("c"),
	)
}

// TestSessionQueueEditWithdraw 覆盖：逐条成轮（不合并）、编辑/撤回仅未开始项。
func TestSessionQueueEditWithdraw(t *testing.T) {
	def := sessionEchoDef()
	echo := &flowtest.Action{Name: "echo", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.OK(ctx.Act.Input), nil
	}}
	mk := func(any) (*flow.Engine, error) {
		return flow.New(def, map[string]flow.Handler{"echo": echo}, time.Unix(1000, 0).UTC())
	}
	s := flow.NewSession(mk, "steer:1")

	if _, err := s.Submit(flow.InputFollowUp, "one"); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.TurnCount != 1 || len(s.Outputs) != 1 || s.Outputs[0] != "one" {
		t.Fatalf("turn=%d outputs=%v", s.TurnCount, s.Outputs)
	}

	_, _ = s.Submit(flow.InputFollowUp, "two")
	id3, _ := s.Submit(flow.InputFollowUp, "three")
	if err := s.Edit(id3, "THREE"); err != nil {
		t.Fatal(err)
	}
	id4, _ := s.Submit(flow.InputFollowUp, "four")
	if err := s.Withdraw(id4); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.TurnCount != 3 {
		t.Fatalf("turns=%d outputs=%v", s.TurnCount, s.Outputs)
	}
	if s.Outputs[1] != "two" || s.Outputs[2] != "THREE" {
		t.Fatalf("outputs=%v", s.Outputs)
	}

	// 已开始的输入不可编辑/撤回。
	if err := s.Edit("in_1", "x"); err == nil {
		t.Fatal("edit started input should fail")
	}
}

// TestSessionFailureVisible 覆盖：failed/unknown 轮次不再被当成成功的 nil。
func TestSessionFailureVisible(t *testing.T) {
	def := newDef("session-fail",
		entryNode("e", fe("bad")),
		actNode("bad", "bad", fe("c")),
		completeNode("c"),
	)
	bad := &flowtest.Action{Name: "bad", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Fail("boom", false, flow.EffectNone)
	}}
	mk := func(any) (*flow.Engine, error) {
		return flow.New(def, map[string]flow.Handler{"bad": bad}, time.Unix(1000, 0).UTC())
	}
	s := flow.NewSession(mk, "steer:1")
	if _, err := s.Submit(flow.InputFollowUp, "go"); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err == nil {
		t.Fatal("failed turn must return error")
	}
	if s.LastTurn == nil || s.LastTurn.Final != flow.ActFailed || s.LastTurn.Error == "" {
		t.Fatalf("last turn = %#v", s.LastTurn)
	}
}

// TestSessionPoisonInputDeadLetter 覆盖：NewTurn/Start 确定性失败时输入进入
// DeadLetter，不阻塞后续队列。
func TestSessionPoisonInputDeadLetter(t *testing.T) {
	def := sessionEchoDef()
	echo := &flowtest.Action{Name: "echo", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.OK(ctx.Act.Input), nil
	}}
	calls := 0
	mk := func(any) (*flow.Engine, error) {
		calls++
		if calls == 1 {
			return nil, fmt.Errorf("poison")
		}
		return flow.New(def, map[string]flow.Handler{"echo": echo}, time.Unix(1000, 0).UTC())
	}
	s := flow.NewSession(mk, "steer:1")
	if _, err := s.Submit(flow.InputFollowUp, "bad"); err == nil {
		t.Fatal("poison submit must return error")
	}
	if len(s.DeadLetter) != 1 || len(s.Queue) != 0 {
		t.Fatalf("dead=%d queue=%d", len(s.DeadLetter), len(s.Queue))
	}
	if _, err := s.Submit(flow.InputFollowUp, "good"); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.TurnCount != 1 || s.LastTurn == nil || s.LastTurn.Output != "good" {
		t.Fatalf("turns=%d last=%#v", s.TurnCount, s.LastTurn)
	}
}

// TestSessionStateQueueRestore 覆盖：队列/计数/结果可导出并恢复，队列输入
// 恢复后仍能按顺序成轮。
func TestSessionStateQueueRestore(t *testing.T) {
	def := sessionEchoDef()
	echo := &flowtest.Action{Name: "echo", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.OK(ctx.Act.Input), nil
	}}
	mk := func(any) (*flow.Engine, error) {
		return flow.New(def, map[string]flow.Handler{"echo": echo}, time.Unix(1000, 0).UTC())
	}
	st := flow.SessionState{
		SteerKey: "steer:1",
		Queue: []flow.Input{
			{ID: "in_1", Kind: flow.InputFollowUp, Payload: "one"},
			{ID: "in_2", Kind: flow.InputFollowUp, Payload: "two"},
		},
		NextID: 2, TurnCount: 0, StopOnFailure: true,
	}
	s := flow.NewSession(mk, "steer:1")
	if err := s.RestoreState(st); err != nil {
		t.Fatal(err)
	}
	if len(s.Queue) != 2 || s.NextID != 2 {
		t.Fatalf("queue=%d next=%d", len(s.Queue), s.NextID)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.TurnCount != 2 || len(s.Outputs) != 2 || s.Outputs[0] != "one" || s.Outputs[1] != "two" {
		t.Fatalf("turns=%d outputs=%#v", s.TurnCount, s.Outputs)
	}
}

// TestSessionStateActiveAttach 覆盖：活动 Flow 必须由驱动恢复 Engine 后
// Attach；Attach 前 Run 失败，不会跳过未完成 turn。
func TestSessionStateActiveAttach(t *testing.T) {
	def := sessionEchoDef()
	echo := &flowtest.Action{Name: "echo", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.OK(ctx.Act.Input), nil
	}}
	mk := func(any) (*flow.Engine, error) {
		return flow.New(def, map[string]flow.Handler{"echo": echo}, time.Unix(1000, 0).UTC())
	}
	s := flow.NewSession(mk, "steer:1")
	st := flow.SessionState{ActiveFlowID: "f#1", TurnCount: 1, StopOnFailure: true}
	if err := s.RestoreState(st); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err == nil {
		t.Fatal("run before attach must fail")
	}
	e, err := flow.New(def, map[string]flow.Handler{"echo": echo}, time.Unix(1000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.StartWithID("f#1", "one"); err != nil {
		t.Fatal(err)
	}
	if err := s.Attach(e); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.LastTurn == nil || s.LastTurn.Output != "one" {
		t.Fatalf("last = %#v", s.LastTurn)
	}
}

// TestSessionSteer 覆盖：Steer 投递到当前实例的 Wait/Race。
func TestSessionSteer(t *testing.T) {
	def := newDef("session-steer",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("llm"), fe("steer")),
		actNode("llm", "llm", fe("j")),
		waitNode("steer", "steer:1", 0, nil, fe("j")),
		joinNode("j", flow.JoinAny, fe("c")),
		completeNode("c"),
	)
	llm := &flowtest.Action{
		Name: "llm",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("llm:1", time.Time{}, nil), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("interrupted"), true
		},
	}
	mk := func(any) (*flow.Engine, error) {
		return flow.New(def, map[string]flow.Handler{"llm": llm}, time.Unix(1000, 0).UTC())
	}
	s := flow.NewSession(mk, "steer:1")
	if _, err := s.Submit(flow.InputFollowUp, "go"); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.TurnCount != 1 || !s.Active() {
		t.Fatalf("session not waiting: turns=%d", s.TurnCount)
	}
	if _, err := s.Submit(flow.InputSteer, "new-direction"); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(); err != nil {
		t.Fatal(err)
	}
	if s.TurnCount != 1 || llm.Cancels != 1 {
		t.Fatalf("turns=%d cancels=%d", s.TurnCount, llm.Cancels)
	}
}
