// task 型域工具（tool_result）的**纯语义映射**：入参校验 + 结果文案构造。
//
// 边界：只做「LLM 工具入参 → 内部请求」与「内部状态/计数 → 结果文本」的映射，**不含**任何
// 副作用——任务层读（State / ExecOf）、执行侧取消、message 表读仍由宿主完成。
// 文案 / 错误位必须与搬出前 `src/lib/llm/server/tool_task.go` 逐字节等价。
//
// 2026-11-04：`tool_stop` 已删除（`task_stop` 为唯一停止入口）；本文件仅保留 tool_result。
package session

import "fmt"

// ToolResultRequest 是 tool_result 的入参（校验后）。
type ToolResultRequest struct {
	ID string
	// TimeoutSec 等待秒数（0 = 立即查询一次；调用方据此换算 deadline）。
	TimeoutSec float64
}

// ParseToolResultArgs 校验 tool_result 入参：id 必填；timeout 缺省 30s，<=0 收敛为 0
// （= 立即查询一次，不取消被查询任务）。
func ParseToolResultArgs(args map[string]any) (ToolResultRequest, string, bool) {
	id, _ := args["id"].(string)
	if id == "" {
		return ToolResultRequest{}, "错误: id 必填", true
	}
	timeout := 30.0
	if v, ok := args["timeout"].(float64); ok {
		timeout = v
	}
	if timeout <= 0 {
		timeout = 0 // 0/负 → 立即查询一次
	}
	return ToolResultRequest{ID: id, TimeoutSec: timeout}, "", false
}

// ToolResultCancelledText 查询执行体被取消时的返回文本（isErr=false；被查询任务本身未受影响）。
func ToolResultCancelledText(id string) string {
	return fmt.Sprintf("已取消: 任务 %s 查询中止（gateway 执行侧取消；被查询任务本身未受影响，可重新调用 tool_result）", id)
}

// ToolResultRunningText 等待超时仍在运行时的返回文本（isErr=false；不取消任务）。
// partial 可选（首个非空项 = 已产出的部分输出）：任务仍在运行时把已产出的内容一并发回，
// 使模型不必再猜进度（2026-11-04 task_status / tool_result 统一口径）。
func ToolResultRunningText(id string, timeoutSec float64, partial ...string) string {
	text := fmt.Sprintf("任务尚未结束：%s 仍在运行（已等待 %.0fs）。可再次调用 tool_result(id=%q, timeout=更长秒数) 继续等待", id, timeoutSec, id)
	if len(partial) > 0 && partial[0] != "" {
		text += "\n\n已产出（部分）：\n" + partial[0]
	}
	return text
}

// ToolResultNotFoundText 未找到任务时的返回文本（isErr=true）。
func ToolResultNotFoundText(id string) string {
	return "错误: 未找到任务 " + id
}

// AsyncResultUnavailableText = 层判终态但 message 表无该调用的结果行（明确文案，不静默返回空）。
const AsyncResultUnavailableText = "异步结果已不可用（任务已终态，但 message 表无该调用的结果行）"

// TaskNodeResultText 由**已终态**节点给出查询结果：(文本, 状态, 是否命中)。
// 非终态 / 节点为空 → ok=false（调用方继续按层状态与 message 表判定）。
func TaskNodeResultText(n *TaskNode) (text, state string, ok bool) {
	if n == nil {
		return "", "", false
	}
	switch n.State {
	case TaskStateDone:
		return n.ResultSummary, "done", true
	case TaskStateError:
		return "任务失败: " + n.Error, "error", true
	case TaskStateCancelled:
		return "任务已取消: " + n.Error, "cancelled", true
	}
	return "", "", false
}
