// 分发器机制层测试：只用**自定义 Policy / 自定义 Origin** 验证「单订阅 → 组装 Event →
// 问 Policy → 逐目标投递」与 sink 注册表语义（framework 不含任何业务规则，故测试也不涉及
// instance_id / work_dir / 主题家族）。
package dispatch

import (
	"context"
	"fmt"
	"sync"
	"testing"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// rec 是投递记录（sink id → 收到的 "topic|payload"）。
type rec struct {
	mu  sync.Mutex
	got map[string][]string
}

func newRec() *rec { return &rec{got: map[string][]string{}} }

func (r *rec) send(id string) SendFunc {
	return func(topic string, payload []byte) {
		r.mu.Lock()
		r.got[id] = append(r.got[id], topic+"|"+string(payload))
		r.mu.Unlock()
	}
}

func (r *rec) of(id string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.got[id]...)
}

// newTestDispatcher 建总线 + 分发器并 Start（Cleanup 收尾）。
func newTestDispatcher(t *testing.T, opts Options) (mq.Bus, *Dispatcher) {
	t.Helper()
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	opts.Bus = bus
	d := New(opts)
	if err := d.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = d.Stop()
		_ = bus.Close()
	})
	return bus, d
}

func emit(bus mq.Bus, topic string, payload string) {
	bus.Emit(context.Background(), topic, []byte(payload)).Wait()
}

// TestAllowAllDeliversToAll：未注入 Policy（缺省 AllowAll）+ 两 sink → 两个都收到。
func TestAllowAllDeliversToAll(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	r := newRec()
	d.RegisterSink(Sink{ID: "w1", WorkDir: "A", Kind: SinkWindow}, r.send("w1"))
	d.RegisterSink(Sink{ID: "w2", WorkDir: "B", Kind: SinkWindow}, r.send("w2"))

	emit(bus, "session-receive", `{"x":1}`)

	for _, id := range []string{"w1", "w2"} {
		if got := r.of(id); len(got) != 1 || got[0] != `session-receive|{"x":1}` {
			t.Fatalf("%s 应收到 1 条事件，实际 %v", id, got)
		}
	}
}

// TestSinkInstancePassthrough：Sink.Instance 是**可选透传字段**（framework 不解释语义）：
// AllowAll 照常全投，Sinks() 原样返回；同 ID 覆盖时新值生效。
func TestSinkInstancePassthrough(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	r := newRec()
	d.RegisterSink(Sink{ID: "plugin:p1:1", WorkDir: "A", Kind: SinkPlugin, Instance: "plugin:p1:abc"}, r.send("p1"))
	d.RegisterSink(Sink{ID: "w1", WorkDir: "A", Kind: SinkWindow}, r.send("w1"))

	emit(bus, "filesys.changed", `{"x":1}`)

	if got := r.of("p1"); len(got) != 1 {
		t.Fatalf("插件 sink 应被 AllowAll 全投：%v", got)
	}
	if got := r.of("w1"); len(got) != 1 {
		t.Fatalf("窗口 sink 应被 AllowAll 全投：%v", got)
	}
	sinks := d.Sinks()
	if len(sinks) != 2 || sinks[0].Instance != "plugin:p1:abc" || sinks[0].Kind != SinkPlugin {
		t.Fatalf("Sinks() 应原样返回 Instance/Kind：%+v", sinks)
	}
	if sinks[1].Instance != "" {
		t.Fatalf("窗口 sink 未声明 Instance 时应为空：%+v", sinks[1])
	}
}

// TestCustomPolicySubset：自定义 Policy 只投子集 → 未选中的 sink 不收到。
func TestCustomPolicySubset(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{Policy: only("w2")})
	r := newRec()
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, r.send("w1"))
	d.RegisterSink(Sink{ID: "w2", Kind: SinkWindow}, r.send("w2"))

	emit(bus, "filesys.changed", `{}`)

	if got := r.of("w1"); len(got) != 0 {
		t.Fatalf("w1 未被策略选中，不应收到：%v", got)
	}
	if got := r.of("w2"); len(got) != 1 {
		t.Fatalf("w2 应收到：%v", got)
	}
}

// TestPolicyDropAll：Policy 返回空 → 整条事件丢弃。
func TestPolicyDropAll(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{Policy: dropAll{}})
	r := newRec()
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, r.send("w1"))

	emit(bus, "session-receive", `{}`)

	if got := r.of("w1"); len(got) != 0 {
		t.Fatalf("策略丢弃时不得投递：%v", got)
	}
}

// TestRegisterUnregister：注销后不再投递；重复注销幂等；注销只影响该 ID。
func TestRegisterUnregister(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	r := newRec()
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, r.send("w1"))
	d.RegisterSink(Sink{ID: "w2", Kind: SinkWindow}, r.send("w2"))

	d.UnregisterSink("w1")
	d.UnregisterSink("w1") // 幂等
	emit(bus, "task-started", `{}`)

	if got := r.of("w1"); len(got) != 0 {
		t.Fatalf("注销后不得再投递：%v", got)
	}
	if got := r.of("w2"); len(got) != 1 {
		t.Fatalf("未注销的 sink 应继续收到：%v", got)
	}
	if n := len(d.Sinks()); n != 1 {
		t.Fatalf("Sinks() 应只剩 1 个，实际 %d", n)
	}
}

// TestSameIDReregisterReplaces：同 ID 重复注册 = 覆盖投递函数（不产生双投）。
func TestSameIDReregisterReplaces(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	r := newRec()
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, func(string, []byte) {})
	d.RegisterSink(Sink{ID: "w1", WorkDir: "A", Kind: SinkWindow}, r.send("w1"))

	emit(bus, "task-started", `{}`)

	if got := r.of("w1"); len(got) != 1 {
		t.Fatalf("同 ID 覆盖后应恰好投递 1 次：%v", got)
	}
	if sinks := d.Sinks(); len(sinks) != 1 || sinks[0].WorkDir != "A" {
		t.Fatalf("同 ID 覆盖后注册表应只有新条目：%+v", sinks)
	}
}

// TestNilSendIgnored：send == nil 的注册被忽略（不 panic、不占位）。
func TestNilSendIgnored(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	d.RegisterSink(Sink{ID: "w1"}, nil)
	emit(bus, "task-started", `{}`)
	if n := len(d.Sinks()); n != 0 {
		t.Fatalf("nil SendFunc 不应登记：%d", n)
	}
}

// TestEventSrcPassthrough：Origin 解析值原样透传到 Event.Src（framework 不解释语义）。
func TestEventSrcPassthrough(t *testing.T) {
	var (
		mu     sync.Mutex
		gotSrc []string
	)
	bus, d := newTestDispatcher(t, Options{
		Policy: captureSrc{out: &gotSrc, mu: &mu},
		Origin: func(topic string, payload []byte) string {
			return "src:" + topic + "/" + string(payload)
		},
	})
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, func(string, []byte) {})

	emit(bus, "task-started", `1`)

	mu.Lock()
	defer mu.Unlock()
	if len(gotSrc) != 1 || gotSrc[0] != "src:task-started/1" {
		t.Fatalf("Event.Src 透传不符：%v", gotSrc)
	}
}

// TestNoOriginSrcEmpty：未注入 Origin → Src 恒空。
func TestNoOriginSrcEmpty(t *testing.T) {
	var (
		mu     sync.Mutex
		gotSrc []string
	)
	bus, d := newTestDispatcher(t, Options{Policy: captureSrc{out: &gotSrc, mu: &mu}})
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, func(string, []byte) {})

	emit(bus, "task-started", `1`)

	mu.Lock()
	defer mu.Unlock()
	if len(gotSrc) != 1 || gotSrc[0] != "" {
		t.Fatalf("未注入 Origin 时 Src 应为空：%v", gotSrc)
	}
}

// TestSinkPanicDoesNotBlockOthers：单个 sink 的 Send panic 不得中断其余 sink 投递。
func TestSinkPanicDoesNotBlockOthers(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	r := newRec()
	d.RegisterSink(Sink{ID: "bad", Kind: SinkWindow}, func(string, []byte) { panic("boom") })
	d.RegisterSink(Sink{ID: "good", Kind: SinkWindow}, r.send("good"))

	emit(bus, "task-started", `{}`)

	if got := r.of("good"); len(got) != 1 {
		t.Fatalf("异常 sink 不应拖累其它 sink：%v", got)
	}
}

// TestStartIdempotent：重复 Start 只订阅一次（事件不会重复投递）；Stop 后不再投递。
func TestStartIdempotent(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})
	r := newRec()
	d.RegisterSink(Sink{ID: "w1", Kind: SinkWindow}, r.send("w1"))

	if err := d.Start(); err != nil {
		t.Fatalf("重复 Start: %v", err)
	}
	emit(bus, "task-started", `{}`)
	if got := r.of("w1"); len(got) != 1 {
		t.Fatalf("重复 Start 后应恰好投递 1 次：%v", got)
	}

	if err := d.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	emit(bus, "task-started", `{}`)
	if got := r.of("w1"); len(got) != 1 {
		t.Fatalf("Stop 后不得再投递：%v", got)
	}
}

// TestStartWithoutBus：总线未注入 → Start 明确报错（不静默）。
func TestStartWithoutBus(t *testing.T) {
	if err := New(Options{}).Start(); err == nil {
		t.Fatal("总线未注入时 Start 应返回错误")
	}
}

// TestSinksSnapshotOrder：Sinks() 按注册序返回快照（不受后续注册影响）。
func TestSinksSnapshotOrder(t *testing.T) {
	_, d := newTestDispatcher(t, Options{})
	d.RegisterSink(Sink{ID: "b"}, func(string, []byte) {})
	d.RegisterSink(Sink{ID: "a"}, func(string, []byte) {})
	snap := d.Sinks()
	d.RegisterSink(Sink{ID: "c"}, func(string, []byte) {})

	if len(snap) != 2 || snap[0].ID != "b" || snap[1].ID != "a" {
		t.Fatalf("Sinks() 快照/顺序不符：%v", snap)
	}
}

// TestConcurrentRegisterAndDispatch：注册/注销与投递并发（-race 下无竞态、不 panic）。
func TestConcurrentRegisterAndDispatch(t *testing.T) {
	bus, d := newTestDispatcher(t, Options{})

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ { // 投递侧
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				emit(bus, "task-started", fmt.Sprintf(`{"i":%d}`, n))
			}
		}(i)
	}
	for i := 0; i < 4; i++ { // 注册/注销侧
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id := fmt.Sprintf("w%d", n)
			for j := 0; j < 50; j++ {
				d.RegisterSink(Sink{ID: id, Kind: SinkWindow}, func(string, []byte) {})
				if j%5 == 0 {
					d.UnregisterSink(id)
				}
				_ = d.Sinks()
			}
		}(i)
	}
	wg.Wait()
}

// ── 测试用策略 ─────────────────────────────────────────

// only 只投指定 id 的 sink。
type only string

func (o only) Deliver(_ Event, sinks []Sink) []Sink {
	var out []Sink
	for _, s := range sinks {
		if s.ID == string(o) {
			out = append(out, s)
		}
	}
	return out
}

// dropAll 丢弃全部。
type dropAll struct{}

func (dropAll) Deliver(Event, []Sink) []Sink { return nil }

// captureSrc 记录 Event.Src 并全投。
type captureSrc struct {
	mu  *sync.Mutex
	out *[]string
}

func (c captureSrc) Deliver(evt Event, sinks []Sink) []Sink {
	c.mu.Lock()
	*c.out = append(*c.out, evt.Src)
	c.mu.Unlock()
	return sinks
}
