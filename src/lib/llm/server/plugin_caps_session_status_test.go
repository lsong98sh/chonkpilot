package server

import "testing"

// TestSessionIdleStrictness：idle 必须是「没在跑 + 无排队 + 无未答 ask + 状态可判定」。
func TestSessionIdleStrictness(t *testing.T) {
	cases := []struct {
		name  string
		state string
		busy  bool
		known bool
		inbox int
		asks  int
		want  bool
	}{
		{"空闲 done", "done", false, true, 0, 0, true},
		{"空闲 not_started", "not_started", false, true, 0, 0, true},
		{"running", "running", false, true, 0, 0, false},
		{"busy 但状态陈旧", "done", true, true, 0, 0, false},
		{"有排队输入", "done", false, true, 1, 0, false},
		{"有未答 ask", "done", false, true, 0, 1, false},
		{"无法判定", "done", false, false, 0, 0, false},
		{"unknown", "unknown", false, true, 0, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sessionIdle(c.state, c.busy, c.known, c.inbox, c.asks); got != c.want {
				t.Fatalf("sessionIdle(%q,busy=%v,known=%v,inbox=%d,asks=%d)=%v，期望 %v",
					c.state, c.busy, c.known, c.inbox, c.asks, got, c.want)
			}
		})
	}
}
