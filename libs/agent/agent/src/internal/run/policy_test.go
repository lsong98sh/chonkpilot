package run

import (
	"context"
	"errors"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

type fakeCancelPolicy struct{}

func (fakeCancelPolicy) CancelMode(agent.ToolMeta) agent.CancelMode { return agent.CancelNoneMode }

type fakeContinuePolicy struct{}

func (fakeContinuePolicy) Continue(agent.ContinueInput) agent.ContinueDecision {
	return agent.ContinueDecision{Continue: true, Text: "CTRL"}
}

func TestPoliciesInjected(t *testing.T) {
	// Cancel：注入策略优先于内置 resolveCancelMode。
	r := New(Config{
		Policies: agent.Policies{Cancel: fakeCancelPolicy{}},
		ToolMeta: map[string]agent.ToolMeta{"ro": {ReadOnly: true}},
	})
	var got agent.TurnUpdate
	r.instrumentUpdates(func(u agent.TurnUpdate) { got = u })(agent.TurnUpdate{
		Kind: agent.TurnUpdateTool,
		Tool: agent.ToolCallState{Name: "ro", Phase: agent.ToolWaiting},
	})
	if got.Tool.CancelMode != agent.CancelNoneMode {
		t.Fatalf("注入策略未生效：CancelMode=%q want none", got.Tool.CancelMode)
	}

	// Continue：注入策略优先于 AutoContinue 配置（配置关闭仍应续写）。
	step := &scriptedStep{replies: []StepReply{
		{Text: "part", Finish: FinishLength},
		{Text: "done"},
	}}
	r2 := New(Config{
		Step: step.fn, MaxSteps: 4,
		AutoContinue: false, AutoContinueMax: 0,
		Policies: agent.Policies{Continue: fakeContinuePolicy{}},
	})
	res, err := r2.RunTurn(context.Background(), agent.TurnRequest{TurnID: "p1"})
	if err != nil {
		t.Fatalf("RunTurn err = %v", err)
	}
	var sawContinue bool
	for _, m := range res.Messages {
		if m.Kind == KindContinue {
			sawContinue = true
			if m.Text != "CTRL" {
				t.Fatalf("续写文案=%q want CTRL", m.Text)
			}
		}
	}
	if !sawContinue {
		t.Fatalf("注入的 ContinuePolicy 未生效：messages=%+v", res.Messages)
	}
}

// 未注入策略时必须保持历史默认（防回归）。
func TestPoliciesDefaultPathUnchanged(t *testing.T) {
	step := &scriptedStep{replies: []StepReply{
		{Text: "part", Finish: FinishLength},
		{Text: "done"},
	}}
	r := New(Config{Step: step.fn, MaxSteps: 4, AutoContinue: false, AutoContinueMax: 0})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{TurnID: "p2"})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("RunTurn err = %v want ErrIncomplete", err)
	}
	for _, m := range res.Messages {
		if m.Kind == KindContinue {
			t.Fatalf("未开启续写却出现 continue 消息: %+v", m)
		}
	}
	if len(res.Messages) != 1 || res.Messages[0].Text != "part" {
		t.Fatalf("默认路径消息=%+v want 单条 partial", res.Messages)
	}
}
