package run

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// 策略拒绝（Denied）：工具实现未执行，内核必须落 ToolDenied 终态并回固定回执。
func TestDeniedToolSettlesDenied(t *testing.T) {
	step := &scriptedStep{replies: []StepReply{
		{ToolCalls: []agent.ToolCall{{ID: "c1", Name: "x", Arguments: json.RawMessage(`{}`)}}},
		{Text: "done"},
	}}
	tools := &fakeTool{dispatch: func(context.Context, agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Denied: true}, nil
	}}

	var mu sync.Mutex
	var updates []agent.TurnUpdate
	r := New(Config{Step: step.fn, Tools: tools, MaxSteps: 4})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID: "d1",
		OnUpdate: func(u agent.TurnUpdate) {
			mu.Lock()
			updates = append(updates, u)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("RunTurn err = %v", err)
	}

	var sawDenied, sawRunning bool
	for _, u := range updates {
		if u.Kind != agent.TurnUpdateTool {
			continue
		}
		switch {
		case u.Tool.Phase == agent.ToolRunning:
			sawRunning = true
		case u.Tool.Phase == agent.ToolSettled && u.Tool.Outcome == agent.ToolDenied:
			sawDenied = true
		}
	}
	if !sawRunning {
		t.Fatal("缺少 running 事件")
	}
	if !sawDenied {
		t.Fatalf("缺少 ToolDenied 终态事件：%+v", updates)
	}

	var toolMsg string
	for _, m := range res.Messages {
		if m.Role == agent.RoleTool && m.ToolCallID == "c1" {
			toolMsg = m.Text
		}
	}
	if toolMsg != deniedToolResult {
		t.Fatalf("空正文应回落固定回执：tool=%q want %q", toolMsg, deniedToolResult)
	}
}

// 宿主给出的拒绝说明必须原样回喂（不得被固定回执覆盖）。
func TestDeniedKeepsHostReason(t *testing.T) {
	const reason = "错误: 工具 \"x\" 不在本轮白名单内"
	step := &scriptedStep{replies: []StepReply{
		{ToolCalls: []agent.ToolCall{{ID: "c1", Name: "x", Arguments: json.RawMessage(`{}`)}}},
		{Text: "done"},
	}}
	tools := &fakeTool{dispatch: func(context.Context, agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Denied: true, Content: reason, IsError: true}, nil
	}}
	r := New(Config{Step: step.fn, Tools: tools, MaxSteps: 4})
	res, err := r.RunTurn(context.Background(), agent.TurnRequest{TurnID: "d3"})
	if err != nil {
		t.Fatalf("RunTurn err = %v", err)
	}
	for _, m := range res.Messages {
		if m.Role == agent.RoleTool && m.ToolCallID == "c1" {
			if m.Text != reason {
				t.Fatalf("拒绝说明被改写：%q want %q", m.Text, reason)
			}
			return
		}
	}
	t.Fatal("缺少 denied 工具回执")
}

// 未标记 Denied 的正常结果不能被误判为策略拒绝。
func TestDeniedFlagNotInferred(t *testing.T) {
	step := &scriptedStep{replies: []StepReply{
		{ToolCalls: []agent.ToolCall{{ID: "c1", Name: "x", Arguments: json.RawMessage(`{}`)}}},
		{Text: "done"},
	}}
	tools := &fakeTool{dispatch: func(context.Context, agent.ToolCall) (ToolOutcome, error) {
		return ToolOutcome{Content: "ok", IsError: true}, nil
	}}
	var updates []agent.TurnUpdate
	r := New(Config{Step: step.fn, Tools: tools, MaxSteps: 4})
	if _, err := r.RunTurn(context.Background(), agent.TurnRequest{
		TurnID:   "d2",
		OnUpdate: func(u agent.TurnUpdate) { updates = append(updates, u) },
	}); err != nil {
		t.Fatalf("RunTurn err = %v", err)
	}
	for _, u := range updates {
		if u.Kind == agent.TurnUpdateTool && u.Tool.Phase == agent.ToolSettled && u.Tool.Outcome == agent.ToolDenied {
			t.Fatal("IsError=true 不应被推断为 ToolDenied（必须显式 Denied）")
		}
	}
}
