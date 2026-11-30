package sessioncomponent

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// TestSnapshotRoundTrip：写 / 读一致（含 ChatMsg 结构）+ SnapshotSet 事件 + 未知会话报错。
func TestSnapshotRoundTrip(t *testing.T) {
	c, sink, _ := newComp(t)
	dlg, _ := c.CreateDialog(CreateDialogCmd{Title: "快照"})
	sink.take()

	hist := []store.ChatMsg{
		{Role: "user", Content: "第一句"},
		{Role: "assistant", Content: "回复", Reasoning: "think"},
	}
	if err := c.SetSnapshot(SetSnapshotCmd{
		DialogID: dlg.DialogID, SessionID: dlg.SessionID, SnapshotTurn: "t1", History: hist,
	}); err != nil {
		t.Fatalf("SetSnapshot: %v", err)
	}
	if n := sink.count(EventSnapshotSet); n != 1 {
		t.Fatalf("SnapshotSet 应 1 次，实际 %d", n)
	}
	got, err := c.GetSnapshot(GetSnapshotCmd{DialogID: dlg.DialogID, SessionID: dlg.SessionID})
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	if !got.Found || got.SnapshotTurn != "t1" || len(got.History) != 2 ||
		got.History[1].Reasoning != "think" {
		t.Fatalf("快照往返不符: %+v", got)
	}
	if _, err := c.GetSnapshot(GetSnapshotCmd{DialogID: dlg.DialogID, SessionID: "ghost"}); err != nil {
		t.Fatalf("无快照应返回 Found=false 而非错误: %v", err)
	}
	if err := c.SetSnapshot(SetSnapshotCmd{DialogID: dlg.DialogID, SessionID: "ghost"}); CodeOf(err) != CodeSessionNotFound {
		t.Fatalf("未知会话应 E_SESSION_NOT_FOUND: %v", err)
	}
}
