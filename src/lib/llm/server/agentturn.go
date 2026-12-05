// 单轮 `agentTurn` 桥：宿主（llm/server）把「一轮 turn」交给 agent 消息 loop 执行。
//
//   - Chat(StorageMemory, History=既有上下文) + flowrun（Step/Tool 经 agentexec 适配器）；
//   - Chat 事件经回调镜像到宿主的 UI 帧 / 落库（OnAssistant/OnEvent/OnDelta）；
//   - 异步工具结果由宿主调用 SubmitToolResult 回投；中途插话调用 Insert。
//
// 设计取舍：
//   - 每轮新建 Agent/Chat（StorageMemory），不复用跨轮：宿主仍拥有 data DB 持久化与
//     轮次生命周期，本桥只接管「执行 + 状态投影」；History 承接本轮上下文。
//   - 同轮 continue 由宿主以 llm-start{continue:true} 新建一轮（复用 turn ID、Kind=continue）；
//     Chat 本身只负责本轮消息 loop。
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/chonkpilot/chonkpilot-llm/server/flowrun"
	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/policies"
)

// agentTurnConfig 是一轮的宿主装配。
type agentTurnConfig struct {
	InstanceID string
	SessionID  string
	History    []agent.Message
	Step       chat.LLMClient
	Specs      []chat.ToolSpec
	Tools      chat.ToolInvoker
	MaxSteps   int
	// Provider/Model 是本轮实际使用的 provider/模型（写入内核 Actor：step 事件携带
	// provider/model + usage，宿主据此计费；空 = 系统默认）。
	Provider string
	Model    string
	// ToolMeta 是工具声明的能力（由 Specs[i].Meta 解析；nil = 全部走默认）。
	ToolMeta map[string]agent.ToolMeta

	AutoContinue      bool
	AutoContinueMax   int
	AutoContinueDelay time.Duration
	AutoContinueText  string

	// RetryCount/RetryBudget 是报文级重试配置（nil/0 = 宿主默认，<0 预算 = 关闭），
	// 透传给 chat.StepOptions（router 报文级重试）——仅在 StepPolicies 为空（回退路径）时使用；
	// 策略装配路径以 StepRequest.transport 为准。
	RetryCount  *int
	RetryBudget time.Duration
	// StepPolicies 是本轮 StepRequest 各 section 的默认策略（宿主装配；零值 = 旧直算回退）。
	StepPolicies policies.StepPolicies

	// PendingPlaceholder 是异步工具等待期的占位 tool 消息（空 = 不插）。
	PendingPlaceholder string

	// OnStepError 观察 Step 失败时的原始错误（宿主保留真实分类：*LLMError.retryable、
	// 错误码），供轮终态复用 DecideTerminal（Chat 事件只暴露字符串 error）。
	OnStepError func(error)

	// OnAssistant 在 Chat 提交 assistant 消息时调用（宿主：persistMessage 镜像）。
	// 返回 error = 落库失败 → 桥请求 StopImmediate 并以该错误收口。
	OnAssistant func(agent.Message) error
	// OnEvent 观察全部 Chat 事件（含 message/delta/terminal；宿主按需过滤）。
	OnEvent func(agent.Event)
	// OnDelta 接收流式增量（瞬态，不落库）。
	OnDelta func(agent.MessageDelta)

	// FlowInsertMode 是工具等待期的插话策略（safe_point 默认）。
	FlowInsertMode string

	Logger *slog.Logger
}

// agentTurn 是一轮 Chat 驱动执行器。非并发安全：Run/SubmitToolResult/Insert 由宿主
// 按 turn 生命周期串行使用（SubmitToolResult 可在任意 goroutine 调用，Chat 自身串行）。
type agentTurn struct {
	cfg  agentTurnConfig
	rt   *agent.Agent
	chat *agent.Chat
	sub  *agent.Subscription
	dsub *agent.DeltaSubscription

	mu       sync.Mutex
	terminal bool
	storeErr error
	closed   bool
}

// newAgentTurn 装配本轮运行时（History 注入 + flowrun + 适配器）。
func newAgentTurn(cfg agentTurnConfig) (*agentTurn, error) {
	if cfg.Step == nil {
		return nil, errors.New("agentturn: Step is required")
	}
	lg := cfg.Logger
	if lg == nil {
		lg = slog.New(slog.NewTextHandler(discardWriter{}, nil))
	}
	base := newAgentStepFunc(cfg.Step, agentStepPlan{
		InstanceID:  cfg.InstanceID,
		SessionID:   cfg.SessionID,
		Specs:       cfg.Specs,
		Policies:    cfg.StepPolicies,
		RetryCount:  cfg.RetryCount,
		RetryBudget: cfg.RetryBudget,
	})
	step := func(ctx context.Context, req runpub.StepRequest) (runpub.StepReply, error) {
		rep, err := base(ctx, req)
		if err != nil && cfg.OnStepError != nil {
			cfg.OnStepError(err)
		}
		return rep, err
	}
	tools := newAgentToolExecutor(cfg.Tools)
	// 唯一执行器：flow 内核。每个 turn 一个 Driver，工具调用是独立子流程。
	runnerFactory := func(req agent.TurnRequest) agent.TurnRunner {
		fc := flowrun.Config{
			Step: step, Tools: tools, InstanceID: cfg.InstanceID,
			PendingPlaceholder: cfg.PendingPlaceholder,
			MaxSteps:           cfg.MaxSteps,
			ToolMeta:           cfg.ToolMeta,
			Policies:           req.Policies,
			AutoContinue:       cfg.AutoContinue, AutoContinueMax: cfg.AutoContinueMax,
			AutoContinueDelay: cfg.AutoContinueDelay, ContinueText: cfg.AutoContinueText,
			InsertMode: flowrun.InsertMode(cfg.FlowInsertMode),
		}
		if cfg.Tools != nil {
			fc.CancelTool = func(ctx context.Context, callID string) (bool, error) {
				return cfg.Tools.Cancel(ctx, cfg.InstanceID, callID)
			}
			// 执行池当前没有独立 Kill 端口：Abort 显式指向同一 CancelExec，
			// 但内核仍保留独立的 interrupted/context-cancel 语义；接入 Kill 时只换这里。
			fc.AbortTool = fc.CancelTool
			fc.DetachTool = func(ctx context.Context, callID string) (string, error) {
				return cfg.Tools.Detach(ctx, cfg.InstanceID, callID)
			}
		}
		return flowrun.New(fc)
	}
	rt, err := agent.Init(agent.Config{
		Logger:        lg,
		Policies:      policies.Default(),
		RunnerFactory: runnerFactory,
	}, nil)
	if err != nil {
		return nil, err
	}
	c, err := rt.CreateChat([]agent.Target{{
		Agent: "default",
		LLM:   agent.LLMRef{Provider: cfg.Provider, Model: cfg.Model},
	}}, agent.ChatOptions{
		Storage: agent.StorageMemory,
		History: append([]agent.Message(nil), cfg.History...),
	})
	if err != nil {
		_ = rt.Shutdown(context.Background())
		return nil, err
	}
	return &agentTurn{
		cfg:  cfg,
		rt:   rt,
		chat: c,
		sub:  c.Subscribe(),
		dsub: c.SubscribeDeltas(256),
	}, nil
}

// Run 发送一条用户消息并等待轮终态；返回终态快照。
//
// error 只表示传输/上下文/落库失败；轮的业务终态看 Snapshot.Turns[last].Status
// （complete / incomplete / error / interrupted）。
func (t *agentTurn) Run(ctx context.Context, text string) (agent.Snapshot, error) {
	if r, err := t.chat.Send(agent.Text(text)); err != nil || !r.Accepted {
		if err != nil {
			return t.chat.Snapshot(), err
		}
		return t.chat.Snapshot(), fmt.Errorf("agentturn: send rejected: %s %s", r.Code, r.Reason)
	}
	return t.wait(ctx)
}

// Kick 以既有 History 起一轮（无新输入、不落库）：恢复轮（工具回执已落库）与
// subchat 首轮（交接已落库）使用。
func (t *agentTurn) Kick(ctx context.Context) (agent.Snapshot, error) {
	if r, err := t.chat.Kick(); err != nil || !r.Accepted {
		if err != nil {
			return t.chat.Snapshot(), err
		}
		return t.chat.Snapshot(), fmt.Errorf("agentturn: kick rejected: %s %s", r.Code, r.Reason)
	}
	return t.wait(ctx)
}

func (t *agentTurn) wait(ctx context.Context) (agent.Snapshot, error) {
	for {
		select {
		case <-ctx.Done():
			_, _ = t.chat.Stop(agent.WithMode(agent.StopImmediate))
			return t.chat.Snapshot(), ctx.Err()
		case ev, ok := <-t.sub.C:
			if !ok {
				return t.chat.Snapshot(), errors.New("agentturn: event stream closed before terminal")
			}
			if err := t.handleEvent(ev); err != nil {
				_, _ = t.chat.Stop(agent.WithMode(agent.StopImmediate))
				return t.chat.Snapshot(), err
			}
			if t.isTerminal() {
				return t.chat.Snapshot(), nil
			}
		case d, ok := <-t.dsub.C:
			if !ok {
				return t.chat.Snapshot(), errors.New("agentturn: delta stream closed before terminal")
			}
			if t.cfg.OnDelta != nil {
				t.cfg.OnDelta(d)
			}
		}
	}
}

func (t *agentTurn) handleEvent(ev agent.Event) error {
	if t.cfg.OnEvent != nil {
		t.cfg.OnEvent(ev)
	}
	switch ev.Type {
	case agent.EventMessage:
		m, ok := ev.Data.(agent.Message)
		if !ok {
			return nil
		}
		if m.Role == agent.RoleAssistant && t.cfg.OnAssistant != nil {
			if err := t.cfg.OnAssistant(m); err != nil {
				t.mu.Lock()
				t.storeErr = err
				t.mu.Unlock()
				return err
			}
		}
	case agent.EventTurnCompleted, agent.EventTurnFailed, agent.EventTurnInterrupted:
		t.mu.Lock()
		t.terminal = true
		t.mu.Unlock()
	}
	return nil
}

func (t *agentTurn) isTerminal() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.terminal
}

// SubmitToolResult 把异步工具回执投给当前轮（宿主在 worker 完成后调用）。
func (t *agentTurn) SubmitToolResult(callID, content string, isError bool) (agent.Receipt, error) {
	return t.chat.SubmitToolResult("", callID, content, isError)
}

// Insert 在可抢占的等待/步边界插入一条用户消息（非 strict）。
// id 非空时作为 Chat 消息 ID / 服务器 inbox item ID（消费确认按该 ID 镜像）。
func (t *agentTurn) Insert(id, text string) (agent.Receipt, error) {
	m := agent.Text(text, agent.Insert())
	m.ID = id
	return t.chat.Send(m)
}

// ToolCancel 取消当前轮一个在飞工具（内核按 CancelMode 裁决；未找到/不可取消 → 拒绝回执）。
// turnID 传空：Chat 作用于当前活动轮（与 SubmitToolResult 同口径）。
func (t *agentTurn) ToolCancel(callID string) (agent.Receipt, error) {
	return t.chat.ToolCancel("", callID)
}

// ToolDetach 把当前轮一个在飞工具转为 detached（不取消、不等待；内核裁决可脱离性）。
func (t *agentTurn) ToolDetach(callID string) (agent.Receipt, error) {
	return t.chat.ToolDetach("", callID)
}

// Close 释放本轮运行时（幂等）。宿主在轮末 defer 调用。
func (t *agentTurn) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	t.dsub.Close()
	t.sub.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = t.rt.Shutdown(ctx)
}

// discardWriter 是默认 Logger 的丢弃输出（避免测试/宿主输出噪音）。
type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
