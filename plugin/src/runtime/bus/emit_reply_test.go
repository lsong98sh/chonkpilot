// emit_reply_test.go —— Emit 的 req_id 信封自动回执（promise 退场兼容层，2026-11-19）。
//
// 服务端 handler 保持「写 v.Result」的旧形态时，请求载荷带 req_id → 总线在派发完成后
// 自动按 {req_id, ok, result|error} 应答回同主题；buscall 客户端（长驻订阅按 req_id 路由）
// 即可收到。llm-server 12 文件 / mgr api 等 ~100 处 v.Result 写回由此零改动完成回执化。
package bus

import (
	"context"
	"encoding/json"
	"testing"
)

// onReplyEnv 收集同主题上的应答信封（order 50 在业务订阅者之后）。
func onReplyEnv(b Bus, subject string) (chan map[string]any, error) {
	out := make(chan map[string]any, 4)
	_, err := b.On(subject, 50, func(_ context.Context, _ string, v *Value) error {
		var env struct {
			ReqID  string         `json:"req_id"`
			OK     *bool          `json:"ok"`
			Result map[string]any `json:"result"`
			Error  string         `json:"error"`
		}
		if json.Unmarshal(v.Payload, &env) == nil && env.ReqID != "" && env.OK != nil {
			out <- map[string]any{"req_id": env.ReqID, "ok": *env.OK, "result": env.Result, "error": env.Error}
		}
		return nil
	})
	return out, err
}

// TestEmitAutoReplyResult：handler 写 v.Result → 应答 {req_id, ok:true, result}。
func TestEmitAutoReplyResult(t *testing.T) {
	b, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.On("probe-echo", 0, func(_ context.Context, _ string, v *Value) error {
		var req map[string]any
		_ = json.Unmarshal(v.Payload, &req)
		v.Result = map[string]any{"echo": req["id"]}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	replies, err := onReplyEnv(b, "probe-echo")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("probe-echo", []byte(`{"req_id":"r1","id":"x"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-replies:
		if r["ok"] != true || r["req_id"] != "r1" {
			t.Fatalf("envelope = %+v", r)
		}
		m, _ := r["result"].(map[string]any)
		if m["echo"] != "x" {
			t.Fatalf("result = %+v", r["result"])
		}
	default:
		t.Fatal("未收到自动回执信封")
	}
}

// TestEmitAutoReplyError：handler 返回 error → 应答 {req_id, ok:false, error}。
func TestEmitAutoReplyError(t *testing.T) {
	b, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.On("probe-fail", 0, func(_ context.Context, _ string, _ *Value) error {
		return errTestProbe
	}); err != nil {
		t.Fatal(err)
	}
	replies, err := onReplyEnv(b, "probe-fail")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("probe-fail", []byte(`{"req_id":"r2"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-replies:
		if r["ok"] != false || r["error"] == "" {
			t.Fatalf("envelope = %+v", r)
		}
	default:
		t.Fatal("未收到失败回执信封")
	}
}

// TestEmitNoReplyForEvents：无 req_id（纯事件）→ 不回执；有 req_id 但 handler 未写
// Result/Errors（事件类请求）→ 也不回执。
func TestEmitNoReplyForEvents(t *testing.T) {
	b, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	_, _ = b.On("probe-evt", 0, func(_ context.Context, _ string, _ *Value) error { return nil })
	replies, err := onReplyEnv(b, "probe-evt")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("probe-evt", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("probe-evt", []byte(`{"req_id":"r3"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-replies:
		t.Fatalf("事件/无写回请求不应回执: %+v", r)
	default:
	}
}

// TestEmitAutoReplyNoLoop：应答信封自身不再触发回执（无递归自激）。
func TestEmitAutoReplyNoLoop(t *testing.T) {
	b, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	count := 0
	_, _ = b.On("probe-loop", 0, func(_ context.Context, _ string, v *Value) error {
		var env struct {
			ReqID string `json:"req_id"`
			OK    *bool  `json:"ok"`
			Result *any  `json:"result"`
		}
		_ = json.Unmarshal(v.Payload, &env)
		if env.ReqID != "" && env.OK != nil && env.Result != nil {
			count++ // 收到应答信封（计数但不再写 Result）
			return nil
		}
		v.Result = map[string]any{"done": true}
		return nil
	})
	if err := b.Publish("probe-loop", []byte(`{"req_id":"r4"}`)); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("应答应恰派发一次（无回环），实得 %d", count)
	}
}

// errTestProbe 是探测用固定错误。
var errTestProbe = &probeError{}

type probeError struct{}

func (e *probeError) Error() string { return "probe failure" }
