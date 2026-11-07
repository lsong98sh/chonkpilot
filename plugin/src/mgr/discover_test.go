package mgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 2026-11-02：插件发现 = 直接扫描插件根下的 `<id>/plugin.json`（极简启动信息，PLUGIN-LOAD-1 D12）；
// 同 id 取优先级更高的根。完整 manifest 由插件在 `plugin.hello` 上报（D12/D13）。
func TestDiscoverScansRootDirectly(t *testing.T) {
	high := t.TempDir()
	low := t.TempDir()
	writePluginMeta(t, filepath.Join(high, "demo"), "demo", "demo-high.exe")
	writePluginMeta(t, filepath.Join(low, "demo"), "demo", "demo-low.exe")
	writePluginMeta(t, filepath.Join(low, "extra"), "extra", "extra.exe")

	m := New(Options{Roots: []string{high, low}})
	m.discover()

	if len(m.plugins) != 2 {
		t.Fatalf("plugins = %d, want 2（demo 去重 + extra）", len(m.plugins))
	}
	if got := m.plugins["demo"].Root; got != filepath.Join(high, "demo") {
		t.Fatalf("demo root = %q, want 高优先级根 %q", got, filepath.Join(high, "demo"))
	}
	if exe, _ := m.plugins["demo"].Meta.command(); exe != "demo-high.exe" {
		t.Fatalf("demo cmd 未取高优先级根：%+v", m.plugins["demo"].Meta)
	}
	if _, ok := m.plugins["extra"]; !ok {
		t.Fatalf("低优先级根里的 extra 应被发现")
	}
}

// 目录里没有 plugin.json → 不猜 manifest（跳过）。
func TestDiscoverSkipsDirWithoutManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "nope"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(Options{Roots: []string{root}})
	m.discover()
	if len(m.plugins) != 0 {
		t.Fatalf("无 manifest 的目录不应被加载：%#v", m.plugins)
	}
}

// D13：plugin.json 的 id 与目录名不一致 → 该插件不加载（只校验 ID）。
func TestDiscoverRejectsMismatchedID(t *testing.T) {
	root := t.TempDir()
	writePluginMeta(t, filepath.Join(root, "demo"), "other", "demo.exe")
	m := New(Options{Roots: []string{root}})
	m.discover()
	if len(m.plugins) != 0 {
		t.Fatalf("id 不一致应跳过：%#v", m.plugins)
	}
}

// D12：cmd 缺省 = chonkpilot-plugin-<id>.exe；enabled 缺省 = true。
func TestPluginMetaDefaults(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"name":"演示"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := loadPluginMeta(dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	exe, args := meta.command()
	if exe != "chonkpilot-plugin-demo.exe" || len(args) != 0 {
		t.Fatalf("缺省 cmd 不符：exe=%q args=%v", exe, args)
	}
	if meta.Enabled != nil {
		t.Fatalf("缺省 enabled 应为 nil（由宿主按 true 处理）")
	}
}

// D12/D13：上报 manifest 只校验 id，合并后重发 registered（views/version 生效）。
func TestRegisterManifestMergesReported(t *testing.T) {
	m := New(Options{})
	p := &Plugin{ID: "demo", Meta: &PluginMeta{ID: "demo", Name: "演示"}, Manifest: &Manifest{ID: "demo"}, status: StatusStarting}
	m.plugins["demo"] = p
	m.order = []string{"demo"}

	raw := json.RawMessage(`{"id":"demo","name":"演示","version":"2.0.0","ui":{"views":[{"id":"config","entry":"webui/config.html"}]}}`)
	if err := m.registerManifest("demo", raw); err != nil {
		t.Fatal(err)
	}
	v, ok := m.viewByID("demo")
	if !ok || v.Version != "2.0.0" || len(v.Views) != 1 || v.Name != "演示" {
		t.Fatalf("上报 manifest 未合并：%+v", v)
	}

	// id 不一致 → 拒绝（hello 失败，插件进程退出）。
	if err := m.registerManifest("demo", json.RawMessage(`{"id":"other"}`)); err == nil {
		t.Fatalf("manifest.id 与插件 id 不一致应报错")
	}
	// id 缺失同样拒绝（D13：上报 id 必须等于插件 id，空值不得默认放行）。
	if err := m.registerManifest("demo", json.RawMessage(`{"name":"演示"}`)); err == nil {
		t.Fatalf("manifest.id 缺失应报错")
	}
}

// writePluginMeta 写一个极简 plugin.json（D12：id + cmd）。
func writePluginMeta(t *testing.T, dir, id, exe string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `{"id":"` + id + `","cmd":["` + exe + `"],"enabled":true}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}
