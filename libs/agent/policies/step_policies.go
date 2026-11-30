// step 级默认策略：ToolResolver / Routing / Params / Transport。
//
// 每个策略只写 StepRequest 的自己的 section；参数在构造时传入；宿主可整体替换。
package policies

import (
	"errors"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/chat"
)

// ── ToolResolver ─────────────────────────────────────────────────────

// ToolCatalogFunc 按 agent profile 返回本轮可用工具（宿主负责 hot/common 叠加与过滤）。
type ToolCatalogFunc func(profile chat.AgentProfile) []chat.ToolSpec

type DefaultToolResolver struct {
	Chat    *chat.ChatContext
	Catalog ToolCatalogFunc
}

func NewToolResolver(chatCtx *chat.ChatContext, catalog ToolCatalogFunc) *DefaultToolResolver {
	return &DefaultToolResolver{Chat: chatCtx, Catalog: catalog}
}

func (r *DefaultToolResolver) ApplyTools(sessionID string, req *chat.StepRequest) error {
	if r == nil || r.Chat == nil {
		return errors.New("policies: tool resolver requires ChatContext")
	}
	s := r.Chat.Sessions[sessionID]
	if s == nil {
		return errors.New("policies: tool resolver: unknown session " + sessionID)
	}
	if r.Catalog == nil {
		req.Prompt().SetTools(nil)
		return nil
	}
	req.Prompt().SetTools(r.Catalog(s.Agent))
	return nil
}

// StaticTools 写入宿主已解析好的工具目录（agent / 场景 / 实例可见性过滤由宿主完成，
// 属于宿主策略；本策略只负责写 prompt section）。nil 目录写空切片。
type StaticTools struct{ Tools []chat.ToolSpec }

func NewStaticTools(tools []chat.ToolSpec) StaticTools { return StaticTools{Tools: tools} }

func (s StaticTools) ApplyTools(_ string, req *chat.StepRequest) error {
	if len(s.Tools) == 0 {
		req.Prompt().SetTools([]chat.ToolSpec{})
		return nil
	}
	req.Prompt().SetTools(s.Tools)
	return nil
}

// FilterTools 按名字收窄工具目录（names 空 = 不过滤，返回副本）。保持目录原顺序，
// 目录里不存在的名字静默忽略（不构造未知工具）。
//
// 这是「请求级运行约束」（运行器声明的 actor 工具集），与宿主可见性策略正交：
// 先由 ToolsPolicy 写目录，再按本函数收窄。
func FilterTools(all []chat.ToolSpec, names []string) []chat.ToolSpec {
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

// ── Routing ──────────────────────────────────────────────────────────

type RoutingConfig struct {
	Provider       string
	Model          string
	Protocol       string
	AutoCandidates []string
	ImageFallbacks []chat.ImageFallback
}

type DefaultRouting struct{ cfg RoutingConfig }

func NewRouting(cfg RoutingConfig) *DefaultRouting { return &DefaultRouting{cfg: cfg} }

// ApplyRouting 写 routing section。
//
// Model 的**优先级**：请求已有非空 Model（运行器的 per-step actor 覆盖）优先于策略默认值，
// 不覆盖；策略只补默认。空 Model 保持空（由传输层按 provider 的 DefaultModel 回落）。
// 其余字段（provider / protocol / 候选 / 图像替换）由策略整体写入。
func (r *DefaultRouting) ApplyRouting(_ string, req *chat.StepRequest) error {
	s := req.Routing()
	s.SetProvider(r.cfg.Provider)
	if s.Model() == "" {
		s.SetModel(r.cfg.Model)
	}
	s.SetProtocol(r.cfg.Protocol)
	s.SetAutoCandidates(r.cfg.AutoCandidates)
	s.SetImageFallbacks(r.cfg.ImageFallbacks)
	return nil
}

// ── Params ───────────────────────────────────────────────────────────

type ParamsConfig struct {
	Temperature *float64
	MaxTokens   *int
	TopP        *float64
	Effort      string
	Stop        []string
}

type DefaultParams struct{ cfg ParamsConfig }

func NewParams(cfg ParamsConfig) *DefaultParams { return &DefaultParams{cfg: cfg} }

func (p *DefaultParams) ApplyParams(_ string, req *chat.StepRequest) error {
	s := req.Params()
	s.SetTemperature(p.cfg.Temperature)
	s.SetMaxTokens(p.cfg.MaxTokens)
	s.SetTopP(p.cfg.TopP)
	if p.cfg.Effort != "" {
		s.SetReasoning(&chat.Reasoning{Effort: p.cfg.Effort})
	}
	s.SetStop(p.cfg.Stop)
	return nil
}

// ── Transport ────────────────────────────────────────────────────────

type TransportConfig struct {
	ResponseTimeout time.Duration
	StreamTimeout   time.Duration
	MaxRetries      *int
	RetryBudget     time.Duration
}

type DefaultTransport struct{ cfg TransportConfig }

func NewTransport(cfg TransportConfig) *DefaultTransport { return &DefaultTransport{cfg: cfg} }

func (t *DefaultTransport) ApplyTransport(req *chat.StepRequest) error {
	s := req.Transport()
	s.SetResponseTimeout(t.cfg.ResponseTimeout)
	s.SetStreamTimeout(t.cfg.StreamTimeout)
	s.SetMaxRetries(t.cfg.MaxRetries)
	s.SetRetryBudget(t.cfg.RetryBudget)
	return nil
}

// StepPolicies 是 StepRequest 各 section 的策略组合（宿主构建一次，按顺序应用）。
// 未配置的策略跳过（保留 NewStepRequest 的默认值）。
type StepPolicies struct {
	Tools     chat.ToolResolver
	Routing   chat.RoutingPolicy
	Params    chat.ParamsPolicy
	Transport chat.TransportPolicy
}

// Empty 报告是否没有任何策略（宿主据此走「旧直算」回退路径，逐项等价）。
func (p StepPolicies) Empty() bool {
	return p.Tools == nil && p.Routing == nil && p.Params == nil && p.Transport == nil
}

// Apply 按 prompt → tools → routing → params → transport 的顺序填充；任一失败即返回。
func (p StepPolicies) Apply(sessionID string, req *chat.StepRequest) error {
	if p.Tools != nil {
		if err := p.Tools.ApplyTools(sessionID, req); err != nil {
			return err
		}
	}
	if p.Routing != nil {
		if err := p.Routing.ApplyRouting(sessionID, req); err != nil {
			return err
		}
	}
	if p.Params != nil {
		if err := p.Params.ApplyParams(sessionID, req); err != nil {
			return err
		}
	}
	if p.Transport != nil {
		if err := p.Transport.ApplyTransport(req); err != nil {
			return err
		}
	}
	return nil
}
