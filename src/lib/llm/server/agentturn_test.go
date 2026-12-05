// agentTurn 桥的单轮集成测试：Chat(History) + flowrun + chatest 脚本 LLM/工具。
package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/chat/chatest"
)

func newTestAgentTurn(t *testing.T, cfg agentTurnConfig) *agentTurn {
	t.Helper()
	turn, err := newAgentTurn(cfg)
	if err != nil {
		t.Fatalf("newAgentTurn: %v", err)
	}
	t.Cleanup(turn.Close)
	return turn
}

func TestAgentTurnFlowRunnerText(t *testing.T) {
	deps := chatest.NewDeps("i-flow", "s-flow", "", nil, chatest.Text("flow-reply", "stop"))
	var assistant []string
	turn := newTestAgentTurn(t, agentTurnConfig{
		InstanceID: deps.InstanceID,
		SessionID:  deps.SessionID,
		Step:       deps.LLM,
		Tools:      deps.Tools,
		OnAssistant: func(m agent.Message) error {
			assistant = append(assistant, m.Text)
			return nil
		},
	})
	snap, err := turn.Run(context.Background(), "flow hello")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(snap.Turns) != 1 || snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn = %+v", snap.Turns)
	}
	if len(assistant) != 1 || assistant[0] != "flow-reply" {
		t.Fatalf("assistant = %v", assistant)
	}
	if len(snap.Messages) != 2 || snap.Messages[1].Text != "flow-reply" {
		t.Fatalf("messages = %+v", snap.Messages)
	}
}

func TestAgentTurnFlowRunnerSyncTool(t *testing.T) {
	call := chat.ToolCall{ID: "call_flow", Name: "echo", Arguments: `{}`}
	deps := chatest.NewDeps("i-flow-tool", "s-flow-tool", "", nil,
		chatest.ToolStep(call), chatest.Text("flow-final", "stop"))
	deps.Tools.OnCall(call.ID, chat.ToolOutcome{Result: chat.ToolResult{Content: "42"}})
	var assistant []string
	turn := newTestAgentTurn(t, agentTurnConfig{
		InstanceID: deps.InstanceID,
		SessionID:  deps.SessionID,
		Step:       deps.LLM,
		Tools:      deps.Tools,
		OnAssistant: func(m agent.Message) error {
			assistant = append(assistant, m.Text)
			return nil
		},
	})
	snap, err := turn.Run(context.Background(), "flow tool")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(snap.Turns) != 1 || snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn = %+v", snap.Turns)
	}
	if len(assistant) != 2 || assistant[0] != "" || assistant[1] != "flow-final" {
		t.Fatalf("assistant = %v", assistant)
	}
	if idx := lateTextIndexIn(snap.Messages, "42"); idx < 0 || snap.Messages[idx].Role != agent.RoleTool || snap.Messages[idx].ToolCallID != call.ID {
		t.Fatalf("tool message = %+v", snap.Messages)
	}
}

func TestAgentTurnTextWithHistoryAndDeltas(t *testing.T) {
	deps := chatest.NewDeps("i", "s", "", nil, chatest.Text("hello", "stop"))
	history := []agent.Message{
		{Role: agent.RoleUser, Text: "old question"},
		{Role: agent.RoleAssistant, Text: "old reply"},
	}
	var (
		mu        sync.Mutex
		assistant []string
		deltas    []string
	)
	turn := newTestAgentTurn(t, agentTurnConfig{
		InstanceID: deps.InstanceID,
		SessionID:  deps.SessionID,
		History:    history,
		Step:       deps.LLM,
		Specs:      deps.Catalog.Specs,
		Tools:      deps.Tools,
		OnAssistant: func(m agent.Message) error {
			mu.Lock()
			assistant = append(assistant, m.Text)
			mu.Unlock()
			return nil
		},
		OnDelta: func(d agent.MessageDelta) {
			if d.Text != "" {
				mu.Lock()
				deltas = append(deltas, d.Text)
				mu.Unlock()
			}
		},
	})

	snap, err := turn.Run(context.Background(), "new question")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(snap.Turns) != 1 || snap.Turns[0].Status != agent.TurnComplete {
		t.Fatalf("turn = %+v", snap.Turns)
	}
	// 历史（4 条：2 历史 + 输入 + 回复）参与上下文；请求含历史。
	if len(snap.Messages) != 4 || snap.Messages[0].Text != "old question" || snap.Messages[1].Text != "old reply" {
		t.Fatalf("snapshot messages = %+v", snap.Messages)
	}
	reqs := deps.LLM.Requests()
	if len(reqs) != 1 || len(reqs[0].Messages) != 3 {
		t.Fatalf("llm request messages = %+v", reqs)
	}
	if reqs[0].Messages[0].Content != "old question" || reqs[0].Messages[2].Content != "new question" {
		t.Fatalf("llm context = %+v", reqs[0].Messages)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(assistant) != 1 || assistant[0] != "hello" {
		t.Fatalf("assistant mirror = %v", assistant)
	}
	if len(deltas) != 1 || deltas[0] != "hello" {
		t.Fatalf("deltas = %v", deltas)
	}
}

func TestAgentTurnToolLoopAndAsyncResult(t *testing.T) {
	t.Run("sync tool", func(t *testing.T) {
		call := chat.ToolCall{ID: "call_1", Name: "f", Arguments: `{"x":1}`}
		deps := chatest.NewDeps("i", "s", "", nil,
			chatest.ToolStep(call), chatest.Text("final", "stop"))
		deps.Tools.OnCall(call.ID, chat.ToolOutcome{Result: chat.ToolResult{CallID: call.ID, Content: "42"}})
		var assistant []string
		turn := newTestAgentTurn(t, agentTurnConfig{
			InstanceID: deps.InstanceID, SessionID: deps.SessionID,
			Step: deps.LLM, Tools: deps.Tools,
			OnAssistant: func(m agent.Message) error {
				assistant = append(assistant, m.Text)
				return nil
			},
		})
		snap, err := turn.Run(context.Background(), "go")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := snap.Turns[0].Status; got != agent.TurnComplete {
			t.Fatalf("status = %s", got)
		}
		if len(deps.Tools.Calls()) != 1 {
			t.Fatalf("tool calls = %d", len(deps.Tools.Calls()))
		}
		if len(assistant) != 2 || assistant[0] != "" || assistant[1] != "final" {
			t.Fatalf("assistant mirror = %v", assistant)
		}
		if idx := lateTextIndexIn(snap.Messages, "42"); idx < 0 || snap.Messages[idx].Role != agent.RoleTool || snap.Messages[idx].ToolCallID != call.ID {
			t.Fatalf("tool message = %+v", snap.Messages)
		}
	})

	t.Run("async pending", func(t *testing.T) {
		call := chat.ToolCall{ID: "call_p", Name: "slow", Arguments: `{}`}
		deps := chatest.NewDeps("i", "s", "", nil,
			chatest.ToolStep(call), chatest.Text("done", "stop"))
		deps.Tools.OnCall(call.ID, chat.ToolOutcome{Pending: true})
		waiting := make(chan struct{})
		var once sync.Once
		turn := newTestAgentTurn(t, agentTurnConfig{
			InstanceID: deps.InstanceID, SessionID: deps.SessionID,
			Step: deps.LLM, Tools: deps.Tools,
			OnEvent: func(ev agent.Event) {
				if ev.Type == agent.EventToolWaiting {
					once.Do(func() { close(waiting) })
				}
			},
		})
		done := make(chan struct {
			snap agent.Snapshot
			err  error
		}, 1)
		go func() {
			snap, err := turn.Run(context.Background(), "go")
			done <- struct {
				snap agent.Snapshot
				err  error
			}{snap, err}
		}()
		select {
		case <-waiting:
		case <-time.After(2 * time.Second):
			t.Fatal("turn never reached waiting")
		}
		if _, err := turn.SubmitToolResult(call.ID, "late result", false); err != nil {
			t.Fatalf("submit: %v", err)
		}
		res := <-done
		if res.err != nil {
			t.Fatalf("Run: %v", res.err)
		}
		if got := res.snap.Turns[0].Status; got != agent.TurnComplete {
			t.Fatalf("status = %s", got)
		}
		if idx := lateTextIndexIn(res.snap.Messages, "late result"); idx < 0 || res.snap.Messages[idx].ToolCallID != call.ID {
			t.Fatalf("async tool message = %+v", res.snap.Messages)
		}
	})
}

func TestAgentTurnFlowRunnerAsyncTool(t *testing.T) {
	call := chat.ToolCall{ID: "call_flow_async", Name: "slow", Arguments: `{}`}
	deps := chatest.NewDeps("i-flow-async", "s-flow-async", "", nil,
		chatest.ToolStep(call), chatest.Text("flow-done", "stop"))
	deps.Tools.OnCall(call.ID, chat.ToolOutcome{Pending: true})
	waiting := make(chan struct{})
	var once sync.Once
	turn := newTestAgentTurn(t, agentTurnConfig{
		InstanceID: deps.InstanceID, SessionID: deps.SessionID,
		Step: deps.LLM, Tools: deps.Tools,
		OnEvent: func(ev agent.Event) {
			if ev.Type == agent.EventToolWaiting {
				once.Do(func() { close(waiting) })
			}
		},
	})
	done := make(chan struct {
		snap agent.Snapshot
		err  error
	}, 1)
	go func() {
		snap, err := turn.Run(context.Background(), "go")
		done <- struct {
			snap agent.Snapshot
			err  error
		}{snap, err}
	}()
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("flow turn never reached waiting")
	}
	if _, err := turn.SubmitToolResult(call.ID, "flow-late", false); err != nil {
		t.Fatalf("submit: %v", err)
	}
	res := <-done
	if res.err != nil {
		t.Fatalf("Run: %v", res.err)
	}
	if got := res.snap.Turns[0].Status; got != agent.TurnComplete {
		t.Fatalf("status = %s", got)
	}
	if idx := lateTextIndexIn(res.snap.Messages, "flow-late"); idx < 0 || res.snap.Messages[idx].ToolCallID != call.ID {
		t.Fatalf("async tool message = %+v", res.snap.Messages)
	}
}

func TestAgentTurnIncompleteAndAssistantPersistError(t *testing.T) {
	t.Run("incomplete", func(t *testing.T) {
		deps := chatest.NewDeps("i", "s", "", nil, chatest.Text("part", "length"))
		turn := newTestAgentTurn(t, agentTurnConfig{
			InstanceID: deps.InstanceID, SessionID: deps.SessionID,
			Step: deps.LLM, Tools: deps.Tools,
		})
		snap, err := turn.Run(context.Background(), "long")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := snap.Turns[0].Status; got != agent.TurnIncomplete {
			t.Fatalf("status = %s, want incomplete", got)
		}
		if lateTextIndexIn(snap.Messages, "part") < 0 {
			t.Fatalf("partial lost: %+v", snap.Messages)
		}
	})

	t.Run("assistant persist error stops turn", func(t *testing.T) {
		deps := chatest.NewDeps("i", "s", "", nil, chatest.Text("hello", "stop"))
		boom := errors.New("db down")
		turn := newTestAgentTurn(t, agentTurnConfig{
			InstanceID: deps.InstanceID, SessionID: deps.SessionID,
			Step: deps.LLM, Tools: deps.Tools,
			OnAssistant: func(agent.Message) error { return boom },
		})
		_, err := turn.Run(context.Background(), "go")
		if !errors.Is(err, boom) {
			t.Fatalf("Run err = %v", err)
		}
	})
}

// lateTextIndexIn 在快照消息里按正文找最后一条（工具/assistant 混排时取最后一次出现）。
func lateTextIndexIn(msgs []agent.Message, text string) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Text == text || strings.Contains(msgs[i].Text, text) {
			return i
		}
	}
	return -1
}

// reasoningLLM 是单 step 假客户端：先思维链、再正文、正常收口（Adapter 之外的最小素材）。
type reasoningLLM struct {
	got *chat.StepRequest
}

func (l *reasoningLLM) Step(_ context.Context, req chat.StepRequest, _ chat.StepOptions) (<-chan chat.StepEvent, error) {
	cp := req
	l.got = &cp
	ch := make(chan chat.StepEvent, 4)
	ch <- chat.StepEvent{Type: chat.StepEventReasoning, Text: "cot-1"}
	ch <- chat.StepEvent{Type: chat.StepEventDelta, Text: "answer"}
	ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "stop"}
	close(ch)
	return ch, nil
}

// 思维链随 assistant 消息回传/镜像（不进入正文），History 中的 Reasoning/Meta 原样进入 Step 请求。
func TestAgentTurnKeepsReasoningAndHistoryMeta(t *testing.T) {
	var mirrored []agent.Message
	llm := &reasoningLLM{}
	turn := newTestAgentTurn(t, agentTurnConfig{
		InstanceID: "i", SessionID: "s",
		History: []agent.Message{
			{Role: agent.RoleUser, Text: "q0"},
			{Role: agent.RoleAssistant, Text: "a0", Reasoning: "old-cot", Meta: map[string]any{"k": "v"}},
		},
		Step: llm,
		OnAssistant: func(m agent.Message) error {
			mirrored = append(mirrored, m)
			return nil
		},
	})
	snap, err := turn.Run(context.Background(), "q1")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(llm.got.Messages) != 3 {
		t.Fatalf("step request messages = %+v, want history(2)+input", llm.got.Messages)
	}
	if h := llm.got.Messages[1]; h.Reasoning != "old-cot" || h.Meta["k"] != "v" {
		t.Fatalf("history reasoning/meta lost: %+v", h)
	}
	if len(mirrored) != 1 || mirrored[0].Text != "answer" || mirrored[0].Reasoning != "cot-1" {
		t.Fatalf("mirrored assistant = %+v", mirrored)
	}
	last := snap.Messages[len(snap.Messages)-1]
	if last.Role != agent.RoleAssistant || last.Text != "answer" || last.Reasoning != "cot-1" {
		t.Fatalf("snapshot assistant = %+v", last)
	}
}
