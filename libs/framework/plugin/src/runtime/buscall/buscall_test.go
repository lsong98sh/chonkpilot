// buscall 单测：同主题 req_id 回执客户端（总线 promise 退场后的请求-应答机制）。
// 覆盖：成功应答路由、失败信封（ok:false）、超时无应答、ctx 取消的取消信封发布。
package buscall

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// serveEcho 起一个「回显」服务端：请求带 req_id → 应答 {req_id, ok:true, result}。
func serveEcho(t *testing.T, bus mq.Bus) {
	t.Helper()
	_, err := bus.On("demo-echo", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if json.Unmarshal(v.Payload, &m) != nil {
			return nil
		}
		if _, isReply := m["ok"]; isReply {
			return nil // 应答信封回环防护（本测试服务端自觉跳过）
		}
		resp, _ := json.Marshal(map[string]any{"req_id": m["req_id"], "ok": true, "result": map[string]any{"echo": m["msg"]}})
		_ = bus.Publish("demo-echo", resp)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBuscallEchoRoundTrip(t *testing.T) {
	bus, _ := mq.New(mq.Options{})
	defer bus.Close()
	serveEcho(t, bus)

	c := New(bus)
	defer c.Close()
	res, err := c.CallWithTimeout(context.Background(), time.Second, "demo-echo", map[string]any{"msg": "hi"})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	m, _ := res.(map[string]any)
	if m["echo"] != "hi" {
		t.Fatalf("echo result = %#v", res)
	}
}

func TestBuscallFailureEnvelope(t *testing.T) {
	bus, _ := mq.New(mq.Options{})
	defer bus.Close()
	_, err := bus.On("demo-fail", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if json.Unmarshal(v.Payload, &m) != nil {
			return nil
		}
		if _, isReply := m["ok"]; isReply {
			return nil
		}
		resp, _ := json.Marshal(map[string]any{"req_id": m["req_id"], "ok": false, "error": "boom"})
		_ = bus.Publish("demo-fail", resp)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	c := New(bus)
	defer c.Close()
	_, err = c.CallWithTimeout(context.Background(), time.Second, "demo-fail", map[string]any{})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("失败信封 err = %v, want boom", err)
	}
}

func TestBuscallTimeoutNoResponder(t *testing.T) {
	bus, _ := mq.New(mq.Options{})
	defer bus.Close()
	c := New(bus)
	defer c.Close()
	_, err := c.CallWithTimeout(context.Background(), 100*time.Millisecond, "demo-none", map[string]any{})
	if _, ok := err.(*TimeoutError); !ok {
		t.Fatalf("无应答应超时, got %v", err)
	}
}

func TestBuscallNoBus(t *testing.T) {
	c := New(nil)
	if _, err := c.Call(context.Background(), "t", nil); err != ErrNoBus {
		t.Fatalf("nil bus 应 ErrNoBus, got %v", err)
	}
}

// TestBuscallCancelNotify：ctx 取消 → 同主题发 {req_id, cancel:true}（服务端可据此中止）。
func TestBuscallCancelNotify(t *testing.T) {
	bus, _ := mq.New(mq.Options{})
	defer bus.Close()

	var mu sync.Mutex
	var gotCancel bool
	_, err := bus.On("demo-slow", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if json.Unmarshal(v.Payload, &m) != nil {
			return nil
		}
		if cancel, _ := m["cancel"].(bool); cancel {
			mu.Lock()
			gotCancel = true
			mu.Unlock()
			return nil
		}
		return nil // 不应答：等客户端超时/取消
	})
	if err != nil {
		t.Fatal(err)
	}

	c := New(bus)
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_, _ = c.CallWithTimeout(ctx, 5*time.Second, "demo-slow", map[string]any{})
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Call 未随 ctx 取消返回")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := gotCancel
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("取消信封未发布到同主题")
}
