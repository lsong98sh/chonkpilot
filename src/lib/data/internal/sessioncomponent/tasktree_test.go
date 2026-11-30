// tasktree_test.go —— 任务树四方法的 L1（P4-2 批次 C）：
// 列表过滤（closed / init / 排序）· 单事务合并写（未携带列保留）· 级联逻辑删除与影子物理删除。
package sessioncomponent

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// newTasktreeFixture 造组件 + 对话库。
func newTasktreeFixture(t *testing.T) (*Component, *store.Memory, string) {
	t.Helper()
	st := store.NewMemory()
	c, err := New(Options{Store: st, Clock: fixedClock{t: mustTime()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const dialogID = "dlg-t"
	_, release, err := st.OpenDialog(dialogID)
	if err != nil {
		t.Fatalf("OpenDialog: %v", err)
	}
	release()
	return c, st, dialogID
}

func tasktreeRow(t *testing.T, st *store.Memory, dialogID, table, key string) (store.Record, bool) {
	t.Helper()
	db, release, err := st.ExistingDialog(dialogID)
	if err != nil {
		t.Fatalf("ExistingDialog: %v", err)
	}
	defer release()
	var rec store.Record
	ok, err := db.Table(table).Get(key, &rec)
	if err != nil {
		t.Fatalf("读 %s/%s: %v", table, key, err)
	}
	return rec, ok
}

func TestTasktreeUpsertAndList(t *testing.T) {
	c, st, dialogID := newTasktreeFixture(t)
	upsert := func(id, parent, kind, status, created string) {
		t.Helper()
		if err := c.TasktreeUpsert(TasktreeUpsertCmd{
			DialogID: dialogID, ID: id,
			Rec: store.Record{
				"node_id": id, "top_session": "top", "session_id": "s", "kind": kind,
				"parent_node_id": parent, "title": id, "status": status, "created_at": created,
			},
		}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
	}
	upsert("root", "", "dsl_job", "running", "2026-10-31T00:00:01.000000000Z")
	upsert("child", "root", "tool", "done", "2026-10-31T00:00:02.000000000Z")

	rows, err := c.TasktreeList(TasktreeListCmd{DialogID: dialogID, TopSession: "top"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 || sval(rows[0]["node_id"]) != "root" || sval(rows[1]["node_id"]) != "child" {
		t.Fatalf("列表应按 created_at 升序：%+v", rows)
	}
	// init 模式：只留 dsl_job / running。
	initRows, err := c.TasktreeList(TasktreeListCmd{DialogID: dialogID, TopSession: "top", Mode: "init"})
	if err != nil || len(initRows) != 1 || sval(initRows[0]["node_id"]) != "root" {
		t.Fatalf("init 模式过滤不符：%+v err=%v", initRows, err)
	}

	// 合并写：二次 upsert 未携带 exec_json/state → 保留旧值；携带 closed=true → 置位。
	if err := c.TasktreeUpsert(TasktreeUpsertCmd{
		DialogID: dialogID, ID: "root",
		Rec: store.Record{"node_id": "root", "top_session": "top", "status": "running", "exec_json": `{"a":1}`, "state": "detached"},
	}); err != nil {
		t.Fatalf("upsert merge: %v", err)
	}
	if err := c.TasktreeUpsert(TasktreeUpsertCmd{
		DialogID: dialogID, ID: "root",
		Rec: store.Record{"node_id": "root", "top_session": "top", "status": "running"},
	}); err != nil {
		t.Fatalf("upsert 2: %v", err)
	}
	rec, _ := tasktreeRow(t, st, dialogID, "tasktree", "root")
	if sval(rec["exec_json"]) != `{"a":1}` || sval(rec["state"]) != "detached" {
		t.Fatalf("未携带列应保留旧值：%v", rec)
	}
	if err := c.TasktreeUpsert(TasktreeUpsertCmd{
		DialogID: dialogID, ID: "root",
		Rec: store.Record{"node_id": "root", "top_session": "top", "closed": true, "deleted_at": "2026-10-31T00:00:09.000000000Z"},
	}); err != nil {
		t.Fatalf("upsert closed: %v", err)
	}
	if rows, _ := c.TasktreeList(TasktreeListCmd{DialogID: dialogID, TopSession: "top"}); len(rows) != 1 {
		t.Fatalf("closed 行应默认过滤：%+v", rows)
	}
	if rows, _ := c.TasktreeList(TasktreeListCmd{DialogID: dialogID, TopSession: "top", IncludeClosed: true}); len(rows) != 2 {
		t.Fatalf("IncludeClosed 应一并返回：%+v", rows)
	}
}

func TestTasktreeTasks(t *testing.T) {
	c, _, dialogID := newTasktreeFixture(t)
	for i, id := range []string{"t1", "t2"} {
		if err := c.TasktreeUpsert(TasktreeUpsertCmd{
			DialogID: dialogID, ID: id,
			Rec: store.Record{
				"node_id": id, "top_session": "top", "session_id": "s", "status": "done",
				"title": id, "created_at": "2026-10-31T00:00:0" + string(rune('1'+i)) + ".000000000Z",
			},
		}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
	}
	rows, err := c.TasktreeTasks(TasktreeTasksCmd{DialogID: dialogID, TopSession: "top"})
	if err != nil || len(rows) != 2 {
		t.Fatalf("任务快照应为 2 条：%d err=%v", len(rows), err)
	}
}

func TestTasktreeDeleteCascade(t *testing.T) {
	c, st, dialogID := newTasktreeFixture(t)
	add := func(id, parent string) {
		t.Helper()
		if err := c.TasktreeUpsert(TasktreeUpsertCmd{
			DialogID: dialogID, ID: id,
			Rec: store.Record{"node_id": id, "parent_node_id": parent, "top_session": "top", "status": "done"},
		}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
	}
	add("root", "")
	add("c1", "root")
	add("c2", "c1")
	add("other", "")

	// 逻辑删除：子树 closed，行保留；无关节点不受影响。
	if err := c.TasktreeDelete(TasktreeDeleteCmd{DialogID: dialogID, NodeID: "root"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for _, id := range []string{"root", "c1", "c2"} {
		rec, ok := tasktreeRow(t, st, dialogID, "tasktree", id)
		if !ok {
			t.Fatalf("%s 行应保留（逻辑删除）", id)
		}
		if !closedRow(rec) || sval(rec["deleted_at"]) == "" {
			t.Fatalf("%s 应标记 closed + deleted_at：%v", id, rec)
		}
	}
	if rec, _ := tasktreeRow(t, st, dialogID, "tasktree", "other"); closedRow(rec) {
		t.Fatalf("无关节点不应被关闭：%v", rec)
	}
	// 幂等：再次删除不报错。
	if err := c.TasktreeDelete(TasktreeDeleteCmd{DialogID: dialogID, NodeID: "root"}); err != nil {
		t.Fatalf("重复删除应幂等：%v", err)
	}
}

func TestTasktreeDeleteShadow(t *testing.T) {
	c, st, dialogID := newTasktreeFixture(t)
	for _, id := range []string{"r", "k"} {
		parent := ""
		if id == "k" {
			parent = "r"
		}
		if err := c.TasktreeUpsert(TasktreeUpsertCmd{
			DialogID: dialogID, Shadow: true, ID: id,
			Rec: store.Record{"node_id": id, "parent_node_id": parent, "top_session": "top", "status": "done"},
		}); err != nil {
			t.Fatalf("shadow upsert %s: %v", id, err)
		}
	}
	if err := c.TasktreeDelete(TasktreeDeleteCmd{DialogID: dialogID, Shadow: true, NodeID: "r"}); err != nil {
		t.Fatalf("shadow delete: %v", err)
	}
	for _, id := range []string{"r", "k"} {
		if _, ok := tasktreeRow(t, st, dialogID, "task_shadow", id); ok {
			t.Fatalf("影子子树应物理删除：%s", id)
		}
	}
	// 缺 dialog / node_id。
	if err := c.TasktreeDelete(TasktreeDeleteCmd{NodeID: "x"}); err == nil {
		t.Fatal("缺 dialog_id 应报错")
	}
	if err := c.TasktreeDelete(TasktreeDeleteCmd{DialogID: dialogID}); err == nil {
		t.Fatal("缺 node_id 应报错")
	}
}
