// history_test.go —— 历史分页（`TurnHistory`）的 L1（P4-2 批次 A）：
// 默认目标 / 达标提前停 + has_more / before_turn_id 翻页 / 轮内消息升序 / 缺库报错。
package sessioncomponent

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// newHistoryFixture 造组件 + 3 轮（t1/t2/t3）+ 3 条消息（t1: m1,m2；t2: m3；t3: 无）。
func newHistoryFixture(t *testing.T) (*Component, *store.Memory, string) {
	t.Helper()
	st := store.NewMemory()
	c, err := New(Options{Store: st})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const dialogID = "dlg-h"
	for i, tid := range []string{"t1", "t2", "t3"} {
		putRow(t, st, dialogID, "turns", tid, store.Record{
			"turn_id": tid, "session_id": "sess-1", "status": "done",
			"created_at": "2026-10-31T00:00:0" + string(rune('1'+i)) + ".000000000Z",
			"updated_at": "2026-10-31T00:00:0" + string(rune('1'+i)) + ".000000000Z",
		})
	}
	msgs := map[string]struct{ turn, created string }{
		"m1": {"t1", "2026-10-31T00:00:01.100000000Z"},
		"m2": {"t1", "2026-10-31T00:00:01.200000000Z"},
		"m3": {"t2", "2026-10-31T00:00:02.100000000Z"},
	}
	for id, m := range msgs {
		putRow(t, st, dialogID, "messages", id, store.Record{
			"message_id": id, "session_id": "sess-1", "turn_id": m.turn, "role": "user",
			"content": id, "created_at": m.created,
		})
	}
	return c, st, dialogID
}

// turnIDs 取结果里的轮次 id 序列（断言顺序用）。
func turnIDs(res TurnHistoryResult) []string {
	out := make([]string, 0, len(res.Turns))
	for _, r := range res.Turns {
		out = append(out, turnIDOf(r))
	}
	return out
}

// msgIDs 取结果里的消息 id 序列（断言顺序用）。
func msgIDs(res TurnHistoryResult) []string {
	out := make([]string, 0, len(res.Messages))
	for _, r := range res.Messages {
		out = append(out, sval(r["message_id"]))
	}
	return out
}

func eqStrings(a, b []string) bool {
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

func TestTurnHistoryDefault(t *testing.T) {
	c, _, dialogID := newHistoryFixture(t)
	res, err := c.TurnHistory(TurnHistoryCmd{DialogID: dialogID, SessionID: "sess-1"})
	if err != nil {
		t.Fatalf("TurnHistory: %v", err)
	}
	if got := turnIDs(res); !eqStrings(got, []string{"t1", "t2", "t3"}) {
		t.Fatalf("轮次应按 created_at 升序：%v", got)
	}
	if got := msgIDs(res); !eqStrings(got, []string{"m1", "m2", "m3"}) {
		t.Fatalf("消息应按轮序、轮内升序：%v", got)
	}
	if res.HasMore {
		t.Fatal("未达标不应置 has_more")
	}
}

func TestTurnHistoryTargetAndHasMore(t *testing.T) {
	c, _, dialogID := newHistoryFixture(t)
	// 目标 1 条消息：从最新往回 t3(0) → t2(1)，下一轮进入前判定达标 → has_more。
	res, err := c.TurnHistory(TurnHistoryCmd{DialogID: dialogID, SessionID: "sess-1", TargetMessages: 1})
	if err != nil {
		t.Fatalf("TurnHistory: %v", err)
	}
	if got := turnIDs(res); !eqStrings(got, []string{"t2", "t3"}) {
		t.Fatalf("应只取最新累计到目标的两轮：%v", got)
	}
	if got := msgIDs(res); !eqStrings(got, []string{"m3"}) {
		t.Fatalf("消息应只含已选轮次：%v", got)
	}
	if !res.HasMore {
		t.Fatal("还有更早轮次未取 → has_more 应为 true")
	}
}

func TestTurnHistoryBeforeTurnID(t *testing.T) {
	c, _, dialogID := newHistoryFixture(t)
	res, err := c.TurnHistory(TurnHistoryCmd{
		DialogID: dialogID, SessionID: "sess-1", BeforeTurnID: "t2",
	})
	if err != nil {
		t.Fatalf("TurnHistory: %v", err)
	}
	// before_turn_id=t2 → 语义为「**严格早于** t2」（命中轮自身也跳过，与数据面同实现）。
	if got := turnIDs(res); !eqStrings(got, []string{"t1"}) {
		t.Fatalf("翻页应跳过 t2 及其后：%v", got)
	}
	if got := msgIDs(res); !eqStrings(got, []string{"m1", "m2"}) {
		t.Fatalf("翻页消息不符：%v", got)
	}
}

func TestTurnHistoryValidation(t *testing.T) {
	c, _, dialogID := newHistoryFixture(t)
	if _, err := c.TurnHistory(TurnHistoryCmd{SessionID: "sess-1"}); err == nil {
		t.Fatal("缺 dialog_id 应报错")
	}
	if _, err := c.TurnHistory(TurnHistoryCmd{DialogID: dialogID}); err == nil {
		t.Fatal("缺 session_id 应报错")
	}
	if _, err := c.TurnHistory(TurnHistoryCmd{DialogID: "missing", SessionID: "sess-1"}); err == nil {
		t.Fatal("对话库缺失应报错（读路径不建库）")
	}
}
