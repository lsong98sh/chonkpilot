// StepRequest 的默认构造、section 视图与校验。
//
// 目标：策略只写自己的 section；未写 = 保留默认。宿主/内核只持有一个 *StepRequest。
package chat

import (
	"errors"
	"strconv"
	"time"
)

// FileRef 是一次调用携带的文件引用（URL 或本地路径由适配器解释）。
type FileRef struct {
	Name     string
	URL      string
	MimeType string
}

// ImageFallback 是 auto 模式图像感知的替换候选（最小投影）。
type ImageFallback struct {
	Name  string
	Model string
}

// Reasoning 是思考强度（nil = 不下发）。
type Reasoning struct {
	Effort string
}

// NewStepRequest 返回带确定性默认值的请求（空切片非 nil）。
func NewStepRequest() *StepRequest {
	return &StepRequest{
		Messages:       []Message{},
		Tools:          []ToolSpec{},
		Files:          []FileRef{},
		AutoCandidates: []string{},
		ImageFallbacks: []ImageFallback{},
		Stop:           []string{},
		Metadata:       map[string]any{},
	}
}

// Validate 校验发往 LLM 前必须成立的字段；缺失即明确失败，不把半成品下发。
func (r *StepRequest) Validate() error {
	if r == nil {
		return errors.New("chat: nil StepRequest")
	}
	if r.Model == "" {
		return errors.New("chat: StepRequest.Model is required")
	}
	if len(r.Messages) == 0 {
		return errors.New("chat: StepRequest.Messages is empty")
	}
	for i, t := range r.Tools {
		if t.Name == "" {
			return errors.New("chat: StepRequest.Tools[" + strconv.Itoa(i) + "].Name is empty")
		}
	}
	return nil
}

// ── section 视图（编译期写边界：只暴露本 section 字段） ──────────────

type PromptSection struct{ req *StepRequest }

func (r *StepRequest) Prompt() PromptSection { return PromptSection{req: r} }

func (s PromptSection) SystemPrompt() string          { return s.req.SystemPrompt }
func (s PromptSection) SetSystemPrompt(v string)      { s.req.SystemPrompt = v }
func (s PromptSection) Messages() []Message           { return s.req.Messages }
func (s PromptSection) SetMessages(v []Message)       { s.req.Messages = v }
func (s PromptSection) Tools() []ToolSpec             { return s.req.Tools }
func (s PromptSection) SetTools(v []ToolSpec)         { s.req.Tools = v }
func (s PromptSection) Files() []FileRef              { return s.req.Files }
func (s PromptSection) SetFiles(v []FileRef)          { s.req.Files = v }

type RoutingSection struct{ req *StepRequest }

func (r *StepRequest) Routing() RoutingSection { return RoutingSection{req: r} }

func (s RoutingSection) Provider() string                  { return s.req.Provider }
func (s RoutingSection) SetProvider(v string)              { s.req.Provider = v }
func (s RoutingSection) Model() string                     { return s.req.Model }
func (s RoutingSection) SetModel(v string)                 { s.req.Model = v }
func (s RoutingSection) Protocol() string                  { return s.req.Protocol }
func (s RoutingSection) SetProtocol(v string)              { s.req.Protocol = v }
func (s RoutingSection) AutoCandidates() []string          { return s.req.AutoCandidates }
func (s RoutingSection) SetAutoCandidates(v []string)      { s.req.AutoCandidates = v }
func (s RoutingSection) ImageFallbacks() []ImageFallback   { return s.req.ImageFallbacks }
func (s RoutingSection) SetImageFallbacks(v []ImageFallback) { s.req.ImageFallbacks = v }

type ParamsSection struct{ req *StepRequest }

func (r *StepRequest) Params() ParamsSection { return ParamsSection{req: r} }

func (s ParamsSection) Temperature() *float64       { return s.req.Temperature }
func (s ParamsSection) SetTemperature(v *float64)   { s.req.Temperature = v }
func (s ParamsSection) MaxTokens() *int             { return s.req.MaxTokens }
func (s ParamsSection) SetMaxTokens(v *int)         { s.req.MaxTokens = v }
func (s ParamsSection) TopP() *float64              { return s.req.TopP }
func (s ParamsSection) SetTopP(v *float64)          { s.req.TopP = v }
func (s ParamsSection) Reasoning() *Reasoning       { return s.req.Reasoning }
func (s ParamsSection) SetReasoning(v *Reasoning)   { s.req.Reasoning = v }
func (s ParamsSection) Stop() []string              { return s.req.Stop }
func (s ParamsSection) SetStop(v []string)          { s.req.Stop = v }

type TransportSection struct{ req *StepRequest }

func (r *StepRequest) Transport() TransportSection { return TransportSection{req: r} }

func (s TransportSection) ResponseTimeout() time.Duration     { return s.req.ResponseTimeout }
func (s TransportSection) SetResponseTimeout(v time.Duration) { s.req.ResponseTimeout = v }
func (s TransportSection) StreamTimeout() time.Duration       { return s.req.StreamTimeout }
func (s TransportSection) SetStreamTimeout(v time.Duration)   { s.req.StreamTimeout = v }
func (s TransportSection) MaxRetries() *int                   { return s.req.MaxRetries }
func (s TransportSection) SetMaxRetries(v *int)               { s.req.MaxRetries = v }
func (s TransportSection) RetryBudget() time.Duration         { return s.req.RetryBudget }
func (s TransportSection) SetRetryBudget(v time.Duration)     { s.req.RetryBudget = v }
