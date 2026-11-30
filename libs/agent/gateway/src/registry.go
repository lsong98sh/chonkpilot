// Registry：工具路由表（工具名全局唯一；前缀/alias 应用；同名 = 注册期报错）。
// 对齐 26-mcp-gateway。
package mcpgateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolRoute 是一条工具路由：暴露名 → 提供方。
type toolRoute struct {
	Name     string    // 暴露名
	Original string    // 提供方原始工具名（provider.Call 用）
	Provider string    // 提供方 key（spawned:<id> / proxied:<id>）
	Tool     *mcp.Tool // schema（tools/list 输出）
	Hot      bool      // hot 标记（提交给 LLM 的高频工具，见 isHot）
	Scope    string    // 归属域："" = global；否则 = 归属 instance id（uuid）
}

// scopeGlobal 常量：scope 空串 = 全局（对外 payload 缺省 / "global" 归一为空）。
const scopeGlobal = ""

// injectDisplayName 给工具 schema 注入 `tool_call_display_name` 参数（LLM 必填，UI/CLI 展示
// 调用名/摘要；实际调用时由 doCall 剥离，不传下游工具）。
// 若工具已有同名参数（契约定义），不重复添加。
func injectDisplayName(t *mcp.Tool) {
	if t == nil || t.InputSchema == nil {
		return
	}
	schema, ok := t.InputSchema.(map[string]any)
	if !ok {
		return
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		schema["properties"] = props
	}
	if _, exists := props[displayNameArg]; exists {
		return // 已有（契约定义），不重复
	}
	props[displayNameArg] = map[string]any{
		"type":        "string",
		"description": "调用展示名（≤20 字符），仅 UI 展示，不影响工具执行",
	}
	req, _ := schema["required"].([]any)
	has := false
	for _, r := range req {
		if r == displayNameArg {
			has = true
			break
		}
	}
	if !has {
		schema["required"] = append(req, displayNameArg)
	}
}

// displayNameArg 是 gateway 注入的展示用参数名（**不叫 purpose**，避免与工具自有 purpose 语义冲突：
// 如 mcp_find 的 purpose = 任务目标语义推荐）。doCall 在执行前统一剥离，不传下游工具。
const displayNameArg = "tool_call_display_name"

// normalizeScope 归一注册载荷 scope：缺省（""）与 "global" → 空串（全局）；
// 其余（uuid instance id）原样作为 instance 级归属域。
func normalizeScope(s string) string {
	if s == "" || strings.EqualFold(s, "global") {
		return scopeGlobal
	}
	return s
}

// routeKey 返回 (scope, name) 复合路由键（同暴露名可属不同归属域并存）。
func routeKey(scope, name string) string { return scope + "|" + name }

// assetKey 返回 (scope, kind, name) 复合资产键。
func assetKey(scope, kind, name string) string { return scope + "|" + kind + ":" + name }

// provKey 返回 (type, scope, name) 复合提供方 key（global scope → type:name 兼容旧格式）。
func provKey(typ, scope, name string) string {
	if scope == scopeGlobal {
		return typ + ":" + name
	}
	return typ + ":" + scope + ":" + name
}

// isHot 判定工具是否 hot（21-llm-server）：
// HotTools 含 "*" = 该下游全部 hot（内嵌 mcp-server 登记用）；含原名 = 单工具 hot。
func isHot(e *ServerEntry, orig string) bool {
	if e == nil {
		return false
	}
	for _, h := range e.HotTools {
		if h == "*" || h == orig {
			return true
		}
	}
	return false
}

// providerState 是一个提供方的运行态。
type providerState struct {
	key    string // dir / spawned:<id> / proxied:<id>（scope 化见 provKey）
	entry  *ServerEntry
	prov   Provider
	status string // connected / connecting / failed / disabled / open / half-open
	cb     *breaker
	tools  []*toolRoute
	scope  string // 归属域："" = global；否则 = instance id（该 provider 工具仅归属 instance 可见）
	// hooked 表示该 provider 的 server 级前置钩子已计入 registry.serverHooks（注册/移除配对用）。
	hooked bool
}

// catalogAsset 是目录资产（tool/prompt/skill/resource；25 §5/T2：agent 已撤出资产面）条目：
// list/find/load 的目录元信息；node = 来源节点名（反查 provider 路由执行），scope = 归属域。
type catalogAsset struct {
	Kind        string          `json:"kind"` // tool / prompt / skill / resource
	Name        string          `json:"name"` // 资产名（kind 内唯一）
	Description string          `json:"description,omitempty"`
	URI         string          `json:"uri,omitempty"`       // resource：uri
	MIMEType    string          `json:"mimetype,omitempty"`  // resource：mimetype
	Path        string          `json:"path,omitempty"`      // RB-4 ①：运行时内容来源路径（非空则内容按需读盘，不驻留 Content）
	Content     string          `json:"content,omitempty"`   // 兼容兜底：仅「无 Path 的资产」（内嵌域 agent 等）驻留
	Arguments   json.RawMessage `json:"arguments,omitempty"` // agent/prompt/skill：参数定义（原文）
	Scope       string          `json:"scope,omitempty"`     // 归属域："" = global；否则 = instance id（uuid）
	Node        string          `json:"node,omitempty"`      // 来源节点名（执行层反查 provider；缺省 "server"）
}

// assetMaxBytes 是资产实时读盘上限（4MB）：防单个资产无上限读入内存（C-22）。
const assetMaxBytes = 4 << 20

// assetContentBytes 取资产内容字节（RB-4 ①，2026-09-22）：`path` 非空 → **实时读盘**（内容不驻留）；
// 无 `path` → 返回注册载荷携带的 `content`（内嵌域 agent 等无运行时落点的资产）。
// 读盘失败 → 返回错误（有 path 即视为唯一来源，不回退陈旧副本）；超上限 → 报错（调用方转工具错误）。
// 返回**原始字节**：资源外部文件可为二进制（如 png），调用方按 mimetype 决定经 text 还是 blob 承载。
//
// 沙箱豁免（RB-4 ①）：`path` 来自**装配层注册的资产元信息**（非用户 DSL/工具入参），
// 属受控来源 → 不施加 agentbox 校验；DSL 脚本侧读盘由执行器 dslfs 句柄统一沙箱化。
func assetContentBytes(a *catalogAsset) ([]byte, error) {
	if a == nil {
		return nil, nil
	}
	if a.Path != "" {
		fi, err := os.Stat(a.Path)
		if err != nil {
			return nil, fmt.Errorf("asset stat failed: %w", err)
		}
		if fi.Size() > assetMaxBytes {
			return nil, fmt.Errorf("asset content exceeds %d bytes: %s", assetMaxBytes, a.Path)
		}
		b, err := os.ReadFile(a.Path)
		if err != nil {
			return nil, fmt.Errorf("asset read failed: %w", err)
		}
		return b, nil
	}
	return []byte(a.Content), nil
}

// ─── 目录资产（prompt/skill/resource 注册面）───

// toolWithName 返回「以 exposed 为名」的工具视图：名一致 → 原对象；否则浅拷贝改名。
func toolWithName(rt *toolRoute) *mcp.Tool {
	if rt == nil || rt.Tool == nil || rt.Tool.Name == rt.Name {
		return rt.Tool
	}
	cp := *rt.Tool
	cp.Name = rt.Name
	return &cp
}

type registry struct {
	mu        sync.RWMutex
	routes    map[string]*toolRoute
	providers map[string]*providerState
	order     []string
	assets    map[string]*catalogAsset // key = kind + ":" + name
	// serverHooks = server 级前置钩子主题引用计数（ServerEntry.PreHookSubject；同主题多 server → 计数）；
	// serverHookN = 快速判定（原子，无钩子时 doCall 零开销不发消息）。kind=tool 的钩子在 regProv 内独立计数。
	serverHooks map[string]int
	serverHookN atomic.Int64
	// globalHooks = server 级钩子中显式声明 `pre_hook_scope:"global"` 的主题引用计数：
	// 对**任何**工具调用生效（history 打点）；其余 server 钩子仅对声明方工具生效。
	globalHooks map[string]int
	globalHookN atomic.Int64
}

func newRegistry() *registry {
	return &registry{
		routes:    map[string]*toolRoute{},
		providers: map[string]*providerState{},
		assets:    map[string]*catalogAsset{},
	}
}

// registerProvider 注册一个提供方（dir 或下游 server）。
// proxyTools 为下游 tools/list 原始结果（dir 时为 nil，内部加载契约）。
// 计算暴露名：内置 self 节点 = **原名**（P0a，2026-10-29）；其余下游 = 前缀 + 原名（prefix 由
// namespace 决定：默认 <id>_ / "-" 禁 / 自定义）；再应用 alias；dir = NsPrefix + 原名。
// 同名冲突 → 返回错误（列出来源）。
func (r *registry) registerProvider(ps *providerState, proxyTools []*mcp.Tool, nsPrefix string) error {
	return r.registerProviderScoped(ps, proxyTools, nsPrefix, nil)
}

// registerProviderScoped 是 registerProvider 的**按工具归属域**版本（D-48，2026-10-31）：
// scopeOf 非 nil 时，每条路由的 scope 取 scopeOf(原始 tool)（空串 = global），而不是统一 ps.scope。
// 注册工具（tools/register，`(scope, name)` 独立名字空间）刷新时必须走此版本，否则实例级
// scoped 工具会被统一按 global 注册 → 跨实例可见且路由错位。
func (r *registry) registerProviderScoped(ps *providerState, proxyTools []*mcp.Tool, nsPrefix string, scopeOf func(*mcp.Tool) string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registerProviderScopedLocked(ps, proxyTools, nsPrefix, scopeOf, false)
}

// replaceProvider 是**原子替换**某 provider 路由（gateway/reload / 注册工具刷新用）：
// 先在锁内构建并校验全部新路由（含与其他 provider 的冲突检查），**全部成功后才**删除旧路由
// 并一次性写入新路由；任一工具冲突 → 返回错误且**旧路由原样保留**（不留下半套陈旧路由）。
func (r *registry) replaceProvider(ps *providerState, proxyTools []*mcp.Tool, nsPrefix string, scopeOf func(*mcp.Tool) string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registerProviderScopedLocked(ps, proxyTools, nsPrefix, scopeOf, true)
}

// registerProviderScopedLocked 构建并提交路由（须在 r.mu 内调用）。
// ignoreOwned=true 时允许复用本 provider 当前占用的路由键（原子替换语义），
// 其他 provider 的同名路由仍视为冲突。
func (r *registry) registerProviderScopedLocked(ps *providerState, proxyTools []*mcp.Tool, nsPrefix string, scopeOf func(*mcp.Tool) string, replace bool) error {
	var tools []*mcp.Tool
	if proxyTools != nil {
		tools = proxyTools
	}

	routes, err := r.buildProviderRoutesLocked(ps, tools, nsPrefix, scopeOf, replace)
	if err != nil {
		return err
	}
	if replace {
		// 原子替换：删除本 provider 旧路由（仅限仍指向本 provider 的键，避免误删并发注册者）。
		for _, rt := range ps.tools {
			key := routeKey(rt.Scope, rt.Name)
			if cur, ok := r.routes[key]; ok && cur.Provider == ps.key {
				delete(r.routes, key)
			}
		}
	}
	for _, rt := range routes {
		r.routes[routeKey(rt.Scope, rt.Name)] = rt
	}
	if replace {
		ps.tools = routes
	} else {
		ps.tools = append(ps.tools, routes...)
	}
	sort.Slice(ps.tools, func(i, j int) bool { return ps.tools[i].Name < ps.tools[j].Name })
	if _, ok := r.providers[ps.key]; !ok {
		r.order = append(r.order, ps.key)
	}
	r.providers[ps.key] = ps
	r.addServerHookLocked(ps)
	return nil
}

// addServerHookLocked 计入 provider 的 server 级前置钩子（须持 r.mu；幂等 per provider）。
// Provider 经 registerFailed 先登记、后经 registerProvider 成功，因此计数放在这里而非 registerFailed。
func (r *registry) addServerHookLocked(ps *providerState) {
	if ps == nil || ps.entry == nil || ps.hooked {
		return
	}
	subj := strings.TrimSpace(ps.entry.PreHookSubject)
	if subj == "" {
		return
	}
	if r.serverHooks == nil {
		r.serverHooks = make(map[string]int)
	}
	r.serverHooks[subj]++
	ps.hooked = true
	r.serverHookN.Add(1)
	if strings.EqualFold(strings.TrimSpace(ps.entry.PreHookScope), "global") {
		if r.globalHooks == nil {
			r.globalHooks = make(map[string]int)
		}
		r.globalHooks[subj]++
		r.globalHookN.Add(1)
	}
}

// removeServerHookLocked 回收 provider 的 server 级前置钩子声明（须持 r.mu；幂等）。
func (r *registry) removeServerHookLocked(ps *providerState) {
	if ps == nil || !ps.hooked {
		return
	}
	ps.hooked = false
	subj := ""
	if ps.entry != nil {
		subj = strings.TrimSpace(ps.entry.PreHookSubject)
	}
	if subj != "" {
		if n := r.serverHooks[subj]; n <= 1 {
			delete(r.serverHooks, subj)
		} else {
			r.serverHooks[subj] = n - 1
		}
		if ps.entry != nil && strings.EqualFold(strings.TrimSpace(ps.entry.PreHookScope), "global") {
			if n := r.globalHooks[subj]; n <= 1 {
				delete(r.globalHooks, subj)
			} else {
				r.globalHooks[subj] = n - 1
			}
			r.globalHookN.Add(-1)
		}
	}
	r.serverHookN.Add(-1)
}

// HasPreHooks 是否存在 server 级前置钩子（原子快速判定；kind=tool 钩子见 registeredProvider）。
func (r *registry) HasPreHooks() bool { return r.serverHookN.Load() > 0 }

// GlobalPreHookSubjects 返回全局作用域的 server 级前置钩子主题（去重稳定序；无 → nil）。
// 这些主题对**任意**工具调用生效（声明方显式选择 global；见 preHookSubjectsFor）。
func (r *registry) GlobalPreHookSubjects() []string {
	if r.globalHookN.Load() <= 0 {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.globalHooks))
	for subj := range r.globalHooks {
		out = append(out, subj)
	}
	sort.Strings(out)
	return out
}

// PreHookSubjects 返回去重后的 server 级前置钩子主题（稳定序；无钩子 → nil）。
func (r *registry) PreHookSubjects() []string {
	if r.serverHookN.Load() <= 0 {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.serverHooks))
	for subj := range r.serverHooks {
		out = append(out, subj)
	}
	sort.Strings(out)
	return out
}

// buildProviderRoutesLocked 构建某 provider 的全部路由（深拷贝工具 → 暴露名/alias/hot/展示名注入），
// 并在写入前完成冲突校验（含同一批内的重复暴露名）。失败返回错误，调用方不提交任何变更。
func (r *registry) buildProviderRoutesLocked(ps *providerState, tools []*mcp.Tool, nsPrefix string, scopeOf func(*mcp.Tool) string, ignoreOwned bool) ([]*toolRoute, error) {
	out := make([]*toolRoute, 0, len(tools))
	seen := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		// 归属域：按工具解析（D-48），缺省 = 提供方域。
		sc := ps.scope
		if scopeOf != nil {
			sc = scopeOf(t)
		}
		// 深拷贝再改写：registerProvider 会改写 Name/Meta/InputSchema，而提供方 ListTools
		// 可能返回**缓存指针**（如 registeredProvider 返回注册时的同一 *mcp.Tool）——
		// 原地改写会让每次 refresh 重复叠加前缀（GATEWAY-2 L5 实测：self_self_self_..._ask_user）。
		t = cloneTool(t)
		orig := t.Name
		name := orig
		if ps.entry != nil {
			// 下游：前缀（alias 优先于前缀，§8.1）
			if al, ok := ps.entry.Aliases[orig]; ok {
				name = al
			} else if name = applyPrefix(orig, ps.entry); name == orig && !ps.entry.IsBuiltin() {
				// 命名与唯一性：**第三方（Origin=user）一律带来源别名（前缀）**——禁止去前缀
				// （namespace "-"）或空前缀，否则其工具暴露名会与内置（原名）/知识库条目撞名。
				name = entrySourcePrefix(ps.entry) + orig
			}
		} else {
			name = nsPrefix + orig
		}
		// 冲突按 (scope, 暴露名) 判定：global 与各 instance scoped 是独立名字空间。
		key := routeKey(sc, name)
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("tool 名重复 %q（来源 %s，scope=%q）：同一 provider 的 tools 列表内暴露名必须唯一", name, ps.key, sc)
		}
		seen[key] = struct{}{}
		if existing, dup := r.routes[key]; dup && !(ignoreOwned && existing.Provider == ps.key) {
			return nil, fmt.Errorf("tool 名冲突 %q（%s 与 %s，来源 %s/%s，scope=%q）：用 servers.list alias 改名或配对", name, existing.Provider, ps.key, existing.Provider, ps.key, sc)
		}
		t.Name = name
		// hot 标记（21-llm-server）：HotTools 含 "*"=全部 hot / 含原名=单工具 hot；
		// 写入工具 _meta.hot（与契约/其他 _meta 扩展字段合并，tools/list 透出，server 据此过滤提交给 LLM 的工具）。
		if isHot(ps.entry, orig) {
			if t.Meta == nil {
				t.Meta = mcp.Meta{}
			}
			t.Meta["hot"] = true
		}
		// 调用展示名注入：每个工具参数列表自动加 tool_call_display_name（LLM 必填，UI/CLI 展示用），
		// 实际调用时由 doCall 剥离（不传下游）。
		injectDisplayName(t)
		// Hot 取 `_meta.hot` 真值（而非「Meta 非 nil」）：Meta 可能因其它扩展字段（category/async/
		// display 等）非空但并非 hot，按真值判定避免把非 hot 工具误标（nil map 读取安全 → false）。
		hot, _ := t.Meta["hot"].(bool)
		out = append(out, &toolRoute{Name: name, Original: orig, Provider: ps.key, Tool: t, Hot: hot, Scope: sc})
	}
	return out, nil
}

// registerFailed 登记一个连接失败的提供方（仅状态可见，无工具注册）——
// 符合"失败不阻塞：状态端点可见，可手动 reload"（26-mcp-gateway）。
func (r *registry) registerFailed(ps *providerState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[ps.key]; !ok {
		r.order = append(r.order, ps.key)
	}
	r.providers[ps.key] = ps
}

// cloneTool 返回工具深拷贝（JSON 往返）——供注册期改写 Name/Meta/InputSchema 而不污染
// 提供方缓存的原始对象。拷贝失败时退回原对象（保持旧行为，不因序列化失败丢工具）。
func cloneTool(t *mcp.Tool) *mcp.Tool {
	raw, err := json.Marshal(t)
	if err != nil {
		return t
	}
	var out mcp.Tool
	if err := json.Unmarshal(raw, &out); err != nil {
		return t
	}
	return &out
}

// applyPrefix 计算下游工具暴露名（namespace 覆盖默认 <id>_ 前缀）。
// P0a（2026-10-29，用户口径）：**内置 self 节点原样暴露**（暴露名 = 原名），不再加 `self_` 前缀；
// 其余 server（dir 节点 / 第三方 / 其它内置条目）仍按各自 namespace / NsPrefix 规则。
func applyPrefix(name string, e *ServerEntry) string {
	if e == nil {
		return name
	}
	ns := e.Namespace
	if ns == "-" {
		return name // 禁前缀
	}
	if ns == "" {
		if e.IsBuiltin() && strings.EqualFold(strings.TrimSpace(e.ID), selfNodeID) {
			return name // P0a：内置能力源（self 节点）暴露名 = 原名
		}
		ns = e.ID + "_"
	}
	return ns + name
}

// selfNodeID 是内置能力源节点的固定 ID（mcpgateway.New 的 regPS.entry.ID）。
const selfNodeID = "self"

// entrySourcePrefix 返回第三方（Origin=user）条目的**来源别名前缀**（命名与唯一性：第三方条目
// 一律带别名，与内置（原名）、知识库条目区分）：<id>_；id 为空 → "srv_"。仅用于 applyPrefix
// 未产生前缀（namespace "-"）的兜底，builtin 不走本路径。
func entrySourcePrefix(e *ServerEntry) string {
	if e == nil || e.ID == "" {
		return "srv_"
	}
	return e.ID + "_"
}

// findFor 按 (instance, 暴露名) 查路由：先精确归属域（instance scoped 遮蔽），未命中回退 global。
func (r *registry) findFor(name, instance string, workDirs ...string) (*toolRoute, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if instance != scopeGlobal {
		// 同窗口多 workdir：优先命中 (instance, project) 的显式 scope 路由。
		if len(workDirs) > 0 && strings.TrimSpace(workDirs[0]) != "" {
			if rt, ok := r.routes[routeKey(projectScopedInstance(instance, workDirs[0]), name)]; ok {
				return rt, true
			}
		}
		if rt, ok := r.routes[routeKey(instance, name)]; ok {
			return rt, true
		}
	}
	if rt, ok := r.routes[routeKey(scopeGlobal, name)]; ok {
		return rt, true
	}
	return nil, false
}

// projectScopedInstance 是 gateway 侧 (instance, workdir) 路由 scope（host 注册 dir 节点时同口径）。
func projectScopedInstance(instance, workDir string) string {
	p, err := filepath.Abs(workDir)
	if err != nil {
		p = workDir
	}
	return instance + "|" + strings.ToLower(filepath.Clean(p))
}

// find 按全局暴露名查路由（global 空间；兼容无 instance 语境）。
func (r *registry) find(name string) (*toolRoute, bool) { return r.findFor(name, scopeGlobal) }

// collectRoutes 汇总路由：all=true → 全量（UI 全量路径）；否则 global ∪ 归属 instance。
func (r *registry) collectRoutes(instance string, all bool) []*toolRoute {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*toolRoute, 0, len(r.routes))
	for _, rt := range r.routes {
		if !all && rt.Scope != scopeGlobal && rt.Scope != instance {
			continue
		}
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Scope+out[i].Name < out[j].Scope+out[j].Name })
	return out
}

// routesFor 按 instance 构建可见路由（global ∪ 归属 instance；含 dir 引用展开）——
// tools/list **按 instance 构建路径**（RB-3 ③；UI 全量路径 = routesAll）。
func (r *registry) routesFor(instance string) []*toolRoute { return r.collectRoutes(instance, false) }

// allToolsFor 返回某 instance 可见的工具聚合（global ∪ 归属该 instance；find 用；按名排序）。
func (r *registry) allToolsFor(instance string) []*mcp.Tool {
	routes := r.collectRoutes(instance, false)
	sort.Slice(routes, func(i, j int) bool { return routes[i].Name < routes[j].Name })
	out := make([]*mcp.Tool, 0, len(routes))
	for _, rt := range routes {
		if t := toolWithName(rt); t != nil {
			out = append(out, t)
		}
	}
	return out
}

// allTools 返回扁平聚合工具列表（全量，tools/list 计数用；按名排序）。
func (r *registry) allTools() []*mcp.Tool {
	routes := r.collectRoutes(scopeGlobal, true)
	sort.Slice(routes, func(i, j int) bool { return routes[i].Name < routes[j].Name })
	out := make([]*mcp.Tool, 0, len(routes))
	for _, rt := range routes {
		if t := toolWithName(rt); t != nil {
			out = append(out, t)
		}
	}
	return out
}

// routesAll 返回全部工具路由（含 scope/归属信息；list 全量输出用——UI 按 scope 分流）。
func (r *registry) routesAll() []*toolRoute { return r.collectRoutes(scopeGlobal, true) }

// nodeOf 返回 route 所属提供方的节点名（entry.ID，缺省 provider key）。
func (r *registry) nodeOf(providerKey string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if ps, ok := r.providers[providerKey]; ok && ps.entry != nil && ps.entry.ID != "" {
		return ps.entry.ID
	}
	return providerKey
}

// provider 按 key 取提供方状态。
func (r *registry) provider(key string) (*providerState, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ps, ok := r.providers[key]
	return ps, ok
}

// providerToolCount 返回某提供方当前已注册路由数（锁内快照；reload 统计用）。
func (r *registry) providerToolCount(key string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if ps, ok := r.providers[key]; ok {
		return len(ps.tools)
	}
	return 0
}

// providerKeys 返回全部提供方 key 副本（重载/停用遍历用）。
func (r *registry) providerKeys() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.order))
	for _, k := range r.order {
		out = append(out, k)
	}
	return out
}

// setStatus 更新提供方状态。
func (r *registry) setStatus(key, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ps, ok := r.providers[key]; ok {
		ps.status = status
	}
}

// statusOf 返回提供方状态的**锁内快照**（并发调用一律经此读取，避免与 setStatus/register 竞争）。
// 第二个返回值 false = provider 不存在。
func (r *registry) statusOf(key string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ps, ok := r.providers[key]
	if !ok {
		return "", false
	}
	return ps.status, true
}

// removeProvider 移除一个提供方及其全部工具路由（mcp/unregister 清理缓存用，
// 3A-工具与编排：注销 server = 断连 + 清理缓存）。返回移除的工具数。
func (r *registry) removeProvider(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.providers[key]
	if !ok {
		return 0
	}
	n := len(ps.tools)
	for _, rt := range ps.tools {
		delete(r.routes, routeKey(rt.Scope, rt.Name))
	}
	r.removeServerHookLocked(ps)
	delete(r.providers, key)
	for i, k := range r.order {
		if k == key {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	// 复位提供方工具表（gateway/reload 原地重注册复用同一 ps 对象时防旧路由残留）
	ps.tools = nil
	return n
}

// ─── 目录资产（prompt/skill/resource，供 prompts/resources 原语面）───

// putAsset 注册一个资产条目（(scope, kind, name) 内唯一；scope 空 = global）。
func (r *registry) putAsset(a *catalogAsset) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := assetKey(a.Scope, a.Kind, a.Name)
	if _, dup := r.assets[key]; dup {
		return fmt.Errorf("asset %q (kind=%s, scope=%q) already registered", a.Name, a.Kind, a.Scope)
	}
	r.assets[key] = a
	return nil
}

// getAssetFor 按 (kind, name, instance) 取资产：先精确归属域（instance scoped 遮蔽），未命中回退 global。
func (r *registry) getAssetFor(kind, name, instance string) (*catalogAsset, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if instance != scopeGlobal {
		if a, ok := r.assets[assetKey(instance, kind, name)]; ok {
			return a, true
		}
	}
	a, ok := r.assets[assetKey(scopeGlobal, kind, name)]
	return a, ok
}

// getAsset 按 (kind, name) 取全局资产（兼容无 instance 语境）。
func (r *registry) getAsset(kind, name string) (*catalogAsset, bool) {
	return r.getAssetFor(kind, name, scopeGlobal)
}

// delAssetFor 移除 (scope, kind, name) 资产条目。
func (r *registry) delAssetFor(scope, kind, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.assets, assetKey(scope, kind, name))
}

// delAsset 移除全局 (kind, name) 资产条目。
func (r *registry) delAsset(kind, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.assets, assetKey(scopeGlobal, kind, name))
}

// allAssets 列出全部注册资产（按 kind+name 排序）；调用点按 kind 分流。
func (r *registry) allAssets() []*catalogAsset {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*catalogAsset, 0, len(r.assets))
	for _, a := range r.assets {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// serverInfoOf 返回 provider 的 server 归属信息（2026-09-11 工具面契约变更：挂进工具
// `_meta.server`，让 UI/LLM 一眼知道"这工具属于哪台 server"，不必再查 servers/get）。
// key = provider key（toolRoute.Provider）。输出 {alias, node, category, description[, url]}；
// alias = server 别名（entry.ID，缺省 provider key），url 仅 proxied/有端点时出现。
func (r *registry) serverInfoOf(providerKey string) map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ps, ok := r.providers[providerKey]
	if !ok {
		return nil
	}
	info := map[string]any{
		"alias":       providerKey,
		"node":        providerKey,
		"category":    "",
		"description": "",
	}
	if ps.entry != nil {
		if ps.entry.ID != "" {
			info["alias"] = ps.entry.ID
			info["node"] = ps.entry.ID
		}
		if ps.entry.Category != "" {
			info["category"] = ps.entry.Category
		}
		if ps.entry.Description != "" {
			info["description"] = ps.entry.Description
		}
		if ps.entry.URL != "" {
			info["url"] = ps.entry.URL
		}
	}
	return info
}

// serverView 返回按 server 分组的能力视图（servers/list / 管理 REST）。
type serverView struct {
	Name        string      `json:"name"`
	Type        string      `json:"type"` // dir / spawned / proxied
	Category    string      `json:"category,omitempty"`
	Description string      `json:"description,omitempty"`
	Status      string      `json:"status"`
	Tools       []toolBrief `json:"tools"`
}

type toolBrief struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (r *registry) serverViews(filter string) []serverView {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []serverView
	for _, key := range r.order {
		ps := r.providers[key]
		if filter != "" && ps.key != filter && (ps.entry == nil || ps.entry.ID != filter) {
			continue
		}
		v := serverView{Name: key, Type: strings.SplitN(key, ":", 2)[0], Status: ps.status, Tools: []toolBrief{}}
		if ps.entry != nil {
			v.Name = ps.entry.ID
			v.Category = ps.entry.Category
			v.Description = ps.entry.Description
			if v.Name == "" {
				v.Name = key
			}
		}
		for _, rt := range ps.tools {
			v.Tools = append(v.Tools, toolBrief{Name: rt.Name, Description: rt.Tool.Description})
		}
		out = append(out, v)
	}
	return out
}
