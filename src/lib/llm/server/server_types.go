package server

import (
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chonkpilot/chonkpilot-assembly"
	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/chonkpilot/chonkpilot-data/persist"
	"github.com/chonkpilot/chonkpilot-llm/plugindata"
	mcpms "github.com/chonkpilot/chonkpilot-mcp-server/server"
	tasklayer "github.com/chonkpilot/chonkpilot-task"
	mcpgateway "github.com/lsong98sh/chonkpilot-agent/gateway"
	"github.com/lsong98sh/chonkpilot-agent/policies"
	"github.com/lsong98sh/chonkpilot-agent/router"
	"github.com/lsong98sh/chonkpilot-agent/session/runner"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	pluginbridge "github.com/lsong98sh/chonkpilot-plugin-framework/bridge"
	hook "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/hook"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options 是会话服务构造参数。
type Options struct {
	LLMBase  string // OpenAI 兼容 base URL
	LLMModel string // 默认模型名

	// FlowInsertMode 是工具等待期的插话策略：
	// safe_point（默认）/ detach / interrupt / cancel。工具是否真正可中断由
	// 执行池 CancelTool 能力决定，不在声明层伪装。
	FlowInsertMode string

	// UsrPath usr 层 chonkpilot.db 路径（user_config 用户配置；空 = data.UserPath()）。
	// 会话/任务树等持久化经总线 persist 数据服务（本包内嵌，同样使用该路径）。
	UsrPath string

	// Data 外部注入的 persist 数据服务（appwire「内核插件化」：persist 归 Kernel persist
	// 节点所有）。非 nil = 本服务**借用不持有**：Start/Stop 由注入方编排（agent 不再
	// 自建/自停 persist）；nil = 兼容旧装配，本包自建并保留全部生命周期（server 独立形态）。
	Data *persist.Service

	// 内嵌 MCP server + gateway（21-llm-server：server lib 依赖并内嵌
	// mcp-server + mcp-gateway）。默认启用；宿主自建 gateway 时置 DisableMCP。
	DisableMCP     bool                     // true = 跳过内嵌（宿主自建 gateway）
	MCPServerRoot  string                   // 系统级 capability 根（默认 exe 目录/capability）；同时作为数据层 app 根（AppDir：知识库 app 级 + 场景 `../scenarios`，25 §6）
	GatewayServers []mcpgateway.ServerEntry // 额外下游（外部 proxied 等，与内嵌 inprocess 并存）
	// PRODSIM-1：已移除管理 REST 入口（`--manage-addr`）——gateway 健康检查/资产查询
	// 统一走插件桥（`plugin/v1/gateway.check` + `mcp_find`/`mcp_load`），不再单开 TCP 口。

	// AsyncMode 工具异步模式（"" = 默认 "auto"；CLI 显式传 sync 强制同步）。
	// 透传给内嵌 gateway 的 Params.AsyncMode。
	AsyncMode string

	// Plugins 内嵌插件 Hook（可选；2026-10-27 起主仓无内嵌插件，
	// `appwire.DefaultPlugins` 返回 nil，本字段仅保留装配机制供测试 fake hook 使用）。
	// server.Start 在 gateway/路由/实例视图就绪后按序 Start 插件
	// （全部成功才广播 server-starting；插件失败 = 启动失败）。
	Plugins []hook.Hook

	// LogWriter 额外日志 sink（可选；**nil = 仅 stdout，即改前行为**）。
	// 2026-09-20 增补：本包既有诊断输出一律 stdout，而 GUI 单体为 `-H windowsgui`（stdout
	// 不可见）→ 宿主（GUI）注入同一个滚动文件 sink（`<dataDir>/logs/gui.log`）后，本包与
	// 插件日志**同时落文件**（见 log.go）。库侧只收 io.Writer，不依赖宿主包。
	LogWriter io.Writer

	// WorkDir / DataDir 已移除：`instance-claim` 的 work_dir / data_dir 一律以
	// instance-register 登记为准（PRODSIM-1：单进程多项目下启动参数不是项目目录）。

	// Form 是本宿主的**运行形态**（61 §4.6）—— 由入口/宿主注入；空 = desktop。
	// PRODSIM-1：单产物只有 desktop；本地认证域（AuthDBPath / UserDataRoot / AllowRegister /
	// ProjectRoots）已整体删除（认证将来统一到 registry）。
	Form string

	// Approval 是宿主级远程审批策略（可选；nil = 仅本地规则）。
	// 与本地 `approval.rules` 链式组合（任一 deny / error → 拒绝），用于接入外部审批服务；
	// gateway server 级 `pre_hook_subject` 仍由 gateway 自行执行（不在此重复调用）。
	Approval policies.ApprovalPolicy
	// ApprovalStore 是审批缓存后端（可选；nil = 进程内实现，重启即失效）。
	ApprovalStore ApprovalStore
	// Cost 是计费策略（可选；nil = 不统计 —— 除非项目配置 `cost.prices`）。
	// 内核只透传 provider/model/usage，价格与币种只存在于宿主。
	Cost policies.CostPolicy
	// CostStore 是计费记录后端（可选；nil = 进程内实现，有界保留）。
	CostStore CostStore

	// InstanceManager 是**共用实例视图**（可选；nil = 本包自建 `instance.New(bus)`）。
	// P5 步骤 1（SANDBOX-WRITE-1 C15）：入口装配器把**同一份**视图注入 workspace（工作区管理器），
	// 使 `instance-register/exit` 的投影全进程只有一份（不再各自登记）。
	InstanceManager *instance.Manager
}

// Server 是 LLM 会话服务（调度器）实例。
type Server struct {
	bus  mq.Bus
	opts Options
	// rt 是**统一 LLM 出网入口**（LR-11）：一次来回（`step`）= `rt.Call`，多 provider / 多协议
	// （openai / responses / anthropic / 内置兜底 echo）与连接池全部归 router；本服务的
	// provider 注册集经 `reconcileLLMProviders` 与 usr `llms` 对账（见 routercall.go）。
	rt *router.Router
	gc *gwClient
	// routing 是模型路由策略（nil = defaultRoutingPolicy：现有 auto 同档算法）。
	// 只做候选计算；router 仍只负责"按候选失败切换"。
	routing RoutingPolicy
	// retry 是轮次级可重试判定策略（nil = defaultRetryPolicy：现有 LLMError.Retryable）。
	// 报文级重试仍在 router；本策略只决定"本轮是否可按可重试错误收口"。
	retry RetryPolicy

	// 内嵌数据服务（persist data 面，61-消息一览 §3）：会话/tasktree/快照/配置落库应答方。
	data *persist.Service
	// dataExternal = persist 由外部注入（appwire Kernel persist 节点所有）：本服务借用不持有，
	// Start/Stop 都不动它（注入方编排）；false = 本包自建，行为与旧装配完全一致。
	dataExternal bool
	// cfg 是 **data 门面**（阶段 4 第二批，41 G-34；阶段 4 internal 下沉后实现 = 内嵌 persist）：
	// 覆盖 config 域（配置 kv 面 + 用户配置）+ mcp 域（四级文件化 MCP 配置）等各域面。
	// 绑定 = inline（同进程直调，实现 = 内嵌 persist —— 与 data-<domain>-* MQ handler 同一份
	// 实现）。本包的配置读取一律经它，
	// 不再"发一条 MQ 请求给自己"（dataRequest）；**MQ 面继续存在**（前端/GUI 桥仍走总线）。
	// 类型用完整 facade.API（而非仅 ConfigAPI）：本包既读 config 域，也读 MCP 四级配置域。
	cfg facade.API
	// pluginData 是插件数据能力实现（SESSION-QUERY-1）：会话 browse/read/search 的跨用户只读
	// 查询经它完成（插件不得直接开库，C8）。nil = 会话查询能力不可用（method_not_found）。
	pluginData *plugindata.Store
	// sessionRunMu / sessionRunSlots：项目级并发上限（SESSION-RUN-1）。每个 instance 一个带容量
	// 的信号量 channel（容量 = `plugins.session.run.max-concurrent`，缺省 3；<=0 = 不限）；
	// acquire 阻塞排队，收尾释放。session.run 建/续跑的轮次共用该额度。
	sessionRunMu    sync.Mutex
	sessionRunSlots map[string]chan struct{}
	// formFillMu / formFillSlots：表单智能填写（AIFORM-1）每实例并发上限。
	// 与 session 的“阻塞排队”不同，form.fill 是交互式请求：满额直接返回 busy，避免用户等待。
	formFillMu    sync.Mutex
	formFillSlots map[string]chan struct{}
	// chatWindowOpener 是打开对话窗口的宿主注入口（SESSION-OPEN-1）：nil = 无 GUI 能力
	// （headless / 测试）→ session.open 返回 unsupported。由 gui/host 装配
	// `env.OpenChatWindow`（与托盘 / gui.window.open-chat 同一实现）。
	chatWindowOpener func(workDir, sessionID, dialogID string) (string, bool)
	// 内嵌 MCP 栈（2026-09-07 收敛）：官方 go-sdk server（capability 契约 RegisterContracts）
	// 由入口装配器 `assembly` 构建并作为**能力源**（prompts/skills/resources 资产面）暴露给本层，
	// 但**不再**作为 gateway 的 self 节点传入（GATEWAY-2 L5：gateway 只接 Transport + Servers）；
	// 用户/项目级 capability 根由 server 经 servers/register 以普通 stdio 下游
	// （chonkpilot-core-mcp-server --stdio --root <dir>）驱动 gateway 接入/注销。
	mcpServer *mcp.Server     // 官方 go-sdk server（capability 能力源；nil = DisableMCP）
	mcpCfg    *mcpms.Config   // 内嵌 mcp-server 执行配置（instance-register 后注入 usr/prj 配置）
	stack     *assembly.Stack // 入口装配器产物（RB-5 L5：能力源 + 执行配置 + gateway 的持有者）
	gw        gwRuntime       // 内嵌 gateway（RB-5 L1：窄接口，不持具体类型；nil = DisableMCP）
	// toolHot 是 usr `tool_hot` 的**不可变快照**（暴露名 → 是否常驻下发）；nil = 未配置，
	// 逐工具回落 tools/list 的 `_meta.hot`。只影响 LLM 缺省下发面（toolsForLLM），
	// 不改注册、不改渐进式检索（mcp_find 仍覆盖全部已注册工具）。
	toolHot atomic.Pointer[map[string]bool]
	mu      sync.Mutex
	// stopped = Stop 已开始关停：拒绝新建轮次 / inbox 兜底消费，保证 turnWG 收口后不再有
	// 后台写库（与 s.mu 同锁）。
	stopped  bool
	filterMu sync.RWMutex
	filters  *pluginbridge.FilterChain
	im       *instance.Manager   // 共通实例视图（register/heartbeat/exit，对齐 61-消息一览 §4.1）
	agents   map[string]AgentDef // 内置 agent 定义注册表（**app 级场景** `<exeDir>/scenarios/*/` 内的
	// agent；键 = agent 名；值 = 定义（content = 该 agent 的提示词，AG-1 子轮次回落来源）。
	// 25 §5 / T2：agent 只"注入"不"注册" —— 本表**不再**对应 gateway 资产注册
	// （`prompts/register asset_kind=agent` 已撤）；25 §8.1 #8 / T6：来源 = app 级场景（非代码 embed）。
	// 运行态 map 一律以 **instKey(instance, id)** 为键（2026-09-19 缺口 5：按 instance 分桶，
	// 同进程多 instance 互不可见/互不取消；instance 为空 → 原键，旧语义等价，见 instancescope.go）：
	turns runner.Registry[*turnCtx] // Key(instance, turn) → 会话状态机（TURNRUN-1 批次 5 迁入 session/runner）
	// turnWG 跟踪全部轮次 loop goroutine：Stop 关闭轮次后**等待其收尾**（收尾仍需写库），
	// 再停数据服务——避免关停后后台写库/库句柄未释放（Windows TempDir 清理失败即此现象）。
	turnWG          sync.WaitGroup
	busy            runner.Registry[string] // Key(instance, session) → running turn（同 instance 同 session 互斥）
	continuePending map[string]bool         // instKey(instance, turn) → 下一个 text-user 以 Kind=continue 注入
	// resumeCancels 是**恢复预演**（llm-resume 预演阶段，尚未建立 turnCtx）的取消句柄：
	// 键 = runKey(instance, session)。用户取消命中时先 cancel 预演（不再建轮），随后清理。
	resumeCancels map[string]*resumeGuard
	// scopeBySession / scopeByTurn：显式项目作用域（一个窗口多个 workdir 时，运行态键必须带项目，
	// 否则同名 session 跨项目互斥/串库）。空 map 项 = 未显式指定（沿用 instance 绑定）。
	scopeMu        sync.RWMutex
	scopeBySession map[string]facade.Scope // instance\x00session
	scopeByTurn    map[string]facade.Scope // instance\x00turn
	// canonicalWorkDir 是 instance 注册时上报的绑定 workdir（能力节点判定“当前项目”用）。
	canonicalWorkDir map[string]string
	// owners / ownersMu：session → 活动运行态 owner 实例（SCOPE-1 强制不变式「同一 dialog 不得在
	// 两个窗口打开」的运行态归属表；判据 / 产生 / 拒绝 / 两条释放路径见 owner.go）。
	ownersMu sync.Mutex
	owners   map[string]string
	// inboxMu / inboxIndex：INBOX 项的内存索引（id → item）。promote / discard 载荷只带 id，
	// 需回查该 item 的 session / type（不新增 data 面「按 id 读」消息）；list/append 时写入。
	// inboxPending / inboxTerminal 见 inbox.go（LLM-P4：按会话分桶 + 终态条目有界）。
	inboxMu       sync.Mutex
	inboxIndex    map[string]facade.InboxItem
	inboxPending  map[string]map[string]string // runKey(instance, session) → (inbox_id → type)：仅 pending 项
	inboxBucketOf map[string]string            // inbox_id → pending 桶键（终态摘桶用，跨项目不串）
	inboxTerminal []string                     // 终态项 id 的 FIFO（上限 inboxTerminalKeep，超出淘汰最旧）
	// inboxLoaded：已完成「持久 lane 懒恢复」的 instKey(instance, session)。
	// 重启后内存索引为空，首次访问某会话时从 DB 只装载 durable pending（next_turn / insert）；
	// 易失项不装载、不回放。与 inboxIndex 同锁（inboxMu）。
	inboxLoaded map[string]bool
	// inboxConsuming：正在消费 next_turn 的会话（单会话单消费者；防两个 goroutine 各起一轮、
	// 重复携带同一批输入）。与 inboxIndex 同锁（inboxMu）。
	inboxConsuming map[string]bool
	// inboxQueued：已投递到某运行轮 `inboxCh`、等运行轮消费的插话项（id → true）。
	// 批量插话（2026-11-01）：相位满足时把该会话全部 pending insert 一次性投递；本表防重复投递
	// （消费 / 撤回 / 相位退回时摘除）。与 inboxIndex 同锁（inboxMu）。
	inboxQueued map[string]bool
	// taskTurnIndex：task_id → 等待该网关任务的运行 turn（键 = instKey(instance, task_id)）。
	// onGatewayTaskDone 据此 O(1) 定位等待 turn，免去按 s.mu 全表扫描 s.turns + 逐 turn 加锁探测
	// pending。与 tc.frames 的 pending 同步维护（登记 pending 时写入 / 消费回执 / 轮次收尾时摘除）。
	taskTurnIndex map[string]*turnCtx
	asks          runner.Registry[*askWaiter] // Key(instance, ask_id) → 等待的 turn + tool-call-id + 任务节点（TURNRUN-1 批次 5 迁入 session/runner）
	// askExpireCh / askExpireStop 是 ask 显式超时的**消息队列**（统一异步 §10.4）：
	// 定时器到点只投递 ask_id，由单一 worker 串行调用 expireAsk（状态变更只在 worker 内发生）。
	askExpireCh       chan string
	askExpireStop     chan struct{}
	askExpireOnce     sync.Once
	askExpireStopOnce sync.Once
	// capRegisterWG 跟踪后台 capability dir 节点接入（onInstanceRegister → gateway
	// servers/register 会 spawn 下游）；Stop 先等其收口，再关 gateway（避免 connect/Close 竞态）。
	capRegisterWG sync.WaitGroup
	// askCenterSubs 是 Ask 中心订阅登记（后端唯一分发，2026-11-05）：user → Ask 中心窗口实例。
	// 同一 user 只保留一个订阅实例（后订阅覆盖，避免多端重复分发）。与 s.mu 同锁。
	askCenterSubs map[string]askCenterSub
	// askSeq 是每 workdir 的 ask 单调序号（有序队列）；与 s.mu 同锁。
	askSeq map[string]int64
	// askBatches 是**同一会话**的提问批次（AskUser S4：全部回复后一次性投递；与 s.mu 同锁）。
	// 键 = instKey(turn_instance, session)；批次内 open = 未回答，answered = 已回答未投递。
	// 轮次正常结束**不**清批次（非阻塞 ask 允许本轮先收尾）；取消 / 实例退出时整批丢弃。
	askBatches map[string]*askBatch
	// approvalStoreMu / approvalStoreLocal：审批缓存的进程内默认后端（惰性初始化；
	// Options.ApprovalStore 注入时不用）。
	approvalStoreMu    sync.Mutex
	approvalStoreLocal ApprovalStore
	// costStoreMu / costStoreLocal：计费记录的进程内默认后端（惰性初始化）。
	costStoreMu    sync.Mutex
	costStoreLocal CostStore
	// delegated：发起轮次 → 委派子轮次句柄（键 = instKey(instance, parent_turn)）。
	// 委派子代理（task_llm）的 ctx 独立于父轮次正常收尾（见 subllm.go）；父轮次取消 /
	// task-stop 时经本表级联关闭（多层委派递归）。与 s.mu 同锁。
	delegated map[string][]*childTurn
	// groupRuns 是**运行中的群聊调度器**登记表（SUBCHAT-3 阶段 F-2）：groupID → 运行句柄。
	// 用途 = 「关窗即停」（§15.4 N23）：群聊窗口实例 `instance-exit` → 停掉由该实例驱动的调度器
	// （见 stopGroupRunsForInstance）。独立小锁（不含 IO，避免与 s.mu 锁序纠缠）。
	groupMu   sync.Mutex
	groupRuns map[string]*groupSched
	// groupWG 跟踪全部群聊调度 goroutine（阶段 5：调度生命周期收口）：`Server.Stop` 取消全部运行后
	// **等待其退出**（受 drainTurnsTimeout 上限，超时只留痕），再停数据服务——避免停机后仍写库。
	// 关窗即停（stopGroupRunsForInstance）只取消不等待：关窗不是进程停机，不能阻塞。
	groupWG  sync.WaitGroup
	tasks    *taskManager        // 任务编排（任务树/级联/批量/状态事件，§6.6）
	cleaned  map[string]bool     // instanceID → 已做过遗留 running 清理
	dirNodes map[string][]string // instanceID → 已接入的 capability dir 节点名（幂等/退出清理）
	// dirSigs 是 dirNodes 的**契约根签名**（instanceID → 节点名 → 根签名）：热重扫据此只重建
	// 真正变化的节点（根集合/契约文件变化），未变化节点不动 → 工具面无「先注销再注册」窗口。
	// 与 dirNodes 同锁（s.mu）。
	dirSigs    map[string]map[string]string
	appTools   map[string]bool      // app 根已注册工具名（T-21② 删除/改名回收用）
	capMu      sync.Mutex           // 串行化 capability dir 节点接入/重扫（T-21）
	capApplyMu sync.Mutex           // 串行化 capDirOp 总线应用（B-35：内存态在 capMu 内维护，总线往返在锁外，但**逐实例保序**必须跨调用串行，否则并发重扫会重复 spawn 同名节点 → tool 名冲突）
	execCfgMu  sync.Mutex           // 串行化 loadExecConfig（G-27：instance-register 与 prj 执行配置刷新两路并发调用，内含「读配置 → SetRuntime」读改写序列，并发交错即 data race；不重入，见 loadExecConfig 头注）
	capWatch   *capWatcher          // 用户/项目级 capability 根 fswatcher 监听（T-21 保存即生效）
	memCache   *memoryCategoryCache // 记忆类别清单短时 TTL 缓存（I-68 ②）
	// taskLayer 任务层（21-任务层设计方案 §9.2 P2：层为唯一权威）。层订阅既有事件、同步写
	// 权威表 tasktree（单写者；llm 不再自写库），并持有执行句柄 → 取消/转后台时回调执行侧
	// （taskExecSink.CancelExec / DetachExec → 进程内 gateway 执行池，见 §9.3）。
	// 创建 / 启动 / 写入失败一律只告警，绝不影响本服务的主路径。
	taskLayer *tasklayer.Layer
	// execSink 是执行池控制面（2026-09-18：`mcp-tasks-cancel` / `mcp-tools-background` 方法面
	// 移除后，取消/转后台改由层 + 进程内 sink 直调）。DisableMCP（无内嵌 gateway）→ nil
	// → 控制路径返回明确错误、不动作（主路径不受影响）。
	execSink mcpgateway.ExecSink
	subs     []mq.Sub
	plugins  []hook.Hook // 内嵌插件（Options.Plugins 拷贝；Start 时按序 Start）
	// sweepStop 心跳超时扫描停止函数（分离形态非空；默认构建 startInstanceSweep 返回 nil
	// = 零 ticker，见 sweep_split.go / sweep_inprocess.go）。
	sweepStop func()

	// MCP 四级文件配置保存即生效（T-25）：已下发给 gateway 的集合（对账基线）+ 串行化增量对账。
	// mcpReconcileMu 串行化**整次对账**（B-15：覆盖全程保证对账互斥），mcpMu 仅保护 mcpApplied
	// 的读写——网络调用 register/unregister 在 mcpMu 外进行，不阻塞其他 mcp 面访问。
	mcpReconcileMu sync.Mutex
	mcpMu          sync.Mutex
	mcpApplied     map[string]mcpgateway.ServerEntry

	// sandboxRules 是 gateway 可写白名单快照（C3：经 `_meta.chonkpilot.sandbox` 下发给内置插件）。
	// 在每次 applyGatewaySandboxDirs（启动 / 实例注册 / prj-security 变更）时刷新。
	sandboxMu    sync.RWMutex
	sandboxRules []mcpgateway.SandboxRule

	// noticeSeen 是插件失败提示判重表（同轮同类只提示一次，见 pluginnotice.go）。
	noticeSeen *noticeDedup

	// promptSem 是 prompt-optimise 的**每实例在飞并发**信号量（B-24：后台生成 goroutine 数量限流，
	// 上限 promptOptimiseMaxInflight；懒建，键 = instance_id）。
	promptSemMu sync.Mutex
	promptSem   map[string]chan struct{}

	// bridgeTargets 是 LLM 桥接入口的 provider → 转发目标快照（LLM-P4：原实现**每个桥接请求**都
	// 读一次 usr 配置）。重建点 = `reconcileLLMProviders`（启动 + usr 配置 refresh 广播），
	// 即与 router 的 provider 对账同源、同一时刻；快照未命中时回落直读（并顺带自愈快照）。
	bridgeMu      sync.RWMutex
	bridgeTargets map[string]BridgeTarget

	// 后台任务完成通知（§5.3 四段链路，见 notifyqueue.go）：
	//   - notifyQueues：per {instance, session} FIFO 挂账（会话忙碌时只入队，轮末冲刷）；
	//   - notifyHandled：已受理的 notification id（instKey(instance, message_id)）→ 重复 completion 幂等；
	//   - notifyConsumed：结果已被取走的 id（instKey(instance, task_id / tool_call_id)）→ 不再通知；
	//   - notifyOrigin：通知轮内派生的任务节点（instKey(instance, task_id)）→ 完成后只显示/落库，不再级联；
	//   - notifyTurns：该会话正在跑的内部通知轮（instKey(instance, session) → turn id / 占位）。
	// 锁序：notifyMu → s.mu（不得反向；持 s.mu 时不调用任何 notify* 方法）。
	notifyMu       sync.Mutex
	notifyQueues   map[string][]completionNotice
	notifyHandled  map[string]bool
	notifyConsumed map[string]bool
	notifyOrigin   map[string]bool
	notifyTurns    map[string]string
	// notifyProcessing 保证同一会话同一时刻只有一个冲刷者（多条并发通知严格按完成顺序落库）。
	notifyProcessing map[string]bool
}

// askWaiter 是 ask-user 等待登记（ask-user-reply 到达后喂回 LLM + 广播 ask 任务节点 done）。
type askWaiter struct {
	askID      string // ask id（无 instance 维度的旧载荷回退查找用）
	instanceID string // 归属实例（隔离键之一；ask id 全局唯一，此处仅登记归属）
	// deliverInstance 是**卡片投递目标窗口实例**（SUBCHAT-3 阶段 F-2 · 群聊 §13 D42）：由会话
	// → 实例反查解析（`session-ask.instance_id` 取此值）；应答来自该窗口（≠ 登记实例）时按它命中
	// （见 takeAskLocked）。空 / 与 instanceID 相同 = 无定向（回落 turn 实例，旧行为）。
	deliverInstance string
	turnID          string
	toolID          string
	taskID          string // ask_user 任务节点 id（reply 到达 → tasks.done）
	// sessionID 是本 ask 所属会话（AskUser S4：按会话聚合「全部回复后一次性投递」）。
	sessionID string
	// batchKey 是本 ask 所属批次键（= instKey(turn_instance, session)；空会话回落 ask 唯一键）。
	batchKey string
	// question 是提问原文（批量答复回投时按问答对呈现）。
	question string
	// args 是 ask_user 原始参数（AskUser S4：事后就地更新 tool-result 时复用 call 段）。
	args map[string]any
	// dialogID 是本 ask 所属**对话**标识（61 §4.3 session-ask `dialog_id`，§0.6 必带；
	// AskUser S1-3/S1-4）：下发时解析一次并存于此，回带不一致时留痕（路由权威仍是 ask_id）。
	// 空串 = 会话 → 对话映射确实取不到（唯一允许的空值场景，见 askWithID）。
	dialogID string
	// expiresAt 是等待登记过期时刻（与 payload expires_at 同源）：**仅显式超时才有值**；
	// 零值 = 无超时（一直等）。到期由定时器主动结算（见 expireAsk），不再惰性回收。
	expiresAt time.Time
	// ownerInstance 是发起 turn 的窗口实例（session-ask.owner_instance；跨窗口作答归属判定）。
	ownerInstance string
	// workDir/user 是 ask 的 workdir+user 作用域（后端唯一分发/订阅匹配用）。
	workDir string
	user    string
	// seq 是该 workdir 内的单调序号（每 wd 有序队列）。
	seq int64
	// receivedAt 是 ask 登记时刻（unix ms；Ask 中心快照/推送展示）。
	receivedAt int64
	// payload 是 session-ask 原载荷（Ask 中心快照/推送复用，不再重新建模）。
	payload []byte
	// autoAnswer 是超时自动回复文本（优先推荐值，否则统一提示）。
	autoAnswer string
	// timer 是显式超时定时器（nil = 无超时）；取走/清理时 Stop，避免泄漏。
	timer *time.Timer
	// approval 非空 = 本 ask 是**工具执行审批**确认卡（B5）：答复/超时走审批结算，
	// 不向 LLM 投递用户答复（见 settleApprovalAnswer / settleApprovalTimeout）。
	approval *approvalAsk
}
