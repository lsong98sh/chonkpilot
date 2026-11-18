// Pending 占位落库契约（与超时无关）。chat 层不再有等待回执超时。
package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakePendingSave 是一次 SavePendingTool 调用的记录。
type fakePendingSave struct {
	Call    ToolCall
	Content string
}

// fakePendingStore 是内存 TurnStore（重写 SaveMessage / SavePendingTool 以记录先后）。
// order 记录 SavePendingTool / SaveMessage 的先后（断言占位先于回执落库）。
type fakePendingStore struct {
	fakeTurnStore
	pending    []fakePendingSave
	pendingErr error
	order      []string
}

func (f *fakePendingStore) SaveMessage(ctx context.Context, msg Message) error {
	f.order = append(f.order, "message:"+msg.Role)
	return f.fakeTurnStore.SaveMessage(ctx, msg)
}

func (f *fakePendingStore) SavePendingTool(_ context.Context, call ToolCall, content string) error {
	f.order = append(f.order, "pending:"+call.ID)
	if f.pendingErr != nil {
		return f.pendingErr
	}
	f.pending = append(f.pending, fakePendingSave{Call: call, Content: content})
	return nil
}

// pendingScript 是「一次异步调用 + 后续 step」的固定脚本。
func pendingScript(call ToolCall) *fakeLLM {
	return &fakeLLM{scripts: [][]StepEvent{
		{{Type: StepEventToolCall, ToolCall: &call}, done("tool_calls", call)},
		{{Type: StepEventDelta, Text: "after"}, done("stop")},
	}}
}

// TestEnginePendingPlaceholderPersisted：本轮 persist → 等待前先 SavePendingTool
// （call/content 正确），且先于回执 tool 消息落库。
func TestEnginePendingPlaceholderPersisted(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	const placeholder = "（工具执行中，结果稍后返回）"
	store := &fakePendingStore{}
	rt := newEngine(t, pendingScript(call), &fakeTools{pending: true}, &fakeSink{}, store, RuntimeConfig{
		PendingPlaceholder: placeholder,
	})
	rt.deps.Inbox = &fakeInbox{items: []InboxItem{toolResultItem("ib1", "c1", "ok")}}

	if _, err := rt.RunTurn(context.Background(), "t1"); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(store.pending) != 1 {
		t.Fatalf("SavePendingTool 次数=%d want 1: %+v", len(store.pending), store.pending)
	}
	if store.pending[0].Call.ID != "c1" || store.pending[0].Content != placeholder {
		t.Fatalf("占位落库参数错：%+v", store.pending[0])
	}
	// 占位必须先于回执 tool 消息写入（等待前已落库）。
	pendingIdx, toolIdx := -1, -1
	for i, s := range store.order {
		switch s {
		case "pending:c1":
			pendingIdx = i
		case "message:tool":
			if toolIdx < 0 {
				toolIdx = i
			}
		}
	}
	if pendingIdx < 0 || toolIdx < 0 || pendingIdx > toolIdx {
		t.Fatalf("占位应先于回执落库：order=%v", store.order)
	}
}

// TestEnginePendingPlaceholderSaveFails：SavePendingTool 失败 → 本轮显式 failed（不静默丢占位）。
func TestEnginePendingPlaceholderSaveFails(t *testing.T) {
	call := ToolCall{ID: "c1", Name: "f"}
	store := &fakePendingStore{pendingErr: errors.New("db down")}
	rt := newEngine(t, pendingScript(call), &fakeTools{pending: true}, &fakeSink{}, store, RuntimeConfig{
		PendingPlaceholder: "占位",
	})
	rt.deps.Inbox = &fakeInbox{items: []InboxItem{toolResultItem("ib1", "c1", "ok")}}

	_, err := rt.RunTurn(context.Background(), "t1")
	if err == nil || !strings.Contains(err.Error(), "save pending tool message") {
		t.Fatalf("SavePendingTool 失败应返回错误：%v", err)
	}
	if rt.State().Status != TurnStatusError {
		t.Fatalf("应收敛为 failed：%+v", rt.State())
	}
	if len(store.pending) != 0 {
		t.Fatalf("失败时不得记录成功占位：%+v", store.pending)
	}
}
