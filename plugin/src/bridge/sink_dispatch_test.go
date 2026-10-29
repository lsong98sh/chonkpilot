package bridge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/dispatch"
	"github.com/lsong98sh/chonkpilot-util/pathx"
)

// 本文件是 S3（49 §2.22.7「插件订阅接入 MQ 分发器」）的桥侧证据：
// 插件会话在 `plugin.hello` 后注册 sink（不再各有 `>` 订阅）、投递只走分发器 + 会话内
// pattern/filter 过滤、关会话即注销、`Filter.work_dir` 注册期校验。

// sinkHarness 是「真实总线 + 真实分发器 + 真实插件桥（临时 UDS）」。
type sinkHarness struct {
	bus  mq.Bus
	disp *dispatch.Dispatcher
	srv  *Server
}

func startSinkBridge(t *testing.T) *sinkHarness {
	t.Helper()
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	d := dispatch.New(dispatch.Options{Bus: bus}) // 未注入 Policy = AllowAll（机制层语义）
	srv := New(Options{
		Bus:      bus,
		Addr:     filepath.Join(t.TempDir(), "plugin.sock"),
		Version:  "test",
		Dispatch: d,
	})
	if err := srv.Start(); err != nil {
		_ = bus.Close()
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = srv.Close()
		_ = d.Stop()
		_ = bus.Close()
	})
	return &sinkHarness{bus: bus, disp: d, srv: srv}
}

// dialSinkPlugin 连接插件桥并按给定 work_dir 完成 plugin.hello。
func dialSinkPlugin(t *testing.T, srv *Server, id, workDir string) transport.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cli, err := transport.Dial(ctx, transport.Options{Backend: transport.BackendUDS, Addr: srv.Addr()})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	hello := map[string]any{"id": id}
	if workDir != "" {
		hello["work_dir"] = workDir
	}
	if res, err := cli.Call(ctx, "plugin.hello", hello); err != nil || !res.OK {
		t.Fatalf("hello: %+v %v", res, err)
	}
	return cli
}

// subscribe 发一条订阅（pattern + 可选 filter.work_dir）；返回错误文本（成功 = ""）。
func subscribe(t *testing.T, cli transport.Conn, pattern, filterWorkDir string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sub := map[string]any{"pattern": pattern}
	if filterWorkDir != "" {
		sub["filter"] = map[string]any{"work_dir": filterWorkDir}
	}
	res, err := cli.Call(ctx, "plugin.subscribe", map[string]any{"subscriptions": []any{sub}})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if res.OK {
		return ""
	}
	return strings.Join(res.Errors, "; ")
}

// evtStream 跑一个持续读取者（同一连接只允许一个 Recv 循环）。
func evtStream(cli transport.Conn) <-chan transport.Frame {
	ch := make(chan transport.Frame, 32)
	go func() {
		defer close(ch)
		for {
			f, err := cli.Recv()
			if err != nil {
				return
			}
			if f.Kind == transport.KindEvt {
				ch <- f
			}
		}
	}()
	return ch
}

// waitEvt 在流上等一条事件（超时返回 nil）。
func waitEvt(ch <-chan transport.Frame, timeout time.Duration) *transport.Frame {
	select {
	case f, ok := <-ch:
		if !ok {
			return nil
		}
		return &f
	case <-time.After(timeout):
		return nil
	}
}

func publishBus(t *testing.T, bus mq.Bus, topic, payload string) {
	t.Helper()
	bus.Emit(context.Background(), topic, []byte(payload)).Wait()
}

// TestPluginSinkRegisteredAfterHello：hello（带 work_dir）后注册 sink —— Kind=Plugin、
// WorkDir=会话 workdir、ID 带 plugin: 前缀、Instance 为空（未标识 → 策略放行）。
func TestPluginSinkRegisteredAfterHello(t *testing.T) {
	h := startSinkBridge(t)
	if n := len(h.disp.Sinks()); n != 0 {
		t.Fatalf("hello 前不应有 sink，实际 %d", n)
	}
	_ = dialSinkPlugin(t, h.srv, "sink.bot", `E:\ws1`)

	sinks := h.disp.Sinks()
	if len(sinks) != 1 {
		t.Fatalf("hello 后应注册 1 个 sink，实际 %+v", sinks)
	}
	s := sinks[0]
	if s.Kind != dispatch.SinkPlugin || !pathx.Same(s.WorkDir, `E:\ws1`) || s.Instance != "" {
		t.Fatalf("sink 字段不符：%+v", s)
	}
	if !strings.HasPrefix(s.ID, "plugin:sink.bot:") {
		t.Fatalf("sink ID 应为 plugin:<id>:<seq>，实际 %q", s.ID)
	}
}

// TestPluginSinkDeliveryOnceAndPattern: 只投命中订阅 pattern 的事件，且一条事件只投一次。
func TestPluginSinkDeliveryOnceAndPattern(t *testing.T) {
	h := startSinkBridge(t)
	cli := dialSinkPlugin(t, h.srv, "sink.once", `E:\ws1`)
	stream := evtStream(cli)
	if msg := subscribe(t, cli, "filesys.changed", ""); msg != "" {
		t.Fatalf("subscribe: %s", msg)
	}

	publishBus(t, h.bus, "filesys.changed", `{"work_dir":"E:\\ws1","path":"a.txt"}`)
	f := waitEvt(stream, 3*time.Second)
	if f == nil || f.Name != "filesys.changed" {
		t.Fatalf("应收到 filesys.changed，实际 %+v", f)
	}
	if next := waitEvt(stream, 200*time.Millisecond); next != nil {
		t.Fatalf("同一事件不得重复投递（收到第二条 %s）", next.Name)
	}

	// 未命中订阅 pattern 的主题 → 不下发。
	publishBus(t, h.bus, "task-started", `{"work_dir":"E:\\ws1"}`)
	if next := waitEvt(stream, 300*time.Millisecond); next != nil {
		t.Fatalf("未订阅的主题不得下发，实际收到 %s", next.Name)
	}
}

// TestPluginSinkRegisterBeforeSubscribe：注册 sink 不依赖插件先订阅 —— 先 hello 后订阅也可，
// matches 在投递时现查（订阅前的同一事件不补发）。
func TestPluginSinkRegisterBeforeSubscribe(t *testing.T) {
	h := startSinkBridge(t)
	cli := dialSinkPlugin(t, h.srv, "sink.late", "")
	stream := evtStream(cli)

	publishBus(t, h.bus, "filesys.changed", `{"work_dir":"E:\\ws1"}`)
	if f := waitEvt(stream, 200*time.Millisecond); f != nil {
		t.Fatalf("未订阅前不得下发，实际收到 %s", f.Name)
	}

	if msg := subscribe(t, cli, "filesys.changed", ""); msg != "" {
		t.Fatalf("subscribe: %s", msg)
	}
	publishBus(t, h.bus, "filesys.changed", `{"work_dir":"E:\\ws1","n":2}`)
	if f := waitEvt(stream, 3*time.Second); f == nil || f.Name != "filesys.changed" {
		t.Fatalf("订阅后应收到事件，实际 %+v", f)
	}
}

// TestPluginSinkUnregisteredOnClose：会话关闭 → sink 注销（不再出现在注册表；幂等）。
func TestPluginSinkUnregisteredOnClose(t *testing.T) {
	h := startSinkBridge(t)
	cli := dialSinkPlugin(t, h.srv, "sink.close", `E:\ws1`)
	if n := len(h.disp.Sinks()); n != 1 {
		t.Fatalf("hello 后应注册 1 个 sink，实际 %d", n)
	}
	_ = cli.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.disp.Sinks()) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("会话关闭后 sink 应被注销，实际仍有 %+v", h.disp.Sinks())
}

// TestSubscriptionFilterWorkDir：`filter.work_dir` 三种取值（空 / "*" / "self"）接受；
// 与自身 workdir 相同（大小写 / 分隔符不同也算）接受；不同 → 注册期拒绝（subscription_denied）。
func TestSubscriptionFilterWorkDir(t *testing.T) {
	h := startSinkBridge(t)

	// ① 未声明的会话 + 显式路径 → 拒绝（无基准可比，不能按指定目录订阅）。
	noWD := dialSinkPlugin(t, h.srv, "sink.nowd", "")
	if msg := subscribe(t, noWD, "filesys.changed", `E:\ws1`); !strings.Contains(msg, CodeSubscriptionDenied) {
		t.Fatalf("未声明 work_dir 时显式路径应被拒，实际 %q", msg)
	}

	// ② 已声明的会话："" / "*" / "self" / 同目录（异形写法）→ 接受。
	cli := dialSinkPlugin(t, h.srv, "sink.wd", `E:\ws1`)
	for _, wd := range []string{"", "*", "self", `e:/WS1`} {
		if msg := subscribe(t, cli, "filesys.changed", wd); msg != "" {
			t.Fatalf("filter.work_dir=%q 应被接受，实际 %q", wd, msg)
		}
	}

	// ③ 与自身 workdir 不同 → 拒绝。
	if msg := subscribe(t, cli, "filesys.changed", `E:\ws2`); !strings.Contains(msg, CodeSubscriptionDenied) {
		t.Fatalf("别的 workdir 应被拒，实际 %q", msg)
	}
}

// TestPluginSinkNoOwnSubscription：注入分发器后本桥**不再**自订阅 ">"（否则会双投）——
// 未 hello 的会话不会收到任何事件（无 sink 可投）。
func TestPluginSinkNoOwnSubscription(t *testing.T) {
	h := startSinkBridge(t)
	if h.srv.sub != nil {
		t.Fatal("注入分发器后不应再有自有 \">\" 订阅")
	}
	if n := len(h.disp.Sinks()); n != 0 {
		t.Fatalf("初始 sink 数应为 0，实际 %d", n)
	}
}
