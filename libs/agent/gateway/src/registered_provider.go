// 注册工具提供方（registeredProvider）：server 域工具/网关自持工具经 mcp.register(kind=tool)
// 注册进 gateway（tools.register 已并入，61-消息一览 §5.1.1 2026-09-05），
// 命中执行时：本地 handler 直调，远程回调 = 经宿主 Dispatcher.Call 到注册时声明的回调操作名
// （handler_subject；61-消息一览 §5.4）——订阅方返回结果 JSON，无独立回执主题、无 req_id。
package mcpgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// registeredTool 是注册的工具录（含本地 handler 或远程回调主题）。
type registeredTool struct {
	Tool *mcp.Tool
	// Handler 非空 = 本地 handler（gateway 自持工具如 meta 工具）。
	Handler func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error)
	// HandlerSubject 非空 = 远程回调主题（注册时声明的相对主题，见 61-消息一览 §5.4）。
	HandlerSubject string
	// PreHookSubject 非空 = **前置钩子主题**（注册时可选声明，2026-09-27 新增）：
	// gateway 在执行**任意**工具（tools/call）之前，先向该相对主题发一次**同步**请求，
	// 钩子失败 → 拒绝该工具调用（工具不执行）。仅在**有工具声明了钩子**时才发（零开销）。
	PreHookSubject string
	// Owner 所属提供方标识（服务器名/ID）。
	Owner string
	// Scope 归属域："" = global；否则 = instance id（uuid；该工具仅归属 instance 可见）
	Scope string
}

// registeredProvider 是注册工具的执行服务。
// 支持两种模式：本地 handler（gateway 自持工具）+ 远程回调（server 域工具，经宿主 Dispatcher 转发）。
type registeredProvider struct {
	mu          sync.RWMutex
	tools       map[string]*registeredTool
	disp        Dispatcher // 回调通道（宿主端口；nil = 不可远程回调）
	callTimeout time.Duration
	// preHooks = 前置钩子主题引用计数（同主题多工具注册 → 计数）；preHookN = 快速判定（原子，无钩子时零开销）。
	preHooks map[string]int
	preHookN atomic.Int64
}

// newRegisteredProvider 创建注册工具表。
func newRegisteredProvider(disp Dispatcher, callTimeout time.Duration) *registeredProvider {
	return &registeredProvider{
		tools:       map[string]*registeredTool{},
		disp:        disp,
		callTimeout: callTimeout,
		preHooks:    map[string]int{},
	}
}

// Name 返回提供方标识。
func (p *registeredProvider) Name() string { return "registered" }

// ListTools 返回全部注册工具。
func (p *registeredProvider) ListTools(_ context.Context) ([]*mcp.Tool, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*mcp.Tool, 0, len(p.tools))
	for _, rt := range p.tools {
		out = append(out, rt.Tool)
	}
	return out, nil
}

// ListScoped 返回全部注册工具**及其归属域**（D-48：刷新路由时按各自 scope 注册，
// 避免实例级 scoped 工具被统一按 global 暴露）。返回快照切片，调用方可安全持有。
func (p *registeredProvider) ListScoped() []*registeredTool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*registeredTool, 0, len(p.tools))
	for _, rt := range p.tools {
		out = append(out, rt)
	}
	return out
}

// Call 执行注册工具。
// 本地 handler 直接调用；远程回调 Emit 回调主题并 await 同一主题（同主题 promise）。
// 归属解析按执行 ctx 注入的 instance（doCall withTurnContext）：scoped 命中 → 回退 global。
func (p *registeredProvider) Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	inst := InstanceFromContext(ctx)
	rt, ok := p.toolFor(inst, tool)
	if !ok {
		return nil, fmt.Errorf("tool %q not registered", tool)
	}

	// 本地 handler
	if rt.Handler != nil {
		return rt.Handler(ctx, args)
	}

	// 远程回调（注册方 = server 域工具）：经宿主 Dispatcher 同步调用回调操作名——
	// 订阅方同步执行并返回结果 JSON（成功 = {content, isError} 或 CallToolResult 同形），
	// 失败以 error 返回。无独立 -reply 主题、payload 无 req_id。
	if rt.HandlerSubject == "" || p.disp == nil {
		return nil, fmt.Errorf("tool %q has no handler and no callback subject", tool)
	}

	payload := map[string]any{"tool": tool, "args": args}
	// no_timeout：契约显式 timeout=0/-1 = 无上限（系统工具 / 元工具）→ 跨进程回调不设
	// 执行硬上限（pluginbridge 侧据此去掉 11 分钟兜底），仅由取消收敛（BRIDGE-2 ⑥）。
	if toolTimeoutUnlimited(rt.Tool) {
		payload["no_timeout"] = true
	}
	// 携带 doCall 经 withTurnContext 注入的 turn 上下文（session/turn/instance/tool_call_id）——
	// 回调方（server 域工具 handler）据此恢复对应 server turn。
	if c := turnContextPayload(ctx); len(c) > 0 {
		payload["context"] = c
	}
	body, err := marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("exec %s: encode payload: %w", tool, err)
	}
	raw, err := p.disp.Call(ctx, Op(rt.HandlerSubject), body)
	if err != nil {
		return nil, fmt.Errorf("exec %s: %w", tool, err)
	}
	return toolResultFromReply(raw)
}

// toolTimeoutUnlimited 报告工具契约是否显式声明 timeout=0/-1（无上限）。
// `_meta.timeout` 缺失 = 未设置（走默认上限），不视为无上限。
func toolTimeoutUnlimited(t *mcp.Tool) bool {
	if t == nil || t.Meta == nil {
		return false
	}
	switch v := t.Meta["timeout"].(type) {
	case float64:
		return v == 0 || v == -1
	case int:
		return v == 0 || v == -1
	case int64:
		return v == 0 || v == -1
	case json.Number:
		n, err := v.Float64()
		return err == nil && (n == 0 || n == -1)
	}
	return false
}

// turnContextPayload 从执行 ctx 提取 turn 上下文（provider.go withTurnContext 注入）→ JSON 形态。
func turnContextPayload(ctx context.Context) map[string]string {
	m := map[string]string{}
	if v := TurnFromContext(ctx); v != "" {
		m["turn"] = v
	}
	if v := SessionFromContext(ctx); v != "" {
		m["session"] = v
	}
	if v := InstanceFromContext(ctx); v != "" {
		m["instance_id"] = v
	}
	if v := ToolCallIDFromContext(ctx); v != "" {
		m["tool_call_id"] = v
	}
	// P6（2026-10-19）：进程外工具（self-tools）需 work_dir/data_dir 才能 spawn executor 时注入
	// CHONKPILOT_WORKDIR / CHONKPILOT_DATADIR（与内嵌 mcp-server 的 _meta 通道同源）。
	if v := WorkDirFromContext(ctx); v != "" {
		m["work_dir"] = v
	}
	if v := DataDirFromContext(ctx); v != "" {
		m["data_dir"] = v
	}
	// display_name：本次调用的展示名（doCall 剥离 tool_call_display_name 前取出）——域工具
	// handler 读 payload["context"]["display_name"]（如 subchat_open 取作子聊天标题）。
	if v := DisplayNameFromContext(ctx); v != "" {
		m["display_name"] = v
	}
	return m
}

// toolResultFromReply 把订阅方返回的结果 JSON 归一为 *mcp.CallToolResult。
// 直接反序列化到官方类型（mcp.CallToolResult.UnmarshalJSON）：
//   - 保留完整 content（text/image/audio/resource_link/resource）与 structuredContent；
//   - image/audio 的 base64 只解码一次（官方 wire 类型为 []byte + encoding/json）；
//   - 不支持/未知 content type → **显式报错**（不再臆造 text、不静默丢字段）。
func toolResultFromReply(raw []byte) (*mcp.CallToolResult, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("exec timeout after no result")
	}
	var res mcp.CallToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("exec reply: unexpected result %s: %w", string(raw), err)
	}
	return &res, nil
}

// Close 释放资源（无操作，注册工具不维护独立生命周期）。
func (p *registeredProvider) Close() error { return nil }

// Invalidate 注册工具无独立子进程/连接 → no-op（始终可用）。
func (p *registeredProvider) Invalidate(context.Context) (bool, error) { return true, nil }

// Terminate 域工具（in-memory 线）为**协作式**终止：注册回调 Emit 继承执行池 ctx（`Call` 的
// `bus.Emit(ctx,...)`），真停在执行体侧（llm-server runSubJob 的 ctx 感知 / mcp-server）→
// 此处 no-op（无独立子进程/连接可作废）。
func (p *registeredProvider) Terminate(context.Context, string, string) (bool, error) {
	return true, nil
}

// toolFor 按 (instance, tool) 查注册工具：先精确归属域（scoped 遮蔽），未命中回退 global。
func (p *registeredProvider) toolFor(instance, tool string) (*registeredTool, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if instance != scopeGlobal {
		if rt, ok := p.tools[routeKey(instance, tool)]; ok {
			return rt, true
		}
	}
	rt, ok := p.tools[routeKey(scopeGlobal, tool)]
	return rt, ok
}

// PreHookSubjectFor 返回某 (scope, 暴露名) 工具声明的**工具级**前置钩子主题（空 = 未声明）。
//
// doCall 用它把前置钩子收窄到「本次工具所属注册」：不再对任意工具执行全部注册方的钩子。
func (p *registeredProvider) PreHookSubjectFor(scope, tool string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if scope != scopeGlobal {
		if rt, ok := p.tools[routeKey(scope, tool)]; ok {
			return rt.PreHookSubject
		}
	}
	if rt, ok := p.tools[routeKey(scopeGlobal, tool)]; ok {
		return rt.PreHookSubject
	}
	return ""
}

// RegisterTool 注册一个工具到注册提供方。
// 注册后立即生效（tools.list 可见、tools/call 可调用）。同 (scope, name) 重复注册报错。
func (p *registeredProvider) RegisterTool(rt *registeredTool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := routeKey(rt.Scope, rt.Tool.Name)
	if _, dup := p.tools[key]; dup {
		return fmt.Errorf("tool %q (scope=%q) already registered", rt.Tool.Name, rt.Scope)
	}
	p.tools[key] = rt
	if rt.PreHookSubject != "" {
		p.preHooks[rt.PreHookSubject]++
		p.preHookN.Add(1)
	}
	return nil
}

// UnregisterTool 注销 (scope, name) 工具（同时回收其前置钩子声明）。
func (p *registeredProvider) UnregisterTool(scope, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := routeKey(scope, name)
	if rt, ok := p.tools[key]; ok && rt.PreHookSubject != "" {
		if n := p.preHooks[rt.PreHookSubject]; n <= 1 {
			delete(p.preHooks, rt.PreHookSubject)
		} else {
			p.preHooks[rt.PreHookSubject] = n - 1
		}
		p.preHookN.Add(-1)
	}
	delete(p.tools, key)
}

// HasPreHooks 是否存在已注册的前置钩子（**零开销**快速判定：原子计数，无钩子时 doCall 不发任何消息）。
func (p *registeredProvider) HasPreHooks() bool { return p.preHookN.Load() > 0 }

// PreHookSubjects 返回去重后的前置钩子主题（稳定序；无钩子 → nil）。
func (p *registeredProvider) PreHookSubjects() []string {
	if p.preHookN.Load() <= 0 {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, 0, len(p.preHooks))
	for subj := range p.preHooks {
		out = append(out, subj)
	}
	sort.Strings(out)
	return out
}

// GetToolFor 按 (instance, name) 查询注册工具（scoped 优先回退 global）。
func (p *registeredProvider) GetToolFor(instance, name string) (*registeredTool, bool) {
	return p.toolFor(instance, name)
}

// GetTool 按全局名查询注册工具（兼容无 instance 语境）。
func (p *registeredProvider) GetTool(name string) (*registeredTool, bool) {
	return p.toolFor(scopeGlobal, name)
}
