package agent

import (
	"context"
	"testing"
	"time"
)

// TestToolDetachThenResultSettles 覆盖异步工具的四段状态迁移：
// waiting -> detached（宿主已把真实执行解绑）-> settled（终态回执到达）-> turn 收口。
// 省略“宿主侧执行池解绑”本身：那是 ToolInvoker.Detach 的职责，适配器已原样转发
// （chatadapter TestToolInvokerForwardsCancelDetach）；这里验证运行时投影与续轮。
func TestToolDetachThenResultSettles(t *testing.T) {
	runner := &taskWaitRunner{started: make(chan struct{})}
	a, err := Init(Config{Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Send(Text("long task")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Turns) == 1 && s.Turns[0].Status == TurnAwaitingTask
	})
	snap := c.Snapshot()
	turnID := snap.Chat.ActiveTurn
	if turnID == "" || len(snap.Inflight) != 1 || snap.Inflight[0].Phase != ToolWaiting {
		t.Fatalf("waiting snapshot = %+v inflight=%+v", snap.Chat, snap.Inflight)
	}

	r, err := c.ToolDetach(turnID, "c1")
	if err != nil || !r.Accepted {
		t.Fatalf("detach = %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return len(s.Inflight) == 1 && s.Inflight[0].Phase == ToolDetached
	})
	// detached 不阻塞 Turn：等待期仍可插话。
	if got := c.Snapshot().Turns[0].Interruptibility; got != AllInterruptible {
		t.Fatalf("interruptibility after detach = %v", got)
	}

	if r, err := c.SubmitToolResult(turnID, "c1", `{"ok":true,"state":"done"}`, false); err != nil || !r.Accepted {
		t.Fatalf("result = %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	snap = c.Snapshot()
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn = %s", snap.Turns[0].Status)
	}
	// turn 收口后 Chat 不再暴露 active Inflight（settled 已随 turn 落库）。
	if len(snap.Inflight) != 0 {
		t.Fatalf("inflight after result = %+v", snap.Inflight)
	}
	if got := runner.input(); got != "" {
		// taskWaitRunner 只记录消息；工具回执走 Result，因此这里应为空。
		t.Fatalf("runner got message %q", got)
	}
}
