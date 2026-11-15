// Package session 是「上下文组装 + 压缩 + 任务树」的纯 lib 组件（SESSION-1 阶段二）。
//
// 定位（依赖反置）：本包**不**感知 MQ / DB / 配置文件 / LLM 客户端——所有取数点都由宿主
// （`src/lib/llm/server`）经 `ports.go` 的端口实现；本包只做纯计算：
//
//   - turn 切分 / 轮 id 映射 / 三段边界（`turns.go`）；
//   - 投影（旧三段 / 四步策略的 2.1 全量、2.2 简化；当前轮恒完整）与 reasoning 协议规则（`project.go`）；
//   - token 统计（固定开销 + 历史 + 当前轮；口径 = 字符数 / 2，`tokens.go`）；
//   - 压缩 payload 构造 / CAS 判定 / 摘要消息与快照构造（`compress.go`）；
//   - `Composer`：把上述步骤按既有顺序串起来（`compose.go`）；
//   - 任务树（建节点 / 追加 / 状态推进 / 取消级联 / 终态收敛 / 进度 / 展示映射，`tasks.go`）
//     与 `task_*` 工具的入参校验 / 结果构造（`task_tools.go`）。
//
// 行为必须与搬出前在 `src/lib/llm/server` 内的实现**逐字节等价**（system 位置、消息顺序、
// 指引顺序、reasoning 清理、tool 消息处理）。
package session

import (
	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
)

// Message 是组装 / 压缩处理的消息类型。
//
// TURNRUN-1 批次 2：契约类型定义迁入共享纯数据仓 `chonkpilot-llm-types`，此处为**别名**
// （不是新结构，JSON tag 逐字节同一；组件与宿主之间零转换）。
type Message = llmtypes.Message

// ToolCall 是工具调用（`llmtypes.ToolCall` 别名，同上）。
type ToolCall = llmtypes.ToolCall

// Context 是本组件产出的「已拼好的本轮上下文」（§2 决策 1：session 自定义 Context，
// 由宿主 server 做边界转换 → `chat.Context`）。
//
// 字段与 `chat.Context` 一致（SystemPrompt + Messages），保证转换是纯搬运。
type Context struct {
	SystemPrompt string    // 全局 / 目录 / 场景 / agent / 注入层（宿主拼装）
	Messages     []Message // 已压缩的历史（快照 + 最近 N 轮）
}

// Assembly 是一次 LLM 请求的组装结果。
type Assembly struct {
	// Context 发给 LLM 的全部内容（SystemPrompt + Messages）。
	Context Context
	// LastTurnID 最后一个「被完整纳入」的 turn id —— 压缩回填锚点（不含当前进行中的 turn）。
	LastTurnID string
	// Zones 三段边界（旧三段投影口径；四步策略下仅作诊断 / 兼容）。
	Zones ZoneIDs
	// Usage 固定开销 + 历史 + 当前轮（本次请求总输入，阈值判定用）。
	Usage TokenUsage
}

// ZoneIDs 是三段上下文的**轮次边界**（升序：摘要区 < 简化区 < 完整区）：
//
//	完整区 = [FullFrom, …]（原文）；
//	简化区 = [BriefFrom, FullFrom)（仅 text 投影）；
//	摘要区 = 更早（已压缩为摘要）。
//
// 空串 = 该段为空 / 无法定位（如首轮：无历史轮）。
type ZoneIDs struct {
	FullFrom   string // 完整区起点 turn id
	BriefFrom  string // 简化区起点 turn id
	LastTurnID string // 最后一个纳入消息的已完成轮 id（= Assembly.LastTurnID）
}

// TokenUsage 是组装结果的 token 估算（口径 = `data.EstimateTokens*`：字符数 / 2）。
//
// 阈值判定对象 = **本次请求总输入**（Total）：固定开销 + 历史（含前导 system 摘要）+ 当前轮已落库消息。
type TokenUsage struct {
	Fixed   int // 系统提示词 + 两条指引 + 工具 schema
	History int // 历史消息 + 前导 system（不含当前进行中的 turn 轮次）
	Current int // 当前进行中的 turn 已落库消息
	Total   int // Fixed + History + Current（本次请求总输入估算）
}

// TurnToken 是一轮的**预存** token（`data-session-context` 的 turn_tokens 伴随数组元素）。
// Full / Brief 为 nil = 该轮无预存值（判定时回退实时估算，见 `data.ResolveStoredTokens`）。
type TurnToken struct {
	TurnID string
	Full   *int
	Brief  *int
}

// ToolSchema 是工具定义的**最小投影**（token 估算用；口径字段与宿主工具定义一致）。
type ToolSchema struct {
	Name        string
	Description string
	Parameters  any
}

// History 是组装所需的历史取数结果（宿主一次取齐）。
type History struct {
	// Messages 会话历史（快照前缀 + 未压缩轮；不含当前进行中的 turn），升序。
	Messages []Message
	// TurnTokens 会话各轮预存 token（排除当前轮，升序、可短可长）。
	TurnTokens []TurnToken
	// TurnMessages 当前进行中的 turn 已落库消息（升序）。
	TurnMessages []Message
}

// Result 是一次组装的结果（`Assembly` + 压缩回填所需的**内部明细**）。
//   - turnMsgs 与三段分组一一对应（升序）；
//   - histTurns = 前多少轮属于**历史**（不含当前进行中的 turn）；
//   - retainFrom = 压缩保留段起点（分组下标；< 0 = 无保留段）。
type Result struct {
	Assembly
	// Err 是组装/压缩阶段的**硬错误**（如四步策略 2.4：压缩后仍超阈值）。
	// 非 nil 时调用方必须走错误终态，不得静默截断或继续请求。
	Err        error
	turnMsgs   [][]Message
	histTurns  int
	retainFrom int
}

// HistTurns 返回属于历史（不含当前进行中的 turn）的轮数（诊断 / 测试用）。
func (r Result) HistTurns() int { return r.histTurns }

// RetainFrom 返回压缩保留段起点（分组下标；< 0 = 无保留段；诊断 / 测试用）。
func (r Result) RetainFrom() int { return r.retainFrom }

// RetainedMessages 返回压缩保留段消息（简化区 + 完整区中的**历史轮**；当前轮不参与）。
func (r Result) RetainedMessages() []Message {
	if r.retainFrom < 0 || r.retainFrom >= r.histTurns {
		return nil
	}
	var out []Message
	for _, t := range r.turnMsgs[r.retainFrom:r.histTurns] {
		out = append(out, t...)
	}
	return out
}
