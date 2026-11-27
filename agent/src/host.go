package agent

import (
	"errors"
	"fmt"
	"sort"
)

// 宿主桥接面：宿主（server / gateway 适配层）只持有 taskID / askID，
// 不持有 Chat 句柄。以下方法按 ID 跨 Chat 定位后转发到对应 Chat 命令，
// 保持与 Chat API 相同的语义（Receipt 同步返回“已入队”；loop 内的拒绝
// 通过事件回传；唯一例外是终态任务，下面按 ID 预检并直接拒绝）。
//
// 注意：不要在 a.mu 内调用 Chat 命令（命令进 mailbox，可能阻塞），
// 因此所有定位都是「锁内复制句柄 → 释放锁 → 逐个 Snapshot 查找」。
var (
	ErrTaskNotFound = errors.New("agent: task not found")
	ErrTaskSettled  = errors.New("agent: task already settled")
	ErrAskNotFound  = errors.New("agent: ask not found")

	// errTaskUnbound 表示任务存在但从未绑定到上报它的 Turn / 工具调用，
	// 无法路由工具回执（正常任务在 TurnUpdateTask 时必定带 TurnID 与 CallID）。
	errTaskUnbound = errors.New("agent: task is not bound to a turn/tool call")
)

// terminalTaskStatus 返回任务是否已进入终态（终态不可再接收结果或取消）。
func terminalTaskStatus(st TaskStatus) bool {
	switch st {
	case TaskDone, TaskError, TaskCancelled, TaskDetached:
		return true
	default:
		return false
	}
}

// chatHandles 复制当前 Chat 句柄（按 ID 排序保证定位结果确定）。
// 返回后调用方不再持有 a.mu，可安全调用 Snapshot（只读原子快照）。
func (a *Agent) chatHandles() []*Chat {
	a.mu.RLock()
	out := make([]*Chat, 0, len(a.chats))
	for _, c := range a.chats {
		out = append(out, c)
	}
	a.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// locateTask 返回任务快照、所属 Chat 句柄与是否命中。已删除/停止的 Chat
// （closedFlag）不参与定位：其中的任务无法再接收命令，按“未命中”处理。
func (a *Agent) locateTask(taskID string) (TaskState, *Chat, bool) {
	if taskID == "" {
		return TaskState{}, nil, false
	}
	for _, c := range a.chatHandles() {
		if c.closedFlag.Load() {
			continue
		}
		for _, t := range c.Snapshot().Tasks {
			if t.ID == taskID {
				return t, c, true
			}
		}
	}
	return TaskState{}, nil, false
}

// locateAsk 语义同 locateTask。
func (a *Agent) locateAsk(askID string) (AskState, *Chat, bool) {
	if askID == "" {
		return AskState{}, nil, false
	}
	for _, c := range a.chatHandles() {
		if c.closedFlag.Load() {
			continue
		}
		for _, ask := range c.Snapshot().Asks {
			if ask.ID == askID {
				return ask, c, true
			}
		}
	}
	return AskState{}, nil, false
}

// FindTask 按 taskID 定位任务（跨 Chat），返回快照副本与所属 ChatID。
func (a *Agent) FindTask(taskID string) (TaskState, string, bool) {
	task, c, ok := a.locateTask(taskID)
	if !ok {
		return TaskState{}, "", false
	}
	return task, c.id, true
}

// FindAsk 按 askID 定位 Ask（跨 Chat），返回快照副本与所属 ChatID。
func (a *Agent) FindAsk(askID string) (AskState, string, bool) {
	ask, c, ok := a.locateAsk(askID)
	if !ok {
		return AskState{}, "", false
	}
	return ask, c.id, true
}

// SubmitTaskResult 把异步任务结果投递给等待该任务的 Turn（task_done 入口）。
//
// 路由要求任务已绑定 TurnID 与 CallID；任务终态（done/error/cancelled/detached）
// 后重复提交返回 ErrTaskSettled（幂等，宿主无需重试）。未命中返回 ErrTaskNotFound。
func (a *Agent) SubmitTaskResult(taskID, content string, isError bool) (Receipt, error) {
	task, c, ok := a.locateTask(taskID)
	if !ok {
		return Receipt{}, ErrTaskNotFound
	}
	if terminalTaskStatus(task.Status) {
		return Receipt{}, ErrTaskSettled
	}
	if task.TurnID == "" || task.CallID == "" {
		return Receipt{}, fmt.Errorf("%w: task=%s turn=%q call=%q", errTaskUnbound, taskID, task.TurnID, task.CallID)
	}
	return c.SubmitToolResult(task.TurnID, task.CallID, content, isError)
}

// CancelTask 取消任务并把 cancelled 结果投给等待中的 Turn。
//
// 终态任务的重复取消选择「幂等拒绝」而非返回 ErrTaskSettled：
// 与 Chat.TaskCancel 在 loop 内的拒绝形状保持一致（Accepted=false + CodeInvalid），
// 调用方可以安全地重复调用。未命中返回 ErrTaskNotFound。
//
// 注：“已入队”不等于“已取消”——快照预检与 loop 处理之间仍可能收到 gateway 终态回报，
// 此时 loop 内的 TaskCancel 会以 Accepted=false 拒绝，属预期幂等行为。
func (a *Agent) CancelTask(taskID string) (Receipt, error) {
	task, c, ok := a.locateTask(taskID)
	if !ok {
		return Receipt{}, ErrTaskNotFound
	}
	if terminalTaskStatus(task.Status) {
		return Receipt{Accepted: false, Code: CodeInvalid, Reason: "task already terminal"}, nil
	}
	return c.TaskCancel(taskID)
}

// AnswerAsk 回答一个 pending Ask；只有 pending 才转发。
// 已 resolved（answered/expired/cancelled）→ 幂等拒绝（Accepted=false + CodeInvalid），
// 与 Chat.AskAnswer 的 loop 内拒绝一致；未命中返回 ErrAskNotFound。
func (a *Agent) AnswerAsk(askID, text string) (Receipt, error) {
	ask, c, ok := a.locateAsk(askID)
	if !ok {
		return Receipt{}, ErrAskNotFound
	}
	if ask.Status != AskPending {
		return Receipt{Accepted: false, Code: CodeInvalid, Reason: "ask already resolved"}, nil
	}
	return c.AskAnswer(askID, text)
}

// CancelAsk 取消一个 pending Ask；语义同 AnswerAsk。
func (a *Agent) CancelAsk(askID string) (Receipt, error) {
	ask, c, ok := a.locateAsk(askID)
	if !ok {
		return Receipt{}, ErrAskNotFound
	}
	if ask.Status != AskPending {
		return Receipt{Accepted: false, Code: CodeInvalid, Reason: "ask already resolved"}, nil
	}
	return c.AskCancel(askID)
}
