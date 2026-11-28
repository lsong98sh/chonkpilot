//go:build windows

// 客户端导出面：供 **host 装配包**（`chonkpilot-gui/host`，单体装配宿主）单向调用的最小 API。
//
// 方向约束（拆包目标）：`host` → `gui` 单向依赖；**`gui` 绝不 import `host`**。本文件把窗口
// 工厂/桥/测试通道等**客户端**能力以导出构造器 + 句柄暴露给 host，使 host 只需调导出 API 即可
// 完成单体装配，而 gui 包本身不再链接 llm/server / filesys / plugin* / gateway 等重依赖
// （flash 薄壳 `import chonkpilot-gui` 遂不再把重依赖编进产物）。
package gui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// Server 是 gui 客户端窗口装配实际依赖的内嵌会话服务方法子集（**解耦 chonkpilot-llm/server**）：
// 仅两个判定方法。host 装配包传入具体 `*server.Server`（满足本接口），gui 侧只按接口调用。
type Server interface {
	// RequireAuth 判定本形态是否要求认证（PRODSIM-1：本地 auth 已删 → 恒 false）。
	RequireAuth() bool
}

// EnvConfig 是 host 装配包构造 Env 的参数（与 hostEnv 字段一一对应）。
type EnvConfig struct {
	Bus            mq.Bus
	DistFS         fs.FS // 已 fs.Sub 到 dist 根（embed 前缀 frontend/dist 已剥离）
	WorkDir        string
	DataDir        string // 数据层分支判据（desktop 缺省为空，12-数据层 §3）
	ProjectDataDir string // 项目数据根（prj 层；fileserver 白名单用）
	PrjUsrRoot     string // prjusr 数据根（附件/截图落盘根）
	LogDir         string
	// PluginDataDir = 插件平台数据根（日志窗口按插件查看 `logs/plugin.log`，G-83 ④）。
	PluginDataDir string
	Form           string
	// Server = 内嵌会话服务（nil = --no-server UI 注入测试模式 / 远程薄壳模式）。
	// ⚠️ host 传入 **nil 接口值**（非 typed-nil），否则 `env.srv != nil` 判定会失真。
	Server Server
	// DataOffline = 本地无数据服务（--no-server UI 注入测试模式）：置位后桥 data-* 快速失败
	// 返回空信封，不经总线等 3s 超时。远程薄壳（flash）**非**此处（其 data-* 经 UDS 转发）。
	DataOffline bool
	// PluginAsset 向**已就绪插件**请求其自持 webui 资源（`GET /plugins/<id>/<path>`，
	// PLUGIN-UI-1）；nil = 未启用插件平台（该路由恒 404）。
	PluginAsset func(ctx context.Context, id, path string) ([]byte, bool, error)
	// PluginAssetVersion 返回插件资源缓存版本分量（版本 + 重启代次）；nil = 空（不失效）。
	PluginAssetVersion func(id string) string
	// PluginAction 把一条 UI 动作透传给**已就绪插件**（`POST /plugins/<id>/api/<action>`，
	// PLUGIN-UI-1 第二段）；nil = 未启用插件平台（该路由恒 404）。
	PluginAction func(ctx context.Context, id, action string, payload map[string]any) (any, error)
}

// Env 是窗口工厂的进程级装配上下文（host 经 NewEnv 构造后单向调用）。
// 导出别名仅为 host 提供句柄；内部字段保持非导出。
type Env = hostEnv

// NewEnv 由 host 装配包构造进程级窗口装配上下文（注册表一并建立）。
func NewEnv(cfg EnvConfig) *Env {
	e := &hostEnv{
		bus:            cfg.Bus,
		distFS:         cfg.DistFS,
		workDir:        cfg.WorkDir,
		dataDir:        cfg.DataDir,
		projectDataDir: cfg.ProjectDataDir,
		prjUsrRoot:     cfg.PrjUsrRoot,
		logDir:         cfg.LogDir,
		pluginDataDir:  cfg.PluginDataDir,
		form:           cfg.Form,
		srv:            cfg.Server,
		dataOffline:    cfg.DataOffline,
		windows:        newWindowRegistry(),
		projects:       map[string]*projectCtx{},
		pluginAssets:   newPluginAssetHandler(cfg.PluginAsset, cfg.PluginAssetVersion),
		pluginActions:  newPluginActionHandler(cfg.PluginAction),
		owners:         map[string]ownerRec{},
	}
	// 运行态归属镜像（SCOPE-1：同一 dialog 不得在两个窗口打开）：订阅既有
	// `session-turn-start` / `session-complete` 维护 session → 实例，`gui.window.open-chat`
	// 据此激活既有窗口（见 owner.go）。总线为空（--no-server）→ 不启用（无运行态可言）。
	e.startOwnerTracking()
	// 全局 Ask 中心缓存镜像（2026-11-05）：订阅 server 的 ask-center-add/remove，保持进程级
	// 宿主缓存与后端权威一致（超时/轮次收尾等 server 侧摘除会即时反映到 gui.ask.list 兜底）。
	e.startAskCenterBus()
	return e
}

// Window 是一个窗口宿主句柄（host 只读使用）。
type Window = windowHost

// Done 返回本窗口关闭（Run 返回且收尾完成）的信号。
func (h *windowHost) Done() <-chan struct{} { return h.done }

// Bridge 返回本窗口的桥（host 主窗口接线读 prj 配置用）。
func (h *windowHost) Bridge() Bridge { return h.br }

// ProjectConfig 描述一个项目主窗口（PRODSIM-1：单进程多项目，同 work_dir 唯一）。
type ProjectConfig struct {
	WorkDir        string
	DataDir        string // 数据层分支判据（desktop 缺省空）
	ProjectDataDir string
	PrjUsrRoot     string
	Title          string
	// Hidden = 以**隐藏**方式打开（SANDBOX-WRITE-1 P3 / C13·C17：定时任务首次执行时由宿主隐藏打开）。
	// 窗口**照常创建、走完整打开流程**（`instance-register` / `workdir-opened` / 通知各插件 / 索引
	// 全部照常），只是建窗后**不显示、不抢焦点**；用户从托盘「项目列表」点选即显形
	// （`ActivateProject` → show）。**已打开**的项目再以 Hidden 调用 → 不改变可见性（不前置）。
	Hidden bool
	// OnWired 在**窗口线程**上、webview 建好（句柄/桥/handler 就绪）后、导航前调用；
	// 返回错误 → 中止建窗。
	OnWired func(*Window) error
}

// ProjectInfo 是托盘「项目列表」的只读条目。
type ProjectInfo struct {
	WorkDir string
	Title   string
}

// OpenProject 打开或**激活**一个项目的主窗口（同 work_dir 唯一，PRODSIM-1）：
//   - 已打开 → ShowWindow 前置该主窗口，返回 (window, true, nil)（`cfg.Hidden` → **不前置**，
//     只复用既有窗口，可见性不变）；
//   - 未打开 → 新建主窗口并登记 `work_dir → 项目上下文`，返回 (window, false, nil)
//     （`cfg.Hidden` → 建窗后保持隐藏，见 [ProjectConfig.Hidden]）。
//
// 主窗口 URL 携带 `?work-dir=<path>`（前端 claim 时作为提议上送，服务端不再回落启动参数）。
func (e *Env) OpenProject(cfg ProjectConfig) (*Window, bool, error) {
	if old := e.lookupProject(cfg.WorkDir); old != nil && old.mainHost != nil {
		if !cfg.Hidden {
			old.mainHost.show()
			e.setLastActive(old.workDir)
		}
		return old.mainHost, true, nil
	}
	p := &projectCtx{
		workDir:        cfg.WorkDir,
		dataDir:        cfg.DataDir,
		projectDataDir: cfg.ProjectDataDir,
		prjUsrRoot:     cfg.PrjUsrRoot,
		windows:        newWindowRegistry(),
	}
	got, created := e.addProject(p)
	if !created && got.mainHost != nil {
		if !cfg.Hidden {
			got.mainHost.show()
			e.setLastActive(got.workDir)
		}
		return got.mainHost, true, nil
	}
	p = got

	var onWired func(*windowHost) error
	if cfg.OnWired != nil {
		onWired = func(h *windowHost) error { return cfg.OnWired(h) }
	}
	h, err := startWindow(e, windowSpec{
		role:      roleMain,
		proj:      p,
		title:     cfg.Title,
		url:       appOrigin + "/?work-dir=" + url.QueryEscape(cfg.WorkDir),
		frameless: true,
		// 隐藏打开（C13/C17）：窗口照常创建（桥 → instance-register 照发），仅不显示 / 不抢焦点。
		hidden: cfg.Hidden,
		// owner 暂不启用（PRODSIM-1）：Windows 的 owned window **不出现在任务栏**，
		// 主窗口设 owner=日志窗口 会让用户无法从任务栏切回。窗口从属关系改造留待真机验收。
		onWired: onWired,
	})
	if err != nil {
		e.removeProject(p)
		return nil, false, err
	}
	p.mainHost = h
	p.windows.setMain(h)
	if !cfg.Hidden {
		// 隐藏打开不参与「最近活动项目」判定（单实例二次启动的前置目标不应是隐藏窗口）。
		e.setLastActive(p.workDir)
	}
	return h, false, nil
}

// SetProjectOpener 注入「同进程打开项目」回调（gui.dir.open 用；PRODSIM-1）。
// nil = 未接线（旧行为：桥 spawn 新进程）。
func (e *Env) SetProjectOpener(fn func(dir string) error) { e.projectOpener = fn }

// Projects 返回当前已打开项目（托盘「项目列表」）。
func (e *Env) Projects() []ProjectInfo {
	ps := e.projectsSnapshot()
	out := make([]ProjectInfo, 0, len(ps))
	for _, p := range ps {
		out = append(out, ProjectInfo{WorkDir: p.workDir, Title: MainWindowTitle(p.workDir)})
	}
	return out
}

// ActivateProject 激活指定 work_dir 的主窗口（托盘点选项目；未打开 → false）。
func (e *Env) ActivateProject(workDir string) bool {
	if p := e.lookupProject(workDir); p != nil && p.mainHost != nil {
		p.mainHost.show()
		e.setLastActive(p.workDir)
		return true
	}
	return false
}

// ActivateProjectAny 前置**一个**已打开的项目主窗口（单实例二次启动用，49 §2.22.6-5）：
//  1. preferred（本次启动解析出的 work_dir）已打开 → 激活它；
//  2. 否则当前前台窗口是某项目主窗口 → 激活它；
//  3. 否则最近一次被打开/激活的项目；
//  4. 再否则按 work_dir 字典序取第一个（确定性兜底）。
//
// 一个项目都没打开 → false（调用方据此执行「打开工作目录」）。
func (e *Env) ActivateProjectAny(preferred string) bool {
	if preferred != "" && e.ActivateProject(preferred) {
		return true
	}
	if wd, ok := e.foregroundProject(); ok && e.ActivateProject(wd) {
		return true
	}
	if wd := e.lastActiveWorkDir(); wd != "" && e.ActivateProject(wd) {
		return true
	}
	infos := e.Projects()
	sort.Slice(infos, func(i, j int) bool { return infos[i].WorkDir < infos[j].WorkDir })
	for _, info := range infos {
		if e.ActivateProject(info.WorkDir) {
			return true
		}
	}
	return false
}

// foregroundProject 返回当前前台窗口所属的项目 work_dir（不是项目主窗口 → false）。
func (e *Env) foregroundProject() (string, bool) {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return "", false
	}
	for _, p := range e.projectsSnapshot() {
		if p.mainHost != nil && p.mainHost.hwnd == hwnd {
			return p.workDir, true
		}
	}
	return "", false
}

// LogWindowSpec 描述日志窗口（PRODSIM-1）：进程级唯一、创建后默认隐藏、关闭 = 收起。
type LogWindowSpec struct {
	Title string
}

// StartLogWindow 创建日志窗口（隐藏 + 关闭=收起）。它是 server 进程的窗口载体：
// 所有项目主窗口关闭后进程仍靠它 + 托盘常驻。
func (e *Env) StartLogWindow(spec LogWindowSpec) (*Window, error) {
	h, err := startWindow(e, windowSpec{
		role:        roleLog,
		title:       spec.Title,
		url:         appOrigin + "/#log",
		frameless:   false, // 原生标题栏（可最小化/拖动；关闭由 HideOnClose 接管）
		hidden:      true,
		hideOnClose: true,
	})
	if err != nil {
		return nil, err
	}
	e.setLogWindow(h)
	return h, nil
}

// ShowLogWindow 显示并前置日志窗口（托盘「显示日志」）。
func (e *Env) ShowLogWindow() {
	if h := e.logWindow(); h != nil {
		h.show()
	}
}

// HideLogWindow 隐藏日志窗口（托盘「隐藏日志」/ 关闭时收起）。
func (e *Env) HideLogWindow() {
	if h := e.logWindow(); h != nil {
		h.hide()
	}
}

// LogWindowHWND 返回日志窗口句柄（0 = 未创建；托盘/owner 接线用）。
func (e *Env) LogWindowHWND() uintptr {
	if h := e.logWindow(); h != nil {
		return h.hwnd
	}
	return 0
}

// CloseLogWindow 强制关闭日志窗口（程序退出收尾；无视 HideOnClose）。
func (e *Env) CloseLogWindow() {
	if h := e.logWindow(); h != nil {
		h.destroyForced()
	}
}

// Shutdown 关闭**所有项目**（主窗口 + 小窗口）与进程级窗口表（flash）。
// 托盘「退出」收尾用；主窗口关闭本身不退出进程（见 finish）。
func (e *Env) Shutdown() {
	e.stopOwnerTracking() // 运行态归属镜像退订（进程收尾，幂等）
	for _, p := range e.projectsSnapshot() {
		p.windows.shutdown()
		if p.mainHost != nil {
			p.mainHost.destroy()
		}
	}
	e.windows.shutdown()
}

// HasTestServer 判定 --test-port 通道是否已接线（多项目时只绑进程内**第一个**主窗口）。
func (e *Env) HasTestServer() bool { return e.testServer() != nil }

// TestServer 是 --test-port 测试通道句柄（host 收尾时 Shutdown）。
type TestServer struct{ *testServer }

// SetQuit 挂上优雅退出回调（`POST /quit` 使用）：与托盘「退出」同路径收尾，
// 供 systest 收尾替代 taskkill /F（后者不摘托盘图标 → 残影堆积）。
func (t *TestServer) SetQuit(fn func()) {
	if t != nil && t.testServer != nil {
		t.testServer.SetQuit(fn)
	}
}

// AttachTestServer 为主窗口接线 --test-port 测试通道（在 onWired 内、导航前调用）。
// 逐条等价于改前 runMain 的主窗口 onWired：建通道 → 起步监听 → 绑定句柄/销毁回调/handler →
// 登记为进程级测试目标 → 注入 console 捕获 → 置就绪门控。
// 返回 nil + error 表示通道不可用（webview 无 ScriptEval 能力）。
func (e *Env) AttachTestServer(h *Window, port int) (*TestServer, error) {
	ts := newTestServer(h.w, h.br)
	if ts == nil {
		return nil, errors.New("test server: webview lacks ScriptEval")
	}
	if err := ts.Start(port); err != nil {
		return nil, fmt.Errorf("test server start failed: %w", err)
	}
	ts.hwnd = h.hwnd
	ts.destroy = h.destroy
	ts.handler = h.handler
	e.setTestServer(ts)
	ts.InjectConsoleCapture(h.chromium)
	h.onReady = ts.SetReady
	return &TestServer{ts}, nil
}
