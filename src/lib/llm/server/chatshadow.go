// 宿主 LLM 端口适配器：router → chat.LLMClient（生产路径）。
//
// 约束：适配器内部可依赖 router / data / mq；chat 组件本身仍零依赖（见 chat/deps_test.go）。
package server

import (
	"context"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/router"
)

// ─── LLMClient（router 报文级 step）───────────────────────────────────

// chatLLMClient 把 `chat.LLMClient` 接到 `Server.chat`（router）。
type chatLLMClient struct {
	s    *Server
	spec router.Spec
	// baseSpec 是本轮默认 provider 的 spec（图像替换前的原始值；switchTarget 同口径的
	// 「显式 model」判定用）。
	baseSpec router.Spec
	opts     ChatOptions // 模板：模型/超时/think/effort/图片；模型可由 StepRequest 覆盖
	// visionOnce 保证「auto 图像感知」的首选替换只在**首次 step** 判定一次（每个 client 实例 = 一轮）。
	visionOnce sync.Once
	// visionSwitched = 本轮已因图像感知切到候选 provider（后续 step 不再合并默认 provider 的采样参数）。
	visionSwitched bool
}

// newChatLLMClient 构造 LLM step 适配器。
func newChatLLMClient(s *Server, spec router.Spec, opts ChatOptions) chat.LLMClient {
	return &chatLLMClient{s: s, spec: spec, baseSpec: spec, opts: opts}
}

// applyImageFallback 是 auto 模式「图像感知」的首选替换（D-65 口径更新 2026-11-04）：
// 默认 LLM 不具备识图能力（vision=0）且本次请求含图像 → **首次调用**就整体切到一个
// 「reasoning ±0.5 且 vision>0」的候选（候选顺序由 RoutingPolicy 写在
// `StepRequest.routing.image_fallbacks`；宿主按名字物化出完整 provider 快照）。
//
// 判定只做一次（每轮一个 client 实例）；无候选（非 auto / 默认已具备识图 / 无合格候选）→
// 保持默认 LLM，不阻断本轮（仅日志留痕）。
func (c *chatLLMClient) applyImageFallback(req chat.StepRequest) {
	c.visionOnce.Do(func() {
		if !requestHasImage(req.Messages) {
			return
		}
		fallbacks := c.effectiveImageFallbacks(req)
		if len(fallbacks) == 0 {
			if c.opts.ImageFallbackUnavailable {
				logf("[chonkpilot-server] auto: 默认 LLM 不具备识图能力且本次请求含图像，但无同档且具备识图能力的候选 → 降级仍用默认 LLM\n")
			}
			return
		}
		pick := fallbacks[0]
		c.spec = pick.Spec
		c.opts.Model = pick.Model
		c.opts.Temperature = pick.Temperature
		c.opts.MaxTokens = pick.MaxOutputToken
		c.opts.Think = pick.Think
		c.opts.Effort = pick.Effort
		c.visionSwitched = true
		logf("[chonkpilot-server] auto: 默认 LLM 不具备识图能力且本次请求含图像 → 首选替换为 %q\n", pick.Name)
	})
}

// effectiveImageFallbacks 物化本次请求的替换候选：
//   - 请求带 routing.image_fallbacks（策略路径）→ 按名字取模板里的完整 provider 快照；
//   - 请求为空（旧直算路径）→ 退回 ChatOptions 模板。
//
// 策略只写「选哪个」（最小投影 Name/Model），provider 快照（协议/密钥/专属采样参数）只存在于宿主。
func (c *chatLLMClient) effectiveImageFallbacks(req chat.StepRequest) []ImageFallback {
	want := req.Routing().ImageFallbacks()
	if len(want) == 0 {
		return c.opts.ImageFallbacks
	}
	byName := make(map[string]ImageFallback, len(c.opts.ImageFallbacks))
	for _, f := range c.opts.ImageFallbacks {
		byName[f.Name] = f
	}
	out := make([]ImageFallback, 0, len(want))
	for _, f := range want {
		if full, ok := byName[f.Name]; ok {
			out = append(out, full)
			continue
		}
		logf("[chonkpilot-server] auto: 图像替换候选 %q 无宿主 provider 快照 → 跳过\n", f.Name)
	}
	return out
}

// mergeRequestParams 把 StepRequest 各 section 的值合并到调用参数（仅覆盖**已设置**的项；
// 未设置 = 保留 ChatOptions 模板的默认）。策略路径由默认策略写入，取值与模板同源，
// 因此与旧直算逐项等价。
func mergeRequestParams(co ChatOptions, req chat.StepRequest) ChatOptions {
	if req.Model != "" {
		co.Model = req.Model
	}
	p := req.Params()
	if v := p.Temperature(); v != nil {
		co.Temperature = v
	}
	if v := p.MaxTokens(); v != nil {
		co.MaxTokens = v
	}
	if v := p.TopP(); v != nil {
		co.TopP = v
	}
	if r := p.Reasoning(); r != nil {
		co.Effort = r.Effort
		co.Think = ""
	}
	return mergeTransport(co, req)
}

// mergeTransport 合并传输参数（超时）。图像替换不改超时，故两步共用。
func mergeTransport(co ChatOptions, req chat.StepRequest) ChatOptions {
	t := req.Transport()
	if v := t.ResponseTimeout(); v != 0 {
		co.ResponseTimeout = v
	}
	if v := t.StreamTimeout(); v != 0 {
		co.StreamTimeout = v
	}
	return co
}

func (c *chatLLMClient) Step(ctx context.Context, req chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	c.applyImageFallback(req)
	co := c.opts
	if c.visionSwitched {
		// 已切到候选 provider：参数用候选自己的（避免把默认 LLM 的采样参数错套到别的厂商）；
		// 显式 pin 的 model（≠ 原 provider 默认值）保留 —— 与 router.switchTarget 同口径。
		if req.Model != "" && req.Model != c.baseSpec.DefaultModel {
			co.Model = req.Model
		}
		co = mergeTransport(co, req)
	} else {
		co = mergeRequestParams(co, req)
	}
	co.MaxRetries = opts.MaxRetries
	co.RetryBudget = opts.RetryBudget
	if opts.OnRetry != nil {
		onRetry := opts.OnRetry
		co.RetryObserver = retryObserverFunc(func(attempt int, wait time.Duration) {
			onRetry(attempt, wait)
		})
	}

	// LLM-P4：schema 已是 JSON 原文（`ToolSpec.InputSchema`）→ 直接透传给 router，
	// 不再「unmarshal 成 map → router 再 marshal」的每 step 双向往返。
	// 空 schema 保持 nil（router 侧仍按 `json.Marshal(nil)` = `null` 下发，与改前逐字节一致）。
	tools := make([]ToolDef, 0, len(req.Tools))
	for _, t := range req.Tools {
		def := ToolDef{Name: t.Name, Description: t.Description}
		if len(t.InputSchema) > 0 {
			def.ParamJSON = t.InputSchema
		}
		tools = append(tools, def)
	}

	stream, err := c.s.chat(ctx, c.spec, req.Messages, tools, co)
	if err != nil {
		return nil, err
	}
	out := make(chan chat.StepEvent, 8)
	go func() {
		defer close(out)
		send := func(ev chat.StepEvent) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for ev := range stream {
			if ev.Err != nil {
				send(chat.StepEvent{Type: chat.StepEventDone, Err: ev.Err})
				return
			}
			if ev.Content != "" {
				if !send(chat.StepEvent{Type: chat.StepEventDelta, Text: ev.Content}) {
					return
				}
			}
			if ev.Reasoning != "" {
				if !send(chat.StepEvent{Type: chat.StepEventReasoning, Text: ev.Reasoning}) {
					return
				}
			}
			if ev.Done {
				// 真实用量（usage）只在 done 上（router 归一后随终态投出）；回调在流 goroutine 内，
				// 实现必须非阻塞（宿主这里只做一次 bus publish）。
				if ev.Usage != nil {
					model := ev.Model
					if model == "" {
						model = co.Model
					}
					if c.opts.UsageObserver != nil {
						c.opts.UsageObserver(UsageReport{
							PromptTokens:     ev.Usage.PromptTokens,
							CompletionTokens: ev.Usage.CompletionTokens,
							TotalTokens:      ev.Usage.TotalTokens,
							ReasoningTokens:  ev.Usage.ReasoningTokens,
							CachedTokens:     ev.Usage.CachedTokens,
							Model:            model,
						})
					}
				}
				// 上游 usage 的归一原始明细随 done 投出（内核 step 事件 → 宿主计费策略）。
				var rawUsage map[string]any
				if ev.Usage != nil {
					rawUsage = map[string]any{
						"prompt_tokens":     ev.Usage.PromptTokens,
						"completion_tokens": ev.Usage.CompletionTokens,
						"total_tokens":      ev.Usage.TotalTokens,
						"reasoning_tokens":  ev.Usage.ReasoningTokens,
						"cached_tokens":     ev.Usage.CachedTokens,
					}
				}
				var usage chat.Usage
				if ev.Usage != nil {
					usage = chat.Usage{
						PromptTokens:     ev.Usage.PromptTokens,
						CompletionTokens: ev.Usage.CompletionTokens,
						TotalTokens:      ev.Usage.TotalTokens,
					}
				}
				send(chat.StepEvent{Type: chat.StepEventDone, ToolCalls: ev.ToolCalls, Finish: ev.FinishReason,
					Usage: usage, RawUsage: rawUsage})
				return
			}
		}
	}()
	return out, nil
}

// retryObserverFunc 把 router 的回调折成单一函数（`OnExhausted` 由终态本身承载）。
type retryObserverFunc func(attempt int, wait time.Duration)

func (f retryObserverFunc) OnRetry(_ context.Context, rc router.RetryContext, wait time.Duration) {
	f(rc.Attempt, wait)
}

func (retryObserverFunc) OnExhausted(context.Context, router.RetryContext, *router.Error) {}

// 编译期断言：LLM 端口适配器满足 chat 端口。
var _ chat.LLMClient = (*chatLLMClient)(nil)
