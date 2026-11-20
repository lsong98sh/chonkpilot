package bridge

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
)

// emitEvent 发布一条 map 载荷事件（fire-and-forget；总线 promise 退场后的测试便捷）。
func emitEvent(t *testing.T, bus mq.Bus, subject string, payload map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(subject, raw); err != nil {
		t.Fatal(err)
	}
}

// TestReplayInstanceRegisterOnRegister：插件 spawn 晚于窗口登记时，`instance-register` 已 fanout 完毕
// （当时无插件会话）→ 必须在 plugin.register 后**补发**，否则自管索引插件拿不到 work_dir（不启动索引）。
// 覆盖：① 补发命中订阅；② instance-exit 后**不再补发**（补发数据源 = framework instance.Manager，
// 桥不自持登记副本）。
func TestReplayInstanceRegisterOnRegister(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()

	// 活动实例唯一视图（宿主生产环境由 llm/server 注入同一个 Manager）。
	im := instance.New(bus)
	if err := im.Start(); err != nil {
		t.Fatalf("instance manager: %v", err)
	}
	defer im.Stop()

	srv := New(Options{
		Bus:       bus,
		Addr:      filepath.Join(t.TempDir(), "plugin.sock"),
		Version:   "test",
		Instances: im,
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// ① 登记事件先于插件连接（旧行为 = 该插件永远收不到）
	emitEvent(t, bus, "instance-register", map[string]any{
		"instance_id": "gui-1", "work_dir": `C:\proj\demo`, "client_type": "gui",
	})

	cli := dialPlugin(t, ctx, srv.Addr())
	defer cli.Close()
	events := recvEvents(cli)
	registerPlugin(t, ctx, cli, "instance-register")

	f := recvFrame(t, events, 3*time.Second)
	if f.Name != "instance-register" {
		t.Fatalf("补发事件名 = %q，期望 instance-register", f.Name)
	}
	var got struct {
		InstanceID string `json:"instance_id"`
		WorkDir    string `json:"work_dir"`
	}
	if err := json.Unmarshal(f.Payload, &got); err != nil {
		t.Fatalf("补发载荷解析失败: %v（%s）", err, f.Payload)
	}
	if got.InstanceID != "gui-1" || got.WorkDir != `C:\proj\demo` {
		t.Fatalf("补发载荷 = %+v，期望 instance_id=gui-1 work_dir=C:\\proj\\demo", got)
	}

	// ② instance-exit → 缓存清除，后连接插件不再收到补发
	emitEvent(t, bus, "instance-exit", map[string]any{"instance_id": "gui-1"})
	cli2 := dialPlugin(t, ctx, srv.Addr())
	defer cli2.Close()
	events2 := recvEvents(cli2)
	registerPlugin(t, ctx, cli2, "instance-register")
	mustNoFrame(t, events2, 500*time.Millisecond)
}

// TestReplayInstanceRegisterOnRestart：插件**崩溃重启**（断开重连）后，仍处于活动状态的实例
// 必须再次补发 —— 否则重启后的插件要等下一轮载荷才恢复（G-83 ③ 的「推迟一轮」残留）。
func TestReplayInstanceRegisterOnRestart(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()

	im := instance.New(bus)
	if err := im.Start(); err != nil {
		t.Fatalf("instance manager: %v", err)
	}
	defer im.Stop()

	srv := New(Options{
		Bus:       bus,
		Addr:      filepath.Join(t.TempDir(), "plugin.sock"),
		Version:   "test",
		Instances: im,
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	emitEvent(t, bus, "instance-register", map[string]any{
		"instance_id": "gui-2", "work_dir": `C:\proj\restart`, "client_type": "gui",
	})

	// 第一次连接：注册即补发
	cli1 := dialPlugin(t, ctx, srv.Addr())
	events1 := recvEvents(cli1)
	registerPlugin(t, ctx, cli1, "instance-register")
	if f := recvFrame(t, events1, 3*time.Second); f.Name != "instance-register" {
		t.Fatalf("首次连接补发事件名 = %q", f.Name)
	}
	_ = cli1.Close() // 模拟插件崩溃

	// 第二次连接（重启）：活动实例仍在 → 必须再次补发
	cli2 := dialPlugin(t, ctx, srv.Addr())
	defer cli2.Close()
	events2 := recvEvents(cli2)
	registerPlugin(t, ctx, cli2, "instance-register")
	var got struct {
		InstanceID string `json:"instance_id"`
		WorkDir    string `json:"work_dir"`
	}
	f := recvFrame(t, events2, 3*time.Second)
	if f.Name != "instance-register" {
		t.Fatalf("重启后补发事件名 = %q，期望 instance-register", f.Name)
	}
	if err := json.Unmarshal(f.Payload, &got); err != nil {
		t.Fatalf("重启后补发载荷解析失败: %v（%s）", err, f.Payload)
	}
	if got.InstanceID != "gui-2" || got.WorkDir != `C:\proj\restart` {
		t.Fatalf("重启后补发载荷 = %+v", got)
	}
}

// dialPlugin 连接插件前门并完成 plugin.hello。
func dialPlugin(t *testing.T, ctx context.Context, addr string) transport.Conn {
	t.Helper()
	cli, err := transport.Dial(ctx, transport.Options{Backend: transport.BackendUDS, Addr: addr})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	res, err := cli.Call(ctx, "plugin.hello", map[string]any{"id": "com.example.replay"})
	if err != nil || !res.OK {
		t.Fatalf("hello: %+v %v", res, err)
	}
	return cli
}

// registerPlugin 以单个 async 订阅注册（pattern = 目标事件名）。
func registerPlugin(t *testing.T, ctx context.Context, cli transport.Conn, pattern string) {
	t.Helper()
	res, err := cli.Call(ctx, "plugin.register", map[string]any{
		"subscriptions": []map[string]any{{"id": "s-" + pattern, "pattern": pattern, "mode": "async"}},
	})
	if err != nil || !res.OK {
		t.Fatalf("register: %+v %v", res, err)
	}
}

// recvEvents 起一个后台接收协程：KindReq 直接应答 unsupported，其余（事件）入通道。
func recvEvents(cli transport.Conn) chan transport.Frame {
	events := make(chan transport.Frame, 16)
	go func() {
		for {
			f, err := cli.Recv()
			if err != nil {
				close(events)
				return
			}
			if f.Kind == transport.KindReq {
				_ = cli.Send(transport.Frame{Kind: transport.KindRes, ID: f.ID, Errors: []string{"unsupported"}})
				continue
			}
			events <- f
		}
	}()
	return events
}
