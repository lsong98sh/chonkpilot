// 执行适配器：把 chat 组件的端口（LLMClient / ToolInvoker）接到 agent 的
// 内部执行器（runpub.StepFunc / ToolExecutor）。
//
//   - Step：chat.LLMClient 的流式事件 → runpub.StepReply（文本/思维链/工具调用/
//     usage/finish/retry），同时把文本/思维链增量转给 StepRequest.OnDelta（瞬态通道，
//     不落库）；
//   - Tools：chat.ToolInvoker → runpub.ToolExecutor（Pending 立即返回；同步结果带
//     Content/IsError；Dispatch 的 Go error 原样上抛）。
//
// 生产接线见 agentturn.go（newAgentTurn）；本文件只提供可测试的适配器。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
	"github.com/lsong98sh/chonkpilot-agent/chat"
)

// ── 消息 / 工具调用转换（agent ⇄ chat） ──────────────────────────────

// chatMessagesFromAgent 把 agent 消息转成 chat 消息（含 Reasoning/Meta）。
func chatMessagesFromAgent(msgs []agent.Message) []chat.Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]chat.Message, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, chat.Message{
			ID:         m.ID,
			Role:       string(m.Role),
			Kind:       m.Kind,
			Content:    m.Text,
			ToolCallID: m.ToolCallID,
			ToolCalls:  chatToolCallsFromAgent(m.ToolCalls),
			Reasoning:  m.Reasoning,
			Meta:       m.Meta,
		})
	}
	return out
}

// chatToolCallsFromAgent 把 agent 工具调用（Arguments = json.RawMessage）转成 chat 形态
// （Arguments = JSON 文本）。
func chatToolCallsFromAgent(calls []agent.ToolCall) []chat.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]chat.ToolCall, 0, len(calls))
	for _, c := range calls {
		out = append(out, chat.ToolCall{ID: c.ID, Name: c.Name, Arguments: string(c.Arguments)})
	}
	return out
}

// agentToolCallsFromChat 把 chat 工具调用转成 agent 形态。
func agentToolCallsFromChat(calls []chat.ToolCall) []agent.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]agent.ToolCall, 0, len(calls))
	for _, c := range calls {
		out = append(out, agent.ToolCall{ID: c.ID, Name: c.Name, Arguments: json.RawMessage(c.Arguments)})
	}
	return out
}

// chatToolCallFromAgent 转换单个工具调用。
func chatToolCallFromAgent(c agent.ToolCall) chat.ToolCall {
	return chat.ToolCall{ID: c.ID, Name: c.Name, Arguments: string(c.Arguments)}
}

// chatToolSpecsForNames 按本轮的可用工具名过滤目录。names 为空 = 不过滤（全量下发）。
func chatToolSpecsForNames(all []chat.ToolSpec, names []string) []chat.ToolSpec {
	if len(names) == 0 {
		return append([]chat.ToolSpec(nil), all...)
	}
	want := make(map[string]struct{}, len(names))
	for _, n := range names {
		want[n] = struct{}{}
	}
	out := make([]chat.ToolSpec, 0, len(names))
	for _, spec := range all {
		if _, ok := want[spec.Name]; ok {
			out = append(out, spec)
		}
	}
	return out
}

// chatStepRequestFromAgent 把内部 runner 的 StepRequest 转成 chat.StepRequest。
func chatStepRequestFromAgent(req runpub.StepRequest, specs []chat.ToolSpec, instanceID, sessionID string) chat.StepRequest {
	return chat.StepRequest{
		InstanceID: instanceID,
		SessionID:  sessionID,
		TurnID:     req.TurnID,
		Model:      req.Model,
		Messages:   chatMessagesFromAgent(req.Messages),
		Tools:      chatToolSpecsForNames(specs, req.Tools),
	}
}

// ── Step：chat.LLMClient → runpub.StepFunc ──────────────────────────

// newAgentStepFuncWithRetry 构造内部 runner 的 StepFunc，并透传报文级重试配置
// （RetryCount nil = 宿主默认；RetryBudget 0 = 默认，<0 = 关闭预算）。
func newAgentStepFuncWithRetry(inner chat.LLMClient, specs []chat.ToolSpec, instanceID, sessionID string, retryCount *int, retryBudget time.Duration) runpub.StepFunc {
	return func(ctx context.Context, req runpub.StepRequest) (runpub.StepReply, error) {
		if inner == nil {
			return runpub.StepReply{}, errors.New("agentexec: nil LLMClient")
		}
		maxAttempts := 0
		if retryCount != nil {
			maxAttempts = *retryCount
		}
		var (
			mu      sync.Mutex
			retry   *agent.RetryState
			onRetry = func(attempt int, wait time.Duration) {
				st := agent.RetryState{
					Attempt: attempt,
					Max:     maxAttempts,
					Phase:   agent.RetryScheduled,
					Wait:    wait,
					NextAt:  time.Now().Add(wait),
				}
				mu.Lock()
				retry = &st
				mu.Unlock()
				// 即时上报：UI 的 n/N 与倒计时按每次尝试逐条刷新；
				// StepReply.Retry 仍带最后一次，供收口/去重。
				if req.OnRetry != nil {
					req.OnRetry(st)
				}
			}
		)
		ch, err := inner.Step(ctx, chatStepRequestFromAgent(req, specs, instanceID, sessionID), chat.StepOptions{
			MaxRetries:  retryCount,
			RetryBudget: retryBudget,
			OnRetry:     onRetry,
		})
		if err != nil {
			return runpub.StepReply{}, err
		}
		reply, err := drainChatStep(ch, req.OnDelta)
		if err != nil {
			return reply, err
		}
		mu.Lock()
		reply.Retry = retry
		mu.Unlock()
		return reply, nil
	}
}

// drainChatStep 聚合一次 step 的流式事件。
//
//   - delta/reasoning 立即转给 onDelta（瞬态），同时累积进 reply；
//   - tool_call 逐条收集；done.ToolCalls 非空时以聚合列表为准（避免重复）；
//   - done.Err 上抛；finish 映射到 runpub 的 stop/length/error；
//   - 流在 done 之前关闭 → 明确报错（不伪造正常结束）。
func drainChatStep(ch <-chan chat.StepEvent, onDelta func(runpub.StepDelta)) (runpub.StepReply, error) {
	var (
		text, reasoning strings.Builder
		collected       []chat.ToolCall
		done            *chat.StepEvent
	)
	for ev := range ch {
		switch ev.Type {
		case chat.StepEventDelta:
			if ev.Text == "" {
				continue
			}
			text.WriteString(ev.Text)
			if onDelta != nil {
				onDelta(runpub.StepDelta{Text: ev.Text})
			}
		case chat.StepEventReasoning:
			if ev.Text == "" {
				continue
			}
			reasoning.WriteString(ev.Text)
			if onDelta != nil {
				onDelta(runpub.StepDelta{Reasoning: ev.Text})
			}
		case chat.StepEventToolCall:
			if ev.ToolCall != nil {
				collected = append(collected, *ev.ToolCall)
			}
		case chat.StepEventDone:
			cp := ev
			done = &cp
		}
	}
	if done == nil {
		return runpub.StepReply{Text: text.String(), Reasoning: reasoning.String()},
			errors.New("agentexec: chat step stream closed before done")
	}
	if done.Err != nil {
		return runpub.StepReply{Text: text.String(), Reasoning: reasoning.String()}, done.Err
	}
	calls := done.ToolCalls
	if len(calls) == 0 {
		calls = collected
	}
	reply := runpub.StepReply{
		Text:      text.String(),
		Reasoning: reasoning.String(),
		ToolCalls: agentToolCallsFromChat(calls),
		Usage: agent.Usage{
			InputTokens:  done.Usage.PromptTokens,
			OutputTokens: done.Usage.CompletionTokens,
			TotalTokens:  done.Usage.TotalTokens,
		},
	}
	switch done.Finish {
	case "length":
		reply.Finish = runpub.FinishLength
	case "error":
		reply.Finish = runpub.FinishError
	case "interrupted":
		return reply, errors.New("agentexec: chat step interrupted")
	default: // stop / tool_calls / ""
		reply.Finish = runpub.FinishStop
	}
	return reply, nil
}

// ── Tools：chat.ToolInvoker → runpub.ToolExecutor ───────────────────

// agentToolExecutor 把 chat.ToolInvoker 接到内部 runner。
type agentToolExecutor struct {
	inner chat.ToolInvoker
}

// newAgentToolExecutor 构造工具适配器；inner 为 nil 时 Dispatch 返回明确错误。
func newAgentToolExecutor(inner chat.ToolInvoker) runpub.ToolExecutor {
	return agentToolExecutor{inner: inner}
}

func (e agentToolExecutor) Dispatch(ctx context.Context, call agent.ToolCall) (runpub.ToolOutcome, error) {
	if e.inner == nil {
		return runpub.ToolOutcome{}, fmt.Errorf("agentexec: nil ToolInvoker")
	}
	out, err := e.inner.Dispatch(ctx, chatToolCallFromAgent(call))
	if err != nil {
		return runpub.ToolOutcome{}, err
	}
	if out.Pending {
		// 异步：结果由宿主稍后投递（Chat.SubmitToolResult）。
		return runpub.ToolOutcome{Pending: true}, nil
	}
	return runpub.ToolOutcome{Content: out.Result.Content, IsError: out.Result.IsError, Meta: out.Result.Meta}, nil
}
