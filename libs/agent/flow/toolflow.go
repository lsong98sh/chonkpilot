package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// ToolCommand 是父流程下发给工具子流程的控制指令。
//
// 工具执行本身是一个独立子流程：它把真实工具放到自己的 goroutine 中执行，
// 因而工具运行期间仍能接收父流程的控制信号；子流程再按工具能力决定
// continue / interrupt / abort / detach。
type ToolCommand string

const (
	// ToolContinue 表示父流程只是询问/保活，子流程继续等待工具结果。
	ToolContinue ToolCommand = "continue"
	// ToolInterrupt 是协作式中断：先向工具内部发终止信号，再等待工具正常返回
	// （工具可以返回自己的 interrupted 结果，父流程拿到后再插入）。
	ToolInterrupt ToolCommand = "interrupt"
	// ToolCancel 是取消调用：向工具发取消信号后立即以 cancelled 收口，不等待
	// 工具正常返回；迟到结果由子流程丢弃/驱动层按 late result 处理。
	ToolCancel ToolCommand = "cancel"
	// ToolAbort 是强制中断：取消子流程 context 并立即返回 interrupted，不等待
	// 工具自然收尾；用于 Stop/异常兜底。
	ToolAbort ToolCommand = "abort"
	// ToolDetach 表示父流程不再等待当前调用（工具继续在后台执行）。
	ToolDetach ToolCommand = "detach"
)

// ToolControl 是控制信号载荷。
type ToolControl struct {
	Command ToolCommand `json:"command"`
	Reason  string      `json:"reason,omitempty"`
}

// MarshalJSON 保留类型，避免控制信号随快照 JSON 往返后退化成 map。
func (c ToolControl) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"__flow_type": "ToolControl",
		"command":     c.Command,
		"reason":      c.Reason,
	})
}

// ToolFlowStatus 是工具子流程的最终状态。
type ToolFlowStatus string

const (
	ToolFlowDone        ToolFlowStatus = "done"
	ToolFlowError       ToolFlowStatus = "error"
	ToolFlowInterrupted ToolFlowStatus = "interrupted"
	ToolFlowCancelled   ToolFlowStatus = "cancelled"
	ToolFlowDetached    ToolFlowStatus = "detached"
)

// ToolFlowResult 是工具子流程回传给父流程的最终结果。
type ToolFlowResult struct {
	Status  ToolFlowStatus `json:"status"`
	Command ToolCommand    `json:"command,omitempty"`
	Output  any            `json:"output,omitempty"`
	Error   string         `json:"error,omitempty"`
}

// ToolFlowAck 是子流程在 detach 等“非终态”场景提前回给父流程的通知：
// 父流程可继续处理 inbox/插入，但子流程并没有结束，仍会继续等 result/abort。
type ToolFlowAck struct {
	Status  ToolFlowStatus `json:"status"`
	Command ToolCommand    `json:"command,omitempty"`
}

// MarshalJSON 保留 ack 类型。
func (a ToolFlowAck) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"__flow_type": "ToolFlowAck",
		"status":      a.Status,
		"command":     a.Command,
	})
}

// MarshalJSON 保留类型，避免子结果经 HostState/Store JSON 往返后退化成 map。
func (r ToolFlowResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"__flow_type": "ToolFlowResult",
		"status":      r.Status,
		"command":     r.Command,
		"output":      r.Output,
		"error":       r.Error,
	})
}

// ToolFlowConfig 是一个工具子流程的运行时配置。
//
// Execute 在独立 goroutine 中运行；只有工具确实提供 Cancel 时才会被标记为可中断。
// Cancel 是“终止工具自身内部操作”的约定信号，必须由工具实现自行保证幂等。
type ToolFlowConfig struct {
	Interruptible bool
	Detachable    bool
	Execute       func(ctx context.Context) (any, error)
	// Cancel 返回 false 表示工具/执行层拒绝取消（例如已自然结束或不可取消）。
	Cancel func(reason string) bool
	Abort  func(reason string)
	// Detach 返回 false 表示执行层拒绝转后台；nil = 不支持。
	Detach func() bool
}

// ToolFlowKey 是工具子流程等待工具结果/控制信号的稳定 key。
func ToolFlowKey(flowID string) string { return "tool:" + flowID }

// ToolControlSignal 构造下发给工具子流程的控制信号。
func ToolControlSignal(flowID string, cmd ToolCommand, reason string) Signal {
	return Signal{
		Kind:    SigToolCtrl,
		Key:     ToolFlowKey(flowID),
		Payload: ToolControl{Command: cmd, Reason: reason},
	}
}

// NewToolFlowDefinition 返回工具子流程模板：Entry → tool → Complete。
func NewToolFlowDefinition(id string) *Definition {
	if id == "" {
		id = "tool"
	}
	return &Definition{
		ID: id, Version: 1, Entry: "e", Complete: "c",
		Nodes: map[string]*Node{
			"e":    {ID: "e", Kind: KindEntry, Edges: []Edge{{To: "tool", Kind: EdgeForward}}},
			"tool": {ID: "tool", Kind: KindAction, Action: "tool", Edges: []Edge{{To: "c", Kind: EdgeForward}}},
			"c":    {ID: "c", Kind: KindComplete},
		},
	}
}

// NewToolFlow 创建工具子流程的定义与 Handler。
func NewToolFlow(id string, cfg ToolFlowConfig) (*Definition, map[string]Handler) {
	return NewToolFlowDefinition(id), map[string]Handler{"tool": NewToolFlowHandler(cfg)}
}

// NewToolFlowHandler 创建工具执行节点。Cancel 非 nil 且 Interruptible 未显式关闭时，
// 子流程可被父流程中断。
func NewToolFlowHandler(cfg ToolFlowConfig) *ToolFlowHandler {
	if cfg.Execute != nil && (cfg.Cancel != nil || cfg.Abort != nil) {
		cfg.Interruptible = true
	}
	if cfg.Execute != nil && cfg.Detach != nil {
		cfg.Detachable = true
	}
	return &ToolFlowHandler{cfg: cfg, calls: make(map[string]*toolCall)}
}

// ToolFlowHandler 是工具子流程中的工具执行节点（单写者 Action Handler）。
// 它把真实工具放到 goroutine 执行，自己返回 Park，从而让子流程 loop 始终能
// 处理父流程的 interrupt/abort/detach 信号。
type ToolFlowHandler struct {
	cfg ToolFlowConfig

	mu    sync.Mutex
	calls map[string]*toolCall
}

type toolCall struct {
	cancel   context.CancelFunc
	finished bool
	detached bool
}

// Execute 首次启动工具并 Park；收到 ToolFlowResult 后结束；收到控制信号时按配置决策。
func (h *ToolFlowHandler) Execute(ctx *ExecCtx) (Outcome, error) {
	flowID := ctx.Inst.ID
	key := ToolFlowKey(flowID)
	if ctx.HasWake {
		switch v := ctx.Wake.(type) {
		case ToolFlowResult:
			h.drop(flowID)
			return Outcome{Result: &Result{Output: v}}, nil
		case *ToolFlowResult:
			if v != nil {
				h.drop(flowID)
				return Outcome{Result: &Result{Output: *v}}, nil
			}
		case ToolControl:
			return h.control(ctx, flowID, key, v)
		case map[string]any:
			// Snapshot/JSON 往返兼容。
			if cmd, ok := v["command"].(string); ok {
				reason, _ := v["reason"].(string)
				return h.control(ctx, flowID, key, ToolControl{Command: ToolCommand(cmd), Reason: reason})
			}
		}
		if err, ok := ctx.Wake.(error); ok && err != nil {
			h.drop(flowID)
			return Outcome{}, err
		}
		// 未知信号不结束工具：继续等待结果，避免迟到/外部噪声误杀工具。
		return Outcome{Park: &Park{Key: key}}, nil
	}
	if h.cfg.Execute == nil {
		return Outcome{}, &ActionError{Code: "tool flow requires execute", Effect: EffectNone}
	}
	if h.running(flowID) {
		return Outcome{Park: &Park{Key: key}}, nil
	}
	runCtx, cancel := context.WithCancel(ctx.Context)
	call := &toolCall{cancel: cancel}
	h.mu.Lock()
	h.calls[flowID] = call
	h.mu.Unlock()
	go h.run(ctx, flowID, key, runCtx, call)
	return Outcome{Park: &Park{Key: key}}, nil
}

func (h *ToolFlowHandler) run(ctx *ExecCtx, flowID, key string, runCtx context.Context, call *toolCall) {
	var res ToolFlowResult
	out, err := h.cfg.Execute(runCtx)
	switch {
	case runCtx.Err() != nil:
		res = ToolFlowResult{Status: ToolFlowInterrupted, Output: out, Error: runCtx.Err().Error()}
	case err != nil:
		res = ToolFlowResult{Status: ToolFlowError, Error: err.Error()}
	default:
		res = ToolFlowResult{Status: ToolFlowDone, Output: out}
	}
	h.mu.Lock()
	if h.calls[flowID] == call {
		call.finished = true
	}
	h.mu.Unlock()
	// 结果必须回灌子流程的 mailbox；使用 Host.Deliver 由 Driver 串行化。
	// 子流程已 Done 时（abort/detach）该投递会被拒绝，属于明确的迟到结果。
	if ctx.Host != nil {
		_ = ctx.Host.Deliver(flowID, Signal{Kind: SigTool, Key: key, Payload: res})
	}
}

func (h *ToolFlowHandler) control(ctx *ExecCtx, flowID, key string, ctl ToolControl) (Outcome, error) {
	// detach 之后：工具已在后台，当前子流程只再接受 result / abort / cancel；
	// interrupt/detach 不再生效（避免重复等待或重复解绑）。
	if h.isDetached(flowID) {
		switch ctl.Command {
		case ToolAbort, ToolCancel:
		default:
			return Outcome{Park: &Park{Key: key}}, nil
		}
	}
	switch ctl.Command {
	case ToolContinue:
		return Outcome{Park: &Park{Key: key}}, nil
	case ToolDetach:
		if !h.cfg.Detachable || h.cfg.Detach == nil || !h.cfg.Detach() || h.isDetached(flowID) {
			return Outcome{Park: &Park{Key: key}}, nil
		}
		// detach：先回 ack 给父流程（父可继续处理插话），但子流程不结束；
		// 之后只继续等待 result/abort/cancel。
		h.markDetached(flowID)
		if ctx.Host != nil {
			_ = ctx.Host.NotifyParent(flowID, ToolFlowAck{Status: ToolFlowDetached, Command: ToolDetach})
		}
		return Outcome{Park: &Park{Key: key}}, nil
	case ToolCancel:
		if !h.cfg.Interruptible || !h.requestCancel(ctl.Reason, "tool cancel") {
			return Outcome{Park: &Park{Key: key}}, nil
		}
		// cancel：不等待工具正常返回；结束本地等待 goroutine（宿主后台调用由
		// Cancel 协议自行收尾），子流程立即以 cancelled 结果收口。
		h.drop(flowID)
		return Outcome{Result: &Result{Output: ToolFlowResult{
			Status: ToolFlowCancelled, Command: ToolCancel, Error: reasonOr(ctl.Reason, "tool cancelled"),
		}}}, nil
	case ToolAbort:
		if !h.cfg.Interruptible {
			return Outcome{Park: &Park{Key: key}}, nil
		}
		h.abort(flowID, ctl.Reason)
		return Outcome{Result: &Result{Output: ToolFlowResult{
			Status: ToolFlowInterrupted, Command: ToolAbort, Error: reasonOr(ctl.Reason, "tool aborted"),
		}}}, nil
	case ToolInterrupt:
		if !h.cfg.Interruptible {
			// 不可中断：忽略控制，继续等自然结果。
			return Outcome{Park: &Park{Key: key}}, nil
		}
		if !h.requestCancel(ctl.Reason, "tool interrupt") {
			return Outcome{Park: &Park{Key: key}}, nil
		}
		// 协作式：发完内部终止信号后继续等待工具 goroutine 返回，再回灌结果。
		return Outcome{Park: &Park{Key: key}}, nil
	default:
		return Outcome{}, &ActionError{Code: fmt.Sprintf("unknown tool command %q", ctl.Command), Effect: EffectNone}
	}
}

// Cancel 是内核取消（Stop/父级联）入口：把强停信号传到工具内部，并取消 context。
func (h *ToolFlowHandler) Cancel(ctx *ExecCtx) (Outcome, bool) {
	h.abort(ctx.Inst.ID, "cancelled")
	return Outcome{}, false
}

func (h *ToolFlowHandler) abort(flowID, reason string) {
	h.mu.Lock()
	call := h.calls[flowID]
	if call != nil {
		delete(h.calls, flowID)
	}
	h.mu.Unlock()
	if call != nil && call.cancel != nil {
		call.cancel()
	}
	// abort 优先走强停协议；没有独立 Abort 能力时才退化为 Cancel 协议。
	// 两者不得同时下发，避免执行池收到重复取消。
	if h.cfg.Abort != nil {
		h.cfg.Abort(reasonOr(reason, "tool abort"))
	} else if h.cfg.Cancel != nil {
		_ = h.cfg.Cancel(reasonOr(reason, "tool abort"))
	}
}

func (h *ToolFlowHandler) requestCancel(reason, fallback string) bool {
	if h.cfg.Cancel == nil {
		return false
	}
	return h.cfg.Cancel(reasonOr(reason, fallback))
}

func (h *ToolFlowHandler) running(flowID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	call := h.calls[flowID]
	return call != nil && !call.finished
}

func (h *ToolFlowHandler) isDetached(flowID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	call := h.calls[flowID]
	return call != nil && call.detached
}

func (h *ToolFlowHandler) markDetached(flowID string) {
	h.mu.Lock()
	if call := h.calls[flowID]; call != nil {
		call.detached = true
	}
	h.mu.Unlock()
}

func (h *ToolFlowHandler) drop(flowID string) {
	h.mu.Lock()
	call := h.calls[flowID]
	delete(h.calls, flowID)
	h.mu.Unlock()
	if call != nil && call.cancel != nil {
		call.cancel()
	}
}

func reasonOr(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// 确保工具子流程 handler 满足内核接口。
var _ Handler = (*ToolFlowHandler)(nil)
var _ CancelHandler = (*ToolFlowHandler)(nil)
