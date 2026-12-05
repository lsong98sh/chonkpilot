package sessionstore

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/chonkpilot/chonkpilot-data"
)

const t0 = "2026-10-24T10:00:00.000000001Z"

// openCatalog 建一个临时 prjusr 库。
func openCatalog(t *testing.T) *data.DB {
	t.Helper()
	p := filepath.Join(t.TempDir(), "prjusr", "chonkpilot.db")
	db, err := data.OpenLayer(p, data.LayerPrjUsr)
	if err != nil {
		t.Fatalf("open prjusr: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedDialog 建一个对话库并写入主 session 行（parent_id=""）。
func seedDialog(t *testing.T, cat *data.DB, dialogID, mainID, title, kind string) {
	t.Helper()
	sdb, release, err := OpenDialog(cat, dialogID)
	if err != nil {
		t.Fatalf("open dialog %s: %v", dialogID, err)
	}
	defer release()
	rec := data.Record{
		"session_id": mainID, "title": title, "parent_id": "",
		"created_at": t0, "updated_at": t0,
	}
	if kind != "" {
		rec["kind"] = kind
	}
	if err := sdb.Table("sessions").Insert(mainID, rec); err != nil {
		t.Fatalf("seed session %s: %v", mainID, err)
	}
}

// TestReconcileDialogs 覆盖：文件在行缺失 → 补行；标题漂移 → 回填；文件缺失 → 删行。
func TestReconcileDialogs(t *testing.T) {
	cat := openCatalog(t)
	d1, _ := data.NewDialogID()
	d2, _ := data.NewDialogID()
	seedDialog(t, cat, d1, "root1", "Root One", "main")
	seedDialog(t, cat, d2, "root2", "Root Two", "group_chat")
	for _, row := range []DialogRow{
		{DialogID: d1, File: DialogFileName(d1), Title: "Root One", Kind: "main", MainSessionID: "root1", UpdatedAt: t0},
		{DialogID: d2, File: DialogFileName(d2), Title: "Root Two", Kind: "group_chat", MainSessionID: "root2", UpdatedAt: t0},
	} {
		if err := PutDialog(cat, row); err != nil {
			t.Fatalf("put dialog: %v", err)
		}
	}

	// ① 删目录行 → 文件在 → 补行
	if err := cat.Table(DialogTable).Delete(d2); err != nil {
		t.Fatalf("删目录行: %v", err)
	}
	res, err := Reconcile(cat)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("应补 1 行，实际 %+v", res)
	}

	// ② 库内改名 → 对账回填 title
	sdb, release, err := OpenDialog(cat, d2)
	if err != nil {
		t.Fatalf("open d2: %v", err)
	}
	if err := sdb.Table("sessions").UpdateIn("root2", func(rec data.Record) data.Record {
		rec["title"] = "Renamed Two"
		rec["updated_at"] = "2026-10-24T11:00:00.000000001Z"
		return rec
	}); err != nil {
		t.Fatalf("update title: %v", err)
	}
	release()
	res, err = Reconcile(cat)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.Updated != 1 {
		t.Fatalf("应回填 1 行，实际 %+v", res)
	}
	if row, _, _ := GetDialog(cat, d2); row.Title != "Renamed Two" {
		t.Fatalf("title 未回填: %+v", row)
	}

	// ③ 删文件 → 行失效 → 删行
	if err := data.DeleteDialog(cat.Path(), d1); err != nil {
		t.Fatalf("删库文件: %v", err)
	}
	res, err = Reconcile(cat)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	wantRemoved := 1
	if data.IsSQLMerged() {
		// 合库 DeleteDialog 已同时删除目录行，Reconcile 没有可清理的失效行。
		wantRemoved = 0
	}
	if res.Removed != wantRemoved {
		t.Fatalf("应删 %d 行，实际 %+v", wantRemoved, res)
	}
	if _, ok, _ := GetDialog(cat, d1); ok {
		t.Fatal("失效行应已删除")
	}
}

// TestDialogIDAndFileName 覆盖 id 生成与文件名反解。
func TestDialogIDAndFileName(t *testing.T) {
	id, err := data.NewDialogID()
	if err != nil {
		t.Fatalf("NewDialogID: %v", err)
	}
	if len(id) != 36 || strings.Count(id, "-") != 4 {
		t.Fatalf("dialog_id 形状不符: %q", id)
	}
	name := DialogFileName(id)
	back, ok := DialogIDFromFile(name)
	if !ok || back != id {
		t.Fatalf("文件名反解失败: %q → %q ok=%v", name, back, ok)
	}
	if _, ok := DialogIDFromFile("dialog-x.db"); ok {
		t.Fatal("非法 hex 不应反解成功")
	}
	if got := MigratedDialogID("root1"); got != MigratedDialogID("root1") {
		t.Fatal("自举 id 必须确定性")
	}
	if MigratedDialogID("root1") == MigratedDialogID("root2") {
		t.Fatal("不同根会话的自举 id 不应相同")
	}
}

// TestUpdateDialogKeepsConcurrentFields（2026-11-29 lost-update 回归）：目录行多写者
// （append-notice 未读水位 vs 轮次终态 last_status）并发时，UpdateDialog 的单事务读-改-写
// 只改目标列，不得用旧快照抹掉另一写者刚落的列。
func TestUpdateDialogKeepsConcurrentFields(t *testing.T) {
	cat := openCatalog(t)
	id := "dlg-upd"
	if err := PutDialog(cat, DialogRow{
		DialogID: id, Title: "T", Kind: DialogKindMain, MainSessionID: "s1",
		UpdatedAt: t0, LastStatus: "running",
	}); err != nil {
		t.Fatalf("PutDialog: %v", err)
	}
	// 写者 A：未读水位。
	if ok, err := UpdateDialog(cat, id, func(r *DialogRow) { r.NotifyAt = t0 }); err != nil || !ok {
		t.Fatalf("UpdateDialog(notify): ok=%v err=%v", ok, err)
	}
	// 写者 B：轮次终态（另一字段）。
	if ok, err := UpdateDialog(cat, id, func(r *DialogRow) { r.LastStatus = "complete" }); err != nil || !ok {
		t.Fatalf("UpdateDialog(status): ok=%v err=%v", ok, err)
	}
	got, ok, err := GetDialog(cat, id)
	if err != nil || !ok {
		t.Fatalf("GetDialog: ok=%v err=%v", ok, err)
	}
	if got.NotifyAt != t0 || got.LastStatus != "complete" || got.Title != "T" || got.MainSessionID != "s1" {
		t.Fatalf("并发字段被覆盖: %+v", got)
	}
	// 行不存在 → 不建行。
	if ok, err := UpdateDialog(cat, "dlg-missing", func(r *DialogRow) { r.NotifyAt = t0 }); err != nil || ok {
		t.Fatalf("缺失行不应建行: ok=%v err=%v", ok, err)
	}
	if _, exists, _ := GetDialog(cat, "dlg-missing"); exists {
		t.Fatal("UpdateDialog 缺失行不应创建目录行")
	}
}

// TestReconcileKeepsRuntimeColumns（2026-11-29）：对账只回填库内元数据（title/kind/updated_at），
// 运行期附加列（未读水位 / last_status / 归档置顶 / 活动时间）必须原样保留 —— 改前整行 Put
// 会用旧快照清掉并发写入的 notify_at（crontab 通知未读点消失）。
func TestReconcileKeepsRuntimeColumns(t *testing.T) {
	cat := openCatalog(t)
	d, _ := data.NewDialogID()
	seedDialog(t, cat, d, "root-r", "R", "main")
	if err := PutDialog(cat, DialogRow{
		DialogID: d, File: DialogFileName(d), Title: "R", Kind: "main", MainSessionID: "root-r",
		UpdatedAt: t0, NotifyAt: t0, NotifyReadAt: "", LastStatus: "complete",
		ArchivedAt: t0, PinnedAt: t0, UserActivityAt: t0, IdleAt: t0,
	}); err != nil {
		t.Fatalf("PutDialog: %v", err)
	}
	// 库内改名 → 对账回填 title，但运行期列保持。
	sdb, release, err := OpenDialog(cat, d)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := sdb.Table("sessions").UpdateIn("root-r", func(rec data.Record) data.Record {
		rec["title"] = "R2"
		rec["updated_at"] = "2026-10-24T12:00:00.000000001Z"
		return rec
	}); err != nil {
		t.Fatalf("update title: %v", err)
	}
	release()
	res, err := Reconcile(cat)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.Updated != 1 {
		t.Fatalf("应回填 1 行: %+v", res)
	}
	row, _, _ := GetDialog(cat, d)
	if row.Title != "R2" {
		t.Fatalf("title 未回填: %+v", row)
	}
	if row.NotifyAt != t0 || row.LastStatus != "complete" || row.ArchivedAt != t0 ||
		row.PinnedAt != t0 || row.UserActivityAt != t0 || row.IdleAt != t0 {
		t.Fatalf("运行期列被对账清掉: %+v", row)
	}
}
