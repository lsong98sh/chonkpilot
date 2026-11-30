// 工具执行前置沙箱策略（B5）：可写根 + fail-closed。
//
// 定位：**纯决策**（无 IO）。宿主在派发前调用 Check：
//   - 只读工具 → 放行（无写入语义）；
//   - 非只读且带可识别路径参数 → 解析为绝对路径，必须位于某个可写根之下，否则拒绝；
//   - 非只读但无路径参数 → 放行（无可判定路径；实际文件系统约束仍由 MCP server 自身沙箱执行）。
//
// fail-closed 口径：
//   - 声明了路径参数但解析失败（相对路径且无 workDir）→ 拒绝；
//   - 非只读 + 有路径参数 + 可写根为空（宿主未能解析出任何根）→ 拒绝（不放行未知写入面）；
//   - 策略本身出错 → 由宿主按拒绝处理（与 ApprovalChain 一致）。
package policies

import (
	"sort"
	"strings"
)

// SandboxDecision 是一次沙箱判定的结论。
type SandboxDecision struct {
	Allow  bool
	Reason string
	Path   string // 命中的路径参数（排障用）
}

// SandboxPolicy 是工具执行前置沙箱策略端口。
type SandboxPolicy interface {
	Check(req ApprovalRequest) (SandboxDecision, error)
}

// SandboxConfig 是默认沙箱策略的配置。
type SandboxConfig struct {
	// Roots 是可写根（绝对路径或相对 workDir 的路径；宿主负责解析 security-* 等来源）。
	Roots []string
	// ExtraPaths 是**额外允许**的路径参数名（追加到内置路径键表）。
	ExtraPathKeys []string
}

// DefaultSandbox 是默认沙箱策略。
type DefaultSandbox struct{ cfg SandboxConfig }

func NewSandbox(cfg SandboxConfig) *DefaultSandbox { return &DefaultSandbox{cfg: cfg} }

func (p *DefaultSandbox) Check(req ApprovalRequest) (SandboxDecision, error) {
	if req.Meta.ReadOnly {
		return SandboxDecision{Allow: true}, nil
	}
	keys := p.pathKeys()
	for _, k := range sortedKeys(req.Args) {
		if _, ok := keys[k]; !ok {
			continue
		}
		for _, s := range valuesOfKey(req.Args, k) {
			if isDeferredPath(s) {
				// `~/`（家目录）/ `!/`（数据根）由执行侧解析：本策略无法还原真实路径，
				// 留给 MCP server 自身沙箱；不在此放行判定（仍不当作可写根内）。
				continue
			}
			abs, ok := resolvePath(s, req.WorkDir)
			if !ok {
				return SandboxDecision{Reason: "沙箱：路径参数 " + k + " 无法解析为绝对路径（缺 work_dir，fail-closed）"}, nil
			}
			if len(p.cfg.Roots) == 0 {
				return SandboxDecision{Reason: "沙箱：非只读工具 " + req.Tool + " 带路径参数 " + k + "，但未声明任何可写根（fail-closed）", Path: abs}, nil
			}
			if !underAnyRoot(abs, req.WorkDir, p.cfg.Roots) {
				return SandboxDecision{Reason: "沙箱：路径 " + abs + " 不在可写根内（工具 " + req.Tool + "）", Path: abs}, nil
			}
		}
	}
	return SandboxDecision{Allow: true}, nil
}

// isDeferredPath 报告路径是否由执行侧解析（`~/` / `!/` 前缀）。
func isDeferredPath(s string) bool {
	return strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "!\\") || strings.HasPrefix(s, "!/")
}

// valuesOfKey 返回参数树中指定键下的字符串值（含嵌套 `targets[].path`）。
func valuesOfKey(args map[string]any, key string) []string {
	out := make([]string, 0, 4)
	WalkArgs(args, func(k, v string) {
		if strings.EqualFold(strings.TrimSpace(k), key) && v != "" {
			out = append(out, v)
		}
	})
	return out
}

// sortedKeys 返回参数树中出现过的键名（小写去重、有序 —— 遍历确定性）。
func sortedKeys(args map[string]any) []string {
	set := map[string]struct{}{}
	WalkArgs(args, func(k, _ string) { set[strings.ToLower(strings.TrimSpace(k))] = struct{}{} })
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// pathKeys 返回本次生效的路径参数名集（内置 + 额外）。
func (p *DefaultSandbox) pathKeys() map[string]struct{} {
	out := make(map[string]struct{}, 16)
	for _, k := range []string{
		"path", "file", "file_path", "filename", "dir", "directory", "folder",
		"workdir", "work_dir", "cwd", "root", "target", "dest", "destination", "output", "out",
	} {
		out[k] = struct{}{}
	}
	for _, k := range p.cfg.ExtraPathKeys {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
			out[k] = struct{}{}
		}
	}
	return out
}

func containsKey(keys map[string]struct{}, k string) bool {
	_, ok := keys[strings.ToLower(strings.TrimSpace(k))]
	return ok
}

// underAnyRoot 判定 abs 是否位于任一可写根之下（根可为相对 workDir 的路径）。
func underAnyRoot(abs, workDir string, roots []string) bool {
	for _, r := range roots {
		if PathUnder(abs, r, workDir) {
			return true
		}
	}
	return false
}

// 编译期断言：默认实现满足端口。
var (
	_ ApprovalPolicy = (*DefaultApproval)(nil)
	_ ApprovalPolicy = (*RemoteApproval)(nil)
	_ ApprovalPolicy = ApprovalChain{}
	_ SandboxPolicy  = (*DefaultSandbox)(nil)
)
