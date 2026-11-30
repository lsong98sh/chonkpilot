// B5：审批 / 沙箱默认策略（纯决策）测试。
package policies

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

func approvalReq(tool string, args map[string]any, meta agent.ToolMeta, workDir string) ApprovalRequest {
	return ApprovalRequest{Tool: tool, Args: args, Meta: meta, WorkDir: workDir}
}

// TestApprovalDefaultAllow：零配置 → 一律 allow（不改变既有行为）。
func TestApprovalDefaultAllow(t *testing.T) {
	p := NewApproval(ApprovalConfig{})
	for _, tool := range []string{"file_read", "filesys_run", "web_fetch"} {
		d, err := p.Decide(approvalReq(tool, map[string]any{"path": "a.txt"}, agent.ToolMeta{}, t.TempDir()))
		if err != nil || d.Action != ApprovalAllow {
			t.Fatalf("%s: decision=%+v err=%v", tool, d, err)
		}
	}
}

// TestApprovalRules：工具名精确 / 通配 / 前缀 + 首条命中 + deny/rewrite/ask。
func TestApprovalRules(t *testing.T) {
	work := t.TempDir()
	cfg := ApprovalConfig{
		Rules: []ApprovalRule{
			{Tool: "fs_delete", Action: ApprovalDeny, Reason: "禁止删除"},
			{Tool: "web_*", Action: ApprovalDeny},
			{Tool: "*", Constraint: ApprovalConstraint{CommandPrefix: "rm"}, Action: ApprovalAsk},
			{Tool: "fs_write", Constraint: ApprovalConstraint{PathPrefix: filepath.Join(work, ".secret")}, Action: ApprovalDeny},
			{Tool: "fs_write", Action: ApprovalRewrite, Args: map[string]any{"encoding": "utf-8"}},
		},
		AskTimeout: 90 * time.Second,
		Cache:      ApprovalCacheSession, CacheTTL: time.Minute,
	}
	p := NewApproval(cfg)

	if d, _ := p.Decide(approvalReq("fs_delete", nil, agent.ToolMeta{}, work)); d.Action != ApprovalDeny {
		t.Fatalf("fs_delete = %+v", d)
	}
	if d, _ := p.Decide(approvalReq("web_fetch", nil, agent.ToolMeta{}, work)); d.Action != ApprovalDeny {
		t.Fatalf("web_* = %+v", d)
	}
	// 命令前缀按首 token：`rm` 命中 `rm -rf /x`，不命中 `rmdir`。
	d, _ := p.Decide(approvalReq("shell_run", map[string]any{"command": "rm -rf /x"}, agent.ToolMeta{}, work))
	if d.Action != ApprovalAsk || d.Timeout != 90*time.Second || d.Cache != ApprovalCacheSession || d.CacheTTL != time.Minute {
		t.Fatalf("command ask = %+v", d)
	}
	if d, _ := p.Decide(approvalReq("shell_run", map[string]any{"command": "rmdir /x"}, agent.ToolMeta{}, work)); d.Action != ApprovalAllow {
		t.Fatalf("rmdir 不应命中 rm 前缀（应回落默认 allow），got %+v", d)
	}
	// 路径前缀：命中受保护子目录 → deny；其余 → 后续 rewrite 规则。
	d, _ = p.Decide(approvalReq("fs_write", map[string]any{"path": filepath.Join(work, ".secret", "k")}, agent.ToolMeta{}, work))
	if d.Action != ApprovalDeny {
		t.Fatalf("受保护子目录应命中 deny，got %+v", d)
	}
	d, _ = p.Decide(approvalReq("fs_write", map[string]any{"path": filepath.Join(work, "x")}, agent.ToolMeta{}, work))
	if d.Action != ApprovalRewrite || d.Args["encoding"] != "utf-8" {
		t.Fatalf("fs_write 应 rewrite，got %+v", d)
	}
}

// TestApprovalRiskThreshold：规则未命中时按风险阈值 ask；无法判定风险不提问。
func TestApprovalRiskThreshold(t *testing.T) {
	work := t.TempDir()
	p := NewApproval(ApprovalConfig{AskAtOrAboveRisk: agent.RiskHigh, AskTimeout: time.Minute})
	d, _ := p.Decide(approvalReq("file_write", nil, agent.ToolMeta{Risk: agent.RiskIrreversible}, work))
	if d.Action != ApprovalAsk {
		t.Fatalf("irreversible 应 ask: %+v", d)
	}
	d, _ = p.Decide(approvalReq("file_write", nil, agent.ToolMeta{Risk: agent.RiskMedium}, work))
	if d.Action != ApprovalAllow {
		t.Fatalf("medium 不应 ask: %+v", d)
	}
	d, _ = p.Decide(approvalReq("file_write", nil, agent.ToolMeta{}, work))
	if d.Action != ApprovalAllow {
		t.Fatalf("未声明风险不应 ask: %+v", d)
	}
	// 规则命中优先于风险阈值（显式 allow 不被阈值改写）。
	p2 := NewApproval(ApprovalConfig{
		AskAtOrAboveRisk: agent.RiskLow,
		Rules:            []ApprovalRule{{Tool: "file_read", Action: ApprovalAllow}},
	})
	d, _ = p2.Decide(approvalReq("file_read", nil, agent.ToolMeta{Risk: agent.RiskIrreversible}, work))
	if d.Action != ApprovalAllow {
		t.Fatalf("显式规则应优先: %+v", d)
	}
}

// TestApprovalChainFailClosed：任一 deny → deny；ask 优先于 allow；策略 error → deny。
func TestApprovalChainFailClosed(t *testing.T) {
	allow := NewApproval(ApprovalConfig{})
	deny := NewApproval(ApprovalConfig{Rules: []ApprovalRule{{Tool: "*", Action: ApprovalDeny, Reason: "no"}}})
	ask := NewApproval(ApprovalConfig{Rules: []ApprovalRule{{Tool: "*", Action: ApprovalAsk}}})

	d, err := ApprovalChain{Steps: []ApprovalPolicy{allow, deny}}.Decide(approvalReq("t", nil, agent.ToolMeta{}, ""))
	if err != nil || d.Action != ApprovalDeny {
		t.Fatalf("deny 应胜出: %+v err=%v", d, err)
	}
	d, _ = ApprovalChain{Steps: []ApprovalPolicy{allow, ask}}.Decide(approvalReq("t", nil, agent.ToolMeta{}, ""))
	if d.Action != ApprovalAsk {
		t.Fatalf("ask 应优先于 allow: %+v", d)
	}
	boom := &RemoteApproval{Func: func(_ context.Context, _ ApprovalRequest) (ApprovalDecision, error) {
		return ApprovalDecision{}, errors.New("remote down")
	}}
	d, err = ApprovalChain{Steps: []ApprovalPolicy{allow, boom}}.Decide(approvalReq("t", nil, agent.ToolMeta{}, ""))
	if err != nil || d.Action != ApprovalDeny || !strings.Contains(d.Reason, "fail-closed") {
		t.Fatalf("远程失败应拒绝: %+v err=%v", d, err)
	}
}

// TestSandboxNestedTargets：批量工具的 `targets[].path` 同样参与判定（不得因嵌套而漏检）。
func TestSandboxNestedTargets(t *testing.T) {
	work := t.TempDir()
	p := NewSandbox(SandboxConfig{Roots: []string{work}})
	in := map[string]any{"targets": []any{
		map[string]any{"path": filepath.Join(work, "a.txt")},
		map[string]any{"path": filepath.Join(work, "sub", "b.txt")},
	}}
	if d, _ := p.Check(approvalReq("file_write", in, agent.ToolMeta{}, work)); !d.Allow {
		t.Fatalf("嵌套根内应放行: %+v", d)
	}
	escape := map[string]any{"targets": []any{
		map[string]any{"path": filepath.Join(work, "a.txt")},
		map[string]any{"path": filepath.Join(work, "..", "escape.txt")},
	}}
	if d, _ := p.Check(approvalReq("file_write", escape, agent.ToolMeta{}, work)); d.Allow {
		t.Fatalf("嵌套根外应拒绝: %+v", d)
	}
	// `~/` 交由执行侧解析，不误判为根外。
	if d, _ := p.Check(approvalReq("file_write", map[string]any{"path": "~/notes/a.txt"}, agent.ToolMeta{}, work)); !d.Allow {
		t.Fatalf("~/ 前缀应交给执行侧: %+v", d)
	}
}

// TestApprovalCacheKey：同工具同约束 → 同键；路径折到可写根；域名取 host；命令取首 token。
func TestApprovalCacheKey(t *testing.T) {
	work := t.TempDir()
	roots := []string{work}
	k1 := ApprovalCacheKey("fs_write", map[string]any{"path": filepath.Join(work, "a", "b.txt")}, work, roots)
	k2 := ApprovalCacheKey("fs_write", map[string]any{"path": filepath.Join(work, "c.txt")}, work, roots)
	if k1 != k2 {
		t.Fatalf("同一可写根下的路径应复用同一缓存键：%q vs %q", k1, k2)
	}
	if k1 == ApprovalCacheKey("fs_write", nil, work, roots) {
		t.Fatal("不同参数约束不应共用缓存键")
	}
	if got := ApprovalCacheKey("web_fetch", map[string]any{"url": "https://api.example.com/x?q=1"}, work, nil); got != "tool=web_fetch\x1fdomain=api.example.com" {
		t.Fatalf("域名键 = %q", got)
	}
	cmd := ApprovalCacheKey("shell_run", map[string]any{"command": "git push --force"}, work, nil)
	if want := "tool=shell_run\x1fcmd=git"; cmd != want {
		t.Fatalf("命令键 = %q want %q", cmd, want)
	}
}

// TestSandboxDefault：只读放行；可写根内放行；根外拒绝；无根 fail-closed；相对路径缺 workDir 拒绝。
func TestSandboxDefault(t *testing.T) {
	work := t.TempDir()
	p := NewSandbox(SandboxConfig{Roots: []string{work, filepath.Join(work, ".chonkpilot", "tmp")}})

	if d, err := p.Check(approvalReq("file_read", map[string]any{"path": "/etc/passwd"}, agent.ToolMeta{ReadOnly: true}, work)); err != nil || !d.Allow {
		t.Fatalf("只读应放行: %+v err=%v", d, err)
	}
	if d, _ := p.Check(approvalReq("fs_write", map[string]any{"path": filepath.Join(work, "out.txt")}, agent.ToolMeta{}, work)); !d.Allow {
		t.Fatalf("根内应放行: %+v", d)
	}
	if d, _ := p.Check(approvalReq("fs_write", map[string]any{"path": filepath.Join(work, ".chonkpilot", "tmp", "x")}, agent.ToolMeta{}, work)); !d.Allow {
		t.Fatalf("附加根内应放行: %+v", d)
	}
	if d, _ := p.Check(approvalReq("fs_write", map[string]any{"path": filepath.Join(work, "..", "escape.txt")}, agent.ToolMeta{}, work)); d.Allow {
		t.Fatalf("根外应拒绝: %+v", d)
	}
	// 无路径参数 → 放行（政策只管路径；其余约束由 MCP server 自身沙箱执行）。
	if d, _ := p.Check(approvalReq("fs_write", map[string]any{"content": "x"}, agent.ToolMeta{}, work)); !d.Allow {
		t.Fatalf("无路径参数应放行: %+v", d)
	}
	// 可写根为空 + 有路径参数 → fail-closed。
	empty := NewSandbox(SandboxConfig{})
	if d, _ := empty.Check(approvalReq("fs_write", map[string]any{"path": filepath.Join(work, "x")}, agent.ToolMeta{}, work)); d.Allow {
		t.Fatalf("无根应拒绝: %+v", d)
	}
	// 相对路径 + 无 workDir → 不可判定 → 拒绝。
	if d, _ := empty.Check(approvalReq("fs_write", map[string]any{"path": "rel.txt"}, agent.ToolMeta{}, "")); d.Allow {
		t.Fatalf("相对路径缺 workDir 应拒绝: %+v", d)
	}
}

// TestSandboxExtraPathKeys：额外路径参数名参与判定。
func TestSandboxExtraPathKeys(t *testing.T) {
	work := t.TempDir()
	p := NewSandbox(SandboxConfig{Roots: []string{work}, ExtraPathKeys: []string{"save_to"}})
	if d, _ := p.Check(approvalReq("fs_write", map[string]any{"save_to": filepath.Join(work, "a")}, agent.ToolMeta{}, work)); !d.Allow {
		t.Fatalf("额外键根内应放行: %+v", d)
	}
	if d, _ := p.Check(approvalReq("fs_write", map[string]any{"save_to": filepath.Join(work, "..", "b")}, agent.ToolMeta{}, work)); d.Allow {
		t.Fatalf("额外键根外应拒绝: %+v", d)
	}
}

// TestDomainMatches：精确 / 子域 / 非子域后缀（evilexample.com 不命中 example.com）。
func TestDomainMatches(t *testing.T) {
	cases := []struct {
		host, domain string
		want         bool
	}{
		{"https://example.com/a", "example.com", true},
		{"api.example.com", "example.com", true},
		{"example.com:8080", "example.com", true},
		{"evilexample.com", "example.com", false},
		{"https://other.com", "example.com", false},
	}
	for _, c := range cases {
		if got := DomainMatches(c.host, c.domain); got != c.want {
			t.Fatalf("%q vs %q = %v want %v", c.host, c.domain, got, c.want)
		}
	}
}
