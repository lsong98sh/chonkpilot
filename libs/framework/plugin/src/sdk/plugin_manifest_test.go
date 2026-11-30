package pluginsdk_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-plugin-framework/bridge"
	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	sdk "github.com/lsong98sh/chonkpilot-plugin-framework/sdk"
)

// startBridgeCapture 起一个真实插件桥，并捕获 `plugin.hello` 上报的 manifest 原始字节。
// 传输 = WebSocket（S4 唯一后端）；令牌由调用方通过 EnvWSToken 注入 SDK。
func startBridgeCapture(t *testing.T, backend transport.Backend, token string, captured *json.RawMessage, calls *int) *bridge.Server {
	t.Helper()
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	addr := "127.0.0.1:0"
	to := transport.Options{Backend: transport.BackendWS, Token: token}
	srv := bridge.New(bridge.Options{
		Bus:       bus,
		Addr:      addr,
		Transport: to,
		Version:   "test",
		Plugins: bridge.PluginHooks{
			RegisterManifest: func(_ string, raw json.RawMessage) error {
				*calls++
				*captured = append(json.RawMessage(nil), raw...)
				return nil
			},
		},
	})
	if err := srv.Start(); err != nil {
		bus.Close()
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close(); _ = bus.Close() })
	return srv
}

// 内嵌 manifest → hello 原样上报；EnvRoot 下的 manifest.json 不得被读取。
func TestHelloReportsEmbeddedManifest(t *testing.T) {
	var captured json.RawMessage
	calls := 0
	srv := startBridgeCapture(t, transport.BackendWS, "", &captured, &calls)

	root := t.TempDir()
	t.Setenv(sdk.EnvRoot, root)
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte(`{"id":"demo","version":"9.9.9"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	embedded := []byte(`{"schema":"chonkpilot.plugin/v1","id":"demo","version":"2.0.0","name":"演示"}`)
	cli, err := sdk.New(sdk.Options{Addr: srv.Addr(), Manifest: embedded})
	if err != nil {
		t.Fatalf("sdk.New: %v", err)
	}
	defer cli.Close()

	if calls != 1 {
		t.Fatalf("RegisterManifest 调用次数 = %d, want 1", calls)
	}
	var got struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(captured, &got); err != nil {
		t.Fatalf("上报 manifest 解析失败: %v (raw=%s)", err, captured)
	}
	if got.ID != "demo" || got.Version != "2.0.0" {
		t.Fatalf("应上报内嵌 manifest（不得读盘）: %+v raw=%s", got, captured)
	}
	if cli.Manifest() == nil || cli.Manifest().Version != "2.0.0" {
		t.Fatalf("SDK 内部 manifest 快照不符: %+v", cli.Manifest())
	}
	// 显示名 / 版本从内嵌 manifest 派生（唯一来源）。
	if cli.Name() != "演示" || cli.Version() != "2.0.0" {
		t.Fatalf("Name()/Version() 应取自 manifest: name=%q version=%q", cli.Name(), cli.Version())
	}
}

// 未提供 Options.Manifest → 明确失败（插件必须内嵌 manifest，不允许回退 ID / 0.0.0）。
func TestNewRequiresManifest(t *testing.T) {
	srv := startBridgeCapture(t, transport.BackendWS, "", new(json.RawMessage), new(int))
	if _, err := sdk.New(sdk.Options{Addr: srv.Addr()}); err == nil {
		t.Fatal("未提供 Manifest 应返回错误")
	}
}

// manifest 缺少 id/name/version → 明确失败（身份字段不得回退）。
func TestNewRejectsIncompleteManifest(t *testing.T) {
	srv := startBridgeCapture(t, transport.BackendWS, "", new(json.RawMessage), new(int))
	for _, raw := range []string{
		`{"name":"演示","version":"2.0.0"}`,
		`{"id":"demo","version":"2.0.0"}`,
		`{"id":"demo","name":"演示"}`,
	} {
		if _, err := sdk.New(sdk.Options{Addr: srv.Addr(), Manifest: []byte(raw)}); err == nil {
			t.Fatalf("不完整 manifest 应失败: %s", raw)
		}
	}
}

// startHelloCapture 起一个最小传输端点，捕获 `plugin.hello` 的顶层 payload 并回应成功。
func startHelloCapture(t *testing.T) (addr string, payloads <-chan map[string]any) {
	t.Helper()
	ep, err := transport.Listen(transport.Options{Backend: transport.BackendWS, Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("transport.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ep.Close() })
	ch := make(chan map[string]any, 1)
	go func() {
		c, err := ep.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		f, err := c.Recv()
		if err != nil {
			return
		}
		var m map[string]any
		if err := json.Unmarshal(f.Payload, &m); err != nil {
			return
		}
		ch <- m
		_ = c.Send(transport.Frame{Kind: transport.KindRes, ID: f.ID, OK: true, Result: map[string]any{}})
	}()
	return ep.Addr(), ch
}

// hello 顶层不得再带 name / version：名称/版本由 manifest 自述，manifest 原样上报。
func TestHelloPayloadOmitsNameVersion(t *testing.T) {
	addr, payloads := startHelloCapture(t)
	embedded := []byte(`{"schema":"chonkpilot.plugin/v1","id":"demo","name":"演示","version":"2.0.0"}`)
	cli, err := sdk.New(sdk.Options{
		Addr:     addr,
		Manifest: embedded,
		Features: map[string]any{"mcp": "http"},
	})
	if err != nil {
		t.Fatalf("sdk.New: %v", err)
	}
	defer cli.Close()

	var got map[string]any
	select {
	case got = <-payloads:
	case <-time.After(5 * time.Second):
		t.Fatal("未捕获 plugin.hello payload")
	}
	if got["id"] != "demo" {
		t.Fatalf("hello.id = %v, want demo", got["id"])
	}
	if _, ok := got["name"]; ok {
		t.Fatalf("hello 顶层不应再有 name: %+v", got)
	}
	if _, ok := got["version"]; ok {
		t.Fatalf("hello 顶层不应再有 version: %+v", got)
	}
	mf, ok := got["manifest"].(map[string]any)
	if !ok {
		t.Fatalf("hello.manifest 缺失或类型不符: %+v", got["manifest"])
	}
	if mf["name"] != "演示" || mf["version"] != "2.0.0" || mf["id"] != "demo" {
		t.Fatalf("manifest 应原样上报: %+v", mf)
	}
	feat, ok := got["features"].(map[string]any)
	if !ok || feat["mcp"] != "http" {
		t.Fatalf("features 应原样上报: %+v", got["features"])
	}
}

// ws 前门（S2，2026-11-27）：同一套 hello/manifest 语义；令牌由宿主经环境变量下发。
func TestHelloOverWebSocket(t *testing.T) {
	var captured json.RawMessage
	calls := 0
	const token = "s3cret"
	srv := startBridgeCapture(t, transport.BackendWS, token, &captured, &calls)
	if !strings.HasPrefix(srv.Addr(), "ws://") || !strings.HasSuffix(srv.Addr(), "/ws") {
		t.Fatalf("ws 前门地址形态不符: %q", srv.Addr())
	}
	t.Setenv(sdk.EnvWSToken, token)

	embedded := []byte(`{"schema":"chonkpilot.plugin/v1","id":"demo-ws","version":"1.0.0","name":"WS 演示"}`)
	cli, err := sdk.New(sdk.Options{Addr: srv.Addr(), Manifest: embedded})
	if err != nil {
		t.Fatalf("sdk.New(ws): %v", err)
	}
	defer cli.Close()
	if calls != 1 {
		t.Fatalf("RegisterManifest 调用次数 = %d, want 1", calls)
	}
	var got struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(captured, &got); err != nil || got.ID != "demo-ws" {
		t.Fatalf("ws hello manifest 上报异常: %v raw=%s", err, captured)
	}
}

// ws 令牌不符 → 握手失败（SDK 明确报错，不静默降级）。
func TestWebSocketBadTokenRejected(t *testing.T) {
	srv := startBridgeCapture(t, transport.BackendWS, "right", new(json.RawMessage), new(int))
	t.Setenv(sdk.EnvWSToken, "wrong")
	_, err := sdk.New(sdk.Options{
		Addr:     srv.Addr(),
		Manifest: []byte(`{"schema":"chonkpilot.plugin/v1","id":"demo","version":"1.0.0","name":"x"}`),
	})
	if err == nil {
		t.Fatal("错误令牌应握手失败")
	}
}

// TestMCPRegisterCarriesPreHookSubject：manifest `mcp.pre_hook_subject` 随 plugin.mcp.register
// 上报（S5：history 的 server 级打点钩子）。宿主 manager 再把它透传给 gateway
// `mcp_server.pre_hook_subject`。
func TestMCPRegisterCarriesPreHookSubject(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()
	regCh := make(chan bridge.PluginMCPRegister, 1)
	srv := bridge.New(bridge.Options{
		Bus:     bus,
		Addr:    "127.0.0.1:0",
		Version: "test",
		Plugins: bridge.PluginHooks{
			RegisterManifest: func(string, json.RawMessage) error { return nil },
			RegisterMCP: func(_ context.Context, _ string, req bridge.PluginMCPRegister) error {
				regCh <- req
				return nil
			},
		},
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer srv.Close()

	embedded := []byte(`{"schema":"chonkpilot.plugin/v1","id":"demo-hook","version":"1.0.0","name":"hook demo",
		"mcp":{"mode":"http","namespace":"-","hot_tools":[],"pre_hook_subject":"demo-pre-tool-hook","pre_hook_scope":"global"}}`)
	cli, err := sdk.New(sdk.Options{Addr: srv.Addr(), Manifest: embedded})
	if err != nil {
		t.Fatalf("sdk.New: %v", err)
	}
	defer cli.Close()
	cli.Tool("demo_tool", "demo", map[string]any{"type": "object", "properties": map[string]any{}},
		func(context.Context, map[string]any, sdk.CallContext) (any, error) { return sdk.Text("ok"), nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = cli.Run(ctx) }()

	select {
	case req := <-regCh:
		if req.PreHookSubject != "demo-pre-tool-hook" {
			t.Fatalf("PreHookSubject = %q, want demo-pre-tool-hook", req.PreHookSubject)
		}
		if req.PreHookScope != "global" {
			t.Fatalf("PreHookScope = %q, want global（history 打点需覆盖其它 server 工具）", req.PreHookScope)
		}
		if len(req.HotTools) != 0 {
			t.Fatalf("hot_tools 应为空，got %v", req.HotTools)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("plugin.mcp.register 未到达宿主")
	}
}

// TestMCPDeferredDynamicRegister：`Options.MCPDeferred` → `Run` **不**自动起 MCP；
// 插件显式 `StartMCP` 才登记，`StopMCP` 注销（history 的工具面随「启用 + git」动态暴露）。
// 动态登记必须晚于 `plugin.register`（StartMCP 等待 ready，宿主随后补发活动实例）。
func TestMCPDeferredDynamicRegister(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()
	regCh := make(chan bridge.PluginMCPRegister, 4)
	unregCh := make(chan string, 4)
	srv := bridge.New(bridge.Options{
		Bus:     bus,
		Addr:    "127.0.0.1:0",
		Version: "test",
		Plugins: bridge.PluginHooks{
			RegisterManifest: func(string, json.RawMessage) error { return nil },
			RegisterMCP: func(_ context.Context, id string, req bridge.PluginMCPRegister) error {
				regCh <- req
				return nil
			},
			UnregisterMCP: func(_ context.Context, id string) error {
				unregCh <- id
				return nil
			},
		},
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer srv.Close()

	embedded := []byte(`{"schema":"chonkpilot.plugin/v1","id":"demo-deferred","version":"1.0.0","name":"deferred",
		"mcp":{"mode":"http","namespace":"-"}}`)
	cli, err := sdk.New(sdk.Options{Addr: srv.Addr(), Manifest: embedded, MCPDeferred: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("sdk.New: %v", err)
	}
	defer cli.Close()
	cli.Tool("demo_tool", "demo", map[string]any{"type": "object", "properties": map[string]any{}},
		func(context.Context, map[string]any, sdk.CallContext) (any, error) { return sdk.Text("ok"), nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = cli.Run(ctx) }()

	// plugin.register 回执后（ready）仍**不**自动登记 MCP。
	time.Sleep(400 * time.Millisecond)
	select {
	case r := <-regCh:
		t.Fatalf("MCPDeferred 下 Run 不应自动登记 MCP：%+v", r)
	default:
	}
	if err := cli.StartMCP(context.Background()); err != nil {
		t.Fatalf("StartMCP: %v", err)
	}
	select {
	case <-regCh:
	case <-time.After(5 * time.Second):
		t.Fatal("StartMCP 未登记 MCP")
	}
	// 幂等：重复 Start 不再登记。
	if err := cli.StartMCP(context.Background()); err != nil {
		t.Fatalf("StartMCP(2): %v", err)
	}
	select {
	case r := <-regCh:
		t.Fatalf("重复 StartMCP 不应再登记：%+v", r)
	case <-time.After(150 * time.Millisecond):
	}

	cli.StopMCP(context.Background())
	select {
	case id := <-unregCh:
		if id != "demo-deferred" {
			t.Fatalf("unregister id = %q", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StopMCP 未注销 MCP")
	}
	// 幂等：重复 Stop 不再注销。
	cli.StopMCP(context.Background())
	select {
	case id := <-unregCh:
		t.Fatalf("重复 StopMCP 不应再注销：%s", id)
	case <-time.After(150 * time.Millisecond):
	}
}
