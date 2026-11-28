package runner

import (
	"strings"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
)

// TerminalAction 是轮次终态判定的动作类别（纯决策，不含任何 IO）。
type TerminalAction string

const (
	// TerminalSilent = 不产生新终态：本轮已取消 / 引擎自身已发终态（取消路径负责广播）。
	TerminalSilent TerminalAction = "silent"
	// TerminalError = 收口为 error 终态。
	TerminalError TerminalAction = "error"
	// TerminalIncomplete = 收口为 incomplete 终态（finish=length 且未续写/续写结束）。
	TerminalIncomplete TerminalAction = "incomplete"
	// TerminalComplete = 收口为 complete 终态。
	TerminalComplete TerminalAction = "complete"
)

// TerminalInput 是终态判定的输入。**全部为纯数据**：错误分类（是否超步数、是否可重试）
// 由宿主（llm/server）用自身依赖判定后填平，runner 不 import chat / LLM 实现。
type TerminalInput struct {
	Failed       bool   // 引擎返回错误
	Canceled     bool   // 本轮上下文已取消
	MaxSteps     bool   // Failed 且错误 = 工具调用次数超限
	Retryable    bool   // Failed 且错误可重试（宿主按 LLMError 分类判定）
	Finish       string // 引擎 finish 原因（空 = stop 口径）
	Text         string // 本轮终态文本
	AutoContinue bool   // 本轮自动续写是否开启
}

// TerminalDecision 是终态判定结果（宿主据此发 llm-complete / 中断提示并关轮）。
type TerminalDecision struct {
	Action  TerminalAction
	Status  llmtypes.TurnStatus // complete / incomplete / error（Silent 时为空）
	Finish  string              // 透传给 llm-complete 的 finish_reason
	Code    string              // error 终态的 code
	Message string              // error 终态的固定文案（可空 = 宿主按上下文补）
	// Retryable / WithRetryableField：error 终态是否携带 retryable 字段及其取值。
	// 61 口径：该字段**可选**，nil 表示不带；正常完成 / 取消不带。
	Retryable          bool
	WithRetryableField bool
	// NotifyInterrupted = 需由宿主补发中断提示（incomplete 且自动续写关闭且有文本；
	// 引擎仅在续写开启时自发该事件）。
	NotifyInterrupted bool
}

// DecideTerminal 把「引擎结果 + 错误分类」映射为唯一终态决策（2H §3.1 终态映射下沉）。
//
// 口径与迁移前 `llm/server` 的 engineFinish 逐项一致：
//   - 取消（上下文已取消 / finish=canceled）→ Silent（终态已由取消路径广播）；
//   - 错误：超步数 → error/TOOL_LOOP_LIMIT；其余 → error/LLM_REQUEST_FAILED（retryable 如实透传）；
//   - 空回复（stop 但无正文）→ error/EMPTY_REPLY；
//   - finish=length → incomplete（自动续写关闭且有文本时才补发中断提示）；
//   - 其余 → complete。
func DecideTerminal(in TerminalInput) TerminalDecision {
	if in.Failed {
		if in.Canceled {
			return TerminalDecision{Action: TerminalSilent}
		}
		if in.MaxSteps {
			return TerminalDecision{
				Action: TerminalError, Status: llmtypes.TurnStatusError, Code: "TOOL_LOOP_LIMIT",
				Message: "工具调用次数超限", WithRetryableField: true, Retryable: false,
			}
		}
		return TerminalDecision{
			Action: TerminalError, Status: llmtypes.TurnStatusError, Code: "LLM_REQUEST_FAILED",
			WithRetryableField: true, Retryable: in.Retryable,
		}
	}
	if in.Canceled {
		return TerminalDecision{Action: TerminalSilent}
	}
	finish := in.Finish
	if finish == "" {
		finish = "stop"
	}
	if finish == "canceled" {
		return TerminalDecision{Action: TerminalSilent}
	}
	// 空回复（stop 但无内容）：不落库，直接 error 终态（提示 + 手动继续，不静默续写）。
	if strings.TrimSpace(in.Text) == "" && finish != "length" {
		return TerminalDecision{
			Action: TerminalError, Status: llmtypes.TurnStatusError, Code: "EMPTY_REPLY",
			Message: "LLM 返回空回复", WithRetryableField: true, Retryable: false,
		}
	}
	if finish == "length" {
		return TerminalDecision{
			Action: TerminalIncomplete, Status: llmtypes.TurnStatusIncomplete, Finish: finish,
			NotifyInterrupted: !in.AutoContinue && in.Text != "",
		}
	}
	return TerminalDecision{Action: TerminalComplete, Status: llmtypes.TurnStatusComplete, Finish: finish}
}
