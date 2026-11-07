// 异步任务「超时点立即返回 awaiting」白盒测试（2026-11-06，统一异步执行专题稿 §10.4）：
// manual/never 到超时点不再阻塞等用户裁决——doCall **立即返回** structuredContent.status="awaiting"
// + task_id；裁决（wait/detach/cancel）与最终结果均作为后续动作 / mcp-tasks-report 交付。
// timeout=0/-1 的「绝对无上限」语义不变（不设点、不发裁决、仍可取消）。
package mcpgateway

import (
	"testing"
	"time"
)

// awaitingOf 取 awaiting 返回的 structuredContent（失败即 Fatal）。
func awaitingOf(t *testing.T, res map[string]any) (string, map[string]any) {
	t.Helper()
	sc, ok := res["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("awaiting 返回缺 structuredContent: %v", res)
	}
	if st, _ := sc["status"].(string); st != "awaiting" {
		t.Fatalf("structuredContent.status = %v, want awaiting（res=%v）", sc["status"], res)
	}
	id, _ := sc["task_id"].(string)
	if id == "" {
		t.Fatalf("awaiting 返回缺 task_id: %v", res)
	}
	if res["isError"] == true {
		t.Fatalf("awaiting 不是错误，不应置 isError: %v", res)
	}
	if got := gwText(res); got == "" {
		t.Fatalf("awaiting 返回应带一条文本 content: %v", res)
	}
	return id, sc
}

// TestNeverTimeoutReturnsAwaitingImmediately：never 到超时点 → doCall **立即**返回 awaiting
// （不等待用户裁决）；字段 = status/task_id/reason/timeout_s/options；执行仍 running。
func TestNeverTimeoutReturnsAwaitingImmediately(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "never", "timeout": 0.1})
	evCh := subTimeout(t, bus)

	start := time.Now()
	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-aw", "tool_call_id": "call-aw",
	})
	var res map[string]any
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		res = o.res
	case <-time.After(2 * time.Second):
		t.Fatal("never 到超时点后 doCall 未立即返回 awaiting（仍在等裁决）")
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("awaiting 返回耗时 %v（应远小于裁决等待）", d)
	}
	taskID, sc := awaitingOf(t, res)
	if sc["reason"] != "timeout" {
		t.Fatalf("reason = %v, want timeout", sc["reason"])
	}
	if fs, _ := sc["timeout_s"].(float64); fs != 0.1 {
		t.Fatalf("timeout_s = %v, want 0.1", sc["timeout_s"])
	}
	if opts := strList(sc["options"]); len(opts) != 2 || opts[0] != "wait" || opts[1] != "cancel" {
		t.Fatalf("never options = %v, want [wait,cancel]", sc["options"])
	}
	// 事件照常发出（前端裁决条来源）。
	ev := waitTimeoutEvent(t, evCh)
	if ev["task_id"] != taskID || ev["reason"] != "timeout" {
		t.Fatalf("mcp-tools-timeout 标识不符: %v", ev)
	}
	// 执行仍 running（未被同步返回取消）。
	if st := poolStatus(t, g, taskID); st["state"] != "running" {
		t.Fatalf("awaiting 后执行 state = %v, want running", st["state"])
	}
	if n := fk.callCount("slow"); n != 1 {
		t.Fatalf("上游调用次数 = %d, want 1", n)
	}

	// 完成 → 只产生一次 mcp-tasks-report（asyncReport 已在 enterAwaiting 置位）。
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })
	close(fk.release)
	if st := awaitTerminal(t, g, taskID); st["state"] != "done" {
		t.Fatalf("执行终态 = %v, want done", st["state"])
	}
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" || r["result_summary"] != "done:slow" {
			t.Fatalf("report = %v, want task_id=%s state=done summary=done:slow", r, taskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no mcp-tasks-report within 3s")
	}
	select {
	case r := <-reportCh:
		t.Fatalf("终态只应回报一次，却收到重复: %v", r)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestManualTimeoutReturnsAwaitingImmediately：manual → awaiting options=[detach,cancel]，
// 且同样立即返回；detach 后终态经 report 交付一次。
func TestManualTimeoutReturnsAwaitingImmediately(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "srv")
	setToolMeta(t, g, "fk_srv", map[string]any{"async": "manual", "timeout": 0.1})
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_srv", "instance_id": "ins-m", "tool_call_id": "call-m",
	})
	var res map[string]any
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		res = o.res
	case <-time.After(2 * time.Second):
		t.Fatal("manual 到超时点后 doCall 未立即返回 awaiting")
	}
	taskID, sc := awaitingOf(t, res)
	if opts := strList(sc["options"]); len(opts) != 2 || opts[0] != "detach" || opts[1] != "cancel" {
		t.Fatalf("manual options = %v, want [detach,cancel]", sc["options"])
	}

	// 用户裁决 detach（进程内 DetachExec）→ 后台完成 → report done。
	bgID, err := g.DetachExec("ins-m", "call-m")
	if err != nil || bgID != taskID {
		t.Fatalf("DetachExec: task=%q err=%v（want %q）", bgID, err, taskID)
	}
	if st := poolStatus(t, g, taskID); st["awaiting"] != nil {
		t.Fatalf("detach 后 awaiting 未清除: %v", st)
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

// TestAwaitingWaitRevokesThenReport：awaiting → tools/wait（确认继续等待）→ 清 awaiting，
// 终态仍经 mcp-tasks-report 到达（不再依赖 waitCh 唤醒 doCall）；只回报一次。
func TestAwaitingWaitRevokesThenReport(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "never", "timeout": 0.1})
	evCh := subTimeout(t, bus)
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-w", "tool_call_id": "call-w",
	})
	var res map[string]any
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		res = o.res
	case <-time.After(2 * time.Second):
		t.Fatal("never 未立即返回 awaiting")
	}
	taskID, _ := awaitingOf(t, res)
	_ = waitTimeoutEvent(t, evCh)

	w := gwCall(t, bus, "tools/wait", map[string]any{"task_id": taskID, "instance_id": "ins-w"})
	if w["waiting"] != true || w["task_id"] != taskID {
		t.Fatalf("tools/wait 回执 = %v, want {waiting:true, task_id:%s}", w, taskID)
	}
	if st := poolStatus(t, g, taskID); st["awaiting"] != nil {
		t.Fatalf("wait 后 awaiting 未清除: %v", st)
	}

	close(fk.release)
	select {
	case r := <-reportCh:
		if r["task_id"] != taskID || r["state"] != "done" || r["result_summary"] != "done:slow" {
			t.Fatalf("wait 后终态 report = %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("wait 后终态未经 mcp-tasks-report 到达")
	}
	select {
	case r := <-reportCh:
		t.Fatalf("终态只应回报一次，却收到重复: %v", r)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestAwaitingCancelReportsOnce：awaiting 后取消 → 执行终态 cancelled，且只回报一次
// （asyncReport=true → 由执行 goroutine 统一回报）。
func TestAwaitingCancelReportsOnce(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "never", "timeout": 0.1})
	evCh := subTimeout(t, bus)
	reportCh := make(chan map[string]any, 4)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-c", "tool_call_id": "call-c",
	})
	var res map[string]any
	select {
	case o := <-out:
		if o.err != nil {
			t.Fatalf("call err: %v", o.err)
		}
		res = o.res
	case <-time.After(2 * time.Second):
		t.Fatal("never 未立即返回 awaiting")
	}
	taskID, _ := awaitingOf(t, res)
	_ = waitTimeoutEvent(t, evCh)

	if ok, err := g.CancelExec("ins-c", taskID); err != nil || !ok {
		t.Fatalf("CancelExec: ok=%v err=%v", ok, err)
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
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "never", "timeout": float64(0)})
	evCh := subTimeout(t, bus)

	out := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_slow", "instance_id": "ins-zero", "tool_call_id": "call-zero",
	})
	// 远超 CallTimeout=300ms：无上限 → 不设点、不发裁决（仍阻塞等完成/取消）。
	select {
	case ev := <-evCh:
		t.Fatalf("timeout=0 不应发裁决，却收到: %v", ev)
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
// wait 仅用于撤销超时；不得把正常在飞任务改成后台回报造成双份交付）。
func TestWaitOnlyInAwaiting(t *testing.T) {
	bus, g := newTestGW(t, 300*time.Millisecond)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "never", "timeout": float64(0)})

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
