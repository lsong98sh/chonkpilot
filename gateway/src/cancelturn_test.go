// 第 1 条（turn 取消）白盒测试：
// CancelTurn(instance, turn) 一次取消该 turn 的**全部** gateway 工具执行（sync/async 等一律），
// 且必须在发布线程立即返回——provider 取消阶梯在后台执行。
package mcpgateway

import (
	"testing"
	"time"
)

// taskIDByCallInInstance 在指定 instance 桶内按 exec_id / tool_call_id 定位任务 id
// （测试辅助；读操作持池锁）。
func taskIDByCallInInstance(t *testing.T, g *Gateway, instance, idOrCall string) string {
	t.Helper()
	g.tm.mu.Lock()
	defer g.tm.mu.Unlock()
	tk := g.tm.locate(instance, idOrCall)
	if tk == nil {
		t.Fatalf("task %s not found in instance %q", idOrCall, instance)
	}
	return tk.ID
}

// taskDetached 读取任务的 detached 标记（测试辅助；读操作持池锁）。
func taskDetached(t *testing.T, g *Gateway, taskID string) bool {
	t.Helper()
	g.tm.mu.Lock()
	defer g.tm.mu.Unlock()
	for _, b := range g.tm.execs {
		if tk, ok := b[taskID]; ok {
			return tk.detached
		}
	}
	t.Fatalf("task %s not found", taskID)
	return false
}

// TestCancelTurnCancelsSyncAndAsync：同一 turn 下的 sync 与 async 任务，CancelTurn 返回 2；
// 两个任务都 cancelled；CancelTurn 在 100ms 内返回；每个任务 onDone 恰好一次；
// provider 取消阶梯在 5s 内后台执行完毕。
func TestCancelTurnCancelsSyncAndAsync(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "sync-tool", "async-tool")
	setToolMeta(t, g, "fk_sync-tool", map[string]any{"async": "sync", "timeout": float64(0)})
	setToolMeta(t, g, "fk_async-tool", map[string]any{"async": "async"})

	reportCh := make(chan map[string]any, 8)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	// turnID 为空 → 0, nil（不报错、不取消任何任务）。
	if n, err := g.CancelTurn("ins", ""); err != nil || n != 0 {
		t.Fatalf("CancelTurn 空 turn = (%d,%v), want (0,nil)", n, err)
	}

	// sync：阻塞等待（timeout=0 = 无上限），Turn="t1"。
	syncOut := gwCallAsync(bus, "tools/call", map[string]any{
		"name": "fk_sync-tool", "instance_id": "ins", "turn": "t1", "tool_call_id": "call-sync",
	})
	select {
	case <-fk.started:
	case <-time.After(3 * time.Second):
		t.Fatal("sync 任务未启动")
	}
	syncID := taskIDByCallInInstance(t, g, "ins", "call-sync")

	// async：立即返回 pending，Turn="t1"。
	res := gwCall(t, bus, "tools/call", map[string]any{
		"name": "fk_async-tool", "instance_id": "ins", "turn": "t1", "tool_call_id": "call-async",
	})
	asyncID := gwPendingTaskID(t, res)
	select {
	case <-fk.started:
	case <-time.After(3 * time.Second):
		t.Fatal("async 任务未启动")
	}

	start := time.Now()
	n, err := g.CancelTurn("ins", "t1")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	if n != 2 {
		t.Fatalf("CancelTurn 取消数量 = %d, want 2", n)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("CancelTurn 耗时 %v，超过 100ms（阶梯不得在发布线程同步执行）", elapsed)
	}

	// 终态同步置位：CancelTurn 返回即可读到 cancelled。
	for _, id := range []string{syncID, asyncID} {
		if st := tryPoolStatus(g, id); st == nil || st["state"] != "cancelled" {
			t.Fatalf("task %s state = %v, want cancelled", id, st)
		}
	}
	// 原同步调用应收到 cancelled 语义结果。
	select {
	case o := <-syncOut:
		if o.err != nil {
			t.Fatalf("sync call err: %v", o.err)
		}
		if o.res["isError"] != true {
			t.Fatalf("取消后同步调用应 isError: %v", o.res)
		}
		if sc, _ := o.res["structuredContent"].(map[string]any); sc == nil || sc["status"] != "cancelled" {
			t.Fatalf("取消后应带 structuredContent.status=cancelled: %v", o.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后同步调用未返回")
	}

	// onDone 回报：每个任务恰好一次 cancelled。
	got := map[string]int{}
	deadline := time.After(5 * time.Second)
	for len(got) < 2 {
		select {
		case r := <-reportCh:
			id, _ := r["task_id"].(string)
			if id != syncID && id != asyncID {
				t.Fatalf("未知任务回报: %v", r)
			}
			if r["state"] != "cancelled" {
				t.Fatalf("report state = %v, want cancelled (task=%s)", r["state"], id)
			}
			got[id]++
		case <-deadline:
			t.Fatalf("5s 内未收到两个任务的 cancelled 回报: %v", got)
		}
	}
	select {
	case r := <-reportCh:
		t.Fatalf("取消终态只应回报一次，却收到重复: %v", r)
	case <-time.After(300 * time.Millisecond):
	}

	// 后台取消阶梯（onCancel → provider Terminate）两个任务各一次，5s 内完成。
	if !waitUntil(5*time.Second, func() bool { return fk.invalidateCount() == 2 }) {
		t.Fatalf("取消阶梯未在 5s 内完成，invalidateCount=%d", fk.invalidateCount())
	}
}

// waitUntil 轮询等待条件成立（测试辅助；带超时上限）。
func waitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}
