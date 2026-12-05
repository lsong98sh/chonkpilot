// Package flowtest 提供 dummy Action 与测试辅助，用于验证 flow 内核语义。
package flowtest

import (
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

// Action 是可脚本化的 dummy Handler（同时实现 CancelHandler）。
type Action struct {
	Name     string
	Fn       func(*flow.ExecCtx) (flow.Outcome, error)
	CancelFn func(*flow.ExecCtx) (flow.Outcome, bool)

	Calls   int
	Cancels int
}

func (a *Action) Execute(ctx *flow.ExecCtx) (flow.Outcome, error) {
	a.Calls++
	if a.Fn == nil {
		return OK(nil), nil
	}
	return a.Fn(ctx)
}

func (a *Action) Cancel(ctx *flow.ExecCtx) (flow.Outcome, bool) {
	a.Cancels++
	if a.CancelFn == nil {
		return flow.Outcome{}, false
	}
	return a.CancelFn(ctx)
}

// OK 构造成功结果。
func OK(v any) flow.Outcome { return flow.Outcome{Result: &flow.Result{Output: v}} }

// Park 构造挂起（返回调度器，但激活未结束）。
func Park(key string, deadline time.Time, checkpoint any) flow.Outcome {
	return flow.Outcome{Park: &flow.Park{Key: key, Deadline: deadline, Checkpoint: checkpoint}}
}

// Fail 构造动作错误。
func Fail(code string, retryable bool, effect string) (flow.Outcome, error) {
	return flow.Outcome{}, &flow.ActionError{Code: code, Retryable: retryable, Effect: effect}
}
