// 本文件覆盖 P3.9 / G14 / B14：request envelope 的冻结、持久化、fork 复制与
// 上下文哈希稳定性。
package agent

import (
	"context"
	"slices"
	"testing"
	"time"
)

func assertEnvelopeEqual(t *testing.T, got *RequestEnvelope, want RequestEnvelope) {
	t.Helper()
	if got == nil {
		t.Fatal("request envelope is nil")
	}
	if got.TurnID != want.TurnID || got.Model != want.Model || got.Agent != want.Agent ||
		got.Role != want.Role || got.Effort != want.Effort ||
		got.MessageCount != want.MessageCount || got.ContextHash != want.ContextHash {
		t.Fatalf("envelope = %+v, want %+v", *got, want)
	}
	if !slices.Equal(got.Tools, want.Tools) {
		t.Fatalf("envelope tools = %v, want %v", got.Tools, want.Tools)
	}
	if !got.CapturedAt.Equal(want.CapturedAt) {
		t.Fatalf("captured_at = %v, want %v", got.CapturedAt, want.CapturedAt)
	}
}

func TestRequestEnvelopeFrozenAndPersisted(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	runner := NewRecordingRunner(
		TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "one"}}},
		TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "two"}}},
	)
	a1, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a1.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Scope: scope, Storage: StorageExternal})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Send(Text("hello",
		WithLLM("gpt-x"),
		WithAgent("planner"),
		WithRole("lead"),
		WithThinking(ThinkingConfig{Effort: "high"}),
		WithTools(ToolSelector{Allow: []string{"write", "read"}}),
	)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	snap := c.Snapshot()
	turn := snap.Turns[0]
	if turn.Request == nil {
		t.Fatal("turn.Request is nil")
	}
	want := *turn.Request
	if want.TurnID != turn.TurnID {
		t.Fatalf("envelope turn_id = %q, want %q", want.TurnID, turn.TurnID)
	}
	if want.Model != "gpt-x" || want.Agent != "planner" || want.Role != "lead" || want.Effort != "high" {
		t.Fatalf("envelope head = %+v", want)
	}
	if !slices.Equal(want.Tools, []string{"read", "write"}) {
		t.Fatalf("envelope tools = %v, want [read write] (sorted)", want.Tools)
	}
	if want.MessageCount != 1 {
		t.Fatalf("message_count = %d, want 1 (the user message only)", want.MessageCount)
	}
	if want.ContextHash == "" {
		t.Fatal("context_hash is empty")
	}
	if want.CapturedAt.IsZero() {
		t.Fatal("captured_at is zero")
	}

	// 只读查询 helper 返回同一份冻结值。
	got, ok := c.RequestEnvelope(turn.TurnID)
	if !ok {
		t.Fatal("RequestEnvelope not found")
	}
	assertEnvelopeEqual(t, &got, want)
	if _, ok := c.RequestEnvelope("nope"); ok {
		t.Fatal("RequestEnvelope should be false for unknown turn")
	}

	// 继续对话：旧 turn 的 envelope 必须保持不变。
	if _, err := c.Send(Text("second")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })
	after := c.Snapshot()
	assertEnvelopeEqual(t, after.Turns[0].Request, want)

	if err := a1.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Shutdown + Resume：envelope 随快照持久化，恢复后仍在。
	a2, err := Init(Config{Store: store, Runner: NewRecordingRunner()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(context.Background(), c.ID(), WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	resumed := c2.Snapshot()
	var resumedTurn *TurnState
	for i := range resumed.Turns {
		if resumed.Turns[i].TurnID == turn.TurnID {
			resumedTurn = &resumed.Turns[i]
			break
		}
	}
	if resumedTurn == nil {
		t.Fatalf("turn %q lost on resume", turn.TurnID)
	}
	assertEnvelopeEqual(t, resumedTurn.Request, want)

	// Fork：复制 turn 时 envelope 一并复制。
	forked, err := a2.ForkChat(context.Background(), c.ID(), ForkPoint{})
	if err != nil {
		t.Fatal(err)
	}
	forkSnap := forked.Snapshot()
	var forkTurn *TurnState
	for i := range forkSnap.Turns {
		if forkSnap.Turns[i].TurnID == turn.TurnID {
			forkTurn = &forkSnap.Turns[i]
			break
		}
	}
	if forkTurn == nil {
		t.Fatalf("turn %q missing on fork", turn.TurnID)
	}
	assertEnvelopeEqual(t, forkTurn.Request, want)

	// 原始 agent 的 envelope 不因 fork 改变。
	assertEnvelopeEqual(t, c2.Snapshot().Turns[0].Request, want)
}

func TestRequestEnvelopeHashStable(t *testing.T) {
	base := []Message{
		{ID: "m1", Role: RoleUser, Text: "hello", CreatedAt: time.Unix(1, 0)},
		{Role: RoleAssistant, Text: "hi", CreatedAt: time.Unix(2, 0)},
	}
	sameContent := []Message{
		{ID: "m2", Role: RoleUser, Text: "hello", CreatedAt: time.Unix(9, 0)},
		{Role: RoleAssistant, Text: "hi", CreatedAt: time.Unix(10, 0)},
	}
	if h1, h2 := requestContextHash(base), requestContextHash(sameContent); h1 != h2 {
		t.Fatalf("hash changed on ID/time only: %s vs %s", h1, h2)
	}

	changed := append([]Message(nil), base...)
	changed[0].Text = "hello!"
	if h1, h3 := requestContextHash(base), requestContextHash(changed); h1 == h3 {
		t.Fatalf("hash unchanged after content mutation: %s", h1)
	}

	// tool call 内容参与哈希；仅 call ID 不同而内容相同 → 同哈希。
	argsA := []ToolCall{{ID: "call_a", Name: "read", Arguments: []byte(`{"path":"x"}`)}}
	argsB := []ToolCall{{ID: "call_b", Name: "read", Arguments: []byte(`{"path":"x"}`)}}
	withCallA := []Message{{Role: RoleAssistant, ToolCalls: argsA}}
	withCallB := []Message{{Role: RoleAssistant, ToolCalls: argsB}}
	if h1, h2 := requestContextHash(withCallA), requestContextHash(withCallB); h1 != h2 {
		t.Fatalf("hash changed on tool call ID only: %s vs %s", h1, h2)
	}
	differentArgs := []Message{{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_a", Name: "read", Arguments: []byte(`{"path":"y"}`)}}}}
	if h1, h4 := requestContextHash(withCallA), requestContextHash(differentArgs); h1 == h4 {
		t.Fatalf("hash unchanged after tool argument mutation: %s", h1)
	}
}
