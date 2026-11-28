package mgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 2026-11-18：插件发现 = 扫描插件根下的 `<id>/plugin.ini`（目录名 = 插件 id）；
// 同 id 取优先级更高的根。完整 manifest 由插件在 `plugin.hello` 上报。
func TestDiscoverScansRootDirectly(t *testing.T) {
	high := t.TempDir()
	low := t.TempDir()
	writePluginINI(t, filepath.Join(high, "demo"), "[plugin]\ncmd=demo-high.exe\n")
	writePluginINI(t, filepath.Join(low, "demo"), "[plugin]\ncmd=demo-low.exe\n")
	writePluginINI(t, filepath.Join(low, "extra"), "[plugin]\ncmd=extra.exe\n")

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

// 目录里没有 plugin.ini → 跳过（plugin.json 不再支持）。
func TestDiscoverSkipsDirWithoutINI(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "nope")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 旧 plugin.json 不再被识别。
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"id":"nope","cmd":["nope.exe"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(Options{Roots: []string{root}})
	m.discover()
	if len(m.plugins) != 0 {
		t.Fatalf("无 plugin.ini 的目录不应被加载：%#v", m.plugins)
	}
}

// 目录名非法（idPattern）→ 跳过。
func TestDiscoverRejectsInvalidDirID(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "Bad_Name"), "[plugin]\ncmd=demo.exe\n")
	m := New(Options{Roots: []string{root}})
	m.discover()
	if len(m.plugins) != 0 {
		t.Fatalf("非法目录 id 应跳过：%#v", m.plugins)
	}
}

// cmd 必填；缺 cmd 的 plugin.ini → 报错 / 跳过（不再有目录约定缺省）。
func TestPluginMetaRequiresCmd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	writePluginINI(t, dir, "[plugin]\nargs=--x\n")
	if _, err := loadPluginMeta(dir, "demo"); err == nil {
		t.Fatal("缺 cmd 应报错")
	}
	m := New(Options{Roots: []string{filepath.Dir(dir)}})
	m.discover()
	if len(m.plugins) != 0 {
		t.Fatalf("缺 cmd 的插件不应加载：%#v", m.plugins)
	}
}

// args 支持空白分隔，也兼容 JSON 字符串数组；cmd 两端引号剥离。
func TestPluginMetaArgsForms(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "plain"), "\ufeff[plugin]\ncmd=\"my plugin.exe\"\nargs=--foo --bar\n")
	writePluginINI(t, filepath.Join(root, "jsonargs"), "[plugin]\ncmd=other.exe\nargs=[\"--a\",\"b c\"]\n")

	plain, err := loadPluginMeta(filepath.Join(root, "plain"), "plain")
	if err != nil {
		t.Fatal(err)
	}
	if plain.Cmd != "my plugin.exe" {
		t.Fatalf("cmd 引号未剥离: %q", plain.Cmd)
	}
	if len(plain.Args) != 2 || plain.Args[0] != "--foo" || plain.Args[1] != "--bar" {
		t.Fatalf("空白分隔 args 不符: %#v", plain.Args)
	}
	js, err := loadPluginMeta(filepath.Join(root, "jsonargs"), "jsonargs")
	if err != nil {
		t.Fatal(err)
	}
	if len(js.Args) != 2 || js.Args[0] != "--a" || js.Args[1] != "b c" {
		t.Fatalf("JSON args 不符: %#v", js.Args)
	}
	if js.ID != "jsonargs" {
		t.Fatalf("id 必须等于目录名: %q", js.ID)
	}
}

// 上报 manifest 只校验 id，合并后重发 registered（views/version 生效）。
func TestRegisterManifestMergesReported(t *testing.T) {
	m := New(Options{})
	p := &Plugin{ID: "demo", Meta: &PluginMeta{ID: "demo"}, Manifest: &Manifest{ID: "demo"}, status: StatusStarting}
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
	// id 缺失同样拒绝（上报 id 必须等于插件 id，空值不得默认放行）。
	if err := m.registerManifest("demo", json.RawMessage(`{"name":"演示"}`)); err == nil {
		t.Fatalf("manifest.id 缺失应报错")
	}
}

// writePluginINI 写一个插件描述（目录名 = id）。
func writePluginINI(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.ini"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
