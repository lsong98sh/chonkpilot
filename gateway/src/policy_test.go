package mcpgateway

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestToolAsyncMetaDefault：无 _meta（旧工具/无契约）→ auto、无执行硬上限，且非 md。
func TestToolAsyncMetaDefault(t *testing.T) {
	d := toolAsyncMeta(&toolRoute{Tool: &mcp.Tool{}})
	if d.md {
		t.Fatal("无 source=md 不应标记为 md")
	}
	if d.mode != "auto" || d.timeoutSet {
		t.Fatalf("默认策略 = %+v，期望 auto/未设硬上限", d)
	}
}

// TestToolAsyncMetaMD：source=md 时全量读取契约字段并归一旧枚举。
func TestToolAsyncMetaMD(t *testing.T) {
	d := toolAsyncMeta(&toolRoute{Tool: &mcp.Tool{Meta: mcp.Meta{
		"source":          "md",
		"async":           "never",
		"timeout":         float64(120),
		"async-threshold": float64(15),
		"on_timeout":      "fail", // 已退役字段：读取忽略
		"policy_lock":     true,
	}}})
	if !d.md {
		t.Fatal("source=md 应标记为 md")
	}
	if d.mode != "sync" || d.timeout != 120 || !d.timeoutSet || d.thr != 15 || !d.thrSet || !d.policyLock {
		t.Fatalf("md 策略 = %+v，期望 sync/120/阈值 15/lock", d)
	}
}

// TestToolAsyncMetaMDDefaults：md 只声明 source/async 时，其余字段保持未设置（回落缺省）。
func TestToolAsyncMetaMDDefaults(t *testing.T) {
	d := toolAsyncMeta(&toolRoute{Tool: &mcp.Tool{Meta: mcp.Meta{"source": "md", "async": "async"}}})
	if d.mode != "async" || d.timeoutSet || d.thrSet {
		t.Fatalf("md 缺省 = %+v，期望 async/未设硬上限/未设阈值", d)
	}
}

func TestNormalizeToolMode(t *testing.T) {
	for in, want := range map[string]string{
		"never": "sync", "sync": "sync",
		"always": "async", "async": "async",
		"auto": "auto", "manual": "manual", "": "auto", "bogus": "auto",
	} {
		if got := normalizeToolMode(in); got != want {
			t.Fatalf("normalizeToolMode(%q) = %q，期望 %q", in, got, want)
		}
	}
}
