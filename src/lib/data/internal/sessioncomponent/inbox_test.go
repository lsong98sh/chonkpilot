// inbox_test.go —— 收件箱与 next_run 的 L1（P4-2 批次 B）：
// 追加（幂等键 / pending 上限 / 主键形状 / 可选键只非空才写）· 列表（缺省 pending / all / 升序）·
// 消费（同事务幂等插入 + 置 consumed / discarded 拒绝 / 缺行报错 / session 回落）·
// 更新（RMW / 缺行静默）· next_run（判上限 + 自增 / 归零删键 / 减一不低于 0 / 缺行）。
package sessioncomponent

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// mustTime 是用例固定时钟（UTC）。
func mustTime() time.Time { return time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC) }

// newInboxFixture 造组件（固定时钟）+ 对话库。
func newInboxFixture(t *testing.T) (*Component, *store.Memory, string) {
	t.Helper()
	st := store.NewMemory()
	c, err := New(Options{Store: st, Clock: fixedClock{t: mustTime()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const dialogID = "dlg-i"
	_, release, err := st.OpenDialog(dialogID)
	if err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	release()
	return c, st, dialogID
}

// inboxRow 读一条 inbox 行（断言用）。
func inboxRow(t *testing.T, st *store.Memory, dialogID, key string) (store.Record, bool) {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	defer release()
	var rec store.Record
	ok, err := db.Table("inbox_items").Get(key, &rec)
	if err != nil {
		t.Fatalf("读 inbox/%s: %v", key, err)
	}
	return rec, ok
}

// msgRow 读一条 messages 行（断言用）。
func msgRow(t *testing.T, st *store.Memory, dialogID, key string) (store.Record, bool) {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	defer release()
	var rec store.Record
	ok, err := db.Table("messages").Get(key, &rec)
	if err != nil {
		t.Fatalf("读 messages/%s: %v", key, err)
	}
	return rec, ok
}

func TestInboxAppend(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	cmd := InboxAppendCmd{
		DialogID: dialogID, SessionID: "s1", Type: "next_turn", Content: "hi", LLM: "m",
	}
	key, err := c.InboxAppend(cmd)
	if err != nil {
		t.Fatalf("InboxAppend: %v", err)
	}
	if !strings.HasPrefix(key, "I") {
		t.Fatalf("主键应为 I + 时间戳口径：%q", key)
	}
	rec, ok := inboxRow(t, st, dialogID, key)
	if !ok {
		t.Fatal("inbox 行未落库")
	}
	if sval(rec["status"]) != "pending" || sval(rec["session_id"]) != "s1" || sval(rec["content"]) != "hi" {
		t.Fatalf("行内容不符：%v", rec)
	}
	if _, has := rec["scenario_id"]; has {
		t.Fatalf("空字段不得落键：%v", rec)
	}

	// 幂等键命中 → 返回既有主键、不新增行。
	cmd.IdempotencyKey = "idem-1"
	first, err := c.InboxAppend(cmd)
	if err != nil {
		t.Fatalf("append idem: %v", err)
	}
	again, err := c.InboxAppend(cmd)
	if err != nil {
		t.Fatalf("append idem again: %v", err)
	}
	if again != first {
		t.Fatalf("幂等键命中应返回既有主键：%q vs %q", again, first)
	}

	// 只有持久 lane（insert / next_turn）可落库；易失 / 未知类型 → E_INVALID。
	for _, bad := range []string{"", "tool_result", "notify", "control", "runtime", "bogus"} {
		if _, err := c.InboxAppend(InboxAppendCmd{
			DialogID: dialogID, SessionID: "s1", Type: bad, Content: "x",
		}); CodeOf(err) != CodeInvalid {
			t.Fatalf("type=%q 应 E_INVALID: %v", bad, err)
		}
	}
}

func TestInboxAppendFull(t *testing.T) {
	c, _, dialogID := newInboxFixture(t)
	for i := 0; i < inboxMaxPending; i++ {
		if _, err := c.InboxAppend(InboxAppendCmd{
			DialogID: dialogID, SessionID: "s1", Type: "insert", Content: "x",
		}); err != nil {
			t.Fatalf("append #%d: %v", i, err)
		}
	}
	if _, err := c.InboxAppend(InboxAppendCmd{
		DialogID: dialogID, SessionID: "s1", Type: "insert", Content: "x",
	}); !errors.Is(err, ErrInboxFull) {
		t.Fatalf("超过 pending 上限应返回 ErrInboxFull：%v", err)
	}
	// 别的会话不受影响。
	if _, err := c.InboxAppend(InboxAppendCmd{
		DialogID: dialogID, SessionID: "s2", Type: "insert", Content: "x",
	}); err != nil {
		t.Fatalf("其他会话不受上限影响: %v", err)
	}
}

// TestInboxAppendConcurrentLimit：并发 append 也不得突破每会话 pending 上限（单事务原子：
// 查重 + 计数 + 插入在同一写事务内完成）。
func TestInboxAppendConcurrentLimit(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	const n = inboxMaxPending * 2
	var wg sync.WaitGroup
	errs := make([]error, n)
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = c.InboxAppend(InboxAppendCmd{
				DialogID: dialogID, SessionID: "s1", Type: "next_turn", Content: "x",
			})
		}(i)
	}
	wg.Wait()

	ok, full := 0, 0
	for i, err := range errs {
		switch {
		case err == nil && ids[i] != "":
			ok++
		case errors.Is(err, ErrInboxFull):
			full++
		default:
			t.Fatalf("append #%d 意外失败：%v", i, err)
		}
	}
	if ok != inboxMaxPending || full != n-inboxMaxPending {
		t.Fatalf("并发上限判定不符：ok=%d full=%d（want %d/%d）", ok, full, inboxMaxPending, n-inboxMaxPending)
	}
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	pending := 0
	_ = db.Table("inbox_items").ForEach(func(_ string, rec store.Record) error {
		if sval(rec["session_id"]) == "s1" && sval(rec["status"]) == "pending" {
			pending++
		}
		return nil
	})
	release()
	if pending != inboxMaxPending {
		t.Fatalf("库内 pending=%d want %d", pending, inboxMaxPending)
	}
}

// TestInboxAppendConcurrentIdempotent：同一幂等键并发 append 只落一行、全部返回同一主键。
func TestInboxAppendConcurrentIdempotent(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	const n = 32
	var wg sync.WaitGroup
	ids := make([]string, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = c.InboxAppend(InboxAppendCmd{
				DialogID: dialogID, SessionID: "s1", Type: "next_turn",
				Content: "x", IdempotencyKey: "idem-concurrent",
			})
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil {
			t.Fatalf("append #%d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("同一幂等键应返回同一主键：%q vs %q", ids[i], ids[0])
		}
	}
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	rows := 0
	_ = db.Table("inbox_items").ForEach(func(_ string, rec store.Record) error {
		if sval(rec["idempotency_key"]) == "idem-concurrent" {
			rows++
		}
		return nil
	})
	release()
	if rows != 1 {
		t.Fatalf("幂等键并发应只落 1 行：%d", rows)
	}
}

func TestInboxList(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	rows := map[string]store.Record{
		"b": {"session_id": "s1", "status": "pending", "content": "b", "created_at": "2026-10-31T00:00:02.000000000Z"},
		"a": {"session_id": "s1", "status": "pending", "content": "a", "created_at": "2026-10-31T00:00:01.000000000Z"},
		"c": {"session_id": "s1", "status": "consumed", "content": "c", "created_at": "2026-10-31T00:00:03.000000000Z"},
		"d": {"session_id": "s2", "status": "pending", "content": "d", "created_at": "2026-10-31T00:00:01.500000000Z"},
	}
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	for k, r := range rows {
		if err := db.Table("inbox_items").Insert(k, r); err != nil {
			t.Fatalf("insert %s: %v", k, err)
		}
	}
	release()

	got, err := c.InboxList(InboxListCmd{DialogID: dialogID, SessionID: "s1"})
	if err != nil {
		t.Fatalf("InboxList: %v", err)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, sval(r[store.KeyField]))
	}
	if !eqStrings(ids, []string{"a", "b"}) {
		t.Fatalf("缺省应只返回本会话 pending 且按 created_at 升序：%v", ids)
	}
	all, err := c.InboxList(InboxListCmd{DialogID: dialogID, SessionID: "s1", Status: "all"})
	if err != nil {
		t.Fatalf("InboxList(all): %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("all 应返回 3 行：%d", len(all))
	}
}

func TestInboxCommit(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	key, err := c.InboxAppend(InboxAppendCmd{DialogID: dialogID, SessionID: "s1", Type: "insert", Content: "hi"})
	if err != nil {
		t.Fatalf("InboxAppend: %v", err)
	}
	msg := store.Record{"role": "user", "content": "hi", "session_id": "s1", "turn_id": "t1"}
	msgKey, err := c.InboxCommit(InboxCommitCmd{
		DialogID: dialogID, InboxID: key, TurnID: "t1", Message: msg,
	})
	if err != nil {
		t.Fatalf("InboxCommit: %v", err)
	}
	if msgKey != "M-INBOX-"+key {
		t.Fatalf("消息主键应为确定性 M-INBOX-<inbox_id>：%q", msgKey)
	}
	if rec, ok := msgRow(t, st, dialogID, msgKey); !ok {
		t.Fatal("消息未落库")
	} else if sval(rec["inbox_id"]) != key || sval(rec["session_id"]) != "s1" || sval(rec["turn_id"]) != "t1" {
		t.Fatalf("消息行字段不符：%v", rec)
	}
	if rec, _ := inboxRow(t, st, dialogID, key); sval(rec["status"]) != "consumed" {
		t.Fatalf("inbox 应置 consumed：%v", rec)
	}

	// 重试幂等：不重复落库、主键不变。
	again, err := c.InboxCommit(InboxCommitCmd{
		DialogID: dialogID, InboxID: key, TurnID: "t1", Message: msg,
	})
	if err != nil || again != msgKey {
		t.Fatalf("重试应幂等：%q err=%v", again, err)
	}
	db, release, _ := st.ExistingDialog(dialogID)
	n := 0
	_ = db.Table("messages").ForEach(func(_ string, _ store.Record) error { n++; return nil })
	release()
	if n != 1 {
		t.Fatalf("重试不应重复落库：messages=%d", n)
	}

	// session 缺省取 inbox 行。
	key2, _ := c.InboxAppend(InboxAppendCmd{DialogID: dialogID, SessionID: "s2", Type: "insert", Content: "y"})
	msgKey2, err := c.InboxCommit(InboxCommitCmd{
		DialogID: dialogID, InboxID: key2, TurnID: "t2",
		Message: store.Record{"role": "user", "content": "y"},
	})
	if err != nil {
		t.Fatalf("InboxCommit(no session): %v", err)
	}
	if rec, _ := msgRow(t, st, dialogID, msgKey2); sval(rec["session_id"]) != "s2" {
		t.Fatalf("session_id 应回落 inbox 行：%v", rec)
	}

	// discarded 拒绝；未知行报错。
	key3, _ := c.InboxAppend(InboxAppendCmd{DialogID: dialogID, SessionID: "s1", Type: "insert", Content: "z"})
	if err := c.InboxUpdate(InboxUpdateCmd{DialogID: dialogID, ID: key3, Status: "discarded"}); err != nil {
		t.Fatalf("InboxUpdate: %v", err)
	}
	if _, err := c.InboxCommit(InboxCommitCmd{
		DialogID: dialogID, InboxID: key3, TurnID: "t3", Message: store.Record{"role": "user", "content": "z"},
	}); !errors.Is(err, ErrInboxDiscarded) {
		t.Fatalf("discarded 应返回 ErrInboxDiscarded：%v", err)
	}
	if _, err := c.InboxCommit(InboxCommitCmd{
		DialogID: dialogID, InboxID: "ghost", TurnID: "t4", Message: store.Record{"role": "user", "content": "z"},
	}); !errors.Is(err, ErrInboxNotFound) {
		t.Fatalf("未知 inbox 应返回 ErrInboxNotFound：%v", err)
	}
}

func TestInboxUpdate(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	key, err := c.InboxAppend(InboxAppendCmd{DialogID: dialogID, SessionID: "s1", Type: "insert", Content: "a"})
	if err != nil {
		t.Fatalf("InboxAppend: %v", err)
	}
	if err := c.InboxUpdate(InboxUpdateCmd{
		DialogID: dialogID, ID: key, Type: "next_turn", TurnID: "t9", Content: "b",
	}); err != nil {
		t.Fatalf("InboxUpdate: %v", err)
	}
	rec, _ := inboxRow(t, st, dialogID, key)
	if sval(rec["type"]) != "next_turn" || sval(rec["turn_id"]) != "t9" || sval(rec["content"]) != "b" {
		t.Fatalf("字段未更新：%v", rec)
	}
	if sval(rec["updated_at"]) == "" {
		t.Fatalf("updated_at 应写入：%v", rec)
	}
	// 缺行报错（不静默成功、不建残行）。
	if err := c.InboxUpdate(InboxUpdateCmd{DialogID: dialogID, ID: "ghost", Status: "consumed"}); CodeOf(err) != CodeTurnNotFound {
		t.Fatalf("缺行应返回 E_TURN_NOT_FOUND: %v", err)
	}
	if _, ok := inboxRow(t, st, dialogID, "ghost"); ok {
		t.Fatal("不得建残行")
	}
	// 终态不可再迁移（pending → consumed 之后不能再改）。
	if err := c.InboxUpdate(InboxUpdateCmd{DialogID: dialogID, ID: key, Status: "consumed"}); err != nil {
		t.Fatalf("pending→consumed 应允许: %v", err)
	}
	if err := c.InboxUpdate(InboxUpdateCmd{DialogID: dialogID, ID: key, Status: "discarded"}); CodeOf(err) != CodeInvalid {
		t.Fatalf("consumed→discarded 应 E_INVALID: %v", err)
	}
}

func TestNextRunCounter(t *testing.T) {
	c, st, dialogID := newInboxFixture(t)
	putRow(t, st, dialogID, "sessions", "s1", store.Record{"session_id": "s1", "parent_id": ""})

	add := func(max int) NextRunCheckAndAddResult {
		t.Helper()
		res, err := c.NextRunCheckAndAdd(NextRunCheckAndAddCmd{DialogID: dialogID, SessionID: "s1", Max: max})
		if err != nil {
			t.Fatalf("NextRunCheckAndAdd: %v", err)
		}
		return res
	}
	if res := add(2); !res.Allowed || res.Count != 1 {
		t.Fatalf("首次应放行且计数 1：%+v", res)
	}
	if res := add(2); !res.Allowed || res.Count != 2 {
		t.Fatalf("第二次应放行且计数 2：%+v", res)
	}
	if res := add(2); res.Allowed || res.Count != 2 {
		t.Fatalf("达上限应拒绝且计数不变：%+v", res)
	}
	if res := add(0); res.Allowed {
		t.Fatalf("max<=0（关闭）应拒绝：%+v", res)
	}
	if n, err := c.NextRunGet(NextRunGetCmd{DialogID: dialogID, SessionID: "s1"}); err != nil || n != 2 {
		t.Fatalf("Get 应为 2：%d err=%v", n, err)
	}
	// 减一 → 1；再减一 → 0 且删键。
	if n, err := c.NextRunDec(NextRunDecCmd{DialogID: dialogID, SessionID: "s1"}); err != nil || n != 1 {
		t.Fatalf("Dec 应为 1：%d err=%v", n, err)
	}
	if n, err := c.NextRunDec(NextRunDecCmd{DialogID: dialogID, SessionID: "s1"}); err != nil || n != 0 {
		t.Fatalf("Dec 到 0：%d err=%v", n, err)
	}
	if n, err := c.NextRunDec(NextRunDecCmd{DialogID: dialogID, SessionID: "s1"}); err != nil || n != 0 {
		t.Fatalf("减一不应低于 0：%d err=%v", n, err)
	}
	db, release, _ := st.ExistingDialog(dialogID)
	var rec store.Record
	_, _ = db.Table("sessions").Get("s1", &rec)
	release()
	if _, has := rec["next_run_count"]; has {
		t.Fatalf("归零应删键：%v", rec)
	}
	// 自增后归零：删键（行形状与从未计数一致）。
	add(5)
	if err := c.NextRunReset(NextRunResetCmd{DialogID: dialogID, SessionID: "s1"}); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if n, _ := c.NextRunGet(NextRunGetCmd{DialogID: dialogID, SessionID: "s1"}); n != 0 {
		t.Fatalf("Reset 后应为 0：%d", n)
	}
	// 会话不存在。
	if res, err := c.NextRunCheckAndAdd(NextRunCheckAndAddCmd{DialogID: dialogID, SessionID: "ghost", Max: 3}); err != nil || res.Found {
		t.Fatalf("缺会话应 Found=false：%+v err=%v", res, err)
	}
	if n, err := c.NextRunGet(NextRunGetCmd{DialogID: dialogID, SessionID: "ghost"}); err != nil || n != 0 {
		t.Fatalf("缺会话 Get 应为 0：%d err=%v", n, err)
	}
}
