// 工具执行前置审批策略（B5）：allow / deny / ask / rewrite + 风险阈值 + 审批缓存键。
//
// 定位：**纯决策**（无 IO / 无阻塞 / 无事件）。宿主在派发工具前调用 Decide：
//   - allow   → 继续（可先查宿主审批缓存）；
//   - deny    → 不执行，回失败结果（宿主映射 ToolDenied）；
//   - ask     → 走用户确认（宿主复用既有 ask + Pending 机制），答复后执行或拒绝；
//   - rewrite → 以改写后的参数执行（参数在派发前落地，不反向修改模型输出）。
//
// 规则匹配 = 工具名（精确 / `*` / 前缀 `fs_*`）+ 参数约束（路径前缀 / 域名 / 命令前缀，AND 语义，
// 同一约束维度内命中任一参数即可）。规则**按配置顺序**，首个命中者胜出；无命中 → 默认 allow。
package policies

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
)

// ApprovalAction 是审批动作。
type ApprovalAction string

const (
	ApprovalAllow   ApprovalAction = "allow"
	ApprovalDeny    ApprovalAction = "deny"
	ApprovalAsk     ApprovalAction = "ask"
	ApprovalRewrite ApprovalAction = "rewrite"
)

// ApprovalCacheScope 是「用户已同意」结果的缓存级别（session < prj < user，作用面逐级放大）。
type ApprovalCacheScope string

const (
	ApprovalCacheNone    ApprovalCacheScope = ""
	ApprovalCacheSession ApprovalCacheScope = "session"
	ApprovalCacheProject ApprovalCacheScope = "prj"
	ApprovalCacheUser    ApprovalCacheScope = "user"
)

// ApprovalConstraint 是参数约束（字段非空即参与匹配；空约束 = 仅按工具名匹配）。
type ApprovalConstraint struct {
	// PathPrefix 命中「路径类参数」且解析后就位于该前缀之下。
	PathPrefix string
	// Domain 命中「URL / 域名类参数」且主机名等于该域名或为其子域。
	Domain string
	// CommandPrefix 命中「命令类参数」且以该前缀开头（首 token 匹配）。
	CommandPrefix string
}

// Empty 报告约束是否为空（仅工具名匹配）。
func (c ApprovalConstraint) Empty() bool {
	return c.PathPrefix == "" && c.Domain == "" && c.CommandPrefix == ""
}

// ApprovalRule 是一条审批规则。
type ApprovalRule struct {
	Tool       string // 工具名；"*" = 全部；"prefix_*" = 前缀
	Constraint ApprovalConstraint
	Action     ApprovalAction
	Reason     string
	// Args 是 rewrite 的新参数（整体替换；缺省 = 保留原参数）。
	Args map[string]any
	// Timeout 是 ask 的等待上限（0 = 用 ApprovalConfig.AskTimeout）。
	Timeout time.Duration
	// Cache / CacheTTL 是 ask→allow 后的缓存级别与有效期（空 = 不缓存）。
	Cache    ApprovalCacheScope
	CacheTTL time.Duration
}

// ApprovalRequest 是一次工具执行前置审批的输入（不含任何 IO 句柄）。
type ApprovalRequest struct {
	Tool       string
	Meta       agent.ToolMeta
	Args       map[string]any
	WorkDir    string
	SessionID  string
	InstanceID string
}

// ApprovalDecision 是审批结论。
type ApprovalDecision struct {
	Action   ApprovalAction
	Reason   string
	Args     map[string]any // rewrite 时有效
	Timeout  time.Duration  // ask 等待上限
	Cache    ApprovalCacheScope
	CacheTTL time.Duration
}

// ApprovalPolicy 是工具执行前置审批策略端口。
type ApprovalPolicy interface {
	Decide(req ApprovalRequest) (ApprovalDecision, error)
}

// ApprovalConfig 是默认审批策略的配置。
type ApprovalConfig struct {
	// Rules 按序匹配，首个命中者胜出。
	Rules []ApprovalRule
	// AskAtOrAboveRisk 非空 → 规则未命中时，风险等级 >= 该值 → ask（否则 allow）。
	AskAtOrAboveRisk agent.Risk
	// AskTimeout 是 ask 的缺省等待上限（0 = 不超时）。
	AskTimeout time.Duration
	// Cache / CacheTTL 是 ask→allow 的缺省缓存策略（规则可覆盖）。
	Cache    ApprovalCacheScope
	CacheTTL time.Duration
}

// DefaultApproval 是默认审批策略。
type DefaultApproval struct{ cfg ApprovalConfig }

func NewApproval(cfg ApprovalConfig) *DefaultApproval { return &DefaultApproval{cfg: cfg} }

func (p *DefaultApproval) Decide(req ApprovalRequest) (ApprovalDecision, error) {
	if p == nil {
		return ApprovalDecision{Action: ApprovalAllow}, nil
	}
	for i := range p.cfg.Rules {
		r := &p.cfg.Rules[i]
		if !ToolMatches(r.Tool, req.Tool) {
			continue
		}
		if !MatchConstraint(r.Constraint, req.Args, req.WorkDir) {
			continue
		}
		d := ApprovalDecision{Action: r.Action, Reason: r.Reason, Args: r.Args, Timeout: r.Timeout}
		switch r.Action {
		case ApprovalAllow, ApprovalDeny, ApprovalAsk, ApprovalRewrite:
		default:
			return ApprovalDecision{}, errors.New("policies: approval rule action 非法: " + string(r.Action))
		}
		if d.Action == ApprovalAsk {
			if d.Timeout <= 0 {
				d.Timeout = p.cfg.AskTimeout
			}
			d.Cache, d.CacheTTL = p.cfg.Cache, p.cfg.CacheTTL
			if r.Cache != ApprovalCacheNone {
				d.Cache = r.Cache
			}
			if r.CacheTTL > 0 {
				d.CacheTTL = r.CacheTTL
			}
		}
		return d, nil
	}
	// 风险阈值：规则未命中时才按声明风险提问（保守：无法判定风险的工具不提问）。
	if threshold := p.cfg.AskAtOrAboveRisk; threshold != "" {
		if riskRank(req.Meta.Risk) >= riskRank(threshold) {
			return ApprovalDecision{
				Action:  ApprovalAsk,
				Reason:  "工具风险等级 " + string(req.Meta.Risk) + " 达到审批阈值 " + string(threshold),
				Timeout: p.cfg.AskTimeout,
				Cache:   p.cfg.Cache, CacheTTL: p.cfg.CacheTTL,
			}, nil
		}
	}
	return ApprovalDecision{Action: ApprovalAllow}, nil
}

// ApprovalChain 是多个审批策略的**合取**组合：任一 deny → deny；任一 ask → ask；
// 任一 rewrite → rewrite（按顺序首个）；全部 allow → allow。任一策略出错 → **拒绝**（fail-closed）。
//
// 语义：安全策略只能叠加收紧，不能互相放行（例如本地规则 + 远程审批）。
type ApprovalChain struct{ Steps []ApprovalPolicy }

func (c ApprovalChain) Decide(req ApprovalRequest) (ApprovalDecision, error) {
	var (
		asked    *ApprovalDecision
		rewrites []ApprovalDecision
	)
	for _, p := range c.Steps {
		if p == nil {
			continue
		}
		d, err := p.Decide(req)
		if err != nil {
			return ApprovalDecision{Action: ApprovalDeny, Reason: "审批策略失败（fail-closed）: " + err.Error()}, nil
		}
		switch d.Action {
		case ApprovalDeny:
			return d, nil
		case ApprovalAsk:
			if asked == nil {
				cp := d
				asked = &cp
			}
		case ApprovalRewrite:
			rewrites = append(rewrites, d)
		case ApprovalAllow, "":
			// 放行票：继续看其它策略。
		default:
			return ApprovalDecision{Action: ApprovalDeny,
				Reason: "审批策略返回未知动作（fail-closed）: " + string(d.Action)}, nil
		}
	}
	// rewrite 以首个为准（后续策略看到的是原始参数，无法叠加改写；文档化约束）。
	if len(rewrites) > 0 {
		out := rewrites[0]
		out.Timeout = 0
		out.Cache, out.CacheTTL = ApprovalCacheNone, 0
		return out, nil
	}
	if asked != nil {
		return *asked, nil
	}
	return ApprovalDecision{Action: ApprovalAllow}, nil
}

// ToolMatches 判定工具名是否命中规则选择器：`*` / 精确名 / `前缀*`。
func ToolMatches(pattern, tool string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(tool, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == tool
}

// MatchConstraint 判定参数是否满足约束（空约束 = 命中；非空字段按 AND）。
func MatchConstraint(c ApprovalConstraint, args map[string]any, workDir string) bool {
	if c.Empty() {
		return true
	}
	if c.PathPrefix != "" {
		ok := false
		for _, s := range PathValues(args) {
			if PathUnder(s, c.PathPrefix, workDir) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if c.Domain != "" {
		ok := false
		for _, s := range StringValues(args) {
			if DomainMatches(s, c.Domain) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if c.CommandPrefix != "" {
		ok := false
		for _, s := range CommandValues(args) {
			if CommandHasPrefix(s, c.CommandPrefix) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// argsWalkDepth / argsWalkMax 限制参数树遍历（防病态嵌套 / 超大数组）。
const (
	argsWalkDepth = 4
	argsWalkMax   = 1024
)

// WalkArgs 递归遍历参数树（map / slice；深度与条数有界），对每个**字符串值**回调 key/value。
// key = 最近的键名（数组元素沿用其所属键名，例如 `targets[].path` 的 key = "path"）。
func WalkArgs(args map[string]any, fn func(key, val string)) {
	walkArgs(args, "", 0, fn, new(int))
}

func walkArgs(v any, key string, depth int, fn func(key, val string), n *int) {
	if depth > argsWalkDepth || *n >= argsWalkMax {
		return
	}
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			walkArgs(child, k, depth+1, fn, n)
		}
	case []any:
		for _, child := range t {
			walkArgs(child, key, depth+1, fn, n)
		}
	case string:
		*n++
		fn(key, t)
	}
}

// PathValues 返回参数树中「路径类键」下的字符串值（含 `targets[].path` 这类嵌套形态）。
func PathValues(args map[string]any) []string {
	out := make([]string, 0, 4)
	WalkArgs(args, func(k, v string) {
		if v != "" && isPathArg(k) {
			out = append(out, v)
		}
	})
	return out
}

// CommandValues 返回「命令类键」下的字符串值。
func CommandValues(args map[string]any) []string {
	out := make([]string, 0, 1)
	WalkArgs(args, func(k, v string) {
		if v != "" && isCommandArg(k) {
			out = append(out, v)
		}
	})
	return out
}

// StringValues 返回全部字符串值（域名匹配 / URL 指纹用）。
func StringValues(args map[string]any) []string {
	out := make([]string, 0, 4)
	WalkArgs(args, func(_, v string) {
		if v != "" {
			out = append(out, v)
		}
	})
	return out
}

// PathUnder 判定 path 是否位于 prefix 之下（按绝对路径比较；相对 path 先按 workDir 解析）。
func PathUnder(path, prefix, workDir string) bool {
	if prefix == "" {
		return false
	}
	p, ok := resolvePath(path, workDir)
	if !ok {
		return false
	}
	root, ok := resolvePath(prefix, workDir)
	if !ok {
		return false
	}
	if equalPath(p, root) {
		return true
	}
	// 前缀必须是「目录边界」：/a/bc 不算在 /a/b 之下。
	withSep := root
	if !strings.HasSuffix(withSep, string(filepath.Separator)) {
		withSep += string(filepath.Separator)
	}
	return hasPathPrefix(p, withSep)
}

// resolvePath 归一回绝对路径（相对路径按 workDir 解析；workDir 缺失 → 不可判定）。
func resolvePath(p, workDir string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(workDir) == "" {
			return "", false
		}
		p = filepath.Join(workDir, p)
	}
	return filepath.Clean(p), true
}

// equalPath / hasPathPrefix 在 Windows 上不区分大小写（与文件系统一致），其余平台精确比较。
func isWindows() bool { return runtime.GOOS == "windows" }

func equalPath(a, b string) bool {
	if isWindows() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func hasPathPrefix(p, prefix string) bool {
	if isWindows() {
		return strings.HasPrefix(strings.ToLower(p), strings.ToLower(prefix))
	}
	return strings.HasPrefix(p, prefix)
}

// DomainMatches 判定 host 是否等于 domain 或其子域（大小写不敏感）。
func DomainMatches(host, domain string) bool {
	host = normalizeHost(host)
	domain = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(domain, ".")))
	if host == "" || domain == "" {
		return false
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// normalizeHost 从 URL / 裸域名取小写主机名（无 scheme 时把首段当 host，并剥端口）。
func normalizeHost(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if looksLikeURL(s) {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	// 剥端口（裸 host:port；IPv6 字面量不在域名匹配范围内）。
	if i := strings.LastIndexByte(s, ':'); i > 0 && !strings.Contains(s[i:], "]") {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSuffix(s, "."))
}

// CommandHasPrefix 判定命令串是否以 prefix 开头（按**首 token** 比较，避免 `rm` 命中 `rmdir`）。
func CommandHasPrefix(command, prefix string) bool {
	command = strings.TrimSpace(command)
	prefix = strings.TrimSpace(prefix)
	if command == "" || prefix == "" {
		return false
	}
	first := command
	for i, r := range command {
		if r == ' ' || r == '\t' || r == '\n' {
			first = command[:i]
			break
		}
	}
	if isWindows() {
		return strings.EqualFold(first, prefix)
	}
	return first == prefix
}

// ApprovalCacheKey 计算审批缓存键：工具 + 参数约束指纹（路径前缀 / 域名 / 命令前缀）。
//
// 语义：一次「允许」覆盖同类调用 —— 同一工具、同一可写根下的路径、同一站点、同一命令；
// 精确到单个文件/完整 URL 会让缓存形同虚设。writableRoots 用于把路径折到所属根
// （无根可归属时用清理后的路径本身）。
func ApprovalCacheKey(tool string, args map[string]any, workDir string, writableRoots []string) string {
	parts := []string{"tool=" + tool}
	seen := map[string]struct{}{}
	add := func(fp string) {
		if fp == "" {
			return
		}
		if _, dup := seen[fp]; dup {
			return
		}
		seen[fp] = struct{}{}
		parts = append(parts, fp)
	}
	for _, s := range PathValues(args) {
		p, ok := resolvePath(s, workDir)
		if !ok {
			continue
		}
		add("path=" + pathFingerprint(p, workDir, writableRoots))
	}
	for _, s := range CommandValues(args) {
		add("cmd=" + strings.ToLower(firstToken(s)))
	}
	for _, s := range StringValues(args) {
		if looksLikeURL(s) {
			add("domain=" + normalizeHost(s))
		}
	}
	sort.Strings(parts[1:])
	return strings.Join(parts, "\x1f")
}

// pathFingerprint 把路径折到所属可写根（最长前缀），无可写根时用清理后的绝对路径。
func pathFingerprint(p, workDir string, roots []string) string {
	best := ""
	for _, r := range roots {
		rp, ok := resolvePath(r, workDir)
		if !ok {
			continue
		}
		if equalPath(p, rp) || hasPathPrefix(p, strings.TrimSuffix(rp, string(filepath.Separator))+string(filepath.Separator)) {
			if len(rp) > len(best) {
				best = rp
			}
		}
	}
	if best != "" {
		return best
	}
	return p
}

// firstToken 取命令串首 token（空白分隔）。
func firstToken(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// looksLikeURL 判定字符串是否为带 scheme 的 URL。
func looksLikeURL(s string) bool {
	return strings.Contains(s, "://")
}

// riskRank 是风险等级序（未知 = 0，低于 low）。
func riskRank(r agent.Risk) int {
	switch r {
	case agent.RiskLow:
		return 1
	case agent.RiskMedium:
		return 2
	case agent.RiskHigh:
		return 3
	case agent.RiskIrreversible:
		return 4
	}
	return 0
}

// isPathArg 是「路径类参数名」的判定（保守白名单：只看明确的路径键，避免把普通字符串当路径）。
func isPathArg(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "path", "file", "file_path", "filename", "dir", "directory", "folder",
		"workdir", "work_dir", "cwd", "root", "target", "dest", "destination", "output", "out":
		return true
	}
	return false
}

// isCommandArg 是「命令类参数名」的判定。
func isCommandArg(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "command", "cmd", "script", "shell":
		return true
	}
	return false
}

// ── 远程审批（宿主实现的面）────────────────────────────────────────────

// RemoteApproval 把审批委托给外部实现（宿主：总线 subject / HTTP 审批服务）。
//
// 定位：`pre_hook_subject` 一类「远程前置审批」在此收编为 ApprovalPolicy —— 宿主提供一个
// Func 即可，链式组合（ApprovalChain）保证远程失败 = 拒绝。
type RemoteApproval struct {
	// Func 返回 Decision（Action 空视为 allow）。error → ApprovalChain 按 fail-closed 拒绝。
	Func func(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error)
}

func (r *RemoteApproval) Decide(req ApprovalRequest) (ApprovalDecision, error) {
	if r == nil || r.Func == nil {
		return ApprovalDecision{Action: ApprovalAllow}, nil
	}
	return r.Func(context.Background(), req)
}
