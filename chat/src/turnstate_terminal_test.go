// 终态不可变 / 只写一次（第 2 条 C）：终态后的重复终止、迟到回执 / 插话事件语义。
package chat

import (
	"reflect"
	"testing"
)

// terminalState 构造一个已进入指定终态的 turn 状态。
func terminalState(t *testing.T, status TurnStatus) TurnState {
	t.Helper()
	return applyAll(t, NewTurnState("s", "t"),
		mkEvent(t, 1, TurnEventStart, nil),
		mkEvent(t, 2, TurnEventEnd, TurnEndPayload{Status: status}),
	)
}

// TestTurnStateTerminalEndIdempotent：同状态重复 turn_end 幂等；不同状态显式失败。
func TestTurnStateTerminalEndIdempotent(t *testing.T) {
	st := terminalState(t, TurnStatusComplete)

	// 同状态：接受 seq，状态不变。
	next, err := Apply(st, mkEvent(t, 3, TurnEventEnd, TurnEndPayload{Status: TurnStatusComplete}))
	if err != nil {
		t.Fatalf("重复 turn_end（同状态）应幂等：%v", err)
	}
	if next.Status != TurnStatusComplete || next.Seq != 3 {
		t.Fatalf("同状态 turn_end 后状态=%+v want status=completed seq=3", next)
	}
	if !reflect.DeepEqual(next.Stash, st.Stash) || !reflect.DeepEqual(next.Pending, st.Pending) ||
		!reflect.DeepEqual(next.Inflight, st.Inflight) || !reflect.DeepEqual(next.Frames, st.Frames) {
		t.Fatalf("同状态 turn_end 不得修改其它字段：before=%+v after=%+v", st, next)
	}

	// 不同状态：显式失败。
	if _, err := Apply(st, mkEvent(t, 3, TurnEventEnd, TurnEndPayload{Status: TurnStatusError})); err == nil {
		t.Fatal("completed 之后的 turn_end(failed) 应失败（终态不可改写）")
	}
}

// TestTurnStateTerminalLateToolResult：终态后的迟到回执只推进 seq，不改 Stash/Pending/Inflight。
func TestTurnStateTerminalLateToolResult(t *testing.T) {
	st := terminalState(t, TurnStatusComplete)
	before := st
	next, err := Apply(st, mkEvent(t, 3, TurnEventToolResult, ToolResult{CallID: "c1", Content: "late"}))
	if err != nil {
		t.Fatalf("终态后的 tool_result 不应报错：%v", err)
	}
	if next.Seq != 3 || next.Status != before.Status {
		t.Fatalf("应只推进 seq：before=%+v after=%+v", before, next)
	}
	if !reflect.DeepEqual(next.Stash, before.Stash) || !reflect.DeepEqual(next.Pending, before.Pending) ||
		!reflect.DeepEqual(next.Inflight, before.Inflight) {
		t.Fatalf("终态后的 tool_result 不得修改 Stash/Pending/Inflight：before=%+v after=%+v", before, next)
	}
}

// TestTurnStateTerminalLateInsert：终态后的迟到插话只推进 seq，不改 Frames。
func TestTurnStateTerminalLateInsert(t *testing.T) {
	st := terminalState(t, TurnStatusComplete)
	before := st
	next, err := Apply(st, mkEvent(t, 3, TurnEventInboxInsert, FrameState{FrameID: "f-late", Depth: 1}))
	if err != nil {
		t.Fatalf("终态后的 inbox_insert 不应报错：%v", err)
	}
	if next.Seq != 3 || next.Status != before.Status {
		t.Fatalf("应只推进 seq：before=%+v after=%+v", before, next)
	}
	if !reflect.DeepEqual(next.Frames, before.Frames) {
		t.Fatalf("终态后的 inbox_insert 不得修改 Frames：before=%+v after=%+v", before.Frames, next.Frames)
	}
}

// TestTurnStateTerminalLateConsume：终态后的迟到出栈同样只推进 seq（即使帧栈为空也不报错）。
func TestTurnStateTerminalLateConsume(t *testing.T) {
	st := terminalState(t, TurnStatusComplete)
	next, err := Apply(st, mkEvent(t, 3, TurnEventInboxConsume, InboxConsumePayload{FrameID: "none"}))
	if err != nil {
		t.Fatalf("终态后的 inbox_consume 不应报错：%v", err)
	}
	if next.Seq != 3 || len(next.Frames) != 0 {
		t.Fatalf("终态后的 inbox_consume 应只推进 seq：%+v", next)
	}
}
