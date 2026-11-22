// chat 引擎执行一整轮 turn（MOD-1 A4-P4b：引擎为唯一执行路径，无回滚开关）。
//
// 执行体 = `runEngineLoop`（`loop` 的唯一实现）：首个输入等待 → LLM step → 工具循环（含 ask /
// 同步 / 异步 / 任务树 / 落库）→ 中途插话 → 异步回执续轮 → 自动续写 → 终态。
// 恢复轮（`recoverTurnCtx`）走同一路径：上下文种子 = `tc.msgs()`（本轮全部已落库消息，
// 含 system/user/assistant/tool）→ 引擎只从历史继续下一次 LLM 调用，**不重复派发已完成工具**；
// 「assistant tool_calls 缺 tool 行」的断链在 `RunTurn` 前显式合成 `role=tool` +
// `tool_call_status=interrupted` 并落库（`engineSynthesizeDanglingToolResults`）。
//
// 边界（零消息面变更）：
//   - 终态仍由 `server.finish` 唯一收口（引擎 `turn_complete` 有意不发，避免二次终态）；
//   - 工具派发复用生产 `dispatchToolCall`（策略 / 任务树 / running+result 同行 / 问询 / 异步全部同源）；
//   - 消息落库复用 `tc.persistMessage`；工具结果已由派发 / 回执路径落库 → 引擎的
//     `Store.SaveMessage(role=tool)` 不重复写；
//   - 中途输入的**唯一消费者** = 引擎（`enginePump` 把 in / inboxCh / asyncDone 转为 engineInbox）。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/chonkpilot/chonkpilot-data/persist"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/session"
	sessioninbox "github.com/lsong98sh/chonkpilot-agent/session/inbox"
	sessionrunner "github.com/lsong98sh/chonkpilot-agent/session/runner"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// engineTurnCalls 记录 `runEngineLoop` 的调用次数（测试钩子：断言子会话 / 群聊零调用）。
var engineTurnCalls atomic.Int64

// enginePendingPlaceholder 是「等待异步回执期间」该 tool_call 在上下文里的占位 tool 消息
// （与数据层 `LoadMessages` 对 running 行的投影文案逐字一致；见 data/internal/kernel/viewdata.go）。
const enginePendingPlaceholder = "（工具执行中，结果稍后返回）"

// engineToolResultItem 构造一条异步工具回执输入（ask 回答 / 异步工具结果同形）。
func engineToolResultItem(callID, content string, isErr bool) chat.InboxItem {
	return chat.InboxItem{
		Type:   chat.InboxTypeToolResult,
		Result: &chat.ToolResult{CallID: callID, Content: content, IsError: isErr},
	}
}

// runEngineLoop 用 chat 引擎执行一整轮（`loop` 的唯一实现）。
//
// 首个输入等待与落库复用生产语义：`llm-send` 投递的 user 消息在起引擎前落库（`msgs()` 才能
// 带回）；`next_turn` 消费路径（`Kick`）无新输入 —— 消息已由消费方落库。
//
// 恢复轮（A4-P4b-0）：上下文种子 = `tc.msgs()`（本轮全部已落库消息）→ 引擎只从历史继续下一次
// LLM 调用、不重复派发已完成工具；断链工具在落首个输入**之前**补齐（`engineSynthesizeDanglingToolResults`）。
func (tc *turnCtx) runEngineLoop() {
	engineTurnCalls.Add(1)

	first, ok := tc.engineFirstInput()
	if !ok {
		return
	}
	// 恢复轮：**先**补齐「assistant.tool_calls 缺 tool 行」的断链（A4-P4b-0），再落首个输入 ——
	// 顺序敏感：合成的 tool 行必须紧跟 assistant.tool_calls（否则协议变成 assistant → user → tool）。
	tc.engineSynthesizeDanglingToolResults()
	if first.Role == "user" {
		if err := tc.persistMessage(first); err != nil {
			tc.server.llmError(tc, "DB_ERROR", err.Error())
			tc.Close()
			return
		}
	}
	// 首个输入是工具结果（异常时序）：已由 FeedToolResultStatus 落库 → msgs() 从库带回，无需再处理。

	stop := make(chan struct{})
	defer close(stop)
	go tc.enginePump(stop)

	store := &engineTurnStore{tc: tc}
	// 终态文本口径 = 生产 `tc.answer`：只累计**主帧**且**无 tool_calls** 的 assistant 段
	// （插入帧的正文不进终态文本 —— 生产按帧各自的 answerBuilder 累积）。
	answer := &engineTurnAnswer{}
	lifecycle := chat.NewLifecycle(nil)
	lifecycle.Register(answer, 0, chat.FailOpen)
	// TURNRUN-1 批次 6：chat Engine 为进程级单例（Server.engine），每轮只传端口快照 ——
	// 轮内状态（TurnState / 帧栈 / held* / resumeNotes）全部局部化在引擎内部。
	res, err := tc.server.engine.RunTurnParamsWith(tc.ctx, chat.TurnParams{
		InstanceID: tc.req.InstanceID, SessionID: tc.req.Session, TurnID: tc.req.Turn,
	}, chat.Deps{
		Context:   engineTurnContext{tc: tc},
		Store:     store,
		Sink:      engineTurnSink{tc: tc},
		Tools:     engineTurnTools{tc: tc},
		Lifecycle: lifecycle,
		// 下发面与生产同源（hot / 白名单 / denyTools 的过滤都在 tc.llmTools 内）。
		Catalog: newChatToolCatalog(tc.server, func(string) []ToolDef { return tc.llmTools() }),
		// 思考链转发（reasoning 增量 → `llm-receive{type:reason}`）复用 P3a 的包装；报文级
		// 重试次数 / 预算经 RuntimeConfig 透传，**不传 RetryObserver**（由 Sink 发 `llm-retry`）。
		LLM: engineStepLLM{tc: tc, inner: newChatLLMClient(tc.server, tc.llmSpec, ChatOptions{
			Model:           tc.llmModel,
			Think:           tc.llmThink,
			Effort:          tc.llmEffort,
			Temperature:     tc.llmTemperature,
			MaxTokens:       tc.llmMaxOutputToken,
			ResponseTimeout: tc.responseTimeout,
			StreamTimeout:   tc.streamTimeout,
			Images:          ImageOptions{DataRoot: imageDataRoot(tc.req.DataDir, tc.req.WorkDir)},
			// D-65 auto 档位调度：同档次候选（空 = 普通指定名，行为不变）。
			AutoCandidates: tc.llmAutoCandidates,
			// D-65 图像感知：默认 LLM 不具备识图能力时的首选替换候选（首次调用若含图像即切换）；
			// 无合格候选 → 降级用默认（仅日志留痕）。
			ImageFallbacks:           tc.llmImageFallbacks,
			ImageFallbackUnavailable: tc.llmVisionUnavailable,
			// 每 step 真实用量（含缓存命中/推理）→ `llm-usage` 事件（前端上下文环 + 悬停明细）。
			UsageObserver: tc.observeStepUsage,
		})},
		Config: tc.engineRuntimeConfig(),
		Inbox:  tc.engineInbox,
	})
	tc.engineFinish(res, err, answer.text())
}

// engineInterruptedToolText 是「断链工具」合成的结果文案，与数据层 `kernel.toolPlaceholder`
// 的 `interrupted` 占位**逐字一致**（重启清理后 LLM 看到的同一句话）。
const engineInterruptedToolText = "（工具已中断，未获得结果；如需重试请使用「重试」）"

// engineSynthesizeDanglingToolResults 为恢复轮补齐「assistant 有 tool_calls、但该轮缺对应 tool 行」的
// 断链（A4-P4b-0）：启动清理 `cleanupStaleToolPairs` 已把遗留非终态 tool 行标 `interrupted`，正常情况下
// 不会出现断链；清理未覆盖的极端情况（消息残缺）下引擎会把断链直接发给 LLM（协议非法）→ 此处显式
// 合成一条 `role=tool`（`tool_call_status=interrupted`，文案同生产占位）并落库，并记录 Warn。
//
// 仅恢复轮生效（普通轮无既存工具历史，无需补齐）；幂等：已存在的 tool 行（无论终态）不覆盖。
func (tc *turnCtx) engineSynthesizeDanglingToolResults() {
	if !tc.isRecovery {
		return
	}
	msgs := tc.server.newSessionStore(tc.req.InstanceID, tc.scope()).LoadMessages(tc.req.Turn)
	have := make(map[string]bool, len(msgs))
	for _, m := range msgs {
		if m.Role == "tool" && m.ToolCallID != "" {
			have[m.ToolCallID] = true
		}
	}
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if c.ID == "" || have[c.ID] {
				continue
			}
			logf("[chonkpilot-server] WARN 恢复轮断链补齐：turn=%s tool_call_id=%s tool=%s 缺 tool 行 → 合成 interrupted 结果\n",
				tc.req.Turn, c.ID, c.Name)
			tc.persistToolResult(c.ID, engineInterruptedToolText, persist.ToolStatusInterrupted, nil)
			have[c.ID] = true
		}
	}
}

// autoContinueParams 返回本轮**实际生效**的自动续写参数（usr 配置 && 非子轮次）。
// 推导归 `session/runner.DeriveAutoContinue`（TURNRUN-1 批次 5）；此处只是快照适配。
func (tc *turnCtx) autoContinueParams() sessionrunner.AutoContinue {
	return sessionrunner.DeriveAutoContinue(tc.contCfg, tc.autoContinueOff)
}

// engineAutoContinue 是本轮**实际生效**的自动续写开关：
// usr 配置 && 非子轮次（子轮次强制关闭，见 `turnCtx.autoContinueOff`）。
func (tc *turnCtx) engineAutoContinue() bool { return tc.autoContinueParams().Enabled }

// engineRuntimeConfig 把生产运行参数原样折成引擎配置（缺省值与生产同源）。
func (tc *turnCtx) engineRuntimeConfig() chat.RuntimeConfig {
	maxSteps := tc.maxToolIterations
	if maxSteps <= 0 {
		maxSteps = defaultMaxToolIterations
	}
	retryCount := tc.retryCount
	// 自动续写参数（开关 / 宽限期 / 文案 / 次数上限）由 runner 推导：
	// 生产语义 `autoContinueDelaySec=0` = 立即续写；引擎的零值表示「未设」→ Delay 折成正的
	// 最小正时长（`llm-interrupted.auto_continue_delay_ms` 仍为 0，与生产同形）。
	cont := tc.autoContinueParams()
	return chat.RuntimeConfig{
		MaxSteps:           maxSteps,
		EventLogLevel:      chat.TurnEventLogNone, // 生产不写 turn_events
		RetryCount:         &retryCount,
		RetryBudget:        tc.retryBudget,
		PendingPlaceholder: enginePendingPlaceholder,
		AutoContinue:       cont.Enabled,
		AutoContinueDelay:  cont.EngineDelay(),
		AutoContinueText:   cont.Text,
		AutoContinueMax:    cont.Max,
	}
}

// engineFirstInput 等待本轮首个输入（复用 `loop` 的输入队列语义）：`llm-send` 投递的消息；
// 或 `Kick`（next_turn 消费：消息已落库、无新输入）。ok=false = 轮次已关（取消 / 关闭）。
//
// 首次等待期间到达的插话 / 异步回执先入 engineInbox（引擎在首个 step 之后统一消费）。
func (tc *turnCtx) engineFirstInput() (ChatMsg, bool) {
	for {
		// 已关闭的轮次不再起引擎（旧 select 语义：Done 可与输入同时就绪）。
		select {
		case <-tc.Done():
			return ChatMsg{}, false
		default:
		}
		// 先排空可观测队列（非阻塞）；队列空时同一把锁内登记等待通道，避免丢唤醒。
		m, ok, notify := tc.in.TakeOrNotify()
		if ok {
			return m, true
		}
		select {
		case <-tc.Done():
			return ChatMsg{}, false
		case <-notify:
		case <-tc.kick:
			return ChatMsg{}, true
		case item := <-tc.inboxCh:
			tc.engineRouteInsert(item)
		case m := <-tc.asyncDone:
			tc.handleAsyncDone(m)
		}
	}
}

// enginePump 把生产的输入通道转成引擎 Inbox 项（loop 不再直接消费它们）。
//
// 插话意向的投递由**相位事件**驱动（工具派发 / 回执清空 → `flushInsertIntents`），
// 本循环不再持有任何定时器。
//
// 不另起 pending 超时看门狗：引擎对未回填调用**一直等待**（回执到达或 ctx 取消）；
// 强制取消只由执行硬上限（gateway `_meta.timeout` / 界面 hard_timeout）负责。
func (tc *turnCtx) enginePump(stop <-chan struct{}) {
	for {
		// 关闭优先：停止后不再把积压消息转成引擎输入（与旧 select 语义一致）。
		select {
		case <-stop:
			return
		case <-tc.Done():
			return
		default:
		}
		// 先排空可观测队列（非阻塞）；队列空时同一把锁内登记等待通道。
		m, ok, notify := tc.in.TakeOrNotify()
		if ok {
			tc.engineRouteInput(m)
			continue
		}
		select {
		case <-stop:
			return
		case <-tc.Done():
			return
		case <-notify:
		case item := <-tc.inboxCh:
			tc.engineRouteInsert(item)
		case m := <-tc.asyncDone:
			tc.handleAsyncDone(m)
		}
	}
}

// engineRouteInput 把输入队列的一条消息转成引擎 Inbox 项（唯一消费者 = 引擎）。
//   - 工具结果（异步回执 / ask 回答）：已由 FeedToolResultStatus 落库 → 直接投递 tool_result
//     （同时摘除 inflight 登记，避免在飞登记残留）；
//   - 用户文本：按插话投递（引擎只有 insert 入口；CommitInbox 落库语义同 `tc.persistMessage`）；
//   - 其余（notify / continue）：引擎模式不消费，留痕（生产仅在轮次首个输入前出现）。
func (tc *turnCtx) engineRouteInput(msg ChatMsg) {
	if msg.Role == "tool" {
		tc.clearInflight(msg.ToolCallID)
		tc.engineInbox.Push(engineToolResultItem(msg.ToolCallID, msg.Content, false))
		// 结果回填可能让本帧仍处于「有其他在飞工具」的可插入相位 → 立即投递待插意向。
		tc.server.flushInsertIntents(tc)
		return
	}
	if msg.Role == "user" && (msg.Kind == "" || msg.Kind == "text") && strings.TrimSpace(msg.Content) != "" {
		tc.engineInbox.Push(chat.InboxItem{Type: chat.InboxTypeInsert, Content: msg.Content})
		return
	}
	logf("[chonkpilot-server] 引擎模式：忽略中途输入 role=%s kind=%s（turn=%s）\n",
		msg.Role, msg.Kind, tc.req.Turn)
}

// engineRouteInsert 消费一条 inbox 项（判据同 inbox 消费语义）：空内容 → discarded；
// 已撤回 / 已取消意向 → 不消费；**相位不可插入 → 保持 pending（不降级）**，由下一次
// 相位事件（工具派发 / 回执清空）重新批量投递（2026-11-01 插话意向语义）；否则投递给引擎建插入帧。
func (tc *turnCtx) engineRouteInsert(item facade.InboxItem) {
	if strings.TrimSpace(item.Content) == "" {
		_ = tc.server.inboxUpdate(tc.req.InstanceID, item.ID, sessioninbox.StatusDiscarded, "", "")
		tc.server.inboxSetStatus(item.ID, sessioninbox.StatusDiscarded)
		return
	}
	// 删除 / 取消意向优先：用户可能在入队后撤回（discard）或取消插话（revert）→ 不得再落 message。
	if cur, ok := tc.server.inboxLookup(item.ID); ok {
		if !sessioninbox.Consumable(cur.Status) || cur.Type != string(sessioninbox.Insert) {
			tc.server.inboxUnqueue(item.ID)
			return
		}
	}
	if !tc.insertable() {
		// 相位已退（工具已返回 / 进入流式）→ 退回 pending 意向，等下一次可插入窗口再批量投递；
		// 轮末仍未插入则由 consumeNextTurn 降级为 next_turn（不丢用户输入）。
		tc.server.inboxUnqueue(item.ID)
		return
	}
	tc.engineInbox.Push(chat.InboxItem{ID: item.ID, Type: chat.InboxTypeInsert, Content: item.Content})
}

// engineFinish 按引擎结果收口（**只能有一次终态**：`Server.finish` 的 `Lifecycle.BeginFinish` 保证）。
// 终态判定本身已下沉 `session/runner.DecideTerminal`（TURNRUN-1 批次 5），此处只做
// 「判定 → 发事件 / 关轮」的适配：错误分类（超步数 / 可重试）在此判定后填平给 runner。
func (tc *turnCtx) engineFinish(res chat.TurnResult, err error, text string) {
	d := sessionrunner.DecideTerminal(sessionrunner.TerminalInput{
		Failed:       err != nil,
		Canceled:     tc.ctx.Err() != nil,
		MaxSteps:     err != nil && errors.Is(err, chat.ErrMaxSteps),
		Retryable:    err != nil && retryableErr(err),
		Finish:       res.Finish,
		Text:         text,
		AutoContinue: tc.engineAutoContinue(),
	})
	switch d.Action {
	case sessionrunner.TerminalSilent:
		return // 取消 / 已由取消路径发终态
	case sessionrunner.TerminalError:
		msg := d.Message
		if msg == "" && err != nil {
			msg = tc.server.subsessionHint(tc, err.Error(), d.Retryable)
		}
		tc.server.llmErrorRetryable(tc, d.Code, msg, d.Retryable)
		return
	case sessionrunner.TerminalIncomplete:
		// 引擎在 AutoContinue 关闭时不发 `session_interrupted`（其设计为续写专用事件）；
		// 生产该分支会发中断提示（delay=0、不带 message）→ 由宿主补发同形载荷。
		if d.NotifyInterrupted {
			tc.publishInterrupted("LLM_INCOMPLETE", "", true, 0)
		}
		tc.server.complete(tc, string(d.Status), d.Finish, text)
		return
	}
	tc.server.complete(tc, string(d.Status), d.Finish, text)
}

// ─── 端口实现 ─────────────────────────────────────────────────────────

// engineStepLLM 在宿主 LLM step 外包一层「思考链转发」：引擎内核不对外发 reasoning 事件，而生产
// 把 `reasoning_content` 增量以 `llm-receive{type:reason}` 上屏——此处保持同形（正文增量仍走 Sink
// 的 `llm_delta`，两者按到达顺序发布）。
type engineStepLLM struct {
	inner chat.LLMClient
	tc    *turnCtx
}

func (l engineStepLLM) Step(ctx context.Context, req chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	// 四步压缩策略（2026-11-14）：**每次 LLM step** 都按「本次请求总输入」判定阈值；
	// 超阈值时同步简化 / 压缩并替换本次请求消息（不静默截断，失败返回错误 → 轮次错误终态）。
	if l.tc != nil {
		if err := l.tc.ensureStepContext(ctx, &req); err != nil {
			return nil, err
		}
	}
	// 最终请求消息列表的思维链回传规则（生产在组装内应用）：引擎自持 messages 时，
	// 追加进列表的 assistant 段仍带 reasoning → 在此按同一规则归一（幂等，不修改引擎状态）。
	req.Messages = session.ApplyReasoningRule(req.Messages)
	// 用量事件 send 阶段：把「即将发给 LLM 的请求」的本地估算先送到前端（环可即时显示），
	// step 结束时再用上游真实 usage 校准（见 UsageObserver → observeStepUsage）。
	if l.tc != nil {
		est := estimateStepInputTokens(req)
		step := l.tc.usageStep.Add(1)
		l.tc.usageEst.Store(int64(est))
		l.tc.publishUsage("send", step, est, nil)
	}
	ch, err := l.inner.Step(ctx, req, opts)
	if err != nil {
		// 超窗兜底（SESSION-1 阶段一）：同一份 payload 立刻压缩 → 重新组装 → 重试一次。
		if ch2, ok := l.afterOverflow(ctx, &req, opts, err); ok {
			ch, err = ch2, nil
		}
		if err != nil {
			return nil, err
		}
	}
	out := make(chan chat.StepEvent, 8)
	go func() {
		defer close(out)
		first := true
		for ev := range ch {
			// 流内错误同样可能是超窗（厂商多把 400 放在响应体）：仅首个事件（尚无输出）时兜底重试。
			if first {
				first = false
				if ev.Err != nil {
					if ch2, ok := l.afterOverflow(ctx, &req, opts, ev.Err); ok {
						for ev2 := range ch2 {
							if ev2.Type == chat.StepEventReasoning && ev2.Text != "" {
								l.tc.server.notify(l.tc, NotifyTypeReason, map[string]any{"text": ev2.Text})
							}
							select {
							case out <- ev2:
							case <-ctx.Done():
								return
							}
						}
						return
					}
				}
			}
			if ev.Type == chat.StepEventReasoning && ev.Text != "" {
				l.tc.server.notify(l.tc, NotifyTypeReason, map[string]any{"text": ev.Text})
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// ─── 用量事件（session-usage / 前端 type llm-usage）──────────────────────
//
// 每 step 两条：
//   - send：请求**发出前**，携带本地估算输入 token（环即时显示「估算」）；
//   - done：step 结束，携带上游真实 usage（prompt/completion/total/reasoning/cached），
//     前端据此校准环与悬停明细。
//
// 非终态、不落库；`parents` 随载荷下发，前端据此忽略子轮次（环只跟主会话）。
// 恢复轮（recoverTurnCtx）无 provider 名/max token 来源 → 事件仍发，但相关字段缺省。

// observeStepUsage 是 `ChatOptions.UsageObserver` 的实现（流 goroutine 内回调，必须非阻塞）。
func (tc *turnCtx) observeStepUsage(u UsageReport) {
	if tc == nil {
		return
	}
	tc.publishUsage("done", tc.usageStep.Load(), int(tc.usageEst.Load()), &u)
}

// publishUsage 发布一条 `llm-usage` 事件（bus 不可用 = 静默跳过，不影响回合）。
func (tc *turnCtx) publishUsage(phase string, step int64, est int, u *UsageReport) {
	if tc == nil || tc.server == nil || tc.server.bus == nil {
		return
	}
	tc.server.publish("llm-usage", tc.usageEvent(phase, step, est, u))
}

// usageEvent 构造 `session-usage` 载荷（纯函数，便于单测；ts 为当前 UTC 时间）。
func (tc *turnCtx) usageEvent(phase string, step int64, est int, u *UsageReport) map[string]any {
	ev := map[string]any{
		"instance_id":       tc.req.InstanceID,
		"session":           tc.req.Session,
		"turn":              tc.req.Turn,
		"parents":           tc.req.Parents,
		"phase":             phase,
		"step":              step,
		"llm":               tc.llmName,
		"est_prompt_tokens": est,
		"ts":                time.Now().UTC().Format(time.RFC3339Nano),
	}
	if tc.llmModel != "" {
		ev["model"] = tc.llmModel
	}
	if tc.llmMaxContextToken != nil {
		ev["max_context_token"] = *tc.llmMaxContextToken
	}
	if tc.llmMaxOutputToken != nil {
		ev["max_output_token"] = *tc.llmMaxOutputToken
	}
	if u != nil {
		if u.Model != "" {
			ev["model"] = u.Model // 上游回显优先（auto 切换 provider 时更准确）
		}
		ev["prompt_tokens"] = u.PromptTokens
		ev["completion_tokens"] = u.CompletionTokens
		ev["total_tokens"] = u.TotalTokens
		ev["reasoning_tokens"] = u.ReasoningTokens
		ev["cached_tokens"] = u.CachedTokens
	}
	return ev
}

// estimateStepInputTokens 估算**单次请求**的输入 token（与组装侧同口径：字符数 / 2）。
//
// 口径 = system/messages 正文 + tool_call 名与参数 + 下发工具 schema（名/描述/参数 JSON）。
// 与上游真实 usage 的偏差用于前端悬停明细的「校准」展示；不参与任何压缩/边界判定。
func estimateStepInputTokens(req chat.StepRequest) int {
	n := 0
	for _, m := range req.Messages {
		n += session.EstimateTokens(m.Content)
		for _, c := range m.ToolCalls {
			n += session.EstimateTokens(c.Name)
			n += session.EstimateTokens(c.Arguments)
		}
	}
	for _, t := range req.Tools {
		n += session.EstimateTokens(t.Name)
		n += session.EstimateTokens(t.Description)
		if len(t.InputSchema) > 0 {
			n += session.EstimateTokens(string(t.InputSchema))
		}
	}
	return n
}

// afterOverflow 是超窗兜底的一次性动作：判定超窗 → 用**同一压缩函数**同步压缩 →
// 重新组装上下文 → 重试一次。返回 (新事件流, true) = 已重试；false = 不适用 / 压缩未生效 /
// 重试仍失败（调用方按原样处理，主流程不受影响）。
func (l engineStepLLM) afterOverflow(ctx context.Context, req *chat.StepRequest, opts chat.StepOptions, cause error) (<-chan chat.StepEvent, bool) {
	if l.tc == nil || !isContextOverflow(cause) {
		return nil, false
	}
	if !l.tc.compressOnOverflow(ctx) {
		return nil, false
	}
	a, err := l.tc.buildAssembly() // 压缩后重新组装（tc.hist 已替换为摘要）
	if err != nil {
		logf("[chonkpilot-server] compress: 超窗兜底重组装失败（turn=%s）: %v\n", l.tc.req.Turn, err)
		return nil, false
	}
	req.Messages = a.Context.Messages // 已应用 reasoning 规则
	ch, err := l.inner.Step(ctx, *req, opts)
	if err != nil {
		logf("[chonkpilot-server] compress: 超窗兜底重试仍失败（turn=%s）: %v\n", l.tc.req.Turn, err)
		return nil, false
	}
	logf("[chonkpilot-server] compress: 上下文超窗 → 已压缩并重试一次（turn=%s）\n", l.tc.req.Turn)
	return ch, true
}

// ensureStepContext 在每次 LLM step 前执行四步阈值判定：
//   - 本次请求估算 <= 触发阈值 → 原样返回（零额外读库）；
//   - 超阈值 → 走 `buildAssembly`（全量 / 简化 / 同步压缩 / 报错），并用结果替换请求消息。
func (tc *turnCtx) ensureStepContext(ctx context.Context, req *chat.StepRequest) error {
	if tc == nil || req == nil {
		return nil
	}
	trigger := tc.compressTriggerTokens()
	if trigger <= 0 || estimateStepInputTokens(*req) <= trigger {
		return nil
	}
	res, err := tc.buildAssembly()
	if err != nil {
		return err
	}
	req.Messages = res.Context.Messages
	return nil
}

// engineTurnContext 返回生产同一份逐字上下文（`tc.msgs()`：系统提示词 + 引导 + 本轮已落库消息）。
//
// 组装结果 = `Assembly`（Context / LastTurnID / Zones / Usage）；四步压缩策略在
// `buildAssembly` 内同步执行（超阈值 → 简化 / 压缩；失败 → error → 引擎错误终态）。
type engineTurnContext struct{ tc *turnCtx }

func (c engineTurnContext) Build(context.Context, chat.ContextRequest) (chat.Context, error) {
	a, err := c.tc.buildAssembly()
	if err != nil {
		return chat.Context{}, err
	}
	// TURNRUN-1 批次 2：`Assembly.Context` 是 session 自持类型（2H §2 决策 1），
	// 边界转换在宿主做；两结构字段一一对应（SystemPrompt + Messages），纯搬运零语义变更。
	return chat.Context{SystemPrompt: a.Context.SystemPrompt, Messages: a.Context.Messages}, nil
}

// engineTurnStore 把引擎写侧接到生产落库：
//   - assistant / 续写 user 消息 → `tc.persistMessage`（主键 / 分段语义不变）；
//   - tool 消息 → **跳过**（结果已由 `dispatchToolCall` / 异步回执路径落库，不重复写）；
//   - inbox 消费 → 先落消息、再置 consumed（内存索引同步）；
//   - 事件日志 no-op（生产不写 `turn_events`）。
type engineTurnStore struct {
	tc *turnCtx
}

func (s *engineTurnStore) SaveMessage(_ context.Context, msg chat.Message) error {
	if msg.Role == "tool" {
		return nil
	}
	return s.tc.persistMessage(msg)
}

// SavePendingTool 是引擎的**可选**落库端口（Pending 工具占位）：幂等确保该 tool_call 已有一
// 条 running 的 role=tool 行。
//
//   - 生产链路 `dispatchToolCall` 已在派发前 `persistToolRunning` 并登记 `toolMsgKeys` → 本方法
//     命中即 no-op（绝不重复插行）；
//   - 独立 / 异常路径未登记 → 按生产同形补一行（`{call}` + status=running，ask_id 尽力沿用）。
//
// 并发口径：只在 `tc.mu` 内**查/复核**映射；DB IO 全在锁外（先查、解锁、再落）。
// content 参数（引擎侧占位文本）本实现不写库：行内容必须保持 `{call}` 结构（供终态就地
// 回填 / 历史重放），占位语义由 status=running 承载。
// 落库仍失败 → 返回 error（让引擎本轮 fail，占位必须落库）；生产主路径 B-42 的「静默不阻断」
// 只适用于 `dispatchToolCall` 自有调用，不改变。
func (s *engineTurnStore) SavePendingTool(_ context.Context, call chat.ToolCall, _ string) error {
	tc := s.tc
	if tc == nil {
		return nil
	}
	tc.mu.Lock()
	_, ok := tc.toolMsgKeys[call.ID]
	tc.mu.Unlock()
	if ok {
		return nil
	}
	tc.persistToolRunning(call.ID, call.Name, parseArgs(call.Arguments), tc.askIDOf(call.ID))
	tc.mu.Lock()
	_, ok = tc.toolMsgKeys[call.ID]
	tc.mu.Unlock()
	if !ok {
		return fmt.Errorf("工具 Pending 占位落库失败（tool_call_id=%s）", call.ID)
	}
	return nil
}

func (*engineTurnStore) AppendEvent(context.Context, chat.TurnEvent) error { return nil }

// CommitInbox 原子消费一条 inbox 输入：`data-inbox-commit` 在同一事务内落消息 + 置 consumed
// （消息主键由 inbox_id 确定性推出 → 崩溃重放幂等）。此前是「先落消息、再置 consumed」两步，
// 中间崩溃会重复消费同一条输入。
func (s *engineTurnStore) CommitInbox(_ context.Context, inboxID string, msg chat.Message) error {
	tc := s.tc
	// 本地有界单事务（§2.4 白名单）：经 data 门面直调，避免会话循环内 Emit().Wait()
	// 同步等待总线应答。门面实现与 data-inbox-commit 消息面同源（内嵌 persist）。
	dlg := tc.server.dialogOf(tc.req.InstanceID, tc.req.Session, tc.scope())
	req := facade.InboxCommitRequest{
		InstanceID: tc.req.InstanceID,
		DialogID:   dlg,
		InboxID:    inboxID,
		TurnID:     tc.req.Turn,
		SessionID:  tc.req.Session,
		Message:    data.MessageToFacade(ChatMessageToData(msg)),
	}
	if tc.server.cfg != nil {
		if _, err := tc.server.cfg.InboxCommit(req); err != nil {
			return err
		}
	} else {
		// 无门面（极少数仅构造 Server 的测试）→ 回退既有消息面，行为不变。
		raw, err := json.Marshal(ChatMessageToData(msg))
		if err != nil {
			return err
		}
		var mm map[string]any
		if err := json.Unmarshal(raw, &mm); err != nil {
			return err
		}
		body := map[string]any{
			"inbox_id":   inboxID,
			"turn_id":    tc.req.Turn,
			"session_id": tc.req.Session,
			"msg":        mm,
		}
		if dlg != "" {
			body["dialog_id"] = dlg
		}
		if _, err := dataRequest(tc.server.bus, msgkeys.TopicDataInboxCommit, map[string]any{
			"instance_id": tc.req.InstanceID, "data": body,
		}); err != nil {
			return err
		}
	}
	if inboxID != "" {
		tc.server.inboxSetStatus(inboxID, "consumed")
		// 消费即落 messages → 广播 inbox 变更，两端刷新（2026-11-01）。
		tc.server.publishInboxChanged(tc.req.InstanceID, tc.req.Session, "consumed", []string{inboxID})
	}
	return nil
}

// engineTurnSink 把引擎事件映射到既有对外主题（零新增主题）：
//   - `llm_delta` → `llm-receive{type:text}`；`llm_retry` → `llm-retry`；
//   - `session_interrupted` → `llm-interrupted`（code 折回生产口径 LLM_INCOMPLETE / LLM_STREAM_ERROR）；
//   - `turn_complete` / `tool_result` / `tool_progress` / `ask_user` → 有意忽略（终态由
//     `Server.finish` 发；工具事件由落库消息 / 任务树 / ask 卡片承载）。
type engineTurnSink struct{ tc *turnCtx }

func (s engineTurnSink) Emit(_ context.Context, ev chat.Event) {
	switch ev.Type {
	case chat.EventLLMDelta:
		if ev.Text == "" {
			return
		}
		s.tc.server.notify(s.tc, NotifyTypeText, map[string]any{"text": ev.Text})
	case chat.EventLLMRetry:
		if ev.Retry == nil {
			return
		}
		// RETRY-1：与生产 `turnCtx.OnRetry` 同形（含 retryable:true）；retryAttempt 供终态携带。
		s.tc.retryAttempt = ev.Retry.Attempt
		s.tc.server.publish("llm-retry", map[string]any{
			"instance_id": s.tc.req.InstanceID, "session": s.tc.req.Session, "turn": s.tc.req.Turn,
			"retryable":     true,
			"retry_attempt": ev.Retry.Attempt,
			"retry_count":   s.tc.retryCount,
			"retry_wait_ms": ev.Retry.WaitMilli,
		})
	case chat.EventSessionInterrupted:
		if s.tc.ctx.Err() != nil {
			return // 取消不发中断提示（生产同口径）
		}
		code, msg := "LLM_STREAM_ERROR", ev.Text
		if ev.Code == "length" {
			// 生产 length 分支的中断提示不带 message。
			code, msg = "LLM_INCOMPLETE", ""
		}
		s.tc.publishInterrupted(code, msg, ev.Retryable, time.Duration(ev.DelayMilli)*time.Millisecond)
	}
}

// engineTurnAnswer 是终态文本累积器（Lifecycle Hook）：口径与生产 `tc.answerBuilder()` 一致 ——
// 只累计**主帧**（Depth==0）且**无 tool_calls** 的 assistant 段；插入帧正文不进终态文本
// （生产按帧各自累积，插入帧的 answer 在出栈后丢弃）。
type engineTurnAnswer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (a *engineTurnAnswer) BeforeTurn(context.Context, *chat.TurnInfo) (chat.Action, error) {
	return chat.ActionContinue, nil
}

func (a *engineTurnAnswer) AfterTurn(context.Context, *chat.TurnResult) error { return nil }

func (a *engineTurnAnswer) BeforeStep(context.Context, *chat.ExecContext, *chat.StepRequest) (chat.Action, error) {
	return chat.ActionContinue, nil
}

func (a *engineTurnAnswer) AfterStep(_ context.Context, c *chat.ExecContext, res *chat.StepResult) error {
	if c != nil && c.Depth != 0 {
		return nil // 插入帧正文不计入终态文本
	}
	if res == nil || len(res.ToolCalls) > 0 {
		return nil // 工具轮的正文不进终态文本（生产同口径）
	}
	a.mu.Lock()
	a.buf.WriteString(res.Text)
	a.mu.Unlock()
	return nil
}

func (a *engineTurnAnswer) BeforeTool(context.Context, *chat.ExecContext, *chat.ToolCall) (chat.Action, error) {
	return chat.ActionContinue, nil
}

func (a *engineTurnAnswer) AfterTool(context.Context, *chat.ExecContext, *chat.ToolResult) error {
	return nil
}

// text 返回累积的终态文本（跨帧续写为全文）。
func (a *engineTurnAnswer) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.buf.String()
}

// engineTurnTools 是引擎的工具端口：直接复用生产 `dispatchToolCall`（策略 / 任务树 / 落库 /
// 异步登记全部同源）。
//
// 结果统一经 engineInbox 的 **tool_result 易失 lane** 回喂（2026-11-16 inbox 架构整理）：
//   - gateway worker（同步完成 / 失败 / 取消）→ `finishBackgroundTool` 先落 tool 行再 Push；
//   - 异步回执 / ask 回答 → `handleAsyncDone` 先 `persistToolResult` 再 Push；
//   - 派发前拒绝（白名单 / mcp_invoke 目标越权）与建节点失败 → 本端口先由 `dispatchToolCall`
//     落 failed tool 行，再 Push 同一形态的 tool_result（不再直接返回 Result 绕过 inbox）。
type engineTurnTools struct{ tc *turnCtx }

func (t engineTurnTools) Dispatch(_ context.Context, call chat.ToolCall) (chat.ToolOutcome, error) {
	msg, pending, derr := t.tc.dispatchToolCall(call)
	if pending {
		// ask / 转异步：结果经回执到达（引擎进入轮内等待，回执到达或取消前一直等）。
		return chat.ToolOutcome{Pending: true}, nil
	}
	// 派发前置拒绝 / 建节点失败：dispatchToolCall 已把 failed 事实落进同一 tool 行（先落事实），
	// 这里只投递易失 tool_result；item 随即入队，引擎的轮内等待会立即取到（顺序 = FIFO）。
	t.tc.engineInbox.Push(engineToolResultItem(call.ID, msg.Content, derr != nil))
	return chat.ToolOutcome{Pending: true}, nil
}

// Cancel 把显式取消接到执行池控制面（`ExecSink.CancelExec`）：opID 为 tool_call_id
// （或已登记的异步 task_id），执行池按 instance 分桶 + idOrCall 定位。
// chat 层等待回执不再设超时、不调用本方法；保留本实现供宿主显式取消（用户 `task-stop` /
// 进程关闭级联）。执行池未注入 / 无引用 → 不动作（与引入前等价）。
func (t engineTurnTools) Cancel(_ context.Context, instanceID, opID string) (bool, error) {
	if opID == "" || t.tc == nil || t.tc.server == nil || t.tc.server.execSink == nil {
		return false, nil
	}
	return t.tc.server.execSink.CancelExec(instanceID, opID)
}

func (engineTurnTools) Detach(context.Context, string, string) (string, error) { return "", nil }

// 编译期断言：接管端口的实现满足 chat 端口。
var (
	_ chat.ContextProvider = engineTurnContext{}
	_ chat.TurnStore       = (*engineTurnStore)(nil)
	_ chat.EventSink       = engineTurnSink{}
	_ chat.ToolInvoker     = engineTurnTools{}
)
