// Package mcpgateway 是 chonkpilot MCP 网关库（tools-only 聚合，纯 lib）。
//
// 定位（对齐 26-mcp-gateway，2026-08-29 收敛 tools-only；降级纯执行层）：
//   - 无独立 exe / 无条件编译 / 无 CLI；由 chonkpilot-server import 内嵌（New/Start/Stop）
//   - 上游通道 = 宿主注入的 Transport 端口（MOD-1 M0.5；内核零 MQ 依赖）：
//     出站 Call/Publish + 入站 Subscribe；mq 实现见 mqadapter 包。方法面 <域>-<动词>
//     相对主题 + 同主题 promise（订阅者写回结果，发送方 await 同一主题；payload 无 req_id、
//     无 -reply 主题）；事件/心跳/退出为广播
//   - 下游 = 标准 MCP client：默认对接 chonkpilot-mcp-server（内置默认 servers.list），
//     也可经 servers.list 声明其他 server（spawned runtime= + args= / proxied url=）
//   - 原语面 = 工具路由 + 目录资产：tools 全量聚合；agent/prompt/skill/resource 经
//     mcp.register（kind）注册为目录资产（供 mcp_find/mcp_load，不参与 tool-call）；
//     下游 mcp-server 的 prompts/resources/skills 由其对标准 MCP client 直接提供
//   - 任务编排提升 server（§9.9）：gateway 为纯执行层——tools/call 执行（超时/pending/
//     后台 goroutine/取消）+ 完成回报 tasks.done 仅发 server（订阅方收敛为 server，
//     不对前端广播任务事件）；目录/接入变化 = 单一 mcp-changed 通知（tool/resource/skill/prompt/agent/mcp-server）
package mcpgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	taskx "github.com/lsong98sh/chonkpilot-util/taskx"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Params 是网关配置（对齐 26-mcp-gateway；GATEWAY-2 L5「纯化」后 gateway **只**持
// Contracts / Policy / Dispatcher / TaskLayer，不再持有任何工具实现或能力源）。
type Params struct {
	// Transport 是上游通道端口（**必填**；MQ 实现见 mqadapter 包）：
	// gateway 内核只经它出站（Call/Publish）与入站（Subscribe）——不再 import mq / msgkeys。
	Transport Transport
	// Servers 接入列表（推荐：由调用方从 usr 层 chonkpilot.db 读取后解析传入，26-mcp-gateway）。
	// RB-2：gateway **不读 servers.list 文件**——读文件由面层（exe main / 装配方）完成后传入。
	Servers []ServerEntry
	// NsPrefix 目录定义工具统一前缀（防与下游冲突）。
	NsPrefix string
	// CallTimeout 全局默认调用超时（默认 60s）。
	CallTimeout time.Duration
	// PreHookTimeout 前置钩子（tool.before_call）单次调用超时（默认 10min）。
	// 与 CallTimeout 解耦：history 检查点在超大仓库可能远超 60s，且钩子失败 = 拒绝工具调用，
	// 因此给足余量；仍保留上限，避免插件卡死时工具调用永久挂起。
	PreHookTimeout time.Duration
	// CBThreshold / CBCooldown 熔断失败阈值 / 冷却期（默认 5 / 30s）。
	CBThreshold int
	CBCooldown  time.Duration
	// MaxTasks 并发任务上限（默认 8）。
	MaxTasks int
	// AsyncMode 全局工具异步模式覆盖（"" = 使用工具 meta 默认"auto"；"never" = 强制同步，
	// 超时即失败；"always" = 强制后台；"auto"/"manual" = 同含义）。CLI 传 "never"。
	AsyncMode string
	// ExecSink 是任务层窄接口（P3：gateway 执行态纳入任务层；2026-09-18：取消/转后台改由
	// 层 + 进程内 sink 提供，见 21 §9.3）。由装配方（chonkpilot-llm/server）注入层适配器；
	// **未注入 = nil → 全部 no-op**（库内调用 / 单测 / gateway 单体 exe 行为与引入前等价）。
	ExecSink ExecSink
	// ProgressHandler / ElicitHandler 是下游上行通知的装配方回调（L8 通知路由）：
	// progress 已按 progressToken（= call_id）归位到具体调用；elicitation 按 progressToken
	// （可能为空）投递。nil = 未注入 → progress 丢弃 + warn、elicitation 不注册 handler
	//（客户端不声明该能力，避免第三方 server 发起无人处理的请求）。
	ProgressHandler func(ProgressEvent)
	ElicitHandler   func(callID string, req *mcp.ElicitRequest) (*mcp.ElicitResult, error)
	// Logf 日志输出（默认 log.Printf）。
	Logf func(format string, args ...any)
	// Hooks 是出站通知的宿主回调（任务完成回报 / 目录接入变化 / 工具超时待裁决）：
	// 主题名与发布方式归宿主（MQ 实现见 mqadapter.Hooks）；**nil = 该通知丢弃**，
	// Start 会对未注入项打 Warn（见 port.go Hooks 约定）。
	Hooks Hooks
}

// Gateway 是 MCP 网关实例。
type Gateway struct {
	params Params
	logf   func(string, ...any)

	transport Transport // 上游通道端口（Params.Transport，唯一通道）

	reg     *registry
	tm      *execPool
	regProv *registeredProvider // 域工具注册执行器（server tools.register 的本地/远程回调）
	// tov 是工具级覆盖表（usr tool_async/tool_sandbox 的归一结果，装配方注入；见 tooloverride.go）：
	// 在 tools/list `_meta` 与 doCall 异步判定处按暴露名统一施加（含 dir 节点/第三方工具，I-82）。
	tov toolOverrideState
	// beforeToolCall 是 tool.before_call filter 的进程内钩子（装配方注入；nil = 不启用）。
	// 在 doCall 剥离内部参数后、路由/执行前调用；返回 error = fail-closed（工具不执行）。
	hookMu         sync.RWMutex
	beforeToolCall func(tool string, args map[string]any) (map[string]any, error)
	// regKey / regPS 是注册工具提供方（tools/register 的本地/远程回调）在注册表中的常驻条目：
	// L5 之前这些工具被 AddTool 注入 self 能力源再经其 list 聚合；纯化后直接以普通提供方
	// 参与路由（P0a 2026-10-29：暴露名 = 原名，不再加 self_ 前缀），注册/注销后经 refreshRegistered 刷新。
	regKey  string
	regPS   *providerState
	mu      sync.Mutex
	stopped bool
	// subs 是方法面订阅句柄（subscribeAll 经 Transport.Subscribe 保存）：Stop 时统一退订，
	// 避免停服后仍接收/派发方法调用（通道生命周期由调用方持有，需显式退订）。
	subs []Unsubscribe

	// callSeq 是 doCall 生成 call_id 的序号（无 tool_call_id 时用 `call-%06d`）——
	// 同一标识贯穿 pool_key=call 池键 / 取消定位 / progressToken 路由（L6.3·L7·L8）。
	callSeq atomic.Uint64
}

// New 构建网关（不启动；随后 Start）。
// Transport 为必填（上游出站/入站通道端口；mq 实现见 mqadapter）。
func New(p Params) (*Gateway, error) {
	if p.Transport == nil {
		return nil, fmt.Errorf("gateway: Transport is required (host provides the message channel port)")
	}
	if p.CallTimeout <= 0 {
		p.CallTimeout = 60 * time.Second
	}
	if p.PreHookTimeout <= 0 {
		p.PreHookTimeout = 10 * time.Minute
	}
	if p.CBCooldown <= 0 {
		p.CBCooldown = 30 * time.Second
	}
	if p.MaxTasks <= 0 {
		p.MaxTasks = 8
	}
	if p.Logf == nil {
		p.Logf = log.Printf
	}
	g := &Gateway{
		params:    p,
		logf:      p.Logf,
		reg:       newRegistry(),
		transport: p.Transport,
		regProv:   newRegisteredProvider(p.Transport, p.CallTimeout),
		regKey:    provKey("reg", scopeGlobal, "self"),
	}
	g.regPS = &providerState{
		key:    g.regKey,
		entry:  &ServerEntry{ID: "self", Name: "内置能力源", Category: "core", Origin: OriginBuiltin},
		prov:   g.regProv,
		status: "connected",
		cb:     newBreaker(p.CBThreshold, p.CBCooldown, true),
		scope:  scopeGlobal,
	}
	g.tm = newExecPool(p.MaxTasks, g.reportTaskDone, g.onTaskCancel, g.onExecState)
	return g, nil
}

// SetBeforeToolCall 注入 tool.before_call 钩子（nil = 关闭）。
func (g *Gateway) SetBeforeToolCall(fn func(tool string, args map[string]any) (map[string]any, error)) {
	g.hookMu.Lock()
	g.beforeToolCall = fn
	g.hookMu.Unlock()
}

// ── 任务层窄接口（P3：执行态上报 + 控制面以层为准）─────────────────────────

// onExecState 执行态上报 → 任务层（P3-①：层内 API 直调，**不走 MQ**）。
// 未注入层 → no-op；层内失败只由层自身告警（本方法无返回值，绝不影响 gateway 调用路径）。
func (g *Gateway) onExecState(ev ExecState) {
	if g.params.ExecSink == nil {
		return
	}
	g.params.ExecSink.OnExecState(ev)
}

// layerState 查任务层权威状态（P3-②）。第二个返回值 false = 未注入层 / 层未登记该执行 id
// → 调用方**回落既有 gateway 池判定**（行为等价）。
func (g *Gateway) layerState(gwTaskID string) (string, bool) {
	if g.params.ExecSink == nil || gwTaskID == "" {
		return "", false
	}
	return g.params.ExecSink.ExecStateOf(gwTaskID)
}

// layerImmutableTerminal 判定层权威状态是否**不可逆终态**（done/error/cancelled；与任务层
// `immutableState` 同口径）：层已终态 → 不再下发执行侧取消。
func layerImmutableTerminal(state string) bool {
	switch state {
	case "done", "error", "cancelled":
		return true
	}
	return false
}

// Start 启动网关：注册注册工具提供方 → 接入下游 → 订阅方法面 → 管理 REST。
// L5：gateway 不再持有能力源/工具实现——工具全部来自 Params.Servers 的下游 MCP client。
func (g *Gateway) Start(ctx context.Context) error {
	// 出站通知回调缺失 → 该通知会静默丢弃（内核不 panic）：启动时显式告警，避免「消息消失」不可见。
	g.warnMissingHooks()

	// 注册工具提供方（tools/register 的本地 handler / 远程回调）常驻入表；
	// 工具由 registerTool/unregisterTool 经 refreshRegistered 增量刷新。
	if err := g.refreshRegistered(); err != nil {
		return fmt.Errorf("register registered provider: %w", err)
	}

	// 加载接入列表：**只接成品**（RB-2）——调用方（exe main / 装配方）读 usr db 或 servers.list
	// 后经 Params.Servers 传入；gateway lib 不读文件（空列表 = 工具面为空，不报错）。
	entries := g.params.Servers
	if len(entries) == 0 {
		g.logf("[gateway] 无 servers 配置源（Params.Servers 为空），接入列表为空，工具面为空")
	}
	for _, e := range entries {
		if !e.Enabled {
			g.logf("[gateway] server %s disabled, skip", e.ID)
			continue
		}
		if err := g.connectServer(ctx, e); err != nil {
			g.logf("[gateway] server %s connect failed: %v", e.ID, err)
		}
	}

	// 订阅方法面 + 广播
	if err := g.subscribeAll(); err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}

	// 管理 REST 已删除（PRODSIM-1：`--manage-addr` 移除；能力由 `plugin/v1/gateway.check` 承担）
	g.logf("[gateway] started, tools=%d", len(g.reg.allTools()))
	return nil
}

// refreshRegistered 刷新注册工具提供方的路由（tools/register·unregister 后调用）：
// 先移除旧路由，再以当前注册工具表重新注册。**按各工具自身归属域注册**（D-48，2026-10-31）——
// 实例级 scoped 工具不得被统一按 global 暴露（否则跨实例可见但调用路由错位）。
// 提供方对象（g.regPS）保持同一实例 —— 连接对象与熔断状态不随刷新重建。
func (g *Gateway) refreshRegistered() error {
	scoped := g.regProv.ListScoped()
	tools := make([]*mcp.Tool, 0, len(scoped))
	scopeOf := make(map[*mcp.Tool]string, len(scoped))
	for _, rt := range scoped {
		if rt == nil || rt.Tool == nil {
			continue
		}
		tools = append(tools, rt.Tool)
		scopeOf[rt.Tool] = rt.Scope
	}
	g.reg.removeProvider(g.regKey)
	return g.reg.registerProviderScoped(g.regPS, tools, "", func(t *mcp.Tool) string {
		return scopeOf[t]
	})
}

// Stop 优雅退出：停收新请求 → 关闭下游（spawned/proxied 收尾）。
// in-flight task 不在此取消：任务层取消（execPool.cancel）会经 onCancel 钩子触发
// provider kill + respawn，与关停流程竞态——未完成调用随 prov.Close()（子进程终止）自然失败，
// 上游取消语义由调用方 ctx 级联兜底。故原注释「取消 in-flight task」与实现不符，予以订正（C-35）。
// 上游 Bus 归调用方所有，不在本方法关闭（chonkpilot-lib/mq 由宿主统一生命周期管理）。
func (g *Gateway) Stop(ctx context.Context) error {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return nil
	}
	g.stopped = true
	g.mu.Unlock()

	g.logf("[gateway] stopping ...")
	// 停收新请求：退订已保存的方法面订阅句柄（总线归调用方持有 → 需显式 Unsubscribe，
	// 否则 Stop 后仍会接收并派发方法调用）。
	g.mu.Lock()
	subs := g.subs
	g.subs = nil
	g.mu.Unlock()
	for _, unsub := range subs {
		if unsub != nil {
			_ = unsub()
		}
	}
	// spawned/proxied 下游收尾（Close 终止 stdio 子进程）。
	// providerKeys() 取注册表快照（持锁），避免直接 range g.reg.order 与并发
	// registerProvider/removeProvider 构成 data race（C-41）。
	for _, key := range g.reg.providerKeys() {
		if ps, ok := g.reg.provider(key); ok {
			if err := ps.prov.Close(); err != nil {
				g.logf("[gateway] provider %s close: %v", key, err)
			}
		}
	}
	return nil
}

// isStopped 报告网关是否已进入 Stop（供取消路径 / 订阅路径在关停竞态下短路）。
func (g *Gateway) isStopped() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stopped
}

// ─── 入站方法面（Transport.Subscribe）─────────────────

// methodList 是 gateway 接收的方法名（2026-09-06 重构）：标准原语（list/call/get/read）+
// 分组注册/管理（tools|prompts|resources|servers 的 register/unregister、servers/get、
// gateway/check|reload）；扩展方法**始终注册**（不再 --manage 门控）。
// 2026-09-18：`tools/background`、`tasks/list|status|result|cancel` 方法面**已移除**
// （用户决定）：转后台 / 取消改由任务层 + 进程内 sink 直调（`(*Gateway).DetachExec` /
// `(*Gateway).CancelExec`，见 tasks.go ExecSink）；异步结果以 message 表为准。
// heartbeat / instance-exit 已不消费：实例生命周期为 GUI 客户端消息（instance-*，
// 消费方 = server，61-消息一览 §4.1）；gateway 为内嵌执行层，随进程存续。
var methodList = []string{
	"tools/list", "tools/call", "tools/wait",
	"tools/register", "tools/unregister",
	"prompts/list", "prompts/get",
	"prompts/register", "prompts/unregister",
	"resources/list", "resources/read",
	"resources/register", "resources/unregister",
	"servers/list", "servers/get", "servers/register", "servers/unregister",
	"gateway/check", "gateway/reload",
}

// Methods 返回 gateway 接收的方法名（只读副本；宿主可据此装配入站适配）。
func Methods() []string { return append([]string(nil), methodList...) }

// subscribeAll 经宿主入站端口登记方法面（相对操作名 mcp-<组>-<动作>）。
// 方法面 = 同主题请求-响应：Handle 返回结果 JSON；失败返回 error（由宿主适配器转换为通道错误）。
func (g *Gateway) subscribeAll() error {
	for _, m := range methodList {
		method := m
		unsub, err := g.transport.Subscribe(Op(methodSubject(method)), func(ctx context.Context, payload []byte) ([]byte, error) {
			return g.Handle(ctx, method, payload)
		})
		if err != nil {
			return err
		}
		// 保存订阅句柄（Stop 统一退订）。
		g.mu.Lock()
		if g.stopped { // 双检：注册期间 Stop 已并发退订完毕 → 立即退订，避免句柄泄漏、停服后仍派发
			g.mu.Unlock()
			_ = unsub()
			return fmt.Errorf("gateway: stopped, refusing new subscription %q", method)
		}
		g.subs = append(g.subs, unsub)
		g.mu.Unlock()
	}
	return nil
}

// Handle 处理一次方法调用（入站端口实现点）：payload = 原始请求；返回结果 JSON（nil = 无结果）。
func (g *Gateway) Handle(ctx context.Context, method string, payload []byte) ([]byte, error) {
	if g.isStopped() {
		return nil, fmt.Errorf("gateway: stopped")
	}
	c := &call{req: payload}
	if err := g.dispatch(method, c); err != nil {
		return nil, err
	}
	if c.Result == nil {
		return nil, nil
	}
	return json.Marshal(c.Result)
}

// warnMissingHooks 逐项告警未注入的出站通知回调（nil = 该通知静默丢弃，内核不 panic）。
func (g *Gateway) warnMissingHooks() {
	h := g.params.Hooks
	if h.OnTaskReport == nil {
		g.logf("[gateway] Hooks.OnTaskReport 未注入：异步任务完成回报将被丢弃（mcp-tasks-report 不发送）")
	}
	if h.OnMCPChanged == nil {
		g.logf("[gateway] Hooks.OnMCPChanged 未注入：目录/接入变化通知将被丢弃（mcp-gateway-changed 不发送）")
	}
	if h.OnToolsTimeout == nil {
		g.logf("[gateway] Hooks.OnToolsTimeout 未注入：工具超时待裁决事件将被丢弃（mcp-tools-timeout 不发送，任务将保持 running）")
	}
}

// notifyMCPChanged 目录/接入变化通知（单一 mcp-changed，2026-09-05 合并 tool-changed ∪
// server-status-changed）：tool/resource/skill/prompt/mcp-server 任一变化（注册/注销/
// 接入/状态/重载）触发；fire-and-forget（发送方不 await）。
// instanceID = 本次变化归属实例（注册/注销取请求 instance_id，接入/退出观测取 provider scope）；
// 业务 payload 的 instance_id 一律必带（61-消息一览 §0），无实例上下文时为 ""。
func (g *Gateway) notifyMCPChanged(instanceID string, payload map[string]any) {
	payload["instance_id"] = instanceID
	if g.params.Hooks.OnMCPChanged != nil {
		g.params.Hooks.OnMCPChanged(payload)
	}
}

// reportTaskDone 任务完成回报（§9.9，B1 分拆后主题 = task-report）：执行完成/失败/取消 →
// 回报 server（订阅方收敛为 server），不对前端广播任务事件——任务树/级联/状态事件由
// server 编排后广播（task-done/task-started/task-updated，21-llm-server）。
// payload 对齐 §3.9.2：{task_id, tool, state, result_summary, instance_id, session?, turn?}；
// 增补 tool_call_id（I-62：非 detached 任务未登记 gwTaskID，server 按 tool_call_id 兜底定位节点）
// 与 top_session / parent（I-90：任务树归属，供任务层在「未登记」时独立建节点；缺省为空）。
// **result_summary = 终态结果全文**（2026-09-18：`tasks/result` 方法面移除后，本通知面是该结果的
// 唯一交付通道 → 不再截断；server 据此把结果落 message 表 result 段并回填续轮）。
// 字段在锁内快照——cancel 路径由调用方 goroutine 回报，须与执行 goroutine 的终态写入互斥。
func (g *Gateway) reportTaskDone(t *ExecTask) {
	g.tm.mu.Lock()
	id, tool, state := t.ID, t.Tool, t.State
	toolCallID, owner, session, turn := t.ToolCallID, t.OwnerInstance, t.Session, t.Turn
	topSession, parent := t.TopSession, t.Parent
	summary := t.Error
	if t.Result != nil {
		for _, c := range t.Result.Content {
			if tc, ok := c.(*mcp.TextContent); ok && tc.Text != "" {
				summary = tc.Text
				break
			}
		}
	}
	g.tm.mu.Unlock()
	if g.params.Hooks.OnTaskReport == nil {
		return
	}
	g.params.Hooks.OnTaskReport(map[string]any{
		"task_id":        id,
		"tool":           tool,
		"state":          state,
		"result_summary": summary,
		"instance_id":    owner,
		"session":        session,
		"turn":           turn,
		"tool_call_id":   toolCallID,
		"top_session":    topSession,
		"parent":         parent,
	})
}

// broadcastToolsListChanged 与 broadcastServerStatus 已于 2026-09-05 合并为 notifyMCPChanged（mcp-changed）。

// ─── 方法分发 ────────────────────────────────────────────

// dispatch 分发方法调用：handler 成功写回 v.Result；失败返回 error（收集进 v.Errors）。
func (g *Gateway) dispatch(method string, v *call) error {
	switch method {
	case "tools/list":
		return g.handleToolsList(v)
	case "tools/call":
		return g.handleToolsCall(v)
	case "tools/wait":
		return g.handleToolsWait(v)
	case "servers/list":
		return g.handleServersList(v)
	case "servers/get":
		return g.handleServersGet(v)
	case "servers/register", "tools/register", "prompts/register", "resources/register":
		return g.handleRegByMethod(method, v)
	case "servers/unregister", "tools/unregister", "prompts/unregister", "resources/unregister":
		return g.handleUnregByMethod(method, v)
	case "gateway/check":
		return g.handleGatewayCheck(v)
	case "gateway/reload":
		return g.handleGatewayReload(v)
	case "prompts/list":
		return g.handlePromptsList(v)
	case "prompts/get":
		return g.handlePromptsGet(v)
	case "resources/list":
		return g.handleResourcesList(v)
	case "resources/read":
		return g.handleResourcesRead(v)
	}
	return nil
}

// handleRegByMethod 按原语分组注册（2026-09-06，取代 mcp.register 统一 kind）：
// tools/register → 注册工具；prompts/register → prompt/skill 目录资产（asset_kind 定类别，
// 缺省 prompt；25 §5/T2：agent 已撤出资产面）；resources/register → resource 资产；
// servers/register → 接入下游 server。
func (g *Gateway) handleRegByMethod(method string, v *call) error {
	var req regMsg
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	switch method {
	case "tools/register":
		return g.registerTool(v, req)
	case "prompts/register":
		kind := assetKindOf(req)
		if kind == "" {
			return methodError(-32602, "asset_kind %q 非法（want prompt|skill；agent 已撤出资产面）", req.AssetKind)
		}
		return g.registerAsset(v, req, kind)
	case "resources/register":
		return g.registerAsset(v, req, KindResource)
	case "servers/register":
		return g.registerServer(v, req)
	}
	return nil
}

// handleUnregByMethod 按原语分组注销（2026-09-06，取代 mcp.unregister 统一 kind）：
// tools/unregister {name}；prompts/unregister {name, asset_kind?}；resources/unregister {name}；
// servers/unregister {name}。
func (g *Gateway) handleUnregByMethod(method string, v *call) error {
	var req regMsg
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	switch method {
	case "tools/unregister":
		return g.unregisterTool(v, req)
	case "prompts/unregister":
		kind := assetKindOf(req)
		if kind == "" {
			return methodError(-32602, "asset_kind %q 非法（want prompt|skill；agent 已撤出资产面）", req.AssetKind)
		}
		return g.unregisterAsset(v, req, kind)
	case "resources/unregister":
		return g.unregisterAsset(v, req, KindResource)
	case "servers/unregister":
		return g.unregisterServer(v, req)
	}
	return nil
}

// assetKindOf 把 prompts/register 的资产类别（asset_kind）归一为资产目录 kind：
// prompt（缺省）/skill；非法返回空串。
//
// 25 §5/T2（2026-09-25）：**agent 已撤出资产面** —— `asset_kind=agent` 不再受理（agent 只经
// 系统提示词"注入"，不注册资产）。
func assetKindOf(req regMsg) string {
	switch req.AssetKind {
	case "", KindPrompt:
		return KindPrompt
	case KindSkill:
		return KindSkill
	}
	return ""
}

// handleServersGet 获取单个 server 视图（name/type/status/tools，3A-工具与编排）。
func (g *Gateway) handleServersGet(v *call) error {
	var req ServerReq
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	if req.Server == "" {
		return methodError(-32602, "server is required (servers/get)")
	}
	views := g.reg.serverViews(req.Server)
	if len(views) == 0 {
		return methodError(-32000, "server %s not found", req.Server)
	}
	v.Result = map[string]any{"server": views[0]}
	return nil
}

// handleGatewayCheck 健康检查（gateway 组方法，**始终注册**，2026-09-06 不再 --manage 门控；
// 取代原 manage REST /mcp/check）。回执 {ok, tools, servers}。
func (g *Gateway) handleGatewayCheck(v *call) error {
	v.Result = map[string]any{
		"ok":      true,
		"tools":   len(g.reg.allTools()),
		"servers": g.reg.serverViews(""),
	}
	return nil
}

// handleGatewayReload 刷新暴露缓存（2026-09-06 语义修正：只重拉已接入 provider 的
// tools/list 并重建路由，**不断开连接、不做 unregister+register**，动态注册的 server/tool
// 不受影响）。回执 {reloaded, refreshed, removed_tools}。
func (g *Gateway) handleGatewayReload(v *call) error {
	var req Context
	_ = v.JSON(&req)
	keys := g.reg.providerKeys()
	refreshed, removed := 0, 0
	for _, key := range keys {
		// reg:*（meta/注册工具）由注册方管理，不随重载刷新
		if strings.HasPrefix(key, "reg:") {
			continue
		}
		ps, ok := g.reg.provider(key)
		if !ok || ps.status != "connected" || ps.prov == nil {
			continue
		}
		tools, err := ps.prov.ListTools(context.Background())
		if err != nil {
			g.logf("[gateway] reload: %s list failed: %v", key, err)
			continue
		}
		// 原地替换路由（保留连接对象）：先移除旧路由再重注册同 provider
		removed += g.reg.removeProvider(key)
		if err := g.reg.registerProvider(ps, tools, g.params.NsPrefix); err != nil {
			g.logf("[gateway] reload: %s re-register failed: %v", key, err)
			continue
		}
		refreshed++
	}
	g.notifyMCPChanged(req.InstanceID, map[string]any{"kind": KindServer, "status": "reloaded"})
	g.logf("[gateway] reload done: refreshed %d providers, removed %d tools", refreshed, removed)
	v.Result = map[string]any{"reloaded": true, "refreshed": refreshed, "removed_tools": removed}
	return nil
}

// serverInfoOf 返回 provider 的 server 归属信息（挂进工具 `_meta.server`，2026-09-11
// 工具面契约变更）。providerKey = toolRoute.Provider；见 registry.serverInfoOf。
func (g *Gateway) serverInfoOf(providerKey string) map[string]any {
	return g.reg.serverInfoOf(providerKey)
}

func (g *Gateway) handleToolsList(v *call) error {
	var req ListReq
	_ = v.JSON(&req)
	// 2026-09-07 定稿：list 无参数全量（含所有 instance），每项带 scope/node——UI 按需获取并展示；
	// find/load 与 tools/call 仍按 instance 隔离（findFor/allToolsFor 保留）。
	// RB-3 ③（2026-09-22）：**按 instance 构建路径**——载荷带 instance_id（桥/客户端直取会注入）
	// → 仅返回「global ∪ 归属该 instance」；缺省（UI 全量 / llm 缓存）→ 全量路径（保留）。
	routes := g.reg.routesAll()
	if req.InstanceID != "" {
		routes = g.reg.routesFor(req.InstanceID)
	}
	tools := make([]map[string]any, 0, len(routes))
	for _, rt := range routes {
		entry := map[string]any{"name": rt.Name, "scope": rt.Scope}
		if rt.Tool != nil {
			entry["description"] = rt.Tool.Description
			entry["inputSchema"] = rt.Tool.InputSchema
			// _meta = 工具自身 meta（契约 title/category/hot/find/async/… 或网关注入的
			// hot/category）**并挂上 server 归属信息**（2026-09-11：供 UI/LLM 一眼识别
			// 工具属于哪台 server，不必再查 servers/get）。写入副本，避免污染 provider 的 meta。
			meta := map[string]any{}
			for k, v := range rt.Tool.Meta {
				meta[k] = v
			}
			if srv := g.serverInfoOf(rt.Provider); srv != nil {
				meta["server"] = srv
			}
			// 工具级异步覆盖**再应用一次**（按暴露名；覆盖 dir 节点 / 第三方工具的孤儿键，
			// I-82）：self 节点已由 mcp-server 侧按契约名应用过同值 → 此处幂等。
			if ov, ok := g.asyncOverride(rt.Name); ok {
				applyAsyncOverrideMeta(meta, ov)
			}
			if len(meta) > 0 {
				entry["_meta"] = meta
			}
		}
		if rt.Provider != "" {
			entry["node"] = g.reg.nodeOf(rt.Provider)
		}
		tools = append(tools, entry)
	}
	v.Result = map[string]any{
		"resultType": "complete",
		"tools":      tools,
		"ttlMs":      3600,
	}
	return nil
}

func (g *Gateway) handleToolsCall(v *call) error {
	var req CallReq
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	res, code, msg := g.doCall(req)
	if code != 0 {
		return methodError(code, "%s", msg)
	}
	v.Result = res
	return nil
}

// ── 执行侧控制面（2026-09-18：取代 mcp-tools-background / mcp-tasks-cancel 方法面）──
//
// 两个公开方法 = 任务层（或装配方）对 **gateway 执行池** 的进程内控制入口（不经 MQ）：
// 取消复用既有 `ep.cancel`（→ onCancel → provider.Invalidate，真实打断在飞调用）；
// 转后台复用既有 `ep.detach`（→ 原同步调用返回 pending，终态经 mcp-tasks-report 回报）。
// 层侧经 `ExecSink.CancelExec` / `ExecSink.DetachExec` 转调（见 tasks.go）；gateway 可独立运行
// （无 sink 也可直接调用本方法）。

// DetachExec 把在飞的 manual/auto 执行解绑转后台（原 `tools/background` 语义）：
// `instanceID` = 归属实例（层侧取 exec.InstanceID；空 = 旧单池语义），`idOrCall` = gateway 任务 id
// 或 LLM tool-call id。返回任务 id；未命中 / 已终态 / 已解绑 / never（options 无 detach）→ error。
// 成功即上报执行态 detached{trigger:manual}（层落 exec_json）。
func (g *Gateway) DetachExec(instanceID, idOrCall string) (string, error) {
	if idOrCall == "" {
		return "", methodError(-32602, "tool_call_id or task_id is required")
	}
	taskID, err := g.tm.detach(instanceID, idOrCall)
	if err != nil {
		return "", methodError(-32602, "%s", err.Error())
	}
	g.logf("[gateway] exec %s detached to background (ref=%s)", taskID, idOrCall)
	// 执行态上报（P3-① 上报点 ③）：手工转后台 → detached{trigger:manual}（层落 detached + exec_json 明细）
	g.tm.emitExec(instanceID, taskID, ExecPhaseDetached, map[string]any{"trigger": "manual"})
	return taskID, nil
}

// CancelExec 取消执行池中的在飞执行（原 `tasks/cancel` 语义；**含已 detached 的后台任务**）。
// `instanceID` = 归属实例（层侧取 exec.InstanceID；空 = 旧单池语义），`idOrCall` = gateway 任务 id
// 或 LLM tool-call id —— **只在该 instance 桶内定位**（跨实例任务互不可见/互不可取消，缺口 2）。
// 取消前**先问层**（P3-②：层判为不可逆终态 done/error/cancelled → 拒绝，不重复下发执行侧取消；
// 层未注入 / 未登记 → 回落池判定）。
// 返回 (true, nil) = 已取消；(false, err) = 拒绝（原因见 err）。
func (g *Gateway) CancelExec(instanceID, idOrCall string) (bool, error) {
	if idOrCall == "" {
		return false, methodError(-32602, "tool_call_id or task_id is required")
	}
	if st, ok := g.layerState(idOrCall); ok && layerImmutableTerminal(st) {
		return false, methodError(-32602, "cannot cancel task in terminal state: %s", st)
	}
	if err := g.tm.cancelRef(instanceID, idOrCall); err != nil {
		return false, methodError(-32602, "%s", err.Error())
	}
	g.logf("[gateway] exec cancelled (ref=%s instance=%s)", idOrCall, instanceID)
	return true, nil
}

// handleToolsWait 处理「等待完成」裁决（mcp-tools-wait，统一异步模型 2026-09-13）：
// **确认继续等待**——撤销 awaiting 标记，终态仍经 mcp-tasks-report 交付。载荷
// {instance_id, tool_call_id|task_id}；仅 never（options 含 wait）的待裁决任务可等待。
// 2026-11-06：doCall 到超时点已立即返回 awaiting，本方法不再负责唤醒原调用（waitCh 已删除）。
// 回执 {waiting: true, task_id}（形状不变）。
func (g *Gateway) handleToolsWait(v *call) error {
	var req struct {
		InstanceID string `json:"instance_id,omitempty"`
		ToolCallID string `json:"tool_call_id,omitempty"`
		TaskID     string `json:"task_id,omitempty"`
	}
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	id := req.TaskID
	if id == "" {
		id = req.ToolCallID
	}
	if id == "" {
		return methodError(-32602, "tool_call_id or task_id is required")
	}
	taskID, err := g.tm.wait(req.InstanceID, id)
	if err != nil {
		return methodError(-32602, "%s", err.Error())
	}
	g.logf("[gateway] exec %s: user chose wait (revoke timeout)", taskID)
	v.Result = map[string]any{"waiting": true, "task_id": taskID}
	return nil
}

// runPreHooks 执行全部已注册的前置钩子（注册方经 tools/register 的 pre_hook_subject 声明；
// 2026-09-27）。与「注册工具远程回调」（§5.4）同构：Emit 到该相对主题并 await 同一主题，
// 订阅者写回 v.Result / 返回 error。载荷 {tool, context, touch_files}（context 对齐 turn 上下文 +
// work_dir；touch_files = 该工具是否「涉及文件变动」，用户口径 2026-09-28，见 resolveTouchFiles）；
// 失败 → 返回 (错误码, 消息) → 调用方拒绝该工具调用。
//
// 2026-11-06（统一异步执行专题稿 §10.3）：本方法改在**执行池后台 goroutine** 内调用
// （doCall 调用方立即返回 pending），不再占用总线同步派发线程等待最长 PreHookTimeout；
// ctx 由执行池下发（用户取消可打断钩子），并仍以 Params.PreHookTimeout 为单次上限。
//
// **零开销**：无任何注册方声明钩子时 HasPreHooks() 为 false，调用方不进入本方法（不发消息）。
func (g *Gateway) runPreHooks(ctx context.Context, req CallReq, route *toolRoute, entry *ServerEntry) (int, string) {
	if !g.regProv.HasPreHooks() {
		return 0, ""
	}
	subjects := g.regProv.PreHookSubjects()
	if len(subjects) == 0 {
		return 0, ""
	}
	c := map[string]string{}
	if req.Session != "" {
		c["session"] = req.Session
	}
	if req.Turn != "" {
		c["turn"] = req.Turn
	}
	if req.InstanceID != "" {
		c["instance_id"] = req.InstanceID
	}
	if req.ToolCallID != "" {
		c["tool_call_id"] = req.ToolCallID
	}
	if req.TopSession != "" {
		c["top_session"] = req.TopSession
	}
	if req.Parent != "" {
		c["parent"] = req.Parent
	}
	if req.WorkDir != "" {
		c["work_dir"] = req.WorkDir
	}
	original := ""
	if route != nil {
		original = route.Original
	}
	payload := map[string]any{
		"tool":        req.Name,
		"context":     c,
		"touch_files": g.resolveTouchFiles(req.Name, original, entry),
	}
	hctx, cancel := context.WithTimeout(ctx, g.params.PreHookTimeout)
	defer cancel()
	for _, subj := range subjects {
		if _, err := g.transport.Call(hctx, Op(subj), marshal(payload)); err != nil {
			g.logf("[gateway] tool %s rejected by pre-hook %s: %v", req.Name, subj, err)
			return -32000, fmt.Sprintf("pre-hook %s rejected call: %v", subj, err)
		}
	}
	return 0, ""
}

// cancelDeliverWait 是「取消后等待终态信号」的兜底上限：ep.cancel 已置终态并 markDone（doneCh
// 立即关闭）→ 正常零等待；执行体极端不响应取消时，兜底超时后按 cancelled 交付，避免永久占用
// mq 同步派发线程。
const cancelDeliverWait = 5 * time.Second

// doCall 执行工具调用：路由 → 熔断 → async 判定（auto/always/never/manual）→ 统一任务化执行。
// 统一异步模型（2026-09-13，超时后交用户裁决；2026-11-06 超时点**立即返回 awaiting**）：
//   - always：立即后台（返回 pending），终态经 mcp-tasks-report 回报
//   - auto：**任务化启动（一次调用）**，到 async-threshold 时自动把在飞任务转后台（**不重跑**，
//     修 I-54）；提前完成则就地交付结果
//   - manual：任务化运行，到 timeout 发 mcp-tools-timeout{options:[detach,cancel]} 并**立即返回
//     awaiting**（不再阻塞等裁决）；detach = 转后台（任务层 → 进程内 `DetachExec`），
//     cancel = 取消（任务层 → `CancelExec`），wait 不适用
//   - never（第三方缺省）：任务化运行，到 timeout 发 mcp-tools-timeout{options:[wait,cancel]} 并
//     立即返回 awaiting；wait = 撤销 awaiting（tools/wait，终态仍经 report），cancel = 取消；
//     **不自动失败、不自动转后台**
//   - 配置⑤ 超时自动取消（usr `tool_async.<暴露名>.cancel_on_timeout` > 0）：manual/never 到超时点
//     时**直接取消**（不发 mcp-tools-timeout、不等用户裁决）→ 走既有取消链按执行线终止（onTaskCancel）；
//     **默认 0 = 不取消**（不配置时行为逐字节不变）；auto 语义不变（阈值命中仍转后台，不自动取消）。
//   - 声明了 pre_hook_subject 的工具：钩子 + 工具执行全在后台，doCall 立即返回 pending；
//     钩子失败 → 终态 error 经 mcp-tasks-report 交付（工具不执行）。
//
// 裁决前任务保持 running，默认无操作保持安全（不重跑/不重复调用）；超时不计熔断失败（慢 ≠ 坏）。
// 保留键 _async/_timeout 已并入同名 async/timeout（兼容别名：仍接受 _async/_timeout 透传覆盖）。
func (g *Gateway) doCall(req CallReq) (map[string]any, int, string) {
	args := map[string]any{}
	for k, v := range req.Arguments {
		args[k] = v
	}
	// 调用级覆盖（同名 async/timeout；兼容旧保留键 _async/_timeout）
	callMode := strFrom(args, "async", strFrom(args, "_async", ""))
	delete(args, "async")
	delete(args, "_async")
	callTimeout := floatFrom(args, "timeout", floatFrom(args, "_timeout", 0))
	delete(args, "timeout")
	delete(args, "_timeout")
	// 调用展示名剥离：gateway 注入的展示用参数（LLM 必填、UI/CLI 展示），不传下游工具。
	// 命名不用 purpose，避免与工具自有 purpose（如 mcp_find 的任务目标）冲突（2026-09-11）。
	// C1（2026-10-15）：在剥离**之前**取值 → 写入本次调用的 turn 上下文（req.Context.Purpose，
	// 随 withTurnContext 下发三条注入通道：进程内 ctx / 域工具 payload.context / 进程外 _meta）。
	// 「注入上下文」与「剥离参数」不冲突：args 仍不传下游。
	purpose := strFrom(args, displayNameArg, "")
	delete(args, displayNameArg)
	if purpose != "" {
		req.Context.Purpose = purpose
	}

	// tool.before_call：装配方注入的 filter 链（fail-closed；返回 error 即不执行）。
	g.hookMu.RLock()
	before := g.beforeToolCall
	g.hookMu.RUnlock()
	if before != nil {
		newArgs, ferr := before(req.Name, args)
		if ferr != nil {
			return nil, -32603, ferr.Error()
		}
		if newArgs != nil {
			args = newArgs
		}
	}

	// scoped 路由：请求 instance 命中归属注册（遮蔽 global）；回退 global
	route, ok := g.reg.findFor(req.Name, req.InstanceID)
	if !ok {
		return nil, -32602, fmt.Sprintf("unknown tool %q", req.Name)
	}
	ps, ok := g.reg.provider(route.Provider)
	if !ok {
		return nil, -32602, "provider not found"
	}
	allowed, isProbe := ps.cb.allow()
	if !allowed {
		return nil, -32601, fmt.Sprintf("server %s unavailable (circuit open)", route.Provider)
	}
	// allow() 已放行 → 本调用须以熔断器收尾（cancel/success/failure，C-18/C-32）。正常路径由下方
	// run 闭包异步收尾（spawn/start 成功 = run 必执行）；若在把 run 交付执行池之前**早退**
	//（pre-hook 失败 / start·spawn 失败），则无人收尾 → 试探调用 probing 恒真 → 该 provider 永久
	// fail-closed。用 defer 兜底：仅在未交付（settled=false）时归还试探标志（非试探 no-op）。
	settled := false
	defer func() {
		if !settled {
			ps.cb.cancel(isProbe)
		}
	}()

	// 前置打点钩子（2026-09-27）：注册方（如 history 插件）经 tools/register 的可选字段
	// pre_hook_subject 声明 → 在执行**任意**工具前先向该相对主题发一次请求；钩子失败（返回
	// error）→ 拒绝该工具调用（工具不执行），LLM 可见工具失败并可重试。
	// 2026-11-06（统一异步执行专题稿 §10.3）：钩子改在**执行池后台 goroutine** 内串行执行，
	// doCall 立即返回 pending（不再同步等 PreHookTimeout）——结果/失败经 mcp-tasks-report 交付。
	// **无钩子声明时零开销**：只做一次原子计数判定，不进入任何异步分支、不发消息。
	hasPreHooks := g.regProv.HasPreHooks()

	// 契约默认 async 族（工具 _meta；调用级覆盖 + Params.AsyncMode 全局覆盖）
	def := toolAsyncMeta(route)
	explicitNever := def.mode == "never" // 契约显式 never：调用级不可覆盖
	mode := def.mode
	// 第三方（Origin != builtin）缺省 never：**软缺省**——工具契约未显式声明 async 时生效，
	// 调用级 async / 全局 AsyncMode 仍可覆盖（区别于契约显式 never 的锁死）。
	if softNeverDefault(route, ps.entry) {
		mode = "never"
	}
	// 工具级异步覆盖（usr `tool_async`，按**暴露名**从 gateway 侧统一施加，I-82）：
	// 覆盖 dir 节点 / 第三方工具（mcp-server 侧只按契约名覆盖 self 节点，二者不重叠）。
	// 语义（用户口径，同 mcp-server applyToolAsyncOverride）：调用级 > 本覆盖 > 契约 _meta > 软缺省；
	// 本覆盖属用户显式意图 → 解除 softNeverDefault 与契约显式 never 的锁死。
	// 阈值：显式设置即采用（含 **0/-1 = 无阈值**）；未设置 → 回落契约/超时点。
	thrSet, thrS := def.thrSet, def.thr
	cancelOnTimeout := 0 // ⑤ 超时自动取消秒数（>0 生效；0 = 不取消，用户口径 2026-10-07）
	if ov, ok := g.asyncOverride(req.Name); ok {
		if ov.Mode != "" {
			mode = ov.Mode
			explicitNever = false
		}
		if ov.ThresholdSet || ov.Threshold > 0 {
			thrS = float64(ov.Threshold)
			thrSet = true
		}
		if ov.CancelOnTimeoutSet || ov.CancelOnTimeout > 0 {
			cancelOnTimeout = ov.CancelOnTimeout
		}
	}
	if g.params.AsyncMode != "" {
		mode = g.params.AsyncMode // 全局覆盖（CLI 传 "never" 强制同步）
	}
	switch strings.ToLower(callMode) {
	case "auto", "always", "never", "manual":
		mode = strings.ToLower(callMode)
	case "true", "1":
		mode = "always"
	case "false", "0":
		mode = "auto"
	}
	// INBOX（2026-10-17）：显式 `async=always` 允许覆盖契约的 `never`（否则插话前提不成立）；
	// 其余调用级模式仍不得覆盖契约显式 never（保持原锁死语义）。
	if explicitNever && strings.ToLower(callMode) != "always" {
		mode = "never" // 契约显式 never：除显式 always 外，调用级不可覆盖
	}
	switch mode {
	case "auto", "always", "never", "manual":
	default:
		mode = "auto"
	}

	// 有效超时（秒）：**工具 `_meta.timeout` 显式「无上限」（0 / -1）绝对优先、不可被覆盖** ——
	// 该调用**永不设超时点**（不发 `mcp-tools-timeout`，阻塞至完成或用户取消），调用级 / server 级 /
	// 全局均不得覆盖（用户口径 2026-09-27：「无上限」必须是绝对的；第三方工具若声明了也覆盖改不了）。
	// 其余情形维持既有优先级链：调用级(`>0`) > server 级(`entry.TimeoutSec>0`) > 工具 `_meta.timeout`(`>0`) > 全局。
	timeoutSec := g.params.CallTimeout.Seconds()
	if def.timeoutSet {
		timeoutSec = def.timeout
	}
	if !(def.timeoutSet && def.timeout <= 0) {
		if ps.entry != nil && ps.entry.TimeoutSec > 0 {
			timeoutSec = float64(ps.entry.TimeoutSec)
		}
		if callTimeout > 0 {
			timeoutSec = callTimeout
		}
	}
	// 阈值（秒）：显式声明（含 0/-1 = 无阈值）优先；未声明 → 回落有效超时。
	thresholdSec := timeoutSec
	if thrSet {
		thresholdSec = thrS
	}

	execCtx := context.Background()
	execCtx = withTurnContext(execCtx, req.Context)
	// L6.3/L7/L8：本次调用的 call_id（LLM tool-call id 优先，否则 gateway 自增）——同一标识
	// 用作 per-call 池键、取消定位（CancelCall）与 progressToken（下游 progress 精确路由）。
	callID := strings.TrimSpace(req.ToolCallID)
	if callID == "" {
		callID = fmt.Sprintf("call-%06d", g.callSeq.Add(1))
	}
	execCtx = withCallID(execCtx, callID)
	run := func(ctx2 context.Context) (*mcp.CallToolResult, error) {
		// 前置钩子（若声明）：在后台执行 goroutine 内串行调用；失败 = 工具不执行（真实失败，
		// 经 mcp-tasks-report state=error 交付）。钩子失败不计熔断失败，但须复位试探标志
		//（allow() 已放行 → 本调用仍须以 cancel/failure/success 之一收尾）。
		if hasPreHooks {
			if _, msg := g.runPreHooks(ctx2, req, route, ps.entry); msg != "" {
				ps.cb.cancel(isProbe)
				return nil, fmt.Errorf("%s", msg)
			}
		}
		res, err := ps.prov.Call(ctx2, route.Original, args)
		if ctx2.Err() == context.Canceled {
			// 用户取消：不计熔断失败；仅试探调用复位 half-open 单飞标志（C-18），
			// 普通调用被取消不得复位 probing（否则打破单飞，C-32）。
			ps.cb.cancel(isProbe)
			return nil, ctx2.Err()
		}
		if err != nil {
			ps.cb.failure()
			return nil, err
		}
		if res.IsError {
			ps.cb.failure()
			return res, nil
		}
		ps.cb.success()
		return res, nil
	}
	spec := taskSpec{
		tool: req.Name, instanceID: req.InstanceID, session: req.Session,
		turn: req.Turn, workDir: req.WorkDir, toolCallID: req.ToolCallID,
		topSession: req.TopSession, parent: req.Parent, // I-90：任务树归属随回报回传
		providerKey: route.Provider, callID: callID,
	}

	// 阈值 / 超时点（秒）：auto = 转后台阈值，其余 = 超时点（随 started 上报，供层记 exec_json）。
	// limit <= 0（显式 0/-1 = 无上限）→ **不设点**：永远等，用户可随时取消。
	limit := timeoutSec
	if mode == "auto" {
		limit = thresholdSec
	}

	// 前置钩子（声明了 pre_hook_subject）：**先建任务、立即返回 pending**，钩子与工具执行
	// 全在后台（2026-11-06，统一异步执行专题稿 §10.3）。此处不进入超时裁决分支：调用方已按
	// 「已转异步」处理，用户可随时经 CancelExec 取消；钩子失败 → 终态 error 经 report 交付。
	// 无钩子声明 → 不进本分支（行为与引入前逐字节等价）。
	if hasPreHooks {
		spec.allowDetach = true                  // 已在后台：DetachExec 幂等无害
		t, err := g.tm.start(execCtx, spec, run) // start = asyncReport 恒 true
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true
		g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "threshold_s": limit, "pre_hook": true})
		return pendingResult(t.ID), 0, ""
	}

	switch mode {
	case "always":
		spec.allowDetach = true // 已在后台：DetachExec 为幂等无害操作（保持既有宽容语义）
		t, err := g.tm.start(execCtx, spec, run)
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true // run 已交付执行池（异步收尾熔断器）
		// 执行态上报（P3-① 上报点 ①）：启动 → started（层落 running + exec_json）
		g.tm.emitExec(req.InstanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "threshold_s": limit})
		return pendingResult(t.ID), 0, ""
	default: // auto / manual / never：任务化启动（一次调用），到超时点按模式裁决
		spec.allowDetach = mode != "never"
		spec.allowWait = mode == "never"
		t, err := g.tm.spawn(execCtx, spec, run)
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true // run 已交付执行池（异步收尾熔断器）
		// 执行态上报（P3-① 上报点 ①）：启动 → started（层落 running + exec_json）
		g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "threshold_s": limit})
		// 无上限（工具 `_meta.timeout` 或 usr threshold 显式 0/-1）：不设超时/阈值点，
		// 等待完成或用户取消（never/manual 不再发裁决；auto 无阈值则阻塞）。用户可经任务面板取消。
		if limit <= 0 {
			select {
			case <-t.doneCh: // 完成或已被取消 → 就地交付
				return g.tm.manualResult(t), 0, ""
			case <-t.detachCh: // 用户经 UI 转后台 → pending
				g.logf("[gateway] tool %s detached to background (exec %s)", req.Name, t.ID)
				g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseDetached, map[string]any{"trigger": "manual"})
				return pendingResult(t.ID), 0, ""
			}
		}
		// 单次调用的超时裁决外壳（统一异步专题稿 §4 / §10.4）：taskx 负责「到点」，
		// 域层只裁决到点后的动作；成功优先由外壳保证（结果先到 → 直接交付真实结果）。
		waitDur := time.Duration(limit * float64(time.Second))
		decisions, stopArbiter := runTimeoutArbiter(execCtx, taskx.SystemTimer(),
			func(ctx context.Context, job *taskx.Job[callDelivery]) (callDelivery, error) {
				job.Arm(waitDur)
				select {
				case <-t.doneCh: // 提前完成（或已被取消）→ 就地交付
					return callDelivery{result: g.tm.manualResult(t)}, nil
				case <-t.detachCh: // DetachExec（manual）/ auto 自动转后台 → pending
					g.logf("[gateway] tool %s detached to background (exec %s)", req.Name, t.ID)
					g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseDetached, map[string]any{"trigger": "manual"})
					return callDelivery{result: pendingResult(t.ID)}, nil
				case <-ctx.Done():
					return callDelivery{}, ctx.Err()
				}
			},
			func() timeoutDecision { return g.timeoutVerdict(t, mode, limit, cancelOnTimeout) })
		defer stopArbiter()
		d := <-decisions
		return d.result, d.code, d.errMsg
	}
}

// timeoutVerdict 是超时点的域层裁决（原 doCall 的 timer.C 分支；语义逐条不变）：
//   - auto：在飞任务转后台（不重跑）→ pending；
//   - manual/never + cancel_on_timeout>0：直接取消（不等用户裁决）→ 终态结果；
//   - manual/never：原子进入 awaiting（终态 > 解绑 > awaiting）→ 立即返回 awaiting。
func (g *Gateway) timeoutVerdict(t *ExecTask, mode string, limit float64, cancelOnTimeout int) timeoutDecision {
	detach := func() timeoutDecision {
		return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: pendingResult(t.ID)}}
	}
	terminal := func() timeoutDecision {
		return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: g.tm.manualResult(t)}}
	}
	if mode == "auto" {
		// auto：把在飞任务转后台（**不重跑**），结果经 mcp-tasks-report 回报
		if derr := g.tm.autoDetach(t); derr == nil {
			g.logf("[gateway] tool %s reached threshold %v, exec %s moved to background", t.Tool, limit, t.ID)
			// 执行态上报（P3-① 上报点 ②）：阈值命中自动转后台 → detached{trigger:auto, threshold_s}
			g.tm.emitExec(t.OwnerInstance, t.ID, ExecPhaseDetached, map[string]any{"trigger": "auto", "threshold_s": limit})
			return detach()
		}
		// 竞态：恰在阈值处已终态/已解绑 → 走对应交付（避免无锁读状态；两通道必有一个已关闭）。
		select {
		case <-t.doneCh:
			return terminal()
		case <-t.detachCh:
			// 与主 detach 分支保持一致：补执行态上报（detached）+ 日志，避免该竞态路径静默
			//（缺上报会让任务层漏记 detached，前端/exec_json 与其它 detach 路径不一致）。
			g.logf("[gateway] tool %s detached to background (exec %s)", t.Tool, t.ID)
			g.tm.emitExec(t.OwnerInstance, t.ID, ExecPhaseDetached, map[string]any{"trigger": "manual"})
			return detach()
		default:
			// 不可达（autoDetach 仅在终态/已解绑时失败）；保守交付终态快照，避免调用方悬挂。
			return terminal()
		}
	}
	// manual / never：配置⑤「超时自动取消」（cancel_on_timeout > 0）→ **不等用户裁决**，
	// 直接取消该任务（定义即「无人工介入」）——走既有取消链（tm.cancelRef → t.cancel 送 ctx
	// → onTaskCancel 按执行线终止）。auto 语义不变（阈值命中仍转后台，不自动取消）。
	if cancelOnTimeout > 0 {
		if cerr := g.tm.cancelRef(t.OwnerInstance, t.ID); cerr != nil {
			g.logf("[gateway] tool %s cancel_on_timeout: cancel %s failed: %v", t.Tool, t.ID, cerr)
		} else {
			g.logf("[gateway] tool %s reached timeout %v → auto-cancelled (exec %s)", t.Tool, limit, t.ID)
		}
		// 取消已置终态（cancel 内 markDone → doneCh 立即关闭）→ 正常零等待；兜底超时防
		// 执行体不响应取消时永久占用调用方，超时按 cancelled 交付。
		ctimer := time.NewTimer(cancelDeliverWait)
		defer ctimer.Stop()
		select {
		case <-t.doneCh:
		case <-ctimer.C:
			g.logf("[gateway] tool %s cancel wait timed out, deliver as cancelled (exec %s)", t.Tool, t.ID)
		}
		return terminal()
	}
	// manual / never：进入「待用户裁决」——**立即返回 awaiting**（2026-11-06，统一异步
	// 执行专题稿 §10.4：不再阻塞等用户裁决；execCtx = Background，调用方 ctx 也无法打断）。
	// 复核顺序「终态 > 已解绑 > awaiting」在 ep.mu 内原子完成：
	//   已终态 → 就地交付真实结果（成功优先）；已解绑 → pending（DetachExec 已上报）；
	//   否则置 awaiting（asyncReport=true）+ 发 mcp-tools-timeout 后返回 awaiting。
	options := []string{"wait", "cancel"}
	if mode == "manual" {
		options = []string{"detach", "cancel"}
	}
	switch g.tm.enterAwaitingDecision(t, limit, options) {
	case "terminal": // 到点同刻已完成/已取消 → 交付真实终态（不覆盖）
		return terminal()
	case "detached": // 到点同刻已转后台 → pending（detached 执行态已由 DetachExec 上报）
		g.logf("[gateway] tool %s already detached at timeout (exec %s)", t.Tool, t.ID)
		return detach()
	}
	// 执行态上报（P3-① 上报点 ④）：超时待用户裁决 → awaiting（层落 awaiting + exec_json 明细）
	g.tm.emitExec(t.OwnerInstance, t.ID, ExecPhaseAwaiting, map[string]any{
		"mode": mode, "timeout_s": limit, "options": options,
	})
	g.emitToolsTimeout(t, limit, options)
	return timeoutDecision{verdict: taskx.Detach, delivery: callDelivery{result: awaitingResult(t.ID, limit, options)}}
}

// emitToolsTimeout 发「到达超时、待用户裁决」下行事件（mcp-tools-timeout，fire-and-forget）：
// 载荷 {instance_id, tool_call_id, task_id, tool, reason:"timeout", timeout_s, options}。
func (g *Gateway) emitToolsTimeout(t *ExecTask, timeoutSec float64, options []string) {
	g.logf("[gateway] tool %s timeout %vs → awaiting user decision (exec %s, options=%v)", t.Tool, timeoutSec, t.ID, options)
	if g.params.Hooks.OnToolsTimeout == nil {
		return
	}
	g.params.Hooks.OnToolsTimeout(map[string]any{
		"instance_id":  t.OwnerInstance,
		"tool_call_id": t.ToolCallID,
		"task_id":      t.ID,
		"tool":         t.Tool,
		"reason":       "timeout",
		"timeout_s":    timeoutSec,
		"options":      options,
	})
}

// onTaskCancel 取消任务后置钩子：按 provider 的**执行线**下达终止动作（决策 42 §2 (241)），
// 使取消真实打断在飞调用（含已 detached 的后台任务）：
//   - spawned（stdio ⑥ / http·自持 ⑦ / sse·自持 ⑨）→ `Terminate` = kill + respawn（强语义）；
//   - 纯远程（http·remote ⑧ / sse·remote ⑩）→ 仅断请求（「尽力」，不能杀对端进程）；
//   - in-memory（① / ②③④ / ⑤）→ 协作式 no-op（取消已由执行池 `t.cancel()` 经 ctx 送达执行体）。
//
// 重建失败 → 发 mcp-gateway-changed{kind:server, name, status:"failed", reason}（I-58：
// 让取消触发的 respawn 失败可见；instance_id 按触发实例，无归属空串）；成功不发（状态本就
// connected，避免噪音）。
//
// 2026-09-19（实例隔离第一批，缺口 1）：取消仅作用于该任务的 **(instance, workdir)** 连接槽
// （`Terminate` 内部走 `InvalidateScoped`）→ 同 workdir 其他 instance 的连接与在飞调用
// 不再被连带打断；provider 未实现隔离维度（内存/注册型）/ 无隔离槽 → 回落全量
// （与引入前行为等价）。
func (g *Gateway) onTaskCancel(t *ExecTask) {
	// 关停短路：Stop 已置 stopped → 不再作废/重建（否则会在 Close 之后 respawn 出无人观测的孤儿进程，
	// 「重建失败」分支还会误发 failed 通知 / error 执行态）。
	if g.isStopped() {
		return
	}
	if t.ProviderKey == "" {
		return
	}
	ps, ok := g.reg.provider(t.ProviderKey)
	if !ok || ps.prov == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// L7 取消阶梯：provider 支持按调用取消（CallCanceller = proxyProvider）且有 call_id →
	// 走 CancelCall（L0 协议取消 → L1 宽限 grace_ms → L2 关连接 → L3 杀进程树），
	// 同槽其他在飞调用按 cascade-report 连带终止（任务层置 slot_killed 错误摘要）。
	if cc, ok := ps.prov.(CallCanceller); ok && t.CallID != "" {
		rep, cerr := cc.CancelCall(ctx, t.CallID, 0) // grace=0 → 用 provider 配置（grace_ms，缺省 2000）
		if len(rep.Cascaded) > 0 {
			n := g.tm.cancelCascade(t.CallID, rep.Cascaded)
			g.logf("[gateway] provider %s: cancel %s cascade-aborted %d exec(s) on same slot: %v", t.ProviderKey, t.CallID, n, rep.Cascaded)
		}
		if cerr != nil {
			g.logf("[gateway] provider %s: cancel call %s failed: %v（graceful=%v conn_closed=%v killed=%v）",
				t.ProviderKey, t.CallID, cerr, rep.Graceful, rep.ConnClosed, rep.Killed)
		}
		return
	}
	rebuilt, err := ps.prov.Terminate(ctx, t.OwnerInstance, t.WorkDir)
	if err != nil {
		name := t.ProviderKey
		if ps.entry != nil && ps.entry.ID != "" {
			name = ps.entry.ID
		}
		// 注册表状态同步置 failed：否则叠加本轮 monitorSpawned 的 SpawnedSelf() 短路（空槽不再观测）
		// 会残留 connected（幽灵）——servers/list 仍显示在线，与「重建失败」通知自相矛盾。
		g.reg.setStatus(t.ProviderKey, "failed")
		g.notifyMCPChanged(t.OwnerInstance, map[string]any{
			"kind": KindServer, "name": name, "status": "failed", "reason": err.Error(),
		})
		g.logf("[gateway] provider %s respawn after cancel failed: %v", t.ProviderKey, err)
		// 执行态上报（P3-① 上报点 ⑤-异常）：取消后 respawn 失败 → error{message}（不含堆栈）;
		// 层侧状态单调（cancelled 不可逆）下该态变更会被拒绝并记日志，仅作异常留痕。
		g.tm.emitExecError(t.OwnerInstance, t.ID, err.Error(), map[string]any{"stage": "cancel-respawn"})
		return
	}
	_ = rebuilt
}

// softNeverDefault 判定第三方缺省 never：来源非 builtin（Origin != builtin）且工具契约
// **未显式声明** async。软缺省可被调用级 async / Params.AsyncMode 覆盖。
func softNeverDefault(route *toolRoute, entry *ServerEntry) bool {
	if entry != nil && entry.IsBuiltin() {
		return false
	}
	if route == nil || route.Tool == nil || route.Tool.Meta == nil {
		return true
	}
	if v, ok := route.Tool.Meta["async"].(string); ok && v != "" {
		return false
	}
	return true
}

// asyncDefaults 是路由工具 `_meta` 的 async 默认族（async / async-threshold / timeout）。
// timeoutSet / thrSet = 对应键是否**显式声明**（区分「显式 0/-1 = 无上限」与「未设置 = 回落」）。
type asyncDefaults struct {
	mode       string
	timeout    float64
	timeoutSet bool
	thr        float64
	thrSet     bool
}

// toolAsyncMeta 取路由工具 _meta 的 async 默认族。
func toolAsyncMeta(route *toolRoute) asyncDefaults {
	d := asyncDefaults{mode: "auto"}
	if route == nil || route.Tool == nil || route.Tool.Meta == nil {
		return d
	}
	m := route.Tool.Meta
	if v, ok := m["async"].(string); ok && v != "" {
		d.mode = v
	}
	if v, ok := m["async-threshold"].(float64); ok {
		d.thr = v
		d.thrSet = true
	}
	if v, ok := m["timeout"].(float64); ok {
		d.timeout = v
		d.timeoutSet = true
	}
	return d
}

func strFrom(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	if b, ok := m[key].(bool); ok && def == "" {
		if b {
			return "true"
		}
		return "false"
	}
	return def
}

func floatFrom(m map[string]any, key string, def float64) float64 {
	if v, ok := m[key].(float64); ok {
		return v
	}
	return def
}

// pendingResult 构造转异步 pending 返回。
func pendingResult(taskID string) map[string]any {
	return map[string]any{
		"content": []mcp.Content{&mcp.TextContent{Text: "任务已转后台执行"}},
		"structuredContent": map[string]any{
			"status":  "pending",
			"task_id": taskID,
		},
	}
}

// awaitingResult 构造 manual/never 到达超时点后的**立即返回**（2026-11-06，统一异步执行
// 专题稿 §10.4：不再阻塞等用户裁决）。structuredContent 字段只增不改（61 §5.2 形状冻结）：
// {status:"awaiting", task_id, reason:"timeout", timeout_s, options}；不置 isError（非失败）。
// 后续裁决（wait/detach/cancel）与终态结果均作为独立事件 / mcp-tasks-report 交付。
func awaitingResult(taskID string, timeoutSec float64, options []string) map[string]any {
	return map[string]any{
		"content": []mcp.Content{&mcp.TextContent{Text: "任务等待用户裁决"}},
		"structuredContent": map[string]any{
			"status":    "awaiting",
			"task_id":   taskID,
			"reason":    "timeout",
			"timeout_s": timeoutSec,
			"options":   options,
		},
	}
}

// callResultMap 把下游 CallToolResult 转为方法结果 map（写回 v.Result）。
func callResultMap(res *mcp.CallToolResult) map[string]any {
	m := map[string]any{"resultType": "complete"}
	if len(res.Content) > 0 {
		m["content"] = res.Content
	}
	if res.StructuredContent != nil {
		m["structuredContent"] = res.StructuredContent
	}
	if res.IsError {
		m["isError"] = true
	}
	return m
}

// toolErrorResult 工具级错误（isError:true，非协议错误）。
func toolErrorResult(msg string) map[string]any {
	return map[string]any{
		"resultType": "complete",
		"content":    []mcp.Content{&mcp.TextContent{Text: msg}},
		"isError":    true,
	}
}

// manualResultMap 取 manual 任务终态结果（同步交付用：未解绑时）
//   - done → 工具结果（callResultMap）
//   - error/cancelled → isError 结果；cancelled 另附 structuredContent.status=cancelled
//     （I-62：供 server 同步返回路径把任务节点落 cancelled 而非 done，不靠文本判定）
func manualResultMap(t *ExecTask) map[string]any {
	switch t.State {
	case "error", "cancelled":
		msg := t.Error
		if msg == "" {
			msg = "task " + t.State
		}
		m := toolErrorResult(msg)
		if t.State == "cancelled" {
			m["structuredContent"] = map[string]any{"status": "cancelled", "task_id": t.ID}
		}
		return m
	default:
		if t.Result != nil {
			return callResultMap(t.Result)
		}
		return toolErrorResult("task finished without result")
	}
}

// taskStatusMap 构造执行池状态快照（gateway 侧视图；控制面方法面已移除，保留供内部/测试诊断用）。
func taskStatusMap(t *ExecTask) map[string]any {
	m := map[string]any{
		"task_id": t.ID, "tool": t.Tool, "state": t.State,
		"created_at": t.CreatedAt, "instance_id": t.OwnerInstance,
	}
	if !t.StartedAt.IsZero() {
		m["started_at"] = t.StartedAt
	}
	if !t.DoneAt.IsZero() {
		m["done_at"] = t.DoneAt
	}
	if t.Error != "" {
		m["error"] = t.Error
	}
	// 「超时待用户裁决」态（I-57）：仅 awaiting 时输出，供前端切会话/刷新后恢复裁决条；
	// 裁决（wait/detach/cancel）或终态后已清除 → 不输出。options 与 mcp-tools-timeout 事件一致。
	if t.awaiting {
		m["awaiting"] = map[string]any{
			"reason":    "timeout",
			"timeout_s": t.awaitingTimeoutS,
			"options":   t.awaitingOptions,
		}
	}
	return m
}

func (g *Gateway) handleServersList(v *call) error {
	var req ServerReq
	_ = v.JSON(&req)
	v.Result = map[string]any{"servers": g.reg.serverViews(req.Server)}
	return nil
}

// regServerSpec 是 kind=server 的进程规格（register 载荷 mcp_server，可选）——
// 带 runtime = spawned（网关拉起 + 连接 + 生命周期；stop = unregister）；
// 无 runtime 仅 url = proxied（连接已运行 server）。规格字段与 servers.list 对齐。
type regServerSpec struct {
	Runtime     string            `json:"runtime,omitempty"` // 可执行/解释器（单个 token；spawned）
	Args        []string          `json:"args,omitempty"`    // 启动参数（逐个 exec 参数，不做 shell/引号解析）
	URL         string            `json:"url,omitempty"`
	Transport   string            `json:"transport,omitempty"` // stdio/http/sse（缺省：url→http，仅 runtime→stdio）
	Description string            `json:"description,omitempty"`
	Category    string            `json:"category,omitempty"`
	Namespace   string            `json:"namespace,omitempty"`
	Env         []string          `json:"env,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Cwd         string            `json:"cwd,omitempty"`
	HotTools    []string          `json:"hot_tools,omitempty"`
	TimeoutSec  int               `json:"timeout,omitempty"`
	Isolate     *bool             `json:"isolate,omitempty"` // 按 workdir 隔离连接；缺省（null）= 按 transport 推断：stdio→true / http|sse→false
	// 池化配置（L6；键名与 servers.list / ServerEntry 一致）。
	PoolKey       string `json:"pool_key,omitempty"`       // shared（缺省）| call
	PoolSize      int    `json:"pool_size,omitempty"`      // 每池键连接槽数（缺省 1）
	MaxConcurrent int    `json:"max_concurrent,omitempty"` // 每键实例上限（缺省 5；且 ≤ Params.MaxTasks）
	GraceMs       int    `json:"grace_ms,omitempty"`       // 取消阶梯 L1 宽限期（毫秒，缺省 2000）
	KillPolicy    string `json:"kill_policy,omitempty"`    // 固定 cascade-report
	// Sandbox/SandboxDirs：沙箱（仅 stdio 的 spawn 下发；nil/未设置 = 不隔离）。
	// 与 Isolate 独立、互不替代（语义见 ServerEntry.Sandbox）。
	Sandbox     *bool         `json:"sandbox,omitempty"`
	SandboxDirs []SandboxRule `json:"sandbox_dirs,omitempty"`
	Origin      string        `json:"origin,omitempty"` // 来源：builtin/user；缺省 user（安全默认）
}

// regMsg 是 mcp.register / mcp.unregister 统一载荷（61-消息一览 §5.1.1，2026-09-05 定稿；
// 2026-09-05 方法面 promise 化：无 req_id，响应经同主题 v.Result）。
// kind 缺省 = server；tool/agent/prompt/skill/resource 见各分支。
type regMsg struct {
	InstanceID     string            `json:"instance_id,omitempty"`
	Kind           string            `json:"kind,omitempty"` // server(缺省)/tool/agent/prompt/skill/resource
	Name           string            `json:"name"`
	Dir            string            `json:"dir,omitempty"`              // kind=server：**已移除**（GATEWAY-2 L5）；携带时明确报错，须改用 mcp_server{runtime,args,transport=stdio}
	URL            string            `json:"url,omitempty"`              // kind=server（顶层兼容：proxied）
	Transport      string            `json:"transport,omitempty"`        // kind=server（顶层兼容）
	Namespace      string            `json:"namespace,omitempty"`        // kind=server
	Aliases        map[string]string `json:"aliases,omitempty"`          // kind=server：原语名 → 暴露名（alias 优先于 namespace 前缀）
	ServerSpec     *regServerSpec    `json:"mcp_server,omitempty"`       // kind=server：进程规格（runtime→spawned）
	Description    string            `json:"description,omitempty"`      // kind=tool/asset
	Node           string            `json:"node,omitempty"`             // kind=asset：来源节点名（缺省 "server"）
	Schema         string            `json:"schema,omitempty"`           // kind=tool（JSON Schema 文本）
	HandlerSubject string            `json:"handler_subject,omitempty"`  // kind=tool 远程回调主题
	PreHookSubject string            `json:"pre_hook_subject,omitempty"` // kind=tool 可选：前置钩子主题（执行任意工具前同步调用；失败即拒绝该调用）
	Owner          string            `json:"owner,omitempty"`            // kind=tool
	Hot            bool              `json:"hot,omitempty"`              // kind=tool
	Category       string            `json:"category,omitempty"`         // kind=tool（_meta.category 元分类）
	Async          string            `json:"async,omitempty"`            // kind=tool（_meta.async；auto 不显式透出）
	AsyncThreshold float64           `json:"async_threshold,omitempty"`  // kind=tool（_meta.async-threshold，秒）
	Timeout        *float64          `json:"timeout,omitempty"`          // kind=tool（_meta.timeout，秒；**指针区分「未设置」与「0/-1 = 无上限」**）
	AssetKind      string            `json:"asset_kind,omitempty"`       // prompts/register 资产类别：prompt|skill（缺省 prompt；2026-09-06；25 §5/T2：agent 已撤）
	Scope          string            `json:"scope,omitempty"`            // 注册归属域（2026-09-06）：缺省/"global" = 全局；instance id（uuid）= instance 级
	URI            string            `json:"uri,omitempty"`              // kind=resource
	MIMEType       string            `json:"mimetype,omitempty"`         // kind=resource
	Path           string            `json:"path,omitempty"`             // kind=asset：运行时内容来源路径（RB-4 ①；有则内容按需读盘，与 content 二选一）
	Content        string            `json:"content,omitempty"`          // kind=asset（无 path 时驻留；内嵌资产兼容兜底）
	Arguments      json.RawMessage   `json:"arguments,omitempty"`        // kind=asset（原文透传）
	Origin         string            `json:"origin,omitempty"`           // kind=server：来源 builtin|user（缺省 user）；仅 builtin 注入 _meta 内部上下文
}

func (g *Gateway) registerServer(v *call, req regMsg) error {
	if req.Name == "" {
		return methodError(-32602, "name required (kind=server)")
	}
	scope := normalizeScope(req.Scope)
	// dir 类型节点（本地契约根）已随 L5 纯化移除：capability 目录改由装配方以普通
	// stdio 下游（core-mcp-server --stdio --root <dir>）经 mcp_server 规格登记。
	if req.Dir != "" {
		return methodError(-32602, "dir server 已移除（GATEWAY-2 L5）：请以 mcp_server{runtime,args,transport=stdio} 登记目录节点")
	}
	// 合并规格：顶层 url/transport/namespace 兼容旧载荷；mcp_server 承载完整进程规格。
	entry := &ServerEntry{
		ID: req.Name, Name: req.Name, Transport: req.Transport,
		Namespace: req.Namespace, Enabled: true, Aliases: map[string]string{},
		Scope: scope,
	}
	// 来源标注：顶层 origin 优先，其次 mcp_server.origin；缺省/未知 → user（安全默认）。
	// 仅 Origin=builtin（本仓自有/内置）才向其注入 _meta 内部上下文。
	origin := req.Origin
	if origin == "" && req.ServerSpec != nil {
		origin = req.ServerSpec.Origin
	}
	entry.Origin = normalizeOrigin(origin)
	if len(req.Aliases) > 0 {
		entry.Aliases = req.Aliases
	}
	if s := req.ServerSpec; s != nil {
		entry.Runtime = s.Runtime
		entry.Args = s.Args
		entry.Description = s.Description
		entry.Category = s.Category
		entry.Env = s.Env
		entry.Headers = s.Headers
		entry.Cwd = s.Cwd
		entry.HotTools = s.HotTools
		entry.TimeoutSec = s.TimeoutSec
		entry.Isolate = s.Isolate // nil = 按 transport 推断（stdio→true）
		entry.PoolKey = s.PoolKey
		entry.PoolSize = s.PoolSize
		entry.MaxConcurrent = s.MaxConcurrent
		entry.GraceMs = s.GraceMs
		entry.KillPolicy = s.KillPolicy
		entry.Sandbox = s.Sandbox // nil/未设置 = 不隔离（默认兼容）；仅 stdio 的 spawn 生效
		entry.SandboxDirs = s.SandboxDirs
		if req.URL == "" {
			entry.URL = s.URL
		}
		if req.Transport == "" {
			entry.Transport = s.Transport
		}
		if req.Namespace == "" {
			entry.Namespace = s.Namespace
		}
	}
	if entry.URL == "" {
		entry.URL = req.URL
	}
	if entry.Transport == "" {
		entry.Transport = req.Transport
	}
	if entry.Namespace == "" {
		entry.Namespace = req.Namespace
	}
	if entry.URL == "" && entry.Runtime == "" {
		return methodError(-32602, "name/runtime or url required (kind=server): proxied 需 url，spawned 需 mcp_server.runtime")
	}
	// register = start：同名 connected/connecting → 拒绝（先 unregister 再 register = restart 编排）；
	// failed 残留（启动失败留状态）→ 清理后重连。冲突按 (scope, name)：不同 instance 可同名并存
	for _, key := range []string{provKey("spawned", scope, req.Name), provKey("proxied", scope, req.Name)} {
		if ps, ok := g.reg.provider(key); ok {
			if ps.status == "connected" || ps.status == "connecting" {
				return methodError(-32000, "server %s already registered (%s)；stop 先 unregister", req.Name, ps.status)
			}
			_ = ps.prov.Close()
			g.reg.removeProvider(key)
		}
	}
	if err := g.connectServer(context.Background(), *entry); err != nil {
		return methodError(-32000, "%s", err.Error())
	}
	g.logf("[gateway] server registered: %s", req.Name)
	v.Result = map[string]any{"registered": true, "kind": KindServer, "name": req.Name}
	return nil
}

func (g *Gateway) registerTool(v *call, req regMsg) error {
	if req.Name == "" {
		return methodError(-32602, "name is required (kind=tool)")
	}
	scope := normalizeScope(req.Scope)
	var schema map[string]any
	if req.Schema != "" {
		_ = json.Unmarshal([]byte(req.Schema), &schema)
	}
	norm, err := normalizeInputSchema(req.Name, schema)
	if err != nil {
		return methodError(-32602, "%s", err.Error())
	}
	t := &mcp.Tool{Name: req.Name, Description: req.Description, InputSchema: norm}
	// 工具 `_meta`（契约透出；字段命名对齐 mcp-server buildTool：async 为 auto/空时不显式透出，
	// async-threshold 仅 >0 透出；**timeout 键显式声明即透出，含 0/-1 = 无上限**——靠 `*float64`
	// 区分「未设置」与「显式 0/-1」）。注册载荷可含 category/async/async_threshold/timeout
	// （域工具经 llm-server tools/register 携带契约 [meta]，见 domainmcp.go registerDomainTools）。
	if req.Hot || req.Category != "" || req.Async != "" || req.AsyncThreshold > 0 || req.Timeout != nil {
		if t.Meta == nil {
			t.Meta = mcp.Meta{}
		}
		t.Meta["hot"] = req.Hot
		if req.Category != "" {
			t.Meta["category"] = req.Category
		}
		if req.Async != "" && req.Async != "auto" {
			t.Meta["async"] = req.Async
		}
		if req.AsyncThreshold > 0 {
			t.Meta["async-threshold"] = req.AsyncThreshold
		}
		if req.Timeout != nil {
			t.Meta["timeout"] = *req.Timeout
		}
	}
	owner := req.Owner
	if owner == "" {
		owner = "server"
	}
	rt := &registeredTool{
		Tool:           t,
		HandlerSubject: req.HandlerSubject,
		PreHookSubject: req.PreHookSubject,
		Owner:          owner,
		Scope:          scope,
	}
	if err := g.regProv.RegisterTool(rt); err != nil {
		return methodError(-32000, "%s", err.Error())
	}
	// 注册工具直接以提供方身份参与路由（L5：不再 AddTool 注入 self 能力源）：
	// 刷新工具表 → 暴露名 = applyPrefix(<entry.ID=self>, 原名) = **原名**（P0a 2026-10-29）。
	if err := g.refreshRegistered(); err != nil {
		g.regProv.UnregisterTool(scope, req.Name)
		return methodError(-32000, "tool %q register failed: %s", req.Name, err.Error())
	}
	g.notifyMCPChanged(req.InstanceID, map[string]any{"kind": KindTool, "name": req.Name})
	g.logf("[gateway] tool registered: %s (owner=%s, scope=%q)", req.Name, owner, scope)
	v.Result = map[string]any{"registered": true, "kind": KindTool, "name": req.Name}
	return nil
}

func (g *Gateway) registerAsset(v *call, req regMsg, kind string) error {
	if req.Name == "" {
		return methodError(-32602, "name is required (kind=%s)", kind)
	}
	a := &catalogAsset{
		Kind: kind, Name: req.Name, Description: req.Description,
		URI: req.URI, MIMEType: req.MIMEType, Path: req.Path, Content: req.Content,
		Arguments: req.Arguments,
		Scope:     normalizeScope(req.Scope),
		Node:      req.Node,
	}
	if a.Node == "" {
		a.Node = "server" // 动态注册来源缺省 = server（域注册）
	}
	if err := g.reg.putAsset(a); err != nil {
		return methodError(-32000, "%s", err.Error())
	}
	g.notifyMCPChanged(req.InstanceID, map[string]any{"kind": kind, "name": req.Name})
	g.logf("[gateway] asset registered: %s/%s", kind, req.Name)
	v.Result = map[string]any{"registered": true, "kind": kind, "name": req.Name}
	return nil
}

func (g *Gateway) unregisterServer(v *call, req regMsg) error {
	if req.Name == "" {
		return methodError(-32602, "name is required (kind=server)")
	}
	scope := normalizeScope(req.Scope)
	removed := 0
	spawned := false
	for _, key := range []string{provKey("spawned", scope, req.Name), provKey("proxied", scope, req.Name)} {
		if ps, ok := g.reg.provider(key); ok {
			if strings.HasPrefix(key, "spawned:") {
				spawned = true
			}
			_ = ps.prov.Close() // spawned：kill 自持子进程（closing 置位 → 退出观测静默）
			removed += g.reg.removeProvider(key)
		}
	}
	// unregister = stop：spawned 停进程发 stopped；proxied 断连接保持 unregistered
	status := "unregistered"
	if spawned {
		status = "stopped"
	}
	g.notifyMCPChanged(req.InstanceID, map[string]any{"kind": KindServer, "name": req.Name, "status": status})
	g.logf("[gateway] server unregistered: %s (removed %d tools)", req.Name, removed)
	v.Result = map[string]any{
		"unregistered": true, "kind": KindServer, "name": req.Name, "removed_tools": removed,
	}
	return nil
}

func (g *Gateway) unregisterTool(v *call, req regMsg) error {
	if req.Name == "" {
		return methodError(-32602, "name is required (kind=tool)")
	}
	scope := normalizeScope(req.Scope)
	g.regProv.UnregisterTool(scope, req.Name)
	if err := g.refreshRegistered(); err != nil {
		g.logf("[gateway] tool unregister refresh: %v", err)
	}
	g.notifyMCPChanged(req.InstanceID, map[string]any{"kind": KindTool, "name": req.Name})
	g.logf("[gateway] tool unregistered: %s (scope=%q)", req.Name, scope)
	v.Result = map[string]any{"unregistered": true, "kind": KindTool, "name": req.Name}
	return nil
}

func (g *Gateway) unregisterAsset(v *call, req regMsg, kind string) error {
	g.reg.delAssetFor(normalizeScope(req.Scope), kind, req.Name)
	g.notifyMCPChanged(req.InstanceID, map[string]any{"kind": kind, "name": req.Name})
	g.logf("[gateway] asset unregistered: %s/%s", kind, req.Name)
	v.Result = map[string]any{"unregistered": true, "kind": kind, "name": req.Name}
	return nil
}

// ─── prompts / resources 原语面 ───
//
// L5（2026-10-21）：原「经 self + dir 节点实时拉取」实现已删除 —— gateway 不再持有能力源，
// 原语面改为遍历已接入下游 provider 的 list/get/read（见 primitives.go）。

// handlePromptsGet / handleResourcesList / handleResourcesRead 与 handlePromptsList 同处
// primitives.go（下游 provider 原语聚合）。

// ─── 下游接入 ────────────────────────────────────────────

// connectServer 接入一个 server（proxied/spawned）：建 client → spawn+就绪(spawned) →
// 握手 → tools/list → 注册。spawned 连上后挂退出观测（意外退出 → failed 通知 + 清缓存）。
func (g *Gateway) connectServer(ctx context.Context, e ServerEntry) error {
	// 读取时迁移：旧 usr `mcps[].sandbox=true`（经 entry.Sandbox 透传，已废弃为开关来源）
	// 并入 tool_sandbox.mcps，使既有配置在新模型下仍生效（新写入一律走 tool_sandbox.mcps）。
	if e.Sandbox != nil && *e.Sandbox {
		g.mergeLegacySandboxMCP(e.SandboxName())
	}
	prov, err := newProxyProvider(&e, g.params.CallTimeout, g.params.MaxTasks, g.logf, g.sandboxOnEntry,
		NotifyHandlers{Progress: g.params.ProgressHandler, Elicit: g.params.ElicitHandler})
	if err != nil {
		return err
	}
	// C3：可写白名单实时查询（宿主注入）→ `_meta.chonkpilot.sandbox` 随每次 tools/call 下发。
	prov.sandboxDirs = g.sandboxDirsForWorkDir
	scope := normalizeScope(e.Scope)
	key := provKey("proxied", scope, e.ID)
	if e.Runtime != "" {
		key = provKey("spawned", scope, e.ID)
	}
	ps := &providerState{
		key:    key,
		entry:  &e,
		prov:   prov,
		status: "connecting",
		cb:     newBreaker(g.params.CBThreshold, g.params.CBCooldown, e.CBDisabled),
		scope:  scope,
	}
	// 先登记（连接失败也可见状态，servers/list 可查、可 reload）
	g.reg.registerFailed(ps)
	if e.Runtime != "" {
		g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": e.ID, "status": "starting"})
	}
	// spawned（含本地 http/sse）引导 + 握手可更久，放宽到 30s；纯 proxied 15s
	connectTimeout := 15 * time.Second
	if e.Runtime != "" {
		connectTimeout = 30 * time.Second
	}
	ctx2, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	fail := func(err error) error {
		_ = prov.Close() // spawned：kill 子进程，避免孤儿
		g.reg.setStatus(key, "failed")
		g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": e.ID, "status": "failed", "reason": err.Error()})
		return err
	}
	if err := prov.connect(ctx2); err != nil {
		return fail(err)
	}
	tools, err := prov.ListTools(ctx2)
	if err != nil {
		return fail(err)
	}
	if err := g.reg.registerProvider(ps, tools, g.params.NsPrefix); err != nil {
		return fail(err)
	}
	g.reg.setStatus(key, "connected")
	g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": e.ID, "status": "connected"})
	g.logf("[gateway] server %s connected: %d tools", key, len(tools))
	// spawned http/sse（网关自持子进程）：挂退出观测——意外退出自动清缓存 + failed 通知
	if e.Runtime != "" && prov.SpawnedSelf() {
		go g.monitorSpawned(e.ID, key, prov)
	}
	return nil
}

// monitorSpawned 观测自持 spawned 子进程（spawned http/sse）：循环观测；
// 意外退出一律重建进程 + 重连 + 重注册工具 + 发 connected（统一异步模型：取消/重建恒
// kill + respawn，2026-09-13；不再按 restart 策略分支）。
//
// crash-loop 退避（C-34）：进程存活 < 5s 视为快速重启并计数，按次数指数退避（1s、2s、…上限 60s）
// 后再重建，避免崩溃循环造成通知风暴；存活 > 5min 稳定运行清零计数；连续快速重启达 5 次 →
// 判定 failed、停止自动重建（与下方重建失败分支同一 failed 口径）。
// WaitExit 为缓冲通道（cap 1），退避 sleep 期间的新退出事件不丢、不阻塞 closer。
//
// 网关主动 Close（Stop/unregister）或 Invalidate 重建期间已置 closing → 静默返回。
func (g *Gateway) monitorSpawned(name, key string, prov *proxyProvider) {
	const (
		quickLiveAge    = 5 * time.Second  // 存活低于该时长视为快速重启
		stableResetAge  = 5 * time.Minute  // 稳定运行超该时长清零快速重启计数
		rebuildBackoff  = 1 * time.Second  // 退避基数（1s << (n-1)）
		maxBackoff      = 60 * time.Second // 退避上限
		maxQuickRestart = 5                // 连续快速重启上限，达到即 failed 并停止自动重建
	)
	// lastStart 记当前子进程起点：本 goroutine 在 connect 成功后立即启动，取此刻近似进程起点。
	lastStart := time.Now()
	quickRestarts := 0
	for {
		// 共享槽已无自持进程（如 Invalidate 失败回落空槽）：无进程可观测 → 退出观测，避免把
		// 「空槽 WaitExit 立即返回的 nil」误判为意外退出而多一次假重建（provider 暂不可用，
		// 恢复经 reload / unregister+register；failed 通知已由触发方 onTaskCancel 发）。
		// 单次 shared.Load() 同时取「是否自持」与退出通道（spawned=false → 不参与观测），
		// 消除 SpawnedSelf() 与 WaitExit() 两次独立 Load 之间的窄竞态（期间重建换槽会多一次假重建）。
		exitCh, gen, spawned := prov.WaitExit()
		if !spawned {
			return
		}
		err := <-exitCh
		g.mu.Lock()
		stopped := g.stopped
		g.mu.Unlock()
		if stopped {
			return
		}
		// 代际判定（先于 closing 快照，C-52 修复）：捕获代际 ≠ 当前共享槽代际 = 该槽已被重建路径
		//（Invalidate，如取消 → Terminate → kill+respawn）主动替换 → 本次退出属预期、已被认领，
		// 不得误判为「意外退出」而冗余 kill+respawn（否则 Invalidate 复位 closing 与退出观测存在
		// 时序竞态：退出事件晚于 closing 复位到达即被误判）。仍等待重建窗口结束后继续观测新进程。
		if prov.shared.Load().gen != gen {
			if !g.waitSpawnedRebuild(prov) {
				return
			}
			ps, ok := g.reg.provider(key)
			if !ok || ps.status != "connected" {
				return
			}
			lastStart = time.Now() // 重建后的新进程起点 → 不计快速重启
			continue
		}
		// 代际未变：仍可能是「重建进行中、尚未替换槽」的窗口（closing 已置位）→ 等待复位后继续观测
		// 新进程；仅 Close（Stop/unregister，stopCh 关闭）路径才真正退出观测（C-37；
		// 否则新进程无人观测 → 再崩不再自动重建 → 状态幽灵 connected）。
		if prov.closing.Load() {
			if !g.waitSpawnedRebuild(prov) {
				return
			}
			ps, ok := g.reg.provider(key)
			if !ok || ps.status != "connected" {
				return
			}
			lastStart = time.Now() // 重建后的新进程起点 → 不计快速重启
			continue
		}
		ps, ok := g.reg.provider(key)
		if !ok || ps.status != "connected" {
			return // 已被停/移除（非退出观测触发）
		}
		scope := ps.scope
		// crash-loop 退避判定（按本次存活时长）
		lived := time.Since(lastStart)
		if lived >= stableResetAge {
			quickRestarts = 0
		}
		if lived < quickLiveAge {
			quickRestarts++
			if quickRestarts >= maxQuickRestart {
				// 连续快速重启达上限：判 failed，停止自动重建（同重建失败分支口径）
				_ = prov.Close()
				g.reg.removeProvider(key)
				g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": name, "status": "failed", "reason": "crash-loop: consecutive quick restarts"})
				g.logf("[gateway] spawned server %s crash-loop (%d quick restarts), removed, auto-rebuild stopped", name, quickRestarts)
				return
			}
			backoff := rebuildBackoff << (quickRestarts - 1)
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			g.logf("[gateway] spawned server %s exited quickly (lived %v), backoff %v before rebuild", name, lived.Truncate(time.Millisecond), backoff)
			time.Sleep(backoff)
			// 退避后复查：期间可能已 Stop/unregister/移除 → 静默退出；若正处于 Invalidate
			// 重建窗口（closing）→ 同主循环口径等待复位后继续观测新进程（C-37）。
			g.mu.Lock()
			stopped = g.stopped
			g.mu.Unlock()
			if stopped {
				return
			}
			// 退避期间亦按代际判定（同主循环口径）：已被重建路径认领或仍在重建窗口 → 不重复重建。
			if prov.shared.Load().gen != gen || prov.closing.Load() {
				if !g.waitSpawnedRebuild(prov) {
					return
				}
				ps2, ok2 := g.reg.provider(key)
				if !ok2 || ps2.status != "connected" {
					return
				}
				lastStart = time.Now()
				continue
			}
			if _, ok := g.reg.provider(key); !ok {
				return
			}
		}
		lastStart = time.Now() // 重建后的新进程起点
		// 意外退出：恒重建 + 重注册（继续观测新进程）
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, ierr := prov.Invalidate(ctx)
		var tools []*mcp.Tool
		if ierr == nil {
			tools, ierr = prov.ListTools(ctx)
		}
		cancel()
		if ierr != nil {
			_ = prov.Close()
			removed := g.reg.removeProvider(key)
			g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": name, "status": "failed", "reason": ierr.Error()})
			g.logf("[gateway] spawned server %s rebuild failed, removed %d tools: %v", name, removed, ierr)
			return
		}
		g.reg.removeProvider(key)
		if rerr := g.reg.registerProvider(ps, tools, g.params.NsPrefix); rerr != nil {
			_ = prov.Close() // 与上分支一致：重建后注册失败 → 关子进程，避免孤儿（C-06）
			g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": name, "status": "failed", "reason": rerr.Error()})
			g.logf("[gateway] spawned server %s re-register failed: %v", name, rerr)
			return
		}
		g.reg.setStatus(key, "connected")
		g.notifyMCPChanged(scope, map[string]any{"kind": KindServer, "name": name, "status": "connected"})
		g.logf("[gateway] spawned server %s restarted after exit (%v)", name, err)
	}
}

// waitSpawnedRebuild 等待 Invalidate 重建窗口结束（closing 复位），报告是否应继续观测 spawned 进程。
// 返回 true = 重建已完成且 provider 仍在注册中（调用方继续观测新进程）；false = 观测应终止
// （网关 Stop / provider 已 Close（stopCh 关闭）/ 等待兜底超时）。
//
// 2026-11-06（统一异步执行专题稿 §10.1）：**删除 20ms→500ms 轮询**——改为等待共享槽状态
// 广播（sharedChanged：Invalidate/rebuildShared 复位 closing 后 broadcastShared）、provider
// stopCh 与单个 90s 兜底 timer。醒来后重查 closing，仍为 true → 重新取通道（防「取通道」与
// 「广播」之间的漏唤醒）。无 time.Sleep / 无 ticker。
func (g *Gateway) waitSpawnedRebuild(prov *proxyProvider) bool {
	deadline := time.NewTimer(90 * time.Second)
	defer deadline.Stop()
	for {
		if g.isStopped() || prov.closed() {
			return false
		}
		if !prov.closing.Load() {
			return true
		}
		ch := prov.sharedChanged()
		// 取到通道后重查：避免「取通道」与「closing 复位 + 广播」之间的漏唤醒。
		if !prov.closing.Load() {
			return true
		}
		select {
		case <-ch: // closing 已复位 / 共享槽已换代 → 回到循环重查
		case <-prov.stopCh: // provider Close（Stop/unregister）→ 停止观测
			return false
		case <-deadline.C: // 90s 兜底防挂死（正常情况下复位必广播）
			return false
		}
	}
}
