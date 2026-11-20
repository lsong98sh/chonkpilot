package mgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	pluginbridge "github.com/lsong98sh/chonkpilot-plugin-framework/bridge"
	"github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// 前端 ↔ server 消息（相对主题；新增见设计稿 §10.2）。
const (
	TopicList          = "plugin-list"
	TopicRefresh       = "plugin-refresh"
	TopicRegistered    = "plugin-registered"
	TopicUnregistered  = "plugin-unregistered"
	TopicStatus        = "plugin-status"
	TopicSetEnabled    = "plugin-set-enabled"
	TopicCommand       = "plugin-command"
	TopicConfigGet     = "plugin-config-get"
	TopicConfigSet     = "plugin-config-set"
	TopicConfigChanged = "plugin-config-changed"
	TopicCall          = "plugin-call"
	TopicUIEvent       = "plugin-event"
)

// 插件状态。
const (
	StatusDiscovered  = "discovered"
	StatusStarting    = "starting"
	StatusRegistering = "registering"
	StatusRunning     = "running"
	StatusDegraded    = "degraded"
	StatusError       = "error"
	StatusStopping    = "stopping"
	StatusStopped     = "stopped"
	StatusDisabled    = "disabled"
)

// Options 是 Manager 的装配参数。
type Options struct {
	Bus     mq.Bus
	DataDir string
	// Roots 是**插件根**（优先级从高到低），每个根下直接是 `<id>/plugin.ini`
	// （2026-11-02：与 capability 同级，如 <exeDir>/plugins、~/.chonkpilot/plugins）。
	Roots []string
	Logf  func(format string, args ...any)

	// ConfigStore 是插件配置权威存储端口（宿主注入）；nil / 打开失败 → 降级为文件态。
	ConfigStore ConfigStoreOpener

	// ProjectLogPath 返回插件日志**按项目镜像**落盘的绝对路径（PLUGIN-LOG-1）；
	// workDir 取自日志行的 `wd=` 标签，pluginID = 当前插件。nil / 返回空 → 不镜像（只留全局）。
	// 宿主负责判定「是否为已打开项目」等语义（框架只认绝对路径，不建未知目录）。
	ProjectLogPath func(workDir, pluginID string) string

	RegisterMCP    func(ctx context.Context, name, url, token, namespace string, hot []string, category, origin string, timeout int) error
	UnregisterMCP  func(name string)
	ShutdownPlugin func(pluginID string) bool
	RequestPlugin  func(ctx context.Context, pluginID, method string, payload any) (any, error)
	// SandboxResolve 是 `plugin/v1/sandbox.resolve{work_dir}` 的宿主实现（SANDBOX-WRITE-1 P2）；
	// nil = 不启用该能力（插件按 fail-open 处理）。
	SandboxResolve func(workDir string) ([]string, error)
	// WorkdirEnsure 是 `plugin/v1/workdir.ensure{work_dir, hidden?}` 的宿主实现（SANDBOX-WRITE-1 P3）；
	// nil = 不启用该能力（插件按「本轮跳过 + 记错」处理，不 disable 任务）。
	WorkdirEnsure func(workDir string, hidden bool) (pluginbridge.WorkdirEnsureResult, error)
	// Data 是数据能力端点的宿主实现（SANDBOX-WRITE-1 P6 / 方案 §9.1）：
	// `plugin/v1/data.kv.*` / `data.bucket.*` / `prj.users.list` / `session.export`。
	// 零值 = 该能力不可用（桥回 method_not_found）。
	Data pluginbridge.PluginDataHooks

	// Topics 是 MQ 主题注册表（阶段 3a）：插件 manifest 声明的 topics 在 hello 后
	// 以 owner=plugin:<id> 登记；插件停用/退出时按 owner 清掉（订阅保留）。
	// nil = 未启用注册表（不登记、不清理）。
	Topics *topics.Registry
}

// Plugin 是一个 manifest 插件的运行态。
type Plugin struct {
	ID   string
	Root string
	// Meta = 极简 plugin.ini（启动所需信息，发现阶段即有）。
	Meta *PluginMeta
	// Manifest = 插件进程在 `plugin.hello` 上报的完整 manifest（D12/D13）；
	// 上报前只有 id（+ plugin_state 里缓存的 name/icon）骨架（入口先可见、页面显示「启动中」）。
	Manifest *Manifest

	mu          sync.Mutex
	status      string
	detail      string
	enabled     bool
	stopping    bool
	stopReq     bool
	supervising bool
	restarts    int
	pid         int
	startedAt   time.Time
	ui          json.RawMessage
	tools       []string
	cmd         *exec.Cmd
	// gen 是运行代次（每次成功拉起一次进程 +1）：插件自持 webui 资源的宿主短缓存
	// 版本分量之一 —— 插件重启（同版本新进程）也据此立即失效（PLUGIN-UI-1）。
	gen uint64
	// lifeSeq 是启停意图序号（每次 `setEnabled` +1）：在飞的 supervise 据此判断
	// 「本次进程的启停意图是否已被后续操作取代」，避免旧守护覆盖新状态 / 重复拉起。
	lifeSeq uint64

	// helloSig / helloOnce：本次进程「已上报」（manifest / UI / MCP 任一）的一次性信号。
	// `plugin-refresh` 等本批新增插件全部上报后返回（PLUGIN-LOAD-1 D6）。
	helloSig  chan struct{}
	helloOnce sync.Once
	// exitSig 是**本代进程**退出的信号（每进程实例一个；`runOnce` 的 `cmd.Wait()` 返回后 close）。
	// `stopPlugin` 据此事件驱动等待优雅退出（不再 100ms 轮询）：select exitSig / 宽限 timer / ctx。
	// 代际保护：close 前核对 `p.exitSig == sig`，旧实例的 Wait 不会误关新实例的信号。
	exitSig chan struct{}
	// slotHeld：当前是否占用启动并发槽（spawn → hello 段，D9）。
	slotHeld bool
}

// manifest 返回当前 manifest 快照（`plugin.hello` 上报后整体替换指针；读取无需深拷贝）。
func (p *Plugin) manifest() *Manifest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Manifest
}

// 启动并发上限（PLUGIN-LOAD-1 D9）：只约束 spawn → hello 段，进程起来后不占槽。
const startConcurrency = 2

// refreshWaitTimeout 是 `plugin-refresh` 等待本批新增插件上报的上限。
// 单个插件卡在 starting 不阻塞刷新返回（D7：无启动预算，状态如实显示）。
// 取 10s：典型插件上报 < 1s；卡死插件超时后按当前状态返回，后续仍由
// `plugin-registered` / `plugin-status` 事件收敛（不让前端遮罩长时间卡住）。
const refreshWaitTimeout = 10 * time.Second

// refreshCall 是一次在飞刷新的单飞凭据（并发请求复用同一结果）。
type refreshCall struct {
	done chan struct{}
	res  []pluginView
}

// Manager 是插件平台宿主。
type Manager struct {
	opts Options

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	plugins map[string]*Plugin
	order   []string
	subs    []mq.Sub
	started bool

	// state 是插件启停状态（plugin_state）端口；未注入 ConfigStore 时 = 内存 fallback。
	// 是否 spawn **只看**这里的 enabled（不再有 enabled.json）。
	stateMu sync.Mutex
	state   pluginStateStore

	// cfgStore 是插件配置的权威存储端口（宿主注入；主仓 = usr 层 chonkpilot.db）；
	// 未注入或打不开则降级为文件态。
	cfgStore   ConfigStore
	cfgRelease func()

	// startSlots 是启动并发闸门（D9：spawn → hello 段上限 2）。
	startSlots chan struct{}

	// wg 跟踪守护（supervise）与健康检查 goroutine；Stop 在 cancel / stopPlugin 后
	// 等待它们退出（带超时），避免进程退出后仍有后台 goroutine 写状态 / 日志。
	wg sync.WaitGroup

	// refreshMu / refreshCur 是 `plugin-refresh` 的单飞状态。
	refreshMu  sync.Mutex
	refreshCur *refreshCall
}

// New 构造 Manager（未启动）。
func New(o Options) *Manager {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return &Manager{
		opts:       o,
		plugins:    map[string]*Plugin{},
		state:      newMemStateStore(),
		startSlots: make(chan struct{}, startConcurrency),
	}
}

func (m *Manager) logf(format string, args ...any) { m.opts.Logf(format, args...) }

// Start 发现并拉起启用插件，订阅管理消息。
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	m.ctx, m.cancel = context.WithCancel(ctx)
	m.mu.Unlock()

	if err := os.MkdirAll(filepath.Join(m.opts.DataDir, "plugins"), 0o755); err != nil {
		return fmt.Errorf("pluginmgr: 创建数据目录: %w", err)
	}
	// 配置落库：权威 = 宿主注入的 ConfigStore 端口；未注入/打不开则降级为文件态（仍可运行）。
	if m.opts.ConfigStore != nil {
		if store, release, err := m.opts.ConfigStore(); err != nil {
			m.logf("plugin-config: 打开配置库失败（降级文件态）: %v", err)
		} else {
			m.cfgStore, m.cfgRelease = store, release
			m.setStateStore(configStateStore{store: store})
		}
	}
	// 旧 enabled.json 不再迁移：直接删除，启停状态只看 plugin_state。
	m.removeLegacyEnabled()
	m.discover()
	m.installMessages()

	m.mu.Lock()
	list := make([]*Plugin, 0, len(m.order))
	for _, id := range m.order {
		list = append(list, m.plugins[id])
	}
	m.mu.Unlock()
	for _, p := range list {
		m.publishRegistered(p)
		if !p.enabled {
			m.setStatus(p, StatusDisabled, "")
			continue
		}
		// D14：插件一律由宿主 spawn（external 模式已删除）。
		m.startSupervise(p)
	}
	return nil
}

// Stop 停掉全部插件（逆序）并退订。
func (m *Manager) Stop() {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	m.started = false
	cancel := m.cancel
	subs := m.subs
	m.subs = nil
	list := make([]*Plugin, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		list = append(list, m.plugins[m.order[i]])
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, sub := range subs {
		_ = sub.Unsubscribe()
	}
	for _, p := range list {
		m.stopPlugin(p, false)
	}
	// 等待守护 / 健康 goroutine 真正退出（超时只留痕，不改变 Stop 签名 / 阻塞宿主）。
	m.waitGoroutines(10 * time.Second)
	if m.cfgRelease != nil {
		m.cfgRelease()
		m.cfgRelease = nil
		m.cfgStore = nil
		m.setStateStore(newMemStateStore())
	}
}

// Hooks 返回插件桥回调（宿主在 pb.Start 前注入）。
func (m *Manager) Hooks() pluginbridge.PluginHooks {
	return pluginbridge.PluginHooks{
		RegisterMCP:      m.registerMCP,
		UnregisterMCP:    m.unregisterMCP,
		RegisterUI:       m.registerUI,
		RegisterManifest: m.registerManifest,
		Status:           m.pluginStatus,
		Publish:          m.publishUIEvent,
		DataGuard:        m.dataGuard,
		Storage:          m.storage,
		SandboxResolve:   m.opts.SandboxResolve,
		WorkdirEnsure:    m.opts.WorkdirEnsure,
		Data:             m.opts.Data,
	}
}

// scan 同步扫描全部插件根（只认 `<id>/plugin.ini`），返回 id → 运行态骨架（尚未拉起）。
func (m *Manager) scan() (map[string]*Plugin, []string) {
	found := map[string]*Plugin{}
	for _, base := range m.opts.Roots {
		base = strings.TrimSpace(base)
		if base == "" || !filepath.IsAbs(base) {
			continue
		}
		dir := base
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			id := e.Name()
			if _, ok := found[id]; ok {
				continue // 更具体的级别已覆盖
			}
			root := filepath.Join(dir, id)
			meta, err := loadPluginMeta(root, id)
			if err != nil {
				// 没有 plugin.ini = 普通目录（不是插件），静默跳过；其余错误留痕。
				if !errors.Is(err, os.ErrNotExist) {
					m.logf("plugin: 跳过 %s: %v", root, err)
				}
				continue
			}
			found[id] = &Plugin{
				ID: id, Root: root, Meta: meta, status: StatusDiscovered,
				// 上报前 manifest 骨架只有 id；name/icon 由 plugin_state 缓存补齐（reconcile）。
				Manifest: &Manifest{ID: id},
				helloSig: make(chan struct{}),
				// 缺省启用；reconcile 成功时以 plugin_state 的 enabled 覆盖（DB 为权威）。
				// DB 暂不可用（List 失败）时按默认 true 保持可用，而不是全量停用。
				enabled: true,
			}
		}
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return found, ids
}

func (m *Manager) discover() {
	found, ids := m.scan()
	if err := m.reconcilePluginState(found); err != nil {
		m.logf("plugin_state: 收敛失败: %v", err)
	}
	m.mu.Lock()
	m.plugins = found
	m.order = ids
	m.mu.Unlock()
}

// ── 清单快照 / 热刷新（PLUGIN-LOAD-1 D2/D3/D6）──────────────

// snapshot 返回当前插件台账的全量快照（plugin-list / plugin-refresh 同结构）。
func (m *Manager) snapshot() []pluginView {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	m.mu.Unlock()
	out := make([]pluginView, 0, len(ids))
	for _, id := range ids {
		if pv, ok := m.viewByID(id); ok {
			out = append(out, pv)
		}
	}
	return out
}

// refresh 执行一次热刷新；并发调用复用同一在飞结果（单飞）。
func (m *Manager) refresh(ctx context.Context) []pluginView {
	m.refreshMu.Lock()
	if cur := m.refreshCur; cur != nil {
		m.refreshMu.Unlock()
		select {
		case <-cur.done:
		case <-ctx.Done():
		}
		m.refreshMu.Lock()
		res := cur.res
		m.refreshMu.Unlock()
		if res == nil {
			return m.snapshot()
		}
		return res
	}
	cur := &refreshCall{done: make(chan struct{})}
	m.refreshCur = cur
	m.refreshMu.Unlock()

	res := m.doRefresh(ctx)

	m.refreshMu.Lock()
	cur.res = res
	m.refreshCur = nil
	m.refreshMu.Unlock()
	close(cur.done)
	return res
}

// doRefresh 重扫插件根并做差量收敛：新增登记 + 拉起，消失注销 + 停进程，
// 目录/命令变化同步到 plugin_state；未变化不动作。
func (m *Manager) doRefresh(ctx context.Context) []pluginView {
	found, ids := m.scan()
	reconciled := true
	if err := m.reconcilePluginState(found); err != nil {
		// DB 暂不可用：新插件按默认启用，已有插件保持当前启停意图（不误停/误启）。
		reconciled = false
		m.logf("plugin_state: 收敛失败: %v", err)
	}
	var added, removed, waiting, toEnable, toDisable []*Plugin

	m.mu.Lock()
	for id, p := range m.plugins {
		if _, ok := found[id]; !ok {
			removed = append(removed, p)
		}
	}
	for _, id := range ids {
		np := found[id]
		if old, ok := m.plugins[id]; ok {
			// 未变化：保留运行态；只刷新启动描述与 DB 启停标记（不无条件重启）。
			old.mu.Lock()
			old.Meta = np.Meta
			old.Root = np.Root
			enabledChanged := reconciled && old.enabled != np.enabled
			if reconciled {
				old.enabled = np.enabled
			}
			old.mu.Unlock()
			if enabledChanged {
				if np.enabled {
					old.mu.Lock()
					old.stopReq = false
					old.mu.Unlock()
					toEnable = append(toEnable, old)
				} else {
					toDisable = append(toDisable, old)
				}
			}
			found[id] = old
			continue
		}
		added = append(added, np)
		if np.enabled {
			waiting = append(waiting, np)
		}
	}
	m.plugins = found
	m.order = ids
	m.mu.Unlock()

	for _, p := range removed {
		m.broadcast(TopicUnregistered, map[string]any{"id": p.ID})
		m.logf("plugin-refresh: 目录已消失 id=%s（注销并停止进程）", p.ID)
		go m.stopPlugin(p, false)
	}
	for _, p := range toDisable {
		m.logf("plugin-refresh: plugin_state enabled=false id=%s（停止进程）", p.ID)
		go m.stopPlugin(p, true)
	}
	for _, p := range toEnable {
		m.publishRegistered(p)
		m.startSupervise(p)
	}
	for _, p := range added {
		m.publishRegistered(p)
		if !p.enabled {
			m.setStatus(p, StatusDisabled, "")
			continue
		}
		m.startSupervise(p)
	}

	// D6：刷新完成 = 本批新增插件全部上报（不等 status=running）。
	waitCtx, cancel := context.WithTimeout(ctx, refreshWaitTimeout)
	defer cancel()
	for _, p := range waiting {
		select {
		case <-p.helloSig:
		case <-waitCtx.Done():
			m.logf("plugin-refresh: 等待插件上报超时 id=%s（按当前状态返回）", p.ID)
			return m.snapshot()
		}
	}
	return m.snapshot()
}

// ── 启动并发闸门（PLUGIN-LOAD-1 D9）────────────────────────

// acquireStartSlot 占用一个启动槽（阻塞直到有空位或宿主退出）。
func (m *Manager) acquireStartSlot(p *Plugin) bool {
	if m.ctx != nil {
		// 优先响应宿主退出（避免 select 在 ctx 已结束但槽位有空时随机选中发送）。
		select {
		case <-m.ctx.Done():
			return false
		default:
		}
		select {
		case <-m.ctx.Done():
			return false
		case m.startSlots <- struct{}{}:
		}
	} else {
		m.startSlots <- struct{}{}
	}
	p.mu.Lock()
	p.slotHeld = true
	p.mu.Unlock()
	return true
}

// releaseStartSlot 释放启动槽（幂等：hello 上报与进程退出都会调用）。
func (m *Manager) releaseStartSlot(p *Plugin) {
	p.mu.Lock()
	held := p.slotHeld
	p.slotHeld = false
	p.mu.Unlock()
	if !held {
		return
	}
	select {
	case <-m.startSlots:
	default:
	}
}

// signalHello 标记「本次进程已上报」（manifest / UI / MCP 任一）：
// 释放启动槽并唤醒 `plugin-refresh` 的等待（D6）。
func (m *Manager) signalHello(p *Plugin) {
	m.releaseStartSlot(p)
	p.helloOnce.Do(func() {
		if p.helloSig != nil {
			close(p.helloSig)
		}
	})
}

// ── 进程守护 ─────────────────────────

// startSupervise 保证同一插件同时只有一个守护 goroutine（避免重复「禁用→启用」叠加）。
func (m *Manager) startSupervise(p *Plugin) {
	p.mu.Lock()
	if p.supervising {
		p.mu.Unlock()
		return
	}
	p.supervising = true
	p.mu.Unlock()

	// 与 Stop 的 wg.Wait 互斥：Stop 置 started=false 后不再接受新守护登记，
	// 避免 WaitGroup 在 Wait 期间被 Add（Go 明确禁止 0 → >0 的 Add 与 Wait 并发）。
	m.mu.Lock()
	if !m.started || (m.ctx != nil && m.ctx.Err() != nil) {
		m.mu.Unlock()
		p.mu.Lock()
		p.supervising = false
		p.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()

	go m.supervise(p)
}

func (m *Manager) supervise(p *Plugin) {
	defer func() {
		p.mu.Lock()
		p.supervising = false
		p.mu.Unlock()
		m.wg.Done()
	}()
	// D15：监管参数宿主默认 + 上报可选覆盖（每轮重读 manifest，hello 后按上报值生效）。
	var (
		backoff time.Duration
		lastMf  *Manifest
	)
	for {
		mf := p.manifest()
		// manifest 首次上报 / 变化 → 退避基数改按上报值重新取（已翻倍的退避只在同一 manifest 下累加）。
		if mf != lastMf {
			lastMf = mf
			backoff = 0
		}
		if backoff <= 0 {
			backoff = time.Duration(mf.Runtime.Restart.BackoffMS) * time.Millisecond
			if backoff <= 0 {
				backoff = time.Second
			}
		}
		maxBackoff := time.Duration(mf.Runtime.Restart.MaxBackoffMS) * time.Millisecond
		if maxBackoff <= 0 {
			maxBackoff = 30 * time.Second
		}
		maxFails := mf.Runtime.Restart.MaxFails
		if maxFails <= 0 {
			maxFails = 3
		}
		p.mu.Lock()
		if p.stopReq {
			p.mu.Unlock()
			return
		}
		genBefore := p.gen
		seqBefore := p.lifeSeq
		p.mu.Unlock()
		m.setStatus(p, StatusStarting, "")
		// D9：spawn → hello 段占一个启动槽；hello 上报或进程退出即释放。
		if !m.acquireStartSlot(p) {
			return
		}
		// 占槽后复核「停止意图」：Stop 的 stopPlugin 可能与上面的检查并发，
		// 此时不得再拉起新进程（否则会在宿主收尾后留下孤儿进程）。
		p.mu.Lock()
		stopNow := p.stopReq
		p.mu.Unlock()
		if stopNow {
			m.releaseStartSlot(p)
			return
		}
		err := m.runOnce(p)
		// 进程退出：无论是否上报过都必须放槽 + 唤醒 refresh 等待，避免刷新被卡住。
		m.signalHello(p)
		p.mu.Lock()
		genNow := p.gen
		seqNow := p.lifeSeq
		stopping := p.stopReq
		enabled := p.enabled
		// 快速「停用 → 重新启用」下，本次进程可能已被新代次取代（`setEnabled` 另起
		// supervise 拉起新进程，gen 至少 +2）或启停意图已被后续 setEnabled 覆盖
		// （lifeSeq 变化）→ 旧 supervise 不得再写状态 / 再拉起，
		// 否则会把新进程的运行态覆盖成 stopped（实测 2026-11-01：history 卡在非 running）。
		stale := genNow > genBefore+1 || seqNow != seqBefore
		if !stale {
			p.restarts++
		}
		n := p.restarts
		p.mu.Unlock()
		if stale {
			// 已被新代次 / 新启停意图取代：新进程可能已重新注册 MCP / topics，
			// 旧守护不得清理（否则会误删新进程刚注册的资源）。
			return
		}

		// 本代进程已退出（崩溃或干净退出）。插件销毁口径：注销 MCP + manifest 主题
		// （topic 消失、订阅表保留）；若随后重启，新进程 hello 会重新注册。
		m.cleanupPluginRegistration(p)

		if stopping {
			m.setStatus(p, StatusStopped, "")
			return
		}
		// 干净退出且插件已禁用 → 正常停止态；不重启。
		if err == nil && !enabled {
			m.setStatus(p, StatusStopped, "")
			return
		}
		if n > maxFails {
			detail := ""
			if err != nil {
				detail = err.Error()
			}
			m.setStatus(p, StatusError, detail)
			m.logf("plugin-failed id=%s restarts=%d err=%v", p.ID, n-1, err)
			return
		}
		// 干净退出但仍 enabled = 进程主动退出（非显式停用）→ 与异常退出走同一重启路径
		// （同一 backoff / maxFails 口径），避免插件「悄悄消失」而 UI 仍显示 enabled。
		if err == nil {
			m.logf("plugin-exited id=%s（进程干净退出，enabled=true → 按重启策略重启）", p.ID)
		}
		m.setStatus(p, StatusStarting, fmt.Sprintf("异常退出，%s 后重启（%d/%d）", backoff, n, maxFails))
		select {
		case <-time.After(backoff):
		case <-m.ctx.Done():
			return
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (m *Manager) runOnce(p *Plugin) error {
	// 启动命令来自 plugin.ini 的 `cmd`：可以是插件目录内的 exe，
	// 也可以是 PATH 上的解释器（如 python / node）。
	p.mu.Lock()
	meta := p.Meta
	root := p.Root
	p.mu.Unlock()
	exe, args := meta.command()
	if filepath.IsAbs(exe) || strings.ContainsAny(exe, `/\`) || strings.HasSuffix(strings.ToLower(exe), ".exe") {
		if !filepath.IsAbs(exe) {
			exe = filepath.Join(root, exe)
		}
	}
	dataDir := filepath.Join(m.opts.DataDir, "plugins", p.ID)
	if err := os.MkdirAll(filepath.Join(dataDir, "logs"), 0o755); err != nil {
		return err
	}
	// 配置落库 → 每次 spawn 前物化运行时快照（插件侧仍按文件读取，行为不变）。
	if err := m.materializeConfig(p.ID); err != nil {
		m.logf("plugin-config: 物化失败 id=%s err=%v（继续启动，插件读到旧快照）", p.ID, err)
	}
	logPath := filepath.Join(dataDir, "logs", "plugin.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = root
	// 插件 exe 为 console 子系统：宿主是 windowsgui 子系统，不隐藏会闪控制台黑框
	// （stdout/stderr 已重定向到插件日志文件，隐藏控制台不影响通信）。
	cmd.SysProcAttr = protocol.SysProcAttr()
	cmd.Env = append(os.Environ(),
		"CHONKPILOT_PLUGIN_ADDR="+m.pluginAddr(),
		"CHONKPILOT_PLUGIN_ROOT="+p.Root,
		"CHONKPILOT_PLUGIN_DATA_DIR="+dataDir,
		"CHONKPILOT_PLUGIN_CONFIG="+filepath.Join(dataDir, "config.json"),
		"CHONKPILOT_PLUGIN_SECRETS="+filepath.Join(dataDir, "secrets.json"),
	)
	// stdout/stderr 逐行分流（PLUGIN-LOG-1）：全局 plugin.log 字节不变，另把带 `wd=` 标签的
	// 行镜像追加到项目日志（未注入 ProjectLogPath 时 splitter 只做透传）。
	var out io.Writer = logFile
	if m.opts.ProjectLogPath != nil {
		sink := newLogMirror(logFile, func(wd string) string {
			return m.opts.ProjectLogPath(wd, p.ID)
		})
		defer sink.Close()
		out = sink
	}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("start: %w", err)
	}
	p.mu.Lock()
	p.cmd = cmd
	p.pid = cmd.Process.Pid
	p.startedAt = time.Now()
	p.gen++
	// 本代进程退出信号（stopPlugin 事件驱动等待；代际由 p.exitSig 指针 + gen 校验）。
	sig := make(chan struct{})
	p.exitSig = sig
	p.mu.Unlock()

	// 健康检查（manifest runtime.health）：连续 fail_threshold 次 ping 失败 → kill，
	// 由 supervise 走退避重启（与崩溃同一收口路径）。
	stopHealth := make(chan struct{})
	if m.opts.RequestPlugin != nil {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.healthLoop(p, cmd, stopHealth)
		}()
	}
	err = cmd.Wait()
	close(stopHealth)
	_ = logFile.Close()
	p.mu.Lock()
	// 只有**仍属本代**才 close（快速重启时新进程已换 exitSig → 旧 Wait 不得关闭新信号）。
	if p.exitSig == sig {
		close(sig)
		p.exitSig = nil
	}
	p.cmd = nil
	p.pid = 0
	p.mu.Unlock()
	return err
}

// healthLoop 周期性 ping 插件；连续失败达阈值后 kill 本进程（触发 supervise 重启）。
func (m *Manager) healthLoop(p *Plugin, cmd *exec.Cmd, stop <-chan struct{}) {
	tk := time.NewTicker(15 * time.Second)
	defer tk.Stop()
	fails := 0
	for {
		select {
		case <-stop:
			return
		case <-m.ctx.Done():
			return
		case <-tk.C:
		}
		// D15：健康检查参数每轮重读（hello 上报后按上报值生效）。
		h := p.manifest().Runtime.Health
		interval := time.Duration(h.IntervalMS) * time.Millisecond
		if interval <= 0 {
			interval = 15 * time.Second
		}
		timeout := time.Duration(h.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = 3 * time.Second
		}
		threshold := h.FailThreshold
		if threshold <= 0 {
			threshold = 3
		}
		tk.Reset(interval)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		_, err := m.opts.RequestPlugin(ctx, p.ID, "plugin.sys.ping", nil)
		cancel()
		if err == nil {
			fails = 0
			continue
		}
		fails++
		if fails < threshold {
			continue
		}
		m.logf("plugin-unhealthy id=%s fails=%d err=%v（kill 并重启）", p.ID, fails, err)
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return
	}
}

// waitProcessExit 等**本代**进程退出信号至多 grace（事件驱动，替代原 100ms 轮询）。
// 返回 true = 宽限期到 / manager ctx 结束 → 调用方应 Kill。
func (m *Manager) waitProcessExit(sig <-chan struct{}, grace time.Duration) bool {
	timer := time.NewTimer(grace)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()
	var ctxDone <-chan struct{}
	if m.ctx != nil {
		ctxDone = m.ctx.Done()
	}
	select {
	case <-sig:
		return false // 进程已退出（cmd.Wait 返回 → close exitSig）
	case <-timer.C:
		return true // 宽限期到 → Kill
	case <-ctxDone:
		return true // manager 收尾：不再等，Kill 兜底
	}
}

func (m *Manager) stopPlugin(p *Plugin, disabled bool) {
	p.mu.Lock()
	if p.stopping {
		p.mu.Unlock()
		return
	}
	p.stopping = true
	p.stopReq = true
	p.mu.Unlock()
	m.setStatus(p, StatusStopping, "")
	if m.opts.ShutdownPlugin != nil {
		m.opts.ShutdownPlugin(p.ID)
	}
	// D15：优雅关停宽限 = 宿主默认 5s + 上报可选覆盖。
	grace := time.Duration(p.manifest().Runtime.Stop.GraceMS) * time.Millisecond
	if grace <= 0 {
		grace = 5 * time.Second
	}
	p.mu.Lock()
	cmd := p.cmd
	sig := p.exitSig
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		// 事件驱动：等 cmd.Wait() 收尾后 close 的 exitSig；超时才 Kill（不再 Sleep 轮询）。
		_ = m.waitProcessExit(sig, grace)
	}
	p.mu.Lock()
	cmd = p.cmd
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	// 快速「停用 → 重新启用」：`setEnabled(true)` 已把 stopReq 清回 false 并拉起新进程。
	// 此时旧 stop 流程的收尾**不得**回写 enabled=false / status=disabled，也不得注销
	// 新进程刚注册的 MCP（否则 UI 显示禁用、工具面被摘；实测 2026-11-01 history）。
	p.mu.Lock()
	reEnabled := !p.stopReq
	p.mu.Unlock()
	if !reEnabled {
		m.cleanupPluginRegistration(p)
	}
	p.mu.Lock()
	p.stopping = false
	if disabled && !reEnabled {
		p.enabled = false
	}
	p.restarts = 0
	p.mu.Unlock()
	if disabled {
		if !reEnabled {
			m.setStatus(p, StatusDisabled, "")
		}
	} else {
		m.setStatus(p, StatusStopped, "")
	}
}

// cleanupPluginRegistration 清理插件销毁后的注册资源（MCP + manifest topics）。
//
// 口径：插件进程消失（显式停用 / 崩溃 / 干净退出）→ MCP server 注销、topic 按 owner
// 删除；订阅表保留，重新启用并 hello 后会重新登记。两处均幂等（重复调用无副作用）。
func (m *Manager) cleanupPluginRegistration(p *Plugin) {
	if err := m.unregisterMCP(context.Background(), p.ID); err != nil {
		m.logf("plugin-cleanup: 注销 MCP 失败 id=%s err=%v", p.ID, err)
	}
	if m.opts.Topics != nil {
		if n := m.opts.Topics.UnregisterOwner("plugin:" + p.ID); n > 0 {
			m.logf("plugin-topics: 插件 %s 退出，注销 %d 个主题", p.ID, n)
		}
	}
}

// waitGoroutines 等待守护 / 健康检查 goroutine 退出；超时只留痕（不阻塞宿主退出）。
func (m *Manager) waitGoroutines(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		m.logf("pluginmgr: 等待后台 goroutine 退出超时（%s）", timeout)
	}
}

// ── 插件声明的 MQ 主题（阶段 3a，纯元数据）────────────────────────

// topicScopeGlobal 是 manifest topics[].scope 的缺省值（normalizeManifest 补齐）。
const topicScopeGlobal = string(topics.ScopeGlobal)

// registerPluginTopics 把 manifest 声明的 topics 登记到主题注册表（owner=plugin:<id>）。
// 尽力而为：scope 非法 / 注册冲突只记日志，不阻塞 hello（不强制拦截 publish/subscribe）。
func (m *Manager) registerPluginTopics(pluginID string, decls []TopicDecl) {
	if m.opts.Topics == nil {
		return
	}
	owner := "plugin:" + pluginID
	for _, d := range decls {
		scope, ok := parseTopicScope(d.Scope)
		if !ok {
			m.logf("plugin-topics: 插件 %s 主题 %q 的 scope 非法(%q)，跳过", pluginID, d.Topic, d.Scope)
			continue
		}
		if err := m.opts.Topics.Register(topics.Spec{Topic: d.Topic, Scope: scope}, owner); err != nil {
			m.logf("plugin-topics: 插件 %s 注册主题 %q 失败: %v", pluginID, d.Topic, err)
		}
	}
}

// parseTopicScope 解析 manifest 的 scope（允许 inventory 的 instance-required/optional 别名）。
func parseTopicScope(s string) (topics.Scope, bool) {
	switch strings.TrimSpace(s) {
	case "global":
		return topics.ScopeGlobal, true
	case "workdir":
		return topics.ScopeWorkdir, true
	case "instance", "instance-required", "instance-optional":
		return topics.ScopeInstance, true
	case "session":
		return topics.ScopeSession, true
	case "local":
		return topics.ScopeLocal, true
	default:
		return "", false
	}
}

func (m *Manager) pluginAddr() string {
	if v := strings.TrimSpace(os.Getenv("CHONK_PLUGIN_LISTEN")); v != "" {
		return v
	}
	return pluginbridge.DefaultAddr()
}

// ── 状态与广播 ─────────────────────────

func (m *Manager) setStatus(p *Plugin, status, detail string) {
	p.mu.Lock()
	p.status = status
	p.detail = detail
	p.mu.Unlock()
	m.broadcast(TopicStatus, map[string]any{"id": p.ID, "status": status, "detail": detail})
}

func (m *Manager) broadcast(topic string, payload any) {
	if m.opts.Bus == nil {
		return
	}
	// fire-and-forget（总线 promise 退场，2026-11-19）：插件管理面事件无应答方。
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = m.opts.Bus.Publish(topic, raw)
}

func (m *Manager) publishRegistered(p *Plugin) {
	m.broadcast(TopicRegistered, map[string]any{"plugin": m.view(p)})
}

// publishUIEvent 广播插件 UI 事件（PLUGIN-INSTANCE-1）：
// `instanceID` 非空 → 提升到载荷**顶层** `instance_id`，复用 GUI 桥的实例精确过滤（定向投递）；
// 为空 → 不带该键（广播，载荷逐字节等价旧口径）。
func (m *Manager) publishUIEvent(pluginID, instanceID, topic string, payload json.RawMessage) {
	ev := map[string]any{"id": pluginID, "topic": topic, "payload": payload}
	if instanceID != "" {
		ev["instance_id"] = instanceID
	}
	m.broadcast(TopicUIEvent, ev)
}

type pluginView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Icon        string `json:"icon"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
	Enabled     bool   `json:"enabled"`
	Product     bool   `json:"product"`
	PID         int    `json:"pid"`
	StartedAt   string `json:"started_at"`
	// Command 是启动命令（来自 plugin.ini 的 cmd），插件维护卡片展示用。
	Command string `json:"command"`
	// ConfigView 是配置视图 id（约定 ui.views 中 id=config；空 = 未注册配置页 → 不显示配置按钮）。
	ConfigView string `json:"config_view"`
	// SelfServe 是「插件自持 webui」（`ui.selfServe`）：资源由插件经 UDS 提供，
	// 前端路由已统一 `/plugins/<id>/…`；本字段保留用于遥测 / 兼容（前端不再据此分流）。
	SelfServe bool      `json:"self_serve"`
	Views     []View    `json:"views"`
	Menus     []Menu    `json:"menus"`
	Statusbar []BarItem `json:"statusbar"`
	// Actions 是插件注册的动作按钮（名称 / 图标 / 命令 / 打开容器），与布局栏按钮同形。
	Actions      []ButtonAction `json:"actions"`
	ConfigFields []ConfigField  `json:"config_fields"`
	Tools        []string       `json:"tools"`
	Permissions  map[string]any `json:"permissions"`
}

func (m *Manager) view(p *Plugin) pluginView {
	p.mu.Lock()
	status, detail, pid, started, enabled := p.status, p.detail, p.pid, p.startedAt, p.enabled
	ui := p.ui
	tools := append([]string(nil), p.tools...)
	// 上报前 manifest 只有 id（+ 缓存 name/icon）；上报后整体替换指针。
	mf := p.Manifest
	command := p.Meta.launchCommand()
	p.mu.Unlock()
	v := pluginView{
		ID: p.ID, Name: mf.Name, Version: mf.Version, Icon: mf.Icon,
		Description: mf.Description, Status: status, Detail: detail, Enabled: enabled,
		Product: mf.Product, PID: pid, Tools: tools,
		Command:      command,
		ConfigView:   mf.configViewID(),
		SelfServe:    mf.UI.SelfServe,
		Views:        mf.UI.Views,
		Menus:        mf.UI.Menus,
		Statusbar:    mf.UI.Statusbar,
		Actions:      mf.UI.Actions,
		ConfigFields: mf.Config.Fields,
	}
	if !started.IsZero() {
		v.StartedAt = started.Format(time.RFC3339)
	}
	if len(ui) > 0 {
		var dyn struct {
			Views     []View         `json:"views"`
			Menus     []Menu         `json:"menus"`
			Statusbar []BarItem      `json:"statusbar"`
			Actions   []ButtonAction `json:"actions"`
			SelfServe *bool          `json:"self_serve"`
		}
		if json.Unmarshal(ui, &dyn) == nil {
			if dyn.SelfServe != nil {
				v.SelfServe = *dyn.SelfServe
			}
			if len(dyn.Views) > 0 {
				v.Views = dyn.Views
			}
			if len(dyn.Menus) > 0 {
				v.Menus = dyn.Menus
			}
			if len(dyn.Statusbar) > 0 {
				v.Statusbar = dyn.Statusbar
			}
			if len(dyn.Actions) > 0 {
				v.Actions = dyn.Actions
			}
		}
	}
	return v
}

func (m *Manager) viewByID(id string) (pluginView, bool) {
	m.mu.Lock()
	p := m.plugins[id]
	m.mu.Unlock()
	if p == nil {
		return pluginView{}, false
	}
	return m.view(p), true
}

func (m *Manager) plugin(id string) *Plugin {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.plugins[id]
}
