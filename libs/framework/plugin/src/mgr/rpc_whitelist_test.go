package mgr

import (
	"context"
	"strings"
	"testing"
)

// TestCallRPCWhitelist：iframe 通用 RPC 面只允许 manifest `ui.rpc` 声明的方法
// （D13 收紧，2026-11-05）：未声明 / 空方法 / 未登记插件一律拒绝，且不得下发插件。
func TestCallRPCWhitelist(t *testing.T) {
	calls := 0
	m := New(Options{RequestPlugin: func(_ context.Context, id, method string, payload any) (any, error) {
		calls++
		return map[string]any{"ok": true}, nil
	}})
	p := runningPlugin("codegraph", "1.0.0")
	p.Manifest.UI.RPC = []string{"status", "vfts.session.query"}
	m.plugins["codegraph"] = p

	if _, err := m.call(context.Background(), "codegraph", "rpc", map[string]any{"method": "status"}); err != nil {
		t.Fatalf("已声明方法应放行: %v", err)
	}
	if calls != 1 {
		t.Fatalf("已声明方法应下发插件一次，calls=%d", calls)
	}

	if _, err := m.call(context.Background(), "codegraph", "rpc", map[string]any{"method": "plugin.tool.call"}); err == nil ||
		!strings.Contains(err.Error(), "ui.rpc") {
		t.Fatalf("未声明方法应拒绝并提示 ui.rpc: %v", err)
	}
	if calls != 1 {
		t.Fatalf("未声明方法不得下发插件，calls=%d", calls)
	}

	if _, err := m.call(context.Background(), "codegraph", "rpc", map[string]any{}); err == nil {
		t.Fatal("空方法应拒绝")
	}
	if _, err := m.call(context.Background(), "ghost", "rpc", map[string]any{"method": "status"}); err == nil {
		t.Fatal("未登记插件应拒绝")
	}
}