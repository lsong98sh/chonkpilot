package server

import (
	"testing"
	"time"
)

// TestTurnInboxFIFO：入队 / 出队严格 FIFO，Len 可见。
func TestTurnInboxFIFO(t *testing.T) {
	in := newTurnInbox()
	for _, id := range []string{"a", "b", "c"} {
		in.Push(ChatMsg{Role: "tool", ToolCallID: id})
	}
	if got := in.Len(); got != 3 {
		t.Fatalf("Len=%d want 3", got)
	}
	for _, want := range []string{"a", "b", "c"} {
		m, ok, _ := in.TakeOrNotify()
		if !ok || m.ToolCallID != want {
			t.Fatalf("FIFO 出队=%q ok=%v want %q", m.ToolCallID, ok, want)
		}
	}
	if _, ok, _ := in.TakeOrNotify(); ok {
		t.Fatal("队列应已空")
	}
}

// TestTurnInboxTakeOrNotifyWakesUp：TakeOrNotify 登记等待通道后，Push 必须关闭它
// （不得丢唤醒）；醒来后能取到消息。
func TestTurnInboxTakeOrNotifyWakesUp(t *testing.T) {
	in := newTurnInbox()
	_, ok, notify := in.TakeOrNotify()
	if ok || notify == nil {
		t.Fatalf("空队列应返回等待通道：ok=%v notify=%v", ok, notify)
	}
	in.Push(ChatMsg{Role: "user", Kind: "text", Content: "hi"})
	select {
	case <-notify:
	case <-time.After(time.Second):
		t.Fatal("Push 未唤醒已登记的等待通道")
	}
	m, ok, _ := in.TakeOrNotify()
	if !ok || m.Content != "hi" {
		t.Fatalf("唤醒后未取到消息：ok=%v msg=%+v", ok, m)
	}
}

// TestTurnInboxPushBetweenTakes：Push 发生在“取空”与“登记等待”之间（同一把锁内收敛），
// 下一次 TakeOrNotify 仍能拿到消息，不会卡在空前创建的 notify 上。
func TestTurnInboxPushBetweenTakes(t *testing.T) {
	in := newTurnInbox()
	if _, ok, _ := in.TakeOrNotify(); ok {
		t.Fatal("空队列不应返回消息")
	}
	in.Push(ChatMsg{Role: "tool", ToolCallID: "c1"})
	m, ok, _ := in.TakeOrNotify()
	if !ok || m.ToolCallID != "c1" {
		t.Fatalf("竞态窗口内入队的消息丢失：ok=%v msg=%+v", ok, m)
	}
}
