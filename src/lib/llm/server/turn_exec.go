// 执行辅助：本轮执行器（agentTurn 桥 → Chat + internal/run）使用的宿主端口与终态收口。
//   - turnLLMClient/turnStepLLM：生产 LLM 端口（压缩、思维链上屏、usage、超窗兜底）；
//   - finishTurn：终态判定（DecideTerminal → llm-complete）；
//   - synthesizeDanglingToolResults：恢复轮补齐悬空 tool_call。
package server

import (
	"context"
	"errors"
	"time"

	"github.com/chonkpilot/chonkpilot-data/persist"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/session"
	sessionrunner "github.com/lsong98sh/chonkpilot-agent/session/runner"
)

// pendingToolPlaceholder 是「等待异步回执期间」该 tool_call 在上下文里的占位 tool 消息
// （与数据层 `LoadMessages` 对 running 行的投影文案逐字一致；见 data/internal/kernel/viewdata.go）。
const pendingToolPlaceholder = "（工具执行中，结果稍后返回）"

// turnLLMClient 构造本轮的 LLM 端口（思考链转发 → llm-receive；usage → llm-usage）。
func (tc *turnCtx) turnLLMClient() chat.LLMClient {
	return turnStepLLM{tc: tc, inner: newChatLLMClient(tc.server, tc.llmSpec, ChatOptions{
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
	})}
}

// interruptedToolText 是「断链工具」合成的结果文案，与数据层 `kernel.toolPlaceholder`
// 的 `interrupted` 占位**逐字一致**（重启清理后 LLM 看到的同一句话）。
const interruptedToolText = "（工具已中断，未获得结果；如需重试请使用「重试」）"

// synthesizeDanglingToolResults 为恢复轮补齐「assistant 有 tool_calls、但该轮缺对应 tool 行」的
// 断链（A4-P4b-0）：启动清理 `cleanupStaleToolPairs` 已把遗留非终态 tool 行标 `interrupted`，正常情况下
// 不会出现断链；清理未覆盖的极端情况（消息残缺）下运行轮会把断链直接发给 LLM（协议非法）→ 此处显式
// 合成一条 `role=tool`（`tool_call_status=interrupted`，文案同生产占位）并落库，并记录 Warn。
//
// 仅恢复轮生效（普通轮无既存工具历史，无需补齐）；幂等：已存在的 tool 行（无论终态）不覆盖。
func (tc *turnCtx) synthesizeDanglingToolResults() {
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
			tc.persistToolResult(c.ID, interruptedToolText, persist.ToolStatusInterrupted, nil)
			have[c.ID] = true
		}
	}
}

// autoContinueParams 返回本轮**实际生效**的自动续写参数（usr 配置 && 非子轮次）。
// 推导归 `session/runner.DeriveAutoContinue`（TURNRUN-1 批次 5）；此处只是快照适配。
func (tc *turnCtx) autoContinueParams() sessionrunner.AutoContinue {
	return sessionrunner.DeriveAutoContinue(tc.contCfg, tc.autoContinueOff)
}

// autoContinueEnabled 是本轮**实际生效**的自动续写开关：
// usr 配置 && 非子轮次（子轮次强制关闭，见 `turnCtx.autoContinueOff`）。
func (tc *turnCtx) autoContinueEnabled() bool { return tc.autoContinueParams().Enabled }

// finishTurn 按本轮结果收口（**只能有一次终态**：`Server.finish` 的 `Lifecycle.BeginFinish` 保证）。
// 终态判定本身已下沉 `session/runner.DecideTerminal`（TURNRUN-1 批次 5），此处只做
// 「判定 → 发事件 / 关轮」的适配：错误分类（超步数 / 可重试）在此判定后填平给 runner。
func (tc *turnCtx) finishTurn(res chat.TurnResult, err error, text string) {
	d := sessionrunner.DecideTerminal(sessionrunner.TerminalInput{
		Failed:       err != nil,
		Canceled:     tc.ctx.Err() != nil,
		MaxSteps:     err != nil && errors.Is(err, chat.ErrMaxSteps),
		Retryable:    err != nil && tc.server.retryPolicy().Retryable(err),
		Finish:       res.Finish,
		Text:         text,
		AutoContinue: tc.autoContinueEnabled(),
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
		// 运行时不发 `session_interrupted`（其设计为续写专用事件）；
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

// turnStepLLM 在宿主 LLM step 外包一层「思考链转发」：运行时内核不对外发 reasoning 事件，而生产
// 把 `reasoning_content` 增量以 `llm-receive{type:reason}` 上屏——此处保持同形（正文增量仍走 Sink
// 的 `llm_delta`，两者按到达顺序发布）。
type turnStepLLM struct {
	inner chat.LLMClient
	tc    *turnCtx
}

func (l turnStepLLM) Step(ctx context.Context, req chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	// 四步压缩策略（2026-11-14）：**每次 LLM step** 都按「本次请求总输入」判定阈值；
	// 超阈值时同步简化 / 压缩并替换本次请求消息（不静默截断，失败返回错误 → 轮次错误终态）。
	if l.tc != nil {
		if err := l.tc.ensureStepContext(ctx, &req); err != nil {
			return nil, err
		}
	}
	// 最终请求消息列表的思维链回传规则（生产在组装内应用）：运行轮自持 messages 时，
	// 追加进列表的 assistant 段仍带 reasoning → 在此按同一规则归一（幂等，不修改运行状态）。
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
func (l turnStepLLM) afterOverflow(ctx context.Context, req *chat.StepRequest, opts chat.StepOptions, cause error) (<-chan chat.StepEvent, bool) {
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
