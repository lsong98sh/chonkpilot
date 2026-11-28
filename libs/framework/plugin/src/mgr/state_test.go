package mgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// fakeConfigStore 是 ConfigStore 端口的内存实现（mgr 测试用）。
type fakeConfigStore struct {
	mu      sync.Mutex
	tables  map[string]map[string]map[string]any
	upserts int
	deletes int
}

func newFakeConfigStore() *fakeConfigStore {
	return &fakeConfigStore{tables: map[string]map[string]map[string]any{}}
}

func (f *fakeConfigStore) table(name string) map[string]map[string]any {
	if f.tables[name] == nil {
		f.tables[name] = map[string]map[string]any{}
	}
	return f.tables[name]
}

func cloneRecord(row map[string]any) map[string]any {
	out := make(map[string]any, len(row))
	for k, v := range row {
		out[k] = v
	}
	return out
}

func (f *fakeConfigStore) Get(table, id string) (map[string]any, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.table(table)[id]
	if !ok {
		return nil, false, nil
	}
	return cloneRecord(row), true, nil
}

func (f *fakeConfigStore) List(table string) (map[string]map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]map[string]any{}
	for id, row := range f.table(table) {
		out[id] = cloneRecord(row)
	}
	return out, nil
}

func (f *fakeConfigStore) Upsert(table, id string, values map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.table(table)[id] = cloneRecord(values)
	f.upserts++
	return nil
}

func (f *fakeConfigStore) Delete(table, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.table(table), id)
	f.deletes++
	return nil
}

func (f *fakeConfigStore) resetCounters() {
	f.mu.Lock()
	f.upserts, f.deletes = 0, 0
	f.mu.Unlock()
}

func (f *fakeConfigStore) row(t *testing.T, id string) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.table(pluginStateTable)[id]
	if !ok {
		t.Fatalf("plugin_state 缺少 %s", id)
	}
	return cloneRecord(row)
}

func (f *fakeConfigStore) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.table(pluginStateTable)[id]
	return ok
}

// newStateManager 构造一个注入 fake 存储的 Manager（不启动进程）。
func newStateManager(t *testing.T, dataDir string, roots ...string) (*Manager, *fakeConfigStore) {
	t.Helper()
	f := newFakeConfigStore()
	m := New(Options{Roots: roots, DataDir: dataDir, Logf: func(string, ...any) {}})
	m.cfgStore = f
	m.setStateStore(configStateStore{store: f})
	return m, f
}

// 首次扫描：无记录 → 新增，enabled 默认 true，并写入 path/cmd/args。
func TestReconcileNewPluginDefaultsEnabled(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "demo"), "[plugin]\ncmd=demo.exe\nargs=--foo --bar\n")
	m, f := newStateManager(t, t.TempDir(), root)
	m.discover()

	row := f.row(t, "demo")
	if got := stateBool(row["enabled"], false); !got {
		t.Fatalf("首次插入 enabled 应为 true: %#v", row)
	}
	if row["cmd"] != "demo.exe" {
		t.Fatalf("cmd 未入库: %#v", row)
	}
	if row["args"] != `["--foo","--bar"]` {
		t.Fatalf("args 未入库: %v", row["args"])
	}
	if row["path"] != filepath.Join(root, "demo") {
		t.Fatalf("path 未入库: %v", row["path"])
	}
	if !m.plugins["demo"].enabled {
		t.Fatal("运行态 enabled 应为 true")
	}
}

// cmd/args 变化 → 更新 cmd/args/path，但保留 enabled 与 hello 缓存。
func TestReconcileUpdatesCmdKeepsEnabled(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "demo"), "[plugin]\ncmd=demo.exe\nargs=--new\n")
	m, f := newStateManager(t, t.TempDir(), root)
	if err := f.Upsert(pluginStateTable, "demo", map[string]any{
		"enabled": false, "path": "old", "cmd": "old.exe", "args": "[]",
		"name": "缓存名", "icon": "old.svg", "version": "1.0.0",
	}); err != nil {
		t.Fatal(err)
	}
	m.discover()

	row := f.row(t, "demo")
	if stateBool(row["enabled"], true) {
		t.Fatalf("更新 cmd 不得改写 enabled: %#v", row)
	}
	if row["cmd"] != "demo.exe" || row["args"] != `["--new"]` || row["path"] != filepath.Join(root, "demo") {
		t.Fatalf("cmd/args/path 未更新: %#v", row)
	}
	if row["name"] != "缓存名" || row["icon"] != "old.svg" || row["version"] != "1.0.0" {
		t.Fatalf("hello 缓存不得丢失: %#v", row)
	}
	p := m.plugins["demo"]
	if p.enabled {
		t.Fatal("运行态 enabled 应保持 false")
	}
	if v, ok := m.viewByID("demo"); !ok || v.Enabled {
		t.Fatalf("plugin-list enabled 应来自 plugin_state: %+v", v)
	}
	if p.Manifest.Name != "缓存名" || p.Manifest.Icon != "old.svg" {
		t.Fatalf("pre-hello 骨架应用缓存: %+v", p.Manifest)
	}
}

// cmd/args 一致 → 不写（不产生多余 upsert）。
func TestReconcileUnchangedDoesNotWrite(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "demo"), "[plugin]\ncmd=demo.exe\n")
	m, f := newStateManager(t, t.TempDir(), root)
	if err := f.Upsert(pluginStateTable, "demo", map[string]any{
		"enabled": true, "path": filepath.Join(root, "demo"), "cmd": "demo.exe", "args": "[]",
	}); err != nil {
		t.Fatal(err)
	}
	f.resetCounters()
	m.discover()
	f.mu.Lock()
	upserts := f.upserts
	f.mu.Unlock()
	if upserts != 0 {
		t.Fatalf("未变化不应写 plugin_state: upserts=%d", upserts)
	}
}

// DB 有、扫描不到 → 删除该记录。
func TestReconcileDeletesMissingRows(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "demo"), "[plugin]\ncmd=demo.exe\n")
	m, f := newStateManager(t, t.TempDir(), root)
	if err := f.Upsert(pluginStateTable, "gone", map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	m.discover()
	if f.has("gone") {
		t.Fatal("扫描不到的记录应删除")
	}
	if !f.has("demo") {
		t.Fatal("扫描到的记录应保留")
	}
}

// enabled 开关只写 DB；不再产生 DataDir/plugins/enabled.json。
func TestSetEnabledWritesStateNotFile(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "demo"), "[plugin]\ncmd=demo.exe\n")
	dataDir := t.TempDir()
	m, f := newStateManager(t, dataDir, root)
	m.discover()

	if err := m.setEnabled("demo", false); err != nil {
		t.Fatal(err)
	}
	if stateBool(f.row(t, "demo")["enabled"], true) {
		t.Fatal("setEnabled(false) 未写入 plugin_state")
	}
	if p := m.plugins["demo"]; p.enabled {
		t.Fatal("运行态 enabled 应为 false")
	}
	if v, ok := m.viewByID("demo"); !ok || v.Enabled {
		t.Fatalf("plugin-list enabled 应来自 state: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plugins", "enabled.json")); !os.IsNotExist(err) {
		t.Fatalf("不应再产生 enabled.json: %v", err)
	}
	waitStatus(t, m.plugins["demo"], StatusDisabled)
}

// 旧 enabled.json 不再迁移：Start 时直接删除；插件启停只看 plugin_state。
func TestStartDeletesLegacyEnabledFile(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(dataDir, "plugins", "enabled.json")
	if err := os.WriteFile(legacy, []byte(`{"demo":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	m := New(Options{DataDir: dataDir, Bus: bus, Logf: func(string, ...any) {}})
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()

	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("Start 应删除旧 enabled.json: %v", err)
	}
	rows, err := m.stateStore().List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("旧文件不应生成状态记录: %#v", rows)
	}
}

// pre-hello 用上次缓存的 name/icon；hello 后整体替换并回写缓存。
func TestCachedIdentityBeforeHelloThenReplaced(t *testing.T) {
	root := t.TempDir()
	writePluginINI(t, filepath.Join(root, "demo"), "[plugin]\ncmd=demo.exe\n")
	m, f := newStateManager(t, t.TempDir(), root)
	if err := f.Upsert(pluginStateTable, "demo", map[string]any{
		"enabled": true, "path": filepath.Join(root, "demo"), "cmd": "demo.exe", "args": "[]",
		"name": "缓存名", "icon": "old.svg",
	}); err != nil {
		t.Fatal(err)
	}
	m.discover()

	v, _ := m.viewByID("demo")
	if v.Name != "缓存名" || v.Icon != "old.svg" {
		t.Fatalf("pre-hello 应使用缓存: %+v", v)
	}
	if err := m.registerManifest("demo", json.RawMessage(`{"id":"demo","name":"新名","icon":"new.svg","version":"2.0.0"}`)); err != nil {
		t.Fatal(err)
	}
	v, _ = m.viewByID("demo")
	if v.Name != "新名" || v.Icon != "new.svg" || v.Version != "2.0.0" {
		t.Fatalf("hello 后应整体替换: %+v", v)
	}
	row := f.row(t, "demo")
	if row["name"] != "新名" || row["icon"] != "new.svg" || row["version"] != "2.0.0" {
		t.Fatalf("hello 缓存未回写: %#v", row)
	}
	if stateString(row["last_seen_at"]) == "" {
		t.Fatalf("last_seen_at 未写入: %#v", row)
	}
}

// waitStatus 等插件状态收敛（stopPlugin 异步收尾）。
func waitStatus(t *testing.T, p *Plugin, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		got := p.status
		p.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.mu.Lock()
	got := p.status
	p.mu.Unlock()
	t.Fatalf("status = %q, want %q", got, want)
}
