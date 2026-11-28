// Provider：spawned / proxied（官方 modelcontextprotocol/go-sdk client 代理转发）。
// L5（2026-10-21）：gateway 不再持有进程内能力源 —— 所有工具/原语均来自本层的下游 client。
// 对齐 21-llm-server：gateway 不扫描目录，工具来源仅注册的下游 server + 自身注册工具表。
//
// spawned http/sse（runtime + url）：网关 spawn 子进程 → 轮询 url 就绪 → 建 client 连接；
// 进程由网关自持（Close kill / 意外退出 → failed 通知）。仅 runtime（无 url）= stdio client
// （子进程由官方 SDK CommandTransport 内部管理，无退出观测）。纯 url = proxied 只连不拉。
package mcpgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lsong98sh/chonkpilot-util/sandbox"
	"github.com/lsong98sh/chonkpilot-util/winproc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Provider 是工具提供方统一接口（tools-only）。
type Provider interface {
	// Name 返回来源名（dir / spawned:<id> / proxied:<id>）。
	Name() string
	// ListTools 返回全量工具定义（网关启动缓存）。
	ListTools(ctx context.Context) ([]*mcp.Tool, error)
	// Call 执行工具（超时/异步由执行池 execPool 编排）。
	Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error)
	// Invalidate 作废当前连接/子进程（kill stdio 子进程 / 断连），并**恒**重建（respawn + 重连）。
	// 返回 rebuilt = 是否已重建（false = 重建失败，provider 暂不可用，需 unregister/register
	// 或 reload 恢复）。内存 provider 为 no-op（返回 true）。
	Invalidate(ctx context.Context) (rebuilt bool, err error)
	// Terminate 是「取消 → 真停」的**按执行线统一入口**（onTaskCancel 调用；决策 42 §2 (241)）：
	//   - spawned / 纯远程代理（proxyProvider）→ kill + respawn（纯远程无自持子进程 → 仅断请求，
	//     对端进程可能继续运行 = 语义「尽力」）；instanceID/workdir 非空且持隔离槽 → 仅作用该槽；
	//   - in-memory（memNode / registered）→ **协作式**：取消已由执行池 ctx 送达执行体
	//     （gateway 只负责「把取消送到」，真停实现仍在执行体侧，见 18 §3.1/§3.4）→ 此处 no-op。
	Terminate(ctx context.Context, instanceID, workdir string) (rebuilt bool, err error)
	// Close 释放资源（断连 / 杀子进程）。
	Close() error
}

// providerConn 是下游会话最小面：sdkConn（官方 client，connect 懒建会话）。
// meta = 调用上下文（协议 `_meta`）；nil = 不携带（第三方来源）。
type providerConn interface {
	connect(ctx context.Context) error
	ListTools(ctx context.Context) ([]*mcp.Tool, error)
	Call(ctx context.Context, tool string, args map[string]any, meta mcp.Meta, progressToken string) (*mcp.CallToolResult, error)
	Close() error
}

// sandboxOnFunc 报告某外部 MCP（entry）当前是否开启 agentbox 沙箱。由 gateway 注入
// （读实时开关表 usr `tool_sandbox.mcps`，key = entry.SandboxName()）；nil = 一律不注入
// （独立单测 / 未接线）。见 tooloverride.go SetSandboxOverrides。
type sandboxOnFunc func(entry *ServerEntry) bool

// sdkConn 官方 SDK client 会话（stdio CommandTransport / http StreamableClientTransport /
// sse 旧式 SSEClientTransport）。
type sdkConn struct {
	mu     sync.Mutex // 保护 ss/closed：Connect 与 Close 可并发（关停与热接入交错）
	dialMu sync.Mutex // 串行化握手：同一连接不重复建会话
	cli    *mcp.Client
	tr     mcp.Transport
	ss     *mcp.ClientSession
	closed bool
}

// errSDKConnClosed 表示握手期间连接已被关闭（不再挂载新会话）。
var errSDKConnClosed = errors.New("connection closed")

// session 返回当前会话（nil = 未连接/已关闭）。
func (c *sdkConn) session() *mcp.ClientSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ss
}

func (c *sdkConn) connect(ctx context.Context) error {
	c.dialMu.Lock()
	defer c.dialMu.Unlock()
	// 预连接会话（entry.Session，L5 装配方注入）：已握手 → 无需再连。
	if c.session() != nil {
		return nil
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return errSDKConnClosed
	}
	ss, err := c.cli.Connect(ctx, c.tr, nil)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed || c.ss != nil {
		closed = c.closed
		c.mu.Unlock()
		_ = ss.Close() // 关停/并发握手胜出：本次会话不再挂载
		if closed {
			return errSDKConnClosed
		}
		return nil
	}
	c.ss = ss
	c.mu.Unlock()
	return nil
}

func (c *sdkConn) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	ss := c.session()
	if ss == nil {
		return nil, fmt.Errorf("not connected")
	}
	// 官方 server 分页（默认 1000/页）：聚合器语义 = 全量，跟随 cursor 收齐
	var out []*mcp.Tool
	cursor := ""
	for {
		res, err := ss.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, res.Tools...)
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
}

func (c *sdkConn) Call(ctx context.Context, tool string, args map[string]any, meta mcp.Meta, progressToken string) (*mcp.CallToolResult, error) {
	ss := c.session()
	if ss == nil {
		return nil, fmt.Errorf("not connected")
	}
	params := &mcp.CallToolParams{Name: tool, Arguments: args, Meta: meta}
	if progressToken != "" {
		// L8：progressToken = call_id → 下游 notifications/progress 按 token 精确路由回该调用。
		params.SetProgressToken(progressToken)
	}
	return ss.CallTool(ctx, params)
}

func (c *sdkConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	ss := c.ss
	c.ss = nil
	c.mu.Unlock()
	if ss != nil {
		return ss.Close()
	}
	return nil
}

// ── 原语面（prompts / resources；L5：gateway 不再持有能力源，原语经下游标准 client 聚合）──

// ListPrompts 列出下游 prompts（含 skill，_meta.type 区分；跟随 cursor 收齐）。
func (c *sdkConn) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	ss := c.session()
	if ss == nil {
		return nil, fmt.Errorf("not connected")
	}
	var out []*mcp.Prompt
	cursor := ""
	for {
		res, err := ss.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, res.Prompts...)
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
}

// GetPrompt 取单个 prompt 渲染结果。
func (c *sdkConn) GetPrompt(ctx context.Context, name string) (*mcp.GetPromptResult, error) {
	ss := c.session()
	if ss == nil {
		return nil, fmt.Errorf("not connected")
	}
	return ss.GetPrompt(ctx, &mcp.GetPromptParams{Name: name})
}

// ListResources 列出下游 resources（跟随 cursor 收齐）。
func (c *sdkConn) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	ss := c.session()
	if ss == nil {
		return nil, fmt.Errorf("not connected")
	}
	var out []*mcp.Resource
	cursor := ""
	for {
		res, err := ss.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, res.Resources...)
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
}

// ReadResource 读取单个 resource。
func (c *sdkConn) ReadResource(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	ss := c.session()
	if ss == nil {
		return nil, fmt.Errorf("not connected")
	}
	return ss.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
}

// ─── proxyProvider（spawned / proxied：标准 MCP client 转发） ─────────────

// connSlot 是一条下游连接槽（= 动态池里的**一个实例**）：conn = 标准 MCP client 会话；
// cmd/done 仅 spawned http/sse（网关自持子进程）时非 nil；纯 stdio spawned 的子进程由官方
// SDK CommandTransport 内部管理。
// L6（2026-10-28 改「动态池」）：isolate=true → 键 = `(workdir, exe)` 的动态实例池（pool.go：
// 实例数按需 0..maxConcurrent、每键等待队列、调用结束 1s 交接护栏）；isolate=false → 全 server
// 仅共享槽一条（行为与改前一致）。
//
// L6.2（2026-10-21）：进程句柄/退出观测拆为 procSlot（cmd/done/exited/selfHeld），
// 连接槽只持会话/管道 → closeConn（L2 关连接）与 killProcess（L3 杀进程树）可分别作用。
type procSlot struct {
	cmd *exec.Cmd
	// done 仅网关自持子进程（spawned http/sse）非 nil：Wait 结果（缓冲通道）。
	done chan error
	// exited 由 Wait goroutine 置位（原子）：替代无同步读 cmd.ProcessState（C-42），
	// 供 Close / waitEndpointReady 无竞争判断进程是否已退出。
	exited *atomic.Bool
	// selfHeld = 网关自持子进程（spawned http/sse：Close/WaitExit 直接 kill/观测）。
	// false = stdio：子进程由官方 SDK CommandTransport 管理（此处只保留句柄供 L3 杀进程树）。
	selfHeld bool
}

type connSlot struct {
	workdir  string // 归属 workdir（"" = 共享槽：isolate=false / 控制面 ListTools）
	conn     providerConn
	proc     *procSlot
	closing  atomic.Bool  // 主动关闭/重建中 → 退出观测静默
	lastUsed atomic.Int64 // 最近使用时刻（unix nano；诊断用）
	inFlight atomic.Int32 // 在飞调用数（0 = 空闲，可移交；>0 不回收）
	// destroyed 标记该实例已销毁（幂等收口：调用结束的 release / 退出观测 / 取消阶梯
	// 三条路径可能同时到达，仅第一条生效）。
	destroyed atomic.Bool
	// cancelling 标记该槽「取消中 / 不可复用」（取消阶梯 L0 立即置位，D-68）：
	// 宽限窗口内任何并发调用都不得复用该槽——池取用跳过、释放不再入 idle、
	// 共享槽取用等换代（见 sharedSlot），避免新调用叠到待关闭/待杀的进程上。
	cancelling atomic.Bool
	// kpool 反向指向所属动态池键（nil = 共享槽 / per-call 独占槽）。
	kpool *keyPool
	// gen 是本槽的代际号（创建时由 proxyProvider.genSeq 分配；Invalidate 重建递增）。
	// 退出观测（monitorSpawned）用它判定某次退出是否已被重建路径认领：捕获代际 ≠ 当前共享槽
	// 代际 = 该槽已被替换（主动 kill 的结果），而非「意外退出」（修复 closing 复位时序竞态）。
	gen uint64
	// key 是本槽的池键（"" = 共享槽；`call\x00<call_id>` = per-call 槽）；供 in-flight
	// 注册表记录 slot_id（L8）与连带取消定位（L7）。
	key string
}

// slotID 返回 in-flight 注册表使用的槽标识（池键 + 代际）。
func (s *connSlot) slotID() string { return fmt.Sprintf("%s#%d", s.key, s.gen) }

// processExited 报告自持子进程是否已 Wait 完成（原子标志；无进程/无观测时恒 false）。
func (s *connSlot) processExited() bool {
	return s.proc != nil && s.proc.exited != nil && s.proc.exited.Load()
}

// closeConn 只关连接/会话（取消阶梯 L2；不杀进程）。
func (s *connSlot) closeConn() {
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

// killProcess 终止该槽的**进程树**（取消阶梯 L3；stdio 与自持 spawned 均适用）。
// 返回是否实际下达了杀进程动作。
func (s *connSlot) killProcess() bool {
	if s.proc == nil || s.proc.cmd == nil || s.proc.cmd.Process == nil {
		return false
	}
	pid := s.proc.cmd.Process.Pid
	if pid <= 0 {
		return false
	}
	_ = winproc.KillTree(pid)
	return true
}

// poolKeyFor 已随「动态池」改造移除（2026-10-28）：池键 = (workdir, exe)，provider 内 exe 固定，
// 故键即 workdir（实例维度与等待队列见 pool.go）。旧 `(instance_id, workdir)` 复合键不再使用——
// 同 workdir 的不同 instance 共享同一实例集合（取消按 call_id 精确定位，不再按 instance 分池）。

// ─── L8 在飞调用注册表 / 通知路由 ─────────────────────────────────────────

// ProgressEvent 是一次下游进度通知（已按 progressToken 归位到具体调用）。
type ProgressEvent struct {
	CallID     string    `json:"call_id"`
	SlotID     string    `json:"slot_id,omitempty"`
	Server     string    `json:"server,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	InstanceID string    `json:"instance_id,omitempty"`
	Progress   float64   `json:"progress"`
	Total      float64   `json:"total,omitempty"`
	Message    string    `json:"message,omitempty"`
	At         time.Time `json:"at"`
}

// NotifyHandlers 是下游上行通知的装配方回调（L8）：Progress 按 call_id 投递给该调用；
// Elicit 按 progressToken（可能为空）投递。零值 = 未注入（progress 丢弃并 warn，elicitation 不注册 handler）。
type NotifyHandlers struct {
	Progress func(ProgressEvent)
	Elicit   func(callID string, req *mcp.ElicitRequest) (*mcp.ElicitResult, error)
}

// inflightCall 是**调用级**在飞登记（替代纯计数）：供 progressToken 路由（L8）与取消定位（L7）。
type inflightCall struct {
	callID    string
	slot      *connSlot
	slotID    string
	tool      string
	instance  string
	workdir   string
	startedAt time.Time

	mu        sync.Mutex
	phase     string // running / cancelled / killing
	cancelled bool
	// completed = 该调用**由对端应答而结束**（conn.Call 返回时 ctx 未被撤销）。取消阶梯只有
	// 据此才判「优雅结束」——ctx 取消后 go-sdk 的 AsyncCall.Await 立刻返回 ctx.Err()（本地
	// 中止，服务端可能仍在跑），不能作为「已结束」的证据（D-68：曾因此在 L1 恒短路）。
	completed atomic.Bool
	// aborted = 该调用因 ctx 被撤销而返回（本地中止）。此类调用在 unregisterCall 时**保留**
	// 登记一小段时间：onTaskCancel 可能晚于执行体返回才进入取消阶梯，须仍能定位该调用与槽。
	aborted  atomic.Bool
	err      error    // 终止原因（slot_killed 等）
	cascaded []string // 被本调用连带的 call_id 列表（cascade-report）
	cancel   context.CancelFunc
	done     chan struct{}
}

func (c *inflightCall) setPhase(phase string) {
	c.mu.Lock()
	c.phase = phase
	c.mu.Unlock()
}

// markKilled 记录本例被同槽其他调用的取消连带打断（L7 cascade-report）。
func (c *inflightCall) markKilled(cause string, cascaded []string) {
	c.mu.Lock()
	c.cancelled = true
	c.phase = "killed"
	c.err = &CallError{Kind: ErrKindSlotKilled, CallIDs: cascaded, Cause: cause}
	c.mu.Unlock()
}

// CancelReport 是取消阶梯的执行结果（L7）：各层是否生效 + 连带受影响的 call_id。
type CancelReport struct {
	CallID     string   `json:"call_id"`
	Graceful   bool     `json:"graceful"`           // L0/L1：协议取消送达且宽限期内**对端应答**使调用自行结束
	ConnClosed bool     `json:"conn_closed"`        // L2：已关闭连接/会话
	Killed     bool     `json:"killed"`             // L3：已终止 stdio 进程树
	Cascaded   []string `json:"cascaded,omitempty"` // 同槽被连带打断的在飞 call_id（cascade-report）
}

// CallCanceller 是「按调用取消」的可选能力（L7）：proxyProvider 实现；未实现者（in-memory /
// 注册型）由调用方回落既有 Terminate（协作式）。**不加入 Provider 接口**，避免破坏既有实现。
type CallCanceller interface {
	CancelCall(ctx context.Context, callID string, grace time.Duration) (CancelReport, error)
}

// CallWithIDProvider 是 Call 的**可选**扩展：在实际登记 in-flight 后（冲突时 call_id 已加
// `#n`）同步通知调用方实际 id，并在调用结束时返回它。执行池据此把实际 id 写入
// ExecTask.CallID（取消 / progressToken / 池键共用同一标识）。
//
// **不加入 Provider 接口**：保持既有 `Call(ctx, tool, args)` 签名不动，宿主/测试的既有
// Provider 实现无需改动；未实现本接口的 provider 由调用方回落 Call（CallID 保持基名）。
type CallWithIDProvider interface {
	CallWithID(ctx context.Context, tool string, args map[string]any, onRegistered func(callID string)) (*mcp.CallToolResult, string, error)
}

// 错误 kind（L6/L7/L8；设计稿 §6.1）。
const (
	ErrKindPoolTimeout  = "pool_timeout"  // 并发已满且排队超时
	ErrKindSlotKilled   = "slot_killed"   // 同槽进程被取消连带终止
	ErrKindServerExited = "server_exited" // 下游进程已退出（保留口径）
)

// CallError 是带 kind 的调用错误（供 ExecSink/任务层按 kind 判定，不止看文本）。
type CallError struct {
	Kind    string   `json:"kind"`
	CallIDs []string `json:"call_ids,omitempty"`
	Cause   string   `json:"cause,omitempty"`
	Err     error    `json:"-"`
}

func (e *CallError) Error() string {
	msg := e.Kind
	if e.Cause != "" {
		msg += ": " + e.Cause
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *CallError) Unwrap() error { return e.Err }

// ErrorKind 返回错误的 kind（非 CallError → ""）。
func ErrorKind(err error) string {
	var ce *CallError
	if errors.As(err, &ce) {
		return ce.Kind
	}
	return ""
}

func (s *connSlot) touch() { s.lastUsed.Store(time.Now().UnixNano()) }

// connect 建立该槽连接：spawned http/sse 先等 url 就绪，再 Connect（含 initialize 握手）。
func (s *connSlot) connect(ctx context.Context, endpoint string) error {
	if s.proc != nil && s.proc.selfHeld {
		if err := waitEndpointReady(ctx, endpoint, s.proc.exited); err != nil {
			return fmt.Errorf("wait spawned endpoint: %w", err)
		}
	}
	if s.conn == nil {
		return fmt.Errorf("no transport connection")
	}
	if err := s.conn.connect(ctx); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	return nil
}

// Close 释放该槽：下游 client 净断（先于 kill，避免断开噪音）→ 自持子进程 kill。
// 子进程已自行退出（崩溃监测路径）时跳过 client.Close（通道已死）。
func (s *connSlot) Close() error {
	s.closing.Store(true)
	if s.conn != nil && (s.proc == nil || !s.processExited()) {
		_ = s.conn.Close()
	}
	// 仅网关自持子进程（spawned http/sse）在此 kill；stdio 子进程归 SDK 管理（其 Close 已
	// 完成关 stdin → 等待 → 终止），L3 的进程树强杀走 killProcess（CancelCall）。
	if s.proc != nil && s.proc.selfHeld && s.proc.cmd != nil && s.proc.cmd.Process != nil {
		_ = s.proc.cmd.Process.Kill()
	}
	return nil
}

// proxyProvider 是 spawned（runtime 拉起）或 proxied（url 连接）下游的代理。
// 共享槽（p.shared）承担控制面（首连/ListTools/无 workdir 回落）；isolate=true 时调用面走
// 按 workdir 分键的**动态实例池**（pool.go；键 = (workdir, exe)，provider 内 exe 固定）。
// p.mu 保护 keys / callSlots 两张表；建连在各键锁外进行（不同键互不阻塞）。
type proxyProvider struct {
	name     string
	entry    *ServerEntry // 进程规格（Invalidate respawn / 池内新实例建连复用）
	kind     string       // spawned / proxied
	endpoint string       // http/sse 连接点（url，就绪轮询用）
	inject   bool         // 来源=builtin → 调用携带 _meta 内部上下文；user（第三方）→ 不携带
	isolate  bool         // 按 workdir 动态池（ServerEntry.IsolateEnabled() 且无预连接会话）
	// sandboxOn 报告该 MCP 当前是否开启 agentbox 沙箱（stdio spawn 时按 entry 名查
	// usr `tool_sandbox.mcps`）；nil = 不注入。见 buildConn。
	sandboxOn sandboxOnFunc
	// sandboxDirs 取某 workdir 的可写白名单（宿主注入；C3：经 `_meta.chonkpilot.sandbox` 下发给
	// 内置插件）。nil = 不注入该字段（保持旧行为）。
	sandboxDirs func(workdir string) []SandboxRule
	// connTimeout 是建连/重连超时（复用既有 Params.CallTimeout，≤0 → 60s；**不新增配置键**）。
	connTimeout time.Duration
	logf        func(string, ...any)

	// ── L6 池化配置（ServerEntry 透传；缺省值见 PoolKeyMode 等方法）──
	poolMode      string        // shared（缺省）| call（每调用独占实例）
	maxConcurrent int           // 每键实例上限（= 同键在途调用上限；缺省 5，且 ≤ Params.MaxTasks）
	grace         time.Duration // 取消阶梯 L1 宽限期
	queueTimeout  time.Duration // 同键排队超时（pool_timeout）
	handoffWait   time.Duration // 实例释放后的交接护栏（缺省 1s；非配置键）
	sem           chan struct{} // 并发信号量（仅 isolate=false / pool_key=call 生效）
	spawnSeq      atomic.Uint64 // 实例创建计数（诊断/单测断言「不新增 spawn」）

	// ── L8 通知路由 ──
	callMu   sync.Mutex
	calls    map[string]*inflightCall // call_id → 在飞调用（progress/取消共用）
	callSeq  atomic.Uint64            // 无 tool_call_id 时的 call_id 序号
	handlers NotifyHandlers           // 进度/elicitation 上行回调（装配方注入；零值 = 丢弃）
	// clientHooks 注入 sdkConn（建连时）；nil = 不注册通知 handler（elicitation 不声明能力）。
	clientHooks *clientHooks

	mu sync.Mutex
	// rebuildMu 串行化 Invalidate 的「作废 + 重建」（C-52）：monitorSpawned 与取消路径
	// （Terminate→InvalidateScoped→Invalidate）并发进入会各自 spawn，后写 shared 覆盖前者 → 孤儿进程。
	// 锁序：rebuildMu → mu（Invalidate 内 closePooled 取 mu）；无反向路径（持 mu 者不取 rebuildMu）。
	rebuildMu sync.Mutex
	// sharedMu 保护 sharedCh（共享槽换代广播）：取消阶梯把共享槽标记「取消中」后，
	// 并发调用经 sharedSlot 等换代，而不是复用即将关闭/被杀的槽（D-68）。
	sharedMu  sync.Mutex
	sharedCh  chan struct{}            // 共享槽换代/解除标记时关闭并替换
	shared    atomic.Pointer[connSlot] // 共享槽（isolate=false 的唯一连接；always 建；Invalidate 原地换新）
	keys      map[string]*keyPool      // workdir → 该键的动态池（isolate=true；见 pool.go）
	callSlots map[string]*connSlot     // pool_key=call：call_id 键 → 独占实例
	genSeq    atomic.Uint64            // 代际序号（每次重建递增；见 connSlot.gen / WaitExit）

	closing  atomic.Bool // 网关主动关闭/重建中（Close/Invalidate）→ 退出观测静默
	stopCh   chan struct{}
	stopOnce sync.Once
}

// newProxyProvider 建立下游 MCP client（stdio / http / sse）。
// transport 缺省推断（对齐 26-mcp-gateway）：url 存在 → http（runtime+url = spawn 后连 url）；
// 仅 runtime → stdio。
// callTimeout 复用为**建连/重连超时**（既有项，不新增配置键）；<=0 时按全局默认 60s。
// maxTasks = Params.MaxTasks（>0 时把每键实例上限夹到 min(maxConcurrent, maxTasks)）。
func newProxyProvider(entry *ServerEntry, callTimeout time.Duration, maxTasks int, logf func(string, ...any), sandboxOn sandboxOnFunc, handlers ...NotifyHandlers) (*proxyProvider, error) {
	kind := "proxied"
	if entry.Runtime != "" {
		kind = "spawned"
	}
	connTimeout := callTimeout
	if connTimeout <= 0 {
		connTimeout = 60 * time.Second // 与 Params.CallTimeout 默认一致
	}
	maxConc := entry.MaxConcurrentOrDefault()
	if maxTasks > 0 && maxTasks < maxConc {
		maxConc = maxTasks // 实例数不超过执行池任务上限（不新增配置键）
	}
	p := &proxyProvider{name: entry.ID, entry: entry, kind: kind, endpoint: entry.URL,
		// 预连接会话（entry.Session，装配方的进程内能力源）= 单一共享会话，不参与动态池
		// （否则「调用结束销毁实例」会把装配方交来的会话关掉）。
		inject: entry.IsBuiltin(), isolate: entry.IsolateEnabled() && entry.Session == nil,
		sandboxOn: sandboxOn, connTimeout: connTimeout, logf: logf,
		poolMode: entry.PoolKeyMode(), maxConcurrent: maxConc, grace: entry.GraceOrDefault(),
		queueTimeout: defaultPoolQueueTimeout, handoffWait: defaultHandoffWait,
		calls: map[string]*inflightCall{}, keys: map[string]*keyPool{},
		callSlots: map[string]*connSlot{}, stopCh: make(chan struct{})}
	if len(handlers) > 0 {
		p.handlers = handlers[0]
	}
	p.sem = make(chan struct{}, p.maxConcurrent)
	if p.handlers.Progress != nil || p.handlers.Elicit != nil {
		p.clientHooks = &clientHooks{progress: p.routeProgress, elicit: p.routeElicit}
	}
	shared, err := buildSlot(entry, sandboxOn, "", logf, p.clientHooks)
	if err != nil {
		return nil, err
	}
	shared.gen = p.genSeq.Add(1) // 代际 1（genSeq 同步推进；后续 Invalidate 自 2 起递增）
	p.shared.Store(shared)
	// 不启动任何空闲回收 goroutine：动态池**无 free 队列 / 无空闲 TTL / 无后台回收线程**
	// （清理只剩「1s 内无同键等待即销毁 / 进程自退即移出 / 整键清」三条，见 pool.go）。
	return p, nil
}

// defaultPoolQueueTimeout 是并发排队上限（L6.4）：超过即返回 pool_timeout，避免无限占用调用方。
// 非配置键（设计稿未列），单测可直改 provider.queueTimeout。
const defaultPoolQueueTimeout = 30 * time.Second

// clientHooks 把下游 client 的上行通知回调注入 sdkConn（L8）：progress 按 token 路由、
// elicitation 按 token 路由。nil = 不注册（progress 丢弃、elicitation 不声明能力）。
type clientHooks struct {
	progress func(token string, params *mcp.ProgressNotificationParams)
	elicit   func(token string, req *mcp.ElicitRequest) (*mcp.ElicitResult, error)
}

// buildSlot 按 entry 规格构建一个连接槽（含 spawned http/sse 的自持子进程）。
// 供首建共享槽、池内按 (instance, workdir) 懒建复用。logf 用于子进程 stderr 接入（C-58）。
// sandboxEnabled 判定某 MCP 条目是否施加进程级写隔离：
//   - 仅 stdio（http/sse 无网关侧子进程）；
//   - 开关未配置（sandboxOn=nil）→ **默认开启**；
//   - 已配置 → 按 usr `tool_sandbox.mcps` 的实际开关。
func sandboxEnabled(entry *ServerEntry, sandboxOn sandboxOnFunc) bool {
	if entry == nil || entry.TransportName() != "stdio" {
		return false
	}
	if sandboxOn == nil {
		return true
	}
	return sandboxOn(entry)
}

func buildSlot(entry *ServerEntry, sandboxOn sandboxOnFunc, workdir string, logf func(string, ...any), hooks ...*clientHooks) (*connSlot, error) {
	// 进程级写隔离的「允许写目录」须先打 Low IL 标签，否则 Low IL 子进程对其只能读不能写。
	// stdio 才做（http/sse 无网关侧 stdio 子进程）；每槽一次（不随每次工具调用重复 icacls）。
	if workdir != "" && sandboxEnabled(entry, sandboxOn) {
		ensureLowILWritableRoots(entry.ID, workdir, entry.SandboxDirs, logf)
	}
	conn, cmd, done, exited, err := buildConn(entry, sandboxOn, logf, hooks...)
	if err != nil {
		return nil, err
	}
	s := &connSlot{workdir: workdir, conn: conn, proc: newProcSlot(entry, cmd, done, exited)}
	s.touch()
	return s, nil
}

// newProcSlot 组装进程槽：selfHeld = 网关自持（非 stdio：spawned http/sse 由本层 Wait/kill）；
// stdio 的 cmd 由 SDK CommandTransport Start/Wait，此处只保留句柄供 L3 杀进程树。
func newProcSlot(entry *ServerEntry, cmd *exec.Cmd, done chan error, exited *atomic.Bool) *procSlot {
	if cmd == nil && done == nil && exited == nil {
		return nil
	}
	return &procSlot{cmd: cmd, done: done, exited: exited, selfHeld: entry.TransportName() != "stdio"}
}

// ensureLowILWritableRoots 给 stdio 子进程的允许写目录打 Low IL 标签：
// 槽位 workdir + .chonkpilot/tmp（内置默认）+ SandboxDirs 中 writable=true 的目录
// （prj security-* 用户配置 + server 侧合并的默认项，G-75）。
// 打标失败只记 warn 并继续：失败时该目录写会被 OS 拒绝（安全方向 fail-closed），服务仍可读可用。
func ensureLowILWritableRoots(serverID, workdir string, sandboxDirs []SandboxRule, logf func(string, ...any)) {
	warnf := func(format string, args ...any) {
		if logf != nil {
			logf(format, args...)
		}
	}
	seen := map[string]bool{}
	var dirs []string
	add := func(dir string) {
		d := strings.TrimSpace(dir)
		if d == "" || seen[strings.ToLower(d)] {
			return
		}
		seen[strings.ToLower(d)] = true
		dirs = append(dirs, d)
	}
	add(workdir)
	tmpDir := filepath.Join(workdir, ".chonkpilot", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		warnf("[gateway] %s: create sandbox tmp dir %q failed: %v（跳过该目录打标）", serverID, tmpDir, err)
	} else {
		add(tmpDir)
	}
	for _, d := range WritableRoots(sandboxDirs) {
		add(d)
	}
	for _, dir := range dirs {
		if err := sandbox.EnsureLowIL(dir); err != nil {
			if errors.Is(err, sandbox.ErrUnsupportedPlatform) {
				return // 平台不支持进程级写隔离：静默（不是失败）
			}
			warnf("[gateway] %s: low-IL tag %q failed: %v（该目录对沙箱子进程不可写）", serverID, dir, err)
		}
	}
}

// buildConn 按 entry 规格构建一个下游连接（及 spawned http/sse 的自持子进程）。
func buildConn(entry *ServerEntry, sandboxOn sandboxOnFunc, logf func(string, ...any), hooks ...*clientHooks) (providerConn, *exec.Cmd, chan error, *atomic.Bool, error) {
	// 预连接会话（L5）：装配方已把进程内能力源连成 ClientSession → 直接复用（无子进程）。
	if entry.Session != nil {
		return &sdkConn{ss: entry.Session}, nil, nil, nil, nil
	}
	var hk *clientHooks
	if len(hooks) > 0 {
		hk = hooks[0]
	}
	transportName := entry.TransportName()
	switch transportName {
	case "stdio", "http", "sse":
	default:
		return nil, nil, nil, nil, fmt.Errorf("unknown transport %q", transportName)
	}
	// 显式 http/sse 必须有 url（runtime+url = spawn 后就绪再连；纯 url = proxied）。
	// 缺 url 时旧实现会先 spawn 再连空端点（必然失败）→ 此处前置明确报错，不 spawn。
	if transportName != "stdio" && strings.TrimSpace(entry.URL) == "" {
		return nil, nil, nil, nil, fmt.Errorf("transport %q needs url（server %q）", transportName, entry.ID)
	}

	// spawned http/sse：先拉起子进程（connect 时再轮询 url 就绪）
	var cmd *exec.Cmd
	var done chan error
	var exited *atomic.Bool
	needsSpawn := entry.Runtime != "" && (transportName == "http" || transportName == "sse")
	if needsSpawn {
		c, d, ex, err := startProcess(entry, logf)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("spawn %q: %w", entry.ID, err)
		}
		cmd, done, exited = c, d, ex
	}

	var conn providerConn
	switch transportName {
	case "stdio":
		argv, err := spawnArgv(entry)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		proc := exec.Command(argv[0], argv[1:]...)
		proc.SysProcAttr = winproc.SysProcAttr()
		// 进程级写隔离（stdio 才做；http/sse 无网关侧进程可管）：Low IL 令牌挂到 cmd 上，
		// 由官方 SDK CommandTransport 负责 Start。非 Windows 平台跳过（无该能力）。
		// 开关关闭（usr tool_sandbox.mcps=false）→ 不施加 Low IL。
		if sandboxEnabled(entry, sandboxOn) {
			if err := sandbox.Prepare(proc, sandbox.Spec{}); err != nil && !errors.Is(err, sandbox.ErrUnsupportedPlatform) {
				return nil, nil, nil, nil, fmt.Errorf("gateway: 施加 Low IL 沙箱失败: %w", err)
			}
		}
		if entry.Cwd != "" {
			proc.Dir = entry.Cwd // stdio 子进程工作目录（与 startProcess 同语义）
		}
		proc.Env = processEnv(entry)
		cli := mcp.NewClient(&mcp.Implementation{Name: "chonkpilot-mcp-gateway", Version: "0.1.0"}, clientOptions(hk))
		conn = &sdkConn{cli: cli, tr: &mcp.CommandTransport{Command: proc}}
		// 保留句柄（Process 由 SDK Start 后填充）：L7 L3 需按 pid 终止进程树。
		cmd = proc
	case "http", "sse":
		// http = streamable HTTP（2025-03-26 规范，自定义 SSE 常连可选）；
		// sse = 旧式 SSE（2024-11-05 规范：GET 常连 + endpoint 事件 + POST 上行）。
		// 两者协议不同，必须用各自 transport（旧实现统一走 StreamableClientTransport →
		// 旧式 SSE 端点连不上）。
		httpClient := http.DefaultClient
		if len(entry.Headers) > 0 {
			// SDK 未提供附加请求头字段 → 经自定义 http.Client RoundTripper 注入
			httpClient = &http.Client{Transport: &headerRoundTripper{base: http.DefaultTransport, headers: entry.Headers}}
		}
		cli := mcp.NewClient(&mcp.Implementation{Name: "chonkpilot-mcp-gateway", Version: "0.1.0"}, clientOptions(hk))
		if transportName == "sse" {
			conn = &sdkConn{cli: cli, tr: &mcp.SSEClientTransport{Endpoint: entry.URL, HTTPClient: httpClient}}
		} else {
			conn = &sdkConn{cli: cli, tr: &mcp.StreamableClientTransport{Endpoint: entry.URL, HTTPClient: httpClient}}
		}
	}
	return conn, cmd, done, exited, nil
}

// clientOptions 组装下游 client 的通知回调（L8）：
//   - ProgressNotificationHandler：收到 notifications/progress → 按 token 路由（未命中丢弃 + warn）；
//   - ElicitationHandler：仅在装配方注入 Elicit 回调时注册（否则**不声明** elicitation 能力，
//     避免第三方 server 发起无人处理的请求）。
func clientOptions(hk *clientHooks) *mcp.ClientOptions {
	if hk == nil || (hk.progress == nil && hk.elicit == nil) {
		return nil
	}
	opts := &mcp.ClientOptions{}
	if hk.progress != nil {
		opts.ProgressNotificationHandler = func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			if req == nil || req.Params == nil {
				return
			}
			hk.progress(tokenString(req.Params.ProgressToken), req.Params)
		}
	}
	if hk.elicit != nil {
		opts.ElicitationHandler = func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			if req == nil || req.Params == nil {
				return nil, fmt.Errorf("elicitation: empty request")
			}
			return hk.elicit(tokenString(req.Params.GetProgressToken()), req)
		}
	}
	return opts
}

// tokenString 归一 progressToken（协议允许 string / 数字）为字符串（非 string 数字用十进制文本；
// 其他类型返回空串 = 无法路由 → 丢弃）。
func tokenString(tok any) string {
	switch v := tok.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

// headerRoundTripper 给下行请求注入附加头（StreamableClientTransport 未提供 Headers 字段，
// 以自定义 Transport 等效 mark3labs transport.WithHTTPHeaders/WithHeaders 语义）。
type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	return t.base.RoundTrip(req)
}

// spawnArgv 组装 spawn 的 exec 参数数组：runtime 为**单个 token**（可执行/解释器，
// 可为含空格的完整路径），args 逐个原样透传——**不做任何 shell/引号解析**
// （对齐 mcp-server 工具契约的 runtime/args 语义：args = 传给子进程的 argv）。
func spawnArgv(e *ServerEntry) ([]string, error) {
	rt := strings.TrimSpace(e.Runtime)
	if rt == "" {
		return nil, fmt.Errorf("spawned transport needs runtime")
	}
	return append([]string{rt}, e.Args...), nil
}

// startProcess 按 entry.runtime/args 拉起子进程（env/cwd 生效），返回进程、Wait 结果通道与
// 退出标志（exited 由 Wait goroutine 原子置位，供无竞争读取，C-42）。logf 用于把子进程 stderr
// 逐行接入日志（-H windowsgui 下 stderr 不可见，启动/崩溃留痕，C-58）。
func startProcess(e *ServerEntry, logf func(string, ...any)) (*exec.Cmd, chan error, *atomic.Bool, error) {
	argv, err := spawnArgv(e)
	if err != nil {
		return nil, nil, nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = winproc.SysProcAttr()
	if e.Cwd != "" {
		cmd.Dir = e.Cwd
	}
	cmd.Env = processEnv(e)
	// C-58：子进程 stderr 逐行转日志（nil logf → 仅消费管道不输出，避免子进程写满管道阻塞）。
	cmd.Stderr = &lineLogWriter{logf: logf, prefix: fmt.Sprintf("[gateway] spawned %s stderr:", e.ID)}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, err
	}
	done := make(chan error, 1)
	exited := &atomic.Bool{}
	go func() {
		err := cmd.Wait()
		exited.Store(true) // 先置退出标志（原子），再投递结果通道
		done <- err
	}()
	return cmd, done, exited, nil
}

// processEnv 组装 spawned 子进程环境变量：os.Environ() 基线 + entry.Env（K=V），
// 值经 expandVars 展开 %VAR% 与 ${VAR}（沿用 servers.list 字段同一展开函数；未定义变量
// 展开为空串，与 os.Expand/os.Getenv 既有语义一致）。无 env → nil（继承父进程环境）。
func processEnv(e *ServerEntry) []string {
	if len(e.Env) == 0 {
		return nil
	}
	env := make([]string, 0, len(e.Env))
	for _, kv := range e.Env {
		env = append(env, expandVars(kv))
	}
	return append(os.Environ(), env...)
}

// waitEndpointReady 等待 url 的 TCP 端点可连（transport-safe：http/sse 均可），
// 或 ctx 超时 / 子进程提前退出（exited 原子标志，替代无同步读 cmd.ProcessState，C-42）。
//
// 2026-11-06（统一异步执行专题稿 §10.1）：探测改在**后台 goroutine** 内做指数退避
// （20ms→500ms→1s 上限），只用 time.Timer/select（**不再 time.Sleep / <-time.After 忙等**）；
// 调用方只阻塞在 select{ready, ctx.Done()}，属于「发起 + 结果信号」形态。探测 goroutine
// 只投 ready 信号，不直接改调用方状态。保留「子进程退出即失败」判据。
func waitEndpointReady(ctx context.Context, rawURL string, exited *atomic.Bool) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	ready := make(chan error, 1) // 带缓冲：探测 goroutine 永不因调用方离开而阻塞
	go func() {
		delay := 20 * time.Millisecond
		for {
			if exited != nil && exited.Load() {
				ready <- fmt.Errorf("spawned process exited before ready")
				return
			}
			conn, derr := net.DialTimeout("tcp", addr, 300*time.Millisecond)
			if derr == nil {
				_ = conn.Close()
				ready <- nil
				return
			}
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				ready <- ctx.Err()
				return
			}
			delay *= 2
			if delay > time.Second {
				delay = time.Second
			}
		}
	}()
	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// connect 建立**共享槽**连接：spawned http/sse 先等 url 就绪，再 Connect（含 initialize 握手）。
// 控制面（首连校验 / ListTools / reload）恒走共享槽；隔离槽在首次调用时懒建。
func (p *proxyProvider) connect(ctx context.Context) error {
	return p.shared.Load().connect(ctx, p.endpoint)
}

// warn 记一条告警（logf 缺省 nil → 静默）。
func (p *proxyProvider) warn(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

// errProviderClosed 表示 provider 已进入 Close/Stop（或重建窗口）→ 拒绝发起新调用。
// 隔离路径（isolate=true / pool_key=call）**不得回落共享槽**：共享槽同样处于关闭/重建中，
// 复用只会把调用发到已断的连接上（语义错误的“成功”）。
var errProviderClosed = errors.New("provider closed")

// slotFor 取本次调用应使用的实例并**占用**（返回的 release 按动态池规则收口）：
//   - isolate=false（http/sse 缺省 / 预连接会话）→ 共享槽（全 server 单连接，行为与改前一致）；
//   - isolate=true + workdir 非空 → 该 workdir 的动态池（键 = (workdir, exe)；实例数按需
//     0..maxConcurrent，同键等待队列；见 pool.go）；
//   - isolate=true 但 workdir 缺失 → **明确参数错误**（不回落共享：隔离是显式语义）；
//   - pool_key=call 但调用上下文无 call_id → **明确参数错误**（独占实例必须有键）。
//
// 建连（含 spawn + 握手，可数秒）在键锁**之外**进行——不同 workdir 互不阻塞。建连/握手失败
// → **返回错误**（不回落共享；共享槽是不同生命周期/不同隔离维度的连接，复用会破坏隔离语义）。
// 排队超时（pool_timeout）/ 键关闭 / provider 已关闭 → 明确返回错误。
func (p *proxyProvider) slotFor(ctx context.Context) (*connSlot, func(), error) {
	none := func() {}
	// L6.3：pool_key=call → 每次调用独占一条实例（键含 call_id），调用结束即销毁。
	if p.poolMode == PoolKeyCall {
		if p.closed() || p.closing.Load() {
			return nil, none, errProviderClosed
		}
		callID := strings.TrimSpace(CallIDFromContext(ctx))
		if callID == "" {
			return nil, none, fmt.Errorf("provider %s: pool_key=call requires call_id in call context", p.name)
		}
		return p.callSlotFor(ctx, callID)
	}
	if !p.isolate {
		return p.sharedSlot(ctx), none, nil
	}
	if p.closed() || p.closing.Load() {
		return nil, none, errProviderClosed
	}
	wd := strings.TrimSpace(WorkDirFromContext(ctx))
	if wd == "" {
		return nil, none, fmt.Errorf("provider %s: isolate=true requires work_dir in call context", p.name)
	}
	s, k, err := p.acquireInstance(ctx, wd)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, none, ctxErr
		}
		return nil, none, err
	}
	return s, func() { p.releaseInstance(k, s) }, nil
}

// sharedSlot 返回可用的共享槽：该槽正被取消阶梯标记「取消中」时**不复用**（D-68）——等它
// 收口换代（retire → rebuildShared 换新槽；宽限内优雅结束 → 解除标记）后重取。调用方 ctx
// 结束 / provider 停机 → 不再等，直接返回当前槽（可用性优先，不引入新的阻塞点）。
func (p *proxyProvider) sharedSlot(ctx context.Context) *connSlot {
	for {
		s := p.shared.Load()
		if s == nil || !s.cancelling.Load() {
			return s
		}
		ch := p.sharedChanged()
		// 取到通道后重查：避免「取通道」与「换代/解除标记」之间的漏唤醒。
		if cur := p.shared.Load(); cur == nil || !cur.cancelling.Load() {
			return cur
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return p.shared.Load()
		case <-p.stopCh:
			return p.shared.Load()
		}
	}
}

// sharedChanged 返回「共享槽换代/解除取消标记」广播通道（关闭即唤醒）。
func (p *proxyProvider) sharedChanged() <-chan struct{} {
	p.sharedMu.Lock()
	defer p.sharedMu.Unlock()
	if p.sharedCh == nil {
		p.sharedCh = make(chan struct{})
	}
	return p.sharedCh
}

// storeShared 换代共享槽并广播（并发调用据此重查，见 sharedSlot）。
func (p *proxyProvider) storeShared(s *connSlot) {
	p.shared.Store(s)
	p.broadcastShared()
}

// broadcastShared 广播一次共享槽状态变化（关闭当前通道并替换）。
func (p *proxyProvider) broadcastShared() {
	p.sharedMu.Lock()
	if p.sharedCh != nil {
		close(p.sharedCh)
	}
	p.sharedCh = make(chan struct{})
	p.sharedMu.Unlock()
}

// callSlotKey 组合 per-call 独占实例的键（`call\x00<call_id>`，与 workdir 键不相交）。
func callSlotKey(callID string) string { return "call\x00" + callID }

// callSlotFor 为一次调用构建**独占**实例（L6.3 pool_key=call）：建连（spawn + 握手）后入表，
// 返回的 release 在调用结束时关闭并移出（每调用一条，结束后不残留）。
// 建连/握手失败或 provider 已关闭 → **返回错误**（不回落共享连接）。
func (p *proxyProvider) callSlotFor(ctx context.Context, callID string) (*connSlot, func(), error) {
	key := callSlotKey(callID)
	p.mu.Lock()
	if s := p.callSlots[key]; s != nil { // 同 call_id 重复进入（理论不该发生）→ 复用并按占用计数
		s.inFlight.Add(1)
		p.mu.Unlock()
		return s, s.releaseFn(), nil
	}
	if p.closed() || p.closing.Load() {
		p.mu.Unlock()
		return nil, func() {}, errProviderClosed
	}
	p.mu.Unlock()

	wd := strings.TrimSpace(WorkDirFromContext(ctx))
	slot, err := buildSlot(p.entry, p.sandboxOn, wd, p.logf, p.clientHooks)
	if err == nil {
		err = slot.connect(ctx, p.endpoint)
	}
	if err != nil {
		if slot != nil {
			_ = slot.Close()
		}
		return nil, func() {}, fmt.Errorf("provider %s: build per-call conn for %s: %w", p.name, callID, err)
	}
	slot.key = key
	slot.gen = p.genSeq.Add(1)
	p.mu.Lock()
	if p.closing.Load() {
		p.mu.Unlock()
		_ = slot.Close()
		return nil, func() {}, errProviderClosed
	}
	slot.inFlight.Add(1)
	p.callSlots[key] = slot
	p.mu.Unlock()
	release := func() {
		slot.inFlight.Add(-1)
		p.destroyCallSlot(key, slot)
	}
	return slot, release, nil
}

// releaseFn 返回释放占用的闭包（仅 per-call 独占实例用：无交接、不重复 spawn）。
func (s *connSlot) releaseFn() func() { return func() { s.inFlight.Add(-1) } }

// destroyCallSlot 移除并关闭 per-call 独占实例（调用结束即销毁）。
func (p *proxyProvider) destroyCallSlot(key string, s *connSlot) {
	p.mu.Lock()
	if p.callSlots[key] == s {
		delete(p.callSlots, key)
		p.mu.Unlock()
		_ = s.Close()
		return
	}
	p.mu.Unlock()
}

// closePooled 整键清**全部**动态池键（Invalidate/Close：作废路径须覆盖全池；下次调用按
// workdir 懒建）。per-call 独占实例由 Close 另行清理（随调用结束本就销毁）。
func (p *proxyProvider) closePooled() {
	p.mu.Lock()
	keys := make([]*keyPool, 0, len(p.keys))
	for name, k := range p.keys {
		keys = append(keys, k)
		delete(p.keys, name)
	}
	p.mu.Unlock()
	for _, k := range keys {
		p.closeKey(k, "provider invalidate/close")
	}
}

func (p *proxyProvider) Name() string { return p.kind + ":" + p.name }

// SpawnedSelf 是否网关自持子进程（spawned http/sse；退出观测/Close kill 的对象）。
// 以共享槽为准（网关 monitorSpawned 的观测对象；动态池实例由 watchInstance 各自观测）。
func (p *proxyProvider) SpawnedSelf() bool {
	s := p.shared.Load()
	return s != nil && s.proc != nil && s.proc.selfHeld
}

// WaitExit 返回共享槽子进程退出结果、**该槽的代际号**与**是否自持子进程**（单次 shared.Load()，
// 避免与 SpawnedSelf 两次独立 Load 之间的窄竞态——期间重建换槽会多一次假重建）。仅自持子进程
// 携带退出通道（缓冲通道，可多次/提前接收）；spawned=false 时返回的空通道与 nil 不参与观测。
// 重建（Invalidate）后返回新进程的退出通道与新代际；调用方（monitorSpawned）据此识别本次退出是否
// 已被重建路径认领（捕获代际 ≠ 当前共享槽代际 = 该槽已被主动替换，而非意外退出）。
func (p *proxyProvider) WaitExit() (<-chan error, uint64, bool) {
	s := p.shared.Load()
	if s.proc == nil || !s.proc.selfHeld || s.proc.done == nil {
		ch := make(chan error, 1)
		ch <- nil
		return ch, s.gen, false
	}
	return s.proc.done, s.gen, true
}

// closed 报告 provider 是否已进入 Close 流程（Stop/unregister）。Close 关闭 stopCh，
// 而 Invalidate（重建）不关闭 → 供退出观测区分「主动关停」与「临时重建窗口」（C-37）。
func (p *proxyProvider) closed() bool {
	select {
	case <-p.stopCh:
		return true
	default:
		return false
	}
}

// ListTools 走共享槽（工具面为 server 级、与 workdir 无关）。
func (p *proxyProvider) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	conn := p.shared.Load().conn
	if conn == nil {
		return nil, fmt.Errorf("no transport connection")
	}
	return conn.ListTools(ctx)
}

// ── 原语面（primitiveSource）：经共享槽连接透传下游 prompts/resources ──

func (p *proxyProvider) primitiveConn() (primitiveSource, error) {
	conn := p.shared.Load().conn
	if conn == nil {
		return nil, fmt.Errorf("no transport connection")
	}
	src, ok := conn.(primitiveSource)
	if !ok {
		return nil, fmt.Errorf("provider %s has no primitive surface", p.entryID())
	}
	return src, nil
}

func (p *proxyProvider) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	src, err := p.primitiveConn()
	if err != nil {
		return nil, err
	}
	return src.ListPrompts(ctx)
}

func (p *proxyProvider) GetPrompt(ctx context.Context, name string) (*mcp.GetPromptResult, error) {
	src, err := p.primitiveConn()
	if err != nil {
		return nil, err
	}
	return src.GetPrompt(ctx, name)
}

func (p *proxyProvider) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	src, err := p.primitiveConn()
	if err != nil {
		return nil, err
	}
	return src.ListResources(ctx)
}

func (p *proxyProvider) ReadResource(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	src, err := p.primitiveConn()
	if err != nil {
		return nil, err
	}
	return src.ReadResource(ctx, uri)
}

// entryID 返回下游条目名（日志/错误用）。
func (p *proxyProvider) entryID() string {
	if p.entry == nil {
		return p.Name()
	}
	return p.entry.ID
}

// Call 保持既有 Provider 签名（宿主/测试兼容）：内部走 CallWithID，忽略实际 call_id。
func (p *proxyProvider) Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	res, _, err := p.CallWithID(ctx, tool, args, nil)
	return res, err
}

// CallWithID 执行工具调用并返回本次**实际登记**的 call_id（冲突时带 `#n`）。
// onRegistered 非 nil 时在实际 id 登记完成后、发起下游调用之前同步回调 —— 执行池据此在
// 调用仍在飞时即可按实际 id 取消/路由 progress。
func (p *proxyProvider) CallWithID(ctx context.Context, tool string, args map[string]any, onRegistered func(callID string)) (*mcp.CallToolResult, string, error) {
	// 并发上限：isolate=false（共享单槽）/ pool_key=call 保留 **server 级**信号量（行为与改前一致）；
	// isolate=true 改由**动态池按键**承担（每键 maxConcurrent 实例 + 该键等待队列）——不再叠
	// server 级信号量，否则不同 workdir 会在这一个信号量上互相排队（违反「不同项目互不排队」）。
	if !p.isolate || p.poolMode == PoolKeyCall {
		releaseSem, err := p.acquireConcurrency(ctx)
		if err != nil {
			return nil, "", err
		}
		defer releaseSem()
	}

	// 调用上下文 `_meta` 只注入来源=builtin（本仓自有/内置）的下游；user（第三方）不携带。
	// 判定按来源（ServerEntry.Origin），**与是否 in-process 无关**——desktop（单体）部署自有
	// mcp-server（spawned/proxied）同为 builtin，同样注入。
	slot, release, err := p.slotFor(ctx)
	if err != nil {
		return nil, "", err
	}
	defer release()
	if slot.conn == nil {
		return nil, "", fmt.Errorf("no transport connection")
	}
	slot.touch()
	var meta mcp.Meta
	if p.inject {
		meta = callContextMeta(ctx)
		// C3（2026-11-03）：沙箱可写白名单随调用上下文下发（插件 MCP 是共享 http 长连接，
		// header 是建连时静态、装不下按项目变化的白名单）。
		if sb := p.sandboxMeta(ctx); sb != nil {
			if meta == nil {
				meta = mcp.Meta{}
			}
			ns, _ := meta["chonkpilot"].(map[string]any)
			if ns == nil {
				ns = map[string]any{}
				meta["chonkpilot"] = ns
			}
			ns["sandbox"] = sb
		}
	}
	// L8：登记调用级 in-flight（progressToken = call_id）→ 进度通知可精确路由、取消可精确定位。
	// 登记内容含**实例**（slot/slotID）——`call_id → inflight{实例, 调用}` 是 progress 归位的依据。
	infl, callCtx := p.registerCall(ctx, tool, slot)
	if onRegistered != nil {
		onRegistered(infl.callID)
	}
	defer p.unregisterCall(infl)

	res, err := slot.conn.Call(callCtx, tool, args, meta, infl.callID)
	// L7/D-68：区分「对端应答结束」与「本地中止」。ctx 被撤销 → 只是本地停止等待（go-sdk 的
	// AsyncCall.Await 直接返回 ctx.Err()），服务端可能仍在跑 → 取消阶梯不得据此判优雅结束。
	if callCtx.Err() == nil {
		infl.completed.Store(true)
	} else {
		infl.aborted.Store(true)
	}
	if err != nil && slot.kpool != nil && ctx.Err() == nil && isConnBroken(err) {
		// 下游进程/会话已不可用 → 立即移出该实例（不保留死实例；下一次调用重新 spawn）。
		p.destroyInstanceOf(slot)
	}
	// L7 连带：同槽被其他调用取消 → 本调用以 slot_killed 结束并附受影响 call_id 列表。
	infl.mu.Lock()
	killed := infl.err
	infl.mu.Unlock()
	if killed != nil {
		return nil, infl.callID, killed
	}
	return res, infl.callID, err
}

// sandboxMeta 组装 `_meta.chonkpilot.sandbox`（C3，2026-11-03）：
// `{enabled:true, writable_dirs:[work_dir, <work_dir>/.chonkpilot/tmp, ...security-*]}`。
//
// 仅在「该 MCP 开关开启」（usr `tool_sandbox.mcps`，与 stdio spawn 同一判据）时注入；
// 未开启 / 未注入查询回调 → nil（插件侧保持旧行为：不校验）。
// 白名单 = work_dir 与项目临时目录（C2 内置默认） + 宿主提供的 security-* 快照。
func (p *proxyProvider) sandboxMeta(ctx context.Context) map[string]any {
	if p.entry == nil || p.sandboxOn == nil || !p.sandboxOn(p.entry) {
		return nil
	}
	seen := map[string]bool{}
	dirs := make([]string, 0, 8)
	add := func(dir string) {
		d := strings.TrimSpace(dir)
		if d == "" {
			return
		}
		key := d
		if runtime.GOOS == "windows" {
			key = strings.ToLower(d)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		dirs = append(dirs, d)
	}
	wd := strings.TrimSpace(WorkDirFromContext(ctx))
	if wd != "" {
		add(wd)
		add(filepath.Join(wd, ".chonkpilot", "tmp"))
	}
	rules := p.entry.SandboxDirs
	if p.sandboxDirs != nil {
		rules = p.sandboxDirs(wd)
	}
	for _, d := range WritableRoots(rules) {
		add(d)
	}
	return map[string]any{"enabled": true, "writable_dirs": dirs}
}

// isConnBroken 判定错误是否表示「下游连接/进程已不可用」（需立即移出该实例），而非业务错误
// （业务错误走 CallToolResult.IsError，不经 error 返回）。
func isConnBroken(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, pat := range []string{
		"eof", "broken pipe", "connection closed", "connection reset", "server closed",
		"session closed", "file already closed", "not connected", "no transport",
	} {
		if strings.Contains(msg, pat) {
			return true
		}
	}
	return false
}

// acquireConcurrency 获取本 server 的并发配额（仅 isolate=false / pool_key=call 生效）：
// 满则排队，排队超过 queueTimeout 返回 kind=pool_timeout 的 CallError；调用 ctx 取消则立即返回。
// isolate=true 不用本信号量（并发上限按键 = 每键 maxConcurrent 个实例，见 pool.go）。
func (p *proxyProvider) acquireConcurrency(ctx context.Context) (func(), error) {
	if p.sem == nil {
		return func() {}, nil
	}
	select {
	case p.sem <- struct{}{}:
		return func() { <-p.sem }, nil
	default:
	}
	timer := time.NewTimer(p.queueTimeout)
	defer timer.Stop()
	select {
	case p.sem <- struct{}{}:
		return func() { <-p.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, &CallError{
			Kind:  ErrKindPoolTimeout,
			Cause: fmt.Sprintf("server %s: %d concurrent calls in flight, queued > %s", p.name, p.maxConcurrent, p.queueTimeout),
		}
	}
}

// registerCall 生成/占用 call_id 并登记在飞调用（L8）。call_id 来源：调用上下文
// （tool_call_id）优先，否则 provider 自增；冲突时加 `#n` 后缀保证注册表唯一。
func (p *proxyProvider) registerCall(parent context.Context, tool string, slot *connSlot) (*inflightCall, context.Context) {
	base := strings.TrimSpace(CallIDFromContext(parent))
	if base == "" {
		base = fmt.Sprintf("call-%06d", p.callSeq.Add(1))
	}
	callCtx, cancel := context.WithCancel(parent)
	infl := &inflightCall{
		slot: slot, slotID: slot.slotID(), tool: tool,
		instance:  strings.TrimSpace(InstanceFromContext(parent)),
		workdir:   strings.TrimSpace(WorkDirFromContext(parent)),
		startedAt: time.Now(), phase: "running", cancel: cancel, done: make(chan struct{}),
	}
	p.callMu.Lock()
	id := base
	for n := 2; ; n++ {
		if _, exists := p.calls[id]; !exists {
			break
		}
		id = fmt.Sprintf("%s#%d", base, n)
	}
	infl.callID = id
	p.calls[id] = infl
	p.callMu.Unlock()
	return infl, callCtx
}

// unregisterCall 移出注册表并关闭完成信号（幂等）。
// 因 ctx 撤销而返回的调用（aborted，且未取得对端应答）**保留**登记一小段时间：`onTaskCancel`
// 可能在执行体返回之后才进入取消阶梯，此时仍须能按 call_id 定位该调用与槽并完成 kill（D-68）。
func (p *proxyProvider) unregisterCall(c *inflightCall) {
	retain := c.aborted.Load() && !c.completed.Load()
	if retain {
		ttl := p.grace + 5*time.Second
		if ttl < 5*time.Second {
			ttl = 5 * time.Second
		}
		time.AfterFunc(ttl, func() { p.forgetCall(c) }) // 取消阶梯未到时兜底回收，不让登记无界残留
	} else {
		p.forgetCall(c)
	}
	c.mu.Lock()
	if c.phase == "running" {
		c.phase = "done"
	}
	c.mu.Unlock()
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

// forgetCall 移出调用登记（幂等；取消阶梯收口与保留期到期两条路径共享）。
func (p *proxyProvider) forgetCall(c *inflightCall) {
	p.callMu.Lock()
	if p.calls[c.callID] == c {
		delete(p.calls, c.callID)
	}
	p.callMu.Unlock()
}

// resolveCallLocked 在注册表内定位在飞调用：**全名精确优先**，未命中再按基名（去掉 `#n`）
// 匹配（同基名多个并发调用时按 (startedAt, callID) 取最早者）。须在 p.callMu 内调用。
func (p *proxyProvider) resolveCallLocked(id string) *inflightCall {
	if c := p.calls[id]; c != nil {
		return c
	}
	base := baseCallID(id)
	var best *inflightCall
	for _, c := range p.calls {
		if baseCallID(c.callID) != base {
			continue
		}
		if best == nil || c.startedAt.Before(best.startedAt) ||
			(c.startedAt.Equal(best.startedAt) && c.callID < best.callID) {
			best = c
		}
	}
	return best
}

// CancelCall 按**调用**执行取消阶梯（L7；`onTaskCancel` 在调用方实现 CallCanceller 时走此路径）：
//
//	L0 该槽立刻标记「取消中 / 不可复用」（并发调用不得复用）；取消该调用 ctx → 官方 SDK 的
//	   call() 在 ctx 取消时发 `notifications/cancelled`（requestId = 该调用 id；go-sdk 无直发
//	   API，ctx 取消即协议取消的等价实现，见 memnode_cancel_probe_test.go 实证）；
//	L1 等 grace（缺省 grace_ms=2000）：**只有对端应答使调用自行结束**才算 Graceful。
//	   ctx 取消后 Await 立刻返回 ctx.Err() = 本地中止，服务端可能仍在跑 → 不作为结束证据
//	   （D-68：曾把本地返回当「已结束」，L1 恒短路 → 永不 kill、pid 不变）；
//	L2 宽限到点仍无对端应答 → 先 kill 网关自持进程树（taskkill /T /F；使随后 Close 的等待
//	   立即返回），再关该槽连接/会话；**不再额外等 500ms 兜底**（总等待不延长）；
//	L3 纯远程 http/sse（网关侧无进程，含插件 http）→ kill 返回 false，只断连：不伪造 Killed、
//	   不尝试杀对端进程（插件进程由宿主管理，绝不在此 kill）；
//	cascade-report：同槽其他在飞调用一并标记 slot_killed（附受影响 call_id 列表），不假装干净；
//	收口：该槽退役（池槽销毁 → 下次重新 spawn 新进程；共享槽异步重建）——取消后的下一次调用
//	   拿到的是**新进程**（pid 必须变化）。
func (p *proxyProvider) CancelCall(ctx context.Context, callID string, grace time.Duration) (CancelReport, error) {
	if grace <= 0 {
		grace = p.grace
	}
	rep := CancelReport{CallID: callID}
	p.callMu.Lock()
	c := p.resolveCallLocked(callID)
	p.callMu.Unlock()
	if c == nil {
		return rep, nil // 已结束 / 未登记：无动作（幂等）
	}
	// 全名优先：基名引用（tool_call_id）在冲突时归一到实际登记 id（`base#n`），
	// 后续阶梯 / cascade / 报告一律使用同一实际 id。
	rep.CallID = c.callID
	defer p.forgetCall(c)
	// L0：标记槽不可复用 + 协议取消（ctx 取消 → SDK 发 notifications/cancelled）
	c.mu.Lock()
	c.phase = "cancelled"
	c.cancelled = true
	cancel := c.cancel
	slot := c.slot
	c.mu.Unlock()
	markSlotCancelling(slot)
	if cancel != nil {
		cancel()
	}
	// L1：宽限期等**对端应答**（本地返回不算结束，见函数注释）
	waitCallDone(ctx, c.done, grace)
	if c.completed.Load() {
		rep.Graceful = true
		p.unmarkSlotCancelling(slot) // 对端已正常应答 → 该槽仍健康，解除「不可复用」
		return rep, nil
	}
	// L2/L3：宽限到点 → 杀网关自持进程树（无进程 = 纯远程/插件 → 返回 false），再断连。
	if slot != nil {
		rep.Killed = slot.killProcess()
		slot.closeConn()
		rep.ConnClosed = true
	}
	// cascade-report：同槽其他在飞调用连带终止
	rep.Cascaded = p.cascadeSlot(slot, c.callID)
	// 收口：L2/L3 已关连接/杀进程 → 该槽不可再用，池槽移出（下次懒建）、共享槽异步重建
	// （否则后续调用会复用已关闭的会话，且不能像旧 Terminate 那样同步重建阻塞取消路径）。
	p.retireCancelledSlot(slot)
	return rep, nil
}

// markSlotCancelling 把槽标记「取消中 / 不可复用」（取消阶梯 L0）：池取用跳过、释放不再入
// idle、共享槽取用等换代（见 sharedSlot / acquireInstance / releaseInstance）。
func markSlotCancelling(s *connSlot) {
	if s != nil {
		s.cancelling.Store(true)
	}
}

// unmarkSlotCancelling 解除「取消中」标记（对端在宽限内正常应答 → 槽仍健康）：共享槽须广播
// 换代信号唤醒等待者重查（池槽无需广播：releaseInstance 会按标记已清除放回 idle）。
func (p *proxyProvider) unmarkSlotCancelling(s *connSlot) {
	if s == nil {
		return
	}
	s.cancelling.Store(false)
	if p.shared.Load() == s {
		p.broadcastShared()
	}
}

// retireCancelledSlot 在取消阶梯非优雅收口后使该实例失效（不阻塞取消路径）：
//   - 动态池实例（isolate=true）→ 销毁并移出该键（下次调用重新 spawn）；
//   - per-call 独占实例 → 移出表并关闭（release 随后幂等收口）；
//   - 共享槽（isolate=false 的唯一连接 / workdir 缺失回落）→ 异步**只**重建共享槽
//     （不影响其他 workdir 键的实例）。
func (p *proxyProvider) retireCancelledSlot(slot *connSlot) {
	if slot == nil {
		return
	}
	if slot.kpool != nil {
		p.destroyInstance(slot.kpool, slot)
		return
	}
	if slot.key == "" && p.shared.Load() == slot {
		go p.rebuildShared()
		return
	}
	p.mu.Lock()
	if slot.key != "" && p.callSlots[slot.key] == slot {
		delete(p.callSlots, slot.key)
	}
	p.mu.Unlock()
	_ = slot.Close()
}

// rebuildShared 只重建**共享槽**（取消阶梯关连接/杀进程后的收口；异步、不阻塞取消路径）：
// 与 Invalidate 的全量语义不同——**不**触碰动态池中其他 workdir 键的实例。重建失败 → 留空槽
// （后续调用明确报 no transport connection），并 warn。
func (p *proxyProvider) rebuildShared() {
	p.rebuildMu.Lock()
	defer p.rebuildMu.Unlock()
	// 二次复查（持锁后）：Close 可能已置 stopCh → 不再重建共享槽（Stop 后不 respawn 孤儿）。
	if p.closed() {
		return
	}
	p.closing.Store(true)
	// 重建窗口结束（含失败留空槽）→ 复位并广播（monitorSpawned 的 waitSpawnedRebuild 据此唤醒；
	// 与 Invalidate 同口径）。storeShared 已广播换代，此处补一次「closing 已复位」唤醒。
	defer func() {
		p.closing.Store(false)
		p.broadcastShared()
	}()
	_ = p.shared.Load().Close()
	conn, cmd, done, exited, err := buildConn(p.entry, p.sandboxOn, p.logf, p.clientHooks)
	if err != nil {
		p.storeShared(&connSlot{gen: p.genSeq.Add(1)})
		p.warn("[gateway] %s: rebuild shared conn after cancel failed: %v", p.name, err)
		return
	}
	slot := &connSlot{conn: conn, proc: newProcSlot(p.entry, cmd, done, exited), gen: p.genSeq.Add(1)}
	slot.touch()
	p.storeShared(slot)
	ctx, cancel := context.WithTimeout(context.Background(), p.connTimeout)
	defer cancel()
	if err := slot.connect(ctx, p.endpoint); err != nil {
		_ = slot.Close()
		p.storeShared(&connSlot{gen: p.genSeq.Add(1)})
		p.warn("[gateway] %s: reconnect shared conn after cancel failed: %v", p.name, err)
	}
}

// waitCallDone 等待调用完成信号（最多 d；ctx 取消也立即返回）。
func waitCallDone(ctx context.Context, done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	}
}

// cascadeSlot 把同槽的其他在飞调用标记为 slot_killed 并取消（L7 连带语义），
// 返回受影响的 call_id 列表（不含发起取消的调用）。
func (p *proxyProvider) cascadeSlot(slot *connSlot, exclude string) []string {
	if slot == nil {
		return nil
	}
	p.callMu.Lock()
	var victims []*inflightCall
	for _, c := range p.calls {
		if c.slot == slot && c.callID != exclude {
			victims = append(victims, c)
		}
	}
	ids := make([]string, 0, len(victims))
	for _, v := range victims {
		ids = append(ids, v.callID)
	}
	p.callMu.Unlock()
	for _, v := range victims {
		v.markKilled("same slot as cancelled call "+exclude, ids)
		if v.cancel != nil {
			v.cancel()
		}
	}
	if len(ids) > 0 {
		p.warn("[gateway] %s: cascade cancel of call %s also aborted %v (slot %s)", p.name, exclude, ids, slot.slotID())
	}
	return ids
}

// routeProgress 把下游 notifications/progress 按其 progressToken 路由到对应调用（L8）：
// 命中 → 投递给装配方回调；未命中/不可路由 → **丢弃并 warn**（不猜、不广播）。
func (p *proxyProvider) routeProgress(token string, params *mcp.ProgressNotificationParams) {
	if token == "" {
		p.warn("[gateway] %s: progress notification without usable progressToken → dropped", p.name)
		return
	}
	p.callMu.Lock()
	c := p.resolveCallLocked(token)
	p.callMu.Unlock()
	if c == nil {
		p.warn("[gateway] %s: progress token %q does not match any in-flight call → dropped", p.name, token)
		return
	}
	if p.handlers.Progress == nil {
		return
	}
	p.handlers.Progress(ProgressEvent{
		CallID: c.callID, SlotID: c.slotID, Server: p.name, Tool: c.tool,
		InstanceID: c.instance, Progress: params.Progress, Total: params.Total,
		Message: params.Message, At: time.Now(),
	})
}

// routeElicit 把下游 elicitation 请求按其 progressToken 路由（L8）：token 即 call_id 时可归位；
// 未携带 token 时以空 callID 上报（装配方自行决定接受/拒绝），不伪造来源。
func (p *proxyProvider) routeElicit(token string, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	if p.handlers.Elicit == nil {
		return nil, fmt.Errorf("elicitation not supported")
	}
	if token != "" {
		p.callMu.Lock()
		_, ok := p.calls[token]
		p.callMu.Unlock()
		if !ok {
			p.warn("[gateway] %s: elicitation token %q does not match any in-flight call → delivered without call binding", p.name, token)
		}
	}
	return p.handlers.Elicit(token, req)
}

// Invalidate 作废当前连接/子进程并**恒**重建（统一异步模型：取消/重建恒 = kill + respawn，
// 与用户口径「取消直接 kill process 即可，重新 spawn 新的」一致；不再按 restart 策略分支）。
// 覆盖范围 = 共享槽 + 动态池**全部** workdir 键（整键清，下次调用按 workdir 懒建）。
//
// stdio 路径：sdkConn.Close() → 官方 CommandTransport 的 pipeRWC.Close()（关 stdin → 等退出 →
// SIGTERM → SIGKILL）；随后 buildConn 新起 exec.Cmd + 新 client 会话并 connect（initialize 握手）。
// spawned http/sse：kill 自持子进程 + 断连，再按规格重新 spawn + 轮询就绪 + 连接。
// 返回 rebuilt=false 仅在重建/重连失败时（provider 暂不可用，需重新注册/reload）。
func (p *proxyProvider) Invalidate(ctx context.Context) (bool, error) {
	// 已停（Close / Stop 已关闭 stopCh）：不再 spawn/重连——否则并发的取消路径
	//（onTaskCancel / CancelExec → Terminate → Invalidate）会在 Stop 之后 respawn 出无人观测的
	// 孤儿子进程（观测 goroutine 已随 Stop 退出）。
	if p.closed() {
		return false, fmt.Errorf("%s: provider closed", p.name)
	}
	// 串行化重建（C-52）：并发进入（如 monitorSpawned 重建与取消路径重建）会各自 spawn，
	// 后写 shared 覆盖前者 → 前一子进程失去句柄成孤儿。持锁期间仍在 p.mu 内完成作废（closePooled）。
	p.rebuildMu.Lock()
	defer p.rebuildMu.Unlock()
	// 二次复查（持 rebuildMu 后）：Close 可能在本方法等待锁期间关闭 stopCh → 不得再 spawn
	// （否则 Stop 之后留下无人观测的孤儿进程）。
	if p.closed() {
		return false, fmt.Errorf("%s: provider closed", p.name)
	}
	p.closing.Store(true) // 作废/重建期间退出观测静默
	p.closePooled()
	_ = p.shared.Load().Close()
	// 失败路径统一复位：关掉可能半初始化的新槽 → shared 清为空槽（conn=nil，后续调用明确
	// 报 no transport connection，而非复用已关闭/半初始化的连接）→ closing 归位（避免长期静默）。
	fail := func(err error) (bool, error) {
		_ = p.shared.Load().Close()
		// 失败回落：保留**单调代际**（不复用零值 0）——monitorSpawned 以「捕获代际 ≠ 当前共享槽
		// 代际」判定某次退出是否已被重建路径认领；置 0 会让空槽与任意代际都无法区分 → 代际判定
		// 误判、多一次假重建。
		p.storeShared(&connSlot{gen: p.genSeq.Add(1)})
		p.closing.Store(false)
		p.broadcastShared() // 重建窗口结束广播（monitorSpawned 的 waitSpawnedRebuild 据此立即唤醒）
		return false, err
	}
	conn, cmd, done, exited, err := buildConn(p.entry, p.sandboxOn, p.logf, p.clientHooks)
	if err != nil {
		return fail(fmt.Errorf("respawn %q: %w", p.name, err))
	}
	slot := &connSlot{conn: conn, proc: newProcSlot(p.entry, cmd, done, exited), gen: p.genSeq.Add(1)}
	slot.touch()
	p.storeShared(slot)
	if err := p.connect(ctx); err != nil {
		return fail(fmt.Errorf("reconnect %q: %w", p.name, err))
	}
	p.closing.Store(false)
	p.broadcastShared() // 重建窗口结束广播（共享槽已换代；等待者重查）
	return true, nil
}

// InvalidateScoped 是 Invalidate 的**作用域版**：只作废**指定 workdir** 的动态池键
// （整键清：kill 该键的下游实例/断连），其他 workdir 的实例与在飞调用**不受影响**
// —— 取消/关闭一方不再打断另一方。
//
// 语义与回落（2026-10-28 动态池口径）：
//   - instanceID 与 workdir 均空 → 退化为全量 Invalidate（无隔离维度的调用方兜底）；
//   - workdir 命中该键 → 整键清（closeKey；下次调用按该键懒建，**不**原地重建，避免为已结束
//     的调用白起进程），返回 (true, nil)；
//   - workdir 非空但该键无存活实例 → 无在飞调用可打断，返回 (true, nil)（**不**回落全量
//     Invalidate：否则会误伤其他 workdir）；
//   - workdir 为空（isolate=false / 缺 workdir 回落共享槽）→ 回落全量 Invalidate
//     （保证取消仍真实打断在飞调用，与引入本方法前行为等价）。
//
// Terminate 即调用本方法（取消的执行线入口）；内存/注册型 provider 的 Terminate 为协作式 no-op。
func (p *proxyProvider) InvalidateScoped(ctx context.Context, instanceID, workdir string) (bool, error) {
	wd := strings.TrimSpace(workdir)
	if wd == "" {
		return p.Invalidate(ctx)
	}
	k := p.takeKey(wd)
	if k == nil {
		p.warn("[gateway] %s: no live instance for work_dir %q (scoped terminate), nothing to interrupt", p.name, wd)
		return true, nil
	}
	p.closeKey(k, "scoped terminate")
	p.warn("[gateway] %s: pool key for work_dir %q cleared (scoped terminate, instance=%s)", p.name, wd, instanceID)
	return true, nil
}

// Terminate 是取消的**执行线入口**（`onTaskCancel` 调用）：
//   - 纯远程（proxied，无自持 cmd）→ **协作式 no-op**：取消已由执行池 ctx 送达（MCP client
//     随 ctx 中止 HTTP 请求并发出 notifications/cancelled）；对端进程可能继续运行 = 语义
//     「尽力」（见 18 §3.4）。**不重建共享连接**：重建（断连 + initialize 握手）在取消路径上
//     同步进行，会阻塞 mq 同步派发线程（实测 30s ctx 打满 → task-stop / `/eval` 超时）；并发
//     取消还串行化在 rebuildMu 上、各自 ctx 在等锁期间过期，最终把共享槽置为 **空槽**（conn=nil）
//     → 之后所有调用报 "no transport connection"（2026-10-19 G-68 第二步回归实测）。
//   - spawned（自持子进程）→ 按 workdir 作用域整键清：命中该键仅清该键（下次调用懒建）；
//     否则（workdir 为空）全量 kill + respawn。
func (p *proxyProvider) Terminate(ctx context.Context, instanceID, workdir string) (bool, error) {
	if p.kind == "proxied" {
		return true, nil
	}
	return p.InvalidateScoped(ctx, instanceID, workdir)
}

// Close 释放资源（宿主退出 / unregister = 清理唯一入口 ③ 的「整键清」）：停收 → 整键清全部
// 动态池键（在飞走 cancelled 收口）→ 关闭 per-call 独占实例 → 共享槽净断（先于 kill，避免断开噪音）。
// Job Object（沙箱进程树）随宿主退出兜底，不留孤儿。
func (p *proxyProvider) Close() error {
	p.closing.Store(true)
	p.stopOnce.Do(func() { close(p.stopCh) })
	// 持 rebuildMu：与并发的 Invalidate / rebuildShared 串行（它们会在重建前复查 closed）。
	// 否则 Stop 关闭共享槽后，另一条取消路径仍可能在锁外建连并 storeShared → 孤儿进程。
	p.rebuildMu.Lock()
	defer p.rebuildMu.Unlock()
	p.closePooled()
	p.mu.Lock()
	calls := p.callSlots
	p.callSlots = map[string]*connSlot{}
	p.mu.Unlock()
	for _, s := range calls {
		_ = s.Close()
	}
	return p.shared.Load().Close()
}

// lineLogMaxBuf 是单条未换行缓冲的上限：长时间无换行时强制截断输出（C-59）。
const lineLogMaxBuf = 64 << 10

// lineLogWriter 把子进程 stderr 逐行转日志（避免 -H windowsgui 下 stderr 不可见，C-58）。
// prefix 为日志行前缀；未出现换行的超长缓冲按 maxBuf（缺省 lineLogMaxBuf）强制截断输出（C-59）。
type lineLogWriter struct {
	logf   func(string, ...any)
	prefix string
	maxBuf int
	mu     sync.Mutex
	buf    []byte
}

func (w *lineLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(w.buf[:i]), "\r")
		w.buf = w.buf[i+1:]
		if line != "" && w.logf != nil {
			w.logf("%s %s", w.prefix, line)
		}
	}
	max := w.maxBuf
	if max <= 0 {
		max = lineLogMaxBuf
	}
	if len(w.buf) > max {
		if w.logf != nil {
			w.logf("%s %s…（超长行截断）", w.prefix, string(w.buf[:max]))
		}
		w.buf = w.buf[:0]
	}
	return len(p), nil
}

// ctxKey 是 turn 上下文键（doCall 经 withTurnContext 注入，供 inmemory 节点 handler 恢复 server turn
// 与调用上下文——Context 经协议 _meta 透传给内嵌 mcp-server）。
type ctxKey int

const (
	ctxKeyTurn ctxKey = iota
	ctxKeySession
	ctxKeyInstance
	ctxKeyToolCallID
	ctxKeyWorkDir
	ctxKeyDataDir
	ctxKeyTopSession
	ctxKeyParent
	ctxKeyDisplayName
	ctxKeyCallID
)

// withCallID 把本次调用的 call_id 注入执行 context（L6.3 pool_key=call 的池键 / L7 取消定位 /
// L8 progressToken 路由三者共用同一标识）。
func withCallID(ctx context.Context, callID string) context.Context {
	if callID == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxKeyCallID, callID)
}

// CallIDFromContext 返回 context 中的调用 id（无则空）。
func CallIDFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyCallID) }

// withTurnContext 把请求 turn 上下文（session/turn/instance/tool_call_id + work_dir/data_dir +
// top_session/parent）注入执行 context——inmemory 节点 handler 据此恢复对应 server turn，并把调用
// 上下文以 _meta 透传给内嵌 mcp-server（spawn executor 时注入 CHONKPILOT_*）。
func withTurnContext(ctx context.Context, c Context) context.Context {
	if c.Session != "" {
		ctx = context.WithValue(ctx, ctxKeySession, c.Session)
	}
	if c.Turn != "" {
		ctx = context.WithValue(ctx, ctxKeyTurn, c.Turn)
	}
	if c.InstanceID != "" {
		ctx = context.WithValue(ctx, ctxKeyInstance, c.InstanceID)
	}
	if c.ToolCallID != "" {
		ctx = context.WithValue(ctx, ctxKeyToolCallID, c.ToolCallID)
	}
	if c.WorkDir != "" {
		ctx = context.WithValue(ctx, ctxKeyWorkDir, c.WorkDir)
	}
	if c.DataDir != "" {
		ctx = context.WithValue(ctx, ctxKeyDataDir, c.DataDir)
	}
	if c.TopSession != "" {
		ctx = context.WithValue(ctx, ctxKeyTopSession, c.TopSession)
	}
	if c.Parent != "" {
		ctx = context.WithValue(ctx, ctxKeyParent, c.Parent)
	}
	if c.DisplayName != "" {
		ctx = context.WithValue(ctx, ctxKeyDisplayName, c.DisplayName)
	}
	return ctx
}

// ─── turn 上下文导出访问器（内嵌 mcp-server 域工具 handler 使用）───

// TurnFromContext 返回 context 中的 turn id（无则空）。
func TurnFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyTurn) }

// SessionFromContext 返回 context 中的 session id（无则空）。
func SessionFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeySession) }

// InstanceFromContext 返回 context 中的 instance id（无则空）。
func InstanceFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyInstance) }

// ToolCallIDFromContext 返回 context 中的 LLM tool-call id（无则空）。
func ToolCallIDFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyToolCallID) }

// WorkDirFromContext 返回 context 中的项目工作目录（无则空）。
func WorkDirFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyWorkDir) }

// DataDirFromContext 返回 context 中的数据目录（无则空）。
func DataDirFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyDataDir) }

// TopSessionFromContext 返回 context 中的主会话 id（任务树归属；无则空）。
func TopSessionFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyTopSession) }

// ParentFromContext 返回 context 中的父任务节点 id（调用层已登记的 llm 侧节点；无则空）。
func ParentFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyParent) }

// DisplayNameFromContext 返回 context 中本次调用的展示名（= 注入的 tool_call_display_name；无则空）。
func DisplayNameFromContext(ctx context.Context) string { return strFromCtx(ctx, ctxKeyDisplayName) }

func strFromCtx(ctx context.Context, k ctxKey) string {
	if v := ctx.Value(k); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
