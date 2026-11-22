package server

import (
	"context"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/session/runner"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// TestSplitInstKey：运行态键的拆分（instKey 的逆；无 NUL → instance 为空，兼容旧语义）。
func TestSplitInstKey(t *testing.T) {
	cases := []struct{ key, inst, id string }{
		{instKey("ins-a", "sess-1"), "ins-a", "sess-1"},
		{"legacy-sess", "", "legacy-sess"},
		{instKey("", "sess-2"), "", "sess-2"},
	}
	for _, c := range cases {
		inst, id := splitInstKey(c.key)
		if inst != c.inst || id != c.id {
			t.Fatalf("splitInstKey(%q) = (%q,%q)，期望 (%q,%q)", c.key, inst, id, c.inst, c.id)
		}
	}
}

// TestOnSessionRunningList：只读内存快照 —— 直接读 busy 注册表，不落库。
func TestOnSessionRunningList(t *testing.T) {
	s := &Server{busy: runner.NewRegistry[string]()}
	s.busy[instKey("ins-a", "sess-1")] = "turn-1"
	s.busy[instKey("ins-b", "sess-2")] = "turn-2"
	s.busy["legacy-sess"] = "turn-3" // instance 为空（旧调用方）

	v := &mq.Value{}
	if err := s.onSessionRunningList(context.Background(), "session-running-list", v); err != nil {
		t.Fatalf("handler: %v", err)
	}
	res, ok := v.Result.(map[string]any)
	if !ok {
		t.Fatalf("Result 应是 map，实际 %T", v.Result)
	}
	list, ok := res["list"].([]map[string]any)
	if !ok {
		t.Fatalf("list 应是 []map[string]any，实际 %T", res["list"])
	}
	if len(list) != 3 {
		t.Fatalf("应返回 3 条在跑会话，实际 %d: %+v", len(list), list)
	}
	got := map[string]string{} // session_id → turn
	for _, it := range list {
		got[str(it["session_id"])] = str(it["turn"])
	}
	for _, want := range []struct{ session, turn string }{
		{"sess-1", "turn-1"}, {"sess-2", "turn-2"}, {"legacy-sess", "turn-3"},
	} {
		if got[want.session] != want.turn {
			t.Fatalf("session %s 的 turn = %q，期望 %q（全量 %+v）", want.session, got[want.session], want.turn, list)
		}
	}

	// 空注册表 → 空数组（不是 nil），前端可直接遍历。
	empty := &Server{busy: runner.NewRegistry[string]()}
	ev := &mq.Value{}
	if err := empty.onSessionRunningList(context.Background(), "session-running-list", ev); err != nil {
		t.Fatalf("handler(empty): %v", err)
	}
	if n := len(ev.Result.(map[string]any)["list"].([]map[string]any)); n != 0 {
		t.Fatalf("空注册表应返回 0 条，实际 %d", n)
	}
}

// TestOnSessionRunningListToolNames：tool_names = 全部帧 Pending + Inflight 的工具名
// （去重、排序）；该轮仍有未答 ask 时**合成** ask_user（ask 是异步交接，等回答时已不在
// 在飞集合里）。
func TestOnSessionRunningListToolNames(t *testing.T) {
	s := &Server{
		busy:  runner.NewRegistry[string](),
		turns: runner.NewRegistry[turnSession](),
		asks:  runner.NewRegistry[*askWaiter](),
	}
	key := instKey("ins-a", "sess-1")
	tc := &turnCtx{
		req: StartReq{InstanceID: "ins-a", Session: "sess-1", Turn: "turn-1"},
		toolCallMeta: map[string]toolCallMeta{
			"c1": {name: "file_read"},
			"c2": {name: "file_read"}, // 去重
			"c3": {name: "script_run"},
			"c4": {name: "web_search"}, // 不同 turn 的 ask 不应影响
		},
	}
	tc.frames.CurrentInflight()["c1"] = time.Now()
	tc.frames.CurrentInflight()["c2"] = time.Now()
	tc.frames.CurrentPending()["tk"] = pendingTool{toolCallID: "c3"}
	s.busy[key] = "turn-1"
	s.turns[key] = tc

	names := func(t *testing.T) []string {
		t.Helper()
		v := &mq.Value{}
		if err := s.onSessionRunningList(context.Background(), "session-running-list", v); err != nil {
			t.Fatalf("handler: %v", err)
		}
		list := v.Result.(map[string]any)["list"].([]map[string]any)
		if len(list) != 1 {
			t.Fatalf("list=%+v", list)
		}
		raw, ok := list[0]["tool_names"].([]string)
		if !ok {
			t.Fatalf("tool_names 应恒为 []string：%T", list[0]["tool_names"])
		}
		return raw
	}

	got := names(t)
	want := []string{"file_read", "script_run"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("tool_names=%v want %v", got, want)
	}

	// 本 turn 有未答 ask → 合成 ask_user（即使它已不在在飞集合）。
	s.asks[instKey("ins-a", "ask-1")] = &askWaiter{instanceID: "ins-a", sessionID: "sess-1", turnID: "turn-1"}
	got = names(t)
	want = []string{"ask_user", "file_read", "script_run"}
	if len(got) != len(want) {
		t.Fatalf("tool_names=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tool_names=%v want %v", got, want)
		}
	}

	// 其它 turn 的 ask 不影响本 turn。
	s.asks = runner.NewRegistry[*askWaiter]()
	s.asks[instKey("ins-a", "ask-2")] = &askWaiter{instanceID: "ins-a", sessionID: "sess-1", turnID: "turn-2"}
	got = names(t)
	if len(got) != 2 {
		t.Fatalf("其它 turn 的 ask 不应合成 ask_user：%v", got)
	}
}
