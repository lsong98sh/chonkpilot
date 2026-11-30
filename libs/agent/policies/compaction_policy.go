// 四步压缩策略：全量 → 简化 → 摘要压缩 → 报错。
//
// 本文件只做**纯编排**（顺序/阈值/错误条件）；数据与副作用经 CompactionRuntime 端口
// 由宿主提供（build 上下文、摘要 LLM、写快照、状态标记）。宿主不再自己写四步分支。
package policies

import (
	"context"

	"github.com/lsong98sh/chonkpilot-agent/session"
)

// CompactionRuntime 是四步策略的宿主端口（纯执行，不含顺序决策）。
type CompactionRuntime interface {
	BuildFull(forceFull bool) (session.Result, error)
	BuildSimplified() (session.Result, error)
	HistTurns(session.Result) int
	FirstHistoryTurnID(histTurns int) string
	OnSimplified(from string)
	// Summarize 生成摘要并写回快照/本轮历史（宿主状态）。
	Summarize(ctx context.Context, full session.Result) error
	OnCompacted()
	CompactionError(tokens, trigger int) error
	Logf(format string, args ...any)
}

// CompactionInput 是一轮的组装输入。
type CompactionInput struct {
	Context      context.Context
	Runtime      CompactionRuntime
	ForceFull    bool
	IsSubsession bool
	MaxContext   *int
}

// FourStep 是默认四步策略（每次 turn 一个新实例；attempted 为轮内状态）。
type FourStep struct {
	*DefaultCompaction
	attempted bool
}

func NewFourStep(cfg CompactionConfig) *FourStep {
	return &FourStep{DefaultCompaction: NewCompactionSettings(cfg)}
}

// Build 执行四步编排，返回本轮最终组装结果。
func (p *FourStep) Build(in CompactionInput) (session.Result, error) {
	rt := in.Runtime
	trigger := p.Trigger(in.MaxContext)

	full, err := rt.BuildFull(in.ForceFull)
	if err != nil {
		return session.Result{}, err
	}
	if !p.Enabled() {
		return full, nil
	}
	if in.ForceFull || full.Usage.Total <= trigger {
		return full, nil
	}
	if in.IsSubsession && !p.CompactSubsessions() {
		rt.Logf("compress: 子会话未开启压缩 → 跳过四步（tokens=%d trigger=%d）", full.Usage.Total, trigger)
		return full, nil
	}
	if rt.HistTurns(full) == 0 {
		return session.Result{}, rt.CompactionError(full.Usage.Total, trigger)
	}

	simplified, err := rt.BuildSimplified()
	if err != nil {
		return session.Result{}, err
	}
	if simplified.Usage.Total <= trigger {
		rt.OnSimplified(rt.FirstHistoryTurnID(rt.HistTurns(full)))
		return simplified, nil
	}

	if p.attempted {
		return session.Result{}, rt.CompactionError(simplified.Usage.Total, trigger)
	}
	p.attempted = true
	if err := rt.Summarize(in.Context, full); err != nil {
		return session.Result{}, err
	}
	rt.OnCompacted()

	compacted, err := rt.BuildFull(false)
	if err != nil {
		return session.Result{}, err
	}
	if compacted.Usage.Total > trigger {
		return session.Result{}, rt.CompactionError(compacted.Usage.Total, trigger)
	}
	return compacted, nil
}
