// 能力矩阵（LR-1 类型；LR-7 的声明式降级消费本结构）。
package canon

// Caps 是一个协议 / provider 的能力声明（false = 不支持，适配器据此降级或明确报错）。
//
// 字段收口：只保留**有读取者**的声明 —— `Tools` / `Images` / `Reasoning` / `ReasoningEffort` /
// `TopP`（`adaptor.Degrade`）与 `UsageInStream`（请求编码是否下发 `stream_options`）。
// 旧字段 `ToolChoice` / `ParallelToolCalls` / `MaxTokensRequired` / `SystemRole` 与 canonical
// `Request` 无对应关系、全仓零读取者，已删除以免能力矩阵与实际行为漂移。
type Caps struct {
	Stream          bool // 流式输出（协议契约：本 Router 只提供流式 Call）
	Tools           bool // 工具调用
	Reasoning       bool // 思考链（reasoning / thinking）
	ReasoningEffort bool // 思考强度档位
	Images          bool // 图片（多模态输入）
	TopP            bool // top_p 参数
	UsageInStream   bool // 流内 usage
}

// 内置协议的**唯一能力表**（适配器 `Caps()` 与 `Router.Capabilities` 均从此取值）。
//
// 三协议（openai / responses / anthropic）对 canonical `Request` 的能力等价：均支持流式、工具、
// 思考与档位、图片、top_p、流内 usage。协议间的请求形状差异由各适配器编码吸收，不进入 Caps。
var streamingCaps = Caps{
	Stream:          true,
	Tools:           true,
	Reasoning:       true,
	ReasoningEffort: true,
	Images:          true,
	TopP:            true,
	UsageInStream:   true,
}

// CapsFor 返回内置协议的能力矩阵；未知协议 → 零值（调用方不得据此静默回落）。
func CapsFor(protocol string) Caps {
	switch protocol {
	case ProtocolOpenAI, ProtocolResponses, ProtocolAnthropic:
		return streamingCaps
	case ProtocolEcho:
		return Caps{Stream: true}
	default:
		return Caps{}
	}
}
