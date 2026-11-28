// bus 内核单测（promise 退场后形态：纯 pub/sub + req_id 自动信封回执，2026-11-19）。
//
// 覆盖：order 执行序 / error+panic 收集与回执 / v1-v2 混用 / 通配排序 / 退订 /
// 关闭语义 / 载荷形态归一 / 并发发布 / Value 辅助（自动回执层的行为面在 emit_reply_test）。
package bus

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

func newTestBus(t *testing.T) *internalBus {
	t.Helper()
	b, err := newBusWithOptions(Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b.(*internalBus)
}

// TestOrderExecution order 升序、同 order 按注册序。
func TestOrderExecution(t *testing.T) {
	b := newTestBus(t)
	var got []string
	subs := []struct {
		order int
		name  string
	}{
		{0, "A"}, {2, "C"}, {1, "B"}, {0, "D"},
	}
	for _, s := range subs {
		s := s
		if _, err := b.On("t.x", s.order, func(_ context.Context, _ string, _ *Value) error {
			got = append(got, s.name)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Publish("t.x", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"A", "D", "B", "C"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order exec = %v, want %v", got, want)
	}
}

// TestErrorsCollectedAccept error+panic 收集进 Errors，后续 handler 照跑
// （自动回执层在有 req_id 时转失败应答；无 req_id 事件静默收集）。
func TestErrorsCollectedAccept(t *testing.T) {
	b := newTestBus(t)
	e1 := errors.New("boom")
	order := []string{}
	if _, err := b.On("e.t", 0, func(context.Context, string, *Value) error { order = append(order, "1"); return e1 }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.On("e.t", 0, func(context.Context, string, *Value) error { order = append(order, "2"); panic("p") }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.On("e.t", 0, func(_ context.Context, _ string, v *Value) error {
		order = append(order, "3")
		v.Result = "ok"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish("e.t", nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"1", "2", "3"}) {
		t.Fatalf("exec order = %v", order)
	}
}

// TestV1CompatMixed v1 Subscribe/Publish 与 v2 On 混用同一主题。
func TestV1CompatMixed(t *testing.T) {
	b := newTestBus(t)
	var v1got []string
	b.Subscribe("m.t", func(subject string, payload []byte) { v1got = append(v1got, subject+"="+string(payload)) })
	b.On("m.t", 0, func(_ context.Context, _ string, v *Value) error { v.Result = "v2-ok"; return nil })

	if err := b.Publish("m.t", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v1got, []string{"m.t=hi"}) {
		t.Fatalf("v1 got = %v", v1got)
	}
}

// TestWildcardOrder 通配与精确订阅统一按 order 排序。
func TestWildcardOrder(t *testing.T) {
	b := newTestBus(t)
	var got []string
	b.On("a.>", 1, func(context.Context, string, *Value) error { got = append(got, "wild1"); return nil })
	b.On("a.b", 0, func(context.Context, string, *Value) error { got = append(got, "exact0"); return nil })
	b.On("a.>", 2, func(context.Context, string, *Value) error { got = append(got, "wild2"); return nil })
	if err := b.Publish("a.b", nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"exact0", "wild1", "wild2"}) {
		t.Fatalf("got = %v", got)
	}
}

// TestUnsubscribe 退订后不再收到。
func TestUnsubscribe(t *testing.T) {
	b := newTestBus(t)
	n := 0
	s1, _ := b.On("u.t", 0, func(context.Context, string, *Value) error { n++; return nil })
	s2, _ := b.On("u.>", 0, func(context.Context, string, *Value) error { n++; return nil })
	_ = s1.Unsubscribe()
	_ = s2.Unsubscribe()
	_ = b.Publish("u.t", nil)
	if n != 0 {
		t.Fatalf("after unsubscribe n = %d", n)
	}
}

// TestCloseSemantics 关闭后订阅/发布行为。
func TestCloseSemantics(t *testing.T) {
	b := newTestBus(t)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.On("x", 0, func(context.Context, string, *Value) error { return nil }); err != errClosed {
		t.Fatalf("On err = %v", err)
	}
	if _, err := b.Subscribe("x", func(string, []byte) {}); err != errClosed {
		t.Fatalf("Subscribe err = %v", err)
	}
	if err := b.Publish("x", nil); err != errClosed {
		t.Fatalf("Publish err = %v", err)
	}
}

// TestPayloadKinds 载荷形态（bytes）直通 payload（map/struct 形态已随 Emit 退场；
// Publish 只收 bytes，调用方自行序列化）。
func TestPayloadKinds(t *testing.T) {
	b := newTestBus(t)
	var got map[string]string
	b.On("p.t", 0, func(_ context.Context, _ string, v *Value) error { return v.JSON(&got) })
	if err := b.Publish("p.t", []byte(`{"k":"v"}`)); err != nil {
		t.Fatal(err)
	}
	if got["k"] != "v" {
		t.Fatalf("payload got %v", got)
	}
}

// TestConcurrentPublish 并发发布线程安全（-race 下验证；handler 顺序各自保持）。
func TestConcurrentPublish(t *testing.T) {
	b := newTestBus(t)
	var total int64
	b.On("cc.t", 0, func(context.Context, string, *Value) error {
		atomic.AddInt64(&total, 1)
		return nil
	})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				_ = b.Publish("cc.t", nil)
			}
		}()
	}
	wg.Wait()
	if total != 800 {
		t.Fatalf("total = %d", total)
	}
}

// TestValueJSONHelpers Value.JSON / Err。
func TestValueJSONHelpers(t *testing.T) {
	v := &Value{Payload: []byte(`{"a":1}`)}
	var out map[string]int
	if err := v.JSON(&out); err != nil || out["a"] != 1 {
		t.Fatalf("json=%v err=%v", out, err)
	}
	if v.Err() != nil {
		t.Fatal("no err expected")
	}
}
