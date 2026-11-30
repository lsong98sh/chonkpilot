// ChatContext：chat 级聚合读模型（多个参与者的 session），是策略的输入。
//
// 它不是 Go 的 context.Context；Go ctx 由 Chat 持有（取消/超时），不经本类型传递。
package chat

// ChatContext 是 chat 的只读聚合视图。策略不得直接修改它；写操作归 kernel/store。
type ChatContext struct {
	ChatID   string
	Sessions map[string]*SessionContext // sessionID -> 该参与者的上下文
}

// SessionContext 是一个参与者在 chat 内的上下文（只读视图）。
type SessionContext struct {
	SessionID string
	Agent     AgentProfile
	Turns     []TurnContext
	Messages  []Message
	Summary   string // 压缩摘要（Compactor 写 store，视图读）
}

// AgentProfile 是 agent 的能力声明（工具归属 agent，不属于 chat）。
type AgentProfile struct {
	Name     string
	Tools    []string // 专属工具
	HotTools bool     // 是否叠加 common/hot 工具
}

// TurnContext 是一轮在 chat 视图中的只读投影。
type TurnContext struct {
	TurnID   string
	Status   string
	Messages []Message
}

// ContextPolicy 组装一次调用的 prompt（system/messages/tools/files）。
// 实现按 chat 构造（持有 ChatContext/store）；只写 StepRequest 的 prompt section。
type ContextPolicy interface {
	ApplyContext(sessionID string, req *StepRequest) error
}

// Compactor 压缩指定 session（写 store）；不返回 context、不知道存储位置。
type Compactor interface {
	Compress(sessionID string) error
}

// ToolResolver 按 session 绑定的 agent 解析工具（归属 agent，写入 prompt.Tools）。
type ToolResolver interface {
	ApplyTools(sessionID string, req *StepRequest) error
}

// RoutingPolicy 解析 provider/model/协议/候选（只写 routing section）。
type RoutingPolicy interface {
	ApplyRouting(sessionID string, req *StepRequest) error
}

// ParamsPolicy 解析采样/生成参数（只写 params section）。
type ParamsPolicy interface {
	ApplyParams(sessionID string, req *StepRequest) error
}

// TransportPolicy 解析超时/重试（只写 transport section）。
type TransportPolicy interface {
	ApplyTransport(req *StepRequest) error
}
