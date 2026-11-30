// 工具执行前置门禁（B5）：approval → sandbox。
//
// 位置：`ToolInvoker.Dispatch` → `dispatchToolCall` 内、**执行前**（whitelist 之后、
// running 落库/任务节点/worker 之前）。判定全部来自宿主策略（`libs/agent/policies` 默认实现）：
//   - allow   → 继续执行；
//   - deny    → 不执行，落 failed 结果并以 `ToolDenied` 收口（同白名单拒绝语义）；
//   - rewrite → 以改写后的参数执行（running 行/任务节点/worker 用新参数）；
//   - ask     → 复用既有 ask + Pending 机制：发确认卡 → 用户答复后执行或拒绝，超时按拒绝
//     （fail-closed）。用户同意后按策略写入审批缓存（session / prj / user 三级）。
//
// 默认零行为变更：未配置 `approval.*` → 一律 allow；`sandbox.enforce` 未开 → 沙箱门禁关闭。
// 配置读取归 `newTurnCtx` / `recoverTurnCtx`（每轮一次，禁止逐工具读配置）。
//
// `pre_hook_subject`（gateway 前置钩子）是同类能力的**远程实现**：它挂在 gateway 的
// server 级声明上（history 打点），语义与 ApprovalPolicy 一致（失败 = 拒绝执行）。
// 本门禁**不重复调用**它（避免同一钩子执行两次）；宿主级远程审批可在 `Options.Approval`
// 里以 `policies.RemoteApproval` 接入（与本地规则链式组合）。
package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	mcpgateway "github.com/lsong98sh/chonkpilot-agent/gateway"
	"github.com/lsong98sh/chonkpilot-agent/policies"
)

// ── 项目级配置键（prj 平铺表；读取 = 每轮一次）──────────────────────────

const (
	approvalRulesKey      = "approval.rules"    // JSON 规则数组
	approvalAskRiskKey    = "approval.ask_risk" // low|medium|high|irreversible
	approvalAskTimeoutKey = "approval.ask_timeout_sec"
	approvalCacheScopeKey = "approval.cache_scope" // session|prj|user（空 = 不缓存）
	approvalCacheTTLKey   = "approval.cache_ttl_sec"
	sandboxEnforceKey     = "sandbox.enforce"     // "true" 才启用前置沙箱门禁
	sandboxExtraRootsKey  = "sandbox.extra_roots" // JSON 数组或路径分隔串
)

const (
	defaultApprovalAskTimeout = 300 * time.Second
	defaultApprovalCacheTTL   = 3600 * time.Second
	approvalCacheMaxEntries   = 4096
)

// approvalRuleDTO 是 `approval.rules` 的 JSON 形态。
type approvalRuleDTO struct {
	Tool          string         `json:"tool"`
	Action        string         `json:"action"`
	Reason        string         `json:"reason"`
	PathPrefix    string         `json:"path_prefix"`
	Domain        string         `json:"domain"`
	CommandPrefix string         `json:"command_prefix"`
	Args          map[string]any `json:"args"`
	TimeoutSec    int            `json:"timeout_sec"`
	Cache         string         `json:"cache"`
	CacheTTLSec   int            `json:"cache_ttl_sec"`
}

// toolGate 是本轮的工具执行前置门禁（策略 + 缓存配置 + 延迟解析的可写根）。
type toolGate struct {
	approval       policies.ApprovalPolicy
	sandboxEnforce bool
	extraRoots     []string

	cacheScope policies.ApprovalCacheScope
	cacheTTL   time.Duration

	// configErr 非空 = 配置非法 → 所有调用拒绝（fail-closed，理由指向配置项）。
	configErr error

	rootsOnce sync.Once
	roots     []string
	rootsErr  error
}

// newToolGate 从本轮 prj 配置快照构建门禁；未知/非法配置项 → configErr（fail-closed）。
func (s *Server) newToolGate(prj map[string]string) *toolGate {
	g := &toolGate{
		cacheScope: policies.ApprovalCacheNone,
		cacheTTL:   defaultApprovalCacheTTL,
	}
	askTimeout := defaultApprovalAskTimeout
	if v := strings.TrimSpace(prj[approvalAskTimeoutKey]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			g.configErr = fmt.Errorf("%s 非法（秒数）: %q", approvalAskTimeoutKey, v)
			return g
		}
		askTimeout = time.Duration(n) * time.Second
	}
	cfg := policies.ApprovalConfig{AskTimeout: askTimeout}
	if v := strings.TrimSpace(prj[approvalAskRiskKey]); v != "" {
		risk, ok := parseRisk(v)
		if !ok {
			g.configErr = fmt.Errorf("%s 非法（low|medium|high|irreversible）: %q", approvalAskRiskKey, v)
			return g
		}
		cfg.AskAtOrAboveRisk = risk
	}
	if v := strings.TrimSpace(prj[approvalCacheScopeKey]); v != "" {
		scope, ok := parseCacheScope(v)
		if !ok {
			g.configErr = fmt.Errorf("%s 非法（session|prj|user）: %q", approvalCacheScopeKey, v)
			return g
		}
		g.cacheScope = scope
		cfg.Cache = scope
	}
	if v := strings.TrimSpace(prj[approvalCacheTTLKey]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			g.configErr = fmt.Errorf("%s 非法（秒数）: %q", approvalCacheTTLKey, v)
			return g
		}
		g.cacheTTL = time.Duration(n) * time.Second
		cfg.CacheTTL = g.cacheTTL
	}
	if raw := strings.TrimSpace(prj[approvalRulesKey]); raw != "" {
		rules, err := parseApprovalRules(raw)
		if err != nil {
			g.configErr = fmt.Errorf("%s 非法: %w", approvalRulesKey, err)
			return g
		}
		cfg.Rules = rules
	}
	// 宿主级远程审批（可选）：与本地规则链式组合（任一 deny / error → 拒绝）。
	steps := []policies.ApprovalPolicy{policies.NewApproval(cfg)}
	if s != nil && s.opts.Approval != nil {
		steps = append(steps, s.opts.Approval)
	}
	g.approval = policies.ApprovalChain{Steps: steps}

	g.sandboxEnforce = parseBool(prj[sandboxEnforceKey])
	if raw := strings.TrimSpace(prj[sandboxExtraRootsKey]); raw != "" {
		roots, err := parseRootList(raw)
		if err != nil {
			g.configErr = fmt.Errorf("%s 非法: %w", sandboxExtraRootsKey, err)
			return g
		}
		g.extraRoots = roots
	}
	return g
}

// parseApprovalRules 解析规则 JSON（字段严格映射；未知 action 视为配置错误）。
func parseApprovalRules(raw string) ([]policies.ApprovalRule, error) {
	var dtos []approvalRuleDTO
	if err := json.Unmarshal([]byte(raw), &dtos); err != nil {
		return nil, err
	}
	out := make([]policies.ApprovalRule, 0, len(dtos))
	for i, d := range dtos {
		action := policies.ApprovalAction(strings.TrimSpace(d.Action))
		switch action {
		case policies.ApprovalAllow, policies.ApprovalDeny, policies.ApprovalAsk, policies.ApprovalRewrite:
		default:
			return nil, fmt.Errorf("rules[%d].action 非法: %q", i, d.Action)
		}
		r := policies.ApprovalRule{
			Tool:       strings.TrimSpace(d.Tool),
			Constraint: policies.ApprovalConstraint{PathPrefix: d.PathPrefix, Domain: d.Domain, CommandPrefix: d.CommandPrefix},
			Action:     action,
			Reason:     d.Reason,
			Args:       d.Args,
			Timeout:    time.Duration(d.TimeoutSec) * time.Second,
		}
		if strings.TrimSpace(d.Cache) != "" {
			scope, ok := parseCacheScope(d.Cache)
			if !ok {
				return nil, fmt.Errorf("rules[%d].cache 非法: %q", i, d.Cache)
			}
			r.Cache = scope
		}
		if d.CacheTTLSec > 0 {
			r.CacheTTL = time.Duration(d.CacheTTLSec) * time.Second
		}
		out = append(out, r)
	}
	return out, nil
}

// parseRootList 解析可写根列表（JSON 数组或 os.PathListSeparator 分隔串）。
func parseRootList(raw string) ([]string, error) {
	if strings.HasPrefix(strings.TrimSpace(raw), "[") {
		var arr []string
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			return nil, err
		}
		return compactList(arr), nil
	}
	return compactList(strings.Split(raw, string(os.PathListSeparator))), nil
}

func compactList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// parseRisk 解析风险枚举（未知 → false）。
func parseRisk(v string) (agent.Risk, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case string(agent.RiskLow):
		return agent.RiskLow, true
	case string(agent.RiskMedium):
		return agent.RiskMedium, true
	case string(agent.RiskHigh):
		return agent.RiskHigh, true
	case string(agent.RiskIrreversible):
		return agent.RiskIrreversible, true
	}
	return "", false
}

// parseCacheScope 解析审批缓存级别。
func parseCacheScope(v string) (policies.ApprovalCacheScope, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "none", "off":
		return policies.ApprovalCacheNone, true
	case string(policies.ApprovalCacheSession):
		return policies.ApprovalCacheSession, true
	case string(policies.ApprovalCacheProject), "project":
		return policies.ApprovalCacheProject, true
	case string(policies.ApprovalCacheUser):
		return policies.ApprovalCacheUser, true
	}
	return policies.ApprovalCacheNone, false
}

// parseBool 解析布尔配置（"true"/"1"/"yes"/"on"）。
func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// ── 门禁判定 ─────────────────────────────────────────────────────────

type toolGateAction int

const (
	gateAllow toolGateAction = iota
	gateDeny
	gateAsk
)

type toolGateDecision struct {
	Action   toolGateAction
	Reason   string
	Args     map[string]any // rewrite
	Timeout  time.Duration
	Cache    policies.ApprovalCacheScope
	CacheTTL time.Duration
	CacheKey string
}

// toolGateCheck 评估一次工具调用（approval → sandbox；ask 前先做沙箱硬拒绝）。
func (tc *turnCtx) toolGateCheck(name string, args map[string]any) toolGateDecision {
	g := tc.gate
	if g == nil {
		return toolGateDecision{Action: gateAllow}
	}
	if g.configErr != nil {
		return toolGateDecision{Action: gateDeny, Reason: "审批/沙箱配置无效（fail-closed）: " + g.configErr.Error()}
	}
	req := policies.ApprovalRequest{
		Tool:       name,
		Meta:       toolMetaFromMap(tc.server.gc.ToolMeta(name)),
		Args:       args,
		WorkDir:    tc.req.WorkDir,
		SessionID:  tc.req.Session,
		InstanceID: tc.req.InstanceID,
	}
	d, err := g.approval.Decide(req)
	if err != nil {
		return toolGateDecision{Action: gateDeny, Reason: "审批策略失败（fail-closed）: " + err.Error()}
	}
	switch d.Action {
	case policies.ApprovalDeny:
		return toolGateDecision{Action: gateDeny, Reason: nonEmpty(d.Reason, "审批策略拒绝该工具调用")}
	case policies.ApprovalRewrite:
		out := args
		if d.Args != nil {
			out = d.Args
		}
		// 沙箱按**改写后的参数**复核（改写不得成为越过可写根的通道）。
		if deny := tc.sandboxDeny(name, out); deny != "" {
			return toolGateDecision{Action: gateDeny, Reason: deny}
		}
		return toolGateDecision{Action: gateAllow, Args: out}
	case policies.ApprovalAsk:
		// 沙箱硬拒绝先于提问（不让用户批准一件注定被拒的调用）。
		if deny := tc.sandboxDeny(name, args); deny != "" {
			return toolGateDecision{Action: gateDeny, Reason: deny}
		}
		roots, _ := tc.sandboxRoots()
		key := policies.ApprovalCacheKey(name, args, tc.req.WorkDir, roots)
		if d.Cache != policies.ApprovalCacheNone && tc.server.approvalCacheHit(tc.req.WorkDir, tc.req.Session, tc.userName(), d.Cache, key) {
			// 缓存命中同样过沙箱（硬约束不因审批被绕过）。
			if deny := tc.sandboxDeny(name, args); deny != "" {
				return toolGateDecision{Action: gateDeny, Reason: deny}
			}
			return toolGateDecision{Action: gateAllow}
		}
		return toolGateDecision{
			Action:   gateAsk,
			Reason:   nonEmpty(d.Reason, "该工具调用需要确认"),
			Timeout:  d.Timeout,
			Cache:    d.Cache,
			CacheTTL: d.CacheTTL,
			CacheKey: key,
		}
	default: // allow
		if deny := tc.sandboxDeny(name, args); deny != "" {
			return toolGateDecision{Action: gateDeny, Reason: deny}
		}
		return toolGateDecision{Action: gateAllow}
	}
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// sandboxDeny 返回沙箱拒绝理由（空 = 放行）。门禁未启用 → 恒放行。
func (tc *turnCtx) sandboxDeny(name string, args map[string]any) string {
	if tc.gate == nil || !tc.gate.sandboxEnforce {
		return ""
	}
	roots, err := tc.sandboxRoots()
	if err != nil {
		return "沙箱：可写根解析失败（fail-closed）: " + err.Error()
	}
	p := policies.NewSandbox(policies.SandboxConfig{Roots: roots})
	d, err := p.Check(policies.ApprovalRequest{
		Tool: name, Meta: toolMetaFromMap(tc.server.gc.ToolMeta(name)), Args: args,
		WorkDir: tc.req.WorkDir, SessionID: tc.req.Session, InstanceID: tc.req.InstanceID,
	})
	if err != nil {
		return "沙箱策略失败（fail-closed）: " + err.Error()
	}
	if !d.Allow {
		return d.Reason
	}
	return ""
}

// sandboxRoots 延迟解析本轮可写根（项目默认根 + security-* + 配置额外根；每轮一次）。
func (tc *turnCtx) sandboxRoots() ([]string, error) {
	g := tc.gate
	if g == nil {
		return nil, nil
	}
	g.rootsOnce.Do(func() {
		roots, err := tc.server.SandboxPolicyForWorkDir(tc.req.WorkDir)
		if err != nil {
			g.rootsErr = err
			return
		}
		g.roots = append(roots, g.extraRoots...)
	})
	if g.rootsErr != nil {
		return nil, g.rootsErr
	}
	return g.roots, nil
}

// ── 审批缓存（宿主 store；默认进程内，可通过 Options.ApprovalStore 注入持久实现）──

// ApprovalStore 是审批缓存的后端（键 = 作用级别 + 作用域 + 工具/参数约束指纹；值 = 过期时刻）。
// nil = 进程内默认实现（重启即失效，保守）。
type ApprovalStore interface {
	Get(key string) (time.Time, bool)
	Put(key string, expiry time.Time)
}

type memoryApprovalStore struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func newMemoryApprovalStore() *memoryApprovalStore {
	return &memoryApprovalStore{m: make(map[string]time.Time)}
}

func (s *memoryApprovalStore) Get(key string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[key]
	if !ok {
		return time.Time{}, false
	}
	if !exp.IsZero() && time.Now().After(exp) {
		delete(s.m, key)
		return time.Time{}, false
	}
	return exp, true
}

func (s *memoryApprovalStore) Put(key string, expiry time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) >= approvalCacheMaxEntries {
		// 有界：先清过期项；仍满则整体清空（缓存可重建，不阻塞执行）。
		now := time.Now()
		for k, exp := range s.m {
			if !exp.IsZero() && now.After(exp) {
				delete(s.m, k)
			}
		}
		if len(s.m) >= approvalCacheMaxEntries {
			s.m = make(map[string]time.Time, approvalCacheMaxEntries)
		}
	}
	s.m[key] = expiry
}

// approvalStore 取后端（Options 注入优先；进程内惰性初始化）。
func (s *Server) approvalStore() ApprovalStore {
	if s == nil {
		return nil
	}
	if s.opts.ApprovalStore != nil {
		return s.opts.ApprovalStore
	}
	s.approvalStoreMu.Lock()
	defer s.approvalStoreMu.Unlock()
	if s.approvalStoreLocal == nil {
		s.approvalStoreLocal = newMemoryApprovalStore()
	}
	return s.approvalStoreLocal
}

// approvalCacheFullKey 组合缓存键（作用级别 + 作用域标识 + 约束指纹）。
// project/session 级键含 work_dir：会话 id 只保证项目内唯一，跨项目同名会话不得串用缓存。
func approvalCacheFullKey(scope policies.ApprovalCacheScope, workDir, session, user, key string) string {
	switch scope {
	case policies.ApprovalCacheSession:
		return string(scope) + "\x1f" + filepath.Clean(workDir) + "\x1f" + session + "\x1f" + key
	case policies.ApprovalCacheProject:
		return string(scope) + "\x1f" + filepath.Clean(workDir) + "\x1f" + key
	case policies.ApprovalCacheUser:
		return string(scope) + "\x1f" + user + "\x1f" + key
	}
	return ""
}

// approvalCacheHit 查询审批缓存（过期即失效；无策略缓存级别 = 未命中）。
func (s *Server) approvalCacheHit(workDir, session, user string, scope policies.ApprovalCacheScope, key string) bool {
	full := approvalCacheFullKey(scope, workDir, session, user, key)
	if full == "" || key == "" {
		return false
	}
	st := s.approvalStore()
	if st == nil {
		return false
	}
	_, ok := st.Get(full)
	return ok
}

// approvalCacheStore 写入审批缓存（ttl<=0 → 缺省 1h）。
func (s *Server) approvalCacheStore(workDir, session, user string, scope policies.ApprovalCacheScope, key string, ttl time.Duration) {
	full := approvalCacheFullKey(scope, workDir, session, user, key)
	if full == "" || key == "" {
		return
	}
	if ttl <= 0 {
		ttl = defaultApprovalCacheTTL
	}
	if st := s.approvalStore(); st != nil {
		st.Put(full, time.Now().Add(ttl))
	}
}

// ── 审批 ask（复用 ask + Pending）────────────────────────────────────

// approvalAsk 是一次「等待用户确认」的工具调用登记（挂在 askWaiter.approval 上，
// 随既有 ask 清理路径（轮次取消 / 任务停止 / 实例退出）一并失效）。
type approvalAsk struct {
	tc       *turnCtx
	call     ToolCall
	name     string
	args     map[string]any
	node     *TaskNode
	ctxMsg   mcpgateway.Context
	askID    string
	cache    policies.ApprovalCacheScope
	cacheTTL time.Duration
	cacheKey string
}

const (
	approvalOptionAllow = "允许"
	approvalOptionDeny  = "拒绝"
)

// approvalAskArgs 构造确认卡参数（标准 ask 形状：question + options，禁用自由文本）。
func approvalAskArgs(tool, reason string, timeout time.Duration) map[string]any {
	q := "是否允许执行工具 " + tool + "？"
	if r := strings.TrimSpace(reason); r != "" {
		q += "\n" + r
	}
	args := map[string]any{
		"question": q,
		"options":  []string{approvalOptionAllow, approvalOptionDeny},
		"custom":   false,
	}
	if timeout > 0 {
		args["timeout"] = int(timeout / time.Second)
	}
	return args
}

// approvalAnswerAllows 解析答复：明确「允许」才放行，其余（含超时/自定义文本）一律拒绝
// （fail-closed）。
func approvalAnswerAllows(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case approvalOptionAllow, "allow", "yes", "y", "同意", "批准", "true":
		return true
	}
	return false
}

// registerApprovalAsk 登记审批确认（ask 卡片 + Pending 等待）。返回 false = 登记失败 → 拒绝执行。
// 调用方已落 running 行与任务节点。
func (tc *turnCtx) registerApprovalAsk(call ToolCall, name string, args map[string]any, node *TaskNode, ctxMsg mcpgateway.Context, d toolGateDecision) bool {
	askID := "ask-" + newID()
	ap := &approvalAsk{
		tc: tc, call: call, name: name, args: args, node: node, ctxMsg: ctxMsg, askID: askID,
		cache: d.Cache, cacheTTL: d.CacheTTL, cacheKey: d.CacheKey,
	}
	taskID := ""
	if node != nil {
		taskID = node.TaskID
	}
	// 登记必须与 ask 卡片同点可见（答复可能在发布后立刻到达）。
	if !tc.server.askWithApproval(tc.req.Turn, call.ID, approvalAskArgs(name, d.Reason, d.Timeout), taskID, askID, ap) {
		return false
	}
	tc.markInflight(call.ID)
	tc.server.flushInsertIntents(tc)
	return true
}

// settleApprovalAnswer 在 ask 答复到达时结算审批（由 onAskUserReply 拦截调用）。
func (s *Server) settleApprovalAnswer(w *askWaiter, answer string) {
	ap := w.approval
	s.notifyAskCenterRemove(w, "answered")
	if approvalAnswerAllows(answer) {
		s.approvalCacheStore(ap.tc.req.WorkDir, ap.tc.req.Session, ap.tc.userName(), ap.cache, ap.cacheKeyFor(), ap.cacheTTL)
		logf("[chonkpilot-server] 审批通过：tool=%s session=%s call=%s\n", ap.name, ap.tc.req.Session, ap.call.ID)
		ap.tc.dispatchToolWorker(ap.call, ap.name, ap.args, ap.node, ap.ctxMsg)
		return
	}
	logf("[chonkpilot-server] 审批拒绝：tool=%s session=%s call=%s answer=%q\n", ap.name, ap.tc.req.Session, ap.call.ID, answer)
	ap.tc.denyGatedTool(ap, "错误: 用户拒绝了工具 "+ap.name+" 的执行（审批未通过）")
}

// settleApprovalTimeout 超时结算 = 拒绝（fail-closed；不向 LLM 投递用户答复）。
func (s *Server) settleApprovalTimeout(w *askWaiter) {
	ap := w.approval
	s.notifyAskCenterRemove(w, "timeout")
	ap.tc.denyGatedTool(ap, "错误: 工具 "+ap.name+" 的审批等待超时，已拒绝执行（可重试并重新确认）")
}

// cacheKeyFor 计算本次审批的缓存键（提问时已算好；缺失则按同一参数口径补算）。
func (ap *approvalAsk) cacheKeyFor() string {
	if ap.cacheKey != "" {
		return ap.cacheKey
	}
	roots, _ := ap.tc.sandboxRoots()
	return policies.ApprovalCacheKey(ap.name, ap.args, ap.tc.req.WorkDir, roots)
}

// denyGatedTool 拒绝（落 failed + 任务节点 error + 回执续轮）。
func (tc *turnCtx) denyGatedTool(ap *approvalAsk, text string) {
	askID := tc.askIDOf(ap.call.ID)
	if askID == "" {
		askID = ap.askID
	}
	tc.persistToolResultAsk(ap.call.ID, text, "failed", nil, askID)
	if ap.node != nil {
		tc.server.tasks.done(ap.node.TaskID, TaskStateError, "", text)
	}
	tc.clearInflight(ap.call.ID)
	tc.pushRuntimeToolResult(ap.call.ID, text, true)
	tc.server.flushInsertIntents(tc)
}
