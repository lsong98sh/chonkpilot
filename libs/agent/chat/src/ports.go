// 端口（MOD-1 §3.1）：P4.2 删除 Engine 执行内核后，只保留生产适配层仍在用的端口。
//
// 已随 Engine 删除：ContextProvider / TurnStore / Inbox / Clock / EventSink / Lifecycle。
// 新运行时的对应能力在 `agent.Chat`（ContextBuilder / Store / Inbox / Clock / 事件订阅）。
package chat

import (
	"context"
	"time"
)

// LLMClient 是单次 LLM step 端口（chat 与 router 的唯一接触面）。
// 报文级重试 / 超时 / 协议解析归 router；宿主只消费 StepEvent。
type LLMClient interface {
	Step(ctx context.Context, req StepRequest, opts StepOptions) (<-chan StepEvent, error)
}

// StepOptions 是单次 step 的传输层选项（报文级重试）。
type StepOptions struct {
	MaxRetries  *int                                  // nil = 宿主默认；&0 = 不重试；&n = n 次
	RetryBudget time.Duration                         // 0 = 宿主默认；<0 = 关闭预算
	OnRetry     func(attempt int, wait time.Duration) // 非阻塞上报（宿主转 llm-retry）
}

// ToolInvoker 是工具执行端口（同步 / 异步策略由宿主消化）。
type ToolInvoker interface {
	Dispatch(ctx context.Context, call ToolCall) (ToolOutcome, error)
	Cancel(ctx context.Context, instanceID, opID string) (bool, error)
	Detach(ctx context.Context, instanceID, opID string) (string, error)
}

// ToolOutcome 是一次 Dispatch 的结果：Pending=true 表示稍后由宿主回填。
type ToolOutcome struct {
	Pending bool
	// Denied 表示策略在派发前拒绝（工具实现未执行）；与 Pending 互斥。
	Denied bool
	Result ToolResult // Pending=false 时有效
}

// ToolCatalog 是目录视图（服务列表 / 工具列表；gateway 类型由宿主转换）。
type ToolCatalog interface {
	Servers(ctx context.Context, instanceID string) ([]ServerInfo, error)
	Tools(ctx context.Context, instanceID string) ([]ToolSpec, error)
}