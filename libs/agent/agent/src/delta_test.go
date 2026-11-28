// 流式增量（瞬态 delta 通道）的语义测试：顺序/补齐字段、不落 Store、慢订阅者丢帧、
// 订阅关闭、internal/run 转发。事件日志与快照不因 delta 改变（无 Seq/Revision 抖动）。
package agent

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// deltaScriptRunner 在一次 step 里发若干增量后返回最终文本。
type deltaScriptRunner struct {
	texts     []string
	reasoning string
}

func (r *deltaScriptRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if req.OnDelta != nil {
		for i, text := range r.texts {
			step := i % 2 // 第二步的 delta 用于验证 Step 原样透传
			req.OnDelta(MessageDelta{Text: text, Step: step})
		}
		if r.reasoning != "" {
			req.OnDelta(MessageDelta{Reasoning: r.reasoning})
		}
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "final"}}}, nil
}

// drainDeltas 收集到轮末（idle）为止已到达的 delta；不等待通道关闭。
func drainDeltas(t *testing.T, sub *DeltaSubscription) []MessageDelta {
	t.Helper()
	var out []MessageDelta
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case d, ok := <-sub.C:
			if !ok {
				return out
			}
			out = append(out, d)
		case <-timer.C:
			return out
		}
	}
}

func TestDeltaStreamFillsIDsAndSkipsStore(t *testing.T) {
	scope := Scope{Tenant: "delta", Project: "stream"}
	runner := &deltaScriptRunner{texts: []string{"he", "llo"}, reasoning: "think"}
	_, c, store := confNewExternalChat(t, Config{Runner: runner}, scope)

	sub := c.SubscribeDeltas(8)
	defer sub.Close()
	before := c.Snapshot()

	if _, err := c.Send(Text("stream")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })
	deltas := drainDeltas(t, sub)
	if len(deltas) != 3 {
		t.Fatalf("deltas = %d (%+v)", len(deltas), deltas)
	}
	turnID := c.Snapshot().Turns[0].TurnID
	if deltas[0].Text != "he" || deltas[0].TurnID != turnID || deltas[0].ChatID != c.ID() || deltas[0].Step != 0 {
		t.Fatalf("delta[0] = %+v", deltas[0])
	}
	if deltas[1].Text != "llo" || deltas[1].Step != 1 {
		t.Fatalf("delta[1] = %+v", deltas[1])
	}
	if deltas[2].Reasoning != "think" || deltas[2].Text != "" {
		t.Fatalf("delta[2] = %+v", deltas[2])
	}
	for _, d := range deltas {
		if d.Dropped != 0 {
			t.Fatalf("unexpected dropped marker: %+v", d)
		}
	}

	// 瞬态：不写 Store 事件、不占 Seq、不改变快照 Revision 连续性。
	lc, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range lc.Events {
		if ev.Type == EventLLMDelta || ev.Type == EventLLMReasoning {
			t.Fatalf("delta leaked into event log: %+v", ev)
		}
	}
	if lc.Revision != lc.Snapshot.Revision {
		t.Fatalf("revision diverged: loaded=%d snapshot=%d", lc.Revision, lc.Snapshot.Revision)
	}
	after := c.Snapshot()
	if after.Revision <= before.Revision {
		t.Fatalf("turn produced no events? before=%d after=%d", before.Revision, after.Revision)
	}
	if lateTextIndex(after.Messages, "final") < 0 {
		t.Fatalf("final assistant missing: %+v", after.Messages)
	}
}

func TestDeltaSlowSubscriberDropsWithoutBlocking(t *testing.T) {
	const n = 40
	texts := make([]string, n)
	for i := range texts {
		texts[i] = fmt.Sprintf("d%d", i)
	}
	runner := &deltaScriptRunner{texts: texts}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	sub := c.SubscribeDeltas(1) // 极小缓冲：不读就必然丢帧
	defer sub.Close()
	if _, err := c.Send(Text("burst")); err != nil {
		t.Fatal(err)
	}
	// 发布必须非阻塞：轮子在订阅者不读的情况下正常收口。
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })

	got := drainDeltas(t, sub)
	if len(got) == 0 {
		t.Fatalf("no delta delivered (channel=%d)", cap(sub.C))
	}
	last := got[len(got)-1]
	if last.Text != texts[n-1] {
		t.Fatalf("last delta = %+v, want %q", last, texts[n-1])
	}
	var dropped uint64
	for _, d := range got {
		dropped += d.Dropped
	}
	if dropped == 0 {
		t.Fatalf("expected drop marker on slow subscriber, got %+v", got)
	}
}

func TestDeltaSubscriptionCloseAndChatShutdown(t *testing.T) {
	a, err := Init(Config{Runner: &deltaScriptRunner{texts: []string{"x"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	sub := c.SubscribeDeltas(4)
	sub.Close()
	sub.Close() // 幂等
	// Close 后发布静默丢弃（不 panic）。
	if _, err := c.Send(Text("after close")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })
	if _, ok := <-sub.C; ok {
		t.Fatalf("closed subscription delivered: %+v", sub.C)
	}

	// Chat 收口关闭所有未显式关闭的订阅。
	sub2 := c.SubscribeDeltas(4)
	if _, err := c.Delete(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-sub2.C:
		if ok {
			t.Fatal("delta channel not closed on chat delete")
		}
	case <-time.After(confTimeout):
		t.Fatal("delta channel not closed on chat delete (timeout)")
	}
	sub2.Close()
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
