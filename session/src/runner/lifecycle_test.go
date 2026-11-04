package runner

import (
	"context"
	"testing"
)

func TestLifecycleCloseIdempotent(t *testing.T) {
	canceled := 0
	l := NewLifecycle(func() { canceled++ })
	if l.Closed() {
		t.Fatal("新建轮次不应处于关闭态")
	}
	l.Close()
	l.Close()
	if canceled != 1 {
		t.Fatalf("cancel 应只调用一次：%d", canceled)
	}
	if !l.Closed() {
		t.Fatal("Close 后应报告已关闭")
	}
	select {
	case <-l.Done():
	default:
		t.Fatal("Close 后 Done 通道应已关闭")
	}
}

// TestLifecycleCloseCancelsContext：关闭顺序 = cancel → close(done)（迁移前逐项一致）。
func TestLifecycleCloseCancelsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	l := NewLifecycle(cancel)
	l.Close()
	if ctx.Err() == nil {
		t.Fatal("Close 应取消本轮 ctx")
	}
}

func TestLifecycleNilCancel(t *testing.T) {
	l := NewLifecycle(nil)
	l.Close() // 不得 panic
	if !l.Closed() {
		t.Fatal("无 cancel 也应能关闭")
	}
	// nil 接收者：Done 返回 nil 通道（永不关闭），Close 无操作。
	var nilLife *Lifecycle
	if nilLife.Done() != nil {
		t.Fatal("nil 接收者 Done 应为 nil 通道")
	}
	nilLife.Close()
	if nilLife.Closed() {
		t.Fatal("nil 接收者不应报告关闭")
	}
}

func TestLifecycleBeginFinishOnce(t *testing.T) {
	l := NewLifecycle(nil)
	if !l.BeginFinish() {
		t.Fatal("首次收尾应获得终态权")
	}
	if l.BeginFinish() {
		t.Fatal("第二次收尾不得再获得终态权")
	}
}

func TestDecideFollowUp(t *testing.T) {
	cases := []struct {
		status  string
		parents bool
		want    FollowUp
	}{
		{"complete", false, FollowUp{ConsumeNextTurn: true}},
		{"incomplete", false, FollowUp{ConsumeNextTurn: true}},
		{"error", false, FollowUp{DiscardNextRun: true}},
		{"interrupted", false, FollowUp{DiscardNextRun: true}},
		{"cancelled", false, FollowUp{DiscardNextRun: true}},
		// 子轮次：既不起新一轮、也不丢弃（父轮次统一收口）。
		{"complete", true, FollowUp{}},
		{"incomplete", true, FollowUp{}},
		{"error", true, FollowUp{}},
	}
	for _, c := range cases {
		if got := DecideFollowUp(c.status, c.parents); got != c.want {
			t.Fatalf("status=%q parents=%v: got %+v want %+v", c.status, c.parents, got, c.want)
		}
	}
}
