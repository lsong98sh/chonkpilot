package data

import (
	"path/filepath"
	"testing"
)

func TestMigrateBoltToSQLite(t *testing.T) {
	t.Setenv("CHONKPILOT_DATA_DRIVER", "")
	src := filepath.Join(t.TempDir(), "src.db")
	db, err := OpenLayer(src, LayerPrjUsr)
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	const ts = "2026-01-01T00:00:00.000000000Z"
	for _, k := range []string{"m1", "m2"} {
		if err := db.Table("messages").Insert(k, Record{"session_id": "s1", "turn_id": "t1", "created_at": ts}); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
	if err := db.Table("sessions").Insert("s1", Record{"session_id": "s1", "parent_id": "", "created_at": ts}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	if err := db.Table("config").Upsert("theme", Record{"v": "dark"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if err := db.Table("dialogs").Upsert("d1", Record{"dialog_id": "d1", "title": "t"}); err != nil {
		t.Fatalf("seed dialog: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close src: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "dst.db")
	res, err := MigrateBoltToSQLite(MigrateOptions{
		SrcDBPath: src,
		DstDBPath: dst,
		Layer:     LayerPrjUsr,
		Scope:     Scope{Layer: LayerPrjUsr},
		Batch:     2,
	})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Tables["messages"] != 2 {
		t.Fatalf("messages migrated=%d", res.Tables["messages"])
	}
	if res.Tables["messages_by_session"] != 0 {
		t.Fatalf("index bucket should be skipped: %v", res.Tables)
	}
	sdb, err := openSQL(dst, LayerPrjUsr)
	if err != nil {
		t.Fatalf("open dst: %v", err)
	}
	defer sdb.close()
	scope := Scope{Layer: LayerPrjUsr}.Key()
	keys, err := sdb.listKeys("messages", scope, "")
	if err != nil || len(keys) != 2 || keys[0] != "m1" || keys[1] != "m2" {
		t.Fatalf("messages keys=%v err=%v", keys, err)
	}
	var rec Record
	ok, err := sdb.get("config", scope, "theme", &rec)
	if err != nil || !ok || rec["v"] != "dark" {
		t.Fatalf("config get=%v ok=%v err=%v", rec, ok, err)
	}
	if ok, err := sdb.get("dialogs", scope, "d1", &rec); err != nil || !ok {
		t.Fatalf("dialogs get ok=%v err=%v", ok, err)
	}

	// 幂等：重复导入不产生重复行。
	if _, err := MigrateBoltToSQLite(MigrateOptions{SrcDBPath: src, DstDBPath: dst, Layer: LayerPrjUsr, Scope: Scope{Layer: LayerPrjUsr}, Batch: 2}); err != nil {
		t.Fatalf("migrate again: %v", err)
	}
	if keys, _ := sdb.listKeys("messages", scope, ""); len(keys) != 2 {
		t.Fatalf("idempotent messages keys=%v", keys)
	}

	// dialog scope（合库）：同一个目标库、不同 scope_key。
	dialogSrc := filepath.Join(t.TempDir(), "dialog.db")
	ddb, err := OpenLayer(dialogSrc, LayerDialog)
	if err != nil {
		t.Fatalf("open dialog src: %v", err)
	}
	if err := ddb.Table("messages").Insert("dm1", Record{"session_id": "s1", "turn_id": "t1", "created_at": ts}); err != nil {
		t.Fatalf("seed dialog message: %v", err)
	}
	if err := ddb.Close(); err != nil {
		t.Fatalf("close dialog src: %v", err)
	}
	if _, err := MigrateBoltToSQLite(MigrateOptions{
		SrcDBPath: dialogSrc,
		DstDBPath: dst,
		Layer:     LayerDialog,
		Scope:     Scope{Layer: LayerDialog, DialogID: "d1"},
	}); err != nil {
		t.Fatalf("migrate dialog: %v", err)
	}
	dscope := Scope{Layer: LayerDialog, DialogID: "d1"}.Key()
	if ok, err := sdb.get("messages", dscope, "dm1", &rec); err != nil || !ok {
		t.Fatalf("dialog scoped get ok=%v err=%v", ok, err)
	}
	if keys, _ := sdb.listKeys("messages", scope, ""); len(keys) != 2 {
		t.Fatalf("root scope polluted: %v", keys)
	}
}
