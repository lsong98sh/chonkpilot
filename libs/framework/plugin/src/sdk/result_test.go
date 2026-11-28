package pluginsdk

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPResultText：pluginsdk.Text 原样返回（不 JSON 编码）；其余值仍 JSON 编码。
func TestMCPResultText(t *testing.T) {
	res := mcpResult(Text("已向用户提问，等待回复"))
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("Text 结果形状异常: %+v", res)
	}
	txt, ok := res.Content[0].(*mcp.TextContent)
	if !ok || txt.Text != "已向用户提问，等待回复" {
		t.Fatalf("Text 应原样返回，got %#v", res.Content[0])
	}

	res = mcpResult(map[string]any{"ok": true})
	txt, ok = res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(txt.Text, `"ok": true`) {
		t.Fatalf("结构化结果仍应 JSON 编码，got %q", txt.Text)
	}
}