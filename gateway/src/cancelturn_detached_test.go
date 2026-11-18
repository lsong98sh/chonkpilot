// 第 1 条（turn 取消）规则 1 补充：auto 到阈值已 detach 的后台任务，仍必须被 CancelTurn 取消
// ——「已转后台」不等于 immune；turn 取消覆盖 sync/async/auto/manual 全部形态。
package mcpgateway

import (
	"testing"
	"time"
)

// TestCancelTurnCancelsDetachedTask：auto 阈值命中自动转后台后，CancelTurn 仍取消该任务。
func TestCancelTurnCancelsDetachedTask(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "auto-tool")
	setToolMeta(t, g, "fk_auto-tool", map[string]any{"async": "auto", "async-threshold": 0.1, "timeout": float64(0)})

	reportCh := make(chan map[string]any, 8)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	// auto 到阈值 → doCall 返回 pending（任务已 detach，后续终态经 report 交付）。
	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "fk_auto-tool", "instance_id": "ins", "turn": "t1", "tool_call_id": "call-auto",
	})
	taskID := gwPendingTaskID(t, res)
	select {
	case <-fk.started:
	case <-time.After(3 * time.Second):
		t.Fatal("auto 任务未启动")
	}
	if !taskDetached(t, g, taskID) {
		t.Fatalf("auto 阈值命中后任务 %s 应为 detached", taskID)
	}

	n, err := g.CancelTurn("ins", "t1")
	if err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if n != 1 {
		t.Fatalf("CancelTurn 取消数量 = %d, want 1（detached 任务也必须取消）", n)
	}
	if st := tryPoolStatus(g, taskID); st == nil || st["state"] != "cancelled" {
		t.Fatalf("detached task state = %v, want cancelled", st)
	}

	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "cancelled" {
			t.Fatalf("report = %v, want task_id=%s state=cancelled", r, taskID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("detached 任务取消后未回报 cancelled")
	}
	select {
	case r := <-reportCh:
		t.Fatalf("取消终态只应回报一次，却收到重复: %v", r)
	case <-time.After(300 * time.Millisecond):
	}
	if !waitUntil(5*time.Second, func() bool { return fk.invalidateCount() == 1 }) {
		t.Fatalf("detached 任务的取消阶梯未在 5s 内完成，invalidateCount=%d", fk.invalidateCount())
	}
}
