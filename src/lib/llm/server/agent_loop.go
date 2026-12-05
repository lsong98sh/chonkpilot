// 一轮 turn 的唯一执行路径：把首输入交给 agentTurn（agent 消息 loop），终态/落库/UI 帧
// 由本包适配器收口。
package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/session"
	sessioninbox "github.com/lsong98sh/chonkpilot-agent/session/inbox"
)

func (tc *turnCtx) setRuntimeTurn(t *agentTurn) {
	tc.mu.Lock()
	tc.runtimeTurn = t
	tc.mu.Unlock()
}

// setAgentStepErr/getAgentStepErr 保留本 turn 最近一次 Step 的原始错误（终态分类用）。
func (tc *turnCtx) setAgentStepErr(err error) {
	tc.mu.Lock()
	tc.agentStepErr = err
	tc.mu.Unlock()
}

func (tc *turnCtx) getAgentStepErr() error {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.agentStepErr
}

func (tc *turnCtx) getRuntimeTurn() *agentTurn {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.runtimeTurn
}

// pushRuntimeToolResult 把异步工具/ask 回执投给当前执行器：
// 回执统一投给 Chat.SubmitToolResult（生产唯一执行路径）。
func (tc *turnCtx) pushRuntimeToolResult(callID, content string, isErr bool) {
	if at := tc.getRuntimeTurn(); at != nil {
		if _, err := at.SubmitToolResult(callID, content, isErr); err != nil {
			logf("[chonkpilot-server] agent runtime: SubmitToolResult(%s) failed: %v\n", callID, err)
		}
		return
	}
	// 首输入等待期到达的结果：没有 Chat 在等（调用尚未发生），只保留落库事实。
	logf("[chonkpilot-server] agent runtime: tool result %s before turn start (persisted only)\n", callID)
}

// ── 主循环 ───────────────────────────────────────────────────────────

// runAgentLoop 用 agentTurn 执行一轮（tc.loop 的唯一路径）。
func (tc *turnCtx) runAgentLoop() {
	// 先等首输入/踢轮，再组装上下文：kick 的交接消息已在库内（History 含之，需摘出末条），
	// 普通输入此刻尚未落库（Send 前注入）。
	first, kicked, pendingInserts, pendingAsync, ok := tc.agentWaitFirstInput()
	if !ok {
		tc.finishTurn(chat.TurnResult{Finish: "canceled"}, nil, "")
		return
	}
	// 恢复/断链轮：先补齐「assistant.tool_calls 缺 tool 行」的合成回执（统一
	// 入口），否则注入 History 后 LLM 请求会出现悬空 tool_call。
	tc.synthesizeDanglingToolResults()
	asm, err := tc.buildAssembly()
	if err != nil {
		tc.finishTurn(chat.TurnResult{Finish: "error"}, err, "")
		return
	}
	history := agentHistoryFromAssembly(asm)
	// recovery = 无新用户输入、以库内上下文起轮：subchat 首轮（kick）与恢复轮
	// （首输入是已落库的工具回执）。
	recovery := kicked || first.Role == "tool"

	cont := tc.autoContinueParams()

	step := tc.turnLLMClient()
	specs, _ := newChatToolCatalog(tc.server, func(string) []ToolDef { return tc.llmTools() }).Tools(tc.ctx, tc.req.InstanceID)
	tools := &agentRuntimeChatInvoker{tc: tc}

	// 单轮工具循环上限：provider 配置（tc.maxToolIterations）优先，缺省回落宿主默认。
	// 这是该参数的唯一消费点；flowrun.Config.MaxSteps 是执行器的同口径兜底。
	maxSteps := effectiveMaxSteps(tc.maxToolIterations)

	turn, err := newAgentTurn(agentTurnConfig{
		FlowInsertMode:     tc.server.opts.FlowInsertMode,
		InstanceID:         tc.req.InstanceID,
		SessionID:          tc.req.Session,
		History:            history,
		Step:               step,
		Specs:              specs,
		Tools:              tools,
		MaxSteps:           maxSteps,
		Provider:           tc.llmSpec.Name,
		Model:              tc.effectiveModel(),
		ToolMeta:           toolMetaFromSpecs(specs),
		StepPolicies:       tc.stepPolicies(specs),
		RetryCount:         &tc.retryCount,
		RetryBudget:        tc.retryBudget,
		PendingPlaceholder: pendingToolPlaceholder,
		AutoContinue:       cont.Enabled,
		AutoContinueDelay:  cont.EngineDelay(),
		AutoContinueMax:    cont.Max,
		AutoContinueText:   cont.Text,
		OnAssistant: func(m agent.Message) error {
			return tc.persistMessage(chatMsgFromAgent(m))
		},
		OnDelta: func(d agent.MessageDelta) {
			// 正文增量 → llm-receive{type:text}；reasoning 已由 turnStepLLM 直接上屏，
			// 此处不重复推送。
			if d.Text != "" {
				tc.server.notify(tc, NotifyTypeText, map[string]any{"text": d.Text})
			}
		},
		OnEvent: func(ev agent.Event) {
			tc.handleAgentRuntimeEvent(ev)
		},
		OnStepError: func(err error) {
			tc.setAgentStepErr(err)
		},
	})
	if err != nil {
		tc.finishTurn(chat.TurnResult{Finish: "error"}, err, "")
		return
	}
	defer turn.Close()
	tc.setRuntimeTurn(turn)
	defer tc.setRuntimeTurn(nil)

	// 等首输入期间缓存的意向/回执在轮已建立后按到达顺序补投。
	for _, item := range pendingInserts {
		tc.agentRouteInsert(turn, item)
	}
	for _, m := range pendingAsync {
		tc.handleAsyncDone(m)
	}

	if !recovery {
		if first.Role != "user" || strings.TrimSpace(first.Content) == "" {
			tc.finishTurn(chat.TurnResult{Finish: "error"},
				errors.New("agent runtime: first input must be non-empty user text"), "")
			return
		}
		if err := tc.persistMessage(first); err != nil {
			tc.server.llmError(tc, "DB_ERROR", err.Error())
			return
		}
	}

	stop := make(chan struct{})
	defer close(stop)
	go tc.agentPump(stop, turn)

	var snap agent.Snapshot
	var runErr error
	if recovery {
		snap, runErr = turn.Kick(tc.ctx)
	} else {
		snap, runErr = turn.Run(tc.ctx, first.Content)
	}

	status := agent.TurnStatus("")
	if n := len(snap.Turns); n > 0 {
		status = snap.Turns[n-1].Status
	}
	tc.finishAgentTurn(status, runErr, finalAssistantText(snap.Messages, len(history)))
}

// agentWaitFirstInput 等待本轮首条输入或 kick；等待期间到达的插话/异步回执先缓存，
// 待轮建立后补投（轮建立前 Chat 尚未就绪）。
func (tc *turnCtx) agentWaitFirstInput() (ChatMsg, bool, []facade.InboxItem, []asyncDoneMsg, bool) {
	var inserts []facade.InboxItem
	var asyncs []asyncDoneMsg
	for {
		select {
		case <-tc.Done():
			return ChatMsg{}, false, nil, nil, false
		default:
		}
		m, ok, notify := tc.in.TakeOrNotify()
		if ok {
			return m, false, inserts, asyncs, true
		}
		select {
		case <-tc.Done():
			return ChatMsg{}, false, nil, nil, false
		case <-notify:
		case <-tc.kick:
			return ChatMsg{}, true, inserts, asyncs, true
		case item := <-tc.inboxCh:
			inserts = append(inserts, item)
		case m := <-tc.asyncDone:
			// 先落终态事实（工具行 completed）与通知，再缓存给轮建立后的 Chat。
			tc.handleAsyncDone(m)
			asyncs = append(asyncs, m)
		}
	}
}

// agentPump 是轮内输入泵：tc.in（llm-send）→ 插话/工具回执；inboxCh → 插话。
func (tc *turnCtx) agentPump(stop <-chan struct{}, turn *agentTurn) {
	for {
		select {
		case <-stop:
			return
		case <-tc.Done():
			return
		default:
		}
		m, ok, notify := tc.in.TakeOrNotify()
		if ok {
			tc.agentRouteInput(turn, m)
			continue
		}
		select {
		case <-stop:
			return
		case <-tc.Done():
			return
		case <-notify:
		case item := <-tc.inboxCh:
			tc.agentRouteInsert(turn, item)
		case m := <-tc.asyncDone:
			tc.handleAsyncDone(m)
		}
	}
}

// agentRouteInput 消费 tc.in 的一条轮内输入。
func (tc *turnCtx) agentRouteInput(turn *agentTurn, m ChatMsg) {
	if m.Role == "tool" {
		tc.clearInflight(m.ToolCallID)
		tc.pushRuntimeToolResult(m.ToolCallID, m.Content, false)
		tc.server.flushInsertIntents(tc)
		return
	}
	if m.Role == "user" && (m.Kind == "" || m.Kind == "text") && strings.TrimSpace(m.Content) != "" {
		if _, err := turn.Insert(m.ID, m.Content); err != nil {
			logf("[chonkpilot-server] agent runtime: insert failed: %v\n", err)
		}
		return
	}
	logf("[chonkpilot-server] agent runtime: ignore mid-turn input role=%s kind=%s\n", m.Role, m.Kind)
}

// agentRouteInsert 消费一条 inbox 意向（可插入 → Chat 插话；否则保持 pending 由轮末兜底）。
func (tc *turnCtx) agentRouteInsert(turn *agentTurn, item facade.InboxItem) {
	if strings.TrimSpace(item.Content) == "" {
		_ = tc.server.inboxUpdate(tc.req.InstanceID, item.ID, sessioninbox.StatusDiscarded, "", "")
		tc.server.inboxSetStatus(item.ID, sessioninbox.StatusDiscarded)
		return
	}
	if cur, ok := tc.server.inboxLookup(item.ID); ok {
		if !sessioninbox.Consumable(cur.Status) || cur.Type != string(sessioninbox.Insert) {
			tc.server.inboxUnqueue(item.ID)
			return
		}
	}
	r, err := turn.Insert(item.ID, item.Content)
	if err != nil || !r.Accepted {
		logf("[chonkpilot-server] agent runtime: inbox insert rejected: id=%s err=%v code=%s\n", item.ID, err, r.Code)
		return
	}
	// 交接即受理：插话帧拿到即 consumed（DB/内存幂等；EventMessage 路径会再置一次）。
	if err := tc.server.inboxUpdate(tc.req.InstanceID, item.ID, sessioninbox.StatusConsumed, "", ""); err == nil {
		tc.server.inboxSetStatus(item.ID, sessioninbox.StatusConsumed)
	}
}

// handleAgentRuntimeEvent 把 Chat 事件映射到既有 UI/落库旁路（增量走 OnDelta，不在此）。
func (tc *turnCtx) handleAgentRuntimeEvent(ev agent.Event) {
	switch ev.Type {
	case agent.EventMessage:
		m, ok := ev.Data.(agent.Message)
		if !ok || m.Role != agent.RoleUser {
			return
		}
		// 自动续写注入的 user 消息（Kind=continue）：落库保留，组装/压缩据 Kind 识别。
		if m.Kind == "continue" {
			msg := chatMsgFromAgent(m)
			msg.Kind = "continue"
			if err := tc.persistMessage(msg); err != nil {
				logf("[chonkpilot-server] agent runtime: persist continue failed: %v\n", err)
			}
			return
		}
		if m.ID == "" {
			return
		}
		// 只镜像经 inbox 进入的插话（首条 llm-send 输入已由 runAgentLoop 落库，
		// 且通常无 ID）；未知 ID（非本服务器 inbox）不重复落库。
		if _, ok := tc.server.inboxLookup(m.ID); !ok {
			return
		}
		if err := tc.persistMessage(chatMsgFromAgent(m)); err != nil {
			logf("[chonkpilot-server] agent runtime: persist insert %s failed: %v\n", m.ID, err)
		}
		if err := tc.server.inboxUpdate(tc.req.InstanceID, m.ID, sessioninbox.StatusConsumed, "", ""); err == nil {
			tc.server.inboxSetStatus(m.ID, sessioninbox.StatusConsumed)
		}
	case agent.EventStepCompleted:
		// B6：step 完成 → 宿主计费（内核不算钱）。Usage 只在完成步携带。
		if st, ok := ev.Data.(agent.StepState); ok && st.Status == agent.StepComplete {
			tc.reportStepCost(st)
		}
	case agent.EventRetryScheduled, agent.EventRetryStarted:
		rc, ok := ev.Data.(agent.RetryState)
		if !ok {
			return
		}
		tc.retryAttempt = rc.Attempt
		// 等待值优先取策略值（rc.Wait）：由 NextAt 反算会随事件派发调度抖动少 1~N ms
		// （Retry-After=2 应稳定为 2000，而不是 1999）。无策略值时退回向上取整的剩余时间。
		wait := int64(rc.Wait / time.Millisecond)
		if rc.Wait <= 0 {
			wait = int64((time.Until(rc.NextAt) + time.Millisecond - 1) / time.Millisecond)
		}
		if wait < 0 {
			wait = 0
		}
		tc.server.publish("llm-retry", map[string]any{
			"instance_id":   tc.req.InstanceID,
			"session":       tc.req.Session,
			"turn":          tc.req.Turn,
			"retryable":     true,
			"retry_attempt": rc.Attempt,
			"retry_count":   tc.retryCount,
			"retry_wait_ms": wait,
		})
	}
}

// finishAgentTurn 把 Chat 终态映射到生产终态判定（DecideTerminal/finishTurn）。
func (tc *turnCtx) finishAgentTurn(status agent.TurnStatus, runErr error, text string) {
	switch status {
	case agent.TurnComplete:
		tc.finishTurn(chat.TurnResult{Finish: "stop"}, nil, text)
	case agent.TurnIncomplete:
		tc.finishTurn(chat.TurnResult{Finish: "length"}, nil, text)
	case agent.TurnError:
		err := runErr
		if err == nil {
			err = tc.getAgentStepErr()
		}
		if err == nil {
			err = errors.New("turn error")
		}
		if strings.Contains(err.Error(), "max steps") {
			err = chat.ErrMaxSteps
		}
		tc.finishTurn(chat.TurnResult{Finish: "error"}, err, text)
	case agent.TurnInterrupted:
		if tc.ctx.Err() != nil {
			return // 取消路径已/将由 onLLMCancel 收口
		}
		tc.server.finish(tc, "interrupted", "interrupted", "", "", text, nil)
	case agent.TurnSuperseded:
		tc.server.finish(tc, string(agent.TurnSuperseded), string(agent.TurnSuperseded), "", "", text, nil)
	default:
		tc.finishTurn(chat.TurnResult{Finish: "error"},
			fmt.Errorf("agent runtime: unexpected turn status %q", status), text)
	}
}

// agentRuntimeChatInvoker 是生产工具派发端口（复用 dispatchToolCall：策略/任务树/落库/
// 通知同源），以 chat.ToolInvoker 形态交给 agentTurn → agentexec → flowrun。
type agentRuntimeChatInvoker struct{ tc *turnCtx }

func (t *agentRuntimeChatInvoker) Dispatch(_ context.Context, call chat.ToolCall) (chat.ToolOutcome, error) {
	msg, pending, err := t.tc.dispatchToolCall(call)
	if pending {
		return chat.ToolOutcome{Pending: true}, nil
	}
	if err != nil {
		// 仅白名单拒绝等同步失败会走到这里（已落 failed 事实）：作为同步错误回执返回。
		// 策略拒绝（errToolDenied）额外标记 Denied，内核据此落 ToolDenied 终态。
		out := chat.ToolOutcome{Result: chat.ToolResult{CallID: call.ID, Content: msg.Content, IsError: true}}
		if errors.Is(err, errToolDenied) {
			out.Denied = true
		}
		return out, nil
	}
	return chat.ToolOutcome{Result: chat.ToolResult{CallID: call.ID, Content: msg.Content}}, nil
}

// Cancel/Detach 走执行池控制面（flowrun 通过 ToolFlowConfig 回调）。
func (t *agentRuntimeChatInvoker) Cancel(_ context.Context, instanceID, opID string) (bool, error) {
	if t.tc == nil || t.tc.server == nil || t.tc.server.execSink == nil || opID == "" {
		return false, nil
	}
	return t.tc.server.execSink.CancelExec(instanceID, opID)
}

func (*agentRuntimeChatInvoker) Detach(context.Context, string, string) (string, error) {
	return "", nil
}

// finalAssistantText 取本轮主帧终态文本：跳过 History 前缀（seeded 历史）与最后一条
// tool 消息之前的 assistant（插入帧回答发生在工具回执之前，不进终态文本）。
func finalAssistantText(msgs []agent.Message, historyLen int) string {
	start := historyLen
	if start < 0 {
		start = 0
	}
	for i := len(msgs) - 1; i >= start; i-- {
		if msgs[i].Role == agent.RoleTool {
			start = i + 1
			break
		}
	}
	var b strings.Builder
	for _, m := range msgs[start:] {
		if m.Role == agent.RoleAssistant && len(m.ToolCalls) == 0 {
			b.WriteString(m.Text)
		}
	}
	return b.String()
}

// agentHistoryFromAssembly 把宿主已组装上下文（系统提示 + 历史消息）注入 Chat。
// Reasoning/Meta 原样带过（assistant 思维链与工具元数据不丢）。
func agentHistoryFromAssembly(asm session.Result) []agent.Message {
	var out []agent.Message
	if strings.TrimSpace(asm.Context.SystemPrompt) != "" {
		out = append(out, agent.Message{Role: agent.RoleSystem, Text: asm.Context.SystemPrompt})
	}
	for _, m := range asm.Context.Messages {
		out = append(out, agent.Message{
			Role:       agent.Role(m.Role),
			Text:       m.Content,
			Kind:       m.Kind,
			ToolCallID: m.ToolCallID,
			ToolCalls:  agentToolCallsFromChat(m.ToolCalls),
			Reasoning:  m.Reasoning,
			Meta:       m.Meta,
		})
	}
	return out
}

// chatMsgFromAgent 把 Chat 已提交消息转成宿主 ChatMsg（落库镜像）。
func chatMsgFromAgent(m agent.Message) ChatMsg {
	return ChatMsg{
		ID:         m.ID,
		Role:       string(m.Role),
		Content:    m.Text,
		Kind:       m.Kind,
		ToolCallID: m.ToolCallID,
		ToolCalls:  chatToolCallsFromAgent(m.ToolCalls),
		Reasoning:  m.Reasoning,
		Meta:       m.Meta,
	}
}
