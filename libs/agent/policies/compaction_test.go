package policies

import "testing"

func TestCompactionSettingsTrigger(t *testing.T) {
	// 显式阈值优先。
	d := NewCompactionSettings(CompactionConfig{Enabled: true, TriggerTokens: 1000, TriggerRatio: 0.5})
	if got := d.Trigger(nil); got != 1000 {
		t.Fatalf("显式阈值=%d want 1000", got)
	}
	// 比例 × maxContext。
	ctx := 1000
	d = NewCompactionSettings(CompactionConfig{Enabled: true, TriggerRatio: 0.7})
	if got := d.Trigger(&ctx); got != 700 {
		t.Fatalf("比例阈值=%d want 700", got)
	}
	// 缺省窗口 128000 × 0.7。
	if got := d.Trigger(nil); got != 89600 {
		t.Fatalf("缺省窗口阈值=%d want 89600", got)
	}
	// Ratio <= 0 → 0.7。
	d = NewCompactionSettings(CompactionConfig{Enabled: true})
	if got := d.Trigger(&ctx); got != 700 {
		t.Fatalf("Ratio 缺省=%d want 700", got)
	}
}

func TestCompactionSettingsFlags(t *testing.T) {
	d := NewCompactionSettings(CompactionConfig{Enabled: true, Prompt: "p", CompactSubsessions: true})
	if !d.Enabled() || d.Prompt() != "p" || !d.CompactSubsessions() {
		t.Fatalf("flags/params 未保留: %+v", d)
	}
	d = NewCompactionSettings(CompactionConfig{})
	if d.Enabled() || d.CompactSubsessions() {
		t.Fatalf("零值应关闭: %+v", d)
	}
}
