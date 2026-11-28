package agent

import (
	"context"
	"sync"
)

// noopRunner 是最小占位实现：不调用 LLM，立即完成 turn。
// 生产由宿主注入适配现有 chat/session 引擎的 TurnRunner。
type noopRunner struct{}

func (noopRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	return TurnResult{}, nil
}

// RecordingRunner 是测试/示例用的脚本化 runner：按调用顺序回放结果。
// 它不写入生产路径，导出仅为便于宿主做集成测试。
type RecordingRunner struct {
	mu     sync.Mutex
	steps  []TurnResult
	calls  []TurnRequest
	blocks <-chan struct{}
}

func NewRecordingRunner(steps ...TurnResult) *RecordingRunner {
	return &RecordingRunner{steps: append([]TurnResult(nil), steps...)}
}

func (r *RecordingRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, req)
	var res TurnResult
	if len(r.steps) > 0 {
		res = r.steps[0]
		r.steps = r.steps[1:]
	}
	block := r.blocks
	r.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}
	return res, nil
}

func (r *RecordingRunner) Calls() []TurnRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]TurnRequest(nil), r.calls...)
}
