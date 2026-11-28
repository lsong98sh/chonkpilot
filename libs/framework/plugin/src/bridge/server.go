package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/dispatch"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
)

// InstanceView 是**活动实例视图**的只读查询接口；唯一实现 = framework
// `runtime/instance.Manager`（`*instance.Manager` 直接满足本接口）。
//
// bridge 不再自持实例登记副本：`MainInstanceForWorkDir` / toolgate 判据 3 /
// 晚连接插件的 `instance-register` 补发一律查它。
// nil = 未注入（闸门与解析一律未命中，不做回落）。
type InstanceView interface {
	// List 返回全部活动实例（无序）。
	List() []instance.Info
}

// DefaultAddr 是插件前门**缺省监听地址**（loopback + 系统分配端口；实际地址以 Server.Addr() 为准）。
// 2026-11-27（S4）：WS 统一后不再有 UDS 路径。
const DefaultAddr = "127.0.0.1:0"

// Options 是插件桥服务端构造参数。
type Options struct {
	// Bus 是进程内消息总线（必填；用于事件下行）。
	Bus mq.Bus
	// Transport 是传输层参数（token 等）；Addr 为空时用 Addr / DefaultAddr。
	Transport transport.Options
	// Addr 是插件前门监听地址（`host:port`，可 `ws://` 前缀）；空 = DefaultAddr。
	Addr string
	// Version 是平台版本（sys.info 用）。
	Version string
	// Form 是形态标识（desktop / gui / server）。
	Form string
	// ExistingInstanceIDs 返回当前 GUI / 业务实例 id（用于 instance.list 与保护）。
	ExistingInstanceIDs func() []string
	// Instances 是**活动实例视图**的唯一来源（framework `runtime/instance.Manager`；
	// 由宿主注入，nil = 无实例视图）。bridge 不自持登记副本。
	Instances InstanceView
	// GUI 是宿主注入的 GUI 反向通道（desktop/gui 有；纯 server 为 nil）。
	GUI GUIController
	// Plugins 是插件平台回调（MCP/UI/状态/数据权限）；nil = 对应能力不可用。
	Plugins PluginHooks
	// Dispatch 是**共享 MQ 分发出口**（framework `runtime/dispatch`，宿主经
	// `mqpolicy.HubFor(bus).Dispatch` 注入；49 §2.22.7 S3）。
	//
	// 注入后：本桥**不再自订阅 ">"**，每个插件会话在 `plugin.hello` 后注册一个
	// `Sink{Kind: SinkPlugin}`，事件由分发器按宿主策略（workdir / instance 归属）投递到 sink，
	// 会话内部仍按自己的订阅 pattern/filter 过滤（`Session.deliver`）。
	// nil = 未接入（无分发器的宿主 / L2 单测）→ 回落本桥自有的 ">" 订阅 + fanout，行为与改造前一致。
	Dispatch *dispatch.Dispatcher
	// Logf 诊断输出。
	Logf func(format string, args ...any)
}

// Server 是插件前门（accept 侧）：连接 = 一个插件身份。
type Server struct {
	opts Options
	reg  *Registry

	ctx    context.Context
	cancel context.CancelFunc

	ep      transport.Endpoint
	backend transport.Backend
	sub     mq.Sub
	// disp 是注入的共享分发器（nil = 未接入，回落 s.sub + fanout）。
	disp *dispatch.Dispatcher
	// sinkSeq 是会话 sink 标识的单调序号（同 plugin_id 重连不覆盖前一条）。
	sinkSeq atomic.Uint64

	mu       sync.Mutex
	sessions map[*Session]struct{}
	closed   bool
	// ready 表示宿主「全部模块就绪」（server-ready 事件）；readyPayload 供晚连接插件补发。
	ready        bool
	readyPayload any

	toolMu sync.Mutex
	tools  map[string]*toolOwner
	// inflight 是在途工具调用（req_id → 取消函数；buscall 取消信封按 req_id 定位，
	// 2026-11-20 总线 promise 退场的取消传播路径）。
	inflight map[string]context.CancelFunc

	// faceMu/faces 是「已装配工具面」的短 TTL 缓存（toolgate.go，49 §2.19 判据 2）；
	// 键 = 实例 id，值 = 该实例可见工具名集合。
	faceMu sync.Mutex
	faces  map[string]toolFaceEntry

	existingMu sync.RWMutex
	existing   func() []string

	pluginsMu sync.Mutex
	plugins   PluginHooks
}

// New 构造插件桥服务端（未监听）。
func New(o Options) *Server {
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Form == "" {
		o.Form = "server"
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		opts:     o,
		reg:      NewRegistry(),
		ctx:      ctx,
		cancel:   cancel,
		sessions: make(map[*Session]struct{}),
		plugins:  o.Plugins,
		disp:     o.Dispatch,
	}
	registerMQCapabilities(s.reg, o.Bus)
	// 49 §2.19 准入校验：`plugin/v1/tools.call` 由桥入口单独接管（覆盖上面的通用映射）——
	// 三条判据任一不满足只回桥错误、不发 `mcp-tools-call`；放行后转发语义与通用映射逐字一致。
	s.reg.Register(methodToolsCall, s.handleToolsCallGate)
	registerGUICapabilities(s.reg, o.GUI)
	// PLUGIN-INSTANCE-1：可选能力 `plugin/v1/instance.resolve{work_dir}`（插件侧定向投递用）。
	s.reg.Register(methodInstanceResolve, s.handleInstanceResolve)
	// SANDBOX-WRITE-1 P2：可选能力 `plugin/v1/sandbox.resolve{work_dir}`（定时任务等无
	// tools/call 上下文的场景拉取可写白名单）。
	s.reg.Register(methodSandboxResolve, s.handleSandboxResolve)
	// SANDBOX-WRITE-1 P3：可选能力 `plugin/v1/workdir.ensure{work_dir, hidden?}`（定时任务执行前
	// 要求宿主把未打开的项目隐藏打开，C13/C17）。
	s.reg.Register(methodWorkdirEnsure, s.handleWorkdirEnsure)
	// SANDBOX-WRITE-1 P6：数据能力端点（插件不直接开库；C8/C18，方案 §9.1）。
	s.reg.Register(methodDataKVGet, s.handleDataKVGet)
	s.reg.Register(methodDataKVSet, s.handleDataKVSet)
	s.reg.Register(methodDataKVDelete, s.handleDataKVDelete)
	s.reg.Register(methodDataKVList, s.handleDataKVList)
	// G-104：前缀批量删除 + 桶内查询（TTL 为 data.kv.set 的可选参数，无新方法）。
	s.reg.Register(methodDataKVDelPrefix, s.handleDataKVDelPrefix)
	s.reg.Register(methodDataBucketEnsure, s.handleDataBucketEnsure)
	s.reg.Register(methodDataBucketList, s.handleDataBucketList)
	s.reg.Register(methodDataBucketQuery, s.handleDataBucketQuery)
	s.reg.Register(methodPrjUsersList, s.handlePrjUsersList)
	s.reg.Register(methodSessionExport, s.handleSessionExport)
	s.existing = o.ExistingInstanceIDs
	return s
}

// SetGUI 在宿主窗口就绪后注入 GUI 反向通道（可重复调用，后者覆盖）。
func (s *Server) SetGUI(g GUIController) {
	registerGUICapabilities(s.reg, g)
}

// SetExistingInstanceIDs 在宿主窗口就绪后注入实例列表来源。
func (s *Server) SetExistingInstanceIDs(fn func() []string) {
	s.existingMu.Lock()
	s.existing = fn
	s.existingMu.Unlock()
}

// Registry 返回能力注册表（叠加能力的唯一入口）。
func (s *Server) Registry() *Registry { return s.reg }

// Register 便捷方法：注册一个能力 handler。
func (s *Server) Register(name string, h Handler) { s.reg.Register(name, h) }

// Start 建立监听并接收插件连接（非阻塞）。
func (s *Server) Start() error {
	to := s.opts.Transport
	if to.Addr == "" {
		to.Addr = s.opts.Addr
	}
	if to.Addr == "" {
		to.Addr = DefaultAddr
	}
	// 唯一后端 = WebSocket（S4）：地址可带 `ws://` / `wss://` 前缀（剥掉后按 host:port 监听）。
	to.Backend = transport.BackendWS
	to.Addr = normalizeListenAddr(to.Addr)
	if to.Logf == nil {
		to.Logf = s.logf
	}
	ep, err := transport.Listen(to)
	if err != nil {
		return err
	}
	s.ep = ep
	s.backend = to.Backend
	if s.disp != nil {
		// 共享分发出口（49 §2.22.7 S3）：**不再自订阅 ">"** —— 插件事件由分发器按宿主策略
		// 投递到本公司注册的 plugin sink（见 registerSink）。Start 幂等（多窗口共享一个订阅）。
		if err := s.disp.Start(); err != nil {
			_ = ep.Close()
			return err
		}
	} else if s.opts.Bus != nil {
		// 兜底（无分发器的宿主 / L2 单测）：保留本桥自有 ">" 订阅 + fanout，行为与改造前一致。
		sub, err := s.opts.Bus.On(">", 0, func(_ context.Context, subject string, v *mq.Value) error {
			s.fanout(subject, v.Payload)
			return nil
		})
		if err != nil {
			_ = ep.Close()
			return err
		}
		s.sub = sub
	}
	go s.acceptLoop()
	return nil
}

// normalizeListenAddr 把 `ws://host:port/ws?token=…` 收敛成 `host:port`：
// Listen 只接受裸地址（路径固定 `/ws`），而 `CHONK_PLUGIN_LISTEN` 可能直接来自 `Addr()`。
func normalizeListenAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(strings.TrimPrefix(addr, "wss://"), "ws://")
	if i := strings.IndexAny(addr, "/?#"); i >= 0 {
		addr = addr[:i]
	}
	return addr
}

// Addr 返回实际监听地址（`ws://host:port/ws`）：插件 spawn 的 CHONKPILOT_PLUGIN_ADDR /
// 测试客户端都按该 URL dial（S4：唯一后端）。
func (s *Server) Addr() string {
	if s.ep == nil {
		return ""
	}
	return "ws://" + s.ep.Addr() + "/ws"
}

// Close 关闭前门与全部插件连接（幂等）。
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ss := make([]*Session, 0, len(s.sessions))
	for x := range s.sessions {
		ss = append(ss, x)
	}
	s.mu.Unlock()
	s.cancel()
	if s.sub != nil {
		_ = s.sub.Unsubscribe()
	}
	if s.ep != nil {
		_ = s.ep.Close()
	}
	for _, x := range ss {
		x.Close()
	}
	return nil
}

func (s *Server) acceptLoop() {
	for {
		c, err := s.ep.Accept()
		if err != nil {
			return
		}
		sess := newSession(s, c)
		s.mu.Lock()
		s.sessions[sess] = struct{}{}
		s.mu.Unlock()
		go sess.serve()
	}
}

func (s *Server) removeSession(sess *Session) {
	s.mu.Lock()
	delete(s.sessions, sess)
	s.mu.Unlock()
}

// MarkReady 标记宿主全部模块就绪，并向当前全部会话广播 `server-ready` 事件。
// 幂等：重复调用只更新载荷并再广播一次。payload 为 nil → 载荷 `{}`。
func (s *Server) MarkReady(payload any) {
	if payload == nil {
		payload = map[string]any{}
	}
	s.mu.Lock()
	s.ready = true
	s.readyPayload = payload
	list := s.sessionListLocked()
	s.mu.Unlock()
	for _, x := range list {
		x.Emit("server-ready", payload)
	}
}

// Broadcast 向当前全部会话推送一条事件（复用 Session.Emit 的有界队列语义）。
func (s *Server) Broadcast(name string, payload any) {
	s.mu.Lock()
	list := s.sessionListLocked()
	s.mu.Unlock()
	for _, x := range list {
		x.Emit(name, payload)
	}
}

// ShutdownPlugin 向指定 plugin_id 的会话发送 ctl 帧 plugin.shutdown，返回是否找到会话。
//
// 载荷 = `{grace_ms: 5000}`（插件收到后应在宽限期内自行退出）；同一 plugin_id 的多个会话
// （重连残留）都会被通知。帧走 Session.Ctl 的有界队列（满则丢弃，不阻塞宿主）。
func (s *Server) ShutdownPlugin(pluginID string) bool {
	if pluginID == "" {
		return false
	}
	s.mu.Lock()
	list := s.sessionListLocked()
	s.mu.Unlock()
	found := false
	for _, x := range list {
		if x.PluginID() != pluginID {
			continue
		}
		x.Ctl("plugin.shutdown", map[string]any{"grace_ms": 5000})
		found = true
	}
	return found
}

// Ready 返回宿主是否已就绪，以及应补发给晚连接插件的载荷。
func (s *Server) Ready() (bool, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready, s.readyPayload
}

// sessionListLocked 返回当前会话快照（调用方须持有 s.mu）。
func (s *Server) sessionListLocked() []*Session {
	list := make([]*Session, 0, len(s.sessions))
	for x := range s.sessions {
		list = append(list, x)
	}
	return list
}

// registerSink 把本会话注册为分发器的一个 plugin sink（49 §2.22.7 S3；**不依赖插件先订阅** ——
// 先注册后订阅也可，`Session.deliver` 每次现查 `matches`）。重复调用 = 同 ID 覆盖（幂等）。
//
// 注册时机 = `plugin.hello` 完成（拿到 plugin_id / instance_id / work_dir）之后；未 hello 的会话
// 不注册（它的 plugin_id 为空，标识无意义）。
//
// ⚠ `Instance` 恒为**空**（未标识 → 策略放行）：插件连接的 instance id 是**插件命名空间**
// （`plugin:<id>:<hex>`），与窗口实例 id 不同空间，若拿来当窗口实例归属，会导致
// `instance-register` / `instance-exit` 等 instance 级事件对所有插件被误丢弃（自管索引插件
// 将拿不到 work_dir）。插件如需按实例收窄，用订阅 `Filter.instance_id`（会话内过滤）。
func (s *Server) registerSink(sess *Session) {
	if s.disp == nil || sess.PluginID() == "" {
		return
	}
	sess.mu.Lock()
	if sess.sinkID == "" {
		sess.sinkID = fmt.Sprintf("plugin:%s:%d", sess.pluginID, s.sinkSeq.Add(1))
	}
	id, workDir := sess.sinkID, sess.workDir
	sess.mu.Unlock()
	s.disp.RegisterSink(dispatch.Sink{
		ID:      id,
		WorkDir: workDir,
		Kind:    dispatch.SinkPlugin,
	}, sess.deliver)
}

// unregisterSink 注销该会话的 sink（幂等；未注册 / 无分发器 = 空操作）。
func (s *Server) unregisterSink(sess *Session) {
	if s.disp == nil {
		return
	}
	if id := sess.sinkIDOf(); id != "" {
		s.disp.UnregisterSink(id)
	}
}

// fanout 是**无分发器时的兜底投递**（`Options.Dispatch == nil`）：向全部会话按各自订阅过滤后
// 逐条下发。注入分发器后本函数不参与（事件由 sink 投递，见 `Session.deliver`）。
func (s *Server) fanout(subject string, payload []byte) {
	s.mu.Lock()
	list := make([]*Session, 0, len(s.sessions))
	for x := range s.sessions {
		list = append(list, x)
	}
	s.mu.Unlock()
	for _, x := range list {
		x.deliver(subject, payload)
	}
}

// replayInstances 向刚注册订阅的插件会话补发**当前活动实例**（仅补该会话订阅命中的）。
//
// 必要性（2026-10-26）：启动顺序反转后，插件子进程在**主窗口登记之后**才 spawn，
// 插件连上桥时 instance-register 早已 fanout 完毕（当时没有任何插件会话）→ 订阅为空、
// work_dir 永远拿不到 → 自管索引的插件（codegraph/vfts）不启动索引。
//
// 数据源 = 注入的 `instance.Manager`（唯一活动实例视图，含 `parent_instance` / `session_id`），
// bridge 不另存登记副本；载荷按 61 §4.1 的字段集合由 `instance.Info` 重建。
func (s *Server) replayInstances(sess *Session) {
	for _, in := range s.activeInstances() {
		p, err := json.Marshal(instanceRegisterPayload(in))
		if err != nil {
			continue
		}
		if sess.matches("instance-register", p) {
			sess.Emit("instance-register", p)
		}
	}
}

func (s *Server) dispatch(ctx context.Context, sess *Session, name string, args json.RawMessage) (any, error) {
	if h, ok := controlHandlers[name]; ok {
		return h(ctx, sess, args)
	}
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	h, ok := s.reg.Lookup(name)
	if !ok {
		return nil, errf(CodeMethodNotFound, "未知方法 %s", name)
	}
	return h(ctx, sess, args)
}

// controlNames 是控制帧 / 内置能力名单（methods() 的稳定来源，避免与 handler 初始化成环）。
var controlNames = []string{
	"plugin.hello",
	"plugin.register",
	"plugin.ready",
	"plugin.exit",
	"plugin.subscribe",
	"plugin.unsubscribe",
	"plugin.sys.ping",
	"plugin/v1/sys.ping",
	"plugin.sys.info",
	"plugin/v1/sys.info",
	"plugin.filter.register",
	"plugin.tool.bind",
	"plugin.tool.unbind",
	"plugin/v1/instance.claim",
	"plugin/v1/instance.list",
	"plugin.mcp.register",
	"plugin.mcp.unregister",
	"plugin.ui.register",
	"plugin.status.report",
	"plugin.publish",
	"plugin/v1/data.read",
	"plugin/v1/data.write",
}

// controlHandlers 是控制帧 / 内置能力（不经业务注册表）。
var controlHandlers = map[string]func(ctx context.Context, s *Session, args json.RawMessage) (any, error){
	"plugin.hello":             handleHello,
	"plugin.register":          handleRegister,
	"plugin.ready":             handleReady,
	"plugin.exit":              handleExit,
	"plugin.subscribe":         handleSubscribe,
	"plugin.unsubscribe":       handleUnsubscribe,
	"plugin.sys.ping":          handlePing,
	"plugin/v1/sys.ping":       handlePing,
	"plugin.sys.info":          handleInfo,
	"plugin/v1/sys.info":       handleInfo,
	"plugin.filter.register":   handleFilterRegister,
	"plugin.tool.bind":         handleToolBind,
	"plugin.tool.unbind":       handleToolUnbind,
	"plugin/v1/instance.claim": handleInstanceClaim,
	"plugin/v1/instance.list":  handleInstanceList,
	"plugin.mcp.register":      handleMCPRegister,
	"plugin.mcp.unregister":    handleMCPUnegister,
	"plugin.ui.register":       handleUIRegister,
	"plugin.status.report":     handleStatusReport,
	"plugin.publish":           handlePublish,
	"plugin/v1/data.read":      handleDataRead,
	"plugin/v1/data.write":     handleDataWrite,
}

func decode(args json.RawMessage, out any) error {
	if len(args) == 0 {
		return nil
	}
	if err := json.Unmarshal(args, out); err != nil {
		return errf(CodeArgsInvalid, "参数解析失败: %v", err)
	}
	return nil
}

func (s *Server) logf(format string, args ...any) {
	if s.opts.Logf != nil {
		s.opts.Logf(format, args...)
	}
}

func (s *Server) audit(sess *Session, method string, ok bool, code string) {
	if s.opts.Logf == nil {
		return
	}
	status := "ok"
	if !ok {
		status = "err"
	}
	s.opts.Logf("plugin-audit plugin=%s instance=%s method=%s status=%s code=%s ts=%s",
		sess.PluginID(), sess.InstanceID(), method, status, code, time.Now().Format(time.RFC3339))
}
