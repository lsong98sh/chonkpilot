// Package llmtypes 是 chat / session / llm-server 共享的**纯数据契约仓**（TURNRUN-1 批次 2）。
//
// 约束（2H §3.3）：
//   - 只有 struct + 常量：零方法、零接口、零外部 import（仅 stdlib）；
//   - JSON tag 与搬出前 `chonkpilot-chat` 的定义**逐字节一致**（MQ / 快照 / shadow 都依赖）；
//   - router 的块模型（`Message{Content []Part}` / `Request` / `Event`）与 chat 的运行语义
//     （`Event` / `InboxItem` / `TurnState`）**不收录**。
package llmtypes

import (
	"encoding/json"
	"time"
)

// Message 是一条对话消息（对齐 OpenAI 协议；持久化 / 上游请求共用）。
// 对应 data.ChatMsg（adapter 转换）。
type Message struct {
	ID         string         `json:"id,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	TurnID     string         `json:"turn_id,omitempty"`
	Role       string         `json:"role"` // user / assistant / tool / system
	Kind       string         `json:"kind,omitempty"`
	Content    string         `json:"content"`
	Reasoning  string         `json:"reasoning,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall     `json:"tool_calls,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// ToolCall 是 LLM 请求的工具调用（Arguments 为 JSON 文本）。
// Context 是本次调用的归属（调用方填充，宿主 adapter 转为 gateway.Context）。
type ToolCall struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Arguments string      `json:"arguments"` // JSON 文本（对齐 OpenAI function.arguments）
	Context   CallContext `json:"context,omitempty"`
}

// CallContext 是一次工具调用的归属上下文（对应 gateway.Context，adapter 转换）。
type CallContext struct {
	InstanceID string `json:"instance_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	TurnID     string `json:"turn_id,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Purpose    string `json:"purpose,omitempty"`
	WorkDir    string `json:"work_dir,omitempty"`
	DataDir    string `json:"data_dir,omitempty"`
	TopSession string `json:"top_session,omitempty"`
	Parent     string `json:"parent,omitempty"`
}

// ToolResult 是一次工具调用的结果（跨进程 JSON 亦为此形状）。
type ToolResult struct {
	CallID   string         `json:"tool_call_id"`
	Content  string         `json:"content"`
	IsError  bool           `json:"is_error,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
	Duration time.Duration  `json:"-"`
}

// ToolSpec 是目录中的一个工具（对应 gateway tools/list 单项，adapter 转换）。
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	Server      string          `json:"server,omitempty"`
	Meta        map[string]any  `json:"_meta,omitempty"`
}

// Usage 是一次 step 的 token 用量（无 JSON tag，与搬出前一致）。
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}
