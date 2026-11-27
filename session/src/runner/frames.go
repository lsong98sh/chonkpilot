package runner

import "time"

// Frame 是一次中途插入（LLM 轮次）的工具等待集合（TURNRUN-1 批次 5，2H §3.1「帧决策」）。
// 主帧不建结构体：**nil 帧 = 主帧**（零值 `Frames` 即可用）。
//
// Pending = 转异步挂起的登记（task_id → 发起信息，类型由调用方决定）；
// Inflight = 已派发、结果异步回喂的登记（tool_call_id → 派发时刻）。
type Frame[T any] struct {
	Pending  map[string]T
	Inflight map[string]time.Time
}

// Frames 是 LIFO 插入帧栈 + 主帧等待集合。
//
// **非并发安全**：调用方须在自身锁内使用（主仓 `turnCtx.mu`）。
// 判定口径（与迁移前 llm/server 逐项一致）：
//   - Open = 该帧 pending 与 inflight 皆空 → 该帧可续轮 / 可关帧；
//   - Current = 栈顶帧（栈空 = 主帧）；
//   - 摘除（TakePending / ClearInflight）按 栈顶 → 栈底 → 主帧 的顺序查找。
type Frames[T any] struct {
	main  Frame[T]
	stack []*Frame[T]
}

// Cur 返回栈顶插入帧（nil = 主帧）。
func (f *Frames[T]) Cur() *Frame[T] {
	if n := len(f.stack); n > 0 {
		return f.stack[n-1]
	}
	return nil
}

// Push 压入一帧（进入插入帧；调用方持锁）。
func (f *Frames[T]) Push(frame *Frame[T]) { f.stack = append(f.stack, frame) }

// Pop 弹出栈顶帧（关闭该插入帧；栈空 → nil，幂等无操作）。
func (f *Frames[T]) Pop() *Frame[T] {
	if n := len(f.stack); n > 0 {
		frame := f.stack[n-1]
		f.stack = f.stack[:n-1]
		return frame
	}
	return nil
}

// Open 报告某帧是否无在飞项（续轮闸门 / 关帧判据）；nil = 主帧。
func (f *Frames[T]) Open(frame *Frame[T]) bool {
	frame = f.resolve(frame)
	return len(frame.Pending) == 0 && len(frame.Inflight) == 0
}

// PendingOf 返回某帧的 pending 表（懒初始化）；nil = 主帧。
func (f *Frames[T]) PendingOf(frame *Frame[T]) map[string]T {
	frame = f.resolve(frame)
	if frame.Pending == nil {
		frame.Pending = map[string]T{}
	}
	return frame.Pending
}

// InflightOf 返回某帧的 inflight 表（懒初始化）；nil = 主帧。
func (f *Frames[T]) InflightOf(frame *Frame[T]) map[string]time.Time {
	frame = f.resolve(frame)
	if frame.Inflight == nil {
		frame.Inflight = map[string]time.Time{}
	}
	return frame.Inflight
}

// CurrentPending 返回当前帧（栈顶 / 主帧）的 pending 表。
func (f *Frames[T]) CurrentPending() map[string]T { return f.PendingOf(f.Cur()) }

// CurrentInflight 返回当前帧（栈顶 / 主帧）的 inflight 表。
func (f *Frames[T]) CurrentInflight() map[string]time.Time { return f.InflightOf(f.Cur()) }

// OpenCurrent 报告当前帧是否无在飞项（= 可续轮 / 当前帧已关）。
func (f *Frames[T]) OpenCurrent() bool { return f.Open(f.Cur()) }

// TakePending 从各帧摘除一个 pending 登记并返回其值与所属帧（nil = 主帧）。
// 查找顺序 = 栈顶向栈底 → 主帧（同一 id 只会登记在一帧）；未命中 → (零值, nil, false)。
func (f *Frames[T]) TakePending(id string) (T, *Frame[T], bool) {
	for i := len(f.stack) - 1; i >= 0; i-- {
		if v, ok := f.stack[i].Pending[id]; ok {
			delete(f.stack[i].Pending, id)
			return v, f.stack[i], true
		}
	}
	if v, ok := f.main.Pending[id]; ok {
		delete(f.main.Pending, id)
		return v, nil, true
	}
	var zero T
	return zero, nil, false
}

// ClearInflight 摘除一个 inflight 登记，返回所属帧（nil = 主帧 or 未登记）；未知 id 幂等无操作。
func (f *Frames[T]) ClearInflight(id string) *Frame[T] {
	for i := len(f.stack) - 1; i >= 0; i-- {
		if _, ok := f.stack[i].Inflight[id]; ok {
			delete(f.stack[i].Inflight, id)
			return f.stack[i]
		}
	}
	delete(f.main.Inflight, id)
	return nil
}

// HasPending 报告任一帧（含主帧）是否登记该 pending id。
func (f *Frames[T]) HasPending(id string) bool {
	if _, ok := f.main.Pending[id]; ok {
		return true
	}
	for _, frame := range f.stack {
		if _, ok := frame.Pending[id]; ok {
			return true
		}
	}
	return false
}

// EachPending 遍历**全部帧**（插入帧 + 主帧）的 pending 登记（只读；不初始化空表，
// 不改变任何状态）。调用方须持锁。用于「当前正在等哪些工具」这类只读快照。
func (f *Frames[T]) EachPending(fn func(id string, v T)) {
	for _, frame := range f.stack {
		for id, v := range frame.Pending {
			fn(id, v)
		}
	}
	for id, v := range f.main.Pending {
		fn(id, v)
	}
}

// EachInflight 遍历**全部帧**（插入帧 + 主帧）的 inflight 登记（只读；不初始化空表）。
// 调用方须持锁。
func (f *Frames[T]) EachInflight(fn func(id string, at time.Time)) {
	for _, frame := range f.stack {
		for id, at := range frame.Inflight {
			fn(id, at)
		}
	}
	for id, at := range f.main.Inflight {
		fn(id, at)
	}
}

// Depth 返回插入帧数（0 = 当前帧是主帧）。
func (f *Frames[T]) Depth() int { return len(f.stack) }

// resolve 把 nil 帧解析为主帧（nil 帧 = 主帧的口径集中在唯一处）。
func (f *Frames[T]) resolve(frame *Frame[T]) *Frame[T] {
	if frame == nil {
		return &f.main
	}
	return frame
}
