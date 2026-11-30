// ask_test.go —— 未答 ask 回查的 L1（P4-2 批次 D）：
// PendingOnly 过滤 / AskID 精确回查（含终态）/ 无 ask_id 行忽略 / 缺库报错。
package sessioncomponent

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

func newAskFixture(t *testing.T) (*Component, *store.Memory, string) {
	t.Helper()
	st := store.NewMemory()
	c, err := New(Options{Store: st, Clock: fixedClock{t: mustTime()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const dialogID = "dlg-a"
	rows := map[string]store.Record{
		"m-run": {"session_id": "s", "turn_id": "t1", "role": "tool", "ask_id": "ask-1",
			"tool_call_status": "running", "content": `{"call":{"name":"ask_user"}}`,
			"created_at": "2026-10-31T00:00:01.000000000Z"},
		"m-done": {"session_id": "s", "turn_id": "t1", "role": "tool", "ask_id": "ask-2",
			"tool_call_status": "completed", "content": `{"call":{"name":"ask_user"}}`,
			"created_at": "2026-10-31T00:00:02.000000000Z"},
		"m-plain": {"session_id": "s", "turn_id": "t1", "role": "user", "content": "hi",
			"created_at": "2026-10-31T00:00:03.000000000Z"},
	}
	for k, r := range rows {
		putRow(t, st, dialogID, "messages", k, r)
	}
	return c, st, dialogID
}

func TestAskPending(t *testing.T) {
	c, _, dialogID := newAskFixture(t)
	// PendingOnly：只要非终态。
	got, err := c.AskPending(AskPendingCmd{DialogID: dialogID, PendingOnly: true})
	if err != nil {
		t.Fatalf("AskPending: %v", err)
	}
	if len(got) != 1 || sval(got[0]["ask_id"]) != "ask-1" {
		t.Fatalf("PendingOnly 应只回非终态 ask：%v", got)
	}
	// 不加 PendingOnly：两条 ask 行都回。
	all, err := c.AskPending(AskPendingCmd{DialogID: dialogID})
	if err != nil || len(all) != 2 {
		t.Fatalf("应回两条 ask 行：%d err=%v", len(all), err)
	}
	// 精确回查：终态也命中。
	one, err := c.AskPending(AskPendingCmd{DialogID: dialogID, AskID: "ask-2"})
	if err != nil || len(one) != 1 || sval(one[0]["tool_call_status"]) != "completed" {
		t.Fatalf("精确回查应命中终态行：%v err=%v", one, err)
	}
	// 缺库 / 缺 dialog。
	if _, err := c.AskPending(AskPendingCmd{AskID: "ask-1"}); err == nil {
		t.Fatal("缺 dialog_id 应报错")
	}
	if _, err := c.AskPending(AskPendingCmd{DialogID: "missing"}); err == nil {
		t.Fatal("对话库缺失应报错")
	}
}
