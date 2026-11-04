package mcpgateway

// sandbox_meta_test.go —— `_meta.chonkpilot.sandbox` 组装（C3，2026-11-03）。

import (
	"context"
	"path/filepath"
	"testing"
)

// TestSandboxMeta：开关开启 → enabled=true + work_dir/.chonkpilot/tmp/security-* 去重合并；
// 开关关闭 → nil（不注入，插件保持旧行为）。
func TestSandboxMeta(t *testing.T) {
	entry := &ServerEntry{
		ID:          "plugin-file",
		Origin:      OriginBuiltin,
		SandboxDirs: []SandboxRule{{Dir: `D:\extra`}, {Dir: `C:\proj`}},
	}
	on := true
	p := &proxyProvider{entry: entry, sandboxOn: func(*ServerEntry) bool { return on }}
	ctx := withTurnContext(context.Background(), Context{WorkDir: `C:\proj`})

	m := p.sandboxMeta(ctx)
	if m == nil {
		t.Fatal("开关开启时应注入 sandbox")
	}
	if enabled, _ := m["enabled"].(bool); !enabled {
		t.Fatalf("enabled 应为 true: %+v", m)
	}
	dirs, _ := m["writable_dirs"].([]string)
	want := []string{`C:\proj`, filepath.Join(`C:\proj`, ".chonkpilot", "tmp"), `D:\extra`}
	if len(dirs) != len(want) {
		t.Fatalf("writable_dirs=%v，期望 %v", dirs, want)
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		seen[filepath.Clean(d)] = true
	}
	for _, w := range want {
		if !seen[filepath.Clean(w)] {
			t.Fatalf("writable_dirs 缺 %s: %v", w, dirs)
		}
	}

	on = false
	if m := p.sandboxMeta(ctx); m != nil {
		t.Fatalf("开关关闭时不应注入: %+v", m)
	}
	// 无 sandboxOn 回调（未接线）→ 不注入。
	p2 := &proxyProvider{entry: entry}
	if m := p2.sandboxMeta(ctx); m != nil {
		t.Fatalf("未注入回调时不应注入: %+v", m)
	}
}
