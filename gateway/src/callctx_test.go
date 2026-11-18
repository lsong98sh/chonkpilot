// 第 1 条（ctx 入口 + 等待可取消）白盒测试：
// 调用方 ctx 在 sync 等待窗口取消 → doCall 在 1s 内返回 cancelled 语义结果，
// 且在飞任务被置为 cancelled（任务 ctx 不派生自调用方 ctx，取消由执行池显式收口）。
package mcpgateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// TestCallerCtxCancelStopsSyncWait：sync 调用阻塞等待时取消 caller ctx → 1s 内返回 cancelled。
func TestCallerCtxCancelStopsSyncWait(t *testing.T) {
	_, g := newTestGW(t, 5*time.Second)
	fk := newFakeProvider("fk", OriginBuiltin)
	addFakeProvider(t, g, fk, "slow")
	setToolMeta(t, g, "fk_slow", map[string]any{"async": "sync", "timeout": float64(0)})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		raw []byte
		err error
	}
	outCh := make(chan outcome, 1)
	payload := mustJSON(t, map[string]any{
		"name": "fk_slow", "instance_id": "ins", "turn": "t1", "tool_call_id": "call-ctx",
	})
	go func() {
		raw, err := g.Handle(ctx, "tools/call", payload)
		outCh <- outcome{raw: raw, err: err}
	}()

	select {
	case <-fk.started:
	case <-time.After(3 * time.Second):
		t.Fatal("sync 任务未启动")
	}
	taskID := taskIDByCallInInstance(t, g, "ins", "call-ctx")

	cancel()
	select {
	case o := <-outCh:
		if o.err != nil {
			t.Fatalf("Handle: %v", o.err)
		}
		var res map[string]any
		if err := json.Unmarshal(o.raw, &res); err != nil {
			t.Fatalf("unmarshal result: %v (raw=%s)", err, o.raw)
		}
		if res["isError"] != true {
			t.Fatalf("caller ctx 取消后应返回 isError: %v", res)
		}
		if sc, _ := res["structuredContent"].(map[string]any); sc == nil || sc["status"] != "cancelled" {
			t.Fatalf("应带 structuredContent.status=cancelled: %v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("caller ctx 取消后 doCall 未在 1s 内返回")
	}

	if st := tryPoolStatus(g, taskID); st == nil || st["state"] != "cancelled" {
		t.Fatalf("task %s state = %v, want cancelled", taskID, st)
	}
}
