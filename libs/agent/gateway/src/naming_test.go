// 暴露名（P0a，2026-10-29）白盒：**内置 self 节点的工具暴露名 = 原名**（不再加 `self_` 前缀），
// 其它 server（dir / 第三方）的 namespace 语义保持不变；注册键（路由）与暴露名一致。
package mcpgateway

import (
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestApplyPrefixSelfNodeKeepsOriginalName：内置 self 节点 → 原样返回（不加 self_）。
func TestApplyPrefixSelfNodeKeepsOriginalName(t *testing.T) {
	self := &ServerEntry{ID: "self", Name: "内置能力源", Category: "core", Origin: OriginBuiltin}
	if got := applyPrefix("file_read", self); got != "file_read" {
		t.Fatalf("applyPrefix(self, file_read) = %q，want file_read（P0a：暴露名 = 原名）", got)
	}
	if got := applyPrefix("x", nil); got != "x" {
		t.Fatalf("applyPrefix(nil entry) = %q，want x", got)
	}
}

// TestApplyPrefixOthersUnchanged：第三方 / dir / namespace 语义不受 P0a 影响。
func TestApplyPrefixOthersUnchanged(t *testing.T) {
	cases := []struct {
		name string
		e    *ServerEntry
		want string
	}{
		{"第三方默认 <id>_", &ServerEntry{ID: "ext", Origin: OriginUser}, "ext_tool"},
		{"第三方 namespace \"-\"", &ServerEntry{ID: "ext", Origin: OriginUser, Namespace: "-"}, "tool"},
		{"dir 节点自定义 namespace", &ServerEntry{ID: "dir", Origin: OriginBuiltin, Namespace: "kb_"}, "kb_tool"},
		{"其它内置条目仍按 id 前缀", &ServerEntry{ID: "core", Origin: OriginBuiltin}, "core_tool"},
		{"self 节点显式 namespace 仍生效", &ServerEntry{ID: "self", Origin: OriginBuiltin, Namespace: "s_"}, "s_tool"},
	}
	for _, c := range cases {
		if got := applyPrefix("tool", c.e); got != c.want {
			t.Fatalf("%s：applyPrefix = %q，want %q", c.name, got, c.want)
		}
	}
}

// TestRegisterProviderSelfRouteNamesAreOriginal：注册 self 节点工具后，路由键 / 暴露名 = 原名，
// 且 route.Original 同步（内部路由不错位）。
func TestRegisterProviderSelfRouteNamesAreOriginal(t *testing.T) {
	g := mustNewGateway(t)
	addBuiltinProvider(t, g, newFakeProvider("self", OriginBuiltin), "ask_user", "tool_result")
	for _, n := range []string{"ask_user", "tool_result"} {
		rt, ok := g.reg.find(n)
		if !ok {
			t.Fatalf("暴露名 %q 未注册（P0a：应为原名）", n)
		}
		if rt.Name != n || rt.Original != n {
			t.Fatalf("route = {Name:%q Original:%q}，want 均为 %q", rt.Name, rt.Original, n)
		}
		if _, ok := g.reg.find("self_" + n); ok {
			t.Fatalf("不应再注册历史暴露名 self_%s", n)
		}
	}
}

// TestAsyncOverrideExactName：覆盖表按 tools/list 暴露名精确命中；历史 `self_<原名>` 不再兼容。
func TestAsyncOverrideExactName(t *testing.T) {
	g := mustNewGateway(t)
	g.SetAsyncOverrides(map[string]ToolAsyncOverride{
		"filesys_run":     {Mode: "sync", TouchFiles: false, TouchFilesSet: true},
		"self_script_run": {Mode: "async", TouchFiles: true, TouchFilesSet: true},
	})
	ov, ok := g.asyncOverride("filesys_run")
	if !ok || ov.Mode != "sync" {
		t.Fatalf("asyncOverride(filesys_run) = %+v, %v；want 精确命中", ov, ok)
	}
	if _, ok := g.asyncOverride("script_run"); ok {
		t.Fatal("历史键 self_script_run 不应命中 contract name script_run")
	}
	self := &ServerEntry{ID: "self", Origin: OriginBuiltin}
	if g.resolveTouchFiles("filesys_run", "filesys_run", self, nil) {
		t.Fatal("显式 touch_files=false 应生效")
	}
}

// ── 辅助 ─────────────────────────────────────────────

func mustNewGateway(t *testing.T) *Gateway {
	t.Helper()
	tr := newTestTransport()
	g, err := New(Params{Transport: tr, Hooks: tr.Hooks(), CallTimeout: 2 * time.Second, MaxTasks: 8, Logf: t.Logf})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := g.Start(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = g.Stop(t.Context()) })
	return g
}

// addBuiltinProvider 注册一个 providerState（entry 由调用方给出，origin/ID 决定暴露名规则）。
func addBuiltinProvider(t *testing.T, g *Gateway, p *fakeProvider, toolNames ...string) {
	t.Helper()
	p.tools = nil
	for _, n := range toolNames {
		p.tools = append(p.tools, &mcp.Tool{Name: n, Description: n, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}})
	}
	ps := &providerState{
		key:    provKey("proxied", scopeGlobal, p.id),
		entry:  &ServerEntry{ID: p.id, Name: p.id, Enabled: true, Origin: p.origin},
		prov:   p,
		status: "connected",
		cb:     newBreaker(1, 30*time.Second, false),
		scope:  scopeGlobal,
	}
	if err := g.reg.registerProvider(ps, p.tools, ""); err != nil {
		t.Fatalf("register provider: %v", err)
	}
}
