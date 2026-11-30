// session_test.go —— 会话 CRUD 的 L1（P4-2 批次一，2026-10-28）：
// GetSession / SetSessionLifecycle / DeleteSession（子会话级联 + 主会话整对话）/ 行字段形状 / 幂等。
package sessioncomponent

import (
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// sessionAttrColumns 是 SessionAttrs 对应的行键（与 data 侧 sessionRowFromEnsure 逐字一致）。
var sessionAttrColumns = []string{
	"lifecycle", "agent", "scenario_id", "llm", "purpose", "goal", "playbook", "convergence",
}

// rawSessionRow 直接读库内 sessions 行（绕过组件，断言落库形状用）。
func rawSessionRow(t *testing.T, st *store.Memory, dialogID, sessionID string) (store.Record, bool) {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	defer release()
	var rec store.Record
	ok, err := db.Table("sessions").Get(sessionID, &rec)
	if err != nil {
		t.Fatalf("读 sessions 行: %v", err)
	}
	return rec, ok
}

// putRow 直写一行（组件尚未提供该表 API 时的播种）。
func putRow(t *testing.T, st *store.Memory, dialogID, table, key string, rec store.Record) {
	t.Helper()
	db, release, err := st.OpenDialog(dialogID)
	if err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	defer release()
	if err := db.Table(table).Upsert(key, rec); err != nil {
		t.Fatalf("seed %s/%s: %v", table, key, err)
	}
}

// rowExists 判定某表某主键是否存在。
func rowExists(t *testing.T, st *store.Memory, dialogID, table, key string) bool {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		return false
	}
	defer release()
	var rec store.Record
	ok, err := db.Table(table).Get(key, &rec)
	if err != nil {
		t.Fatalf("读 %s/%s: %v", table, key, err)
	}
	return ok
}

// rowsBySession 统计某表内 `session_id == sid` 的行数（消息/轮次/inbox 按列归属）。
func rowsBySession(t *testing.T, st *store.Memory, dialogID, table, sessionID string) int {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	defer release()
	n := 0
	if err := db.Table(table).ForEach(func(_ string, rec store.Record) error {
		if sval(rec["session_id"]) == sessionID {
			n++
		}
		return nil
	}); err != nil {
		t.Fatalf("遍历 %s: %v", table, err)
	}
	return n
}

// seedSessionContent 给某 session 播种 snapshot / turns / messages / inbox_items 各 1 行。
func seedSessionContent(t *testing.T, st *store.Memory, dialogID, sessionID string) {
	t.Helper()
	putRow(t, st, dialogID, "snapshot", sessionID, store.Record{
		"session_id": sessionID, "history": "[]", "snapshot_turn": "t-" + sessionID,
	})
	putRow(t, st, dialogID, "turns", "turn-of-"+sessionID, store.Record{
		"turn_id": "turn-of-" + sessionID, "session_id": sessionID, "status": "completed",
	})
	putRow(t, st, dialogID, "messages", "msg-of-"+sessionID, store.Record{
		"message_id": "msg-of-" + sessionID, "session_id": sessionID, "role": "user", "content": "hi",
	})
	putRow(t, st, dialogID, "inbox_items", "inbox-of-"+sessionID, store.Record{
		"session_id": sessionID, "type": "insert", "content": "x", "status": "pending",
	})
}

// noPurgeStore 是**未实现**可选端口 `store.DialogPurger` 的 Store 包装（覆盖 E_UNSUPPORTED 分支）。
// 不能用嵌入（*store.Memory 的方法会被提升 → 仍算实现了 PurgeDialog），必须逐个委托。
type noPurgeStore struct{ m *store.Memory }

func (s noPurgeStore) Catalog() (store.DB, func(), error) { return s.m.Catalog() }
func (s noPurgeStore) OpenDialog(dialogID string) (store.DB, func(), error) {
	return s.m.OpenDialog(dialogID)
}
func (s noPurgeStore) ExistingDialog(dialogID string) (store.DB, func(), error) {
	return s.m.ExistingDialog(dialogID)
}
func (s noPurgeStore) CloneDialog(src, dst string) error     { return s.m.CloneDialog(src, dst) }
func (s noPurgeStore) DeleteDialog(dialogID string) error    { return s.m.DeleteDialog(dialogID) }
func (s noPurgeStore) DialogFileName(dialogID string) string { return s.m.DialogFileName(dialogID) }
func (s noPurgeStore) NewID() (string, error)                { return s.m.NewID() }

// TestGetSession 用例：命中（全字段映射 + 历史行 kind 回退）/ 未命中（Found=false 不报错）/ 入参校验。
func TestGetSession(t *testing.T) {
	c, _, st := newComp(t)
	d, err := c.CreateDialog(CreateDialogCmd{Title: "读会话"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	child, err := c.CreateSession(CreateSessionCmd{
		DialogID: d.DialogID, ParentID: d.SessionID, Kind: "sub_chat", Title: "子会话",
		SessionAttrs: SessionAttrs{
			Lifecycle: SessionLifecycleChatting, Agent: "agent-a", ScenarioID: "sc-1",
			LLM: "gpt-x", Purpose: "purpose", Goal: "goal", Playbook: "playbook", Convergence: "conv",
		},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	got, err := c.GetSession(GetSessionCmd{DialogID: d.DialogID, SessionID: child.SessionID})
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !got.Found {
		t.Fatal("应命中")
	}
	want := Session{
		Found: true, ID: child.SessionID, DialogID: d.DialogID, Title: "子会话",
		ParentID: d.SessionID, Kind: "sub_chat", Lifecycle: SessionLifecycleChatting,
		Agent: "agent-a", ScenarioID: "sc-1", LLM: "gpt-x", Purpose: "purpose",
		Goal: "goal", Playbook: "playbook", Convergence: "conv",
	}
	if got.ID != want.ID || got.DialogID != want.DialogID || got.Title != want.Title ||
		got.ParentID != want.ParentID || got.Kind != want.Kind || got.Lifecycle != want.Lifecycle ||
		got.Agent != want.Agent || got.ScenarioID != want.ScenarioID || got.LLM != want.LLM ||
		got.Purpose != want.Purpose || got.Goal != want.Goal || got.Playbook != want.Playbook ||
		got.Convergence != want.Convergence {
		t.Fatalf("字段映射不符:\n got=%+v\nwant=%+v", got, want)
	}
	if got.CreatedAt == "" || got.UpdatedAt == "" {
		t.Fatalf("时间戳缺失: %+v", got)
	}

	// 主 session 同样可读（parent_id 为空、kind=main）。
	main, err := c.GetSession(GetSessionCmd{DialogID: d.DialogID, SessionID: d.SessionID})
	if err != nil || !main.Found || main.ParentID != "" || main.Kind != "main" {
		t.Fatalf("主 session 读取不符: %+v err=%v", main, err)
	}

	// 未命中：Found=false 且不报错。
	miss, err := c.GetSession(GetSessionCmd{DialogID: d.DialogID, SessionID: "ghost"})
	if err != nil || miss.Found {
		t.Fatalf("未命中应 Found=false 且不报错: %+v err=%v", miss, err)
	}

	// 历史行：缺 kind 且 parent_id 非空 → 读侧回退 sub_session（同 wire.SessionFromWire）。
	putRow(t, st, d.DialogID, "sessions", "legacy", store.Record{
		"session_id": "legacy", "parent_id": d.SessionID, "title": "旧行",
		"created_at": "2026-10-01T00:00:00.000000000Z", "updated_at": "2026-10-01T00:00:00.000000000Z",
	})
	legacy, err := c.GetSession(GetSessionCmd{DialogID: d.DialogID, SessionID: "legacy"})
	if err != nil || !legacy.Found || legacy.Kind != SessionKindSubSession {
		t.Fatalf("历史行 kind 回退不符: %+v err=%v", legacy, err)
	}

	// 入参校验。
	if _, err := c.GetSession(GetSessionCmd{SessionID: "x"}); CodeOf(err) != CodeDialogRequired {
		t.Fatalf("缺 dialog 应 E_DIALOG_REQUIRED: %v", err)
	}
	if _, err := c.GetSession(GetSessionCmd{DialogID: d.DialogID}); CodeOf(err) != CodeSessionNotFound {
		t.Fatalf("缺 session 应 E_SESSION_NOT_FOUND: %v", err)
	}
}

// TestSetSessionLifecycle 用例：成功（只改 lifecycle + updated_at，其余字段保留）/ 行不存在报错 /
// 非法取值拒绝 / 入参校验。
func TestSetSessionLifecycle(t *testing.T) {
	c, _, st := newComp(t)
	d, err := c.CreateDialog(CreateDialogCmd{Title: "生命周期"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	child, err := c.CreateSession(CreateSessionCmd{
		DialogID: d.DialogID, ParentID: d.SessionID, Title: "子",
		SessionAttrs: SessionAttrs{Lifecycle: SessionLifecycleChatting, Agent: "keeper"},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	before, ok := rawSessionRow(t, st, d.DialogID, child.SessionID)
	if !ok {
		t.Fatal("会话行缺失")
	}

	if err := c.SetSessionLifecycle(SetSessionLifecycleCmd{
		DialogID: d.DialogID, SessionID: child.SessionID, Lifecycle: SessionLifecycleReady,
	}); err != nil {
		t.Fatalf("SetSessionLifecycle: %v", err)
	}
	after, ok := rawSessionRow(t, st, d.DialogID, child.SessionID)
	if !ok {
		t.Fatal("会话行消失")
	}
	if sval(after["lifecycle"]) != SessionLifecycleReady {
		t.Fatalf("lifecycle 未更新: %q", sval(after["lifecycle"]))
	}
	if sval(after["updated_at"]) == sval(before["updated_at"]) {
		t.Fatalf("updated_at 未刷新: %q", sval(after["updated_at"]))
	}
	for _, k := range []string{"title", "kind", "parent_id", "agent", "created_at"} {
		if sval(after[k]) != sval(before[k]) {
			t.Fatalf("字段 %s 不应被改: %q → %q", k, sval(before[k]), sval(after[k]))
		}
	}

	// 行不存在 → 明确报错，且不建残行。
	err = c.SetSessionLifecycle(SetSessionLifecycleCmd{DialogID: d.DialogID, SessionID: "ghost", Lifecycle: SessionLifecycleFinished})
	if CodeOf(err) != CodeSessionNotFound {
		t.Fatalf("未知会话应 E_SESSION_NOT_FOUND: %v", err)
	}
	if _, ok := rawSessionRow(t, st, d.DialogID, "ghost"); ok {
		t.Fatal("不得静默建行")
	}

	// 非法取值 → E_INVALID（不落库）。
	err = c.SetSessionLifecycle(SetSessionLifecycleCmd{DialogID: d.DialogID, SessionID: child.SessionID, Lifecycle: "bogus"})
	if CodeOf(err) != CodeInvalid {
		t.Fatalf("非法 lifecycle 应 E_INVALID: %v", err)
	}
	if row, _ := rawSessionRow(t, st, d.DialogID, child.SessionID); sval(row["lifecycle"]) != SessionLifecycleReady {
		t.Fatalf("非法值不得落库: %q", sval(row["lifecycle"]))
	}

	if err := c.SetSessionLifecycle(SetSessionLifecycleCmd{SessionID: child.SessionID, Lifecycle: SessionLifecycleReady}); CodeOf(err) != CodeDialogRequired {
		t.Fatalf("缺 dialog 应 E_DIALOG_REQUIRED: %v", err)
	}
	if err := c.SetSessionLifecycle(SetSessionLifecycleCmd{DialogID: d.DialogID, Lifecycle: SessionLifecycleReady}); CodeOf(err) != CodeSessionNotFound {
		t.Fatalf("缺 session 应 E_SESSION_NOT_FOUND: %v", err)
	}
}

// TestDeleteSessionCascade 用例：删子会话 → 5 张表内该 session 的行全删（单事务），其它会话不受影响，
// 对话目录行与库文件保留。
func TestDeleteSessionCascade(t *testing.T) {
	c, _, st := newComp(t)
	d, err := c.CreateDialog(CreateDialogCmd{Title: "级联"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	a, err := c.CreateSession(CreateSessionCmd{DialogID: d.DialogID, ParentID: d.SessionID, Title: "A"})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	b, err := c.CreateSession(CreateSessionCmd{DialogID: d.DialogID, ParentID: d.SessionID, Title: "B"})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	seedSessionContent(t, st, d.DialogID, a.SessionID)
	seedSessionContent(t, st, d.DialogID, b.SessionID)

	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: a.SessionID}); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	if _, ok := rawSessionRow(t, st, d.DialogID, a.SessionID); ok {
		t.Fatal("A 的 sessions 行应已删")
	}
	if rowExists(t, st, d.DialogID, "snapshot", a.SessionID) {
		t.Fatal("A 的 snapshot 应已删")
	}
	for _, table := range []string{"turns", "messages", "inbox_items"} {
		if n := rowsBySession(t, st, d.DialogID, table, a.SessionID); n != 0 {
			t.Fatalf("%s 内 A 的行应全删，实际 %d", table, n)
		}
	}

	// 其它会话不受影响。
	for _, sid := range []string{d.SessionID, b.SessionID} {
		if _, ok := rawSessionRow(t, st, d.DialogID, sid); !ok {
			t.Fatalf("会话 %s 不应被删", sid)
		}
	}
	if !rowExists(t, st, d.DialogID, "snapshot", b.SessionID) {
		t.Fatal("B 的 snapshot 不应被删")
	}
	for _, table := range []string{"turns", "messages", "inbox_items"} {
		if n := rowsBySession(t, st, d.DialogID, table, b.SessionID); n != 1 {
			t.Fatalf("%s 内 B 的行应保留 1 行，实际 %d", table, n)
		}
	}
	if _, ok := dialogRowOf(t, st, d.DialogID); !ok {
		t.Fatal("删子会话不应删目录行")
	}
	if _, release, err := st.ExistingDialog(d.DialogID); err != nil {
		t.Fatalf("删子会话不应删库: %v", err)
	} else {
		release()
	}
}

// TestDeleteSessionMainPurgesDialog 用例：端口实现 DialogPurger 时，删主 session = 删目录行 + 删库文件；
// 且不发事件（事件→MQ 映射归宿主）。
func TestDeleteSessionMainPurgesDialog(t *testing.T) {
	c, sink, st := newComp(t)
	d, err := c.CreateDialog(CreateDialogCmd{Title: "删整对话"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	seedSessionContent(t, st, d.DialogID, d.SessionID)
	sink.take()

	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: d.SessionID}); err != nil {
		t.Fatalf("DeleteSession(main): %v", err)
	}
	if _, ok := dialogRowOf(t, st, d.DialogID); ok {
		t.Fatal("主 session 删除应删 dialogs 行")
	}
	if _, release, err := st.ExistingDialog(d.DialogID); err == nil {
		release()
		t.Fatal("主 session 删除应删库文件")
	}
	if evs := sink.take(); len(evs) != 0 {
		t.Fatalf("删除不应发组件事件: %+v", evs)
	}
	// 幂等：对话已不存在 → 再删仍成功。
	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: d.SessionID}); err != nil {
		t.Fatalf("重复删主 session 应幂等成功: %v", err)
	}
}

// TestDeleteSessionMainUnsupported 用例：端口未实现 DialogPurger → E_UNSUPPORTED，且**不改任何数据**。
func TestDeleteSessionMainUnsupported(t *testing.T) {
	mem := store.NewMemory()
	c, err := New(Options{Store: noPurgeStore{mem}, Clock: &fakeClock{t: time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d, err := c.CreateDialog(CreateDialogCmd{Title: "不支持"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	seedSessionContent(t, mem, d.DialogID, d.SessionID)

	err = c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: d.SessionID})
	if CodeOf(err) != CodeUnsupported {
		t.Fatalf("应 E_UNSUPPORTED，实际 %v（code=%q）", err, CodeOf(err))
	}
	// 一行都不能改。
	if _, ok := rawSessionRow(t, mem, d.DialogID, d.SessionID); !ok {
		t.Fatal("E_UNSUPPORTED 时不得删 session 行")
	}
	if _, ok := dialogRowOf(t, mem, d.DialogID); !ok {
		t.Fatal("E_UNSUPPORTED 时不得删目录行")
	}
	if _, release, err := mem.ExistingDialog(d.DialogID); err != nil {
		t.Fatalf("E_UNSUPPORTED 时不得删库: %v", err)
	} else {
		release()
	}
	if n := rowsBySession(t, mem, d.DialogID, "messages", d.SessionID); n != 1 {
		t.Fatalf("E_UNSUPPORTED 时不得删消息，实际 %d", n)
	}

	// 子会话不受该端口能力限制（走库内级联）。
	child, err := c.CreateSession(CreateSessionCmd{DialogID: d.DialogID, ParentID: d.SessionID, Title: "子"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: child.SessionID}); err != nil {
		t.Fatalf("子会话删除不应依赖 DialogPurger: %v", err)
	}
}

// TestSessionAttrsOnlyNonEmpty 用例：「仅非空才写键」—— 8 个可选列逐字段断言。
func TestSessionAttrsOnlyNonEmpty(t *testing.T) {
	c, _, st := newComp(t)

	// ① EnsureDialog：只给 2 个属性 → 只有这 2 个键。
	id, err := st.NewID()
	if err != nil {
		t.Fatalf("NewID: %v", err)
	}
	res, err := c.EnsureDialog(EnsureDialogCmd{
		DialogID: id, Title: "部分属性",
		SessionAttrs: SessionAttrs{Lifecycle: SessionLifecycleChatting, Goal: "目标"},
	})
	if err != nil {
		t.Fatalf("EnsureDialog: %v", err)
	}
	row, ok := rawSessionRow(t, st, res.DialogID, res.SessionID)
	if !ok {
		t.Fatal("主 session 行缺失")
	}
	wantPresent := map[string]bool{"lifecycle": true, "goal": true}
	for _, k := range sessionAttrColumns {
		if _, has := row[k]; has != wantPresent[k] {
			t.Fatalf("列 %s 落键不符（want=%v，row=%+v）", k, wantPresent[k], row)
		}
	}

	// ② 全空 → 8 个键一个都不落（存量行形状不变）。
	plain, err := c.CreateDialog(CreateDialogCmd{Title: "无属性"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	prow, _ := rawSessionRow(t, st, plain.DialogID, plain.SessionID)
	for _, k := range sessionAttrColumns {
		if _, has := prow[k]; has {
			t.Fatalf("空属性不得落键 %s: %+v", k, prow)
		}
	}

	// ③ CreateSession：8 个属性全给 → 逐字段值一致。
	full := SessionAttrs{
		Lifecycle: SessionLifecycleReady, Agent: "a", ScenarioID: "sc", LLM: "m",
		Purpose: "p", Goal: "g", Playbook: "pb", Convergence: "cv",
	}
	child, err := c.CreateSession(CreateSessionCmd{DialogID: plain.DialogID, ParentID: plain.SessionID, SessionAttrs: full})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	crow, _ := rawSessionRow(t, st, plain.DialogID, child.SessionID)
	want := map[string]string{
		"lifecycle": "ready", "agent": "a", "scenario_id": "sc", "llm": "m",
		"purpose": "p", "goal": "g", "playbook": "pb", "convergence": "cv",
	}
	for k, v := range want {
		if sval(crow[k]) != v {
			t.Fatalf("列 %s = %q，期望 %q（row=%+v）", k, sval(crow[k]), v, crow)
		}
	}
}

// TestDeleteSessionIdempotent 用例：重复删同一子会话 → 第二次仍成功；未知会话视为成功。
func TestDeleteSessionIdempotent(t *testing.T) {
	c, _, st := newComp(t)
	d, err := c.CreateDialog(CreateDialogCmd{Title: "幂等删"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	child, err := c.CreateSession(CreateSessionCmd{DialogID: d.DialogID, ParentID: d.SessionID, Title: "子"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	seedSessionContent(t, st, d.DialogID, child.SessionID)

	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: child.SessionID}); err != nil {
		t.Fatalf("首次删除: %v", err)
	}
	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: child.SessionID}); err != nil {
		t.Fatalf("重复删除应幂等成功: %v", err)
	}
	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID, SessionID: "ghost"}); err != nil {
		t.Fatalf("未知会话应视为成功: %v", err)
	}
	if _, ok := rawSessionRow(t, st, d.DialogID, child.SessionID); ok {
		t.Fatal("子会话行应已删")
	}

	// 入参校验。
	if err := c.DeleteSession(DeleteSessionCmd{SessionID: child.SessionID}); CodeOf(err) != CodeDialogRequired {
		t.Fatalf("缺 dialog 应 E_DIALOG_REQUIRED: %v", err)
	}
	if err := c.DeleteSession(DeleteSessionCmd{DialogID: d.DialogID}); CodeOf(err) != CodeSessionNotFound {
		t.Fatalf("缺 session 应 E_SESSION_NOT_FOUND: %v", err)
	}
}

// TestEnsureSession 用例（P4-2 批次二，2026-10-28）：首次建（Created=true + 行字段齐）→ 二次调
// （Created=false、行不变、updated_at 不变）；对话库缺失报错且**不建库**；子会话建行；空字段不落键；
// 组件**不发事件**（`session-new` 映射归宿主）。
func TestEnsureSession(t *testing.T) {
	c, sink, st := newComp(t)
	d, err := c.CreateDialog(CreateDialogCmd{Title: "幂等建会话"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	sink.take() // 丢掉 CreateDialog 的 DialogCreated

	// ① 首次：子会话 + 部分属性（title 缺省 → session_id）。
	res, err := c.EnsureSession(EnsureSessionCmd{
		DialogID: d.DialogID, SessionID: "sub-1", ParentSessionID: d.SessionID, Kind: "sub_chat",
		SessionAttrs: SessionAttrs{Lifecycle: SessionLifecycleChatting, Agent: "ag"},
	})
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if !res.Created || res.DialogID != d.DialogID || res.SessionID != "sub-1" {
		t.Fatalf("首次建应 Created=true 且回带 id: %+v", res)
	}
	row, ok := rawSessionRow(t, st, d.DialogID, "sub-1")
	if !ok {
		t.Fatal("会话行缺失")
	}
	if sval(row["session_id"]) != "sub-1" || sval(row["title"]) != "sub-1" ||
		sval(row["parent_id"]) != d.SessionID || sval(row["kind"]) != "sub_chat" ||
		sval(row["lifecycle"]) != SessionLifecycleChatting || sval(row["agent"]) != "ag" {
		t.Fatalf("行字段不符（title 缺省应取 session_id）: %+v", row)
	}
	if sval(row["created_at"]) == "" || sval(row["updated_at"]) == "" {
		t.Fatalf("时间戳缺失: %+v", row)
	}
	for _, k := range []string{"scenario_id", "llm", "purpose", "goal", "playbook", "convergence"} {
		if _, has := row[k]; has {
			t.Fatalf("空属性不得落键 %s: %+v", k, row)
		}
	}

	// ② 二次：带不同 title / 属性 → Created=false 且**行一字不改**（含 updated_at）。
	res2, err := c.EnsureSession(EnsureSessionCmd{
		DialogID: d.DialogID, SessionID: "sub-1", Title: "新标题",
		SessionAttrs: SessionAttrs{Goal: "不该落库"},
	})
	if err != nil {
		t.Fatalf("EnsureSession 二次: %v", err)
	}
	if res2.Created {
		t.Fatal("已存在应 Created=false")
	}
	after, _ := rawSessionRow(t, st, d.DialogID, "sub-1")
	for _, k := range []string{"title", "parent_id", "kind", "lifecycle", "agent", "created_at", "updated_at"} {
		if sval(after[k]) != sval(row[k]) {
			t.Fatalf("已存在时 %s 不得被改: %q → %q", k, sval(row[k]), sval(after[k]))
		}
	}
	if _, has := after["goal"]; has {
		t.Fatalf("已存在时不得补写属性: %+v", after)
	}

	// ③ 已存在的主 session → Created=false，标题不变。
	resMain, err := c.EnsureSession(EnsureSessionCmd{DialogID: d.DialogID, SessionID: d.SessionID})
	if err != nil {
		t.Fatalf("EnsureSession(main): %v", err)
	}
	if resMain.Created {
		t.Fatal("主 session 已存在应 Created=false")
	}
	main, _ := c.GetSession(GetSessionCmd{DialogID: d.DialogID, SessionID: d.SessionID})
	if main.Title != "幂等建会话" || main.Kind != "main" {
		t.Fatalf("主 session 被改: %+v", main)
	}

	// ④ 已有主会话时再建根会话 → E_MAIN_LIMIT（不落第二行）。
	if _, err := c.EnsureSession(EnsureSessionCmd{DialogID: d.DialogID, SessionID: "other-main"}); CodeOf(err) != CodeMainLimit {
		t.Fatalf("第二个根会话应 E_MAIN_LIMIT: %v", err)
	}
	if _, ok := rawSessionRow(t, st, d.DialogID, "other-main"); ok {
		t.Fatal("E_MAIN_LIMIT 不得落第二行")
	}

	// ⑤ 空 kind / 空属性 → 不落键（存量行形状不变；子会话父行必须存在）。
	if _, err := c.EnsureSession(EnsureSessionCmd{
		DialogID: d.DialogID, SessionID: "plain", ParentSessionID: d.SessionID,
	}); err != nil {
		t.Fatalf("EnsureSession(plain): %v", err)
	}
	prow, _ := rawSessionRow(t, st, d.DialogID, "plain")
	if _, has := prow["kind"]; has {
		t.Fatalf("空 kind 不得落键: %+v", prow)
	}
	for _, k := range sessionAttrColumns {
		if _, has := prow[k]; has {
			t.Fatalf("空属性不得落键 %s: %+v", k, prow)
		}
	}

	// ⑥ 对话库缺失 → 报错且**不建库**。
	missing, _ := st.NewID()
	if _, err := c.EnsureSession(EnsureSessionCmd{DialogID: missing, SessionID: "x"}); err == nil {
		t.Fatal("对话库缺失应报错")
	}
	if _, release, err := st.ExistingDialog(missing); err == nil {
		release()
		t.Fatal("不得静默建空库")
	}

	// ⑦ 入参校验。
	if _, err := c.EnsureSession(EnsureSessionCmd{SessionID: "x"}); CodeOf(err) != CodeDialogRequired {
		t.Fatalf("缺 dialog 应 E_DIALOG_REQUIRED: %v", err)
	}
	if _, err := c.EnsureSession(EnsureSessionCmd{DialogID: d.DialogID}); CodeOf(err) != CodeSessionNotFound {
		t.Fatalf("缺 session 应 E_SESSION_NOT_FOUND: %v", err)
	}

	// ⑧ 组件不发事件（事件→MQ 映射归宿主）。
	if evs := sink.take(); len(evs) != 0 {
		t.Fatalf("EnsureSession 不应发组件事件: %+v", evs)
	}
}
