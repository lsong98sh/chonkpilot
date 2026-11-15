// 单次 tools/call 的超时裁决外壳（统一异步执行专题稿 §4；P1 业务接入 pilot）。
// **2026-11-15：doCall 主路径已改为 awaitSync / awaitThreshold 直接 select；本文件仅保留
// 历史测试用途（manual 新语义下不再产生 awaiting）。**
// 用 taskx 表达「等待完成 / 解绑 / 到点」：action 阻塞在完成与解绑通道上并 Arm 超时点；
// 到点由 OnTick 交回域层裁决（历史：auto → 转后台；manual/never → 取消或 awaiting）。
// 外壳保证「成功优先」（结果先到即交付真实结果；到点复核仍以终态优先）。
// 取消阶梯 L0–L3、ExecPool、asyncReport、mcp-tasks-report 语义全部留在域层，不进外壳。
package mcpgateway

import (
	"context"
	"sync"

	taskx "github.com/lsong98sh/chonkpilot-util/taskx"
)

// callDelivery 是单次调用的最终交付（与 doCall 的 (result, code, errMsg) 三元组同形）。
type callDelivery struct {
	result map[string]any
	code   int
	errMsg string
}

// timeoutDecision 是域层在超时点给出的裁决：verdict 决定外壳终态，delivery 是对外交付。
type timeoutDecision struct {
	verdict  taskx.Verdict
	delivery callDelivery
}

// timeoutArbiter 是 timeoutDecision 的 Handler 适配（把域层裁决翻译为 taskx Verdict）。
type timeoutArbiter struct {
	ch     chan callDelivery
	onTick func() timeoutDecision
	once   sync.Once
}

func (a *timeoutArbiter) deliver(d callDelivery) {
	a.once.Do(func() {
		a.ch <- d // 缓冲 1：交付方永不阻塞
	})
}

// OnAttemptError：action 失败（调用方 ctx 取消 / 内部错误）→ 不重试，直接终态。
func (a *timeoutArbiter) OnAttemptError(context.Context, int, error) taskx.Verdict {
	return taskx.Fail
}

// OnTick：到点交回域层；域层裁决为终态 → 交付并结束外壳（Detach = 交回域层，不重试）。
func (a *timeoutArbiter) OnTick(context.Context) taskx.Verdict {
	d := a.onTick()
	if d.verdict == taskx.Continue {
		return taskx.Continue
	}
	a.deliver(d.delivery)
	switch d.verdict {
	case taskx.Fail, taskx.Cancel:
		return d.verdict
	default:
		return taskx.Detach
	}
}

// OnComplete：action 先于到点结束（真实结果 / 用户解绑）→ 交付。
func (a *timeoutArbiter) OnComplete(_ context.Context, v callDelivery) { a.deliver(v) }

// OnError：调用方 ctx 取消等内部终态；交付明确错误，避免调用方永久等待。
func (a *timeoutArbiter) OnError(_ context.Context, err error, _ taskx.Cause) {
	a.deliver(callDelivery{code: -32000, errMsg: err.Error()})
}

// runTimeoutArbiter 启动超时裁决外壳，返回交付通道与收口函数（job.Cancel 回收 action goroutine）。
//
// action 负责阻塞等待「完成 / 解绑」并调用 job.Arm(...) 设超时点；onTick 是到点的域层裁决。
// 交付通道带缓冲且由 once 保证恰好一次（成功优先：taskx 在 select 前先非阻塞取结果）。
func runTimeoutArbiter(ctx context.Context, timer taskx.TimerFactory,
	action taskx.Action[callDelivery], onTick func() timeoutDecision,
) (<-chan callDelivery, func()) {
	ch := make(chan callDelivery, 1)
	h := &timeoutArbiter{ch: ch, onTick: onTick}
	spec := taskx.Spec{Timer: timer, Async: true, AttemptLimits: 1}
	job := taskx.Go(ctx, spec, h, action)
	return ch, func() { job.Cancel() }
}
