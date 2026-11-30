// buscall_test.go —— 长驻订阅 req_id 路由 / 信封判定 / 超时 / 并发。
package buscall

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// fakeResponder 在 topic 上应答：请求带 req_id → 回 {req_id, ok, result|error}。
func fakeResponder(t *testing.T, bus mq.Bus, topic string, fn func(req map[string]any) (any, string)) {
	t.Helper()
	_, err := bus.On(topic, 0, func(_ context.Context, subject string, v *mq.Value) error {
		var req map[string]any
		if json.Unmarshal(v.Payload, &req) != nil {
			return nil
		}
		// 请求载荷（无顶层 ok 或无 result/error）不是应答 → 处理并应答。
		// 应答自带 result 信封（回环时 buscall.dispatch 不再投递，测试订阅方也应跳过）。
		if req["req_id"] == "" {
			return nil // 应答信封（已带 req_id 且有 ok/result）→ 不再应答回环
		}
		if _, hasOK := req["ok"]; hasOK {
			if _, hasResult := req["result"]; hasResult {
				return nil
			}
			if _, hasErr := req["error"]; hasErr {
				return nil
			}
		}
		result, errMsg := fn(req)
		resp := map[string]any{"req_id": req["req_id"], "ok": errMsg == ""}
		if errMsg == "" {
			resp["result"] = result
		} else {
			resp["error"] = errMsg
		}
		b, _ := json.Marshal(resp)
		_ = bus.Publish(subject, b)
		return nil
	})
	if err != nil {
		t.Fatalf("responder subscribe: %v", err)
	}
}

func TestCallRoundTrip(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	fakeResponder(t, bus, "data-demo-load", func(req map[string]any) (any, string) {
		return map[string]any{"echo": req["id"]}, ""
	})

	c := New(bus)
	defer c.Close()
	res, err := c.Call(context.Background(), "data-demo-load", map[string]any{"id": "llms"})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["echo"] != "llms" {
		t.Fatalf("result = %+v", res)
	}
}

func TestCallErrorReply(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	fakeResponder(t, bus, "data-demo-fail", func(map[string]any) (any, string) {
		return nil, "boom"
	})

	c := New(bus)
	defer c.Close()
	_, err = c.Call(context.Background(), "data-demo-fail", nil)
	if err == nil || err.Error() != "boom" {
		t.Fatalf("err = %v", err)
	}
}

// codedTestErr 模拟 filesys mapErr：error 文本 + 稳定 code。
type codedTestErr struct{}

func (codedTestErr) Error() string { return "target already exists" }
func (codedTestErr) Code() string  { return "exists" }

// TestErrorReplyCarriesCode：总线自动回执必须把 Code() 带进 error_codes，
// buscall 还原为 *ReplyError（bridge 据此回 error_codes，前端 err.code='exists'）。
func TestErrorReplyCarriesCode(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	_, err = bus.On("data-coded-fail", 0, func(_ context.Context, _ string, v *mq.Value) error {
		v.Errors = append(v.Errors, codedTestErr{})
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	c := New(bus)
	defer c.Close()
	_, err = c.Call(context.Background(), "data-coded-fail", map[string]any{"x": 1})
	re, ok := err.(*ReplyError)
	if !ok {
		t.Fatalf("want *ReplyError, got %T %v", err, err)
	}
	if re.Code() != "exists" || re.Error() != "target already exists" {
		t.Fatalf("ReplyError = %+v", re)
	}
}

func TestCallTimeout(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	// 无应答方。
	c := New(bus)
	defer c.Close()
	start := time.Now()
	_, err = c.CallWithTimeout(context.Background(), 50*time.Millisecond, "data-no-resp", nil)
	if _, ok := err.(*TimeoutError); !ok {
		t.Fatalf("want TimeoutError, got %v", err)
	}
	if time.Since(start) < 40*time.Millisecond {
		t.Fatal("超时未生效")
	}
}

// 业务载荷含顶层 ok 的请求不得被当成应答跳过（信封判定口径同 persist.isLoopbackReply）。
func TestRequestWithTopLevelOKNotTreatedAsReply(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	// 应答方故意检查：若客户端把「带 ok 的请求」误判为应答而不发布，这里收不到。
	// 应答信封自带 result → 走 isReply 短路，不再回环应答。
	_, err = bus.On("data-demo-ok", 0, func(_ context.Context, subject string, v *mq.Value) error {
		var req map[string]any
		if json.Unmarshal(v.Payload, &req) != nil {
			return nil
		}
		// 回环防护（同 persist.isLoopbackReply 口径）：应答信封（顶层 ok + result/error）
		// 不再应答，否则同主题应答会自激递归。请求载荷的 ok 无 result → 仍正常应答。
		if _, hasOK := req["ok"]; hasOK {
			if _, hasResult := req["result"]; hasResult {
				return nil
			}
			if _, hasErr := req["error"]; hasErr {
				return nil
			}
		}
		resp := map[string]any{"req_id": req["req_id"], "ok": true, "result": map[string]any{"seen": true}}
		b, _ := json.Marshal(resp)
		_ = bus.Publish(subject, b)
		return nil
	})
	if err != nil {
		t.Fatalf("responder subscribe: %v", err)
	}

	c := New(bus)
	defer c.Close()
	res, err := c.Call(context.Background(), "data-demo-ok", map[string]any{"ok": true, "id": "x"})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if m, _ := res.(map[string]any); m["seen"] != true {
		t.Fatalf("result = %+v", res)
	}
}

func TestConcurrentCallsRoutedByReqID(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	fakeResponder(t, bus, "data-demo-conc", func(req map[string]any) (any, string) {
		return map[string]any{"n": req["n"]}, ""
	})

	c := New(bus)
	defer c.Close()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := c.Call(context.Background(), "data-demo-conc", map[string]any{"n": i})
			if err != nil {
				t.Errorf("call %d: %v", i, err)
				return
			}
			if m, _ := res.(map[string]any); m["n"].(float64) != float64(i) {
				t.Errorf("call %d got %v (req_id 路由串了)", i, res)
			}
		}(i)
	}
	wg.Wait()
}

func TestNilBusAndClosed(t *testing.T) {
	c := New(nil)
	if _, err := c.Call(context.Background(), "x", nil); err != ErrNoBus {
		t.Fatalf("want ErrNoBus, got %v", err)
	}
	c.Close() // 幂等
	c.Close()
}
