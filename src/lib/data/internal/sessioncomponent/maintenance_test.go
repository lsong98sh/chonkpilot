// maintenance_test.go —— 启动清理（`CleanupStale`）的 L1（P4-2 批次 A）：
// running 轮次 → interrupted（计数）/ tool_pair 非终态收敛（含 content.result.status 同源）/
// inbox 终态 TTL（pending 永不删、时间不可解析保守保留）/ 目录库空跑不报错。
package sessioncomponent

import (
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// fixedClock 是固定时钟（UTC）。
type fixedClock struct{ t time.Time }

func (f fixedClock) Now() time.Time { return f.t }

// newMaintenanceFixture 造组件（固定时钟 2026-10-31 12:00 UTC）+ 对话库。
func newMaintenanceFixture(t *testing.T) (*Component, *store.Memory, string) {
	t.Helper()
	st := store.NewMemory()
	clock := fixedClock{t: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)}
	c, err := New(Options{Store: st, Clock: clock})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const dialogID = "dlg-m"
	// 建库（OpenDialog 不存在则创建）。
	_, release, err := st.OpenDialog(dialogID)
	if err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	release()
	return c, st, dialogID
}

// tsAt 以固定基准偏移生成纳秒时间串。
func tsAt(d time.Duration) string {
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	return base.Add(d).Format(store.RFC3339FixedNano)
}

// readTurn 读一条 turns 行（清理断言用）。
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

func TestCleanupStaleTurns(t *testing.T) {
	c, st, dialogID := newMaintenanceFixture(t)
	putRow(t, st, dialogID, "turns", "run-1", store.Record{
		"turn_id": "run-1", "session_id": "s", "status": TurnRunning, "created_at": tsAt(0),
	})
	putRow(t, st, dialogID, "turns", "done-1", store.Record{
		"turn_id": "done-1", "session_id": "s", "status": "done", "created_at": tsAt(0),
	})

	n, err := c.CleanupStale(CleanupStaleCmd{DialogID: dialogID})
	if err != nil {
		t.Fatalf("CleanupStale: %v", err)
	}
	if n != 1 {
		t.Fatalf("应只收敛 1 条 running 轮次：got=%d", n)
	}
	rec := readTurn(t, st, dialogID, "run-1")
	if sval(rec["status"]) != "interrupted" || sval(rec["finish_reason"]) != "interrupted" {
		t.Fatalf("running 轮次应收敛为 interrupted：%v", rec)
	}
	if got := sval(readTurn(t, st, dialogID, "done-1")["status"]); got != "done" {
		t.Fatalf("终态轮次不应被改：%q", got)
	}
}

func TestCleanupStaleToolPairs(t *testing.T) {
	c, st, dialogID := newMaintenanceFixture(t)
	putRow(t, st, dialogID, "messages", "m1", store.Record{
		"message_id": "m1", "session_id": "s", "turn_id": "t", "role": "tool", "tool_call_status": toolStatusPending,
		"content":    `{"call":{"tool_call_id":"c1","name":"w1"},"result":{"content":"r1","status":"pending"}}`,
		"created_at": tsAt(0),
	})
	putRow(t, st, dialogID, "messages", "m2", store.Record{
		"message_id": "m2", "session_id": "s", "turn_id": "t", "role": "tool", "tool_call_status": toolStatusRunning,
		"content":    `{"call":{"tool_call_id":"c2","name":"w2"}}`,
		"created_at": tsAt(0),
	})
	putRow(t, st, dialogID, "messages", "m3", store.Record{
		"message_id": "m3", "session_id": "s", "turn_id": "t", "role": "tool", "tool_call_status": "completed",
		"content":    `{"call":{"tool_call_id":"c3","name":"w3"},"result":{"content":"r3","status":"completed"}}`,
		"created_at": tsAt(0),
	})

	if _, err := c.CleanupStale(CleanupStaleCmd{DialogID: dialogID}); err != nil {
		t.Fatalf("CleanupStale: %v", err)
	}
	read := func(id string) store.Record {
		db, release, err := st.ExistingDialog(dialogID)
		if err != nil {
			t.Fatalf("ExistingDialog: %v", err)
		}
		defer release()
		var rec store.Record
		if _, err := db.Table("messages").Get(id, &rec); err != nil {
			t.Fatalf("读 messages/%s: %v", id, err)
		}
		return rec
	}
	for _, id := range []string{"m1", "m2"} {
		rec := read(id)
		if sval(rec["tool_call_status"]) != toolStatusInterrupted {
			t.Fatalf("%s 状态列应为 interrupted：%v", id, rec)
		}
		if sval(rec["session_id"]) != "s" {
			t.Fatalf("%s 其余字段被破坏：%v", id, rec)
		}
	}
	// result 段存在时同步 status（content 原样保留）
	if tc, ok := parseToolContent(sval(read("m1")["content"])); !ok || tc.Result == nil ||
		tc.Result.Status != toolStatusInterrupted || tc.Result.Content != "r1" {
		t.Fatalf("m1 content.result 应同步 interrupted 且内容保留：%v", read("m1")["content"])
	}
	if got := sval(read("m3")["tool_call_status"]); got != "completed" {
		t.Fatalf("终态行不应被改：%q", got)
	}
}

func TestCleanupStaleInboxTTL(t *testing.T) {
	c, st, dialogID := newMaintenanceFixture(t)
	rows := map[string]store.Record{
		"old-consumed":   {"session_id": "s", "status": "consumed", "created_at": tsAt(-10 * 24 * time.Hour), "updated_at": tsAt(-8 * 24 * time.Hour)},
		"old-discarded":  {"session_id": "s", "status": "discarded", "created_at": tsAt(-10 * 24 * time.Hour), "updated_at": tsAt(-8 * 24 * time.Hour)},
		"old-no-updated": {"session_id": "s", "status": "consumed", "created_at": tsAt(-9 * 24 * time.Hour)},
		"old-pending":    {"session_id": "s", "status": "pending", "created_at": tsAt(-30 * 24 * time.Hour)},
		"new-consumed":   {"session_id": "s", "status": "consumed", "created_at": tsAt(-2 * 24 * time.Hour), "updated_at": tsAt(-1 * 24 * time.Hour)},
		"bad-ts":         {"session_id": "s", "status": "consumed", "created_at": "not-a-time", "updated_at": "not-a-time"},
	}
	for k, r := range rows {
		// 用 Insert（Upsert 会给缺 updated_at 的行补当前时间，干扰 TTL 用例）。
		db, release, err := st.ExistingDialog(dialogID)
		if err != nil {
			t.Fatalf("ExistingDialog: %v", err)
		}
		err = db.Table("inbox_items").Insert(k, r)
		release()
		if err != nil {
			t.Fatalf("insert inbox/%s: %v", k, err)
		}
	}

	if _, err := c.CleanupStale(CleanupStaleCmd{DialogID: dialogID}); err != nil {
		t.Fatalf("CleanupStale: %v", err)
	}
	for _, k := range []string{"old-consumed", "old-discarded", "old-no-updated"} {
		if rowExists(t, st, dialogID, "inbox_items", k) {
			t.Fatalf("%s 超期终态行应被 TTL 清理", k)
		}
	}
	for _, k := range []string{"old-pending", "new-consumed", "bad-ts"} {
		if !rowExists(t, st, dialogID, "inbox_items", k) {
			t.Fatalf("%s 不应被 TTL 清理", k)
		}
	}
}

func TestCleanupStaleCatalogNoop(t *testing.T) {
	c, _, _ := newMaintenanceFixture(t)
	n, err := c.CleanupStale(CleanupStaleCmd{})
	if err != nil {
		t.Fatalf("目录库空跑不应报错: %v", err)
	}
	if n != 0 {
		t.Fatalf("空目录库不应有清理计数：got=%d", n)
	}
}
