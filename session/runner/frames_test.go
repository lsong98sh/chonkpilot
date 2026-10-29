package runner

import (
	"testing"
	"time"
)

type frameTestPending struct {
	toolCallID string
	movedAt    string
}

func TestFramesMainFrame(t *testing.T) {
	var f Frames[frameTestPending]
	if f.Cur() != nil {
		t.Fatal("空栈 → 当前帧应为主帧（nil）")
	}
	if !f.OpenCurrent() {
		t.Fatal("主帧初始应为 open（无在飞项）")
	}
	// 懒初始化 + 登记：主帧 pending 非空 → 该帧不可续轮。
	f.CurrentPending()["tk"] = frameTestPending{toolCallID: "c1"}
	if f.OpenCurrent() {
		t.Fatal("主帧有 pending → 应不可续轮")
	}
	if !f.HasPending("tk") {
		t.Fatal("HasPending 应命中主帧登记")
	}
	pt, frame, ok := f.TakePending("tk")
	if !ok || frame != nil || pt.toolCallID != "c1" {
		t.Fatalf("TakePending=%+v,%v,%v", pt, frame, ok)
	}
	if !f.OpenCurrent() {
		t.Fatal("摘除唯一 pending 后主帧应回到 open")
	}
	// inflight 同样构成闸门。
	f.CurrentInflight()["c2"] = time.Now()
	if f.OpenCurrent() {
		t.Fatal("主帧有 inflight → 应不可续轮")
	}
	if got := f.ClearInflight("c2"); got != nil {
		t.Fatalf("主帧 inflight 摘除应返回 nil 帧：%+v", got)
	}
	if !f.OpenCurrent() {
		t.Fatal("摘除 inflight 后主帧应回到 open")
	}
}

func TestFramesInsertStack(t *testing.T) {
	var f Frames[frameTestPending]
	base := &Frame[frameTestPending]{}
	top := &Frame[frameTestPending]{}
	f.Push(base)
	f.Push(top)
	if f.Depth() != 2 || f.Cur() != top {
		t.Fatalf("栈顶应为最后压入帧：depth=%d", f.Depth())
	}
	// 当前帧（栈顶）登记不影响主帧判定。
	f.CurrentPending()["tk"] = frameTestPending{toolCallID: "top"}
	if f.OpenCurrent() {
		t.Fatal("栈顶帧有 pending → 当前帧不可续轮")
	}
	if !f.Open(&f.main) {
		t.Fatal("主帧自身仍应为 open")
	}
	// 摘除顺序 = 栈顶 → 栈底。
	pt, frame, ok := f.TakePending("tk")
	if !ok || frame != top || pt.toolCallID != "top" {
		t.Fatalf("应按栈顶命中：%+v,%v,%v", pt, frame, ok)
	}
	// ClearInflight 同理返回所属帧。
	f.InflightOf(base)["c3"] = time.Now()
	if got := f.ClearInflight("c3"); got != base {
		t.Fatalf("ClearInflight 应返回所属插入帧：%+v", got)
	}
	// Pop = 关帧：弹出后当前帧回到下一层。
	if got := f.Pop(); got != top {
		t.Fatalf("Pop 应弹出栈顶：%+v", got)
	}
	if f.Cur() != base {
		t.Fatal("Pop 后当前帧应为下一层")
	}
	if f.Pop() != base || f.Pop() != nil || f.Depth() != 0 {
		t.Fatal("逐层弹出后栈空，且空栈 Pop 幂等返回 nil")
	}
	if f.Cur() != nil || !f.OpenCurrent() {
		t.Fatal("栈空 → 当前帧回到主帧且 open")
	}
}

func TestFramesTakePendingMiss(t *testing.T) {
	var f Frames[frameTestPending]
	if _, frame, ok := f.TakePending("nope"); ok || frame != nil {
		t.Fatalf("未登记 id 应未命中：%v,%v", frame, ok)
	}
	if got := f.ClearInflight("nope"); got != nil {
		t.Fatalf("未登记 inflight 摘除应返回 nil：%+v", got)
	}
	if f.HasPending("nope") {
		t.Fatal("HasPending 不应命中")
	}
}

// TestFramesGateMatchesMigration 对照迁移前判定式：open = len(pending)==0 && len(inflight)==0。
func TestFramesOpenMatchesMigration(t *testing.T) {
	var f Frames[frameTestPending]
	frame := &Frame[frameTestPending]{Pending: map[string]frameTestPending{}, Inflight: map[string]time.Time{}}
	if !f.Open(frame) {
		t.Fatal("空表 → open")
	}
	frame.Pending["a"] = frameTestPending{}
	if f.Open(frame) {
		t.Fatal("有 pending → 非 open")
	}
	delete(frame.Pending, "a")
	frame.Inflight["b"] = time.Now()
	if f.Open(frame) {
		t.Fatal("有 inflight → 非 open")
	}
}
