package server

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/chat"
)

func TestEffectiveMaxSteps(t *testing.T) {
	if got := effectiveMaxSteps(0); got != defaultMaxToolIterations {
		t.Fatalf("0 → %d want %d", got, defaultMaxToolIterations)
	}
	if got := effectiveMaxSteps(-1); got != defaultMaxToolIterations {
		t.Fatalf("-1 → %d want %d", got, defaultMaxToolIterations)
	}
	if got := effectiveMaxSteps(37); got != 37 {
		t.Fatalf("37 → %d want 37", got)
	}
}

func TestToolMetaFromMap(t *testing.T) {
	def := agent.ToolMeta{WaitInterruptible: true, Risk: agent.RiskMedium}
	cases := []struct {
		name string
		in   map[string]any
		want agent.ToolMeta
	}{
		{"nil 保持历史默认", nil, def},
		{
			name: "扁平 readOnly",
			in:   map[string]any{"readOnly": true},
			want: agent.ToolMeta{ReadOnly: true, WaitInterruptible: true, Risk: agent.RiskMedium},
		},
		{
			name: "嵌套 chonkpilot",
			in:   map[string]any{"chonkpilot": map[string]any{"waitInterruptible": false, "risk": "high"}},
			want: agent.ToolMeta{WaitInterruptible: false, Risk: agent.RiskHigh},
		},
		{
			name: "命名空间键",
			in:   map[string]any{"chonkpilot/readOnly": true, "chonkpilot/risk": "low"},
			want: agent.ToolMeta{ReadOnly: true, WaitInterruptible: true, Risk: agent.RiskLow},
		},
		{
			name: "MCP readOnlyHint 兼容",
			in:   map[string]any{"readOnlyHint": true},
			want: agent.ToolMeta{ReadOnly: true, WaitInterruptible: true, Risk: agent.RiskMedium},
		},
		{
			name: "非法 risk 回落 medium",
			in:   map[string]any{"risk": "bogus"},
			want: def,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := toolMetaFromMap(tc.in); got != tc.want {
				t.Fatalf("toolMetaFromMap(%v)=%+v want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestToolMetaFromSpecs(t *testing.T) {
	if got := toolMetaFromSpecs(nil); got != nil {
		t.Fatalf("nil specs → %v want nil", got)
	}
	specs := []chat.ToolSpec{
		{Name: "read", Meta: map[string]any{"readOnly": true}},
		{Name: "write"},
		{Name: ""},
	}
	got := toolMetaFromSpecs(specs)
	if len(got) != 2 {
		t.Fatalf("len=%d want 2（空名跳过）", len(got))
	}
	if !got["read"].ReadOnly {
		t.Fatalf("read meta=%+v want readOnly", got["read"])
	}
	if got["write"].ReadOnly || !got["write"].WaitInterruptible {
		t.Fatalf("write meta=%+v want legacy defaults", got["write"])
	}
}
