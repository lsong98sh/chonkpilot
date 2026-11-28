// 本文件覆盖 P3.4 / G7：工具策略只收窄、deny 优先，以及执行面拒绝时
// tool_call_denied 事件与 settled/denied 状态。
package agent

import (
	"context"
	"testing"
	"time"
)

// effectiveAllowed 按“deny 优先 + 空 Allow = 全量”求某工具选择在给定目录里
// 实际可用的工具集合（测试辅助；生产路径由 Chat/适配器共享同一语义）。
func effectiveAllowed(sel ToolSelector, universe []string) []string {
	deny := make(map[string]bool, len(sel.Deny))
	for _, n := range sel.Deny {
		deny[n] = true
	}
	allow := make(map[string]bool, len(sel.Allow))
	for _, n := range sel.Allow {
		allow[n] = true
	}
	out := make([]string, 0, len(universe))
	for _, n := range universe {
		if deny[n] {
			continue
		}
		if len(sel.Allow) > 0 && !allow[n] {
			continue
		}
		out = append(out, n)
	}
	return out
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestIntersectToolsOnlyNarrows(t *testing.T) {
	universe := []string{"a", "b", "c", "x", "y"}
	tests := []struct {
		name      string
		base      ToolSelector
		want      ToolSelector
		effective []string
		// assertHeld 断言原始输出形状（Allow/Deny），用于固定“不扩权”的表达方式。
		check func(t *testing.T, got ToolSelector)
	}{
		{
			name:      "allow from all",
			base:      ToolSelector{},
			want:      ToolSelector{Allow: []string{"a"}},
			effective: []string{"a"},
			check: func(t *testing.T, got ToolSelector) {
				if !sameNames(got.Allow, []string{"a"}) || len(got.Deny) != 0 {
					t.Fatalf("got %+v", got)
				}
			},
		},
		{
			name:      "allow intersection",
			base:      ToolSelector{Allow: []string{"a", "b"}},
			want:      ToolSelector{Allow: []string{"a", "c"}},
			effective: []string{"a"},
			check: func(t *testing.T, got ToolSelector) {
				if !sameNames(got.Allow, []string{"a"}) {
					t.Fatalf("allow = %v, want [a]", got.Allow)
				}
			},
		},
		{
			name:      "empty intersection denies within base",
			base:      ToolSelector{Allow: []string{"a", "b"}},
			want:      ToolSelector{Allow: []string{"c"}},
			effective: nil,
			check: func(t *testing.T, got ToolSelector) {
				// 空 Allow 语义是“全量”，会扩权；实现保留 base.Allow 并用 deny 穿透。
				for _, n := range []string{"a", "b"} {
					if !containsName(got.Deny, n) {
						t.Fatalf("deny = %v, want %s denied", got.Deny, n)
					}
				}
			},
		},
		{
			name:      "deny wins over allow",
			base:      ToolSelector{Deny: []string{"x"}},
			want:      ToolSelector{Allow: []string{"x"}},
			effective: nil,
			check: func(t *testing.T, got ToolSelector) {
				if !containsName(got.Allow, "x") || !containsName(got.Deny, "x") {
					t.Fatalf("got %+v, want allow+deny both contain x", got)
				}
			},
		},
		{
			name:      "empty want inherits base",
			base:      ToolSelector{},
			want:      ToolSelector{},
			effective: universe,
			check: func(t *testing.T, got ToolSelector) {
				if len(got.Allow) != 0 || len(got.Deny) != 0 {
					t.Fatalf("got %+v, want inherited empty selector", got)
				}
			},
		},
		{
			name:      "deny union while allow inherits",
			base:      ToolSelector{Allow: []string{"a", "b"}, Deny: []string{"x"}},
			want:      ToolSelector{Deny: []string{"a", "y"}},
			effective: []string{"b"},
			check: func(t *testing.T, got ToolSelector) {
				if !sameNames(got.Allow, []string{"a", "b"}) {
					t.Fatalf("allow = %v, want inherited [a b]", got.Allow)
				}
				for _, n := range []string{"x", "a", "y"} {
					if !containsName(got.Deny, n) {
						t.Fatalf("deny = %v, want %s", got.Deny, n)
					}
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := intersectTools(tc.base, tc.want)
			if tc.check != nil {
				tc.check(t, got)
			}
			eff := effectiveAllowed(got, universe)
			if !sameNames(eff, tc.effective) {
				t.Fatalf("effective = %v, want %v (selector %+v)", eff, tc.effective, got)
			}
		})
	}
}

func containsName(list []string, name string) bool {
	for _, n := range list {
		if n == name {
			return true
		}
	}
	return false
}

func TestMergeActorToolsNarrows(t *testing.T) {
	base := Actor{Agent: "default", Tools: ToolSelector{Allow: []string{"a"}}}
	over := Actor{Tools: ToolSelector{Allow: []string{"a", "b"}}}

	got := mergeActor(base, over)
	if !containsName(got.Tools.Allow, "a") {
		t.Fatalf("merged allow = %v, want a", got.Tools.Allow)
	}
	if containsName(got.Tools.Allow, "b") {
		t.Fatalf("merged allow = %v, over expanded base", got.Tools.Allow)
	}

	// 覆盖项没有工具配置 → 完全继承。
	inherited := mergeActor(base, Actor{})
	if !sameNames(inherited.Tools.Allow, []string{"a"}) || len(inherited.Tools.Deny) != 0 {
		t.Fatalf("inherited tools = %+v", inherited.Tools)
	}
}

// deniedToolRunner 先上报 dispatched（带 Name），再用不带 Name 的 denied 终态，
// 覆盖“后续 update 缺 Name 时保留旧值”与 denied 事件路径。
type deniedToolRunner struct{}

func (r *deniedToolRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Name: "secret", Phase: ToolDispatched, CancelMode: CancelAbortMode,
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "c1", Phase: ToolSettled, Outcome: ToolDenied, CancelMode: CancelNoneMode,
	}})
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func TestToolDeniedEvent(t *testing.T) {
	log := &eventRecorder{}
	a, err := Init(Config{Runner: &deniedToolRunner{}, MailboxSize: 64}, log.sink)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(Text("go")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })
	if err := a.FlushEvents(context.Background()); err != nil {
		t.Fatal(err)
	}

	evs := log.snapshot()
	var denied []Event
	ended := 0
	for _, ev := range evs {
		switch ev.Type {
		case EventToolDenied:
			denied = append(denied, ev)
		case EventToolEnded:
			ended++
		}
	}
	if len(denied) != 1 {
		t.Fatalf("tool_call_denied events = %d, want 1 (%v)", len(denied), eventTypes(evs))
	}
	if ended != 0 {
		t.Fatalf("tool_call_ended events = %d, want 0 for denied call", ended)
	}
	state, ok := denied[0].Data.(ToolCallState)
	if !ok {
		t.Fatalf("denied payload = %T, want ToolCallState", denied[0].Data)
	}
	if state.CallID != "c1" || state.Name != "secret" || state.Phase != ToolSettled || state.Outcome != ToolDenied {
		t.Fatalf("denied payload = %+v", state)
	}

	// state_changed：dispatched -> settled，reason 固定 tool_denied。
	var found bool
	for _, ev := range evs {
		if ev.Type != EventStateChanged {
			continue
		}
		sc, ok := ev.Data.(StateChanged)
		if !ok || sc.Scope != "tool" || sc.ID != "c1" {
			continue
		}
		if sc.From == string(ToolDispatched) && sc.To == string(ToolSettled) {
			found = true
			if sc.Reason != "tool_denied" {
				t.Fatalf("state_changed reason = %q, want tool_denied", sc.Reason)
			}
		}
	}
	if !found {
		t.Fatalf("missing tool dispatched->settled state_changed in %v", eventTypes(evs))
	}

	// 快照：轮结束后 Chat.Inflight 清空，但 Turn.Inflight 保留 settled/denied，
	// 且 Name 从首个 update 保留下来（审计/UI 可见）。
	snap := c.Snapshot()
	if len(snap.Turns) != 1 {
		t.Fatalf("turns = %+v, want 1", snap.Turns)
	}
	inflight := snap.Turns[0].Inflight
	if len(inflight) != 1 {
		t.Fatalf("turn inflight = %+v, want 1", inflight)
	}
	tc := inflight[0]
	if tc.Name != "secret" || tc.Phase != ToolSettled || tc.Outcome != ToolDenied {
		t.Fatalf("inflight = %+v, want name=secret settled/denied", tc)
	}
}
