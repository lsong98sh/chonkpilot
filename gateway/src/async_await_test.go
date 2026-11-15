// manual 四模式新语义白盒测试（2026-11-15）：
// 到「转异步阈值」后**不返回 awaiting、不阻塞裁决**，原同步调用继续等待真实结果；
// 只发 mcp-tools-timeout{blocking:true, mode:"manual", options:[detach,cancel]} 通知前端
// 「现在可转异步」。用户点转异步 → doCall 返回 pending；点取消 → 返回 cancelled；
// 不操作 → 完成时返回真实结果（且不额外发 mcp-tasks-report）。
// timeout=0/-1 的「绝对无上限」语义不变（不设点、不发通知、仍可取消）。
package mcpgateway

import (
	"testing"
	"time"
)

// pendingOf 取转异步 pending 返回的 structuredContent（失败即 Fatal）。
func pendingOf(t *testing.T, res map[string]any) (string, map[string]any) {
	t.Helper()
	sc, ok := res["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("pending 返回缺 structuredContent: %v", res)
	}
	if st, _ := sc["status"].(string); st != "pending" {
		t.Fatalf("structuredContent.status = %v, want pending（res=%v）", sc["status"], res)
	}
	id, _ := sc["task_id"].(string)
	if id == "" {
		t.Fatalf("pending 返回缺 task_id: %v", res)
	}
	if res["isError"] == true {
		t.Fatalf("pending 不是错误，不应置 isError: %v", res)
	}
	return id, sc
}

// TestManualThresholdKeepsWaitingThenCompletes：manual 到阈值 → 只发通知，调用仍阻塞；
// 不操作则完成后返回真实同步结果（不产生 mcp-tasks-report 双份交付）。
func TestManualThresholdKeepsWaitingThenCompletes(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-aw", "tool_call_id": "call-aw",
	})
	// 阈值事件：blocking=true（原调用仍在同步等待），options=[detach,cancel]。
	ev := waitTimeoutEvent(t, evCh)
	if ev["reason"] != "timeout" || ev["mode"] != "manual" || ev["blocking"] != true {
		t.Fatalf("mcp-tools-timeout 标识不符: %v", ev)
	}
	if opts := strList(ev["options"]); len(opts) != 2 || opts[0] != "detach" || opts[1] != "cancel" {
		t.Fatalf("manual options = %v, want [detach,cancel]", ev["options"])
	}
	taskID, _ := ev["task_id"].(string)
	if taskID == "" {
		t.Fatalf("阈值事件缺 task_id: %v", ev)
	}
	// 关键：doCall 不能提前返回（必须继续同步等待）。
	select {
	case o := <-out:
		t.Fatalf("manual 到阈值后不应返回（应继续同步等待），却收到: %v", o.res)
	case <-time.After(300 * time.Millisecond):
	}
	if st := poolStatus(t, g, taskID); st["state"] != "running" {
		t.Fatalf("到阈值后执行 state = %v, want running", st["state"])
	}
	if st := poolStatus(t, g, taskID); st["awaiting"] != nil {
		t.Fatalf("manual 新语义不应进入 awaiting: %v", st)
	}
	if n := fk.callCount("slow"); n != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", n)
	}

	// 不操作 → 完成 → 原调用返回真实结果。
	close(fk.release)
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if o.res["isError"] == true {
			t.Fatalf("正常完成不应 isError: %v", o.res)
		}
		if got := gwText(o.res); got != "done:slow" {
			t.Fatalf("同步结果 = %q, want done:slow", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("manual 完成后原调用未返回")
	}
	// 原同步调用已完成交付 → 不应再经 mcp-tasks-report 重复交付一次。
	select {
	case r := <-reportCh:
		t.Fatalf("同步完成不应产生重复 mcp-tasks-report: %v", r)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestManualThresholdDetachReturnsPending：manual 到阈值 → 点转异步 → 原调用返回 pending，
// 后台完成 → mcp-tasks-report done 一次。
func TestManualThresholdDetachReturnsPending(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "srv")
	setToolMeta(t, g, "fk_srv", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_srv", "instance_id": "ins-m", "tool_call_id": "call-m",
	})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	// 仍未返回。
	select {
	case o := <-out:
		t.Fatalf("manual 到阈值后不应返回 pending（须等用户转异步），却收到: %v", o.res)
	case <-time.After(250 * time.Millisecond):
	}

	// 用户转异步（进程内 DetachExec）→ 原调用返回 pending。
	bgID, err := g.DetachExec("ins-m", "call-m")
	if err != nil || bgID != taskID {
		t.Fatalf("DetachExec: task=%q err=%v（want %q）", bgID, err, taskID)
	}
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		id, sc := pendingOf(t, o.res)
		if id != taskID || sc["status"] != "pending" {
			t.Fatalf("pending 返回 = %v, want task_id=%s", sc, taskID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("转异步后原调用未返回 pending")
	}
	close(fk.release)
	if st := awaitTerminal(t, g, taskID); st["state"] != "done" {
		t.Fatalf("后台终态 = %v, want done", st["state"])
	}
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" {
			t.Fatalf("report = %v, want task_id=%s state=done", r, taskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no mcp-tasks-report within 3s")
	}
}

// TestManualThresholdCancelReturnsCancelled：manual 到阈值 → 点取消 → 原调用返回 cancelled，
// 且 mcp-tasks-report 只回报一次 cancelled。
func TestManualThresholdCancelReturnsCancelled(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "manual", "async-threshold": 0.1})
	evCh := subTimeout(t, bus)
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-c", "tool_call_id": "call-c",
	})
	ev := waitTimeoutEvent(t, evCh)
	taskID, _ := ev["task_id"].(string)
	select {
	case o := <-out:
		t.Fatalf("manual 到阈值后不应返回（须等用户操作），却收到: %v", o.res)
	case <-time.After(250 * time.Millisecond):
	}

	if ok, err := g.CancelExec("ins-c", "call-c"); err != nil || !ok {
		t.Fatalf("CancelExec: ok=%v err=%v", ok, err)
	}
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if o.res["isError"] != true {
			t.Fatalf("取消后同步调用应 isError: %v", o.res)
		}
		if sc, _ := o.res["structuredContent"].(map[string]any); sc == nil || sc["status"] != "cancelled" {
			t.Fatalf("取消后应带 structuredContent.status=cancelled: %v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后原调用未返回")
	}
	if st := awaitTerminal(t, g, taskID); st["state"] != "cancelled" {
		t.Fatalf("终态 = %v, want cancelled", st["state"])
	}
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "cancelled" {
			t.Fatalf("report = %v, want cancelled", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("取消后未回报 cancelled")
	}
	select {
	case r := <-reportCh:
		t.Fatalf("取消终态只应回报一次，却收到重复: %v", r)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestTimeoutZeroCancelableNoTimeoutEvent：timeout=0（绝对无上限）→ 不设点、不发
// mcp-tools-timeout；用户取消仍可达（任务 cancelled + 同步调用返回 cancelled）。
func TestTimeoutZeroCancelableNoTimeoutEvent(t *testing.T) {
	bus, g := newTestGW(t, 300*time.Millisecond)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": float64(0)})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-zero", "tool_call_id": "call-zero",
	})
	// 远超 CallTimeout=300ms：无上限 → 不设点、不发阈值通知（仍阻塞等完成/取消）。
	select {
	case ev := <-evCh:
		t.Fatalf("timeout=0 不应发阈值通知，却收到: %v", ev)
	case <-time.After(900 * time.Millisecond):
	}
	taskID := soleTaskID(t, g)
	if ok, err := g.CancelExec("ins-zero", taskID); err != nil || !ok {
		t.Fatalf("CancelExec: ok=%v err=%v", ok, err)
	}
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		if o.res["isError"] != true {
			t.Fatalf("取消后同步调用应 isError: %v", o.res)
		}
		if sc, _ := o.res["structuredContent"].(map[string]any); sc == nil || sc["status"] != "cancelled" {
			t.Fatalf("取消后应带 structuredContent.status=cancelled: %v", o.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("无上限调用取消后未返回")
	}
	if st := awaitTerminal(t, g, taskID); st["state"] != "cancelled" {
		t.Fatalf("task state = %v, want cancelled", st["state"])
	}
	select {
	case ev := <-evCh:
		t.Fatalf("取消也不应发 mcp-tools-timeout: %v", ev)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestWaitOnlyInAwaiting：非待裁决态（timeout=0 在飞）调用 tools/wait → error（61 §5.1：
// wait 仅用于撤销超时；manual 新语义已不进入 awaiting，任何在飞任务都不得被改成后台回报）。
func TestWaitOnlyInAwaiting(t *testing.T) {
	bus, g := newTestGW(t, 300*time.Millisecond)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": float64(0)})

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-na", "tool_call_id": "call-na",
	})
	time.Sleep(100 * time.Millisecond)
	taskID := soleTaskID(t, g)
	if err := gwCallErr(bus, "tools/wait", map[string]any{"task_id": taskID}); err == nil {
		t.Fatal("非 awaiting 态的 tools/wait 应返回 error")
	}
	if ok, _ := g.CancelExec("ins-na", taskID); !ok {
		t.Fatal("CancelExec 失败")
	}
	select {
	case <-out:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后调用未返回")
	}
	close(fk.release)
}
