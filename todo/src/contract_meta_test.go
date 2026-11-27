package main

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-plugin-framework/contract"
)

// TestTodoContractsMeta：4 个工具契约齐全且经 SDK 进入 `_meta`（hot / sync / 不碰项目文件）。
func TestTodoContractsMeta(t *testing.T) {
	tools, err := loadContracts()
	if err != nil {
		t.Fatalf("loadContracts: %v", err)
	}
	want := map[string]bool{
		"todo_list": true, "todo_add": true, "todo_update": true, "todo_delete": true,
	}
	if len(tools) != len(want) {
		t.Fatalf("契约数=%d，期望 %d", len(tools), len(want))
	}
	for _, tool := range tools {
		if !want[tool.Name] {
			t.Errorf("未声明工具: %s", tool.Name)
		}
		if tool.Schema == nil {
			t.Errorf("%s: 缺参数 schema", tool.Name)
		}
		m := contract.MetaFor(tool)
		if m["source"] != "md" {
			t.Errorf("%s: source=%v，期望 md", tool.Name, m["source"])
		}
		if m["hot"] != true {
			t.Errorf("%s: hot=%v，期望 true", tool.Name, m["hot"])
		}
		if m["async"] != "sync" {
			t.Errorf("%s: async=%v，期望 sync", tool.Name, m["async"])
		}
		if !tool.AsyncSet || !tool.TimeoutSet {
			t.Errorf("%s: async/timeout 未显式声明", tool.Name)
		}
		if v, ok := m["touch_files"].(bool); !ok || v {
			t.Errorf("%s: touch_files=%v（存在=%v），期望 false", tool.Name, m["touch_files"], ok)
		}
	}
}

// TestUIAssetPath：只放行 webui/ 下的相对路径。
func TestUIAssetPath(t *testing.T) {
	ok := []string{"webui/todo.html", "todo.html", "webui/sub/a.css"}
	for _, p := range ok {
		if _, valid := normalizeUIAssetPath(p); !valid {
			t.Errorf("%q 应放行", p)
		}
	}
	bad := []string{"", "../x", "webui/../x", "webui/..", `/etc/passwd`, `C:\x`, "a/../../b"}
	for _, p := range bad {
		if _, valid := normalizeUIAssetPath(p); valid {
			t.Errorf("%q 应拒绝", p)
		}
	}
}
