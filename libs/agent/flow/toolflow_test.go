package flow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

func startToolChild(t *testing.T, d *flow.Driver, parentID string) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		kids := d.Children(parentID)
		if len(kids) == 1 {
			return kids[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("tool child not started: %v", kids)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitParentTool(t *testing.T, d *flow.Driver, parentID string) flow.ToolFlowResult {
	t.Helper()
	res, err := d.Wait(parentID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cr, ok := res.Output.(flow.ChildResult)
	if !ok {
		t.Fatalf("parent output = %#v", res.Output)
	}
	tr, ok := cr.Output.(flow.ToolFlowResult)
	if !ok {
		t.Fatalf("tool output = %#v", cr.Output)
	}
	return tr
}

func startParentWithTool(t *testing.T, cfg flow.ToolFlowConfig) (*flow.Driver, string, string) {
	t.Helper()
	def, handlers := flow.NewToolFlow("toolflow-test", cfg)
	parentDef := parentToolDef()
	child := &flow.ChildFlowHandler{Def: def, Handlers: handlers}
	d := flow.NewDriver(context.Background())
	t.Cleanup(d.Close)
	parentID, err := d.Start(parentDef, map[string]flow.Handler{"tool": child}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	childID := startToolChild(t, d, parentID)
	return d, parentID, childID
}

// TestToolFlowInterruptWaitsForNormalReturn 覆盖：父流程 interrupt → 子流程调用
// 工具内部终止信号，但仍等工具正常返回；父流程拿到正常结果后才继续。
func TestToolFlowInterruptWaitsForNormalReturn(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	var cancels atomic.Int32
	cfg := flow.ToolFlowConfig{
		Execute: func(ctx context.Context) (any, error) {
			close(started)
			<-finished
			return "tool-normal-end", nil
		},
		Cancel: func(string) bool {
			cancels.Add(1)
			close(finished)
			return true
		},
	}
	d, parentID, childID := startParentWithTool(t, cfg)
	<-started

	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolInterrupt, "insert")); err != nil {
		t.Fatal(err)
	}
	tr := waitParentTool(t, d, parentID)
	if tr.Status != flow.ToolFlowDone || tr.Output != "tool-normal-end" {
		t.Fatalf("tool result = %#v", tr)
	}
	if cancels.Load() != 1 {
		t.Fatalf("cancel signal count = %d", cancels.Load())
	}
}

// TestToolFlowCancelReturnsImmediately 覆盖：cancel 不等待工具正常返回，子流程
// 立即以 cancelled 收口；工具内部的取消信号必须已下发。
func TestToolFlowCancelReturnsImmediately(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var cancels atomic.Int32
	cfg := flow.ToolFlowConfig{
		Execute: func(context.Context) (any, error) {
			close(started)
			<-release
			return "late", nil
		},
		Cancel: func(string) bool {
			cancels.Add(1)
			return true
		},
	}
	d, parentID, childID := startParentWithTool(t, cfg)
	<-started

	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolCancel, "cancel")); err != nil {
		t.Fatal(err)
	}
	tr := waitParentTool(t, d, parentID)
	if tr.Status != flow.ToolFlowCancelled || tr.Command != flow.ToolCancel {
		t.Fatalf("tool result = %#v", tr)
	}
	if cancels.Load() != 1 {
		t.Fatalf("cancel signal count = %d", cancels.Load())
	}
	close(release)
}

// TestToolFlowAbortReturnsInterrupted 覆盖：abort 取消子流程 context，立即以
// interrupted 收口，不等工具自然结束。
func TestToolFlowAbortReturnsInterrupted(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var aborts atomic.Int32
	var cancels atomic.Int32
	cfg := flow.ToolFlowConfig{
		Execute: func(ctx context.Context) (any, error) {
			close(started)
			select {
			case <-release:
				return "late", nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		Cancel: func(string) bool {
			cancels.Add(1)
			return true
		},
		Abort: func(string) { aborts.Add(1) },
	}
	d, parentID, childID := startParentWithTool(t, cfg)
	<-started

	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolAbort, "stop")); err != nil {
		t.Fatal(err)
	}
	tr := waitParentTool(t, d, parentID)
	if tr.Status != flow.ToolFlowInterrupted || tr.Command != flow.ToolAbort {
		t.Fatalf("tool result = %#v", tr)
	}
	if aborts.Load() != 1 {
		t.Fatalf("abort calls = %d", aborts.Load())
	}
	if cancels.Load() != 0 {
		t.Fatalf("abort must not also call cancel: %d", cancels.Load())
	}
	close(release)
}

// TestToolFlowNonInterruptibleIgnoresControl 覆盖：没有内部终止协议的工具
// 不可中断，interrupt 只被忽略，子流程仍等自然结果。
func TestToolFlowNonInterruptibleIgnoresControl(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	cfg := flow.ToolFlowConfig{
		Execute: func(context.Context) (any, error) {
			close(started)
			<-release
			return "natural", nil
		},
		Interruptible: false,
	}
	d, parentID, childID := startParentWithTool(t, cfg)
	<-started

	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolInterrupt, "insert")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if d.Done(parentID) {
		t.Fatal("non-interruptible tool must keep waiting")
	}
	close(release)
	tr := waitParentTool(t, d, parentID)
	if tr.Status != flow.ToolFlowDone || tr.Output != "natural" {
		t.Fatalf("tool result = %#v", tr)
	}
}

// TestToolFlowDetachKeepsWaiting 覆盖：detach 只回 ack，子流程继续等 result；
// ack 之后 interrupt/detach 不再生效，最终仍以工具结果收口。
func TestToolFlowDetachKeepsWaiting(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	var detaches atomic.Int32
	cfg := flow.ToolFlowConfig{
		Detachable: true,
		Detach: func() bool {
			detaches.Add(1)
			return true
		},
		Execute: func(context.Context) (any, error) {
			close(started)
			<-release
			close(done)
			return "background", nil
		},
	}
	d, parentID, childID := startParentWithTool(t, cfg)
	<-started

	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolDetach, "async")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for detaches.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if d.Done(parentID) || d.Done(childID) {
		t.Fatal("detach ack must not end parent/child flow")
	}
	select {
	case <-done:
		t.Fatal("detached tool must keep running")
	default:
	}
	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolInterrupt, "late-insert")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if d.Done(childID) {
		t.Fatal("interrupt after detach must be ignored")
	}

	close(release)
	tr := waitParentTool(t, d, parentID)
	if tr.Status != flow.ToolFlowDone || tr.Output != "background" {
		t.Fatalf("tool result = %#v", tr)
	}
	if detaches.Load() != 1 {
		t.Fatalf("detach calls = %d", detaches.Load())
	}
}

// TestToolFlowCancelRejectedKeepsWaiting 覆盖：执行层拒绝取消（Cancel=false）时，
// interrupt 不会把调用误报成已停止，仍等自然结果。
func TestToolFlowCancelRejectedKeepsWaiting(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	cfg := flow.ToolFlowConfig{
		Execute: func(context.Context) (any, error) {
			close(started)
			<-release
			return "natural-after-reject", nil
		},
		Cancel: func(string) bool { return false },
	}
	d, parentID, childID := startParentWithTool(t, cfg)
	<-started

	if err := d.Deliver(childID, flow.ToolControlSignal(childID, flow.ToolInterrupt, "insert")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if d.Done(parentID) {
		t.Fatal("rejected cancel must keep waiting")
	}
	close(release)
	tr := waitParentTool(t, d, parentID)
	if tr.Status != flow.ToolFlowDone || tr.Output != "natural-after-reject" {
		t.Fatalf("tool result = %#v", tr)
	}
}
