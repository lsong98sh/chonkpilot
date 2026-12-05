// Package bridge 实现 GUI 与 server 生态之间的桥（20-gui / 61-消息一览 §9）。
//
// 职责（薄桥，不做协议翻译；2026-09-04 A6 收敛态；2026-09-21 阶段 4 第二批增 config 门面）：
//   - instance 注册：启动自生成 uuid → instance-register{instance_id, work_dir, data_dir}
//     （相对主题；persist/server 经 instance-* 消息自持实例视图，桥不再直连 prj/usr 库）
//   - 事件透传：POST /publish（前端消息）→ 总线对应服务；总线事件 → 前端 emitRemote
//   - 分派：gui.* 本地面（guimsg.go）→ **config 类 data-<domain>-*（prj-config / prompt /
//     prj-security / user-config）走 data 门面**（data.go: dataViaFacade，装配处注入
//     inline 绑定；不再"再发一条 MQ 给 persist"，见 41 G-34）→ 其余 data-* 经总线 persist
//     （dataViaPersist）→ filesys.* 经总线 chonkpilot-filesys 服务 → 其余点分/单字方法
//     主题经 publishV 直通（server/gateway 写回 Result/Errors）
//   - 心跳/退出：instance-exit（GUI 退出注销）
//
// 主题（2026-09-03 域化）：业务一律写**相对主题**（session-* / task-* / instance-* /
// data-* / filesys.* / gui.* 等），命名空间前缀 chonk. 由宿主在 mq 初始化（Options.Prefix）
// 注入一次，本包不出现 chonk. 字面。
// 桥收到总线事件后按显式映射输出**稳定前端 type**（llm-receive/llm-complete/ask-user/
// tasks.started 等字符串不变）；data-*/filesys.* 等点分相对主题原名直通（不裁剪）。
//
// 文件变更跟踪（旧 dirWatcher 轮询）已随 filesys 组件化移除：前端文件变化走
// chonkpilot-filesys 服务（fswatcher → filesys.changed 广播 → 桥 > 订阅转发前端）。
package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chonkpilot/chonkpilot-gui/mqpolicy"
	"github.com/chonkpilot/chonkpilot-workspace"
	"github.com/lsong98sh/chonkpilot-framework/host/core/buscall"
	"github.com/lsong98sh/chonkpilot-framework/host/core/idgen"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
	"github.com/lsong98sh/chonkpilot-framework/host/core/osuser"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/dispatch"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// Eval 是后端 → 前端脚本执行器（WebView2 w.Eval）。
type Eval func(script string)

// Bridge 是 GUI 与 server 生态之间的桥。
type Bridge struct {
	bus        mq.Bus
	instanceID string
	workDir    string
	dataDir    string
	eval       Eval
	// caller 是共享 buscall 客户端（publishV 的 req_id 回执等待；懒构造见 busCall()）。
	caller     *buscall.Client
	callerOnce sync.Once
	// hwnd 是宿主窗口句柄（main 注入，截图 callCaptureScreen 等本地能力使用）。
	hwnd uintptr
	// selectDirMu / selectDirBusy 保证同一窗口同时最多一个原生目录框（owner-modal）。
	selectDirMu   sync.Mutex
	selectDirBusy bool
	// logDir 是 GUI 文件日志目录（main 挂上文件 sink 后注入；随 init-data 只读下发，供前端/用户定位。
	// 空 = 未挂文件 sink，init-data 字段缺省不出现，等价旧行为）。
	logDir string
	// prjUsrRoot 是 prjusr 数据根目录（个人运行态：附件/截图等非库文件的落盘根）。
	// main 在启动期按 12-数据层 §3 解析后注入（`SetPrjUsrRoot`）：data_dir 空 →
	// `<workDir>/.chonkpilot/users/<OS 用户名>`（DATAROOT-1，[24 §3.2] MW-8）；显式 data_dir → 与 prj 同根。
	// 空 = 未注入 → 回落 <workDir>/.chonkpilot（兼容旧行为，见 uploadRoot）。
	prjUsrRoot string
	// openDevTools 由 main 注入（宿主程序化打开 DevTools；gui.devtools.open 用）。
	// nil = 未接线（宿主不支持该能力）→ gui.devtools.open 明确失败，不静默。
	openDevTools func()
	// startResize 由窗口工厂注入（frameless 主窗口的系统原生 resize；gui.window.resize 用）。
	// nil = 未接线（非 frameless 窗口 / 宿主不支持）→ gui.window.resize 明确失败，不静默。
	startResize func(uintptr)
	// windowPlacement 由窗口工厂注入（GetWindowPlacement 权威读取，2026-11-04）：
	// 返回还原边界（最大化前的 NormalPosition，物理 px）与是否最大化；window 几何落盘时
	// 以它为准（最大化时前端读不到还原边界）。nil = 未接线（测试宿主等）→ 回落前端上报值。
	windowPlacement func() (x, y, w, h int, maximized, ok bool)
	// projectOpener 由宿主注入（PRODSIM-1 单进程多项目）：`gui.dir.open` 走它**同进程**
	// 打开/激活项目主窗口。nil → 旧行为（spawn 新进程；flash 等形态）。
	projectOpener func(dir string) error
	// hub 是本桥所在总线的分发出口（framework 分发器 + 主仓 WorkDirPolicy，49 §2.22.7 S1）：
	// 同一进程的**所有窗口共享一个 ">" 订阅**，本桥只作为其中一个 window sink 注册（见 Start）。
	// 发布账本（自发布防环）也移到了共享策略里（markPublished → hub.Policy.Mark）。
	// nil = 无总线（`New(..., nil)`，纯本地桥：compatEmit 等直接用 eval 的场景）。
	hub *mqpolicy.Hub

	// eventSink 是**前端事件出口**（S3：WS 通道）。nil / 返回 false → 回落 WebView Eval。
	sinkMu    sync.Mutex
	eventSink func(typ, payloadJSON, src string) bool

	// eventWaiters 供测试脚本阻塞等待特定事件（--test-port /wait-event 端点）。
	// 按 type → (waiter id → chan) 组织：超时时**按 id 精确自摘**，不误删并发等待同类型的
	// 其它 waiter（原实现超时/通知都整桶删除，会连带清掉他人 waiter）。
	eventWaitersMu sync.Mutex
	eventWaiters   map[string]map[int64]chan map[string]any
	eventWaiterSeq int64

	// PRODSIM-1：认证域（login-*）已整体移除 —— 桥不再持有令牌 / 不做 authCheck
	// （单产物 = 本机 UDS 免鉴权；认证将来统一到 registry）。

	// dataOffline = 「本地无数据服务」（--no-server UI 注入测试模式；宿主经 SetDataOffline
	// 置位）。置位后 dataCall 直接快速失败返回空信封，不经总线等待 3s 超时。
	// **flash 远程薄壳不置位**（data-* 经 UDS 转发到常驻 server）。
	dataOffline bool

	// unsub 是 Start() 注册的转发 sink 句柄（D-23：CloseInstance 注销用）。
	// fwdMu 守护 forwarding + stopRequested，注销幂等（forwarding 置 false 后重复调用为空操作）；
	// stopRequested 为 D-32 补位：stopForward 先于 Start 被请求（CloseInstance 与 Start
	// 并发）时置位，Start 便不再注册 sink，否则该 sink 永不注销、事件泄漏到已关闭窗口。
	fwdMu         sync.Mutex
	forwarding    bool
	stopRequested bool

	// suppressExit = 关闭本桥实例时**不**发 `instance-exit`（flash 远程薄壳：多窗口共享
	// 同一实例/同一 UDS 连接，实例注销只由主窗口关闭或连接断开触发，见 19 §8.11）。
	suppressExit bool

	// noInstance = 本窗口**不注册 instance**（PRODSIM-1 日志窗口）：不占实例额度、
	// 不参与 claim / 定向投递，关闭时也不发 instance-exit。仅保留 Eval 与总线订阅。
	noInstance bool

	// parentInstance 是本实例（子窗口）的**直接父窗口实例** id（空 = 顶层实例）。
	// 随 `instance-register` 的 `parent_instance` 字段上报（61 §4.1 ④；单聊 §12.4 B4 /
	// 群聊 §14.4 N18–N20「谁开的窗口指谁」逐层链）——server 端 instance 视图据此支持
	// **跨窗口定向投递**（查表取父实例 id 填进消息 `instance_id`；见 plugin/instance.DeliveryTarget）。
	parentInstance string
	// sessionID 是本实例（窗口）**绑定的会话** id（空 = 主窗口 / 未绑定）。
	// 随 `instance-register` 的 `session_id` 字段上报（61 §4.1 ④，🆕 2026-10-16 SUBCHAT-3 阶段 F-2）
	// —— server 端 instance 视图据此支持 **session → instance 反查**（plugin/instance.InstanceForSession），
	// 使定向消息（`session-ask`）投到**该会话所在窗口**（群聊 / 单聊窗口）。
	sessionID string
}

// New 创建桥（inprocess 内存总线；由 main 传入共享 mq.Bus）。
func New(instanceID, workDir, dataDir string, eval Eval, bus mq.Bus) *Bridge {
	return &Bridge{
		bus:          bus,
		instanceID:   instanceID,
		workDir:      workDir,
		dataDir:      dataDir,
		eval:         eval,
		hub:          mqpolicy.HubFor(bus),
		eventWaiters: make(map[string]map[int64]chan map[string]any),
	}
}

// InstanceID 返回实例 ID（main 读取 prj DB 恢复窗口状态用）。
func (b *Bridge) InstanceID() string { return b.instanceID }

// PrjConfigLoad 读 prj-config 域键（main 启动恢复窗口状态等用；经总线 persist 键值面，
// 与 gui.* 状态保存同源）。
func (b *Bridge) PrjConfigLoad(key string) string { return b.prjConfigLoad(key) }

// PrjConfigList 返回 prj-config 平铺 map（含 prjusr 层覆盖，见 persist 分层路由）；
// 供宿主启动期恢复窗口几何等（一次总线往返取全部键）。
func (b *Bridge) PrjConfigList() map[string]any { return b.prjConfigList() }

// WorkDir 返回工作目录。
func (b *Bridge) WorkDir() string { return b.workDir }

// SetHWND 由 main 在窗口创建后注入（截图 callCaptureScreen 等本地能力使用 b.hwnd）。
func (b *Bridge) SetHWND(h uintptr) { b.hwnd = h }

// SetLogDir 由 main 在挂上文件日志 sink 后注入（GUI 日志目录；随 init-data 只读下发）。
func (b *Bridge) SetLogDir(dir string) { b.logDir = dir }

// SetPrjUsrRoot 由 main 在启动期注入 prjusr 数据根目录（12-数据层 §3；[24 §3.2] MW-8）：
// 附件/截图等个人运行态非库文件按它落盘（见 uploadRoot）。空 = 未注入（回落旧行为）。
func (b *Bridge) SetPrjUsrRoot(dir string) { b.prjUsrRoot = dir }

// SetProjectOpener 由宿主注入「同进程打开项目」回调（PRODSIM-1 单进程多项目）：
// `gui.dir.open` 优先走它（已打开 → 激活，未打开 → 新建主窗口）；nil = 旧行为（spawn 新进程）。
func (b *Bridge) SetProjectOpener(fn func(dir string) error) { b.projectOpener = fn }

// uploadRoot 返回附件/截图落盘根：注入的 prjusr 数据根优先；未注入 → 回落 <workDir>/.chonkpilot
// （= prj 数据根，旧行为；-no-server 薄客户端/分离形态宿主不解析 prjusr 根时仍可用）。
func (b *Bridge) uploadRoot() string {
	if b.prjUsrRoot != "" {
		return b.prjUsrRoot
	}
	return filepath.Join(b.workDir, ".chonkpilot")
}

// SetDataOffline 置位「本地无数据服务」（--no-server UI 注入测试模式）：此后 dataCall 直接
// 快速失败返回空信封，不再经总线等待 3s 超时（首屏 init-data 会累积多个 dataCall → 数秒）。
// **flash 远程薄壳不置位**（其 data-* 经 UDS 转发到常驻 server，须保留总线转发路径）。
func (b *Bridge) SetDataOffline(v bool) { b.dataOffline = v }

// SetDevToolsOpener 由 main 注入「程序化打开 DevTools」能力（gui.devtools.open）。
// 与「用户能否用快捷键/右键菜单打开 DevTools」的宿主开关解耦（B3：用户入口屏蔽后，
// 仍可经状态栏调试图标 → 本回调打开）。
func (b *Bridge) SetDevToolsOpener(fn func()) { b.openDevTools = fn }

// SetWindowResizer 由窗口工厂注入「进入系统原生 resize 模态循环」能力（gui.window.resize）。
// 仅 frameless 主窗口装配（其 WebView2 子窗铺满客户区 → 系统无边缘命中区，需前端命中后回调；
// 见同级仓 chonkpilot-webview2 的 FORK.md P4）；非 frameless 窗口不装配（nil）→ gui.window.resize 明确失败。
func (b *Bridge) SetWindowResizer(fn func(uintptr)) { b.startResize = fn }

// SetWindowPlacementSource 由窗口工厂注入「宿主窗口放置信息」读取（window 几何落盘权威校正用）。
func (b *Bridge) SetWindowPlacementSource(fn func() (x, y, w, h int, maximized, ok bool)) {
	b.windowPlacement = fn
}

// SetInstanceExitSuppressed 置位「关闭本桥实例时不发 instance-exit」（flash 远程薄壳：
// 多窗口共享同一实例/同一 UDS 连接，实例注销只由主窗口关闭或连接断开触发，见 19 §8.11）。
func (b *Bridge) SetInstanceExitSuppressed(v bool) { b.suppressExit = v }

// injectAuth 历史：向请求注入**连接层令牌**。
// PRODSIM-1（本地认证域删除）后为**空操作** —— 保留调用点，避免上行路径大面积改动。
func (b *Bridge) injectAuth(payloadJSON string) string { return payloadJSON }

// SetNoInstance 标记本窗口**不注册 instance**（PRODSIM-1 日志窗口；须在 Start 前调用）：
// Start 不发 instance-register、CloseInstance 不发 instance-exit（不占实例额度）。
func (b *Bridge) SetNoInstance() { b.noInstance = true }

// SetParentInstance 注入本实例的**直接父窗口实例** id（窗口工厂在 `Start` 前调用；
// 空 = 顶层实例）。随 `instance-register.parent_instance` 上报（61 §4.1 ④），供 server
// 侧跨窗口定向投递（单聊 §12.4 B4）。flash 形态全窗口共享一个实例 → 不调用（无子实例）。
func (b *Bridge) SetParentInstance(id string) { b.parentInstance = id }

// SetSessionID 注入本实例（窗口）**绑定的会话** id（空 = 主窗口 / 未绑定；窗口工厂在 `Start`
// 前按 windowSpec.sessionID 调用）。随 `instance-register.session_id` 上报（61 §4.1 ④，
// 🆕 2026-10-16 SUBCHAT-3 阶段 F-2）：server 端据此 **session → instance 反查**，把定向消息
// （`session-ask`）投到**该会话所在窗口**（群聊 / 单聊窗口）。
func (b *Bridge) SetSessionID(id string) { b.sessionID = id }

// markPublished 记录一次本实例发布（**发布前**调用；49 §2.22.7 S1：账本已移到共享策略，
// 同一总线多窗口共用一份，按「发布方实例 id + 主题」记 subject + 载荷指纹（D-11））。
func (b *Bridge) markPublished(subject string, payload []byte) {
	if b.hub == nil {
		return
	}
	b.hub.Policy.Mark(b.instanceID, subject, payload)
}

// 事件信封（对齐前端 mq.js emitRemote：payload 为 JSON 字符串）。
type envelope struct {
	Type    string `json:"type"`
	Payload string `json:"payload"`
	Source  string `json:"src"`
}

// Start 注册 instance（persist/server 经 instance-register 绑定数据根），并把本窗口注册为
// 总线分发出口上的一个 window sink（事件 → 前端）。数据/文件服务由 main 以同一总线先行启动
// （server 内嵌 persist + gateway、chonkpilot-filesys 服务），桥本身不再直连存储。
func (b *Bridge) Start() error {
	// PRODSIM-1：免登录令牌（remember-token）随本地认证域一并移除，不再加载。
	// instance 注册：无 req_id、无 reply（客户端自生成 uuid；相对主题 instance-register）。
	// `user` **必填**（61 §4.1 ⑤，🆕 2026-10-09）：`instance-bring-to-top` 据它做跨用户判定
	// （RDS 同 data_dir 顶层实例属其他用户 → 不置顶、`instance-forbidden`）；客户端自报本机 OS 用户名。
	// `parent_instance`（61 §4.1 ④，🆕 2026-10-16 多窗口）：非空 = 本窗口由该实例所开（逐层链，
	// 单聊 §12.4 B4 / 群聊 §14.4 N18–N20）→ server 实例视图据此支持跨窗口定向投递；顶层实例**不带该键**。
	reg := map[string]interface{}{
		msgkeys.FieldInstanceId:           b.instanceID,
		msgkeys.FieldWorkDir:              b.workDir,
		msgkeys.FieldDataDir:              b.dataDir,
		msgkeys.FieldClientType:           "gui",
		msgkeys.InstanceRegisterEventUser: currentUserName(),
	}
	if b.parentInstance != "" {
		reg[msgkeys.InstanceRegisterEventParentInstance] = b.parentInstance
	}
	// `session_id`（61 §4.1 ④，🆕 2026-10-16）：本窗口绑定的会话（对话/群聊窗口非空；主窗口不带）→
	// server 端 session → instance 反查（定向消息投到该会话所在窗口）。顶层/主窗口恒缺省、不受影响。
	if b.sessionID != "" {
		reg[msgkeys.InstanceRegisterEventSessionId] = b.sessionID
	}
	if !b.noInstance {
		b.publish(msgkeys.TopicInstanceRegister, reg)
	}
	// 转发出口 = 共享分发器（49 §2.22.7 S1）：同一总线**只订阅一次 ">"**（framework
	// runtime/dispatch），本窗口注册为一个 window sink；四条过滤（自发布 / data-* 应答 /
	// instance 归属 / 无归属放行）已整体搬到主仓 mqpolicy.WorkDirPolicy，逐字等价。
	if b.hub != nil {
		if err := b.hub.Dispatch.Start(); err != nil {
			return err
		}
		b.fwdMu.Lock()
		if !b.stopRequested { // D-32：stopForward 先于本 Start 被请求 → 不注册（不泄漏已关闭窗口）
			b.hub.Dispatch.RegisterSink(b.sink(), b.forwardEvent)
			// 默认订阅 = 本窗口绑定的项目；工作区树增删项目时再增量订阅。
			b.hub.Policy.Subscribe(b.instanceID, workspace.Scope{WorkDir: b.workDir})
			b.forwarding = true
		}
		b.fwdMu.Unlock()
	}
	return nil
}

// sink 返回本窗口在分发器里的 sink 描述（ID = 本窗口实例 id；workDir 供 S2 的
// 「只投同 workdir」使用，S1 阶段策略不读）。
func (b *Bridge) sink() dispatch.Sink {
	return dispatch.Sink{ID: b.instanceID, WorkDir: b.workDir, Kind: dispatch.SinkWindow}
}

// forwardEvent 是**本窗口 sink 的投递函数**：把分发器选中的事件转换为前端 type 并转发
// （2026-09-03 域化后按显式映射输出**稳定前端字符串**：session-receive → llm-receive、
// task-started → tasks.started 等，见 mqTypeMap；未映射主题原名直通——data-*/filesys.* 等
// 点分/连字符相对主题本就不裁剪）。
//
// 2026-10-29（49 §2.22.7 S1）：**过滤已前置到 mqpolicy.WorkDirPolicy**（自发布防环 /
// persist 应答 / instance 归属），本函数只做「已是本窗口该收的」之后的转换与投递；
// 转发后按旧 chonkpilot 协议事件面兼发兼容事件（compat.go），并通知测试 waiter。
func (b *Bridge) forwardEvent(subject string, payload []byte) {
	typ := b.eventType(subject)
	b.evalEmit(typ, string(payload), "mq")
	b.compatEmit(typ, payload)
	// 通知等待该事件的测试 waiter（非阻塞）
	b.notifyEventWaiters(typ, payload)
}

// WaitForEvent 阻塞等待指定 type 的事件到达（超时 = ctx deadline）。
// 返回事件 payload 的 map 解析结果。用于 --test-port /wait-event 端点。
func (b *Bridge) WaitForEvent(ctx context.Context, typ string) (map[string]any, error) {
	id := atomic.AddInt64(&b.eventWaiterSeq, 1)
	ch := make(chan map[string]any, 1)
	b.eventWaitersMu.Lock()
	if b.eventWaiters[typ] == nil {
		b.eventWaiters[typ] = map[int64]chan map[string]any{}
	}
	b.eventWaiters[typ][id] = ch
	b.eventWaitersMu.Unlock()
	select {
	case ev := <-ch:
		return ev, nil
	case <-ctx.Done():
		// 超时：**按 id 精确自摘**（不整桶删除，避免误清并发等待同类型的其它 waiter）。
		b.removeEventWaiter(typ, id)
		return nil, ctx.Err()
	}
}

// removeEventWaiter 按 id 精确移除一个 waiter；该类型桶空则一并清理桶本身。
func (b *Bridge) removeEventWaiter(typ string, id int64) {
	b.eventWaitersMu.Lock()
	if m := b.eventWaiters[typ]; m != nil {
		delete(m, id)
		if len(m) == 0 {
			delete(b.eventWaiters, typ)
		}
	}
	b.eventWaitersMu.Unlock()
}

// notifyEventWaiters 通知所有等待该事件类型的 waiter（非阻塞，chan 满则跳过；通知后清空该类型）。
func (b *Bridge) notifyEventWaiters(typ string, payload []byte) {
	var ev map[string]any
	_ = json.Unmarshal(payload, &ev)
	b.eventWaitersMu.Lock()
	waiters := b.eventWaiters[typ]
	delete(b.eventWaiters, typ)
	b.eventWaitersMu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- ev:
		default:
		}
	}
}

// mqTypeMap 相对主题 → 前端 type（保持域化前的 UI 事件字符串；键不含 chonk. 前缀；
// 未命中的相对主题原名直通）。键 = 契约主题（msgkeys）；值 = 稳定前端 type
// （`llm-receive` / `tasks.started` 等**非契约主题**，保留字面量并注释）。
var mqTypeMap = map[string]string{
	// session 域（值 = 稳定前端 type，非契约主题）
	msgkeys.TopicSessionReceive:   "llm-receive",
	msgkeys.TopicSessionComplete:  "llm-complete",
	msgkeys.TopicSessionUsage:     "llm-usage",
	msgkeys.TopicSessionRetry:     "llm-retry",
	msgkeys.TopicSessionAsk:       "ask-user",
	msgkeys.TopicSessionTurnStart: "turn-start",
	// task 域（值 = 稳定前端 type，非契约主题）
	msgkeys.TopicTaskStarted: "tasks.started",
	msgkeys.TopicTaskUpdated: "tasks.updated",
	msgkeys.TopicTaskDone:    "tasks.done",
	// server 域（server-status-changed 非契约主题，保留字面量）
	msgkeys.TopicServerStarting: msgkeys.TopicServerStarting,
	"server-status-changed":     "servers.status_changed",
	// tool 域（tool-changed / tools.list_changed 非契约主题，保留字面量）
	"tool-changed": "tools.list_changed",
	// prompt 域（事件）
	msgkeys.TopicPromptOptimised: msgkeys.TopicPromptOptimised,
	// instance 域（GUI 客户端实例消息，转发保持原字符串）
	msgkeys.TopicInstanceRegister:  msgkeys.TopicInstanceRegister,
	msgkeys.TopicInstanceHeartbeat: msgkeys.TopicInstanceHeartbeat,
	msgkeys.TopicInstanceExit:      msgkeys.TopicInstanceExit,
}

// eventType 从相对主题提取前端事件 type（显式映射优先；兜底**原名直通**：
// data-<domain>-<op>（含 refresh 广播）与 filesys.* 等相对主题本身就是稳定的前端
// type，不做"去前缀/取最后一段"裁剪）。
func (b *Bridge) eventType(subject string) string {
	if typ, ok := mqTypeMap[subject]; ok {
		return typ
	}
	return subject
}

func (b *Bridge) evalEmit(typ, payloadJSON, src string) {
	// S3（2026-11-27）：优先经前端 WS 通道；无客户端 → 回落 WebView Eval（行为与改造前一致）。
	if sink := b.eventSinkFn(); sink != nil && sink(typ, payloadJSON, src) {
		return
	}
	env, _ := json.Marshal(envelope{Type: typ, Payload: payloadJSON, Source: src})
	b.eval("window.mq.emitRemote(" + string(env) + ")")
}

// SetEventSink 注入前端事件出口（nil = 复位）。窗口建 WS 通道后调用；无客户端时 sink 返回 false，
// 事件仍走 Eval，故「注入 / 未注入」两个世界可并存（回滚只需不注入）。
func (b *Bridge) SetEventSink(fn func(typ, payloadJSON, src string) bool) {
	b.sinkMu.Lock()
	b.eventSink = fn
	b.sinkMu.Unlock()
}

func (b *Bridge) eventSinkFn() func(typ, payloadJSON, src string) bool {
	b.sinkMu.Lock()
	defer b.sinkMu.Unlock()
	return b.eventSink
}

// EmitFrontend 把事件广播给前端（main 等外部包调用；如窗口最大化状态同步）。
// 非 bus 派发的**跨层直调入口** → 加 panic 兜底：单次 panic 不得崩掉宿主进程。
func (b *Bridge) EmitFrontend(typ, payloadJSON string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("bridge EmitFrontend panic", "type", typ, "err", r)
		}
	}()
	b.evalEmit(typ, payloadJSON, "gui")
}

// PublishEvent 处理 POST /publish：前端 type → 对应处理面，返回结果信封
// （result/errors，61-消息一览 §9.1 Bridge=传输门面：上行 HTTP 响应承载处理结果）。
// 映射规则（2026-09-04 消息面收敛）：
//   - llm-start：拆两步（20-gui）——前端只发一个 llm-start 事件
//     （载荷含 session/turn/q/llm/think/effort/scenario_id，turn 前端自分配 uuid），
//     桥拆为 session-start{session,turn,llm} + session-send{type:text-user, content}（相对主题）
//   - gui.* 本地面（61-消息一览 §1）：桥本地处理（guiDo，guimsg.go）
//   - data-<domain>-<action> 消息面（20-gui / 61-消息一览 §3）：经总线 persist
//     数据服务应答（dataViaPersist 注入 instance_id + req_id）
//   - 点分相对主题（filesys.* 等）：直通总线服务（chonkpilot-filesys/gateway 写回
//     Result/Errors；filesys.watch/unwatch 单向无返回）
//   - 单字方法面 type（llm-send/llm-cancel/ask-user-reply/task-stop/tool-retry/
//     prompt-optimise…）→ frontMethodSubjects 相对域主题（注入 instance_id，
//     server 方法处理写回 Result/Errors）
//   - 本地事件（window-* 等）由调用方先行过滤，不进入本方法。
func (b *Bridge) PublishEvent(typ, payloadJSON string) (result any, errs []error) {
	// MQ 主题控制面（阶段 3a）：topic-register / topic-unregister / topic-seal。
	// 必须在 llm-start / gui.* / data-* 之前处理（这些 type 不属于业务方法面）。
	switch typ {
	case topics.TopicRegister, topics.TopicUnregister, topics.TopicSeal:
		return b.topicControl(typ, payloadJSON)
	}
	if typ == msgkeys.TopicLlmStart {
		b.splitLLMStart(payloadJSON)
		return nil, nil
	}
	// gui.* 本地面（61-消息一览 §1）：桥本地实现（guiDo 内部复用 callX；gui.window.status
	// 由 main/testServer 特判，不进入本方法）。
	if strings.HasPrefix(typ, "gui.") {
		return b.guiDo(strings.TrimPrefix(typ, "gui."), []byte(payloadJSON))
	}
	// data-<domain>-<action> 消息面（20-gui / 61-消息一览 §3）：**config 类（prj-config /
	// prompt / prj-security / user-config）走 data 门面**（阶段 4 第二批，41 G-34：同进程
	// 直调，不再"再发一条 MQ 给 persist"）；其余域与未注入门面时经总线 persist 应答
	// （dataCall 内部分派；前端消息面一字不变）。
	if strings.HasPrefix(typ, "data-") {
		return b.dataCall(typ, []byte(payloadJSON))
	}
	// plugin-* 插件管理面（61-消息一览 §7.2）：**直通总线**（订阅方 = pluginmgr）。
	// 前端的 plugin-list / plugin-set-enabled / plugin-config-get|set / plugin-command
	// 都是单字 type（无点号），若不在此显式放行会落到下方 frontMethodSubjects 白名单 →
	// 「未知名 = 静默丢弃」→ 插件维护视图恒为空（2026-10-23 修复）。
	if strings.HasPrefix(typ, "plugin-") {
		return b.publishV(typ, b.injectAuth(b.injectInstance(payloadJSON)))
	}
	// 点分相对主题（filesys.* 等）→ 直通总线服务（处理方写回 Value.Result/Errors）。
	if strings.Contains(typ, ".") {
		return b.publishV(typ, b.injectAuth(b.injectInstance(payloadJSON)))
	}
	// 单字方法面 type → 域主题（显式映射；未知名 = 无订阅方，静默丢弃近似旧行为）。
	subject, ok := frontMethodSubjects[typ]
	if !ok {
		return nil, nil
	}
	result, errs = b.publishV(subject, b.injectAuth(b.injectInstance(payloadJSON)))
	// T-31：客户端能力面三主题（tools-list/prompts-list/resources-list）返回**全量**
	// 条目（含所有 instance），桥侧按当前实例作用域过滤后再返回前端。
	b.filterCapabilityScope(typ, result)
	return result, errs
}

// topicControl 处理 MQ 主题控制面（阶段 3a）：
//
//	topic-register   {topic, scope, schema?, instance_id?} → 注册；成功发 topic-registered
//	topic-unregister {topic, instance_id?}                 → 反注册；成功发 topic-unregistered
//	topic-seal       {}                                    → 封存并校验订阅；发 topic-validation
//
// owner = "frontend" + (":" + instance_id)；instance_id 仅作注册来源，不写入 Spec。
func (b *Bridge) topicControl(typ, payloadJSON string) (any, []error) {
	reg := b.topicRegistry()
	if reg == nil {
		return nil, []error{fmt.Errorf("bridge: 主题注册表未装配（topic control 不可用）")}
	}
	var in struct {
		Topic      string         `json:"topic"`
		Scope      string         `json:"scope"`
		Schema     map[string]any `json:"schema"`
		InstanceID string         `json:"instance_id"`
	}
	if strings.TrimSpace(payloadJSON) != "" {
		if err := json.Unmarshal([]byte(payloadJSON), &in); err != nil {
			return nil, []error{fmt.Errorf("bridge: %s 载荷解析失败: %w", typ, err)}
		}
	}
	owner := "frontend"
	if in.InstanceID != "" {
		owner += ":" + in.InstanceID
	}
	switch typ {
	case topics.TopicRegister:
		spec := topics.Spec{Topic: in.Topic, Scope: topics.Scope(in.Scope), Schema: in.Schema}
		if err := reg.Register(spec, owner); err != nil {
			b.emitTopicEvent(topics.TopicRegisterError, map[string]any{"topic": in.Topic, "error": err.Error()})
			return nil, []error{err}
		}
		b.emitTopicEvent(topics.TopicRegistered, map[string]any{"topic": spec.Topic, "scope": string(spec.Scope)})
		return nil, nil
	case topics.TopicUnregister:
		if err := reg.Unregister(in.Topic, owner); err != nil {
			return nil, []error{err}
		}
		b.emitTopicEvent(topics.TopicUnregistered, map[string]any{"topic": in.Topic})
		return nil, nil
	case topics.TopicSeal:
		errs := reg.Seal()
		msgs := make([]string, 0, len(errs))
		for _, err := range errs {
			msgs = append(msgs, err.Error())
		}
		payload := map[string]any{"ok": len(errs) == 0, "errors": msgs}
		b.emitTopicEvent(topics.TopicValidation, payload)
		return payload, errs
	}
	return nil, []error{fmt.Errorf("bridge: 未知主题控制 type: %s", typ)}
}

// topicRegistry 从总线取主题注册表（可选能力，不加 Bridge 必填字段）。
func (b *Bridge) topicRegistry() *topics.Registry {
	if b.bus == nil {
		return nil
	}
	if r, ok := b.bus.(interface{ TopicRegistry() *topics.Registry }); ok {
		return r.TopicRegistry()
	}
	return nil
}

// emitTopicEvent 把控制面结果下发前端（payload JSON 字符串）。
func (b *Bridge) emitTopicEvent(typ string, payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		slog.Error("bridge topic event marshal failed", "type", typ, "err", err)
		return
	}
	b.EmitFrontend(typ, string(raw))
}

// frontMethodSubjects 前端单字方法 type → 相对域主题（61-消息一览 §4.5；chonk. 前缀由总线补）。
// 2026-09-04 C1：servers-list/reload 客户端面已移除（前端零调用），白名单不保留。
// 2026-09-11 T-31：新增客户端能力面主题 tools-list/prompts-list/resources-list
// → gateway 方法面 mcp-tools-list/mcp-prompts-list/mcp-resources-list（前端经桥直取
// 运行时能力面；桥自动注入 instance_id，gateway 应答写回 v.Result 后原样返回前端）。
//
// 注：认证域 `login-register` / `login-in` / `login-out` 已删除（PRODSIM-1 产物简化：
// 本地 auth 全删，认证将来统一由 registry 承担）→ 本表不含、桥无 login 专用分支。
var frontMethodSubjects = map[string]string{
	msgkeys.TopicLlmSend:   "session-send",
	msgkeys.TopicLlmCancel: "session-cancel",
	// 恢复（resume ≠ continue，2026-12-01）：状态查询 + 恢复受理 → llm-server 同名处理器。
	msgkeys.TopicLlmResumeStatus: "session-resume-status",
	msgkeys.TopicLlmResume:       "session-resume",
	// INBOX（2026-10-18，中途插话 / 等下一轮）：客户端方法面 → llm-server 同名处理器。
	// 2026-11-04：补 revert（取消插话）——server 侧 onInboxRevert（subscribe.go）已注册、
	// 前端 MessageList 已调用，但桥白名单漏登 → 上行被静默丢弃、功能端到端不通。
	msgkeys.TopicLlmInboxAdd:     "inbox-add",
	msgkeys.TopicLlmInboxList:    "inbox-list",
	msgkeys.TopicLlmInboxDiscard: "inbox-discard",
	msgkeys.TopicLlmInboxPromote: "inbox-promote",
	msgkeys.TopicLlmInboxRevert:  "inbox-revert",
	msgkeys.TopicAskUserReply:    "session-ask-reply",
	// 「聊一聊」后点「完成」：解除提问 + 更新 tool-result，不通知 LLM（AskUser S4，2026-11-06）。
	msgkeys.TopicAskResolve: msgkeys.TopicAskResolve,
	// Ask 中心订阅（后端唯一分发，2026-11-05）：前端 Ask 中心窗口挂载/卸载时登记/退订。
	msgkeys.TopicAskCenterSubscribe:   msgkeys.TopicAskCenterSubscribe,
	msgkeys.TopicAskCenterUnsubscribe: msgkeys.TopicAskCenterUnsubscribe,
	msgkeys.TopicTaskStop:             msgkeys.TopicTaskStop,
	msgkeys.TopicTaskBackground:       msgkeys.TopicTaskBackground,
	msgkeys.TopicToolRetry:            msgkeys.TopicToolRetry,
	msgkeys.TopicPromptOptimise:       msgkeys.TopicPromptOptimise,
	// 实例消息（61 §4.1，阶段 2a）：instance-claim = 前端启动认领（请求-响应，桥按
	// publishV 把 server 写回的 v.Result 作为 /publish 响应回发起者 → 多客户端不串号）；
	// instance-heartbeat = **发布方改为前端 SPA**（客户端续期 30s；-tags split 门控语义不变：
	// 单体形态前端不发布、不判超时，见 61 §4.1 ②订正）。
	msgkeys.TopicInstanceClaim:     msgkeys.TopicInstanceClaim,
	msgkeys.TopicInstanceHeartbeat: msgkeys.TopicInstanceHeartbeat,
	// 客户端能力面 type（tools-list / prompts-list / resources-list；schema `clientTopic`，
	// 由 genmsg 生成 msgkeys.MsgClientTopics* 常量引用，见 50 §8.8）。
	msgkeys.MsgClientTopicsToolsList:     msgkeys.TopicMcpToolsList,
	msgkeys.MsgClientTopicsPromptsList:   msgkeys.TopicMcpPromptsList,
	msgkeys.MsgClientTopicsResourcesList: msgkeys.TopicMcpResourcesList,
	// 2026-09-18：超时裁决条「取消」不再直发 gateway 方法面——`mcp-tasks-cancel`（及
	// `mcp-tasks-status|result|list`、`mcp-tools-background`）方法面已移除；「停止」统一走
	// **task-stop**（见上表；服务端按 tool_call_id / task_id 归一后经层 → sink → gateway
	// 真打断）。本白名单不再保留已删主题（否则只会在总线上无订阅方、静默丢弃）。
	// 场景向导方法面（2026-10-04）：探测 / 合成 / 生成 / 稍后（server 侧处理，写回 v.Result）。
	msgkeys.TopicAgentWizardProbe:    msgkeys.TopicAgentWizardProbe,
	msgkeys.TopicAgentWizardCompose:  msgkeys.TopicAgentWizardCompose,
	msgkeys.TopicAgentWizardGenerate: msgkeys.TopicAgentWizardGenerate,
	msgkeys.TopicAgentWizardSkip:     msgkeys.TopicAgentWizardSkip,
	// 单聊（2026-10-16，61 §4.2/§4.5）：子聊天清单 / 结束子聊天 —— 前端 type 与相对主题
	// **同名**（无映射；桥注入 instance_id，server 侧 handler 属 B-2）。**注意**：二者是
	// 无点分的单段主题 → **必须**在此白名单，否则 `PublishEvent` 静默丢弃（61 §1.1 的
	// 「点分直通」分支只覆盖含 `.` 的主题）。
	msgkeys.TopicSubchatList:   msgkeys.TopicSubchatList,
	msgkeys.TopicSubchatFinish: msgkeys.TopicSubchatFinish,
	// 群聊「继续」续期（SUBCHAT-3 阶段 F，61 §4.2/§4.5）：同为无点分单段主题 → 必须列此白名单。
	msgkeys.TopicSubchatContinue: msgkeys.TopicSubchatContinue,
	// 在跑轮次的会话清单（2026-11-03，61 §4.2）：只读内存快照；同为无点分单段主题 → 必须列此白名单。
	msgkeys.TopicSessionRunningList: msgkeys.TopicSessionRunningList,
	// 工作区动作（会话置顶/归档、项目置顶/重命名/排序/显示归档，17 §2/§5）：`workspace-action`
	// 同样是无点分单段主题 → 与 subchat 同理**必须**列此白名单。漏登记时桥静默丢弃 →
	// 菜单点了无反应（2026-11-29 回归：会话置顶/归档/项目拖拽排序全部失效）。
	msgkeys.TopicWorkspaceAction: msgkeys.TopicWorkspaceAction,
}

// capabilityListKeys 客户端能力面 topic → 结果数组键（T-31 桥侧作用域过滤用）。
var capabilityListKeys = map[string]string{
	msgkeys.MsgClientTopicsToolsList:     msgkeys.FieldTools,
	msgkeys.MsgClientTopicsPromptsList:   msgkeys.FieldPrompts,
	msgkeys.MsgClientTopicsResourcesList: msgkeys.FieldResources,
}

// filterCapabilityScope 对客户端能力面（tools-list/prompts-list/resources-list）的返回结果
// 做**当前实例作用域**过滤：gateway 原样返回**全量**条目（含所有 instance），前端无
// instance_id 通道，故由桥侧按 b.instanceID 过滤——仅保留 scope == ""（全局，含缺 scope）
// 或 scope == 当前实例 id 的条目。仅当 result 为 map 且含对应数组时筛数组内容，
// 不新增/不删除 result 的键，避免形态变化。
func (b *Bridge) filterCapabilityScope(typ string, result any) {
	key, ok := capabilityListKeys[typ]
	if !ok {
		return
	}
	m, ok := result.(map[string]any)
	if !ok {
		return
	}
	arr, ok := m[key].([]any)
	if !ok {
		return
	}
	filtered := make([]any, 0, len(arr))
	for _, it := range arr {
		entry, ok := it.(map[string]any)
		if !ok {
			filtered = append(filtered, it) // 非对象条目原样保留（视为全局）
			continue
		}
		scope, _ := entry["scope"].(string)
		if scope == "" || scope == b.instanceID {
			filtered = append(filtered, it)
		}
	}
	m[key] = filtered
}

// splitLLMStart 把前端 llm-start 事件拆为 server 协议两步（21-llm-server，相对主题）：
//
//	session-start  {req_id, instance_id, session, turn, llm, think, effort, scenario_id, continue}
//	session-send   {instance_id, session, turn, type: "text-user", content}
//
// continue=true 为同轮次继续：复用既有 turn，桥不再自动分配 turn（turn 空时由 server
// 按 session 取最近一轮）。
func (b *Bridge) splitLLMStart(payloadJSON string) {
	var p struct {
		Session    string `json:"session"`
		SessionID  string `json:"session_id"`
		Turn       string `json:"turn"`
		TurnID     string `json:"turn_id"`
		LLM        string `json:"llm"`
		Think      string `json:"think"`
		Effort     string `json:"effort"`
		ScenarioID string `json:"scenario_id"`
		Continue   bool   `json:"continue"`
		Q          string `json:"q"`
		Content    string `json:"content"`
	}
	_ = json.Unmarshal([]byte(payloadJSON), &p)
	session := p.Session
	if session == "" {
		session = p.SessionID
	}
	turn := p.Turn
	if turn == "" {
		turn = p.TurnID
	}
	if session == "" {
		slog.Warn("bridge llm-start: session required", "payload", payloadJSON)
		return
	}
	// turn 缺省自动分配（旧脚本/外部注入不带 turn；server 协议 turn 必填）。
	// 同轮次继续（continue）例外：不分配新 turn，交 server 按 session 解析最近一轮复用。
	if turn == "" && !p.Continue {
		turn = "t-" + strings.ReplaceAll(idgen.NewUUID(), "-", "")[:12]
	}
	content := p.Q
	if content == "" {
		content = p.Content
	}
	// 主题 session-start / session-send 为 server 域相对主题（**非 61 topic**，保留字面量）；
	// 载荷键走 msgkeys（req_id 为内部路由键，非契约字段，保留字面量）。
	b.publish("session-start", map[string]interface{}{
		"req_id":                idgen.NewUUID(),
		msgkeys.FieldInstanceId: b.instanceID,
		msgkeys.FieldSession:    session,
		msgkeys.FieldTurn:       turn,
		msgkeys.FieldLlm:        p.LLM,
		msgkeys.FieldThink:      p.Think,
		msgkeys.FieldEffort:     p.Effort,
		msgkeys.FieldScenarioId: p.ScenarioID,
		msgkeys.FieldContinue:   p.Continue,
	})
	b.publish("session-send", map[string]interface{}{
		msgkeys.FieldInstanceId: b.instanceID,
		msgkeys.FieldSession:    session,
		msgkeys.FieldTurn:       turn,
		msgkeys.FieldType:       "text-user",
		msgkeys.FieldContent:    content,
	})
}

// injectInstance 给 server 方法面载荷补 instance_id（payload 为 JSON 对象时）。
// 兜底：前端 mq.emit 已统一注入 instance_id（纯前端事件 + 路由到后端；注入入口见
// frontend/src/utils/mq.js withInstanceId），此处为幂等兜底（已存在则不覆盖），
// 兼容未走前端注入的直接发布（如测试脚本、外部 IMPORT）。
func (b *Bridge) injectInstance(payloadJSON string) string {
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(payloadJSON), &m); err != nil {
		return payloadJSON
	}
	if _, ok := m[msgkeys.FieldInstanceId]; !ok {
		m[msgkeys.FieldInstanceId] = b.instanceID
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return payloadJSON
	}
	return string(raw)
}

// publish 发布一条事件并等派发结果。
//
// §10.3 边缘白名单（2026-11-06 判据）：调用方 = HTTP/前端边缘入口（PublishEvent / splitLLMStart）
// 与窗口关闭线程（CloseInstance 走 publishWithTimeout），**不在总线派发线程 / 会话消息循环内**；
// 桥是传输门面，上行请求需要同步结果信封，破坏性异步化会改变响应形状 → 保留。
func (b *Bridge) publish(subject string, payload interface{}) {
	var raw []byte
	switch v := payload.(type) {
	case string:
		raw = []byte(v)
	default:
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			slog.Error("bridge publish marshal failed", "subject", subject, "err", err)
			return
		}
	}
	// 发布前标记（D-11：与 publishV 统一）——否则回环消息（本桥订阅 ">"）会在 Emit 内即时
	// 派发时未命中标记而被转发回前端。指纹口径见 isSelfPublished。
	b.markPublished(subject, raw)
	if err := b.bus.Publish(subject, raw); err != nil {
		slog.Error("bridge publish failed", "subject", subject, "err", err)
	}
}

// publishV 发送并等待同主题 req_id 回执（总线 promise 退场，2026-11-19）：请求注入
// req_id 后 Publish；订阅方（handler 写 v.Result 的服务端经总线自动信封回执 / persist
// replyID 信封）按 req_id 应答回同主题，本方法长驻订阅收结果。
// 事件类主题（无应答）→ 超时返回 result=nil、errs=nil（与旧 publish 行为一致）。
// §10.3 边缘白名单：调用方 = `PublishEvent`（HTTP 上行 / 前端 eval 边缘），需同步结果信封。
func (b *Bridge) publishV(subject string, payload interface{}) (result any, errs []error) {
	var raw []byte
	switch v := payload.(type) {
	case string:
		raw = []byte(v)
	default:
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			return nil, []error{err}
		}
	}
	// req_id 注入：载荷非 JSON 对象时无法注入（fire-and-forget 原样发布）。
	var req map[string]any
	if json.Unmarshal(raw, &req) == nil && req != nil {
		req["req_id"] = idgen.NewUUID()
		if raw2, err := json.Marshal(req); err == nil {
			b.markPublished(subject, raw2)
			res, err := b.busCall().CallWithTimeout(context.Background(), publishReplyTimeout, subject, req)
			if err != nil {
				if te, ok := err.(*buscall.TimeoutError); ok {
					_ = te // 事件类主题无应答：与旧 promise「无写回=空」语义等价
					return nil, nil
				}
				return nil, []error{err}
			}
			return res, nil
		}
	}
	b.markPublished(subject, raw)
	if err := b.bus.Publish(subject, raw); err != nil {
		return nil, []error{err}
	}
	return nil, nil
}

// publishReplyTimeout 是 publishV 等应答的上限（对齐 dataReqTimeout=3s：前端消息面
// 同进程应答微秒级；分离形态留裕量）。
const publishReplyTimeout = 3 * time.Second

// busCall 返回本桥的共享 buscall 客户端（懒构造，Start 后可复用；Close 时回收）。
func (b *Bridge) busCall() *buscall.Client {
	b.callerOnce.Do(func() {
		if b.bus != nil {
			b.caller = buscall.New(b.bus)
		}
	})
	if b.caller == nil { // 无总线（纯本地桥）：空客户端（Call 恒 ErrNoBus）
		return buscall.New(nil)
	}
	return b.caller
}

// exitPublishTimeout 是退出/关闭路径发布的**等待上限**：退出路径不能因等待应答而长时间阻塞
// 窗口线程（flash 薄壳下总线 = UDS 远程 Client，Emit 阻塞至应答或 CallTimeout=60s）。
const exitPublishTimeout = 1 * time.Second

// publishWithTimeout 发布并**至多等待 d**（fire-and-forget 语义；用于退出/关闭路径）：
// 对进程内总线为同步派发（即时完成）；对 UDS 远程总线，Emit 会**先写出帧**再等应答，超时
// 仅放弃等待应答（不重试）。避免窗口线程被拖到 CallTimeout（60s）而卡住退出。
// §10.3 边缘白名单：调用方 = `CloseInstance`（窗口关闭线程），有 1s 上限；非派发线程。
func (b *Bridge) publishWithTimeout(subject string, payload interface{}, d time.Duration) {
	var raw []byte
	switch v := payload.(type) {
	case string:
		raw = []byte(v)
	default:
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			slog.Error("bridge publish marshal failed", "subject", subject, "err", err)
			return
		}
	}
	b.markPublished(subject, raw)
	// 退出路径：fire-and-forget 发布即可（req_id 回执语义下无应答方=超时，发布本身已
	// 同步派发完成；不再等待任何应答，窗口线程不被拖住）。
	if err := b.bus.Publish(subject, raw); err != nil {
		slog.Warn("bridge publish (exit path) failed", "subject", subject, "err", err)
	}
}

// stopForward 注销本窗口的转发 sink（D-23，幂等）：窗口关闭后该桥不再收到任何事件，
// 避免僵尸桥对高频事件（llm-receive 逐 token）仍执行 JSON 解析与前端 eval。
// 共享分发器的 ">" 订阅不受影响（其它窗口仍在用），仅移除本窗口这一个 sink；
// 未 Start（forwarding == false）时为空操作。
func (b *Bridge) stopForward() {
	b.fwdMu.Lock()
	defer b.fwdMu.Unlock()
	b.stopRequested = true // D-32：置位，令晚到的 Start 不再注册 sink
	if b.forwarding && b.hub != nil {
		b.hub.Dispatch.UnregisterSink(b.instanceID)
		b.hub.Policy.UnsubscribeAll(b.instanceID)
		b.forwarding = false
	}
}

// CloseInstance 注销本实例（发 instance-exit；persist 移除实例绑定 + server 取消名下
// running turn / 释放锁；61-消息一览 §4.1），**不关闭总线**。
//
// 多窗口（24 §4.1）下每窗口一个桥、共享同一条**进程级**总线：任一路径关闭总线都会打断
// 其它窗口，故窗口关闭只注销本实例；总线由宿主进程收尾时统一 Close。
func (b *Bridge) CloseInstance() {
	// D-23：先注销本窗口的转发 sink 再注销实例（窗口关闭后不再有事件派发进本桥）。
	b.stopForward()
	// noInstance（日志窗口）：从未注册 → 不注销。
	if b.noInstance {
		return
	}
	// 远程薄壳（flash）：非主窗口共享实例 → 关闭时不注销（见 SetInstanceExitSuppressed）。
	if b.suppressExit {
		return
	}
	// 退出路径：带短超时发布（fire-and-forget 语义）——避免窗口线程在 UDS 往返上阻塞至
	// CallTimeout（60s）；正常路径（进程内总线）仍即时送达。
	b.publishWithTimeout(msgkeys.TopicInstanceExit, map[string]interface{}{msgkeys.FieldInstanceId: b.instanceID}, exitPublishTimeout)
}

// Close 注销实例并关闭总线（**进程收尾**用；单窗口历史语义不变）。合并单进程仍发
// instance-exit，保证 server 停机前清理。
func (b *Bridge) Close() {
	b.CloseInstance()
	if b.bus != nil {
		_ = b.bus.Close()
	}
}

// currentUserName 返回本机 OS 用户名（instance-register 的必填 `user`，61 §4.1 ⑤）；
// 收敛到 osuser.CurrentUser 单一来源（R7-D-9）。
func currentUserName() string { return osuser.CurrentUser() }
