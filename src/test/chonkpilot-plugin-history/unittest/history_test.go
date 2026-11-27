// history 插件 L2 黑盒行为测试（外部包历史_test）：全部经「发送 mq 消息」驱动、「监听 mq 消息」
// 与 git 仓库可观察副作用断言（见 docs/spec/50-testing/50-测试体系.md §1）。
//
// 覆盖（2026-11-27 S5 迁 MCP 后语义）：
//   - 工具面 = 4 个静态 MCP 工具（ToolSpecs）；server 级 pre_hook_subject 由 manifest 声明；
//   - 前置钩子在脏时打点建链；
//   - 门控：history.enabled 非 "true" → 不打点、工具调用返回明确错误；
//   - 非 git 仓库 → 不打点、工具调用返回明确错误；
//   - session-complete（主轮次）轮末补点；
//   - **绝不在用户分支产生提交**（HEAD 不变）；
//   - git 不可用 → Start 返回 nil（功能禁用，非启动失败）。
package history_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-plugin-history"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	plugin "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/hook"
)

func pubJSON(bus mq.Bus, subject string, v any) {
	b, _ := json.Marshal(v)
	bus.Publish(subject, b)
}

// stubPrjConfig 桩应答 `data-prj-config-load`（按 key 返回值）与 `-save`（吞下应答）。
func stubPrjConfig(t *testing.T, bus mq.Bus, vals map[string]string) {
	t.Helper()
	if _, err := bus.On("data-prj-config-load", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if json.Unmarshal(v.Payload, &m) != nil || m["ok"] != nil {
			return nil
		}
		id := ""
		if d, ok := m["data"].(map[string]any); ok {
			id, _ = d["id"].(string)
		}
		reqID, _ := m["req_id"].(string)
		b, _ := json.Marshal(map[string]any{
			"req_id": reqID, "ok": true, "result": map[string]any{"data": vals[id]},
		})
		go bus.Publish("data-prj-config-load", b)
		return nil
	}); err != nil {
		t.Fatalf("桩应答订阅失败: %v", err)
	}
	if _, err := bus.On("data-prj-config-save", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if json.Unmarshal(v.Payload, &m) != nil || m["ok"] != nil {
			return nil
		}
		reqID, _ := m["req_id"].(string)
		b, _ := json.Marshal(map[string]any{"req_id": reqID, "ok": true, "result": map[string]any{}})
		go bus.Publish("data-prj-config-save", b)
		return nil
	}); err != nil {
		t.Fatalf("桩应答订阅失败: %v", err)
	}
}

func gitCmd(wd string, args ...string) (string, error) {
	all := append([]string{"-C", wd}, args...)
	out, err := exec.Command("git", all...).CombinedOutput()
	return string(out), err
}

func initRepo(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	if out, err := gitCmd(wd, "init", "-q"); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	_, _ = gitCmd(wd, "config", "user.email", "test@chonkpilot.local")
	_, _ = gitCmd(wd, "config", "user.name", "chonkpilot-test")
	return wd
}

// refExists 该 workdir 是否存在检查点 ref（slug = 根会话标识）。
func refExists(wd, slug string) bool {
	_, err := gitCmd(wd, "rev-parse", "--verify", "--quiet", "refs/chonkpilot/"+slug)
	return err == nil
}

func chainLen(wd, slug string) int {
	out, err := gitCmd(wd, "rev-list", "--count", "refs/chonkpilot/"+slug)
	if err != nil {
		return 0
	}
	var n int
	_, _ = fmt.Sscan(strings.TrimSpace(out), &n)
	return n
}

func headCommit(wd string) string {
	out, _ := gitCmd(wd, "rev-parse", "HEAD")
	return strings.TrimSpace(out)
}

// waitFor 轮询直到 cond 为 true 或超时。
func waitFor(cond func() bool, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}

// startHistory 建总线 + 插件 + 桩；返回（bus, 插件实例）。
func startHistory(t *testing.T, wd, enabled string) (mq.Bus, *history.History) {
	t.Helper()
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	stubPrjConfig(t, bus, map[string]string{"history.enabled": enabled})
	plug := history.New()
	if err := plug.Start(plugin.Deps{Bus: bus, Logf: t.Logf}); err != nil {
		t.Fatalf("history Start: %v", err)
	}
	pubJSON(bus, "instance-register", map[string]any{
		"instance_id": "ins-l2", "client_type": "unittest", "work_dir": wd,
	})
	return bus, plug
}

// preHook 发一次前置打点钩子（执行工具前）。
func preHook(bus mq.Bus, session, top, tool string) {
	ctx := map[string]any{"instance_id": "ins-l2", "session": session, "turn": "turn-l2"}
	if top != "" {
		ctx["top_session"] = top
	}
	pubJSON(bus, "history-pre-tool-hook", map[string]any{"tool": tool, "context": ctx})
}

// dirty 发一次文件变更广播（置脏）。
func dirty(bus mq.Bus, wd, name string) {
	pubJSON(bus, "filesys.changed", map[string]any{"work_dir": wd, "path": name, "operation": "write"})
}

// TestHistoryDisabledNoCheckpointNoTools：history.enabled 缺失/非 "true" → 不打点、工具调用报错。
func TestHistoryDisabledNoCheckpointNoTools(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	wd := initRepo(t)
	bus, plug := startHistory(t, wd, "") // 键缺失 → 关闭
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirty(bus, wd, "a.txt")
	preHook(bus, "s1", "", "file_write")
	// 有界观察窗口内：不得建链
	if waitFor(func() bool { return refExists(wd, "s1") }, 300*time.Millisecond) {
		t.Fatal("未启用不应打点")
	}
	// 工具面存在，但调用按门控返回明确错误
	if text, isErr := plug.CallTool("ins-l2", "s1", "", "", "history_status", nil); !isErr || !strings.Contains(text, "未启用") {
		t.Fatalf("未启用时工具调用应报错, got isErr=%v text=%q", isErr, text)
	}
}

// TestHistoryPreHookCheckpointsAndNoUserCommit：启用 + git 仓库 → 前置钩子打点建链；
// **不在用户分支产生提交**。
func TestHistoryPreHookCheckpointsAndNoUserCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	wd := initRepo(t)
	if err := os.WriteFile(filepath.Join(wd, "README.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = gitCmd(wd, "add", ".")
	_, _ = gitCmd(wd, "commit", "-q", "-m", "init")
	head0 := headCommit(wd)

	bus, _ := startHistory(t, wd, "true")
	// 脏 → 前置钩子打点
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirty(bus, wd, "a.txt")
	preHook(bus, "s1", "", "file_write")
	if !waitFor(func() bool { return chainLen(wd, "s1") == 1 }, 3*time.Second) {
		t.Fatalf("前置钩子应打点 1 次，got %d", chainLen(wd, "s1"))
	}
	// 检查点 message 含 tool/ts
	out, _ := gitCmd(wd, "log", "--format=%s", "-n", "1", "refs/chonkpilot/s1")
	if !strings.Contains(out, "chonk-ckpt:") || !strings.Contains(out, "tool=file_write") {
		t.Fatalf("检查点 message 不符: %s", out)
	}
	// 无变更（不脏）→ 前置钩子不打点
	preHook(bus, "s1", "", "file_write")
	time.Sleep(200 * time.Millisecond)
	if chainLen(wd, "s1") != 1 {
		t.Fatalf("不脏不应再打点，got %d", chainLen(wd, "s1"))
	}
	// 用户分支 HEAD 未被改动（打点不产生分支提交）
	if got := headCommit(wd); got != head0 {
		t.Fatalf("用户分支 HEAD 被改动: %s → %s", head0, got)
	}
}

// TestHistorySessionCompleteBackfill：主轮次 session-complete → 轮末补点（脏时）。
func TestHistorySessionCompleteBackfill(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	wd := initRepo(t)
	bus, _ := startHistory(t, wd, "true")
	// 前置钩子建首个点（登记会话归属）
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirty(bus, wd, "a.txt")
	preHook(bus, "s-main", "", "file_write")
	if !waitFor(func() bool { return chainLen(wd, "s-main") == 1 }, 3*time.Second) {
		t.Fatal("前置钩子应打点")
	}
	// 再次变更 + 主轮次终态 → 轮末补点
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirty(bus, wd, "a.txt")
	pubJSON(bus, "session-complete", map[string]any{"session": "s-main", "turn": "turn-l2", "status": "complete"})
	if !waitFor(func() bool { return chainLen(wd, "s-main") == 2 }, 3*time.Second) {
		t.Fatalf("轮末补点后链长应为 2，got %d", chainLen(wd, "s-main"))
	}
}

// TestHistorySkipsNonGitRepo：非 git 仓库 → 不打点、工具调用返回明确错误。
func TestHistorySkipsNonGitRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	wd := t.TempDir() // 非 git 仓库
	bus, plug := startHistory(t, wd, "true")
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirty(bus, wd, "a.txt")
	preHook(bus, "s1", "", "file_write")
	if refExists(wd, "s1") {
		t.Fatal("非 git 仓库不应打点")
	}
	if text, isErr := plug.CallTool("ins-l2", "s1", "", "", "history_status", nil); !isErr || !strings.Contains(text, "不是 git 仓库") {
		t.Fatalf("非 git 仓库工具调用应报错, got isErr=%v text=%q", isErr, text)
	}
}

// TestHistoryDisabledWithoutGit：git 不可用 → Start 返回 nil（功能禁用，非启动失败）。
func TestHistoryDisabledWithoutGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // 清空 PATH → LookPath("git") 必然失败
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	defer bus.Close()
	if err := history.New().Start(plugin.Deps{Bus: bus, Logf: t.Logf}); err != nil {
		t.Fatalf("git 缺失时应禁用而非失败: %v", err)
	}
}

// TestHistoryToolFaceSnapshot：`history_*` 工具面**逐字快照**（名称 / 描述 / schema）。
//
// 变更背景（2026-10-24）：history 从「宿主编译期内嵌 Hook」改为**独立 exe 插件**（外挂）；
// 2026-11-27（S5）：又改为 MCP server 注册（manifest `mcp.pre_hook_subject` 承载打点钩子）。
// 工具名 / 描述 / schema 必须与改造前**逐字一致**（工具面对 LLM 可见）；若确需变更，
// 须同步更新本快照并在变更说明中声明。
func TestHistoryToolFaceSnapshot(t *testing.T) {
	specs := history.ToolSpecs()
	if len(specs) != 4 {
		t.Fatalf("工具面应为 4 个，got %d", len(specs))
	}
	var lines []string
	for _, sp := range specs {
		schema, _ := json.Marshal(sp.Schema())
		lines = append(lines, fmt.Sprintf("%s|%s|%s", sp.Name, sp.Description, schema))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	got := fmt.Sprintf("%x", sum)
	const want = "d6ab2efdd30f8791ed3e543cea8d2239ecffebfec6720276192448c81215d927"
	if got != want {
		t.Fatalf("工具面已变化（必须逐字一致）：\n%s\n含 schema 的摘要 got=%s want=%s", strings.Join(lines, "\n"), got, want)
	}
}
