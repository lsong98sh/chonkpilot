package server

import (
	"context"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/chat"
)

type fakeToolInvoker struct {
	out chat.ToolOutcome
	err error
}

func (f fakeToolInvoker) Dispatch(context.Context, chat.ToolCall) (chat.ToolOutcome, error) {
	return f.out, f.err
}
func (fakeToolInvoker) Cancel(context.Context, string, string) (bool, error) { return false, nil }
func (fakeToolInvoker) Detach(context.Context, string, string) (string, error) {
	return "", nil
}

func TestAgentToolExecutorMapsDenied(t *testing.T) {
	e := newAgentToolExecutor(fakeToolInvoker{out: chat.ToolOutcome{
		Denied: true,
		Result: chat.ToolResult{Content: "不在本轮白名单内", IsError: true},
	}})
	got, err := e.Dispatch(context.Background(), agent.ToolCall{ID: "c1", Name: "x"})
	if err != nil {
		t.Fatalf("Dispatch err = %v", err)
	}
	if !got.Denied {
		t.Fatalf("chat.ToolOutcome.Denied 未映射到 runpub.ToolOutcome: %+v", got)
	}
	// 拒绝说明必须保留（模型据此改用白名单内工具）。
	if got.Content != "不在本轮白名单内" || !got.IsError {
		t.Fatalf("拒绝说明丢失: %+v", got)
	}
}

func TestAgentToolExecutorPendingNotDenied(t *testing.T) {
	e := newAgentToolExecutor(fakeToolInvoker{out: chat.ToolOutcome{Pending: true}})
	got, err := e.Dispatch(context.Background(), agent.ToolCall{ID: "c1", Name: "x"})
	if err != nil {
		t.Fatalf("Dispatch err = %v", err)
	}
	if got.Denied || !got.Pending {
		t.Fatalf("Pending 不应标记 Denied: %+v", got)
	}
}
