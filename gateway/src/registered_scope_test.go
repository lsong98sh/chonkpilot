// D-48（2026-10-31）：`tools/register` 的 instance 级 `scope` 在刷新路由时必须**按工具自身归属域**
// 注册 —— 此前 `refreshRegistered` 统一按 global 注册 → scoped 工具跨实例可见且路由错位。
package mcpgateway

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRegisteredToolScopeRoutesPerScope(t *testing.T) {
	g := mustNewGateway(t)
	register := func(name, scope string) {
		t.Helper()
		rt := &registeredTool{
			Tool:  &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
			Scope: scope,
			Owner: "test",
		}
		if err := g.regProv.RegisterTool(rt); err != nil {
			t.Fatalf("RegisterTool(%s, %s): %v", name, scope, err)
		}
	}
	register("g_tool", scopeGlobal)
	register("a_tool", "ins-a")
	register("b_tool", "ins-b")
	if err := g.refreshRegistered(); err != nil {
		t.Fatalf("refreshRegistered: %v", err)
	}

	namesFor := func(instance string) map[string]string {
		out := map[string]string{}
		for _, rt := range g.reg.routesFor(instance) {
			out[rt.Name] = rt.Scope
		}
		return out
	}
	a := namesFor("ins-a")
	if a["g_tool"] != scopeGlobal || a["a_tool"] != "ins-a" {
		t.Fatalf("ins-a 可见集不符：%v", a)
	}
	if _, ok := a["b_tool"]; ok {
		t.Fatalf("ins-a 不应看见 ins-b 的 scoped 工具：%v", a)
	}
	if b := namesFor("ins-b"); b["b_tool"] != "ins-b" || len(b) != 2 {
		t.Fatalf("ins-b 可见集不符：%v", b)
	}
	// 调用路由：本实例命中、跨实例未知、global 均可见。
	if _, ok := g.reg.findFor("a_tool", "ins-a"); !ok {
		t.Fatal("ins-a 应可路由 a_tool")
	}
	if _, ok := g.reg.findFor("b_tool", "ins-a"); ok {
		t.Fatal("ins-a 不应路由 ins-b 的 b_tool")
	}
	if _, ok := g.reg.findFor("g_tool", "ins-b"); !ok {
		t.Fatal("global 工具应对所有实例可路由")
	}
}
