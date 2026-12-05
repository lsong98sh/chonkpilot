package data

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// openSQLTestDB 打开一个 SQLite backend 的临时库（默认 sharded 单库）。
func openSQLTestDB(t *testing.T) *DB {
	t.Helper()
	t.Setenv("CHONKPILOT_DATA_DRIVER", "sqlite")
	t.Setenv("CHONKPILOT_DATA_MODE", "sharded")
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open sql db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSQLTableCRUD(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("things")

	if err := tb.Insert("a", Record{"v": 1}); err != nil {
		t.Fatalf("insert a: %v", err)
	}
	if err := tb.Insert("a", Record{"v": 2}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate insert err=%v want ErrExists", err)
	}
	var rec Record
	if ok, err := tb.Get("a", &rec); err != nil || !ok {
		t.Fatalf("get a: ok=%v err=%v", ok, err)
	}
	if rec["v"] != float64(1) {
		t.Fatalf("get a rec=%v want v=1 (json decode float64)", rec)
	}
	if rec[KeyField] != "a" {
		t.Fatalf("get a _key=%v", rec[KeyField])
	}

	if err := tb.Update("missing", Record{"v": 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing err=%v want ErrNotFound", err)
	}
	if err := tb.Update("a", Record{"v": 3}); err != nil {
		t.Fatalf("update a: %v", err)
	}
	if ok, _ := tb.Get("a", &rec); !ok || rec["v"] != float64(3) {
		t.Fatalf("after update rec=%v", rec)
	}

	if err := tb.Upsert("b", Record{"v": "x"}); err != nil {
		t.Fatalf("upsert b: %v", err)
	}
	if ok, _ := tb.Get("b", &rec); !ok || rec["v"] != "x" {
		t.Fatalf("after upsert rec=%v", rec)
	}
	if _, has := rec["updated_at"]; !has {
		t.Fatalf("upsert should add updated_at: %v", rec)
	}

	if err := tb.Delete("b"); err != nil {
		t.Fatalf("delete b: %v", err)
	}
	if err := tb.Delete("b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing err=%v want ErrNotFound", err)
	}
	if ok, _ := tb.Get("b", &rec); ok {
		t.Fatal("deleted row still visible")
	}

	for _, k := range []string{"z", "c", "a"} {
		if err := tb.Upsert(k, Record{"v": k}); err != nil {
			t.Fatalf("upsert %s: %v", k, err)
		}
	}
	keys, err := tb.ListKeys()
	if err != nil {
		t.Fatalf("listkeys: %v", err)
	}
	if fmt.Sprint(keys) != "[a c z]" {
		t.Fatalf("listkeys=%v want [a c z]", keys)
	}
	var got []string
	if err := tb.ForEach(func(k string, _ Record) error {
		got = append(got, k)
		return nil
	}); err != nil {
		t.Fatalf("foreach: %v", err)
	}
	if fmt.Sprint(got) != "[a c z]" {
		t.Fatalf("foreach=%v want [a c z]", got)
	}

	if err := tb.ReplaceAll(map[string]Record{"n1": {"v": "1"}, "n2": {"v": "2"}}); err != nil {
		t.Fatalf("replaceall: %v", err)
	}
	if keys, _ := tb.ListKeys(); fmt.Sprint(keys) != "[n1 n2]" {
		t.Fatalf("after replaceall keys=%v", keys)
	}
}

func TestSQLUpdateIn(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("sessions")
	const createdAt = "2026-01-01T00:00:00.000000000Z"
	if err := tb.Insert("s1", Record{"session_id": "s1", "parent_id": "p1", "created_at": createdAt}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := tb.UpdateIn("s1", func(rec Record) Record {
		rec["parent_id"] = ""
		return rec
	}); err != nil {
		t.Fatalf("updatein: %v", err)
	}
	top, _, err := tb.Query(Query{Where: Record{"parent_id": ""}, OrderBy: "created_at"})
	if err != nil {
		t.Fatalf("query top: %v", err)
	}
	if len(top) != 1 || top[0][KeyField] != "s1" {
		t.Fatalf("query top=%v", top)
	}
	old, _, err := tb.Query(Query{Where: Record{"parent_id": "p1"}})
	if err != nil {
		t.Fatalf("query p1: %v", err)
	}
	if len(old) != 0 {
		t.Fatalf("old parent still matches: %v", old)
	}

	// nil 放弃写入：不建行、不改行
	if err := tb.UpdateIn("missing", func(Record) Record { return nil }); err != nil {
		t.Fatalf("updatein missing: %v", err)
	}
	if ok, _ := tb.Get("missing", new(Record)); ok {
		t.Fatal("nil fn should not create row")
	}
	if err := tb.UpdateIn("s1", func(Record) Record { return nil }); err != nil {
		t.Fatalf("updatein s1 nil: %v", err)
	}
	var rec Record
	if ok, _ := tb.Get("s1", &rec); !ok || rec["parent_id"] != "" {
		t.Fatalf("nil fn changed row: %v", rec)
	}
}

func TestSQLQueryPaging(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("messages")
	for i := 1; i <= 5; i++ {
		if err := tb.Insert(fmt.Sprintf("M%02d", i), Record{
			"session_id": "s1",
			"created_at": fmt.Sprintf("2026-01-01T00:00:%02d.000000000Z", i),
		}); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	where := Record{"session_id": "s1"}
	p1, n1, err := tb.Query(Query{Where: where, OrderBy: "created_at", Limit: 2})
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if fmt.Sprint(queryKeys(p1)) != "[M01 M02]" || n1 == "" {
		t.Fatalf("page1=%v next=%q", queryKeys(p1), n1)
	}
	p2, n2, err := tb.Query(Query{Where: where, OrderBy: "created_at", Limit: 2, Cursor: n1})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if fmt.Sprint(queryKeys(p2)) != "[M03 M04]" || n2 == "" {
		t.Fatalf("page2=%v next=%q", queryKeys(p2), n2)
	}
	p3, n3, err := tb.Query(Query{Where: where, OrderBy: "created_at", Limit: 2, Cursor: n2})
	if err != nil {
		t.Fatalf("page3: %v", err)
	}
	if fmt.Sprint(queryKeys(p3)) != "[M05]" || n3 != "" {
		t.Fatalf("page3=%v next=%q", queryKeys(p3), n3)
	}

	// Offset
	p, _, err := tb.Query(Query{Where: where, OrderBy: "created_at", Offset: 1, Limit: 2})
	if err != nil {
		t.Fatalf("offset: %v", err)
	}
	if fmt.Sprint(queryKeys(p)) != "[M02 M03]" {
		t.Fatalf("offset page=%v", queryKeys(p))
	}

	// 无 OrderBy → 主键序
	p, n, err := tb.Query(Query{Where: where, Limit: 2})
	if err != nil {
		t.Fatalf("bucket order: %v", err)
	}
	if fmt.Sprint(queryKeys(p)) != "[M01 M02]" || n == "" {
		t.Fatalf("bucket page=%v next=%q", queryKeys(p), n)
	}
	p, n, err = tb.Query(Query{Where: where, Limit: 2, Cursor: n})
	if err != nil {
		t.Fatalf("bucket page2: %v", err)
	}
	if fmt.Sprint(queryKeys(p)) != "[M03 M04]" || n == "" {
		t.Fatalf("bucket page2=%v next=%q", queryKeys(p), n)
	}

	// 未知字段 fail-closed
	if _, _, err := tb.Query(Query{Where: Record{"nope": 1}}); err == nil {
		t.Fatal("unknown Where field should fail")
	}
	if _, _, err := tb.Query(Query{OrderBy: "nope"}); err == nil {
		t.Fatal("unknown OrderBy field should fail")
	}
}

func TestSQLQueryTieGroup(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("messages")
	for i := 1; i <= 4; i++ {
		if err := tb.Insert(fmt.Sprintf("M%02d", i), Record{
			"session_id": "s1",
			"created_at": "2026-01-01T00:00:00.000000000Z",
		}); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	where := Record{"session_id": "s1"}
	p1, n1, err := tb.Query(Query{Where: where, OrderBy: "created_at", Limit: 2})
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	p2, n2, err := tb.Query(Query{Where: where, OrderBy: "created_at", Limit: 2, Cursor: n1})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if fmt.Sprint(queryKeys(p1)) != "[M01 M02]" || fmt.Sprint(queryKeys(p2)) != "[M03 M04]" || n2 != "" {
		t.Fatalf("tie p1=%v p2=%v next=%q", queryKeys(p1), queryKeys(p2), n2)
	}
}

func TestSQLPrefix(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("memory_extract")
	rows := map[string]Record{
		"s1\x00a": {"session_id": "s1", "cat": "a"},
		"s1\x00b": {"session_id": "s1", "cat": "b"},
		"s2\x00a": {"session_id": "s2", "cat": "a"},
	}
	for k, rec := range rows {
		if err := tb.Insert(k, rec); err != nil {
			t.Fatalf("insert %q: %v", k, err)
		}
	}
	keys, err := tb.ListPrefix("s1\x00")
	if err != nil {
		t.Fatalf("listprefix: %v", err)
	}
	if len(keys) != 2 || keys[0] != "s1\x00a" || keys[1] != "s1\x00b" {
		t.Fatalf("listprefix=%q", keys)
	}
	var got []string
	if err := tb.ForEachPrefix("s1\x00", func(k string, _ Record) error {
		got = append(got, k)
		return nil
	}); err != nil {
		t.Fatalf("foreachprefix: %v", err)
	}
	if len(got) != 2 || got[0] != "s1\x00a" || got[1] != "s1\x00b" {
		t.Fatalf("foreachprefix=%q", got)
	}
}

func TestSQLTxAtomic(t *testing.T) {
	db := openSQLTestDB(t)
	if err := db.Update(func(tx *Tx) error {
		if err := tx.Insert("messages", "M1", Record{"session_id": "s1"}); err != nil {
			return err
		}
		return tx.Insert("turns", "T1", Record{"session_id": "s1"})
	}); err != nil {
		t.Fatalf("tx commit: %v", err)
	}
	var rec Record
	if ok, err := db.Table("messages").Get("M1", &rec); err != nil || !ok {
		t.Fatalf("tx message: ok=%v err=%v", ok, err)
	}
	if ok, err := db.Table("turns").Get("T1", &rec); err != nil || !ok {
		t.Fatalf("tx turn: ok=%v err=%v", ok, err)
	}

	boom := errors.New("boom")
	if err := db.Update(func(tx *Tx) error {
		if err := tx.Insert("messages", "M2", Record{"session_id": "s1"}); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("tx rollback err=%v", err)
	}
	if ok, _ := db.Table("messages").Get("M2", &rec); ok {
		t.Fatal("rolled-back row visible")
	}

	// View 一致读
	if err := db.View(func(tx *Tx) error {
		if ok, err := tx.Get("messages", "M1", &rec); err != nil || !ok {
			return fmt.Errorf("view get: ok=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("view: %v", err)
	}
}

func TestSQLScopeIsolationMerged(t *testing.T) {
	t.Setenv("CHONKPILOT_DATA_DRIVER", "sqlite")
	t.Setenv("CHONKPILOT_DATA_MODE", "merged")
	prjUsrPath := filepath.Join(t.TempDir(), "users", "u", "chonkpilot.db")
	if err := os.MkdirAll(filepath.Dir(prjUsrPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db1, rel1, err := OpenDialog(prjUsrPath, "d1")
	if err != nil {
		t.Fatalf("open d1: %v", err)
	}
	defer rel1()
	db2, rel2, err := OpenDialog(prjUsrPath, "d2")
	if err != nil {
		t.Fatalf("open d2: %v", err)
	}
	defer rel2()
	if db1.Path() != prjUsrPath || db2.Path() != prjUsrPath {
		t.Fatalf("merged paths: %q %q want %q", db1.Path(), db2.Path(), prjUsrPath)
	}
	if err := db1.Table("messages").Insert("M1", Record{"session_id": "s1", "created_at": "2026-01-01T00:00:00.000000000Z"}); err != nil {
		t.Fatalf("insert d1: %v", err)
	}
	if err := db2.Table("messages").Insert("M1", Record{"session_id": "s2", "created_at": "2026-01-02T00:00:00.000000000Z"}); err != nil {
		t.Fatalf("insert d2: %v", err)
	}
	r1, _, err := db1.Table("messages").Query(Query{Where: Record{"session_id": "s1"}})
	if err != nil {
		t.Fatalf("query d1: %v", err)
	}
	r2, _, err := db2.Table("messages").Query(Query{Where: Record{"session_id": "s2"}})
	if err != nil {
		t.Fatalf("query d2: %v", err)
	}
	if fmt.Sprint(queryKeys(r1)) != "[M1]" || fmt.Sprint(queryKeys(r2)) != "[M1]" {
		t.Fatalf("scope isolation d1=%v d2=%v", queryKeys(r1), queryKeys(r2))
	}
	if err := db1.Table("messages").Delete("M1"); err != nil {
		t.Fatalf("delete d1: %v", err)
	}
	if ok, _ := db2.Table("messages").Get("M1", new(Record)); !ok {
		t.Fatal("d1 delete removed d2 row")
	}
}

func TestSQLConcurrentReads(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("messages")
	for i := 0; i < 100; i++ {
		if err := tb.Insert(fmt.Sprintf("M%03d", i), Record{"session_id": "s1", "created_at": fmt.Sprintf("2026-01-01T00:00:%02d.000000000Z", i)}); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				var rec Record
				if ok, err := tb.Get(fmt.Sprintf("M%03d", i), &rec); err != nil || !ok {
					errs <- fmt.Errorf("g%d get %d: ok=%v err=%v", g, i, ok, err)
					return
				}
				if _, _, err := tb.Query(Query{Where: Record{"session_id": "s1"}, OrderBy: "created_at", Limit: 10}); err != nil {
					errs <- fmt.Errorf("g%d query: %v", g, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSQLDeleteDialogMerged(t *testing.T) {
	t.Setenv("CHONKPILOT_DATA_DRIVER", "sqlite")
	t.Setenv("CHONKPILOT_DATA_MODE", "merged")
	prjUsrPath := filepath.Join(t.TempDir(), "users", "u", "chonkpilot.db")
	if err := os.MkdirAll(filepath.Dir(prjUsrPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, rel, err := OpenDialog(prjUsrPath, "d1")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer rel()
	if err := db.Table("messages").Insert("M1", Record{"session_id": "s1"}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := DeleteDialog(prjUsrPath, "d1"); err != nil {
		t.Fatalf("delete dialog: %v", err)
	}
	if ok, _ := db.Table("messages").Get("M1", new(Record)); ok {
		t.Fatal("dialog rows still visible after DeleteDialog")
	}
}

func TestSQLQueryIn(t *testing.T) {
	db := openSQLTestDB(t)
	tb := db.Table("messages")
	rows := []struct {
		key, turn, session, at string
	}{
		{"M01", "t1", "s1", "2026-01-01T00:00:01.000000000Z"},
		{"M02", "t2", "s1", "2026-01-01T00:00:02.000000000Z"},
		{"M03", "t1", "s1", "2026-01-01T00:00:03.000000000Z"},
		{"M04", "t2", "s2", "2026-01-01T00:00:04.000000000Z"},
	}
	for _, r := range rows {
		if err := tb.Insert(r.key, Record{"session_id": r.session, "turn_id": r.turn, "created_at": r.at}); err != nil {
			t.Fatalf("insert %s: %v", r.key, err)
		}
	}
	recs, err := tb.QueryIn("turn_id", []string{"t1", "t2", "t1"}, Record{"session_id": "s1"}, "created_at", 0)
	if err != nil {
		t.Fatalf("queryin: %v", err)
	}
	if fmt.Sprint(queryKeys(recs)) != "[M01 M02 M03]" {
		t.Fatalf("queryin=%v", queryKeys(recs))
	}
	recs, err = tb.QueryIn("turn_id", []string{"t1", "t2"}, nil, "created_at", 2)
	if err != nil {
		t.Fatalf("queryin limit: %v", err)
	}
	if fmt.Sprint(queryKeys(recs)) != "[M01 M02]" {
		t.Fatalf("queryin limit=%v", queryKeys(recs))
	}
	if _, err := tb.QueryIn("nope", []string{"x"}, nil, "", 0); err == nil {
		t.Fatal("unknown QueryIn field should fail")
	}
	recs, err = tb.QueryIn("turn_id", nil, nil, "", 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("empty QueryIn: recs=%v err=%v", recs, err)
	}
}

func TestQueryInBolt(t *testing.T) {
	t.Setenv("CHONKPILOT_DATA_DRIVER", "")
	db, err := Open(filepath.Join(t.TempDir(), "bolt.db"))
	if err != nil {
		t.Fatalf("open bolt: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tb := db.Table("messages")
	for _, r := range []struct{ key, turn, at string }{
		{"M01", "t1", "2026-01-01T00:00:01.000000000Z"},
		{"M02", "t2", "2026-01-01T00:00:02.000000000Z"},
		{"M03", "t1", "2026-01-01T00:00:03.000000000Z"},
	} {
		if err := tb.Insert(r.key, Record{"session_id": "s1", "turn_id": r.turn, "created_at": r.at}); err != nil {
			t.Fatalf("insert %s: %v", r.key, err)
		}
	}
	recs, err := tb.QueryIn("turn_id", []string{"t1", "t2"}, Record{"session_id": "s1"}, "created_at", 0)
	if err != nil {
		t.Fatalf("queryin: %v", err)
	}
	if fmt.Sprint(queryKeys(recs)) != "[M01 M02 M03]" {
		t.Fatalf("bolt queryin=%v", queryKeys(recs))
	}
}

func queryKeys(recs []Record) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		if k, ok := r[KeyField].(string); ok {
			out = append(out, k)
		}
	}
	return out
}
