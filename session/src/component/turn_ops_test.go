// turn_ops_test.go —— 轮次域补充 API 的 L1（P4-2 批次「turn/message」）：
// TurnSetSummary / TurnComplete（单事务 RMW、行缺失不建残行、token 指针语义、状态白名单）。
package component

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// newTurnOpsFixture 造一个组件 + 对话库 + 一条 turns 行。
func newTurnOpsFixture(t *testing.T) (*Component, *store.Memory, string, string) {
	t.Helper()
	st := store.NewMemory()
	c, err := New(Options{Store: st})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const dialogID, turnID = "dlg-1", "turn-1"
	putRow(t, st, dialogID, "sessions", "sess-1", store.Record{
		"session_id": "sess-1", "title": "t", "kind": "single",
		"created_at": "2026-10-31T00:00:00.000000000Z", "updated_at": "2026-10-31T00:00:00.000000000Z",
	})
	putRow(t, st, dialogID, "turns", turnID, store.Record{
		"turn_id": turnID, "session_id": "sess-1", "status": TurnRunning,
		"created_at": "2026-10-31T00:00:00.000000000Z", "updated_at": "2026-10-31T00:00:00.000000000Z",
	})
	return c, st, dialogID, turnID
}

// numOf 把记录里的数值统一成 int（内存 Store 读回的 JSON 数字为 float64）。
func numOf(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

func readTurn(t *testing.T, st *store.Memory, dialogID, turnID string) store.Record {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	defer release()
	var rec store.Record
	if _, err := db.Table("turns").Get(turnID, &rec); err != nil {
		t.Fatalf("读 turns: %v", err)
	}
	return rec
}

func TestTurnSetSummary(t *testing.T) {
	c, st, dialogID, turnID := newTurnOpsFixture(t)
	if err := c.TurnSetSummary(TurnSetSummaryCmd{DialogID: dialogID, TurnID: turnID, Summary: "摘要A"}); err != nil {
		t.Fatalf("TurnSetSummary: %v", err)
	}
	if got := sval(readTurn(t, st, dialogID, turnID)["summary"]); got != "摘要A" {
		t.Fatalf("summary=%q want 摘要A", got)
	}
	// 行不存在 → 不写、不建残行
	if err := c.TurnSetSummary(TurnSetSummaryCmd{DialogID: dialogID, TurnID: "ghost", Summary: "x"}); err != nil {
		t.Fatalf("缺失行应静默放弃: %v", err)
	}
	if rowExists(t, st, dialogID, "turns", "ghost") {
		t.Fatalf("不得建残行")
	}
	// 参数校验
	if err := c.TurnSetSummary(TurnSetSummaryCmd{TurnID: turnID}); err == nil {
		t.Fatalf("缺 dialog_id 应报错")
	}
}

func TestTurnComplete(t *testing.T) {
	c, st, dialogID, turnID := newTurnOpsFixture(t)
	full, brief := 120, 30
	if err := c.TurnComplete(TurnCompleteCmd{
		DialogID: dialogID, TurnID: turnID, Status: "done", FinishReason: "stop",
		FullTokens: &full, BriefTokens: &brief,
	}); err != nil {
		t.Fatalf("TurnComplete: %v", err)
	}
	rec := readTurn(t, st, dialogID, turnID)
	if sval(rec["status"]) != "done" || sval(rec["finish_reason"]) != "stop" {
		t.Fatalf("status/finish_reason = %v/%v", rec["status"], rec["finish_reason"])
	}
	if n, ok := numOf(rec["full_tokens"]); !ok || n != full {
		t.Fatalf("full_tokens=%v want %d", rec["full_tokens"], full)
	}
	// 指针 nil = 不写该键（既有 token 不被清零）
	if err := c.TurnComplete(TurnCompleteCmd{DialogID: dialogID, TurnID: turnID, Status: "running"}); err != nil {
		t.Fatalf("TurnComplete(running): %v", err)
	}
	rec = readTurn(t, st, dialogID, turnID)
	if n, ok := numOf(rec["full_tokens"]); !ok || n != full {
		t.Fatalf("nil 指针不得覆盖既有 token: %v", rec["full_tokens"])
	}
	// 状态白名单
	if err := c.TurnComplete(TurnCompleteCmd{DialogID: dialogID, TurnID: turnID, Status: "bogus"}); err == nil {
		t.Fatalf("非法状态应报错")
	}
	// 缺失行 → 静默放弃
	if err := c.TurnComplete(TurnCompleteCmd{DialogID: dialogID, TurnID: "ghost", Status: "done"}); err != nil {
		t.Fatalf("缺失行应静默放弃: %v", err)
	}
}
