// toolhot_test.go —— usr `tool_hot`：注册 ≠ hot，hot 只是缺省下发面过滤。
package server

import "testing"

// TestToolIsHot：覆盖 > `_meta.hot`；未覆盖回落工具自身标记。
func TestToolIsHot(t *testing.T) {
	over := map[string]bool{"on": true, "off": false}
	cases := []struct {
		name string
		tool ToolDef
		want bool
	}{
		{"未覆盖 + 非 hot = 不下发", ToolDef{Name: "plain", Hot: false}, false},
		{"未覆盖 + hot = 下发", ToolDef{Name: "declared", Hot: true}, true},
		{"覆盖 true 把非 hot 拉进下发面", ToolDef{Name: "on", Hot: false}, true},
		{"覆盖 false 把 hot 移出下发面", ToolDef{Name: "off", Hot: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := toolIsHot(tc.tool, over); got != tc.want {
				t.Fatalf("toolIsHot(%s) = %v, want %v", tc.tool.Name, got, tc.want)
			}
		})
	}
	// nil 覆盖（键未配置）恒回落工具标记
	if !toolIsHot(ToolDef{Name: "x", Hot: true}, nil) || toolIsHot(ToolDef{Name: "y"}, nil) {
		t.Fatal("nil 覆盖应回落 _meta.hot")
	}
}

// TestApplyToolHot：解析 / 清空 / 非法 JSON 保留现值。
func TestApplyToolHot(t *testing.T) {
	s := &Server{}
	s.applyToolHot(`{"a":true,"b":false}`)
	got := s.toolHotOverrides()
	if len(got) != 2 || !got["a"] || got["b"] {
		t.Fatalf("快照 = %v", got)
	}
	// 非法 JSON：保留现值
	s.applyToolHot(`{"a":`)
	if got = s.toolHotOverrides(); len(got) != 2 || !got["a"] {
		t.Fatalf("非法 JSON 不应清空现值: %v", got)
	}
	// 空串 / "{}"：清空覆盖 → 全部回落 `_meta.hot`
	s.applyToolHot("")
	if s.toolHotOverrides() != nil {
		t.Fatal("空值应清空覆盖")
	}
	s.applyToolHot(`{"a":true}`)
	s.applyToolHot("{}")
	if s.toolHotOverrides() != nil {
		t.Fatal("空对象应清空覆盖")
	}
}