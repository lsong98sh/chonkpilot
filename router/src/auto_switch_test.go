// D-65 auto 档位换 provider 白盒：可重试失败后在同一 `Call` 内切到下一个未用过的候选。
//
// 档位判定（能力值 0~5 / ±0.5）归宿主（llm 侧 `autoCandidates`）；本层只验证**切换状态机**：
// 只在可重试错误后换、不重复失败者、鉴权类不换、候选用尽回落到既有重试行为。
package router

import (
	"context"
	"sync"
	"testing"
	"time"
)

// autoFake 按 provider 名分别计数与施放行为。
type autoFake struct {
	mu    sync.Mutex
	calls map[string]int
	reqs  map[string]Request
	fn    func(spec Spec, req Request) error
}

func (f *autoFake) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *autoFake) request(name string) Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[name]
}

// newAutoRouter 注册一组 provider（同用 openai 协议 + fakeAdapter）。
func newAutoRouter(t *testing.T, f *autoFake, specs ...Spec) *Router {
	t.Helper()
	r := New(Config{})
	fa := &fakeAdapter{proto: ProtocolOpenAI}
	fa.streamFn = func(_ context.Context, spec Spec, req Request, out chan<- Event) error {
		f.mu.Lock()
		f.calls[spec.Name]++
		f.reqs[spec.Name] = req
		f.mu.Unlock()
		if err := f.fn(spec, req); err != nil {
			return err
		}
		out <- Event{Type: EvDone, FinishReason: "stop", Model: req.Options.Model}
		return nil
	}
	if err := r.registerAdapter(fa); err != nil {
		t.Fatalf("registerAdapter: %v", err)
	}
	for _, s := range specs {
		if err := r.Register(s); err != nil {
			t.Fatalf("Register(%q): %v", s.Name, err)
		}
	}
	return r
}

func newAutoFake(fn func(spec Spec, req Request) error) *autoFake {
	return &autoFake{calls: map[string]int{}, reqs: map[string]Request{}, fn: fn}
}

func serverErr() *Error {
	return &Error{Kind: ErrorServer, Message: "500", Retryable: true, Status: 500}
}

// TestAutoSwitchOnRetryableFailure：首选 5xx → 切到候选取回成功（候选按传入顺序，只试一次）。
func TestAutoSwitchOnRetryableFailure(t *testing.T) {
	f := newAutoFake(func(spec Spec, _ Request) error {
		if spec.Name == "p1" {
			return serverErr()
		}
		return nil
	})
	r := newAutoRouter(t, f,
		Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "m1"},
		Spec{Name: "p2", Protocol: ProtocolOpenAI, DefaultModel: "m2"},
	)

	ch, err := r.Call(context.Background(), Request{Provider: "p1", Options: CallOptions{
		MaxRetries: intp(1), Budget: 5 * time.Millisecond, AutoCandidates: []string{"p2"},
	}})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	evs := drain(t, ch)
	if len(evs) != 1 || evs[0].Type != EvDone {
		t.Fatalf("事件=%+v want 一条 done（候选切换后成功）", evs)
	}
	if f.count("p1") != 1 || f.count("p2") != 1 {
		t.Fatalf("调用次数 p1=%d p2=%d want 1/1", f.count("p1"), f.count("p2"))
	}
	// 请求体 model 折到新 provider 的默认模型（调用方未显式指定）。
	if got := f.request("p2").Options.Model; got != "m2" {
		t.Fatalf("切换后 model=%q want m2", got)
	}
}

// TestAutoSwitchNoRepeatAndExplicitModelKeep：候选链 p2 → p3，均失败过的不重复；显式 model 保留。
func TestAutoSwitchNoRepeatAndExplicitModelKeep(t *testing.T) {
	f := newAutoFake(func(spec Spec, _ Request) error {
		if spec.Name == "p3" {
			return nil
		}
		return serverErr()
	})
	r := newAutoRouter(t, f,
		Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "m1"},
		Spec{Name: "p2", Protocol: ProtocolOpenAI, DefaultModel: "m2"},
		Spec{Name: "p3", Protocol: ProtocolOpenAI, DefaultModel: "m3"},
	)

	ch, err := r.Call(context.Background(), Request{Provider: "p1", Options: CallOptions{
		Model: "override", MaxRetries: intp(3), Budget: 20 * time.Millisecond,
		AutoCandidates: []string{"p2", "p1", "p3"}, // p1 = 首选 → 跳过；不重复失败者
	}})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if evs := drain(t, ch); len(evs) != 1 || evs[0].Type != EvDone {
		t.Fatalf("事件=%+v want 一条 done", evs)
	}
	if f.count("p1") != 1 || f.count("p2") != 1 || f.count("p3") != 1 {
		t.Fatalf("调用次数 p1=%d p2=%d p3=%d want 1/1/1（失败者不重复）",
			f.count("p1"), f.count("p2"), f.count("p3"))
	}
	for _, name := range []string{"p1", "p2", "p3"} {
		if got := f.request(name).Options.Model; got != "override" {
			t.Fatalf("%s 收到的 model=%q want override（显式指定不被覆盖）", name, got)
		}
	}
}

// TestAutoSwitchNotOnAuthError：鉴权错误不可重试 → 不切候选、只请求一次。
func TestAutoSwitchNotOnAuthError(t *testing.T) {
	f := newAutoFake(func(spec Spec, _ Request) error {
		return &Error{Kind: ErrorAuth, Message: "401", Retryable: false, Status: 401}
	})
	r := newAutoRouter(t, f,
		Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "m1"},
		Spec{Name: "p2", Protocol: ProtocolOpenAI, DefaultModel: "m2"},
	)

	ch, err := r.Call(context.Background(), Request{Provider: "p1", Options: CallOptions{
		MaxRetries: intp(3), Budget: 20 * time.Millisecond, AutoCandidates: []string{"p2"},
	}})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	evs := drain(t, ch)
	if len(evs) != 1 || evs[0].Type != EvError || evs[0].Err == nil || evs[0].Err.Kind != ErrorAuth {
		t.Fatalf("事件=%+v want 一条 auth 错误终态", evs)
	}
	if f.count("p1") != 1 || f.count("p2") != 0 {
		t.Fatalf("调用次数 p1=%d p2=%d want 1/0（鉴权错误不换 provider）", f.count("p1"), f.count("p2"))
	}
}

// TestAutoSwitchExhaustedFallsBackToSameProvider：候选用尽 → 回落到既有重试行为（仍按次数上限）。
func TestAutoSwitchExhaustedFallsBackToSameProvider(t *testing.T) {
	f := newAutoFake(func(_ Spec, _ Request) error { return serverErr() })
	r := newAutoRouter(t, f,
		Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "m1"},
		Spec{Name: "p2", Protocol: ProtocolOpenAI, DefaultModel: "m2"},
	)

	ch, err := r.Call(context.Background(), Request{Provider: "p1", Options: CallOptions{
		MaxRetries: intp(2), Budget: 10 * time.Millisecond, AutoCandidates: []string{"p2"},
	}})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	evs := drain(t, ch)
	if len(evs) != 1 || evs[0].Type != EvError || evs[0].Err == nil || evs[0].Err.Kind != ErrorServer {
		t.Fatalf("事件=%+v want 一条 server 错误终态", evs)
	}
	// 首次 p1 → 切 p2 → 候选用尽后回到 p2 重试（次数上限 2）。
	if f.count("p1") != 1 || f.count("p2") != 2 {
		t.Fatalf("调用次数 p1=%d p2=%d want 1/2（候选用尽后按次数上限继续重试）", f.count("p1"), f.count("p2"))
	}
}

// TestAutoSwitchSkipsUnknownCandidates：未注册 / 内置保留名的候选被跳过，不影响终态。
func TestAutoSwitchSkipsUnknownCandidates(t *testing.T) {
	f := newAutoFake(func(spec Spec, _ Request) error {
		if spec.Name == "p1" {
			return serverErr()
		}
		return nil
	})
	r := newAutoRouter(t, f,
		Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "m1"},
		Spec{Name: "p2", Protocol: ProtocolOpenAI, DefaultModel: "m2"},
	)

	ch, err := r.Call(context.Background(), Request{Provider: "p1", Options: CallOptions{
		MaxRetries: intp(2), Budget: 10 * time.Millisecond,
		AutoCandidates: []string{"ghost", "echo", " ", "p2"},
	}})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if evs := drain(t, ch); len(evs) != 1 || evs[0].Type != EvDone {
		t.Fatalf("事件=%+v want 一条 done", evs)
	}
	if f.count("p1") != 1 || f.count("p2") != 1 {
		t.Fatalf("调用次数 p1=%d p2=%d want 1/1", f.count("p1"), f.count("p2"))
	}
}
