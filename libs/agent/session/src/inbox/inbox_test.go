package inbox

import "testing"

func TestInsertableAndClassifyAdd(t *testing.T) {
	cases := []struct {
		name string
		p    Phase
		want bool
		kind Kind
	}{
		{"无运行轮 → next_turn", Phase{}, false, NextTurn},
		{"有轮但流式期（无在飞工具） → next_turn", Phase{TurnOpen: true}, false, NextTurn},
		{"无轮但有在飞工具（异常相位） → next_turn", Phase{FrameBusy: true}, false, NextTurn},
		{"运行轮 + 在飞工具 → insert", Phase{TurnOpen: true, FrameBusy: true}, true, Insert},
	}
	for _, c := range cases {
		if got := Insertable(c.p); got != c.want {
			t.Fatalf("%s: Insertable=%v want %v", c.name, got, c.want)
		}
		if got := ClassifyAdd(c.p); got != c.kind {
			t.Fatalf("%s: ClassifyAdd=%q want %q", c.name, got, c.kind)
		}
	}
}

func TestCanPromote(t *testing.T) {
	ok := Phase{TurnOpen: true, FrameBusy: true}
	bad := Phase{TurnOpen: true}
	cases := []struct {
		name   string
		status string
		cur    Kind
		p      Phase
		want   bool
	}{
		{"pending + next_turn + 可插入 → 允许", StatusPending, NextTurn, ok, true},
		{"已消费 → 拒绝", StatusConsumed, NextTurn, ok, false},
		{"已撤回 → 拒绝", StatusDiscarded, NextTurn, ok, false},
		{"已是 insert → 拒绝", StatusPending, Insert, ok, false},
		{"不可插入相位 → 拒绝", StatusPending, NextTurn, bad, false},
	}
	for _, c := range cases {
		if got := CanPromote(c.status, c.cur, c.p); got != c.want {
			t.Fatalf("%s: CanPromote=%v want %v", c.name, got, c.want)
		}
	}
}

func TestDiscardConsumeAndTransitions(t *testing.T) {
	if !CanDiscard(StatusPending) {
		t.Fatal("pending 应允许撤回")
	}
	for _, s := range []string{StatusConsumed, StatusDiscarded, ""} {
		if CanDiscard(s) {
			t.Fatalf("%q 不应允许撤回", s)
		}
	}
	if !Consumable(StatusPending) {
		t.Fatal("pending 应可消费")
	}
	for _, s := range []string{StatusConsumed, StatusDiscarded, ""} {
		if Consumable(s) {
			t.Fatalf("%q 不应再消费（撤回优先）", s)
		}
	}
	if got := Degrade(Insert); got != NextTurn {
		t.Fatalf("Degrade(insert)=%q want next_turn", got)
	}
	if got := Degrade(NextTurn); got != NextTurn {
		t.Fatalf("Degrade(next_turn)=%q want next_turn", got)
	}
	if got := Promote(NextTurn); got != Insert {
		t.Fatalf("Promote(next_turn)=%q want insert", got)
	}
}

// TestLaneClassification：持久 lane 仅用户意图（next_turn / insert）；工具回执 / 通知 /
// 控制 / 运行时事件均为易失 lane；未知类型不归入任一 lane（保守：不持久、不回放）。
func TestLaneClassification(t *testing.T) {
	cases := []struct {
		typ   string
		lane  Lane
		known bool
	}{
		{TypeNextTurn, LaneDurable, true},
		{TypeInsert, LaneDurable, true},
		{TypeToolResult, LaneEphemeral, true},
		{TypeNotify, LaneEphemeral, true},
		{TypeControl, LaneEphemeral, true},
		{TypeRuntime, LaneEphemeral, true},
		{"", "", false},
		{"unknown", "", false},
	}
	for _, c := range cases {
		lane, ok := LaneOfType(c.typ)
		if lane != c.lane || ok != c.known {
			t.Fatalf("LaneOfType(%q)=(%q,%v) want (%q,%v)", c.typ, lane, ok, c.lane, c.known)
		}
		if got := IsDurableType(c.typ); got != (c.known && c.lane == LaneDurable) {
			t.Fatalf("IsDurableType(%q)=%v", c.typ, got)
		}
		if got := IsEphemeralType(c.typ); got != (c.known && c.lane == LaneEphemeral) {
			t.Fatalf("IsEphemeralType(%q)=%v", c.typ, got)
		}
	}
	// 持久 lane 常量必须与既有 Kind 取值逐字一致（61 消息面兼容）。
	if TypeNextTurn != string(NextTurn) || TypeInsert != string(Insert) {
		t.Fatalf("持久 lane 常量与 Kind 不一致：%q/%q", TypeNextTurn, TypeInsert)
	}
}
