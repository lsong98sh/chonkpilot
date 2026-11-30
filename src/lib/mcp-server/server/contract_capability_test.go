// 工具能力声明（G7）契约解析/透出：read_only + risk。
//
// 口径：只有显式声明的键才写入 _meta；未声明 = 宿主/内核历史默认（零行为变更）。
package server

import (
	"strings"
	"testing"
)

func capabilityToolDoc(t *testing.T, metaYAML string) *ToolDoc {
	t.Helper()
	raw := "# 基本信息\n```yaml\nname: cap_tool\ntitle: 能力测试\n" + metaYAML +
		"```\n\n# 摘要\n\n能力声明测试工具。\n\n# 参数\n```json\n{\"type\":\"object\",\"properties\":{}}\n```\n"
	doc, err := parseToolDoc(&ContractFile{Name: "cap_tool", Data: []byte(raw), Dir: "."})
	if err != nil {
		t.Fatalf("parseToolDoc: %v", err)
	}
	return doc
}

func TestToolCapabilityMetaExposure(t *testing.T) {
	doc := capabilityToolDoc(t, "read_only: true\nrisk: high\n")
	if !doc.ReadOnly || !doc.ReadOnlySet {
		t.Fatalf("read_only 未解析: %+v", doc)
	}
	if doc.Risk != "high" {
		t.Fatalf("risk=%q want high", doc.Risk)
	}

	tool, err := buildTool(doc, nil)
	if err != nil {
		t.Fatalf("buildTool: %v", err)
	}
	if got := tool.Meta["readOnly"]; got != true {
		t.Fatalf("_meta.readOnly=%v want true（keys=%v）", got, tool.Meta)
	}
	if got := tool.Meta["risk"]; got != "high" {
		t.Fatalf("_meta.risk=%v want high（keys=%v）", got, tool.Meta)
	}
	for _, k := range []string{"sideEffect", "waitInterruptible", "bodyInterruptible", "detachable"} {
		if _, ok := tool.Meta[k]; ok {
			t.Fatalf("已移除的声明键不应透出: %s=%v", k, tool.Meta[k])
		}
	}
}

func TestToolCapabilityMetaAbsentByDefault(t *testing.T) {
	doc := capabilityToolDoc(t, "")
	tool, err := buildTool(doc, nil)
	if err != nil {
		t.Fatalf("buildTool: %v", err)
	}
	for _, k := range []string{"readOnly", "risk"} {
		if _, ok := tool.Meta[k]; ok {
			t.Fatalf("未声明时不应透出 _meta.%s", k)
		}
	}
}

func TestToolCapabilityBadRisk(t *testing.T) {
	raw := "# 基本信息\n```yaml\nname: bad\ntitle: bad\nrisk: catastrophic\n```\n\n# 摘要\n\nx\n\n# 参数\n```json\n{\"type\":\"object\"}\n```\n"
	_, err := parseToolDoc(&ContractFile{Name: "bad", Data: []byte(raw), Dir: "."})
	if err == nil || !strings.Contains(err.Error(), "bad risk") {
		t.Fatalf("非法 risk 应报错，got %v", err)
	}
}
