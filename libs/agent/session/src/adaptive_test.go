// 四步压缩策略（2026-11-14）的组件侧纯函数用例：
//   - 2.1 全量 / 2.2 简化投影（当前轮不得被简化）；
//   - 2.3 压缩输入构造（去 system + 末尾追加要求）；
//   - 摘要快照的 CAS 写入口径。
package session

import (
	"context"
	"testing"
)

func adaptiveHistory() []Message {
	return []Message{
		{Role: "system", Content: "SYS"},
		{Role: "user", Kind: "text", Content: "q1"},
		{Role: "assistant", Content: "a1", Reasoning: "思考1"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{mkToolCall("c1", "read", "{}")}},
		{Role: "tool", ToolCallID: "c1", Content: "工具结果"},
		{Role: "user", Kind: "text", Content: "q2"},
		{Role: "assistant", Content: "a2"},
	}
}

// TestProjectSimplifiedKeepsCurrentTurn：历史轮简化（去 reasoning / tool_calls / tool 结果），
// 当前轮（最后一轮）保持完整原文。
func TestProjectSimplifiedKeepsCurrentTurn(t *testing.T) {
	hist := adaptiveHistory()
	current := []Message{
		{Role: "user", Kind: "text", Content: "q-now"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{mkToolCall("c2", "write", "{}")}},
		{Role: "tool", ToolCallID: "c2", Content: "写结果"},
	}
	all := append(append([]Message{}, hist...), current...)
	out := ProjectSimplified(all, 2) // 历史 2 轮（q1 / q2），当前轮 q-now

	for _, m := range out {
		if m.Role == "tool" && m.ToolCallID != "c2" {
			t.Fatalf("历史轮的 tool 结果应被去掉: %+v", m)
		}
	}
	// 历史 assistant 的 reasoning / tool_calls 被清；当前轮 assistant 保持。
	var sawCurrentToolCall, sawHistoryText bool
	for _, m := range out {
		if m.Content == "q-now" {
			sawHistoryText = true
		}
		if len(m.ToolCalls) > 0 && m.ToolCalls[0].ID == "c2" {
			sawCurrentToolCall = true
		}
	}
	if !sawHistoryText || !sawCurrentToolCall {
		t.Fatalf("当前轮应完整保留: %+v", out)
	}
	for _, m := range out {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 && m.ToolCalls[0].ID == "c1" {
			t.Fatalf("历史轮的 tool_calls 应被去掉: %+v", m)
		}
		if m.Reasoning != "" && m.Content == "a1" {
			t.Fatalf("历史轮的 reasoning 应被去掉: %+v", m)
		}
	}
}

// TestHistoryAndCurrent：最后一轮 = 当前轮；前导 system 归入 history。
func TestHistoryAndCurrent(t *testing.T) {
	h, cur, n, ok := HistoryAndCurrent(adaptiveHistory())
	if !ok || n != 1 {
		t.Fatalf("应切出 1 个历史轮，got ok=%v histTurns=%d", ok, n)
	}
	if len(h) == 0 || h[0].Role != "system" {
		t.Fatalf("前导 system 应保留在 history: %+v", h)
	}
	if len(cur) != 2 || cur[0].Content != "q2" {
		t.Fatalf("当前轮应为最后一轮: %+v", cur)
	}
	if _, _, _, ok := HistoryAndCurrent([]Message{{Role: "system", Content: "S"}}); ok {
		t.Fatal("无 user 轮边界 → ok=false")
	}
}

// TestComposerModeFullAndSimplified：ModeFull 全量原文；ModeSimplified 历史简化 / 当前完整；
// Usage.Current 计入当前轮，Total = Fixed + History + Current。
func TestComposerModeFullAndSimplified(t *testing.T) {
	hist := adaptiveHistory()
	cur := []Message{{Role: "user", Kind: "text", Content: "q-now"}}
	c := &Composer{
		History: fakeHistory{h: History{Messages: hist, TurnTokens: []TurnToken{
			{TurnID: "t1"}, {TurnID: "t2"},
		}, TurnMessages: cur}},
		Layers: fakeLayers{text: "SYS"},
		Guides: &fakeGuides{},
		Policy: fakePolicy{},
		Tools:  fakeTools{},
	}
	full := c.Build(context.Background(), Request{CurrentTurnID: "t-cur", Mode: ModeFull})
	if full.HistTurns() != 2 || full.LastTurnID != "t2" {
		t.Fatalf("全量分组不符: histTurns=%d last=%q", full.HistTurns(), full.LastTurnID)
	}
	if len(full.Context.Messages) != len(hist)+len(cur) {
		t.Fatalf("ModeFull 应为全部原文: %d", len(full.Context.Messages))
	}
	if full.Usage.Current <= 0 || full.Usage.Total != full.Usage.Fixed+full.Usage.History+full.Usage.Current {
		t.Fatalf("Usage 口径不符: %+v", full.Usage)
	}

	simp := c.Build(context.Background(), Request{CurrentTurnID: "t-cur", Mode: ModeSimplified})
	if simp.Usage.Total >= full.Usage.Total {
		t.Fatalf("简化后总 token 应下降: full=%+v simplified=%+v", full.Usage, simp.Usage)
	}
	if simp.Usage.Current != full.Usage.Current {
		t.Fatalf("当前轮不应被简化: full.Current=%d simp.Current=%d", full.Usage.Current, simp.Usage.Current)
	}
	if len(simp.Context.Messages) >= len(full.Context.Messages) {
		t.Fatalf("简化后消息条数应减少: full=%d simp=%d", len(full.Context.Messages), len(simp.Context.Messages))
	}
}

// TestCompressionInput：去 system（系统提示词），保留既有摘要，末尾**追加** user 要求。
func TestCompressionInput(t *testing.T) {
	hist := []Message{
		{Role: "system", Content: "SYS"},
		{Role: "system", Content: SummaryPrefix + "旧摘要"},
		{Role: "user", Kind: "text", Content: "q1"},
		{Role: "assistant", Content: "a1"},
	}
	out := CompressionInput(hist, "REQ")
	if len(out) != 4 {
		t.Fatalf("应去系统提示词、保留旧摘要 + 追加要求: %+v", out)
	}
	if out[0].Content != SummaryPrefix+"旧摘要" || out[1].Content != "q1" ||
		out[2].Content != "a1" || out[3].Role != "user" || out[3].Content != "REQ" {
		t.Fatalf("压缩输入不符: %+v", out)
	}
	if got := CompressionInput([]Message{{Role: "system", Content: "S"}}, "REQ"); got != nil {
		t.Fatalf("无历史消息 → nil: %+v", got)
	}
}

// fakeSnapshotStore 内存快照端口（CAS 用例）。
type fakeSnapshotStore struct{ cur Snapshot }

func (f *fakeSnapshotStore) Current(context.Context) (Snapshot, error) { return f.cur, nil }

func (f *fakeSnapshotStore) Commit(_ context.Context, snap Snapshot) error {
	f.cur = snap
	return nil
}

// TestCommitSummaryCAS：CAS 命中 → 写 `[system 摘要]`；基准不符 → 丢弃。
func TestCommitSummaryCAS(t *testing.T) {
	st := &fakeSnapshotStore{cur: Snapshot{Found: true, Turn: "t2"}}
	msg := SummaryMessage("摘要", map[string]any{"compress": map[string]any{"compressed_from": "t2"}})
	res, err := CommitSummary(context.Background(), st, "t2", msg)
	if err != nil {
		t.Fatalf("CommitSummary: %v", err)
	}
	if !res.Written || res.Messages != 1 {
		t.Fatalf("CAS 命中应写入 1 条摘要: %+v", res)
	}
	if len(st.cur.Messages) != 1 || st.cur.Messages[0].Content != SummaryPrefix+"摘要" {
		t.Fatalf("快照应为 [system 摘要]: %+v", st.cur)
	}

	st2 := &fakeSnapshotStore{cur: Snapshot{Found: true, Turn: "t9"}}
	res2, err := CommitSummary(context.Background(), st2, "t2", msg)
	if err != nil {
		t.Fatalf("CommitSummary: %v", err)
	}
	if res2.Written || !res2.CASMiss {
		t.Fatalf("CAS 基准不符应丢弃: %+v", res2)
	}
}
