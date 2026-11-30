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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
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
	// AsyncMode 全局工具异步模式覆盖（"" = 使用工具 meta 默认 auto；四档：sync 仅同步 /
	// async 仅异步 / auto 自动异步 / manual 手动异步）。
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
	// 参与路由（暴露名 = 原名），注册/注销后经 refreshRegistered 刷新。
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
	s := llmtypes.TaskState(state)
	// interrupted 是「进程重启遗留、可重试」的终态（任务层允许重试）→ 不算不可逆终态。
	return s != llmtypes.TaskStateInterrupted && llmtypes.TaskStateTerminal(s)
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
// **原子替换**当前注册工具表的全部路由（先构建新路由，失败保留旧路由）。
// **按各工具自身归属域注册**（D-48，2026-10-31）——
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
	return g.reg.replaceProvider(g.regPS, tools, "", func(t *mcp.Tool) string {
		return scopeOf[t]
	})
}

// Stop 优雅退出：置 stopped/退订（停收新请求）→ 执行池收口（取消全部在飞执行，抑制回报）
// → 关闭全部 provider（终止 spawned/proxied 下游）。上游 Bus 归调用方所有，不在本方法关闭。
//
// 执行池收口（tm.close）最多等 ctx：到点未退出的任务计入未收口数量，但 **provider 仍会全部
// 关闭**（不半途放弃）→ 返回明确 error。provider.Close 持各自 rebuildMu，既串行化
// 「Close vs Invalidate/rebuildShared」竞态，又保证 Stop 之后不再 respawn 孤儿进程。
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

	// 执行池收口：取消全部在飞执行（不调用 onDone/onCancel → 不制造「停止后完成」），
	// 最多等到 ctx；返回仍未收口的数量。
	remaining, cancelErr := g.tm.close(ctx)

	// spawned/proxied 下游收尾（Close 终止 stdio 子进程 / kill 自持进程）。Close 内部持
	// rebuildMu → 与取消路径的 Invalidate/rebuildShared 串行，不会在 Stop 后重建出新进程。
	// providerKeys() 取注册表快照（持锁），避免直接 range g.reg.order 与并发
	// registerProvider/removeProvider 构成 data race（C-41）。
	for _, key := range g.reg.providerKeys() {
		if ps, ok := g.reg.provider(key); ok {
			if err := ps.prov.Close(); err != nil {
				g.logf("[gateway] provider %s close: %v", key, err)
			}
		}
	}
	if cancelErr != nil {
		return fmt.Errorf("gateway: stop timed out (providers closed, %d exec(s) outstanding): %w", remaining, cancelErr)
	}
	if ctx != nil && ctx.Err() != nil {
		return fmt.Errorf("gateway: stop timed out during provider close (providers closed, %d exec(s) outstanding): %w", remaining, ctx.Err())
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
	"tools/list", "tools/call",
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
	if err := g.dispatch(ctx, method, c); err != nil {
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
// **完整结果形状**（P0）：另带 resultType / content（完整数组）/ structuredContent / isError，
// 与同步交付（callResultMap）一致——不再只取首段 text 丢结构化结果。
// 字段在锁内快照——cancel 路径由调用方 goroutine 回报，须与执行 goroutine 的终态写入互斥。
func (g *Gateway) reportTaskDone(t *ExecTask) {
	g.tm.mu.Lock()
	id, tool, state := t.ID, t.Tool, t.State
	toolCallID, owner, session, turn := t.ToolCallID, t.OwnerInstance, t.Session, t.Turn
	topSession, parent := t.TopSession, t.Parent
	summary := t.Error
	var content []mcp.Content
	var structured any
	isError := false
	hasResult := t.Result != nil
	if t.Result != nil {
		if n := len(t.Result.Content); n > 0 {
			content = append(content, t.Result.Content...)
		}
		structured = t.Result.StructuredContent
		isError = t.Result.IsError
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
	payload := map[string]any{
		"task_id":        id,
		"tool":           tool,
		"state":          string(state),
		"result_summary": summary,
		"instance_id":    owner,
		"session":        session,
		"turn":           turn,
		"tool_call_id":   toolCallID,
		"top_session":    topSession,
		"parent":         parent,
	}
	if hasResult {
		payload["resultType"] = "complete"
		if content != nil {
			payload["content"] = content
		}
		if isError {
			payload["isError"] = true
		}
	}
	if structured != nil {
		payload["structuredContent"] = structured
	}
	g.params.Hooks.OnTaskReport(payload)
}

// broadcastToolsListChanged 与 broadcastServerStatus 已于 2026-09-05 合并为 notifyMCPChanged（mcp-changed）。

// ─── 方法分发 ────────────────────────────────────────────

// dispatch 分发方法调用：handler 成功写回 v.Result；失败返回 error（收集进 v.Errors）。
// ctx 是**调用方** ctx（MQ 同步派发上下文）：只有 tools/call 用于等待窗口取消
// （Turn 级取消的权威通道是 Gateway.CancelTurn，不依赖该 ctx）。
func (g *Gateway) dispatch(ctx context.Context, method string, v *call) error {
	switch method {
	case "tools/list":
		return g.handleToolsList(v)
	case "tools/call":
		return g.handleToolsCall(ctx, v)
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
	return methodError(-32601, "method not found: %s", method)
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
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	keys := g.reg.providerKeys()
	refreshed, removed := 0, 0
	var failures []string
	// reload 会逐个重拉下游 tools/list：用**带超时的 ctx**，避免单个 provider 卡死拖住发布线程。
	reloadCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, key := range keys {
		// reg:*（meta/注册工具）由注册方管理，不随重载刷新
		if strings.HasPrefix(key, "reg:") {
			continue
		}
		ps, ok := g.reg.provider(key)
		if !ok || ps.prov == nil {
			continue
		}
		if st, ok := g.reg.statusOf(key); !ok || st != "connected" {
			continue
		}
		tools, err := ps.prov.ListTools(reloadCtx)
		if err != nil {
			// 拉取失败 → **保留旧路由**（不改动），并让失败可见（不静默 continue）。
			failures = append(failures, fmt.Sprintf("%s: list failed: %v", key, err))
			g.logf("[gateway] reload: %s list failed: %v（保留旧路由）", key, err)
			continue
		}
		// 原子替换：先构建新路由并校验冲突，成功才切换；失败保留旧路由。
		before := g.reg.providerToolCount(key)
		if err := g.reg.replaceProvider(ps, tools, g.params.NsPrefix, nil); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", key, err))
			g.logf("[gateway] reload: %s re-register failed: %v（保留旧路由）", key, err)
			continue
		}
		removed += before
		refreshed++
	}
	if len(failures) > 0 {
		return methodError(-32000, "reload failed: %s", strings.Join(failures, "; "))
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
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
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

func (g *Gateway) handleToolsCall(ctx context.Context, v *call) error {
	var req CallReq
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	res, code, msg := g.doCall(ctx, req)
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
// `instanceID` = 归属实例（层侧取 exec.InstanceID；必填），`idOrCall` = gateway 任务 id
// 或 LLM tool-call id。返回任务 id；未命中 / 已终态 / 已解绑 / sync（options 无 detach）→ error。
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
	// 执行态上报（P3-① 上报点 ③）：手工转后台 → detached{trigger:manual}（层落 detached + exec_json 明细）。
	// 等待侧（awaitThreshold 的 detachCh 分支）可能同刻观察同一解绑 → 占用上报权去重，只发一次。
	if g.tm.claimDetachReportByID(instanceID, taskID) {
		g.tm.emitExec(instanceID, taskID, ExecPhaseDetached, map[string]any{"trigger": "manual"})
	}
	return taskID, nil
}

// CancelExec 取消执行池中的在飞执行（原 `tasks/cancel` 语义；**含已 detached 的后台任务**）。
// `instanceID` = 归属实例（层侧取 exec.InstanceID；空 = 旧单池语义），`idOrCall` = gateway 任务 id
// 或 LLM tool-call id —— **只在该 instance 桶内定位**（跨实例任务互不可见/互不可取消，缺口 2）。
// 取消前**先问层**（P3-②：层判为不可逆终态 done/error/cancelled → 拒绝，不重复下发执行侧取消；
// 层未注入 / 未登记 → 回落池判定）：引用先归一为 gw exec id（层只认该 id），再查层。
// 返回 (true, nil) = 已取消；(false, err) = 拒绝（原因见 err）。
func (g *Gateway) CancelExec(instanceID, idOrCall string) (bool, error) {
	if idOrCall == "" {
		return false, methodError(-32602, "tool_call_id or task_id is required")
	}
	// 归一（tool_call_id / 实际 base#n / 裸 exec id）→ 层权威只接受 gw exec id。
	gwID := g.tm.execIDFor(instanceID, idOrCall)
	if gwID == "" {
		return false, methodError(-32602, "task %s not found", idOrCall)
	}
	if st, ok := g.layerState(gwID); ok && layerImmutableTerminal(st) {
		return false, methodError(-32602, "cannot cancel task in terminal state: %s", st)
	}
	if err := g.tm.cancelRef(instanceID, gwID); err != nil {
		return false, methodError(-32602, "%s", err.Error())
	}
	g.logf("[gateway] exec cancelled (ref=%s exec=%s instance=%s)", idOrCall, gwID, instanceID)
	return true, nil
}

// CancelTurn 取消某 (instance, turn) 的全部在飞 gateway 工具执行（第 1 条：turn 取消 + Stop 收口）。
// sync/async/auto/manual **一律**取消，**包括已 detached 的后台任务**——turn 取消是
// 权威通道，不因任务已转后台而遗漏。turnID 为空 → (0, nil)（无 turn 可取消，不报错）。
//
// 每个候选先归一为 gw exec id，再查层权威状态：层已终态 → 跳过（层权威，不重复取消）；
// 层未注入/未登记（ok=false）→ 使用 gateway 自身视图取消。
// 返回本次真正从非终态转为 cancelled 的数量。终态迁移与 cancel ctx 同步完成，onDone 回报与
// provider 取消阶梯在后台串行执行（总预算 5s），故本方法不阻塞发布线程（UI 不会被阶梯卡住）。
// instanceID 为空 = 跨全部 instance 桶匹配（turn 可能由多实例共享）。
func (g *Gateway) CancelTurn(instanceID, turnID string) (int, error) {
	if turnID == "" {
		return 0, nil
	}
	refs := g.tm.activeRefsForTurn(instanceID, turnID)
	keep := refs[:0]
	skipped := 0
	for _, ref := range refs {
		if st, ok := g.layerState(ref.id); ok && layerImmutableTerminal(st) {
			skipped++
			continue
		}
		keep = append(keep, ref)
	}
	n := g.tm.cancelRefs(keep)
	if n > 0 || skipped > 0 {
		g.logf("[gateway] turn cancelled (instance=%s turn=%s): %d exec(s) cancelled, %d skipped (layer terminal)", instanceID, turnID, n, skipped)
	}
	return n, nil
}

// hasPreHooks 合并两处前置钩子声明：kind=tool（registeredProvider）与 server 级（registry）。
func (g *Gateway) hasPreHooks() bool { return g.regProv.HasPreHooks() || g.reg.HasPreHooks() }

// preHookSubjectsFor 返回**本次工具调用**适用的前置钩子主题（去重、稳定序）。
//
// 作用域语义（2026-11-29）：
//   - server 级声明默认 **self**：仅该 server 名下工具的调用触发（避免无关 server 的工具被连累）；
//   - server 级声明显式 `pre_hook_scope: "global"`：**全工具面**生效（文件历史「执行任何工具前
//     打点」必须覆盖其它 server 的写文件工具，故 history 声明 global）；
//   - kind=tool（tools/register）：仅该工具自身声明的主题。
//
// 修复前是「任一注册方声明钩子 → 对任意工具执行全部钩子」，且**声明常在**（插件静态注册）→
// 所有工具调用被强制转 pending（e2e 大面积失败）。现在：hook 只在真正需要时存在（history 仅在
// 启用 + git 时登记 MCP），global 由声明方显式选择。
func (g *Gateway) preHookSubjectsFor(route *toolRoute) []string {
	if !g.hasPreHooks() || route == nil {
		return nil
	}
	var (
		out  []string
		seen = map[string]struct{}{}
	)
	add := func(subj string) {
		subj = strings.TrimSpace(subj)
		if subj == "" {
			return
		}
		if _, dup := seen[subj]; dup {
			return
		}
		seen[subj] = struct{}{}
		out = append(out, subj)
	}
	// 全局作用域的 server 钩子：对任何工具调用生效。
	for _, subj := range g.reg.GlobalPreHookSubjects() {
		add(subj)
	}
	if route.Provider == g.regKey {
		// 注册工具：按「工具自身声明」收窄。
		add(g.regProv.PreHookSubjectFor(route.Scope, route.Original))
	} else if ps, ok := g.reg.provider(route.Provider); ok && ps.entry != nil {
		// 下游 server（proxied / spawned）：self 作用域时仅该 server 的工具（global 已在上面计入）。
		if !strings.EqualFold(strings.TrimSpace(ps.entry.PreHookScope), "global") {
			add(ps.entry.PreHookSubject)
		}
	}
	sort.Strings(out)
	return out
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
func (g *Gateway) runPreHooks(ctx context.Context, req CallReq, route *toolRoute, entry *ServerEntry, subjects []string) (int, string) {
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
		"touch_files": g.resolveTouchFiles(req.Name, original, entry, route),
	}
	hctx, cancel := context.WithTimeout(ctx, g.params.PreHookTimeout)
	defer cancel()
	body, merr := marshal(payload)
	if merr != nil {
		return -32603, fmt.Sprintf("pre-hook payload encode failed: %v", merr)
	}
	for _, subj := range subjects {
		if _, err := g.transport.Call(hctx, Op(subj), body); err != nil {
			g.logf("[gateway] tool %s rejected by pre-hook %s: %v", req.Name, subj, err)
			return -32000, fmt.Sprintf("pre-hook %s rejected call: %v", subj, err)
		}
	}
	return 0, ""
}

// callProvider 调用 provider 执行工具：支持 CallWithID 的 provider 把实际登记 call_id 经
// onRegistered 回写（取消定位 / progressToken 共用）；其余保持既有 Call 签名（零破坏）。
func (g *Gateway) callProvider(ctx context.Context, prov Provider, tool string, args map[string]any, onRegistered func(string)) (*mcp.CallToolResult, error) {
	if cwp, ok := prov.(CallWithIDProvider); ok {
		res, _, err := cwp.CallWithID(ctx, tool, args, onRegistered)
		return res, err
	}
	return prov.Call(ctx, tool, args)
}

// doCall 执行工具调用：路由 → 熔断 → 工具配置（四模式）判定 → 统一任务化执行。
// 四模式（2026-11-14 重构；转异步阈值仅 auto/manual 有意义，执行硬上限 >0 到时取消/终止）：
//   - sync（仅同步）：任务化启动后阻塞等待结果；执行硬上限 >0 到时取消并返回超时错误（-32000）；
//     无硬上限 / <=0 → 一直等待（用户可取消）。
//   - async（仅异步）：启动后立即返回 pending；执行硬上限 >0 到时取消任务（终态经 report）。
//   - auto（自动异步）：到转异步阈值自动把在飞任务转后台（**不重跑**）→ pending；
//     执行硬上限先到则取消（调用方收到超时错误）；阈值 <=0 = 不设点（一直等待）。
//   - manual（手动异步）：到转异步阈值发 mcp-tools-timeout{options:[detach,cancel]}，
//     **继续同步等待**（不提前返回）；detach = 转后台，cancel = 取消；执行硬上限先到则取消。
//   - 声明了 pre_hook_subject 的工具：钩子 + 工具执行全在后台，doCall 立即返回 pending；
//     钩子失败 → 终态 error 经 mcp-tasks-report 交付（工具不执行）。
//
// 成功优先：计时器到点与任务终态同刻时，交真实结果（不覆盖为超时/转后台）。
// 任务保持 running，默认无操作保持安全（不重跑/不重复调用）；超时不计熔断失败（慢 ≠ 坏）。
// 调用级 async/timeout 仍是最高优先级覆盖（policy_lock 除外）。
// 旧 on_timeout / cancel_on_timeout 字段与 legacy awaiting/cancel 分支已删除（不兼容旧语义）。
func (g *Gateway) doCall(ctx context.Context, req CallReq) (map[string]any, int, string) {
	// 入口即已取消（调用方在派发前放弃）：不 spawn、不建任务，直接返回 cancelled 语义结果。
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return cancelledCallResult(err.Error()), 0, ""
		}
	}
	args := map[string]any{}
	for k, v := range req.Arguments {
		args[k] = v
	}
	// 调用级覆盖（仅 async / timeout）。
	// 旧保留键 `_async` / `_timeout` 已退役：**不读取、不剥离** —— 视作普通工具参数原样
	// 透传给下游（若下游 schema 拒绝未知参数，调用会以工具错误返回；这是预期语义，不是 gateway 兼容层）。
	callMode := strFrom(args, "async", "")
	delete(args, "async")
	callTimeout := floatFrom(args, "timeout", 0)
	delete(args, "timeout")
	// 调用展示名剥离：gateway 注入的展示用参数（LLM 必填、UI/CLI 展示），不传下游工具。
	// 唯一命名 = display_name（tool_call_display_name）；旧 purpose 已作废。
	displayName := strFrom(args, displayNameArg, "")
	delete(args, displayNameArg)
	if displayName != "" {
		req.Context.DisplayName = displayName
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
	route, ok := g.reg.findFor(req.Name, req.InstanceID, req.WorkDir)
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
	// 前置钩子按**本次工具所属 server/工具**收窄（B7：只对声明方生效；无声明零开销）。
	hookSubjects := g.preHookSubjectsFor(route)
	hasPreHooks := len(hookSubjects) > 0

	// 契约策略（_meta）：async / async-threshold / timeout / policy_lock + usr `tool_async` 覆盖。
	// 四模式（2026-11-14）：sync 仅同步 / async 仅异步 / auto 自动异步 / manual 手动异步。
	// 优先级（低→高）：md → 全局 CLI（AsyncMode）→ 界面 tool_async → 调用级显式；
	// policy_lock=true（ask_user / task_status 等例外）时锁死为 md 值，界面/CLI/调用级均不可覆盖。
	def := toolAsyncMeta(route)
	policyLock := def.policyLock

	// 1) 模式。
	mode := def.mode
	if !policyLock && g.params.AsyncMode != "" {
		mode = normalizeToolMode(g.params.AsyncMode)
	}
	if ov, ok := g.asyncOverride(req.Name); ok && !policyLock && ov.Mode != "" {
		mode = normalizeToolMode(ov.Mode)
	}
	if !policyLock {
		switch strings.ToLower(callMode) {
		case "auto", "manual", "sync", "async":
			mode = normalizeToolMode(callMode)
		case "true", "1":
			mode = "async"
		case "false", "0":
			mode = "auto"
		}
	}
	mode = normalizeToolMode(mode)

	// 2) 转异步阈值（秒；**仅 auto/manual 有意义**）：md async-threshold → 界面 threshold；
	//    未声明 → 30s；显式 0 / -1 = 不设点（永远等待，用户可取消）。
	thresholdSec := float64(defaultAsyncThreshold)
	if def.thrSet {
		thresholdSec = def.thr
	}
	if ov, ok := g.asyncOverride(req.Name); ok && !policyLock && ov.ThresholdSet {
		thresholdSec = float64(ov.Threshold)
	}
	if mode != "auto" && mode != "manual" {
		thresholdSec = 0 // sync/async 无阈值（界面亦不可填写）
	}

	// 3) 执行硬上限（秒）：md timeout → 界面 hard_timeout → 调用级 timeout；
	//    **>0 到时取消/终止，<=0 / 未设置 = 不处理**（不设计时器）。
	hardLimit := 0.0
	if def.timeoutSet && def.timeout > 0 {
		hardLimit = def.timeout
	}
	if ov, ok := g.asyncOverride(req.Name); ok && !policyLock && ov.HardTimeoutSet && ov.HardTimeout > 0 {
		hardLimit = float64(ov.HardTimeout)
	}
	if !policyLock && callTimeout > 0 {
		hardLimit = callTimeout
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
	run := func(ctx2 context.Context, t *ExecTask) (*mcp.CallToolResult, error) {
		// 前置钩子（若声明）：在后台执行 goroutine 内串行调用；失败 = 工具不执行（真实失败，
		// 经 mcp-tasks-report state=error 交付）。钩子失败不计熔断失败，但须复位试探标志
		//（allow() 已放行 → 本调用仍须以 cancel/failure/success 之一收尾）。
		if hasPreHooks {
			if _, msg := g.runPreHooks(ctx2, req, route, ps.entry, hookSubjects); msg != "" {
				ps.cb.cancel(isProbe)
				return nil, fmt.Errorf("%s", msg)
			}
		}
		// call_id 实际登记 id 回写：provider 冲突加 `#n` 后，取消（CancelCall）/ progressToken /
		// ExecTask.CallID 统一使用同一实际 id（在飞期间即可定位）。
		res, err := g.callProvider(ctx2, ps.prov, route.Original, args, func(callID string) {
			g.tm.setCallID(t, callID)
		})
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

	// 执行态上报用的「点」（秒）：auto/manual = 转异步阈值；sync/async = 执行硬上限（0 = 不设点）。
	limit := thresholdSec
	if mode == "sync" || mode == "async" {
		limit = hardLimit
	}

	// 前置钩子（声明了 pre_hook_subject）：**先建任务、立即返回 pending**，钩子与工具执行
	// 全在后台（2026-11-06，统一异步执行专题稿 §10.3）。此处不进入计时分支：调用方已按
	// 「已转异步」处理，用户可随时经 CancelExec 取消；钩子失败 → 终态 error 经 report 交付。
	// 无钩子声明 → 不进本分支（行为与引入前逐字节等价）。
	if hasPreHooks {
		spec.allowDetach = true                  // 已在后台：DetachExec 幂等无害
		t, err := g.tm.start(execCtx, spec, run) // start = asyncReport 恒 true
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true
		g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "threshold_s": limit, "hard_timeout_s": hardLimit, "pre_hook": true})
		g.armHardLimit(t, hardLimit) // 后台执行同样受执行硬上限约束（>0 时）
		return pendingResult(t.ID), 0, ""
	}

	switch mode {
	case "async":
		// 仅异步：启动即返回 pending；终态经 mcp-tasks-report 交付。
		spec.allowDetach = false
		t, err := g.tm.start(execCtx, spec, run)
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true
		g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "hard_timeout_s": hardLimit})
		g.armHardLimit(t, hardLimit) // >0：到时取消（终态经 report）
		return pendingResult(t.ID), 0, ""
	case "sync":
		// 仅同步：阻塞等待结果；执行硬上限 >0 到时取消并返回超时错误（-32000）。
		spec.allowDetach = false
		t, err := g.tm.spawn(execCtx, spec, run)
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true
		g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "hard_timeout_s": hardLimit})
		hardFired := g.armHardLimit(t, hardLimit)
		d := g.awaitSync(ctx, t, hardLimit, hardFired)
		return d.result, d.code, d.errMsg
	default: // auto / manual：任务化启动（一次调用），到阈值点自动转后台 / 交用户裁决
		spec.allowDetach = true
		t, err := g.tm.spawn(execCtx, spec, run)
		if err != nil {
			return nil, -32000, err.Error()
		}
		settled = true
		g.tm.emitExec(spec.instanceID, t.ID, ExecPhaseStarted, map[string]any{"mode": mode, "threshold_s": thresholdSec, "hard_timeout_s": hardLimit})
		hardFired := g.armHardLimit(t, hardLimit)
		d := g.awaitThreshold(ctx, t, mode, thresholdSec, hardLimit, hardFired)
		return d.result, d.code, d.errMsg
	}
}

// defaultAsyncThreshold 是转异步阈值的缺省值（秒）：契约未声明 async-threshold 时的自动异步/
// 手动异步到点（spec 72 参考值）。
const defaultAsyncThreshold = 30

// armHardLimit 启动**执行硬上限**计时（>0 才计时）：到点取消任务（终态经 report 交付），并通知
// 仍在等待的调用方（fired 通道，缓冲 1；调用方已返回时通知被丢弃）。任务先完成 → 计时自动结束。
// 返回 nil = 未设硬上限（<=0 / 未设置）。
func (g *Gateway) armHardLimit(t *ExecTask, hardLimit float64) <-chan struct{} {
	if hardLimit <= 0 {
		return nil
	}
	fired := make(chan struct{}, 1)
	go func() {
		timer := time.NewTimer(time.Duration(hardLimit * float64(time.Second)))
		defer timer.Stop()
		select {
		case <-t.doneCh:
			return
		case <-timer.C:
		}
		// 成功优先：同刻已终态 → 不取消、不通知（真实结果优先）。
		select {
		case <-t.doneCh:
			return
		default:
		}
		fired <- struct{}{} // 通知等待方（缓冲 1，无接收者不阻塞）
		if err := g.tm.cancelRef(t.OwnerInstance, t.ID); err != nil {
			g.logf("[gateway] tool %s hard limit %vs: cancel %s failed: %v", t.Tool, hardLimit, t.ID, err)
			return
		}
		g.logf("[gateway] tool %s reached hard limit %vs → cancelled (exec %s)", t.Tool, hardLimit, t.ID)
	}()
	return fired
}

// callDelivery 是单次 tools/call 的最终交付（result / 结构化错误码 / 错误文案 三元组）。
// 原 timeout_arbiter.go 的 taskx 外壳已删除（2026-11-16：生产 doCall 走 awaitSync /
// awaitThreshold 直接 select，外壳仅历史测试使用）；本类型保留为生产交付形态。
type callDelivery struct {
	result map[string]any
	code   int
	errMsg string
}

// awaitSync 仅同步模式：等待任务完成；执行硬上限触发 → 返回超时错误（-32000，任务已被取消）。
// 无硬上限（fired=nil）→ 等待完成或用户取消。调用方 ctx 取消 → 取消在飞任务并返回
// cancelled 语义结果（调用方 ctx **只用于等待窗口**，不派生任务 ctx）。
func (g *Gateway) awaitSync(ctx context.Context, t *ExecTask, hardLimit float64, fired <-chan struct{}) callDelivery {
	var callerDone <-chan struct{}
	if ctx != nil {
		callerDone = ctx.Done()
	}
	select {
	case <-callerDone:
		// 成功优先：同刻已终态 → 交真实结果，不覆盖为取消。
		select {
		case <-t.doneCh:
			return callDelivery{result: g.tm.manualResult(t)}
		default:
		}
		return g.cancelWaiting(t)
	case <-t.doneCh:
		// doneCh 可能由「硬上限取消」关闭：fired 已先于取消投递 → 此时按超时错误交付；
		// 真实完成（state=done）则交结果。
		select {
		case <-fired:
			if llmtypes.TaskState(g.tm.currentState(t)) != llmtypes.TaskStateDone {
				return callDelivery{code: -32000, errMsg: fmt.Sprintf("工具执行超时（%vs）：%s", hardLimit, t.Tool)}
			}
		default:
		}
		return callDelivery{result: g.tm.manualResult(t)}
	case <-fired:
		// 成功优先：通知与终态同刻（真实完成已写入）→ 交真实结果。
		if llmtypes.TaskState(g.tm.currentState(t)) == llmtypes.TaskStateDone {
			return callDelivery{result: g.tm.manualResult(t)}
		}
		return callDelivery{code: -32000, errMsg: fmt.Sprintf("工具执行超时（%vs）：%s", hardLimit, t.Tool)}
	}
}

// awaitThreshold 自动异步/手动异步：等待「完成 / 用户转后台 / 阈值点 / 执行硬上限」四选一。
//   - auto：阈值点 → 自动转后台（不重跑）→ pending；
//   - manual：阈值点 → **继续同步等待**，只发 mcp-tools-timeout{options:[detach,cancel],
//     blocking:true} 通知前端「可转异步」；不操作则等真实完成，点转异步 → pending，
//     点取消 → 取消终态；**不提前返回**；
//   - 执行硬上限先到 → 取消任务并返回超时错误（-32000）；
//   - 成功优先：到点同刻已终态 → 交真实结果（不覆盖为超时/转后台）。
//
// threshold <= 0（显式 0/-1 = 不设点）→ 不设计时器，一直等待完成 / 硬上限 / 用户转后台。
// 调用方 ctx 取消 → 取消在飞任务并返回 cancelled 语义结果（只取消等待窗口，不派生任务 ctx）。
func (g *Gateway) awaitThreshold(ctx context.Context, t *ExecTask, mode string, thresholdSec, hardLimit float64, fired <-chan struct{}) callDelivery {
	var thrC <-chan time.Time
	if thresholdSec > 0 {
		timer := time.NewTimer(time.Duration(thresholdSec * float64(time.Second)))
		defer timer.Stop()
		thrC = timer.C
	}
	var callerDone <-chan struct{}
	if ctx != nil {
		callerDone = ctx.Done()
	}
	done := func() callDelivery { return callDelivery{result: g.tm.manualResult(t)} }
	pending := func(trigger string, detail map[string]any) callDelivery {
		// 同一解绑可能同时被 DetachExec（手工）与等待侧观察 → claim 去重，只上报一次。
		if g.tm.claimDetachReport(t) {
			if detail == nil {
				detail = map[string]any{}
			}
			detail["trigger"] = trigger
			g.tm.emitExec(t.OwnerInstance, t.ID, ExecPhaseDetached, detail)
		}
		return callDelivery{result: pendingResult(t.ID)}
	}
	for {
		select {
		case <-callerDone:
			// 成功优先：同刻已终态 → 交真实结果，不覆盖为取消。
			select {
			case <-t.doneCh:
				return done()
			default:
			}
			return g.cancelWaiting(t)
		case <-t.doneCh:
			// doneCh 可能由「硬上限取消」关闭（fired 先于取消投递 → 按超时错误交付）；
			// 真实完成（state=done）则交结果。
			select {
			case <-fired:
				if llmtypes.TaskState(g.tm.currentState(t)) != llmtypes.TaskStateDone {
					return callDelivery{code: -32000, errMsg: fmt.Sprintf("工具执行超时（%vs）：%s", hardLimit, t.Tool)}
				}
			default:
			}
			return done()
		case <-t.detachCh: // 用户经 UI/任务面板转后台
			g.logf("[gateway] tool %s detached to background (exec %s)", t.Tool, t.ID)
			return pending("manual", nil)
		case <-fired: // 执行硬上限（armHardLimit 已取消任务）
			// 成功优先：真实完成与通知同刻 → 交真实结果。
			if llmtypes.TaskState(g.tm.currentState(t)) == llmtypes.TaskStateDone {
				return done()
			}
			return callDelivery{code: -32000, errMsg: fmt.Sprintf("工具执行超时（%vs）：%s", hardLimit, t.Tool)}
		case <-thrC:
			thrC = nil
			// 成功优先：到点同刻已终态 → 交真实结果。
			select {
			case <-t.doneCh:
				return done()
			default:
			}
			if mode == "auto" {
				if derr := g.tm.autoDetach(t); derr == nil {
					g.logf("[gateway] tool %s reached threshold %vs, exec %s moved to background", t.Tool, thresholdSec, t.ID)
					if g.tm.claimDetachReport(t) {
						g.tm.emitExec(t.OwnerInstance, t.ID, ExecPhaseDetached, map[string]any{"trigger": "auto", "threshold_s": thresholdSec})
					}
					return callDelivery{result: pendingResult(t.ID)}
				}
				// 竞态：恰在阈值处已终态/已解绑 → 走对应交付。
				select {
				case <-t.doneCh:
					return done()
				case <-t.detachCh:
					g.logf("[gateway] tool %s detached to background (exec %s)", t.Tool, t.ID)
					return pending("manual", nil)
				default:
					return done()
				}
			}
			// manual：阈值点只通知「可转异步」，**继续同步等待**（不提前返回）。
			// 终态优先 / 已解绑在此刻竞态下仍按对应路径交付。
			options := []string{"detach", "cancel"}
			switch g.tm.thresholdNoticeState(t) {
			case "terminal":
				return done()
			case string(llmtypes.TaskStateDetached):
				g.logf("[gateway] tool %s already detached at threshold (exec %s)", t.Tool, t.ID)
				return pending("manual", nil)
			}
			g.emitToolsTimeout(t, mode, thresholdSec, options, true)
			// thrC 已置 nil → 回到循环，继续等 doneCh / detachCh / fired。
			continue
		}
	}
}

// cancelWaiting 是「调用方 ctx 在等待窗口取消」的收口：同步置任务 cancelled（终态立即可读），
// provider 取消阶梯在后台异步执行（cancelRefAsync），等待方立刻拿到 cancelled 语义结果。
// 任务已终态（与真实完成竞态）→ 交真实结果（成功优先）。
func (g *Gateway) cancelWaiting(t *ExecTask) callDelivery {
	if err := g.tm.cancelRefAsync(t.OwnerInstance, t.ID); err != nil {
		g.logf("[gateway] caller ctx cancelled while waiting exec %s: %v", t.ID, err)
	}
	return callDelivery{result: g.tm.manualResult(t)}
}

// emitToolsTimeout 发「到达转异步阈值」下行事件（mcp-tools-timeout，fire-and-forget）：
// 载荷 {instance_id, tool_call_id, task_id, tool, reason:"timeout", timeout_s, options, mode, blocking}。
// manual 新语义：`blocking=true` 表示原调用**仍在同步等待**，该事件只是「现在可以转异步」的通知；
// 前端据此高亮转异步图标。
func (g *Gateway) emitToolsTimeout(t *ExecTask, mode string, timeoutSec float64, options []string, blocking bool) {
	g.logf("[gateway] tool %s reached threshold %vs (mode=%s, blocking=%v, exec %s, options=%v)", t.Tool, timeoutSec, mode, blocking, t.ID, options)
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
		"mode":         mode,
		"blocking":     blocking,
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
	// 执行池已进入 Stop 收口（shuttingDown）→ 同样跳过阶梯：此时 provider 即将关闭，
	// 重建没有意义，且可能产生无人观测的孤儿进程。
	if g.tm.isShuttingDown() {
		return
	}
	// 锁内快照：取消阶梯在后台协程执行，执行 goroutine/CallWithID 可能并发写 CallID 等字段。
	g.tm.mu.Lock()
	providerKey, callID := t.ProviderKey, t.CallID
	instanceID, workDir, execID := t.OwnerInstance, t.WorkDir, t.ID
	g.tm.mu.Unlock()
	if providerKey == "" {
		return
	}
	ps, ok := g.reg.provider(providerKey)
	if !ok || ps.prov == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// L7 取消阶梯：provider 支持按调用取消（CallCanceller = proxyProvider）且有实际 call_id →
	// 走 CancelCall（L0 协议取消 → L1 宽限 grace_ms → L2 关连接 → L3 杀进程树），
	// 同槽其他在飞调用按 cascade-report 连带终止（任务层置 slot_killed 错误摘要）。
	if cc, ok := ps.prov.(CallCanceller); ok && callID != "" {
		rep, cerr := cc.CancelCall(ctx, callID, 0) // grace=0 → 用 provider 配置（grace_ms，缺省 2000）
		if len(rep.Cascaded) > 0 {
			n := g.tm.cancelCascade(rep.CallID, rep.Cascaded)
			g.logf("[gateway] provider %s: cancel %s cascade-aborted %d exec(s) on same slot: %v", providerKey, rep.CallID, n, rep.Cascaded)
		}
		if cerr != nil {
			// 与 Terminate 失败同口径：状态置 failed + 变更通知 + error 执行态（不得仅 log）。
			g.reportCancelLadderFailure(ps, providerKey, instanceID, execID, "cancel-call", cerr)
		}
		return
	}
	rebuilt, err := ps.prov.Terminate(ctx, instanceID, workDir)
	if err != nil {
		g.reportCancelLadderFailure(ps, providerKey, instanceID, execID, "cancel-respawn", err)
		return
	}
	_ = rebuilt
}

// reportCancelLadderFailure 把取消阶梯失败**可见化**（与既有 respawn 失败同口径）：
// 注册表状态 failed + mcp-changed{status:failed} 通知 + error 执行态上报（带阶段明细）。
func (g *Gateway) reportCancelLadderFailure(ps *providerState, providerKey, instanceID, execID, stage string, err error) {
	name := providerKey
	if ps != nil && ps.entry != nil && ps.entry.ID != "" {
		name = ps.entry.ID
	}
	// 注册表状态同步置 failed：否则叠加本轮 monitorSpawned 的 SpawnedSelf() 短路（空槽不再观测）
	// 会残留 connected（幽灵）——servers/list 仍显示在线，与失败通知自相矛盾。
	g.reg.setStatus(providerKey, "failed")
	g.notifyMCPChanged(instanceID, map[string]any{
		"kind": KindServer, "name": name, "status": "failed", "reason": err.Error(),
	})
	g.logf("[gateway] provider %s cancel ladder failed (%s): %v", providerKey, stage, err)
	// 执行态上报（P3-① 上报点 ⑤-异常）：取消后 respawn/cancel 失败 → error{message}（不含堆栈）;
	// 层侧状态单调（cancelled 不可逆）下该态变更会被拒绝并记日志，仅作异常留痕。
	g.tm.emitExecError(instanceID, execID, err.Error(), map[string]any{"stage": stage})
}

// asyncDefaults 是路由工具 `_meta` 的异步策略默认族（async / async-threshold / timeout / policy_lock）。
// timeoutSet / thrSet = 对应键是否**显式声明**（区分「显式 0/-1 = 不设点/无上限」与「未设置 = 回落」）。
type asyncDefaults struct {
	mode       string
	timeout    float64
	timeoutSet bool
	thr        float64
	thrSet     bool
	policyLock bool
	md         bool // 契约来自 .tool.md（source=md）
}

// toolAsyncMeta 取路由工具 _meta 的策略默认族。
//   - source=md（插件内嵌契约）：四模式（默认 auto）、timeout = 执行硬上限、async-threshold = 转异步阈值；
//   - 其他（宿主内置/第三方旧契约）：同样按四模式处理（缺省 auto，未声明 timeout → 无执行硬上限）。
//
// 旧 `_meta.on_timeout` 已退役（2026-11-14 四模式重构）→ 读取忽略。
func toolAsyncMeta(route *toolRoute) asyncDefaults {
	d := asyncDefaults{mode: "auto"}
	if route == nil || route.Tool == nil || route.Tool.Meta == nil {
		return d
	}
	m := route.Tool.Meta
	d.md = m["source"] == "md"
	if v, ok := m["async"].(string); ok && v != "" {
		d.mode = normalizeToolMode(v)
	}
	if v, ok := m["timeout"].(float64); ok {
		d.timeout = v
		d.timeoutSet = true
	}
	if v, ok := m["async-threshold"].(float64); ok {
		d.thr = v
		d.thrSet = true
	}
	if v, ok := m["policy_lock"].(bool); ok {
		d.policyLock = v
	}
	return d
}

// normalizeToolMode 把契约/界面/调用级的枚举收敛到四模式 sync|async|auto|manual
// （非法值 → auto；不再接受历史 never/always）。
func normalizeToolMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "sync":
		return "sync"
	case "async":
		return "async"
	case "manual":
		return "manual"
	case "auto":
		return "auto"
	}
	return "auto"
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
			"status":  string(llmtypes.TaskStatePending),
			"task_id": taskID,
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
	case llmtypes.TaskStateError, llmtypes.TaskStateCancelled:
		msg := t.Error
		if msg == "" {
			msg = "task " + string(t.State)
		}
		m := toolErrorResult(msg)
		if t.State == llmtypes.TaskStateCancelled {
			m["structuredContent"] = map[string]any{"status": string(llmtypes.TaskStateCancelled), "task_id": t.ID}
		}
		return m
	default:
		if t.Result != nil {
			return callResultMap(t.Result)
		}
		return toolErrorResult("task finished without result")
	}
}

// cancelledCallResult 构造「调用已取消」的工具级结果（isError + structuredContent.status=cancelled），
// 与同步取消路径的交付形状一致（I-62：供 server 把任务节点落 cancelled 而非 done）。
func cancelledCallResult(msg string) map[string]any {
	m := toolErrorResult(msg)
	m["structuredContent"] = map[string]any{"status": string(llmtypes.TaskStateCancelled)}
	return m
}

// taskStatusMap 构造执行池状态快照（gateway 侧视图；控制面方法面已移除，保留供内部/测试诊断用）。
func taskStatusMap(t *ExecTask) map[string]any {
	m := map[string]any{
		"task_id": t.ID, "tool": t.Tool, "state": string(t.State),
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
	return m
}

func (g *Gateway) handleServersList(v *call) error {
	var req ServerReq
	if err := v.JSON(&req); err != nil {
		return methodError(-32700, "parse error: %s", err.Error())
	}
	v.Result = map[string]any{"servers": g.reg.serverViews(req.Server)}
	return nil
}

// regServerSpec 是 kind=server 的进程规格（register 载荷 mcp_server，**必填**）——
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
	// PreHookSubject：server 级前置钩子主题（工具执行前调用；失败即拒绝该调用）。
	PreHookSubject string `json:"pre_hook_subject,omitempty"`
	// PreHookScope：钩子作用域（self 缺省 = 仅本 server 工具 / global = 全工具面）。
	PreHookScope string `json:"pre_hook_scope,omitempty"`
	TimeoutSec   int    `json:"timeout,omitempty"`
	Isolate      *bool  `json:"isolate,omitempty"` // 按 workdir 隔离连接；缺省（null）= 按 transport 推断：stdio→true / http|sse→false
	// 池化配置（L6；键名与 servers.list / ServerEntry 一致）。
	PoolKey       string `json:"pool_key,omitempty"`       // shared（缺省）| call
	MaxConcurrent int    `json:"max_concurrent,omitempty"` // 每键实例上限（缺省 5；且 ≤ Params.MaxTasks）
	GraceMs       int    `json:"grace_ms,omitempty"`       // 取消阶梯 L1 宽限期（毫秒，缺省 2000）
	// SandboxDirs：沙箱可写目录（仅 stdio 的 spawn 下发；空 = 不隔离）。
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
	Dir            string            `json:"dir,omitempty"`              // kind=server：**已移除**（GATEWAY-2 L5）；携带时明确报错
	Aliases        map[string]string `json:"aliases,omitempty"`          // kind=server：原语名 → 暴露名（alias 优先于 namespace 前缀）
	ServerSpec     *regServerSpec    `json:"mcp_server,omitempty"`       // kind=server：**唯一**进程规格载体（必填）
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
	// servers/register 只接受 mcp_server 规格（顶层 url/transport/namespace 已删除，不再合并）。
	s := req.ServerSpec
	if s == nil {
		return methodError(-32602, "mcp_server spec is required (kind=server)：proxied 需 mcp_server.url，spawned 需 mcp_server.runtime")
	}
	entry := &ServerEntry{
		ID: req.Name, Name: req.Name, Enabled: true, Aliases: map[string]string{},
		Scope: scope,
	}
	// 来源标注：顶层 origin 优先，其次 mcp_server.origin；缺省/未知 → user（安全默认）。
	// 仅 Origin=builtin（本仓自有/内置）才向其注入 _meta 内部上下文。
	origin := req.Origin
	if origin == "" {
		origin = s.Origin
	}
	entry.Origin = normalizeOrigin(origin)
	if len(req.Aliases) > 0 {
		entry.Aliases = req.Aliases
	}
	entry.Runtime = s.Runtime
	entry.URL = s.URL
	entry.Transport = s.Transport
	entry.Namespace = s.Namespace
	entry.Args = s.Args
	entry.Description = s.Description
	entry.Category = s.Category
	entry.Env = s.Env
	entry.Headers = s.Headers
	entry.Cwd = s.Cwd
	entry.HotTools = s.HotTools
	entry.PreHookSubject = s.PreHookSubject
	entry.PreHookScope = s.PreHookScope
	entry.TimeoutSec = s.TimeoutSec
	entry.Isolate = s.Isolate // nil = 按 transport 推断（stdio→true）
	entry.PoolKey = s.PoolKey
	entry.MaxConcurrent = s.MaxConcurrent
	entry.GraceMs = s.GraceMs
	entry.SandboxDirs = s.SandboxDirs
	if entry.URL == "" && entry.Runtime == "" {
		return methodError(-32602, "mcp_server.runtime or mcp_server.url required (kind=server)")
	}
	// register = start：同名 connected/connecting → 拒绝（先 unregister 再 register = restart 编排）；
	// failed 残留（启动失败留状态）→ 清理后重连。冲突按 (scope, name)：不同 instance 可同名并存
	for _, key := range []string{provKey("spawned", scope, req.Name), provKey("proxied", scope, req.Name)} {
		if ps, ok := g.reg.provider(key); ok {
			st, _ := g.reg.statusOf(key)
			if st == "connected" || st == "connecting" {
				return methodError(-32000, "server %s already registered (%s)；stop 先 unregister", req.Name, st)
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
	if strings.TrimSpace(req.HandlerSubject) == "" {
		return methodError(-32602, "handler_subject is required (kind=tool)：注册工具必须有回调主题")
	}
	scope := normalizeScope(req.Scope)
	var schema map[string]any
	if req.Schema != "" {
		if err := json.Unmarshal([]byte(req.Schema), &schema); err != nil {
			// 非法 schema 明确拒绝（-32602）：不得替换为空 schema 仍注册（会让下游拿到无约束工具）。
			return methodError(-32602, "tool %s: invalid schema JSON: %s", req.Name, err.Error())
		}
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
		if req.Async != "" {
			mode := strings.ToLower(strings.TrimSpace(req.Async))
			switch mode {
			case "sync", "async", "auto", "manual":
			default:
				return methodError(-32602, "tool %s: invalid async mode %q（sync|async|auto|manual）", req.Name, req.Async)
			}
			if mode != "auto" {
				t.Meta["async"] = mode
			}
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
	rt, had := g.regProv.GetToolFor(scope, req.Name)
	g.regProv.UnregisterTool(scope, req.Name)
	if err := g.refreshRegistered(); err != nil {
		// 刷新失败（如与并发注册的工具撞名）：回滚注册表条目并返回错误；旧路由保持不变，
		// 不静默 continue 留下「注销了工具但路由仍指向不存在条目」的陈旧状态。
		if had {
			_ = g.regProv.RegisterTool(rt)
		}
		return methodError(-32000, "tool %q unregister refresh failed: %s（旧路由已保留）", req.Name, err.Error())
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
			st, ok := g.reg.statusOf(key)
			if !ok || st != "connected" {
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
			st, ok := g.reg.statusOf(key)
			if !ok || st != "connected" {
				return
			}
			lastStart = time.Now() // 重建后的新进程起点 → 不计快速重启
			continue
		}
		ps, ok := g.reg.provider(key)
		if st, sok := g.reg.statusOf(key); !ok || !sok || st != "connected" {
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
			if stopped || prov.closed() {
				return
			}
			// 退避期间亦按代际判定（同主循环口径）：已被重建路径认领或仍在重建窗口 → 不重复重建。
			if prov.shared.Load().gen != gen || prov.closing.Load() {
				if !g.waitSpawnedRebuild(prov) {
					return
				}
				if st2, ok2 := g.reg.statusOf(key); !ok2 || st2 != "connected" {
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
		// 意外退出：恒重建 + 重注册（继续观测新进程）。重建前复查关停状态：
		// Stop 已发生 / provider 已 Close → 不再 Invalidate（避免 respawn 孤儿进程）。
		if g.isStopped() || prov.closed() {
			return
		}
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
