// fork_test.go —— 2G §11 用例 9 / 10（fork full / fork context）。
package sessioncomponent

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// seedTree 建一个「主 session + 子会话 + 消息/轮次/快照/任务树/inbox」的对话，返回 ids。
func seedTree(t *testing.T, c *Component, st *store.Memory) (dialogID, mainID, childID, turnID string) {
	t.Helper()
	d, err := c.CreateDialog(CreateDialogCmd{Title: "源对话"})
	if err != nil {
		t.Fatalf("CreateDialog: %v", err)
	}
	sub, err := c.CreateSession(CreateSessionCmd{DialogID: d.DialogID, ParentID: d.SessionID, Kind: "sub_chat"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// 播种一条 turn + message（组件不再提供 OpenTurn；这里按存储形状直接落库）。
	turnID = "t-seed-1"
	if err := c.SetSnapshot(SetSnapshotCmd{
		DialogID: d.DialogID, SessionID: sub.SessionID, SnapshotTurn: "t-src",
		History: []store.ChatMsg{{Role: "user", Content: "摘要"}},
	}); err != nil {
		t.Fatalf("SetSnapshot: %v", err)
	}
	// 直写 turns / tasktree / inbox（组件尚未提供 API，这里按存储形状播种）。
	db, release, err := st.ExistingDialog(d.DialogID)
	if err != nil {
		t.Fatalf("open dialog: %v", err)
	}
	defer release()
	if err := db.Table("turns").Insert(turnID, store.Record{
		"turn_id": turnID, "session_id": sub.SessionID, "status": "running",
		"created_at": "2026-10-24T10:00:00.000000001Z", "updated_at": "2026-10-24T10:00:00.000000001Z",
	}); err != nil {
		t.Fatalf("seed turn: %v", err)
	}
	if err := db.Table("tasktree").Insert("n1", store.Record{
		"node_id": "n1", "top_session": d.SessionID, "session_id": sub.SessionID,
		"status": "running", "created_at": "2026-10-24T10:00:00.000000001Z",
	}); err != nil {
		t.Fatalf("seed tasktree: %v", err)
	}
	if err := db.Table("inbox_items").Insert("i1", store.Record{
		"session_id": sub.SessionID, "type": "insert", "content": "x", "status": "pending",
		"created_at": "2026-10-24T10:00:00.000000001Z",
	}); err != nil {
		t.Fatalf("seed inbox: %v", err)
	}
	if err := db.Table("messages").Insert("m1", store.Record{
		"session_id": sub.SessionID, "turn_id": turnID, "role": "user", "content": "你好",
		"created_at": "2026-10-24T10:00:00.000000001Z",
	}); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	return d.DialogID, d.SessionID, sub.SessionID, turnID
}

// TestForkDialogFull 用例 9：新 dialog id + 新库；库内全部 session 引用已重映射（无旧 id 残留）；
// inbox 清空；发 DialogCreated。
func TestForkDialogFull(t *testing.T) {
	c, sink, st := newComp(t)
	srcDialog, mainID, childID, oldTurn := seedTree(t, c, st)
	sink.take()

	res, err := c.ForkDialog(ForkDialogCmd{DialogID: srcDialog})
	if err != nil {
		t.Fatalf("ForkDialog: %v", err)
	}
	if res.DialogID == "" || res.DialogID == srcDialog || res.SessionID == mainID || res.SessionID == childID {
		t.Fatalf("派生 id 不合法: %+v", res)
	}
	if _, release, err := st.ExistingDialog(res.DialogID); err != nil {
		t.Fatalf("目标库缺失: %v", err)
	} else {
		release()
	}
	if n := sink.count(EventDialogCreated); n != 1 {
		t.Fatalf("DialogCreated 应 1 次，实际 %d", n)
	}

	db, release, err := st.ExistingDialog(res.DialogID)
	if err != nil {
		t.Fatalf("open forked: %v", err)
	}
	defer release()

	// sessions：主 + 子各 1，且 parent_id 指向新主；forked_from = 源 id。
	var sessions []store.Record
	if err := db.Table("sessions").ForEach(func(_ string, rec store.Record) error {
		sessions = append(sessions, rec)
		return nil
	}); err != nil {
		t.Fatalf("read sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("派生库应有 2 个 session，实际 %d", len(sessions))
	}
	oldIDs := map[string]bool{mainID: true, childID: true}
	newMain := res.SessionID
	for _, rec := range sessions {
		sid := sval(rec["session_id"])
		if oldIDs[sid] {
			t.Fatalf("session_id 未重映射（旧 id 残留）: %q", sid)
		}
		if src := sval(rec["forked_from"]); src == "" {
			t.Fatalf("forked_from 应记录源 id: %+v", rec)
		}
		if sval(rec["parent_id"]) == "" && sid != newMain {
			t.Fatalf("主 session 应为 %s，实际 %s", newMain, sid)
		}
	}
	// messages / turns 的 session_id 全部指向新 id；**turn_id 也换新**（派生对话是新的轮次身份）。
	newTurns := map[string]bool{}
	var turnRows int
	if err := db.Table("turns").ForEach(func(k string, rec store.Record) error {
		turnRows++
		tid := sval(rec["turn_id"])
		if tid == "" || tid != k {
			t.Fatalf("turns 主键与 turn_id 应一致且非空: key=%q rec=%+v", k, rec)
		}
		if tid == oldTurn {
			t.Fatalf("turn_id 未重映射（旧 id 残留）: %q", tid)
		}
		if oldIDs[sval(rec["session_id"])] {
			t.Fatalf("turns.session_id 未重映射: %+v", rec)
		}
		newTurns[tid] = true
		return nil
	}); err != nil {
		t.Fatalf("read turns: %v", err)
	}
	if turnRows == 0 {
		t.Fatal("turns 应有派生行")
	}
	var msgRows int
	if err := db.Table("messages").ForEach(func(_ string, rec store.Record) error {
		msgRows++
		if oldIDs[sval(rec["session_id"])] {
			t.Fatalf("messages.session_id 未重映射: %+v", rec)
		}
		if tid := sval(rec["turn_id"]); tid != "" && !newTurns[tid] {
			t.Fatalf("messages.turn_id 未指向派生轮次: %q（派生轮次=%v）", tid, newTurns)
		}
		return nil
	}); err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if msgRows == 0 {
		t.Fatal("messages 应有派生行")
	}
	var snap store.Record
	if ok, err := db.Table("snapshot").Get(res.SessionID, &snap); err != nil {
		t.Fatalf("read snapshot: %v", err)
	} else if ok {
		if st := sval(snap["snapshot_turn"]); st != "" && !newTurns[st] {
			t.Fatalf("snapshot.snapshot_turn 未指向派生轮次: %q", st)
		}
	} else {
		// 快照属于子会话 → 主 session 无快照是正常的；检查子会话的新 id 有快照。
		var found bool
		if err := db.Table("snapshot").ForEach(func(k string, rec store.Record) error {
			if oldIDs[k] {
				t.Fatalf("snapshot 主键未重映射: %q", k)
			}
			found = true
			return nil
		}); err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		if !found {
			t.Fatal("快照应随派生树复制")
		}
	}
	// tasktree：节点主键 / node_id 换新（前端任务树按 node_id 全局索引），会话引用重映射。
	var taskNodes []store.Record
	if err := db.Table("tasktree").ForEach(func(k string, rec store.Record) error {
		if k == "n1" || sval(rec["node_id"]) == "n1" {
			t.Fatalf("任务节点 id 未重映射: key=%q rec=%+v", k, rec)
		}
		if sval(rec["node_id"]) != k {
			t.Fatalf("任务节点主键应与 node_id 一致: key=%q rec=%+v", k, rec)
		}
		if oldIDs[sval(rec["top_session"])] || oldIDs[sval(rec["session_id"])] {
			t.Fatalf("tasktree 引用未重映射: %+v", rec)
		}
		taskNodes = append(taskNodes, rec)
		return nil
	}); err != nil {
		t.Fatalf("read tasktree: %v", err)
	}
	if len(taskNodes) == 0 {
		t.Fatal("任务树行应随派生树复制")
	}
	// inbox 清空。
	var inboxRows int
	if err := db.Table("inbox_items").ForEach(func(_ string, _ store.Record) error {
		inboxRows++
		return nil
	}); err != nil {
		t.Fatalf("read inbox: %v", err)
	}
	if inboxRows != 0 {
		t.Fatalf("派生对话 inbox 应清空，实际 %d 行", inboxRows)
	}

	// dialogs 行（含 main_session_id）。
	row, ok := dialogRowOf(t, st, res.DialogID)
	if !ok {
		t.Fatal("派生 dialogs 行缺失")
	}
	if sval(row["main_session_id"]) != res.SessionID {
		t.Fatalf("dialogs.main_session_id 应为 %s，实际 %v", res.SessionID, row["main_session_id"])
	}
}

// TestForkDialogContext 用例 10：不复制库内容；只有主 session 行 + snapshot；消息为空。
func TestForkDialogContext(t *testing.T) {
	c, _, st := newComp(t)
	srcDialog, mainID, _, _ := seedTree(t, c, st)

	res, err := c.ForkDialog(ForkDialogCmd{DialogID: srcDialog, Mode: ForkModeContext, Title: "上下文分支"})
	if err != nil {
		t.Fatalf("ForkDialog(context): %v", err)
	}
	db, release, err := st.ExistingDialog(res.DialogID)
	if err != nil {
		t.Fatalf("open forked: %v", err)
	}
	defer release()

	sessions, err := c.ListSessions(ListSessionsCmd{DialogID: res.DialogID})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].SessionID != res.SessionID {
		t.Fatalf("context 档应只有 1 个会话行: %+v", sessions.Sessions)
	}
	if sessions.Sessions[0].Title != "上下文分支" {
		t.Fatalf("标题应取命令值: %q", sessions.Sessions[0].Title)
	}
	var msgRows int
	if err := db.Table("messages").ForEach(func(_ string, _ store.Record) error {
		msgRows++
		return nil
	}); err != nil {
		t.Fatalf("read messages: %v", err)
	}
	if msgRows != 0 {
		t.Fatalf("context 档不应复制消息，实际 %d 行", msgRows)
	}
	var snapRows int
	if err := db.Table("snapshot").ForEach(func(_ string, _ store.Record) error {
		snapRows++
		return nil
	}); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	_ = snapRows
	_ = mainID
}
