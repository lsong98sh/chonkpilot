// Package runner 是轮次运行器的**运行态与契约基座**（TURNRUN-1 批次 5，2H §3.1）。
//
// 归属（本包）：
//   - 运行态注册表键与容器：`turns` / `busy` / `asks`（进程内单例，按 instance 隔离）；
//   - 轮次契约类型：`Input` / `TurnRequest` / `Hooks` / `TurnExecutor`（宿主实现端口）；
//   - 轮次生命周期：`Lifecycle`（创建 / 关闭 / 唯一终态）与终态后续轮动作（`DecideFollowUp`）；
//   - 帧栈与插话相位：`Frame` / `Frames`（当前帧是否 open = 续轮 / 关帧判据）；
//   - 自动续写参数推导（`ContinueConfig` → `AutoContinue`）与终态映射（`DecideTerminal`）。
//
// 不归属：帧执行与 step 循环（chat）、MQ / data / gateway 搬运（llm/server 适配器）。
// 依赖白名单 = 标准库 + 本模块 + `chonkpilot-llm-types`。
package runner

import (
	"context"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
)

// Key 组合运行态键：`<instance_id>\x00<id>`（instance 为空 → 原键，兼容旧语义）。
// instance_id 与 id（turn/session/ask）都不会含 NUL → 用作分隔符无歧义。
func Key(instanceID, id string) string {
	if instanceID == "" {
		return id
	}
	return instanceID + "\x00" + id
}

// Registry 是运行态注册表（turns / busy / asks 共用）：键 = Key(instance, id)。
//
// 刻意声明为 map 别名：既有索引 / 遍历 / len 语义不变，迁移期零行为变更；
// 需要封装的访问一律走本包方法，禁止在调用方新增裸 map 操作。
type Registry[T any] map[string]T

// NewRegistry 返回已初始化的注册表。
func NewRegistry[T any]() Registry[T] { return make(Registry[T]) }

// Get 按键取值。
func (r Registry[T]) Get(key string) (T, bool) {
	v, ok := r[key]
	return v, ok
}

// Put 按键登记（覆盖）。
func (r Registry[T]) Put(key string, v T) { r[key] = v }

// Take 取走并注销（返回 (值, 是否命中)）。
func (r Registry[T]) Take(key string) (T, bool) {
	v, ok := r[key]
	if ok {
		delete(r, key)
	}
	return v, ok
}

// Delete 按键注销。
func (r Registry[T]) Delete(key string) { delete(r, key) }

// Len 返回登记数。
func (r Registry[T]) Len() int { return len(r) }

// InputKind 是轮内输入类别（server 只搬运，不判类型）。
type InputKind string

const (
	// InputInsert = 立即插入当前轮的输入。
	InputInsert InputKind = "insert"
	// InputToolResult = 工具回执。
	InputToolResult InputKind = "tool_result"
	// InputNextTurn = 下一轮输入。
	InputNextTurn InputKind = "next_turn"
)

// Input 是宿主投递的轮内输入。
type Input struct {
	ID      string
	Kind    InputKind
	Content string
	Result  *llmtypes.ToolResult // 仅 InputToolResult
}

// TurnRequest 是一轮的全部入参（身份 + 本轮快照）。
type TurnRequest struct {
	InstanceID string
	SessionID  string
	TurnID     string
	// Spec / Config / ToolList 为**轮开始时快照**（session 自持纯数据；
	// 具体类型随批次 5 迁移在后续落地，先以原始值承载）。
	SystemPrompt string
	Messages     []llmtypes.Message
	Tools        []llmtypes.ToolSpec
	First        *Input // 可空：首输入已由宿主落库时用 Kick 触发
}

// Hooks 是 runner 需要的外部能力（全部由 server 实现）。
type Hooks struct {
	Store  TurnStore
	Events EventSink
	Tools  ToolInvoker
	Inbox  <-chan Input
}

// TurnStore 是落库 / inbox 同事务消费端口（方法清单按批次 5 实施逐步收敛）。
type TurnStore interface {
	// SaveMessage 落一条消息（role 由消息自带）。
	SaveMessage(ctx context.Context, instanceID, sessionID, turnID string, msg llmtypes.Message) error
}

// EventSink 是领域事件端口（server 映射为 61 主题）。
type EventSink interface {
	Emit(ctx context.Context, ev any) error
}

// ToolInvoker 是工具派发端口。
type ToolInvoker interface {
	Call(ctx context.Context, instanceID, sessionID, turnID string, call llmtypes.ToolCall) (llmtypes.ToolResult, error)
}

// TurnResult 是一轮的终态（由执行端口返回；与 chat 的结果逐字段对应）。
type TurnResult struct {
	Finish string           // stop / length / canceled / ...
	Text   string           // 终态文本（可空）
	Usage  llmtypes.Usage   // 本轮用量
}

// TurnExecutor 是执行端口（server 实现；唯一 import chat 的地方）。
type TurnExecutor interface {
	RunTurn(ctx context.Context, req TurnRequest, h Hooks) (TurnResult, error)
}
