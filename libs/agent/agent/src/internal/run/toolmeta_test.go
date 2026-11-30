package run

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

func TestResolveCancelMode(t *testing.T) {
	tests := []struct {
		name string
		meta agent.ToolMeta
		want agent.CancelMode
	}{
		{"未声明默认", agent.ToolMeta{}, agent.CancelCooperativeMode},
		{"只读", agent.ToolMeta{ReadOnly: true}, agent.CancelAbortMode},
		{"不可逆", agent.ToolMeta{Risk: agent.RiskIrreversible}, agent.CancelCooperativeMode},
		{"只读但不可逆", agent.ToolMeta{ReadOnly: true, Risk: agent.RiskIrreversible}, agent.CancelCooperativeMode},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveCancelMode(tc.meta); got != tc.want {
				t.Fatalf("resolveCancelMode(%+v)=%q want %q", tc.meta, got, tc.want)
			}
		})
	}
}

func TestDefaultToolMetaPreservesLegacy(t *testing.T) {
	m := defaultToolMeta()
	if !m.WaitInterruptible {
		t.Fatal("未声明工具必须保持等待可插话（历史行为）")
	}
	if m.ReadOnly {
		t.Fatalf("默认不应声明只读: %+v", m)
	}
	if got := resolveCancelMode(m); got != agent.CancelCooperativeMode {
		t.Fatalf("未声明工具默认取消模式=%q want cooperative", got)
	}
}

func TestInstrumentUpdates(t *testing.T) {
	r := New(Config{ToolMeta: map[string]agent.ToolMeta{
		"ro":   {ReadOnly: true, WaitInterruptible: true}, // 只读 → abort
		"nw":   {WaitInterruptible: false},                // 声明不可插话
		"both": {ReadOnly: true, WaitInterruptible: true},
	}})

	cases := []struct {
		name        string
		tool        string
		phase       agent.ToolPhase
		inInterrupt bool
		wantInter   bool
		wantCancel  agent.CancelMode
	}{
		{"未声明-waiting", "unknown", agent.ToolWaiting, true, true, agent.CancelCooperativeMode},
		{"未声明-running", "unknown", agent.ToolRunning, true, true, agent.CancelCooperativeMode},
		{"只读-waiting", "ro", agent.ToolWaiting, false, true, agent.CancelAbortMode},
		{"不可插话-waiting", "nw", agent.ToolWaiting, true, false, agent.CancelCooperativeMode},
		{"显式可插话-waiting", "both", agent.ToolWaiting, false, true, agent.CancelAbortMode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got agent.TurnUpdate
			wrapped := r.instrumentUpdates(func(u agent.TurnUpdate) { got = u })
			wrapped(agent.TurnUpdate{
				Kind: agent.TurnUpdateTool,
				Tool: agent.ToolCallState{
					Name:          tc.tool,
					Phase:         tc.phase,
					Interruptible: tc.inInterrupt,
					CancelMode:    agent.CancelCooperativeMode,
				},
			})
			if got.Tool.Interruptible != tc.wantInter {
				t.Fatalf("Interruptible=%v want %v", got.Tool.Interruptible, tc.wantInter)
			}
			if got.Tool.CancelMode != tc.wantCancel {
				t.Fatalf("CancelMode=%q want %q", got.Tool.CancelMode, tc.wantCancel)
			}
		})
	}

	if wrapped := r.instrumentUpdates(nil); wrapped != nil {
		t.Fatal("nil OnUpdate 必须保持 nil")
	}
}
