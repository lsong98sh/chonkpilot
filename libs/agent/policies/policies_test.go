package policies

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

func TestDefaultCancel(t *testing.T) {
	cases := []struct {
		name string
		meta agent.ToolMeta
		want agent.CancelMode
	}{
		{"未声明", agent.ToolMeta{}, agent.CancelCooperativeMode},
		{"只读", agent.ToolMeta{ReadOnly: true}, agent.CancelAbortMode},
		{"不可逆", agent.ToolMeta{Risk: agent.RiskIrreversible}, agent.CancelCooperativeMode},
		{"只读但不可逆", agent.ToolMeta{ReadOnly: true, Risk: agent.RiskIrreversible}, agent.CancelCooperativeMode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := (DefaultCancel{}).CancelMode(tc.meta); got != tc.want {
				t.Fatalf("CancelMode(%+v)=%q want %q", tc.meta, got, tc.want)
			}
		})
	}
}

func TestDefaultContinue(t *testing.T) {
	d := DefaultContinue{}
	cases := []struct {
		name string
		in   agent.ContinueInput
		want bool
		text string
	}{
		{"关闭", agent.ContinueInput{Enabled: false, Max: 3, Continues: 0, Text: "继续"}, false, ""},
		{"上限0", agent.ContinueInput{Enabled: true, Max: 0, Continues: 0, Text: "继续"}, false, ""},
		{"已用尽", agent.ContinueInput{Enabled: true, Max: 3, Continues: 3, Text: "继续"}, false, ""},
		{"可续写", agent.ContinueInput{Enabled: true, Max: 3, Continues: 0, Text: "继续"}, true, "继续"},
		{"空文案透传", agent.ContinueInput{Enabled: true, Max: 1, Continues: 0}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := d.Continue(tc.in)
			if got.Continue != tc.want || got.Text != tc.text {
				t.Fatalf("Continue(%+v)=%+v want continue=%v text=%q", tc.in, got, tc.want, tc.text)
			}
		})
	}
}

func TestDefaultWiring(t *testing.T) {
	p := Default()
	if p.Cancel == nil || p.Continue == nil {
		t.Fatalf("Default() 必须同时提供 Cancel/Continue: %+v", p)
	}
}
