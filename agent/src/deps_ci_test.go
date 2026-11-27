package agent

// P4.3 依赖守卫（CI 级）：agent 内核与 internal/run 必须保持**零外部依赖**。
//
// 断言方式：
//  1. `go list -deps ./...`：整个 agent 模块只允许标准库 + 本模块自身包；
//     任何带域名的第三方/兄弟模块（chat / session / router / gateway / data / llm /
//     plugin-framework …）一律失败。
//  2. `go list -deps .` 与 `go list -deps ./internal/run`：内核与执行器不得反向依赖
//     公开包装 `runpub`（否则 runpub → internal/run → agent → runpub 的环形边界会被
//     误引入）；public 包装只允许被宿主/测试引用。
//
// `go` 不在 PATH（裁剪的测试环境）→ Skip 并打印原因，不伪造通过。

import (
	"os/exec"
	"strings"
	"testing"
)

const selfModule = "github.com/lsong98sh/chonkpilot-agent/agent"

func depsList(t *testing.T, pkg string) []string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("go 不在 PATH，跳过依赖断言（不伪造通过）：%v", err)
	}
	out, err := exec.Command("go", "list", "-deps", pkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", pkg, err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

// isThirdParty 判定 import path 是否属于 module（含域名）。
// 标准库路径（fmt、crypto/sha256…）没有域名首段。
func isThirdParty(dep string) bool {
	first := dep
	if i := strings.Index(dep, "/"); i >= 0 {
		first = dep[:i]
	}
	return strings.Contains(first, ".")
}

func TestDepsCIZeroExternal(t *testing.T) {
	for _, dep := range depsList(t, "./...") {
		if dep == "" || !isThirdParty(dep) {
			continue
		}
		if dep == selfModule || strings.HasPrefix(dep, selfModule+"/") {
			continue
		}
		t.Fatalf("agent 模块不得依赖外部模块 %s（P4.3 导出/依赖白名单）", dep)
	}
}

func TestDepsCICoreDoesNotImportRunpub(t *testing.T) {
	for _, pkg := range []string{".", "./internal/run"} {
		for _, dep := range depsList(t, pkg) {
			if dep == selfModule+"/runpub" {
				t.Fatalf("%s 不得依赖 runpub（公开包装只能由宿主/测试引用）", pkg)
			}
		}
	}
}
