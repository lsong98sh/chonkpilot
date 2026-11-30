// 会话工作区元数据（归档 / 置顶 / 最后状态 / idle 未读 / 用户发消息时间）——
// 全部落 prjusr dialogs 目录行；列表按 include_archived 过滤并带出。
package session

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// ensureMain 建一个主会话（含 dialogs 目录行），返回 dialog_id。
func ensureMain(t *testing.T, s *Service, inst string, scope facade.Scope, sid string) string {
	t.Helper()
	res, err := s.SessionEnsure(facade.SessionEnsureRequest{
		InstanceID: inst, Scope: scope, SessionID: sid, Title: sid,
	})
	if err != nil {
		t.Fatalf("SessionEnsure(%s): %v", sid, err)
	}
	if res.DialogID == "" {
		t.Fatalf("SessionEnsure(%s) 未建 dialog", sid)
	}
	return res.DialogID
}

func listOne(t *testing.T, s *Service, inst string, scope facade.Scope, sid string, includeArchived bool) (facade.Session, bool) {
	t.Helper()
	resp, err := s.SessionList(facade.SessionListRequest{
		InstanceID: inst, Scope: scope, IncludeArchived: includeArchived,
	})
	if err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	for _, it := range resp.List {
		if it.ID == sid {
			return it, true
		}
	}
	return facade.Session{}, false
}

func boolPtr(v bool) *bool { return &v }

func TestSessionMetaArchivePinAndList(t *testing.T) {
	s, scope := newSessionEnv(t)
	const inst = "ins-meta"
	dlg := ensureMain(t, s, inst, scope, "s-main")
	ensureMain(t, s, inst, scope, "s-other")

	if _, ok := listOne(t, s, inst, scope, "s-main", false); !ok {
		t.Fatal("初始列表应含 s-main")
	}

	// 置顶 + 归档。
	if _, err := s.SessionMetaSet(facade.SessionMetaSetRequest{
		InstanceID: inst, Scope: scope, SessionID: "s-main", DialogID: dlg,
		Archived: boolPtr(true), Pinned: boolPtr(true),
	}); err != nil {
		t.Fatalf("SessionMetaSet: %v", err)
	}
	if _, ok := listOne(t, s, inst, scope, "s-main", false); ok {
		t.Fatal("默认列表不应包含归档会话")
	}
	row, ok := listOne(t, s, inst, scope, "s-main", true)
	if !ok || !row.Archived || !row.Pinned {
		t.Fatalf("include_archived=true 应带出归档且置顶: %+v ok=%v", row, ok)
	}
	if _, ok := listOne(t, s, inst, scope, "s-other", false); !ok {
		t.Fatal("未归档会话不受影响")
	}

	// 恢复归档（置顶保留）。
	if _, err := s.SessionMetaSet(facade.SessionMetaSetRequest{
		InstanceID: inst, Scope: scope, SessionID: "s-main", DialogID: dlg, Archived: boolPtr(false),
	}); err != nil {
		t.Fatalf("恢复归档: %v", err)
	}
	row, ok = listOne(t, s, inst, scope, "s-main", false)
	if !ok || row.Archived || !row.Pinned {
		t.Fatalf("恢复后应回到默认列表并保留置顶: %+v ok=%v", row, ok)
	}

	// 取消置顶。
	if _, err := s.SessionMetaSet(facade.SessionMetaSetRequest{
		InstanceID: inst, Scope: scope, SessionID: "s-main", DialogID: dlg, Pinned: boolPtr(false),
	}); err != nil {
		t.Fatalf("取消置顶: %v", err)
	}
	row, _ = listOne(t, s, inst, scope, "s-main", false)
	if row.Pinned {
		t.Fatal("取消置顶后 pinned 应为 false")
	}
}

// TestSessionMetaSetBroadcastsChanged：写入成功后必须广播 data-session-meta-changed
// （不带 instance_id → 全局），否则其它窗口/视图只能等下次列表刷新。
func TestSessionMetaSetBroadcastsChanged(t *testing.T) {
	s, scope := newSessionEnvBus(t)
	const inst = "ins-meta-bc"
	dlg := ensureMain(t, s, inst, scope, "s-bc")

	got := make(chan map[string]any, 2)
	sub, err := s.Bus.On(msgkeys.TopicDataSessionMetaChanged, 0,
		func(_ context.Context, _ string, v *mq.Value) error {
			var p map[string]any
			_ = json.Unmarshal(v.Payload, &p)
			got <- p
			return nil
		})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	if _, err := s.SessionMetaSet(facade.SessionMetaSetRequest{
		InstanceID: inst, Scope: scope, SessionID: "s-bc", DialogID: dlg,
		Archived: boolPtr(true), Pinned: boolPtr(true),
	}); err != nil {
		t.Fatalf("SessionMetaSet: %v", err)
	}
	select {
	case p := <-got:
		if p["session_id"] != "s-bc" || p["archived"] != true || p["pinned"] != true {
			t.Fatalf("广播载荷不符: %+v", p)
		}
		if _, has := p["instance_id"]; has {
			t.Fatalf("广播不应带 instance_id（需全局）: %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 data-session-meta-changed")
	}
}

func TestTurnCompleteWritesLastStatusAndIdleUnread(t *testing.T) {
	s, scope := newSessionEnv(t)
	const inst = "ins-status"
	dlg := ensureMain(t, s, inst, scope, "s-status")
	if _, err := s.TurnEnsure(facade.TurnEnsureRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t1", SessionID: "s-status",
	}); err != nil {
		t.Fatalf("TurnEnsure: %v", err)
	}

	if _, err := s.TurnComplete(facade.TurnCompleteRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t1", Status: "complete", FinishReason: "stop",
	}); err != nil {
		t.Fatalf("TurnComplete(complete): %v", err)
	}
	row, _ := listOne(t, s, inst, scope, "s-status", true)
	if row.LastStatus != "complete" || !row.IdleUnread {
		t.Fatalf("正常终态应写 last_status=complete 且 idle_unread=true: %+v", row)
	}

	// 点击/激活会话 = 已读（idle 水位清空）。
	if _, err := s.SessionActiveSet(facade.SessionActiveSetRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, SessionID: "s-status",
	}); err != nil {
		t.Fatalf("SessionActiveSet: %v", err)
	}
	row, _ = listOne(t, s, inst, scope, "s-status", true)
	if row.IdleUnread {
		t.Fatal("active-set 后 idle_unread 应为 false")
	}

	// 错误终态覆盖 last_status，不制造 idle 未读。
	if _, err := s.TurnEnsure(facade.TurnEnsureRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t2", SessionID: "s-status",
	}); err != nil {
		t.Fatalf("TurnEnsure(t2): %v", err)
	}
	if _, err := s.TurnComplete(facade.TurnCompleteRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t2", Status: "error",
	}); err != nil {
		t.Fatalf("TurnComplete(error): %v", err)
	}
	row, _ = listOne(t, s, inst, scope, "s-status", true)
	if row.LastStatus != "error" || row.IdleUnread {
		t.Fatalf("错误终态应 last_status=error 且无 idle 未读: %+v", row)
	}
}

func TestMessageAppendUserActivity(t *testing.T) {
	s, scope := newSessionEnv(t)
	const inst = "ins-activity"
	dlg := ensureMain(t, s, inst, scope, "s-act")
	if _, err := s.TurnEnsure(facade.TurnEnsureRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t1", SessionID: "s-act",
	}); err != nil {
		t.Fatalf("TurnEnsure: %v", err)
	}

	row, _ := listOne(t, s, inst, scope, "s-act", true)
	if row.UserActivityAt != "" {
		t.Fatal("初始不应有用户活动时间")
	}
	if _, err := s.MessageAppend(facade.MessageAppendRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t1", SessionID: "s-act",
		Message: facade.Message{Role: "user", Content: "你好"},
	}); err != nil {
		t.Fatalf("MessageAppend(user): %v", err)
	}
	row, _ = listOne(t, s, inst, scope, "s-act", true)
	first := row.UserActivityAt
	if first == "" {
		t.Fatal("用户发消息后应写 user_activity_at")
	}

	// agent 消息不刷新用户活动时间。
	if _, err := s.MessageAppend(facade.MessageAppendRequest{
		InstanceID: inst, Scope: scope, DialogID: dlg, TurnID: "t1", SessionID: "s-act",
		Message: facade.Message{Role: "assistant", Content: "收到"},
	}); err != nil {
		t.Fatalf("MessageAppend(assistant): %v", err)
	}
	row, _ = listOne(t, s, inst, scope, "s-act", true)
	if row.UserActivityAt != first {
		t.Fatalf("agent 消息不得刷新用户活动时间: first=%q now=%q", first, row.UserActivityAt)
	}
}
