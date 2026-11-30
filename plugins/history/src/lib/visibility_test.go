// 工具面可见性（2026-11-29，MCPDeferred）：history_* 只在「实例启用（history.enabled=true）
// 且其 workdir 是 git 仓库」时暴露；默认关闭 / 非 git / 实例退出 → 不暴露（插件据此注销 MCP）。
package history

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	plugin "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/hook"
)

func TestToolsVisibilityByGateAndGit(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()
	h := New()
	if err := h.Start(plugin.Deps{Bus: bus, Logf: t.Logf}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer h.Stop()

	var (
		mu   sync.Mutex
		seen []bool
	)
	h.SetToolsVisibilityHook(func(v bool) {
		mu.Lock()
		seen = append(seen, v)
		mu.Unlock()
	})
	last := func() (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 {
			return false, false
		}
		return seen[len(seen)-1], true
	}

	gitWD := t.TempDir()
	if err := os.MkdirAll(filepath.Join(gitWD, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	plainWD := t.TempDir()

	register := func(id, wd string) {
		raw, _ := json.Marshal(map[string]any{"instance_id": id, "work_dir": wd})
		if err := bus.Publish(instanceRegisterSubject, raw); err != nil {
			t.Fatalf("publish instance-register: %v", err)
		}
		// 等实例视图/ workState 落定，并等异步 readGate 完成（回读无订阅方 → 默认关闭）。
		// 不等它结束就改 gate 会被其回写覆盖（flaky）。
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := h.im.Lookup(id); ok {
				h.gateMu.Lock()
				busy := h.gateBusy[id]
				_, read := h.gate[id]
				h.gateMu.Unlock()
				if !busy && read {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		h.ensureWork(wd)
	}

	register("i-git", gitWD)
	// 未回读（默认关闭）→ 不暴露。
	h.mu.Lock()
	if ws := h.works[filepath.Clean(gitWD)]; ws == nil || !ws.hasGit {
		h.mu.Unlock()
		t.Fatalf("workState 未建立或未识别 .git")
	}
	h.mu.Unlock()
	if h.ToolsVisible() {
		t.Fatal("默认关闭（未回读）不应暴露工具面")
	}

	// 显式启用 + git → 暴露；回调收到 true。
	h.gateMu.Lock()
	h.gate["i-git"] = true
	h.gateMu.Unlock()
	h.notifyToolsVisible()
	if !h.ToolsVisible() {
		t.Fatal("启用 + git 应暴露工具面")
	}
	if v, ok := last(); !ok || !v {
		t.Fatalf("可见性回调应收到 true, seen=%v", seen)
	}

	// 同一实例换成非 git workdir → 不暴露（H5：非 git 仓库即使 enabled=true 也摘除）。
	register("i-plain", plainWD)
	h.gateMu.Lock()
	h.gate["i-plain"] = true
	h.gateMu.Unlock()
	// i-git 仍在 → 任一满足即可暴露（全局工具面语义：本进程服务多窗口）。
	h.notifyToolsVisible()
	if !h.ToolsVisible() {
		t.Fatal("仍有启用 + git 的实例时应暴露")
	}

	// 关闭 i-git → 只剩非 git 的 i-plain → 收回。
	h.gateMu.Lock()
	h.gate["i-git"] = false
	h.gateMu.Unlock()
	h.notifyToolsVisible()
	if h.ToolsVisible() {
		t.Fatal("仅剩非 git 实例（enabled=true）不应暴露")
	}
	if v, ok := last(); !ok || v {
		t.Fatalf("可见性回调应收到 false, seen=%v", seen)
	}

	// 幂等：重复评估不重复回调（值未变）。
	n := len(seen)
	h.notifyToolsVisible()
	mu.Lock()
	if len(seen) != n {
		mu.Unlock()
		t.Fatalf("值未变不应重复回调: %v", seen)
	}
	mu.Unlock()

	// 实例退出 → 回收后仍不暴露。
	raw, _ := json.Marshal(map[string]any{"instance_id": "i-plain"})
	if err := bus.Publish("instance-exit", raw); err != nil {
		t.Fatalf("publish instance-exit: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if h.ToolsVisible() {
		t.Fatal("所有相关实例退出后不应暴露")
	}
}

// 编译期守卫：回调在总线分发 goroutine 中调用，不得阻塞订阅链（main 侧用独立 goroutine 起停）。
var _ = context.Background
