// 执行契约中**生产仍在使用**的类型（P4.2 删除 Engine 后保留）。
//
// Engine/Runtime/TurnState（engine.go、turnstate.go、lifecycle.go）已删除；这里只留
// 宿主适配层（主仓 `llm/server`）构造/消费的 Step 请求与终态汇总，避免把执行语义带回本包。
package chat

import "errors"

// ErrMaxSteps 表示 turn 超过最大 step 数（宿主映射 TOOL_LOOP_LIMIT）。
var ErrMaxSteps = errors.New("chat: max steps exceeded")

// StepRequest 是一次 LLM 请求（chat 自有；宿主 adapter 转 router.Request）。
type StepRequest struct {
	InstanceID string
	SessionID  string
	TurnID     string
	Model      string
	Messages   []Message
	Tools      []ToolSpec
}

// TurnResult 是 turn 终态汇总（宿主终态判定 / 落库用）。
type TurnResult struct {
	SessionID string
	TurnID    string
	FinalText string // 完整最终文本
	Messages  []Message
	ToolCalls []ToolCallRecord
	Finish    string // stop | length | error | interrupted
	Usage     Usage
	Frames    int // 插入帧数（历史字段；新运行时恒 0）
}

// ToolCallRecord 是一次工具调用的记录（TurnResult 汇总用）。
type ToolCallRecord struct {
	CallID string
	Name   string
	Result ToolResult
}