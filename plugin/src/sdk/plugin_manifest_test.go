package pluginsdk_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-plugin-framework/bridge"
	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	sdk "github.com/lsong98sh/chonkpilot-plugin-framework/sdk"
)

// startBridgeCapture 起一个真实插件桥，并捕获 `plugin.hello` 上报的 manifest 原始字节。
func startBridgeCapture(t *testing.T, captured *json.RawMessage, calls *int) *bridge.Server {
	t.Helper()
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	srv := bridge.New(bridge.Options{
		Bus:     bus,
		Addr:    filepath.Join(t.TempDir(), "plugin.sock"),
		Version: "test",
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
	srv := startBridgeCapture(t, &captured, &calls)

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
	srv := startBridgeCapture(t, new(json.RawMessage), new(int))
	if _, err := sdk.New(sdk.Options{Addr: srv.Addr()}); err == nil {
		t.Fatal("未提供 Manifest 应返回错误")
	}
}

// manifest 缺少 id/name/version → 明确失败（身份字段不得回退）。
func TestNewRejectsIncompleteManifest(t *testing.T) {
	srv := startBridgeCapture(t, new(json.RawMessage), new(int))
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
	ep, err := transport.Listen(transport.Options{Backend: transport.BackendTCP, Addr: "127.0.0.1:0"})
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
	return "tcp://" + ep.Addr(), ch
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
