package policies

import (
	"context"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session"
)

type fakeCompactionRuntime struct {
	full, simplified, compacted session.Result
	histTurns                    int
	forceFull                    bool
	simplifiedFrom               string
	summarized                   bool
	didCompact                   bool
	builds                       int
	err                          error
}

func (f *fakeCompactionRuntime) BuildFull(force bool) (session.Result, error) {
	f.forceFull = force
	f.builds++
	if f.err != nil {
		return session.Result{}, f.err
	}
	if f.summarized {
		return f.compacted, nil
	}
	return f.full, nil
}
func (f *fakeCompactionRuntime) BuildSimplified() (session.Result, error) { return f.simplified, nil }
func (f *fakeCompactionRuntime) HistTurns(session.Result) int              { return f.histTurns }
func (f *fakeCompactionRuntime) FirstHistoryTurnID(int) string            { return "t0" }
func (f *fakeCompactionRuntime) OnSimplified(from string)                 { f.simplifiedFrom = from }
func (f *fakeCompactionRuntime) Summarize(context.Context, session.Result) error {
	f.summarized = true
	return nil
}
func (f *fakeCompactionRuntime) OnCompacted()                                 { f.didCompact = true }
func (f *fakeCompactionRuntime) CompactionError(int, int) error               { return context.DeadlineExceeded }
func (f *fakeCompactionRuntime) Logf(string, ...any)                          {}

func res(total int) session.Result {
	return session.Result{Assembly: session.Assembly{Usage: session.TokenUsage{Total: total}}}
}

func TestFourStepOrder(t *testing.T) {
	cfg := CompactionConfig{Enabled: true, TriggerTokens: 100}
	// 全量在阈值内 → 直接返回。
	rt := &fakeCompactionRuntime{full: res(50)}
	if got, err := NewFourStep(cfg).Build(CompactionInput{Runtime: rt, MaxContext: nil}); err != nil || got.Usage.Total != 50 {
		t.Fatalf("全量内直接返回: %+v %v", got.Usage, err)
	}
	// 全量超、简化内 → 简化。
	rt = &fakeCompactionRuntime{full: res(200), simplified: res(80), histTurns: 2}
	got, err := NewFourStep(cfg).Build(CompactionInput{Runtime: rt})
	if err != nil || got.Usage.Total != 80 || rt.simplifiedFrom != "t0" {
		t.Fatalf("简化路径: %+v %v from=%q", got.Usage, err, rt.simplifiedFrom)
	}
	// 全量超、简化超 → 压缩后返回。
	rt = &fakeCompactionRuntime{full: res(200), simplified: res(150), compacted: res(60), histTurns: 2}
	got, err = NewFourStep(cfg).Build(CompactionInput{Runtime: rt})
	if err != nil || got.Usage.Total != 60 || !rt.summarized || !rt.didCompact {
		t.Fatalf("压缩路径: %+v %v summarized=%v compacted=%v", got.Usage, err, rt.summarized, rt.didCompact)
	}
	// 压缩后仍超 → 错误。
	rt = &fakeCompactionRuntime{full: res(200), simplified: res(150), compacted: res(120), histTurns: 2}
	if _, err := NewFourStep(cfg).Build(CompactionInput{Runtime: rt}); err == nil {
		t.Fatal("压缩后仍超应报错")
	}
}

func TestFourStepGuards(t *testing.T) {
	cfg := CompactionConfig{Enabled: true, TriggerTokens: 100}
	// ForceFull 跳过压缩。
	rt := &fakeCompactionRuntime{full: res(500)}
	if got, err := NewFourStep(cfg).Build(CompactionInput{Runtime: rt, ForceFull: true}); err != nil || got.Usage.Total != 500 {
		t.Fatalf("ForceFull 应直接返回: %+v %v", got.Usage, err)
	}
	// 子会话未开启 → 全量。
	rt = &fakeCompactionRuntime{full: res(500)}
	if got, err := NewFourStep(cfg).Build(CompactionInput{Runtime: rt, IsSubsession: true}); err != nil || got.Usage.Total != 500 {
		t.Fatalf("子会话跳过: %+v %v", got.Usage, err)
	}
	// 无历史轮 → 错误。
	rt = &fakeCompactionRuntime{full: res(500), histTurns: 0}
	if _, err := NewFourStep(cfg).Build(CompactionInput{Runtime: rt}); err == nil {
		t.Fatal("无历史轮应报错")
	}
	// 关闭压缩 → 全量。
	rt = &fakeCompactionRuntime{full: res(500)}
	if got, err := NewFourStep(CompactionConfig{Enabled: false}).Build(CompactionInput{Runtime: rt}); err != nil || got.Usage.Total != 500 {
		t.Fatalf("关闭压缩应返回全量: %+v %v", got.Usage, err)
	}
}
