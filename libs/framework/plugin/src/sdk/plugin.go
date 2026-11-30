// Package pluginsdk 是 ChonkPilot 进程外插件的最小开发套件：
// 连接插件桥（UDS / TCP 帧）、握手 / 注册、订阅事件、暴露 MCP 工具（Streamable HTTP）、
// 读取配置、调用宿主能力面。
//
// 设计见 docs/plugin-platform/插件与MCP统一设计方案.md 与
// docs/plugin-platform/插件与MCP-Server开发指南.md。
package pluginsdk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 宿主注入的环境变量。
const (
	EnvAddr     = "CHONKPILOT_PLUGIN_ADDR"
	EnvWSToken  = "CHONKPILOT_PLUGIN_WS_TOKEN" // ws 后端握手令牌（与 EnvAddr 的 ws:// 前缀配套）
	EnvRoot     = "CHONKPILOT_PLUGIN_ROOT"
	EnvDataDir  = "CHONKPILOT_PLUGIN_DATA_DIR"
	EnvWorkDir  = "CHONKPILOT_PLUGIN_WORK_DIR"
	EnvConfig   = "CHONKPILOT_PLUGIN_CONFIG"
	EnvSecrets  = "CHONKPILOT_PLUGIN_SECRETS"
	EnvMCPToken = "CHONKPILOT_PLUGIN_TOKEN"
	defaultWait = 15 * time.Second
	// maxFrameSize 与宿主侧 transport 缺省（transport.DefaultMaxFrameBytes）对齐：
	// 宿主 → 插件的大应答（如 data-session-history 取整会话轮次，memory 沉淀用）不受更小上限截断。
	maxFrameSize = transport.DefaultMaxFrameBytes
)

// Options 是 New 的参数。
//
// 插件身份（id / name / version）只有一个来源：**内嵌 manifest**。
// SDK 不接受单独 id / 名称 / 版本入参（避免与 manifest 双写漂移）。
type Options struct {
	// Manifest 是插件**内嵌**的完整 manifest 原始 JSON（构建期注入，例如 go:embed）。
	// 必填：id / name / version 均从这里派生；随 `plugin.hello` 的 `manifest` 字段原样上报。
	// SDK 不运行时读 `<EnvRoot>/manifest.json`。
	Manifest []byte
	// Features 随 plugin.hello 上报（可选）。
	Features map[string]any
	// Addr 覆盖 CHONKPILOT_PLUGIN_ADDR（可选）。
	Addr string
	// Timeout 是单次宿主调用超时（缺省 15s）。
	Timeout time.Duration
	// Logger 缺省 stderr 文本日志。
	Logger *slog.Logger
	// MCPDeferred 为 true 时 `Run` **不**自动启动/登记 MCP server（Tool/OnMCPServer 声明的
	// 工具仍保留），由插件在自身业务条件满足时调用 `StartMCP` / `StopMCP` 动态暴露。
	//
	// 适用形态（history，2026-11-29）：工具面必须随「项目启用开关 + git 仓库」动态出现
	// （默认关闭时工具面不得出现 history_*，开启后热注册 4 个工具，且同一插件进程可能服务
	// 多个 workdir）。缺省 false = 现有插件零行为变化。
	MCPDeferred bool
}

// CallContext 是一次工具调用的上下文（来自 gateway 注入的 _meta.chonkpilot）。
type CallContext struct {
	InstanceID  string `json:"instance_id"`
	WorkDir     string `json:"work_dir"`
	DataDir     string `json:"data_dir"`
	Session     string `json:"session"`
	Turn        string `json:"turn"`
	ToolCallID  string `json:"tool_call_id"`
	TopSession  string `json:"top_session"`
	Parent      string `json:"parent"`
	DisplayName string `json:"display_name"` // 工具调用展示名（原 Purpose；gateway 注入 tool_call_display_name）
	// Sandbox 是本次调用的可写白名单（gateway 在开关开启时注入；nil = 未启用沙箱 → 插件不校验）。
	Sandbox *SandboxPolicy `json:"sandbox,omitempty"`
}

// SandboxPolicy 是 `_meta.chonkpilot.sandbox` 的形状（C3，2026-11-03）：
// 写操作只允许落在 WritableDirs 内（递归；读取不受限）。
type SandboxPolicy struct {
	Enabled      bool     `json:"enabled"`
	WritableDirs []string `json:"writable_dirs"`
}

// ToolFunc 是工具实现。
type ToolFunc func(ctx context.Context, args map[string]any, cx CallContext) (any, error)

// Text 是**原样文本**工具结果：不经 JSON 编码，直接作为 MCP TextContent 返回。
// 供契约要求返回纯文本 / 已是 JSON 原文的工具（ask_user / next_run / subchat_*）使用；
// 其余返回值仍按 JSON 编码（task_run 等结构化结果）。
type Text string

// EventFunc 是事件回调。
type EventFunc func(ctx context.Context, topic string, payload []byte)

// RequestFunc 处理宿主反向请求（plugin.ui.rpc / plugin.command）。
type RequestFunc func(ctx context.Context, payload map[string]any) (any, error)

type toolDef struct {
	name   string
	desc   string
	schema map[string]any
	meta   map[string]any
	hot    bool
	fn     ToolFunc
}

// Plugin 是一个已连接插件桥的插件实例。
type Plugin struct {
	opts Options
	conn transport.Conn
	log  *slog.Logger

	// id / name / version 由内嵌 manifest 派生（New 中唯一赋值点）。
	id      string
	name    string
	version string

	mu        sync.Mutex
	subs      []map[string]any
	tools     []*toolDef
	events    []eventSub
	requests  map[string]RequestFunc
	subjects  map[string]SubjectHandler // plugin.tool.bind 绑定的「宿主总线主题 → handler」
	ui        map[string]any
	mcpCustom []func(*mcp.Server) error
	mcpHot    []string

	cfgMu sync.RWMutex
	cfg   *Config
	mf    *Manifest

	// manifestRaw = 插件**内嵌**的完整 manifest（Options.Manifest）：随 `plugin.hello` 原样上报。
	manifestRaw json.RawMessage

	httpSrv  *http.Server
	mcpURL   string
	mcpToken string

	// mcpMu 串行化 MCP 起停（MCPDeferred 形态下插件会在运行期反复调用 StartMCP/StopMCP；
	// 与 `Run` 退出路径的 stopMCP 共用同一把锁，避免并发登记/注销竞争）。
	mcpMu      sync.Mutex
	mcpRunning bool
	// ready 在 `Run` 完成 `plugin.register`（宿主回执）后关闭：动态 MCP 登记必须晚于此
	// （宿主在 register 后才补发活动实例，登记时序与之对齐；提前登记会早于插件就绪）。
	ready     chan struct{}
	readyOnce sync.Once
}

type eventSub struct {
	pattern string
	fn      EventFunc
}

// New 连接插件桥并完成 plugin.hello。
func New(opts Options) (*Plugin, error) {
	if len(opts.Manifest) == 0 {
		return nil, errors.New("pluginsdk: Options.Manifest 不能为空（插件必须内嵌 manifest）")
	}
	mf, err := parseManifest(opts.Manifest)
	if err != nil {
		return nil, fmt.Errorf("pluginsdk: Options.Manifest 解析失败: %w", err)
	}
	if strings.TrimSpace(mf.ID) == "" {
		return nil, errors.New("pluginsdk: manifest.id 不能为空")
	}
	if strings.TrimSpace(mf.Name) == "" {
		return nil, errors.New("pluginsdk: manifest.name 不能为空")
	}
	if strings.TrimSpace(mf.Version) == "" {
		return nil, errors.New("pluginsdk: manifest.version 不能为空")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultWait
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	addr := strings.TrimSpace(opts.Addr)
	if addr == "" {
		addr = strings.TrimSpace(os.Getenv(EnvAddr))
	}
	if addr == "" {
		return nil, fmt.Errorf("pluginsdk: %s 为空（应由宿主注入）", EnvAddr)
	}
	// 唯一后端 = WebSocket（S4，2026-11-27）：地址可为 `ws://host:port/ws` 或裸 `host:port`
	// （dial 自动补 `ws://` 与 `/ws`）。握手令牌由宿主经 `CHONKPILOT_PLUGIN_WS_TOKEN` 下发。
	to := transport.Options{
		Backend:       transport.BackendWS,
		Addr:          addr,
		MaxFrameBytes: maxFrameSize,
		Token:         strings.TrimSpace(os.Getenv(EnvWSToken)),
	}
	dialCtx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()
	conn, err := transport.Dial(dialCtx, to)
	if err != nil {
		return nil, fmt.Errorf("pluginsdk: 连接插件桥 %s: %w", addr, err)
	}
	p := &Plugin{
		opts:        opts,
		conn:        conn,
		log:         opts.Logger,
		id:          strings.TrimSpace(mf.ID),
		name:        strings.TrimSpace(mf.Name),
		version:     strings.TrimSpace(mf.Version),
		mf:          mf,
		manifestRaw: append(json.RawMessage(nil), opts.Manifest...),
		requests:    map[string]RequestFunc{},
		subjects:    map[string]SubjectHandler{},
		ui:          map[string]any{},
		ready:       make(chan struct{}),
	}
	if err := p.hello(dialCtx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	p.cfg = loadConfig(p.mf)
	// 宿主保存配置后会发 plugin.config.changed（反向请求）→ 重新读取 config/secrets。
	p.requests["plugin.config.changed"] = func(_ context.Context, _ map[string]any) (any, error) {
		p.reloadConfig()
		p.log.Info("config reloaded")
		return map[string]any{"ok": true}, nil
	}
	// 宿主健康检查（manifest runtime.health）会反向 ping 本进程。
	p.requests["plugin.sys.ping"] = func(_ context.Context, _ map[string]any) (any, error) {
		return map[string]any{"pong": true, "ts": time.Now().UnixMilli()}, nil
	}
	p.requests["plugin/v1/sys.ping"] = p.requests["plugin.sys.ping"]
	return p, nil
}

func (p *Plugin) hello(ctx context.Context) error {
	// 名称 / 版本不再出现在 hello 顶层：由 `manifest` 自述。
	payload := map[string]any{"id": p.id}
	if p.opts.Features != nil {
		payload["features"] = p.opts.Features
	}
	if len(p.manifestRaw) > 0 {
		payload["manifest"] = p.manifestRaw
	}
	res, err := p.conn.Call(ctx, "plugin.hello", payload)
	if err != nil {
		return fmt.Errorf("pluginsdk: plugin.hello: %w", err)
	}
	if !res.OK {
		return fmt.Errorf("pluginsdk: plugin.hello 失败: %s", strings.Join(res.Errors, "; "))
	}
	return nil
}

// Client 返回底层连接（高级用法）。
func (p *Plugin) Client() transport.Conn { return p.conn }

// ID 返回插件 id（唯一来源 = manifest.id）。
func (p *Plugin) ID() string { return p.id }

// Name 返回插件显示名（唯一来源 = manifest.name）。
func (p *Plugin) Name() string { return p.name }

// Version 返回插件版本（唯一来源 = manifest.version）。
func (p *Plugin) Version() string { return p.version }

// Logger 返回日志器。
func (p *Plugin) Logger() *slog.Logger { return p.log }

// Manifest 返回加载到的 manifest（可能为 nil）。
func (p *Plugin) Manifest() *Manifest { return p.mf }

// Config 返回只读配置快照（配置变更后指针会整体替换）。
func (p *Plugin) Config() *Config {
	p.cfgMu.RLock()
	defer p.cfgMu.RUnlock()
	return p.cfg
}

// reloadConfig 重新读取 config/secrets 并原子替换快照。
func (p *Plugin) reloadConfig() {
	p.cfgMu.Lock()
	p.cfg = loadConfig(p.mf)
	p.cfgMu.Unlock()
}

// Tool 注册一个 MCP 工具（Run 时统一暴露）。
func (p *Plugin) Tool(name, desc string, schema map[string]any, fn ToolFunc) *Plugin {
	return p.ToolWithMeta(name, desc, schema, nil, fn)
}

// ToolWithMeta 注册一个 MCP 工具，并携带契约 `_meta`（async/timeout/on_timeout/...）。
// 契约来源为插件内嵌的 `.tool.md`：调用方用 contract.Parse 解析后把 contract.MetaFor(tool)
// 传进来，SDK 原样挂到 tools/list 的 `_meta`，供 gateway/UI 读取。
func (p *Plugin) ToolWithMeta(name, desc string, schema map[string]any, meta map[string]any, fn ToolFunc) *Plugin {
	var copied map[string]any
	if len(meta) > 0 {
		copied = make(map[string]any, len(meta))
		for k, v := range meta {
			copied[k] = v
		}
	}
	p.mu.Lock()
	p.tools = append(p.tools, &toolDef{name: name, desc: desc, schema: schema, meta: copied, fn: fn})
	p.mu.Unlock()
	return p
}

// HotTool 标记某工具为 hot（默认不 hot；由契约 hot:true 或显式调用决定）。
func (p *Plugin) HotTool(name string) *Plugin {
	p.mu.Lock()
	for _, t := range p.tools {
		if t.name == name {
			t.hot = true
			if t.meta == nil {
				t.meta = map[string]any{}
			}
			t.meta["hot"] = true
		}
	}
	p.mu.Unlock()
	return p
}

// OnMCPServer 允许插件在 SDK 自建的 MCP server 上直接注册工具。
//
// 典型用法：复用既有 `RegisterTools(srv *mcp.Server)` 实现（codebase 等），
// 由插件自行控制工具 schema / hot 标记。SDK 只负责起 HTTP 端点并登记到 gateway。
func (p *Plugin) OnMCPServer(fn func(*mcp.Server) error) *Plugin {
	if fn == nil {
		return p
	}
	p.mu.Lock()
	p.mcpCustom = append(p.mcpCustom, fn)
	p.mu.Unlock()
	return p
}

// MCPHot 声明 hot 工具名（OnMCPServer 注册的工具无法被 SDK 自动识别，需显式声明）。
func (p *Plugin) MCPHot(names ...string) *Plugin {
	p.mu.Lock()
	p.mcpHot = append(p.mcpHot, names...)
	p.mu.Unlock()
	return p
}

// Subscribe 订阅一条总线事件（Run 时统一注册）。
func (p *Plugin) Subscribe(pattern string, fn EventFunc) *Plugin {
	p.mu.Lock()
	p.events = append(p.events, eventSub{pattern: pattern, fn: fn})
	if fn != nil {
		p.subs = append(p.subs, map[string]any{"pattern": pattern, "mode": "async"})
	}
	p.mu.Unlock()
	return p
}

// OnRequest 注册宿主反向请求处理（方法名 = plugin.ui.rpc 的 method / plugin.command 的 name）。
func (p *Plugin) OnRequest(name string, fn RequestFunc) *Plugin {
	p.mu.Lock()
	p.requests[name] = fn
	p.mu.Unlock()
	return p
}

// SetUI 覆盖 manifest 中的 UI 声明（第三方无 manifest 时使用）。
func (p *Plugin) SetUI(ui map[string]any) *Plugin {
	p.mu.Lock()
	p.ui = ui
	p.mu.Unlock()
	return p
}

// Call 调用宿主能力面（本次调用超时 = 插件缺省 Options.Timeout）。
func (p *Plugin) Call(ctx context.Context, method string, args any) (json.RawMessage, error) {
	return p.CallWithTimeout(ctx, 0, method, args)
}

// CallWithTimeout 同 Call，但可按本次调用覆盖超时（<=0 = 插件缺省 Options.Timeout）。
//
// 用途（2026-11-08，task_llm P0）：长等待能力（如 `plugin/v1/agent.delegate` 的
// “等到子代理收尾”）不能沿用 15s 缺省 —— 调用方按自身语义（waitSec）算出有上限的超时，
// 仅作用于本次桥调用，不改变插件其它调用的超时。
func (p *Plugin) CallWithTimeout(ctx context.Context, timeout time.Duration, method string, args any) (json.RawMessage, error) {
	if timeout <= 0 {
		timeout = p.opts.Timeout
	}
	if timeout <= 0 {
		timeout = defaultWait
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := p.conn.Call(cctx, method, args)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, fmt.Errorf("%s: %s", method, strings.Join(res.Errors, "; "))
	}
	b, err := json.Marshal(res.Value)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// CallInto 调用并把结果解到 out（缺省超时）。
func (p *Plugin) CallInto(ctx context.Context, method string, args, out any) error {
	return p.CallIntoWithTimeout(ctx, 0, method, args, out)
}

// CallIntoWithTimeout 调用并把结果解到 out（本次调用超时覆盖，<=0 = 缺省）。
func (p *Plugin) CallIntoWithTimeout(ctx context.Context, timeout time.Duration, method string, args, out any) error {
	raw, err := p.CallWithTimeout(ctx, timeout, method, args)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// DataRead 调 plugin/v1/data.read。
func (p *Plugin) DataRead(ctx context.Context, resource, op, instanceID string, params map[string]any) (json.RawMessage, error) {
	return p.Call(ctx, "plugin/v1/data.read", map[string]any{
		"resource": resource, "op": op, "instance_id": instanceID, "params": params,
	})
}

// DataWrite 调 plugin/v1/data.write。
func (p *Plugin) DataWrite(ctx context.Context, resource, op, instanceID string, params map[string]any) (json.RawMessage, error) {
	return p.Call(ctx, "plugin/v1/data.write", map[string]any{
		"resource": resource, "op": op, "instance_id": instanceID, "params": params,
	})
}

// ReportStatus 上报状态（running / degraded / error）。
func (p *Plugin) ReportStatus(ctx context.Context, state, detail string) error {
	_, err := p.Call(ctx, "plugin.status.report", map[string]any{"state": state, "detail": detail})
	return err
}

// PublishUI 推送一条插件 UI 事件（`plugin.publish`；topic 固定 `plugin-event`）。
//
// instanceID 为空 = 广播给所有窗口（旧口径）；非空 = **只投给该窗口实例**（PLUGIN-INSTANCE-1）。
// instanceID 必须是**承载插件页的窗口实例**（前端拼进 iframe URL 的 `instance_id`），
// 不是插件进程自己的实例 id（两者是不同命名空间，混用会投错窗口）。
func (p *Plugin) PublishUI(ctx context.Context, instanceID string, payload any) error {
	args := map[string]any{"topic": "plugin-event", "payload": payload}
	if instanceID != "" {
		args["instance_id"] = instanceID
	}
	_, err := p.Call(ctx, "plugin.publish", args)
	return err
}

// ResolveMainInstance 经宿主**可选能力** `plugin/v1/instance.resolve{work_dir}` 解析该项目的
// 主窗口实例 id（同 work_dir 且无父实例的顶层实例）。宿主不支持 / 未命中 → ("", false, nil)。
func (p *Plugin) ResolveMainInstance(ctx context.Context, workDir string) (string, bool, error) {
	raw, err := p.Call(ctx, "plugin/v1/instance.resolve", map[string]any{"work_dir": workDir})
	if err != nil {
		return "", false, err
	}
	var out struct {
		Found      bool   `json:"found"`
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false, err
	}
	if !out.Found || out.InstanceID == "" {
		return "", false, nil
	}
	return out.InstanceID, true, nil
}

// PublishForWorkDir 把 UI 事件定向投递到某 work_dir 的**主窗口**（无来源消息的唯一合法去向）。
// 未命中主窗口实例 → **丢弃**并返回 false（不回落广播）；调用方应记一条日志（可观测）。
func (p *Plugin) PublishForWorkDir(ctx context.Context, workDir string, payload any) (bool, error) {
	id, ok, err := p.ResolveMainInstance(ctx, workDir)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return true, p.PublishUI(ctx, id, payload)
}

// Run 启动 MCP HTTP（如有工具）、注册订阅/UI、进入事件循环。收到 plugin.shutdown 或 ctx 取消后返回。
func (p *Plugin) Run(ctx context.Context) error {
	p.mu.Lock()
	hasMCP := len(p.tools) > 0 || len(p.mcpCustom) > 0
	p.mu.Unlock()
	// MCPDeferred：工具面由插件在运行期按业务条件动态暴露（见 StartMCP/StopMCP）。
	// 非 deferred 保持旧时序：**先登记 MCP 再 plugin.register**（startMCPLocked 不等待 ready，
	// 否则会与本函数的 register 互相等待）。
	if hasMCP && !p.opts.MCPDeferred {
		p.mcpMu.Lock()
		err := p.startMCPLocked()
		p.mcpMu.Unlock()
		if err != nil {
			return err
		}
	}
	p.mu.Lock()
	subs := append([]map[string]any(nil), p.subs...)
	ui := p.ui
	p.mu.Unlock()
	reg := map[string]any{"features": p.opts.Features, "subscriptions": subs}
	if len(ui) > 0 {
		reg["ui"] = ui
	}
	if _, err := p.Call(ctx, "plugin.register", reg); err != nil {
		return err
	}
	// 就绪点 = 宿主回执 register（其后宿主补发活动实例）。动态 MCP 起停（MCPDeferred 形态）
	// 必须晚于此，见 StartMCP。
	p.readyOnce.Do(func() { close(p.ready) })
	_ = p.ReportStatus(ctx, "running", "")
	p.log.Info("plugin ready", "id", p.id, "tools", len(p.tools), "subs", len(subs))

	for {
		select {
		case <-ctx.Done():
			p.shutdownMCP()
			return ctx.Err()
		default:
		}
		f, err := p.conn.Recv()
		if err != nil {
			p.shutdownMCP()
			return err
		}
		switch f.Kind {
		case transport.KindEvt:
			p.dispatchEvent(f.Name, f.Payload)
		case transport.KindCtl:
			switch f.Name {
			case "plugin.shutdown":
				p.shutdownMCP()
				return nil
			case "plugin.config.changed":
				p.reloadConfig()
				p.log.Info("config reloaded")
			case "plugin.command", "plugin.ui.rpc":
				go p.handleRequest(f)
			}
		case transport.KindReq:
			go p.handleRequest(f)
		}
	}
}

func (p *Plugin) dispatchEvent(topic string, payload []byte) {
	p.mu.Lock()
	subs := append([]eventSub(nil), p.events...)
	p.mu.Unlock()
	for _, s := range subs {
		if !matchTopic(s.pattern, topic) {
			continue
		}
		if s.fn != nil {
			s.fn(context.Background(), topic, payload)
		}
	}
}

func (p *Plugin) handleRequest(f transport.Frame) {
	var payload map[string]any
	if len(f.Payload) > 0 {
		_ = json.Unmarshal(f.Payload, &payload)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	// plugin.ui.rpc / plugin.command 是"信封"：方法名在外层，业务参数在 params 里。
	name := f.Name
	callPayload := payload
	if f.Name == "plugin.ui.rpc" {
		if m, _ := payload["method"].(string); m != "" {
			name = m
		}
		if inner, ok := payload["params"].(map[string]any); ok {
			callPayload = inner
		}
	}
	if f.Name == "plugin.command" {
		if m, _ := payload["name"].(string); m != "" {
			name = m
		}
		if inner, ok := payload["params"].(map[string]any); ok {
			callPayload = inner
		}
	}
	p.mu.Lock()
	fn := p.requests[name]
	p.mu.Unlock()
	res := transport.Frame{Kind: transport.KindRes, ID: f.ID}
	if fn == nil {
		res.Errors = []string{"method_not_found: " + name}
		_ = p.conn.Send(res)
		return
	}
	v, err := fn(context.Background(), callPayload)
	if err != nil {
		res.Errors = []string{err.Error()}
	} else {
		res.OK = true
		res.Result = v
	}
	_ = p.conn.Send(res)
}

// StartMCP 启动并登记 MCP server（幂等）。
//
// 正常形态由 `Run` 自动调用（Options.MCPDeferred=false）；MCPDeferred=true 的插件在自身
// 业务条件满足时显式调用。等待 `plugin.register`（Run 回执）后才会登记 —— 宿主在 register
// 之后补发活动实例，工具面登记与之对齐；ctx 取消 → 放弃等待。
func (p *Plugin) StartMCP(ctx context.Context) error {
	select {
	case <-p.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.mcpMu.Lock()
	defer p.mcpMu.Unlock()
	if p.mcpRunning {
		return nil
	}
	p.mu.Lock()
	hasMCP := len(p.tools) > 0 || len(p.mcpCustom) > 0
	p.mu.Unlock()
	if !hasMCP {
		return nil
	}
	return p.startMCPLocked()
}

// StopMCP 注销并关闭 MCP server（幂等；未运行 → 无操作）。
//
// 注销经 `plugin.mcp.unregister`（宿主按会话插件 id 注销 provider）→ gateway 移除该
// provider 的全部工具路由；随后关闭本地 HTTP server。停用后工具从工具面消失（MCPDeferred
// 插件的「关闭即摘除」语义），而非仅在调用时报错。
func (p *Plugin) StopMCP(ctx context.Context) {
	p.mcpMu.Lock()
	defer p.mcpMu.Unlock()
	if !p.mcpRunning {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := p.Call(ctx, "plugin.mcp.unregister", nil); err != nil {
		p.log.Warn("mcp unregister", "err", err)
	}
	p.shutdownMCP()
	p.mcpRunning = false
}

// startMCPLocked 启动 Streamable HTTP MCP server 并登记到 gateway（调用方持 mcpMu）。
func (p *Plugin) startMCPLocked() error {
	ms := mcp.NewServer(&mcp.Implementation{Name: p.name, Version: p.version}, nil)
	p.mu.Lock()
	tools := append([]*toolDef(nil), p.tools...)
	custom := append([]func(*mcp.Server) error(nil), p.mcpCustom...)
	hot := append([]string(nil), p.mcpHot...)
	p.mu.Unlock()
	for _, fn := range custom {
		if err := fn(ms); err != nil {
			return err
		}
	}
	for _, t := range tools {
		t := t
		schema := t.schema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		mt := &mcp.Tool{Name: t.name, Description: t.desc, InputSchema: schema}
		if len(t.meta) > 0 {
			mt.Meta = mcp.Meta(t.meta)
		}
		ms.AddTool(mt, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := map[string]any{}
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return mcpError("参数解析失败: " + err.Error()), nil
				}
			}
			cx := callContextFromMeta(req.Params.Meta)
			out, err := t.fn(ctx, args, cx)
			if err != nil {
				return mcpError(err.Error()), nil
			}
			return mcpResult(out), nil
		})
		if t.hot || metaBool(t.meta, "hot") {
			hot = append(hot, t.name)
		}
	}
	ln, err := listenLoopback()
	if err != nil {
		return err
	}
	token := strings.TrimSpace(os.Getenv(EnvMCPToken))
	if token == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			_ = ln.Close()
			return err
		}
		token = hex.EncodeToString(buf)
	}
	mux := http.NewServeMux()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return ms }, nil)
	mux.Handle("/mcp", bearerAuth(token, handler))
	srv := &http.Server{Handler: mux}
	p.httpSrv = srv
	p.mcpURL = "http://" + ln.Addr().String() + "/mcp"
	p.mcpToken = token
	go func() {
		if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			p.log.Warn("mcp serve", "err", serr)
		}
	}()
	// 等 HTTP server 可用（同一进程内 listen 已成功，通常无需等待）。
	reg := map[string]any{"url": p.mcpURL, "token": token, "hot_tools": hot}
	if p.mf != nil && strings.TrimSpace(p.mf.MCP.PreHookSubject) != "" {
		reg["pre_hook_subject"] = strings.TrimSpace(p.mf.MCP.PreHookSubject)
		if scope := strings.TrimSpace(p.mf.MCP.PreHookScope); scope != "" {
			reg["pre_hook_scope"] = scope
		}
	}
	if _, err := p.Call(context.Background(), "plugin.mcp.register", reg); err != nil {
		p.shutdownMCP()
		return err
	}
	p.mcpRunning = true
	return nil
}

// shutdownMCP 关闭本地 HTTP server（不注销；调用方持 mcpMu 或处于进程退出路径）。
func (p *Plugin) shutdownMCP() {
	if p.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = p.httpSrv.Shutdown(ctx)
		cancel()
		p.httpSrv = nil
	}
}

// Close 关闭连接（幂等）。
func (p *Plugin) Close() error {
	p.mcpMu.Lock()
	p.shutdownMCP()
	p.mcpMu.Unlock()
	if p.conn != nil {
		return p.conn.Close()
	}
	return nil
}

// metaBool 读取契约 `_meta` 中的布尔值（缺失/类型不符一律 false）。
func metaBool(meta map[string]any, key string) bool {
	v, ok := meta[key]
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

func mcpResult(v any) *mcp.CallToolResult {
	if t, ok := v.(Text); ok {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(t)}}}
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcpError("json 编码失败: " + err.Error())
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

func mcpError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}}, IsError: true}
}

func callContextFromMeta(meta mcp.Meta) CallContext {
	var cx CallContext
	if meta == nil {
		return cx
	}
	raw, ok := meta["chonkpilot"]
	if !ok || raw == nil {
		return cx
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return cx
	}
	_ = json.Unmarshal(b, &cx)
	return cx
}

func bearerAuth(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.TrimSpace(got) != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// matchTopic 支持 `>` / `*` / 精确前缀。
func matchTopic(pattern, topic string) bool {
	if pattern == "" || pattern == ">" || pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, ">") {
		return strings.HasPrefix(topic, strings.TrimSuffix(pattern, ">"))
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(topic, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == topic
}

// DefaultDataDir 返回插件数据目录（宿主注入，缺省 = 当前目录下 .data）。
func DefaultDataDir() string {
	if v := strings.TrimSpace(os.Getenv(EnvDataDir)); v != "" {
		return v
	}
	return filepath.Join(".", ".data")
}
