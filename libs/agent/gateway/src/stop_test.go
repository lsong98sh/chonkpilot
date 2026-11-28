// 第 1 条（Stop 收口）白盒测试：
// Stop 置 stopped → 取消全部在飞执行 → 最多等 ctx（200ms）→ 关闭 provider；
// 任务 cancelled、执行 goroutine 全部退出（wg 归零）、且 **不产生** mcp-tasks-report。
package mcpgateway

import (
	"context"
	"testing"
	"time"
)

// TestStopCancelsInflightNoReport：3 个 running 任务，Stop(ctx 200ms) 返回后全部 cancelled，
// wg 归零（未收口数 0），且 Stop 期间与之后都没有 onDone 回报。
func TestStopCancelsInflightNoReport(t *testing.T) {
	bus, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "a", "b", "c")
	for _, name := range []string{"a", "b", "c"} {
		setToolMeta(t, g, "fk_"+name, map[string]any{"async": "async"})
	}

	reportCh := make(chan map[string]any, 8)
	bus.on(eventTaskReport, func(m map[string]any) { reportCh <- m })

	var ids []string
	for _, name := range []string{"a", "b", "c"} {
		res := gwCall(t, bus, "tools/call", map[string]any{
			"name": "fk_" + name, "instance_id": "ins", "turn": "t1",
			"tool_call_id": "call-" + name,
		})
		ids = append(ids, gwPendingTaskID(t, res))
	}
	// 三个上游调用都已启动（任务进入 running）。
	for i := 0; i < 3; i++ {
		select {
		case <-fk.started:
		case <-time.After(3 * time.Second):
			t.Fatalf("第 %d 个任务未启动", i+1)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := g.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	for _, id := range ids {
		if st := tryPoolStatus(g, id); st == nil || st["state"] != "cancelled" {
			t.Fatalf("Stop 后 task %s state = %v, want cancelled", id, st)
		}
	}
	// wg 归零：再次 close 应立刻返回且未收口数为 0（Stop 已等待全部执行 goroutine 退出）。
	remaining, cerr := g.tm.close(context.Background())
	if cerr != nil || remaining != 0 {
		t.Fatalf("Stop 后未收口数量 = %d err=%v, want 0/nil", remaining, cerr)
	}
	// 无「停止后完成」回报。
	select {
	case r := <-reportCh:
		t.Fatalf("Stop 后不应有 onDone 回报，却收到: %v", r)
	case <-time.After(300 * time.Millisecond):
	}
	// Stop 后不再处理消息。
	if _, err := g.Handle(context.Background(), "tools/call", mustJSON(t, map[string]any{
		"name": "fk_a", "instance_id": "ins",
	})); err == nil {
		t.Fatal("Stop 后 Handle 应返回 stopped 错误")
	}
}
