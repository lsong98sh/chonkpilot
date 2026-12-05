package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/chonkpilot/chonkpilot-data/persist"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/gateway"
	"github.com/lsong98sh/chonkpilot-agent/policies"
	"github.com/lsong98sh/chonkpilot-agent/router"
	"github.com/lsong98sh/chonkpilot-agent/session"
	sessioninbox "github.com/lsong98sh/chonkpilot-agent/session/inbox"
	sessionrunner "github.com/lsong98sh/chonkpilot-agent/session/runner"
)

// StartReq 是 llm-start 载荷：session/turn 由客户端分配（必填）；work_dir/data_dir
// 随 instance-register 绑定（json:"-"，不随 llm-start 传，由 server 从 instance 记录填充）。
// Parents/Agent 仅 server 内部子轮次（llm_run 的 LLM 委派步骤递归）使用：Parents = 父会话链
// （前端据此在会话树定位插入）；Agent = 子会话 persona 前缀（该 agent 的定义
// prompt / tools / llmRef / delegateCond 在 newTurnCtx 按场景 agent 读取，AG-1）。
// ScenarioID = 本轮场景 id（场景**目录名**，即场景 key；""=无偏好/默认场景）：消费为
// 场景 system_prompt 注入 + agent 定义读取（loadScenario）。
type StartReq struct {
	ReqID      string   `json:"req_id"`
	InstanceID string   `json:"instance_id"`
	Session    string   `json:"session"`
	Turn       string   `json:"turn"`
	LLMModel   string   `json:"llm,omitempty"`
	ScenarioID string   `json:"scenario_id,omitempty"`
	Think      string   `json:"think,omitempty"`
	Effort     string   `json:"effort,omitempty"`
	Parents    []string `json:"parents,omitempty"`
	Agent      string   `json:"agent,omitempty"`
	// Continue 同轮次继续（llm-start 可选字段，缺省 false）：复用该 session 最后一轮 turn
	// （未带 turn 时后端按 session 取最近一轮），不新开轮次——本 turn 恒为末段（全量拼接），
	// 注入的 user 消息以 Kind=continue 落库（非新轮边界）。
	Continue bool `json:"continue,omitempty"`
	// NotifyTurn 标记本 turn 为**内部通知轮**（§5.3 四段链路；仅 server 内部构造，客户端不传）。
	// json:"-"：不进入 llm-start 消息面契约；内部经 acceptStart → serveLLMStart 直达 newTurnCtx。
	// 通知轮内派生的后台任务完成 → 只落库/广播，不再级联触发新的通知轮（防循环）。
	NotifyTurn bool `json:"-"`
	// WorkDir/DataDir 是显式项目作用域：一个窗口可同时运行多个 workdir。
	// 缺省 = 兼容单项目窗口，由 instance 绑定回填；显式值优先且在本轮内不可变。
	WorkDir string `json:"work_dir,omitempty"`
	DataDir string `json:"data_dir,omitempty"`
	// ScopeExplicit 标记 WorkDir 来自请求（而非窗口绑定回填）；仅内部使用，不进入消息面。
	ScopeExplicit bool `json:"-"`
}

// scope 返回本轮的不可变项目作用域（缺省 = 未显式指定，沿用实例绑定）。
func (r StartReq) scope() facade.Scope {
	if !r.ScopeExplicit || r.WorkDir == "" {
		return facade.Scope{}
	}
	return facade.Scope{WorkDir: r.WorkDir, DataDir: r.DataDir}
}

// scope 是本轮的项目作用域（供会话/消息/快照/任务写入统一使用）。
func (tc *turnCtx) scope() facade.Scope { return tc.req.scope() }

// userName 返回本轮实例的 OS 用户（审批缓存的 user 级作用域键；取不到 → 空串）。
func (tc *turnCtx) userName() string {
	if tc == nil || tc.server == nil || tc.server.im == nil {
		return ""
	}
	if rec, ok := tc.server.im.Lookup(tc.req.InstanceID); ok {
		return rec.User
	}
	return ""
}

// SendReq 是 llm-send 载荷（进入 LLM 的统一消息）。
type SendReq struct {
	ReqID      string `json:"req_id"`
	InstanceID string `json:"instance_id"`
	Session    string `json:"session"`
	Turn       string `json:"turn"`
	Type       string `json:"type"` // text-user / tool-result / text-notify
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id,omitempty"` // type=tool-result 时关联的 LLM tool-call id
	// 可选项目作用域（缺省 = 从已定位轮次取，不按窗口推断）。
	WorkDir string `json:"work_dir,omitempty"`
	DataDir string `json:"data_dir,omitempty"`
}

// defaultMaxToolIterations 单轮工具循环上限的缺省值（provider 未显式配置时生效）。
const defaultMaxToolIterations = 20

// S6 LLM 错误恢复参数（对齐 llm-error-handling.md §一）。
// llmRetryCount 为**回落默认**：usr 配置 retryCount（T-27 接线）未配置时生效；
// retryCount **显式 0 = 不重试**（P0-A，存在性判定），仅键缺失（persist 系统默认 5）才回落。
// 退避由 **router** 按 `retryBudgetSec` 预算归一化计算（RETRY-2，2026-10-20），llm 侧不再计算。
const (
	llmRetryCount  = 5                // 报文级重试次数（不含首次请求）
	llmRetryBudget = 60 * time.Second // 退避总预算缺省值（retryBudgetSec 未配置时）
)

// asyncDoneMsg 是异步任务完成消息（gateway 回执 task-report → 回填续轮）。
// result = mcp-tasks-report 携带的终态结果（2026-09-18：`tasks/result` 方法面移除后，
// 通知面 `result_summary` 承载**结果全文** → 直接落 message 表 result 段并喂回续轮）。
type asyncDoneMsg struct {
	taskID string
	state  string // done / error / cancelled
	result string // 终态结果全文（done）/ 终态摘要（error/cancelled）
}

// pendingTool 是"转异步挂起"登记项：task_id → 发起信息（完成时落一条 role=tool 记录用）。
// movedAt = 转后台时间（RFC3339），写入结果记录的 async.moved_at。
type pendingTool struct {
	toolCallID string
	movedAt    string
}

// turnCtx 是单轮会话的状态机（调度器核心）：
// 输入队列（text-user / tool-result / text-notify）→ LLM 循环 → llm-receive 广播 →
// tool-call → gateway（上下文带 tool-call-id）→ 同步结果回喂 / 转异步挂起 → 回执续轮
// → … → llm-complete（唯一终态：complete/incomplete/error/interrupted）。
type turnCtx struct {
	server *Server
	req    StartReq
	ctx    context.Context

	// life 是本轮生命周期闸门（创建 / 关闭 / 唯一终态；TURNRUN-1 批次 5 下沉 session/runner）。
	life *sessionrunner.Lifecycle

	in   *turnInbox // 输入队列（可观测 FIFO；见 turninbox.go）
	hist []ChatMsg  // 会话历史（llm-start 组装：摘要 + 未压缩 turn，见 BuildHistory）
	// kick 是「以**库内既有上下文**触发一次 LLM 循环」的内部触发（缓冲 1；子聊天首轮专用，
	// SUBCHAT-2 阶段 B-2）：交接内容已由 subchat_open handler 同步落库 → 本触发只让
	// agentWaitFirstInput 以 kick 起轮（无新输入、不重复落库）。loop 唯一消费点。
	kick chan struct{}

	mu sync.Mutex // 保护 frames / toolMsgKeys
	// frames 是帧栈与帧内等待集合（TURNRUN-1 批次 5 下沉 session/runner）：
	// pending = 转异步挂起的登记（task_id → 发起信息），与主帧共同构成续轮闸门（见 Frames.Open）——
	// 同一批 tool_calls 混有 ask/子作业 + 异步工具时，只有全部结果到齐才续轮（否则未决 tool_call
	// 只有 running 占位行，assistant.tool_calls 与 tool 结果配对破坏）。结果经 `tc.in` 回喂时由
	// `agentRouteInput` 摘除登记。
	frames       sessionrunner.Frames[pendingTool]
	toolMsgKeys  map[string]string       // tool_call_id → role=tool 行主键（发起即落 running；终态回填同一行）
	toolCallMeta map[string]toolCallMeta // tool_call_id → 发起信息（B-05：终态回填免一次全量 LoadMessages）
	asyncDone    chan asyncDoneMsg       // gateway 回执 task-report → 运行轮输入
	// retryAttempt = 本 turn **当前 LLM 调用**已执行的重试次数（RETRY-1，2026-10-17）：
	// 每次失败重发前自增并随中间态 `session-retry`（前端 llm-retry）广播；终态
	// `session-complete{status:error}` 携带该值（0 = 未重试）。仅在 loop goroutine 读写。
	retryAttempt int
	// runtimeTurn = 本轮执行器（agentTurn → Chat）：异步工具/ask 回执经它投给
	// Chat.SubmitToolResult。受 tc.mu 保护（worker 也可能读）。
	runtimeTurn *agentTurn
	// agentStepErr = 本 turn 最近一次 Step 的原始错误（新运行时终态分类用；
	// Chat 事件只带字符串 error，宿主需保留 *LLMError 的 retryable/code）。受 tc.mu 保护。
	agentStepErr error
	// isRecovery = 本 turn 由 recoverTurnCtx 重建（进程重启 / 死 turn 恢复）→ 运行轮在 runAgentLoop
	// 前补齐「assistant.tool_calls 缺 tool 行」的断链（synthesizeDanglingToolResults）。
	isRecovery bool
	// isNotifyTurn = 本 turn 是后台任务完成通知触发的**内部通知轮**（§5.3）：其内派生的任务
	// 完成只落库/广播，不再级联触发新通知轮（防循环）。构造后只读（不加锁）。
	isNotifyTurn bool
	// autoContinueOff = 本轮的**子轮次判定**（父链非空 / 子会话 / 干活子会话）：不做自动
	// 续写（子轮次恒不续写；见 autoContinueParams）。
	autoContinueOff bool
	result          string // 终态输出文本（子轮次递归时父侧读取；finish 写入）
	turnErr         error  // 终态错误（子轮次递归时父侧读取；finish error 写入）
	// turnStatus / turnFinish 是本轮**真实终态**（complete/incomplete/error/interrupted/cancelled）：
	// 子轮次递归时父侧据此区分「正常完成」与「截断/取消」，不再用「无 error」推断成功。
	// 与 result/turnErr 同点写入（finish 唯一终态权之后），Done 关闭后父侧读取。
	turnStatus string
	turnFinish string
	// cancelRequested = 本轮被显式取消（llm-cancel / task-stop / 父轮级联）：终态屏障据此
	// 先关闭子树再收口，且阻止自然完成路径与取消路径竞争时误发 complete。
	cancelRequested atomic.Bool
	// discardNextRun = 本轮错误终态需要丢弃 LLM 排队项（NEXTRUN-1 §4）：轮末兜底消费据此
	// 不再自动起轮（否则会与 discard goroutine 竞态、把已应丢弃的 next_run 当新轮消费）。
	discardNextRun atomic.Bool
	// 原子终态标志（E2-2）归 `life.BeginFinish`（session/runner）：正常完成路径与 onLLMCancel（取消）
	// 可能并发到达同一轮次 → 保证终态仅落库/广播一次（不二次写 CompleteTurnTokens、不二次广播
	// llm-complete）。与关闭的 once 相互独立。

	// ── INBOX 帧栈（中途插话，见 docs/agent-chat/中途插话设计方案.md §2/§3）──
	// 帧栈由 `frames`（session/runner）持有：空 = 当前帧是主帧。插入帧由 Chat 自持（Depth），
	// 此处仅保留待异步回执的 pending/inflight 归属（ask / 转异步结果按帧摘除）。
	inboxCh chan facade.InboxItem // insert 消费入口（agentRouteInsert → Chat.Insert）

	llmTemperature     *float64 // 来自 provider 配置的 LLM temperature（存在即生效，含 0；启动时加载一次）
	llmMaxOutputToken  *int     // 来自 provider 配置的 LLM maxOutputToken（最大输出 token；存在即生效，含 0；口径 Z1）
	llmMaxContextToken *int     // 来自 provider 配置的 LLM maxContextToken（上下文窗口；兜底归并窗口来源；口径 Z3）
	// LLM provider 与请求参数（P1-1：provider 配置真正生效；newTurnCtx 解析一次 → 下一个 turn 生效）：
	//   - llmSpec：本轮生效的 provider（`router.Spec`，LR-11 起经 router 出网；未命中 provider /
	//     恢复轮 = exe flags 隐含默认）；
	//   - llmModel：请求体 model（provider.model；未命中 = llm-start.llm 传入值；空 = spec.DefaultModel
	//     = exe flag -llm-model）；
	//   - llmName：本轮解析后的 provider 名（auto → 默认 LLM；未命中/恢复轮为空），仅用于用量事件展示；
	//   - llmThink/llmEffort：映射 reasoning_effort（Effort 优先；两者均空 = 不发送）。
	llmSpec   router.Spec
	llmName   string
	llmModel  string
	llmThink  string
	llmEffort string
	// llmAutoCandidates 是 auto 档位调度（D-65）的同档次候选 provider 名（有序；不含首选）。
	// 非空 → 交给 router 在可重试失败后换 provider；空 = 既有重试行为（普通指定名 / 恢复轮）。
	llmAutoCandidates []string
	// llmImageFallbacks 是 auto 模式「图像感知」的首选替换候选（D-65 口径更新，2026-11-04）：
	// 默认 LLM 不具备识图能力（vision=0）且本次请求含图像时，**首次调用**改选第一个候选。
	// 空 = 不触发（普通指定名 / 默认已具备识图 / 无合格候选 → 降级仍用默认 LLM）。
	llmImageFallbacks []ImageFallback
	// llmVisionUnavailable = auto 模式且默认 LLM 不具备识图能力，但无任何合格候选 → 含图像时
	// 降级仍用默认 LLM（仅日志留痕）。
	llmVisionUnavailable bool
	// usageStep / usageEst 是用量事件（session-usage）的每步上下文：
	//   - usageStep：本 turn 已发出的 LLM step 序号（1 起；同一 step 的重试不递增）；
	//   - usageEst：当前 step 的本地估算输入 token（send 事件携带，done 事件用于校准展示）。
	usageStep atomic.Int64
	usageEst  atomic.Int64
	// 超时/重试（来自 usr 配置，启动时加载一次；T-27 接线 + RETRY-2）：
	//   - responseTimeout/streamTimeout 传给 router `CallOptions`（首字节 / 流间隔超时）；
	//   - retryCount/retryBudget 传给 router `CallOptions`（报文级重试次数 + 退避预算）；
	//     显式 retryCount=0 = 不重试；retryBudget < 0 = 关闭预算（固定指数）。
	// 缺省 → 由 llmRuntimeConfigFrom 回落常量（120s/60s/5 次/60s 预算）；非正值仅超时两项回落。
	responseTimeout time.Duration
	streamTimeout   time.Duration
	retryCount      int
	retryBudget     time.Duration
	// RETRY-2 语义级续写（usr 配置快照）：开关 / 中断后宽限期 / 续写文案。
	// 本轮**实际生效**参数由 `sessionrunner.DeriveAutoContinue` 推导（见 autoContinueParams）。
	contCfg sessionrunner.ContinueConfig
	// NEXTRUN-1：连续自动接续上限（usr `nextRunMax`，默认 30；0 = 关闭 → 工具不下发 + 兜底拒绝）。
	nextRunMax int
	// nextRunItemID 是本 turn 已登记的 LLM 排队项 inbox id（only 本轮有效；last-wins 覆盖目标）。
	// 仅工具执行 goroutine 读写，nextRunMu 保护（防御并发工具派发）。
	nextRunItemID string
	nextRunMu     sync.Mutex
	// maxToolIterations 单轮工具循环上限（来自 provider 定义；缺省 20）。
	maxToolIterations int
	// allowedTools 本轮工具白名单（来自本轮 agent 的 `tools`，AG-1/AG-C4）：nil = 不限制
	// （原样下发全部 hot 工具）；非空 → 仅白名单内工具进 LLM 工具面。每轮开始解析一次（热生效）。
	// P4 2026-10-01：解析后按**场景级别的可用工具级别矩阵**过滤（越权/不存在 → 静默剔除，
	// 见 filterWhitelistByLevel）——故此处非空集合恒为"场景级别可用 ∩ 本实例可见"的子集。
	allowedTools map[string]struct{}
	// denyTools 是本轮**硬拒**（调用面收窄）的工具名集（契约名口径）：`work_session`（群聊参与者
	// 干活子会话）排除 `subchat_finish`（SUBCHAT-3 阶段 F-2 · 群聊 §7 / D12：群聊收敛以主 agent
	// 「【已收敛】」标记 + 用户拍板为准，子 agent 自报结束无意义）。`llmTools` 下发面与 `toolAllowed`
	// 调用处**双拦**（挡模型幻觉）。空 = 不拒绝（其余会话零开销、行为逐字节不变）。
	denyTools map[string]struct{}
	// compressTrigger 是项目级「压缩触发阈值（tokens）」显式值（`compress_trigger_tokens`，
	// 启动时加载一次）：>0 直接使用；0 = 自动（最大上下文的 70%，见 compressTriggerTokens()）。
	// 它保留为测试/回退口径；生产以 compaction（默认策略）为准。
	compressTrigger int
	// compaction 是宿主构建并注入的压缩策略（默认实现 = agent/policies）。
	compaction *policies.FourStep
	// gate 是工具执行前置门禁（B5：approval → sandbox）。每轮构建一次（配置读一次），
	// 默认配置 = 一律放行（零行为变更）；见 approval.go。
	gate *toolGate
	// cost 是本轮计费策略（B6；nil = 不统计）。内核 step 事件只带 provider/model/usage，
	// 金额由宿主策略在此计算（见 cost.go）。
	cost policies.CostPolicy
	// 四步压缩策略的本轮状态（2026-11-14）：
	//   - simplified / simplifiedFrom：已进入 2.2（简化），simplifiedFrom = 最早被简化的历史轮 id；
	//   - compressAttempted：本轮已尝试过 2.3 压缩（每轮最多一次 LLM 摘要）；
	//   - compressed：本轮已成功压缩（tc.hist 已替换为摘要）。
	// 仅在组装 / step goroutine 读写（严格先后，无需加锁）。2.2 标识**不落快照**——原文未被
	// 降级，跨轮次按原历史重新计算即可。
	simplified        bool
	simplifiedFrom    string
	compressAttempted bool
	compressed        bool
	// turnTokens 会话各轮**预存** token（`data-session-context` 只增伴随数组 turn_tokens，升序、
	// 排除当前轮）：轮 id 映射（压缩锚点 / simplifiedFrom）用。
	turnTokens []facade.TurnToken
	// forceFull 重试/恢复标记：本 turn 必须全量拼接（即使落在"非完整区"）。
	// 仅在 recoverTurnCtx（进程重启/死 turn 恢复）构造时置位（loop 启动前，无并发写）。
	forceFull bool
	// subOnce / subsession / sessionKind：会话行信息（**一次读取**，两级判定共用同一缓存）。
	//   - subsession = 本 turn 是否为**子会话**（DSL-4，42 §2 (253)：session.parent_id != ""）；
	//   - sessionKind = 会话行 `kind`（读侧归一：行缺 kind 且 parent_id 非空 ⇒ sub_session）。
	// 快路径 = req.Parents 非空（runChildTurn 逐级落链，恒为子会话，零查询）；慢路径 = 主会话 /
	// 恢复轮（req.Parents 空）→ 查一次会话行。**不落可变全局字段**，每 turn 只判一次。
	// 用途 = 「子会话压缩关闭」的超限提示（subsessionHint）。
	subOnce     sync.Once
	subsession  bool
	sessionKind string
	// guideOnce / memGuideText / assetGuideText：「记忆 / 资产」两条指引**单轮只读一次**缓存
	//（每步上下文组装都会调用，指引依赖 instance/workDir/配置，单轮内视为不变）——避免
	// 单轮内重复读配置（最多 20 次迭代 × 2 条指引）。
	guideOnce      sync.Once
	memGuideText   string
	assetGuideText string
	// sysPromptText 是本轮系统提示词五层拼装结果（newTurnCtx / recoverTurnCtx 各写一次）：
	// 组装结果 `Assembly.Usage.Fixed` 用它 + 两条指引 + 工具 schema 估算固定开销。
	sysPromptText string
}

// toolCallMeta 记录一次工具发起的名称与参数（persistToolRunning 时登记，B-05），
// 供终态回填（persistToolResult）复用，避免每次工具结果都做一次全量 LoadMessages。
type toolCallMeta struct {
	name string
	args map[string]any
	// askID 仅 ask_user 行有值（MOD-1 M6b）：与 messages.ask_id 同一标识，供
	// `plugin/v1/ask.user` 回填（工具已迁 task 插件，插件只带 tool_call_id）。
	askID string
}

// askIDOf 返回该 tool_call_id 的 ask 关联 id（非 ask / 未登记 → 空）。
func (tc *turnCtx) askIDOf(toolCallID string) string {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.toolCallMeta[toolCallID].askID
}

// loadSessionInfo 懒加载本 turn 的会话行信息（**只读一次**，isSubsession 使用）：
//   - 快路径：req.Parents 非空 → 必为子会话（runChildTurn 逐级追加父会话链，零查询）→
//     按现行路径口径标 `sub_session`（dsl_run 的 LLM 步骤派生，单聊方案 D23）；
//   - 慢路径：主会话 / 恢复轮（req.Parents 空）→ 经 data 门面读一次会话行，
//     kind 由数据层读侧归一（行缺 kind 且 parent_id 非空 ⇒ sub_session）。
//
// 读失败 / 会话不存在 → 按**主会话**处理（保守：不误跳过压缩/沉淀、不改既有行为）。
func (tc *turnCtx) loadSessionInfo() {
	tc.subOnce.Do(func() {
		if len(tc.req.Parents) > 0 {
			tc.subsession = true
			tc.sessionKind = facade.SessionKindSubSession
			return
		}
		if tc.server == nil || tc.server.cfg == nil || tc.req.Session == "" {
			return
		}
		resp, err := tc.server.cfg.SessionGet(facade.SessionGetRequest{
			InstanceID: tc.req.InstanceID, SessionID: tc.req.Session,
			Scope:    tc.server.cfgScope(tc.req.InstanceID),
			DialogID: tc.server.dialogOf(tc.req.InstanceID, tc.req.Session, tc.scope()),
		})
		if err != nil {
			return
		}
		tc.subsession = resp.Found && resp.Session.ParentID != ""
		tc.sessionKind = resp.Session.Kind
	})
}

// isSubsession 判定本 turn 是否为子会话（会话行 parent_id != ""；见 loadSessionInfo）。
func (tc *turnCtx) isSubsession() bool {
	tc.loadSessionInfo()
	return tc.subsession
}

// cloneToolArgs 复制一次工具调用参数（不改调用方 map）。
// 自 2026-11-08 起 llm-server **不再**向 gateway 注入 `async`：异步/超时/超时动作全部由
// gateway 按「界面 > .tool.md > 默认 auto/30s/background」裁决，禁止在派发层强制 sync。
func cloneToolArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = v
	}
	return out
}

// subsessionHint 为「子会话压缩关闭」时的上下文超限失败补一句可诊断说明（42 §2 (253) DSL-4 ⑤）：
// 子会话压缩关闭后上下文不压缩，超限即本轮失败（多为不可重试的协议错误，厂商原始报错不易解读）。
// 仅当「本 turn 为子会话」且项目级「压缩子会话」未开启、且错误**不可重试**时追加；其余原样返回。
func (s *Server) subsessionHint(tc *turnCtx, msg string, retryable bool) string {
	if retryable || tc == nil || !tc.isSubsession() || s.compressSubsessionOn(tc.req.InstanceID) {
		return msg
	}
	return msg + "（本 turn 为子会话，且项目「压缩子会话」未开启（设置 → 上下文管理）；子会话上下文不压缩，超限即本轮失败——如需压缩请开启该开关）"
}

// compressSubsessionOn 读项目级 `compress.subsession`（DSL-4「压缩子会话」，默认关闭）：
// 复用 memoryPrjConfig（同一份 prj 平铺表；与 compress 插件同键同读序）。读失败 / 键缺失 → false。
func (s *Server) compressSubsessionOn(instanceID string) bool {
	return memoryCfgStr(s.memoryPrjConfig(instanceID)[compressSubsessionKey]) == "true"
}

// compressSubsessionKey 是「压缩子会话」项目级开关键（默认关闭）：消费方 = 本文件超限提示 +
// compress 插件（子会话压缩门控）。键「提取子会话记忆」= memory 插件侧 `memory.subsession`（见 64 配置项一览）。
const compressSubsessionKey = "compress.subsession"

func newTurnCtx(parent context.Context, s *Server, req StartReq) *turnCtx {
	// ctx 绑定 instance_id：turn 内所有 gateway 方法调用（tools/call 等）
	// 经 instanceFromCtx 取到实例归属（业务消息一律必带，见 61 §0.1）。
	// parent = **本轮的上一级 ctx**（G-18 gapA）：主轮次传 context.Background()；子轮次
	// （runChildTurn）传发起它的那个 turn 的 ctx —— 父轮次取消/关闭时取消信号沿链下传，
	// 子轮次不再"一无所知地跑满全程"（此前恒 Background）。
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(withInstance(parent, req.InstanceID))
	// 组装历史：经总线 persist 一次取上下文（优先快照：快照 + snapshot_turn 之后 turns；
	// 无快照自动回退全量历史 summary 注入），见 sessionStore.BuildContextTokens。
	// 同轮次继续（req.Continue）：本 turn 已被快照覆盖（finish 写 snapshot_turn=本 turn），
	// 若仍走快照分支会与下方上下文组装的 LoadMessages(本 turn) 重复——改用全量历史分支并
	// 排除本 turn，本 turn 既有消息由上下文组装从库带回，保证该 turn 恒为末段（全量拼接）。
	hist, turnTokens := s.newSessionStore(req.InstanceID, req.scope()).BuildContextTokens(req.Session, req.Turn, !req.Continue)
	// LLM-P4「单轮配置读收敛」：本轮**只读两次配置**——usr 对象 1 次（provider / 超时 / 续写 /
	// defaultLLM）+ prj 平铺表 1 次（压缩触发阈值 + 占位符路径键），其余全部从本快照派生。
	// 改前一轮内共 5 次（loadUserConfig · prjConfigValues · replaceToolchain 内 usr+prj ·
	// resolveAgentLLMName 内 usr），读序/合成规则不变（usr = UserConfigGet；
	// prj = ConfigKVList(prj-config)，prjusr 覆盖 prj）。
	usrCfg, cfgErr := s.loadUserConfig(req.InstanceID)
	if cfgErr != nil {
		logf("[chonkpilot-server] newTurnCtx: UserConfigGet failed: %v\n", cfgErr)
	}
	prjList, prjErr := s.readPrjConfigList(req.InstanceID)
	if prjErr != nil {
		logf("[chonkpilot-server] newTurnCtx: ConfigKVList(prj-config) failed: %v\n", prjErr)
	}
	tcfg := turnCfg{usr: usrCfg, prjList: prjList}
	// 场景 + agent 解析 + 系统提示词五层（**新建轮与恢复轮共用同一构造**，见 resolveTurnScenario）。
	// 会话固定参数（子聊天的 agent / scenario_id，落库在会话行）优先于请求参数。
	sc := s.resolveTurnScenarioCfg(req.InstanceID, req.Session, req.ScenarioID, req.Agent, tcfg)
	if sc.sysPrompt != "" {
		hist = append([]ChatMsg{{Role: "system", Content: sc.sysPrompt}}, hist...)
	}
	// 单聊生命周期回写（§3.7 / §3.5）：**子会话新一轮开始处**，若该子聊天 `lifecycle == ready`
	// → 置回 `chatting`（`ready` 只是"最近一轮的建议"、非终态；用户继续聊 → 新一轮即回 chatting）。
	// 落点 = 轮次启动路径（本构造被 onLLMStart / startSubChatFirstTurn 共用）；判定用 sc 的
	// 会话行取值（同一次读取），主会话 / 子会话（sub_session）零开销。恢复轮（recoverTurnCtx）
	// 不走此处——它是**既有轮次**的恢复，不是新一轮。
	s.reopenSubChatOnNewTurn(req.InstanceID, req.Session, sc)
	// agent 级 LLM 引用（AG-C1 逐级回落）：agent.llmRef →（空）子系统键 →（空）现有通道
	// （req.LLMModel）→（空）defaultLLM →（空）系统默认。每轮开始解析 = 热生效（AG-C5）。
	agentLLMRef := ""
	var allowedTools map[string]struct{}
	if sc.agentDef != nil {
		agentLLMRef = sc.agentDef.LLMRef
		allowedTools = parseToolWhitelist(sc.agentDef.Tools)
		if allowedTools != nil {
			// 级别矩阵过滤（P4 2026-10-01）：越权（工具级别不在场景级别的"可用集合"内）/ 不存在
			// （不在本实例可见工具面）的名字**静默剔除**（不报错、不中断）；详见 filterWhitelistByLevel。
			allowedTools = s.filterWhitelistByLevel(req.InstanceID, sc.level, allowedTools)
		}
	}
	llmName := s.resolveAgentLLMNameFrom(usrCfg, agentLLMRef, "", req.LLMModel)
	// D-65 auto 档位调度：llm 名写 `auto` → 首次解析到**默认 LLM**（defaultLLM；未配置 = 系统默认），
	// 同档次候选随本轮快照交给 router，在可重试失败后换 provider（不新增消息、不改协议）。
	autoMode := isAutoLLMName(llmName)
	if autoMode {
		llmName = resolveAutoLLMName(usrCfg, llmName)
	}
	// 工具面**硬拒**集（SUBCHAT-3 阶段 F-2，2026-11-10 扩展）：
	// `subchat_finish` 仅在 `kind=sub_chat` 会话内有意义（契约）→ 主会话 / 群聊 /
	// `work_session` / `sub_session` 一律从下发面与调用面移除，避免模型误用把无关会话
	// lifecycle 置 ready。单聊（sub_chat）不受影响（其收口仍靠它）。
	var denyTools map[string]struct{}
	if sc.kind != facade.SessionKindSubChat {
		denyTools = map[string]struct{}{subchatFinishTool: {}}
	}
	// usr 配置一次读取共用（B-37）：provider 解析 + 运行时超时/重试解析共用同一次 UserConfigGet，
	// 取代原 loadLLMProvider + loadLLMRuntimeConfig 各读一次（同源重复往返）。解析语义不变。
	// （LLM-P4：usrCfg 已在本函数开头读好，此处不再单独读取。）
	// LLM provider 配置（llm-start.llm = provider name）：命中 → baseUrl/apiKey/model/temperature/
	// maxOutputToken/thinking 以配置为准；未命中（nil）→ 保持现状（exe flags + 请求体 think/effort）。
	// 子轮次：llmRef 非空则用被委派 agent 的 provider，否则继承父轮次（现状）。
	pcfg := providerFromConfig(usrCfg, llmName)
	llmTemp, llmMO, llmMC, llmMaxIter := (*float64)(nil), (*int)(nil), (*int)(nil), 0
	llmModel := llmName // 未命中 provider：现状语义（传入值即请求体 model）
	llmSpec := s.specFor(pcfg)
	if pcfg != nil {
		llmTemp, llmMO, llmMC, llmMaxIter = pcfg.Temperature, pcfg.MaxOutputToken, pcfg.MaxContextToken, pcfg.MaxToolIterations
		llmModel = pcfg.Model // 空 = 回落 spec.DefaultModel（exe flag -llm-model）
	}
	if llmMaxIter <= 0 {
		llmMaxIter = defaultMaxToolIterations
	}
	llmThink, llmEffort := resolveThinkEffort(pcfg, req)
	// auto 档位调度：同档次候选 provider（D-65；不含首选）。仅 auto 模式计算，其余恒为 nil。
	// 图像感知（2026-11-04 口径）：默认 LLM 不具备识图能力时预置「同档且 vision>0」的替换候选，
	// 首次调用若判定本次请求含图像则整体切过去（判定在 llm 侧 `chatLLMClient.Step`）。
	var llmAutoCandidates []string
	var llmImageFallbacks []ImageFallback
	var llmVisionUnavailable bool
	if autoMode {
		llmAutoCandidates = s.routingPolicy().Candidates(usrCfg, llmName)
		var needsVision bool
		llmImageFallbacks, needsVision = s.autoImageFallbacks(usrCfg, llmName, req)
		llmVisionUnavailable = needsVision && len(llmImageFallbacks) == 0
	}
	// 加载 usr 超时/重试配置（T-27 接线）：缺省已回落旧硬编码常量（复用上面已读的 usrCfg）。
	respTO, streamTO, retryBudget, retryCnt := llmRuntimeConfigFrom(usrCfg)
	contEnabled, contDelay, contText := llmContinueConfigFrom(usrCfg)
	// NEXTRUN-1：连续自动接续上限（0 = 关闭）。工具面收敛：非主会话 / 关闭时不向 LLM 下发
	// `next_run`（denyTools 双拦：下发面 + 调用处），减少工具槽位占用。
	nextRunMax := llmNextRunMaxFrom(usrCfg)
	if nextRunMax <= 0 || len(req.Parents) > 0 || sc.kind != "" {
		if denyTools == nil {
			denyTools = map[string]struct{}{}
		}
		denyTools[nextRunTool] = struct{}{}
	}
	// 压缩触发阈值 / 等待超时键：直接取本轮已读的 prj 平铺表（LLM-P4；原实现另发一次 ConfigKVGet）。
	// 取值口径不变：这些键只落 prj（非 usr 配置键），值解析函数自身 TrimSpace + 缺省回落。
	zoneVals := prjList
	tc := &turnCtx{
		server:    s,
		req:       req,
		ctx:       ctx,
		life:      sessionrunner.NewLifecycle(cancel),
		in:        newTurnInbox(),
		hist:      hist,
		kick:      make(chan struct{}, 1),
		inboxCh:   make(chan facade.InboxItem, 16),
		asyncDone: make(chan asyncDoneMsg, 8),

		llmTemperature:       llmTemp,
		llmMaxOutputToken:    llmMO,
		llmMaxContextToken:   llmMC,
		llmSpec:              llmSpec,
		llmName:              llmName,
		llmModel:             llmModel,
		llmThink:             llmThink,
		llmEffort:            llmEffort,
		llmAutoCandidates:    llmAutoCandidates,
		llmImageFallbacks:    llmImageFallbacks,
		llmVisionUnavailable: llmVisionUnavailable,
		responseTimeout:      respTO,
		streamTimeout:        streamTO,
		retryCount:           retryCnt,
		retryBudget:          retryBudget,
		contCfg:              sessionrunner.ContinueConfig{Enabled: contEnabled, Delay: contDelay, Text: contText},
		nextRunMax:           nextRunMax,
		maxToolIterations:    llmMaxIter,
		allowedTools:         allowedTools,
		denyTools:            denyTools,
		compressTrigger:      compressTriggerTokensOf(zoneVals),
		compaction:           s.compactionSettings(req.InstanceID, compressTriggerTokensOf(zoneVals)),
		gate:                 s.newToolGate(zoneVals),
		cost:                 s.costFor(zoneVals),
		turnTokens:           turnTokens,
		sysPromptText:        sc.sysPrompt,
		isNotifyTurn:         req.NotifyTurn,
	}
	// 子轮次（父链非空 / 子会话 / 干活子会话）不做自动续写（见 autoContinueParams）。
	tc.autoContinueOff = subTurnNoAutoContinue(req, sc)
	tc.server.launchTurnLoop(tc)
	return tc
}

// stepPolicies 装配本轮 StepRequest 的 section 策略（宿主装配点，B4c-b）。
//
// 每个策略只写自己的 section；未配置项保留 NewStepRequest 的默认值。取值全部来自
// newTurnCtx 已解析好的本轮快照（不重复读配置 / 不重复计算）——旧直算路径（ChatOptions
// 模板 + newAgentStepFuncWithRetry 参数）保留为回退，二者行为逐项等价：
//   - Tools：本轮工具面（tc.llmTools()，已按白名单/硬拒/级别过滤）由调用方传入；
//   - Routing：provider / model / protocol / auto 候选 / 图像替换候选；
//   - Params：temperature / maxTokens / reasoning effort（Effort 优先于 Think）；
//   - Transport：首字节/流间隔超时 + 报文级重试。
func (tc *turnCtx) stepPolicies(specs []chat.ToolSpec) policies.StepPolicies {
	// reasoning_effort：Effort 优先于 Think（旧口径），两者均空 = 不下发。
	effort := tc.llmEffort
	if effort == "" {
		effort = tc.llmThink
	}
	fallbacks := make([]chat.ImageFallback, 0, len(tc.llmImageFallbacks))
	for _, f := range tc.llmImageFallbacks {
		fallbacks = append(fallbacks, chat.ImageFallback{Name: f.Name, Model: f.Model})
	}
	retryCount := tc.retryCount
	return policies.StepPolicies{
		Tools: policies.NewStaticTools(specs),
		Routing: policies.NewRouting(policies.RoutingConfig{
			Provider:       tc.llmSpec.Name,
			Model:          tc.effectiveModel(),
			Protocol:       tc.llmSpec.Protocol,
			AutoCandidates: tc.llmAutoCandidates,
			ImageFallbacks: fallbacks,
		}),
		Params: policies.NewParams(policies.ParamsConfig{
			Temperature: tc.llmTemperature,
			MaxTokens:   tc.llmMaxOutputToken,
			Effort:      effort,
		}),
		Transport: policies.NewTransport(policies.TransportConfig{
			ResponseTimeout: tc.responseTimeout,
			StreamTimeout:   tc.streamTimeout,
			MaxRetries:      &retryCount,
			RetryBudget:     tc.retryBudget,
		}),
	}
}

// effectiveModel 返回本轮生效的请求模型：provider 配置的 model 优先，空则回落
// provider 的 DefaultModel（与 router.Call 的回落逐项等价；switchTarget 在 model ==
// 当前 provider 默认值时同样折到候选默认值 —— 故显式下发不改变 auto 切换语义）。
func (tc *turnCtx) effectiveModel() string {
	if tc.llmModel != "" {
		return tc.llmModel
	}
	return tc.llmSpec.DefaultModel
}

// launchTurnLoop 启动轮次循环并纳入 Stop 的收口等待（收尾写库完成后再停数据服务）。
// 关停开始后拒绝新建（否则 Add 与 Wait 并发 → 轮次可能逃过收口等待）。
func (s *Server) launchTurnLoop(tc *turnCtx) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.turnWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.turnWG.Done()
		tc.loop()
	}()
}

// subTurnNoAutoContinue 判定子轮次时是否**强制关闭自动续写**（A4-P4a）：
// 子轮次（父链非空 / 子会话 / 干活子会话）不做自动续写（活动会话恒为主会话 / 群聊窗口），
// 也不计入 AutoContinueMax。
// 子聊天（`sub_chat`）保留 usr 配置（其窗口可成为活动会话，行为与生产一致）。
func subTurnNoAutoContinue(req StartReq, sc turnScenario) bool {
	if len(req.Parents) > 0 {
		return true
	}
	switch sc.kind {
	case facade.SessionKindSubSession, facade.SessionKindWorkSession:
		return true
	}
	return false
}

// turnScenario 是「本轮场景 + agent」解析 + 系统提示词构造的产物（新建轮与恢复轮**共用同一构造**，
// 见 resolveTurnScenario）。
type turnScenario struct {
	// sysPrompt 是拼好并替换占位符后的系统提示词（空 = 不注入）。
	sysPrompt string
	// level 是场景级别（app|user|project|prjusr；工具白名单级别矩阵过滤用）。
	level string
	// agentDef 是本轮生效 agent 定义（nil = 无场景 / 无 agent）。
	agentDef *scenarioAgent
	// kind / lifecycle 是**会话行**的 kind 与 lifecycle（随固定参数同一次读取带回；单聊方案 §3.7）。
	// 用途 = 子聊天生命周期回写（`ready → chatting`，见 newTurnCtx / reopenSubChatOnNewTurn）——
	// 复用同一次会话行读取，不额外查询。
	kind      string
	lifecycle string
}

// turnCfg 是本轮**一次性**读到的配置快照（LLM-P4「单轮配置读收敛」）。
//
// 原实现一轮内至少读 5 次配置：`loadUserConfig`（provider/超时）、`prjConfigValues`（压缩触发阈值）、
// `replaceToolchain` → `readUserConfig` + `readPrjConfigList`（占位符取值）、`resolveAgentLLMName`
// → `UserConfigGet`（defaultLLM）。现收敛为 **2 次**：usr 对象 1 次 + prj 平铺表 1 次，其余全部
// 从本快照派生（读序/合成规则不变：usr = UserConfigGet，prj = ConfigKVList(prj-config)）。
type turnCfg struct {
	usr     map[string]any    // usr 配置对象（失败 → nil，语义同改前「读失败按未配置处理」）
	prjList map[string]string // prj 平铺表（prj + prjusr 合并；失败 → nil）
}

// resolveTurnScenarioCfg 同 resolveTurnScenario，但 `{{toolchain.*}}` 取值用**本轮已读**配置
// （LLM-P4：单轮不再为占位符额外读 usr / prj）。`{{path.*}}` 仍按需解析（四种根，非配置读）。
func (s *Server) resolveTurnScenarioCfg(instanceID, sessionID, scenarioID, agent string, cfg turnCfg) turnScenario {
	return s.resolveTurnScenarioWith(instanceID, sessionID, scenarioID, agent, func(text string) string {
		return replaceToolchainFrom(cfg.usr, cfg.prjList, text)
	})
}

// resolveTurnScenario 读场景（AG-1 / AG-2 · 25 §3，每轮读一次 = 配置热生效，AG-C5，不缓存）→
// 解析本轮生效 agent 定义 → 拼系统提示词（全局 + 目录 + 场景 + agent + **会话注入**五层，按序
// 拼接、空层跳过、占位符整段替换）。
//
// 参数优先级（单聊方案 §3.3 / §4：**会话固定参数 > 请求参数**，SUBCHAT-2 阶段 A）：优先取
// **会话行落库的固定参数**（`agent` / `scenario_id`，仅子聊天有），其次才取请求参数。
//
// **新建轮（newTurnCtx）与恢复轮（recoverTurnCtx）同口径**：二者共用本构造 —— 恢复轮虽无
// scenarioID / agent 入参（未持久化在请求里），仍按上方优先级**从会话行取回**固定参数，
// 故重启后人格不丢（不再退化为"仅全局层 + 目录层"）。**第五层天然覆盖两条路径**：判定点只有
// 这一处组装点。
func (s *Server) resolveTurnScenario(instanceID, sessionID, scenarioID, agent string) turnScenario {
	return s.resolveTurnScenarioWith(instanceID, sessionID, scenarioID, agent, nil)
}

// resolveTurnScenarioWith 是 resolveTurnScenario 的实现：`toolchainFn` 为
// `{{toolchain.*}}` 的替换函数（nil = 按需读库，旧行为；本轮已有配置快照时传入纯函数版本）。
func (s *Server) resolveTurnScenarioWith(instanceID, sessionID, scenarioID, agent string, toolchainFn func(string) string) turnScenario {
	// 会话固定参数（会话行 kind / scenario_id / agent / lifecycle + 群聊 目标/剧本/收敛；见 sessionRow）。
	sess := s.sessionRow(instanceID, sessionID)
	if sess.ScenarioID != "" {
		scenarioID = sess.ScenarioID
	}
	if sess.Agent != "" {
		agent = sess.Agent
	}
	desc, level, agents := s.loadScenario(instanceID, scenarioID)
	// 本轮生效的 agent 定义：子轮次（agent 非空）= 被委派 agent —— 按**统一判据**
	// （resolveAgentDef：instance 级场景内同名 agent 优先，未命中回落 global 级 = app 级场景内的
	// 内置 agent）解析，与 llm_run 的委派判定 agentDelegable 同一来源；顶层轮次 = 主 agent
	// （AG-2，只取 llmRef / tools）。**agent 层提示词**：顶层 = 主 agent 的 prompt（主 agent =
	// `main.agent.md`，25 §3「agent 层」）；子轮次 = 被委派 agent 的 persona（childAgentSystem）。
	agentDef := mainScenarioAgent(agents)
	agentDomain := AgentDef{}
	if agent != "" {
		agentDef, agentDomain = s.resolveAgentDef(scenarioID, agents, agent)
	}
	agentLayer := ""
	if agent != "" {
		agentPrompt, delegateCond := "", ""
		if agentDef != nil {
			agentPrompt, delegateCond = agentDef.Prompt, agentDef.DelegateCond
		} else {
			agentPrompt = agentDomain.Content
		}
		agentLayer = childAgentSystem(agent, agentPrompt, delegateCond)
	} else if agentDef != nil {
		agentLayer = agentDef.Prompt
	}
	// 全局层身份名（25 §3 / 用户口径 2026-09-26）：当前 agent 的**人可读裸名**（顶层 = 场景主
	// agent；子轮次 = 被委派 agent）；通用模式（无场景 / 解析不到名）→ defaultAgentName（肥猫）。
	agentName := defaultAgentName
	if n := currentAgentName(agentDef, agentDomain); n != "" {
		agentName = n
	}
	// 系统提示词**按序拼接**（25 §3）：全局层（身份 / 运行环境，代码写死）→ 目录层（四级数据根 +
	// capability 子目录 + DSL env 用法）→ 场景层（scenario.description + 成员段）→ agent 层 →
	// **会话注入层**（第五层，仅子聊天会话非空；单聊方案 §3.3 / D37，代码内建）。
	// 空层跳过；`{{toolchain.*}}` / `{{path.*}}` 占位符对**合成后的整段**替换（覆盖任一层）。
	sysPrompt := systemPromptLayers(s.globalLayerPrompt(agentName), systemDirectoryLayer(), scenarioLayer(scenarioID, desc, agents), agentLayer, s.chatInjectionLayer(instanceID, sess))
	if sysPrompt != "" {
		if toolchainFn != nil {
			sysPrompt = toolchainFn(sysPrompt)
		} else {
			sysPrompt = s.replaceToolchain(instanceID, sysPrompt)
		}
		sysPrompt = s.replacePaths(instanceID, sysPrompt)
	}
	return turnScenario{
		sysPrompt: sysPrompt, level: level, agentDef: agentDef,
		kind: sess.Kind, lifecycle: sess.Lifecycle,
	}
}

// ── 系统提示词分层（25 §3）──────────────────────────────────────────────
//
// 按序拼接：全局层（身份 / 运行环境）→ 目录层（四级数据根 + capability 子目录 + DSL env 用法）→
// 场景层（scenario.description + 团队成员段）→ agent 层（当前 agent 的 prompt，主 agent =
// main.agent.md）。目录层**不受场景门控**；无场景（= 通用模式）注入全局层 + 目录层。
// `memoryGuide` / `assetGuide` 是**两条功能指引**、与上述层不是一回事 → 仍在 msgs() 独立注入。

// defaultAgentName = 通用模式（无场景）的默认身份名（用户口径 2026-09-26）。
const defaultAgentName = "肥猫"

// systemDirectoryDocKind 是目录层内容的出厂 system 文档 kind
// （= `capability/system/system-directory.md`，见 src/initdata/capability/system/）。
const systemDirectoryDocKind = "system-directory"

// systemDirectoryLayer 构造系统提示词的**目录层**：四级数据根（app/user/project/prjusr）与
// `{{path.*}}` 占位符含义、每级 `capability/` 子目录用途、DSL 只读 env（`CHONKPILOT_*`）用法。
// 内容 = 出厂文件 `capability/system/system-directory.md`（经 data 门面读 embed 内置回落，
// 见 OP-10）；每轮组装时读取（不入快照），缺失 → ""（该层跳过）。文中 `{{path.*}}` 由
// replacePaths 在**整段拼接后**替换为当前实例的真实绝对路径。
func systemDirectoryLayer() string {
	return strings.TrimSpace(data.SystemDoc(systemDirectoryDocKind))
}

// globalLayerPrompt 构造系统提示词的**全局层**（身份 / 运行环境）——按 25 §3「代码写死」（不落
// 文件、不 embed、不可配置）。
//
// 文案模板（用户 2026-09-26 正式口径）：`你是 {agentName}，一个全能智能体。你运行在 {env} 中。`
//   - agentName = 当前 agent 的**人可读裸名**（见 currentAgentName）；通用模式（无场景）= 肥猫；
//   - env = 运行环境，取**代码可确定的客观信息**：运行形态（Form，61 §4.6）+ 平台（runtime.GOOS）。
func (s *Server) globalLayerPrompt(agentName string) string {
	return "你是 " + agentName + "，一个全能智能体。你运行在 " + s.runEnv() + " 中。"
}

// currentAgentName 取本轮「当前 agent」的**人可读裸名**——**不带** `<场景id>/` 前缀：该前缀是
// LLM **委派引用**的消歧口径（见 scenarioLayer / membersSegment），而全局层是「我是谁」的身份
// 文案、面向人可读，故此处用裸名（与注入面/委派面的引用格式**不冲突**：后者仍带前缀）。
//   - instance 级（当前场景内 agent）→ scenarioAgent.Name；
//   - global 级（app 级场景内置 agent）→ AgentDef.Name；
//   - 皆空（无场景 / 未解析到）→ ""（调用方回落 defaultAgentName）。
func currentAgentName(a *scenarioAgent, d AgentDef) string {
	if a != nil {
		if n := strings.TrimSpace(a.Name); n != "" {
			return n
		}
	}
	return strings.TrimSpace(d.Name)
}

// runEnv 返回全局层的**运行环境**文案（客观可确定：运行形态 + 平台）。
func (s *Server) runEnv() string {
	client := "桌面客户端"
	switch s.Form() {
	case FormGui:
		client = "GUI 客户端"
	case FormBrowser:
		client = "浏览器端"
	}
	return "ChonkPilot " + client + "（" + platformName() + "）"
}

// platformName 返回当前平台的人可读名（runtime.GOOS 映射；未知则原样返回）。
func platformName() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	default:
		return runtime.GOOS
	}
}

// scenarioLayer 拼接系统提示词的**场景层**（25 §3）：`scenario.description`（"我们是一个团队…"）
// + **代码按场景 agents 自动拼接的成员段**（每条 = 名字 + 角色标签 + 描述）。两者皆空 → ""
// （调用方跳过该层；无场景 / 未选场景时 desc 与 agents 均为空 → 不注入场景层）。
//
// 命名与唯一性（2026-09-26）：成员名统一带**场景前缀**（`<场景id>/<agent名>`，scenarioID 空则裸名），
// 与 llm_run 委派引用 / agentDelegable / 子轮 system 读取**同一口径**（agent 允许跨场景重名，前缀消歧）。
func scenarioLayer(scenarioID, description string, agents []scenarioAgent) string {
	var b strings.Builder
	if d := strings.TrimSpace(description); d != "" {
		b.WriteString("【场景】" + d)
	}
	if members := membersSegment(scenarioID, agents); members != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("【团队成员】\n" + members)
	}
	return b.String()
}

// membersSegment 生成场景团队成员段（每行 = 名字 + 角色标签 + 描述；三者皆空的名目跳过）。
// 名字带场景前缀（`<场景id>/<agent名>`）——LLM 据此以该名委派（见 resolveAgentDef / agentDelegable）。
func membersSegment(scenarioID string, agents []scenarioAgent) string {
	lines := make([]string, 0, len(agents))
	for _, a := range agents {
		name, role, desc := strings.TrimSpace(a.Name), strings.TrimSpace(a.RoleTag), strings.TrimSpace(a.Description)
		if name == "" && role == "" && desc == "" {
			continue
		}
		if name != "" && scenarioID != "" {
			name = scenarioID + "/" + name
		}
		line := "- " + name
		if role != "" {
			line += "（" + role + "）"
		}
		if desc != "" {
			line += "：" + desc
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// systemPromptLayers 按 全局层 → 目录层 → 场景层 → agent 层 → 会话注入层 顺序拼接为一条 system
// 文本（空层跳过；非空层之间以空行分隔）。全空 → ""（调用方不注入 system）。
func systemPromptLayers(layers ...string) string {
	parts := make([]string, 0, len(layers))
	for _, p := range layers {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ── 会话注入层（第五层，单聊方案 §3.3 / D37；SUBCHAT-2 阶段 A）──────────
//
// 承载「子聊天」专属指令（本阶段 = 收口协议骨架：完成时调用 subchat_finish 自报）。约定：
//   - **判定依据 = 会话行 `kind`**（确定的事实，不依赖模型发挥 / 场景配置 / 工具入参）；
//   - **文本必须代码内建**（放到外部即可改、被改错就失去意义 → 改文案走代码评审）；
//   - **所有子聊天（sub_chat / group_chat）统一一套**，不按 purpose / agent 分化；
//   - 群聊在此基础上另加"参与者名单 + 角色"（见群聊方案 §8 · D43，后续阶段）。

// subChatLayerText 是会话注入层正文（代码内建常量；工具入参细节留待工具契约落地时与
// `src/initdata/capability/tools/**` 对齐，此处只写协议骨架）。
const subChatLayerText = `[子聊天协议]
你当前在一个独立的「子聊天」会话中，与用户进行一段有明确目标的讨论。
当本次讨论的目标已经达成、你认为可以收尾时，调用 subchat_finish 工具自报完成（这只是"你建议结束"，是否结束由用户决定）。
你不必等待用户催促：达成目标即可自报；用户也可随时结束本次子聊天。`

// subChatInjectionLayer 按会话 `kind` 返回会话注入层文本（非子聊天 → "" = 不注入该层）。
func subChatInjectionLayer(kind string) string {
	if !isSubChatKind(kind) {
		return ""
	}
	return subChatLayerText
}

// chatInjectionLayer 返回会话注入层（第五层）文本（非子聊天体系 → "" = 不注入该层）：
//   - `sub_chat`（单聊）→ 收口协议骨架（既有行为逐字节不变）；
//   - `group_chat`（群聊本体）/ `work_session`（参与者的干活子会话）→ **群聊注入层**（群聊方案
//     §18.2 / D43 / D51 / D52）：参与者名单 + 各自角色 + 本次目标 + 剧本 + 收敛/退出条件
//     （`work_session` 取其**父群聊会话**的注入内容）+ 推进规则 + 收口协议；**每轮注入给全体**。
//
// 文本**代码内建**（沿用单聊第五层"必须代码内建"的口径）：放到外部即可被改、被改错就失去意义。
func (s *Server) chatInjectionLayer(instanceID string, sess facade.Session) string {
	switch sess.Kind {
	case facade.SessionKindSubChat:
		return subChatLayerText
	case facade.SessionKindGroupChat:
		return s.groupChatInjectionLayer(instanceID, sess)
	case facade.SessionKindWorkSession:
		// 干活子会话：注入内容取自**父群聊会话**（名单 + 目标 + 剧本 + 收敛条件）。
		return s.groupChatInjectionLayer(instanceID, s.sessionRow(instanceID, sess.ParentID))
	default:
		return ""
	}
}

// groupChatInjectionLayer 构造**群聊注入层**文本（`group` = 群聊会话行）。
// `group.Kind != group_chat`（父会话取不到 / 类型不符）→ ""（不注入，保守）。
func (s *Server) groupChatInjectionLayer(instanceID string, group facade.Session) string {
	if group.Kind != facade.SessionKindGroupChat {
		return ""
	}
	var b strings.Builder
	b.WriteString(groupChatProtocolText)
	if roster := s.groupRosterSegment(instanceID, group.ID); roster != "" {
		b.WriteString("\n【参与者与职责】\n" + roster)
	}
	if g := strings.TrimSpace(group.Goal); g != "" {
		b.WriteString("\n【本次目标】\n" + g)
	}
	if p := strings.TrimSpace(group.Playbook); p != "" {
		b.WriteString("\n【剧本 / 推进规则】\n" + p)
	}
	if c := strings.TrimSpace(group.Convergence); c != "" {
		b.WriteString("\n【收敛 / 退出条件】\n" + c)
	}
	mainAgent := strings.TrimSpace(group.Agent)
	b.WriteString("\n" + groupChatReplyRules(mainAgent))
	// 收口协议（与单聊共用一套的既有文本；群聊里主 agent 的收敛由「已收敛」标记承担）。
	b.WriteString("\n\n" + subChatLayerText)
	return b.String()
}

// groupRosterSegment 生成群聊参与者名单段（每行 `- <agent>：<role>`；顺序 = 名单固定顺序 D3）。
// 读不到 → ""（`groupChatInjectionLayer` 跳过该段）。
func (s *Server) groupRosterSegment(instanceID, groupID string) string {
	if s == nil || s.cfg == nil || groupID == "" {
		return ""
	}
	res, err := s.cfg.GroupParticipantsLoad(facade.GroupParticipantsLoadRequest{
		InstanceID: instanceID, SessionID: groupID, Scope: s.cfgScope(instanceID),
	})
	if err != nil {
		logf("[chonkpilot-server] groupRosterSegment(%s): %v\n", groupID, err)
		return ""
	}
	lines := make([]string, 0, len(res.List))
	for _, p := range res.List {
		line := "- " + p.Agent
		if r := strings.TrimSpace(p.Role); r != "" {
			line += "：" + r
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// groupChatProtocolText 是群聊注入层的协议头（代码内建）。
const groupChatProtocolText = `[群聊协议]
你正在参与一个多智能体「群聊」（展示板：只有结论会上屏；你的完整思考与工具过程留在你自己的会话里）。`

// groupChatReplyRules 生成群聊「本轮该怎么回应」的推进规则说明（代码内建；`mainAgent` 空 = 不点主 agent 名）。
// 机读约定（**可机读**，供调度器判定）：
//   - **无关**：回复的**首个非空行**恰为「无关」→ 判「无关」（不上屏、不进入下一轮）；
//   - **收敛**：主 agent 回复中**单独一行**为「【已收敛】」→ 判目标达成（点亮「可以结束了」）。
func groupChatReplyRules(mainAgent string) string {
	var b strings.Builder
	b.WriteString(`【本轮该怎么回应】
- 你被叫到时，先判断本轮群聊发言是否与你**相关**：
    · **无关** → 只回复「无关」（首个非空行恰为这两个字）——不会上屏，也不会进入下一轮；
    · **相关** → 直接给出你的**结论**（有文件产物请在结论文本里带上文件路径）。
- 用你回复的**最后一行**写 @ 名单，决定下一个叫谁：@某人（可多个，如 @A @B）/ @全体 / 不写 @ = 全体。
- 收敛要有耐心：判定收敛前先看「有没有实质推进」，不得草率收敛。`)
	if a := strings.TrimSpace(mainAgent); a != "" {
		b.WriteString("\n- 主 agent（" + a + "）负责兜底与判定收敛：判目标达成时，在你回复里**单独一行**写「【已收敛】」。")
	}
	return b.String()
}

// isSubChatKind 判定会话类型是否属「子聊天」体系（`sub_chat` / `group_chat`）——与数据层
// `session.isSubChatKind` 同一口径（此处不依赖数据层内部包，故按 facade 常量比对）。
func isSubChatKind(kind string) bool {
	return kind == facade.SessionKindSubChat || kind == facade.SessionKindGroupChat
}

// sessionRow 读会话行（单聊方案 §3.2 / §3.3 / §3.7）：返回 kind / lifecycle / scenario_id / agent
// 以及群聊的 goal / playbook / convergence（SUBCHAT-3 阶段 F）。lifecycle 供子聊天生命周期回写
// （ready→chatting）复用同一次读取。
// 读失败 / 会话不存在 / 无数据门面 → 空 Session（按"普通会话"处理，保守不改既有行为）。
// kind 已经由数据层读侧归一（行缺 kind 且 parent_id 非空 ⇒ sub_session，见 wire.SessionFromWire）。
func (s *Server) sessionRow(instanceID, sessionID string) facade.Session {
	if s == nil || s.cfg == nil || sessionID == "" {
		return facade.Session{}
	}
	scope := s.scopeForSession(instanceID, sessionID)
	resp, err := s.cfg.SessionGet(facade.SessionGetRequest{
		InstanceID: instanceID, SessionID: sessionID, Scope: scope,
		DialogID: s.ensureDialogIndex(instanceID, sessionID, scope), // 一树一库：会话行在对话库内（备忘缺失时就地预热）
	})
	if err != nil {
		logf("[chonkpilot-server] sessionRow(%s): %v\n", sessionID, err)
		return facade.Session{}
	}
	if !resp.Found {
		return facade.Session{}
	}
	return resp.Session
}

// resolveThinkEffort 解析本轮的思考参数（→ ChatOptions.Think/Effort → reasoning_effort）。
// P1-1 修正「前端恒发 effort 导致 thinking=off 被短路」：后端以 provider 配置为准，并保留
// 请求体 think 的显式关闭语义。规则：
//  1. 请求体 think=off（用户当轮关闭，前端 ChatPanel/MessageList 恒发 on/off）→ 不发送；
//  2. provider 记录含 thinking：false → 不发送；true → reasoning_effort=reasoningEffort（缺省 high）；
//  3. 未命中 provider / 记录无 thinking 键 → 按请求体：think=on → effort（缺省 high）；
//     其它取值原样透传（兼容非 on/off 的调用方，保持旧行为）。
func resolveThinkEffort(pcfg *llmProviderCfg, req StartReq) (think, effort string) {
	if req.Think == "off" {
		return "", ""
	}
	if pcfg != nil && pcfg.Thinking != nil {
		if !*pcfg.Thinking {
			return "", ""
		}
		return "", effortOrDefault(pcfg.ReasoningEffort)
	}
	if req.Think == "on" {
		return "", effortOrDefault(req.Effort)
	}
	return req.Think, req.Effort
}

// effortOrDefault 思考力度缺省 high（thinking 开启但未配置 reasoningEffort 时生效）。
func effortOrDefault(v string) string {
	if strings.TrimSpace(v) == "" {
		return "high"
	}
	return v
}

// taskNodeBase 计算任务节点的树归属（turn.go / domainmcp.go 建节点共用）：
//   - 主会话（parents 空）→ (本会话, "")：顶层节点，行为不变；
//   - 子会话（llm_run 的 LLM 步骤经 runChildTurn 派生的子 turn，parents 非空）→
//     (顶层会话, 该子会话对应 kind=llm 节点的 TaskID)：子会话内产生的工具/任务节点
//     挂到该 llm 节点之下，避免恒为顶层（任务树偏平）。
//
// 顶层会话 = parents[0]（runChildTurn 逐级追加父会话链，首项恒为最顶层主会话）。
// 时序：jobdsl.llmAction 先建 llm 节点（SessionID=子会话）再 runChildTurn 进子会话执行，
// 故子会话内建工具节点时父 llm 节点必已存在；异常窗口（查不到父，如手工驱动的子会话）
// 退化为空 parent_id（顶层）。
func (s *Server) taskNodeBase(tc *turnCtx) (topSession, parentID string) {
	if len(tc.req.Parents) == 0 {
		return tc.req.Session, ""
	}
	topSession = tc.req.Parents[0]
	if parent := s.tasks.latestLLMSessionNode(tc.req.InstanceID, topSession, tc.req.Session); parent != nil {
		parentID = parent.TaskID
	}
	return topSession, parentID
}

// InstanceID / SessionID / TurnID 是只读身份访问器；取值与 req.* 同源，不引入任何状态。
func (tc *turnCtx) InstanceID() string { return tc.req.InstanceID }

func (tc *turnCtx) SessionID() string { return tc.req.Session }

func (tc *turnCtx) TurnID() string { return tc.req.Turn }

// Close 终止轮次（幂等）：取消 + 关 done。生命周期闸门由 `session/runner.Lifecycle` 持有
// （TURNRUN-1 批次 5），本方法仅为既有调用点的适配入口。
// 快照由唯一终态路径（server.finish → llm-complete）写，此处不再写。
func (tc *turnCtx) Close() { tc.life.Close() }

// Done 返回轮次关闭信号（未构造生命周期 → nil 通道，永不关闭）。
func (tc *turnCtx) Done() <-chan struct{} { return tc.life.Done() }

// FeedText 用户消息进入会话（触发 LLM 一轮；kind=text 标记用户提问）。
func (tc *turnCtx) FeedText(content string) {
	tc.feed(ChatMsg{Role: "user", Kind: "text", Content: content})
}

// FeedContinue 同轮次继续：注入一条 Kind=continue 的 user 消息（非新轮边界，落库保留；
// 内容缺省用 assembleContinueText）。与 S6 自动续写注入同口径。
func (tc *turnCtx) FeedContinue(content string) {
	if strings.TrimSpace(content) == "" {
		content = assembleContinueText
	}
	tc.feed(ChatMsg{Role: "user", Kind: assembleContinueKind, Content: content})
}

// FeedResume 恢复续轮（resume ≠ continue，2026-12-01）：注入一条 Kind=resume 的 user 消息
// （非新轮边界，落库保留，UI 不当作真实提问）。用于「异常中断（断网/强制退出）→ 恢复」：
// 预演已重跑只读工具 / 把非只读中断改写为可重试结果，随后由本消息驱动 LLM 续跑同一 turn。
func (tc *turnCtx) FeedResume(content string) {
	if strings.TrimSpace(content) == "" {
		content = assembleResumeText
	}
	tc.feed(ChatMsg{Role: "user", Kind: assembleResumeKind, Content: content})
}

// FeedNotify 异步工具通知进入会话（text-notify；kind=notify 供压缩排除，不当作用户提问）。
func (tc *turnCtx) FeedNotify(content string) {
	tc.feed(ChatMsg{Role: "user", Kind: "notify", Content: "[工具通知] " + content})
}

// FeedToolResult 工具/ask 结果喂回 LLM 循环（type=tool-result；落库 status=completed）。
func (tc *turnCtx) FeedToolResult(toolCallID, content string) {
	tc.FeedToolResultStatus(toolCallID, content, "completed")
}

// FeedToolResultStatus 同 FeedToolResult，显式指定 tool_call_status（failed/cancelled/...）：
// 先落一条 role=tool（call+result）再喂回循环续轮（保证结果落库且只出现一次）。
func (tc *turnCtx) FeedToolResultStatus(toolCallID, content, status string) {
	tc.persistToolResult(toolCallID, content, status, nil)
	tc.feed(ChatMsg{Role: "tool", ToolCallID: toolCallID, Content: content})
}

// Kick 请求 loop 以**库内既有上下文**跑一次 LLM 循环（无新输入、不重复落库）——子聊天首轮
// 专用（SUBCHAT-2 阶段 B-2）：交接内容已由 subchat_open handler 同步落库，msgs() 从库带回。
// 非阻塞（缓冲 1，重复请求合并为一次）；loop 已关（done）→ 丢弃。直接构造的 turnCtx（测试）
// 无 kick 通道 → no-op。
func (tc *turnCtx) Kick() {
	if tc.kick == nil {
		return
	}
	select {
	case tc.kick <- struct{}{}:
	default:
	}
}

// feedDroppable 判定该消息在输入队列满时可否丢弃：仅「工具通知」（Role=user、Kind=notify，
// 非必需）可丢；tool 结果与「继续」（Kind=continue）及用户文本承载 LLM 必需的续轮输入，不可丢。
func feedDroppable(msg ChatMsg) bool {
	return msg.Role == "user" && msg.Kind == "notify"
}

func (tc *turnCtx) feed(msg ChatMsg) {
	if tc.in == nil {
		return
	}
	select {
	case <-tc.Done():
		return
	default:
	}
	n := tc.in.Len()
	if n >= turnInputHighWater {
		logf("[chonkpilot-server] turn %s 输入队列高水位：%d 条（role=%s kind=%s）\n",
			tc.req.Turn, n, msg.Role, msg.Kind)
	}
	// 软上限只作用于「工具通知」（非必需）；tool 结果 / 用户文本 / 「继续」承载续轮必需输入，
	// 永不丢弃（队列按需增长，Len 可见）。
	if feedDroppable(msg) && n >= turnInputSoftCap {
		logf("[chonkpilot-server] turn %s 输入队列达软上限，丢弃 role=%s kind=%s 通知消息\n",
			tc.req.Turn, msg.Role, msg.Kind)
		return
	}
	tc.in.Push(msg)
}

// outstandingToolNames 返回本 turn **全部帧**当前在飞 / 待派发的工具名（去重、排序）。
//
// 只读快照（`session-running-list` 展示用）：Pending（转异步挂起）按 toolCallID 取值，
// Inflight 直接是 callID；名字来自派发时登记的 toolCallMeta。调用方不得在此持 s.mu
// （本方法取 tc.mu；与 registerPending 的「先 tc.mu 后 s.mu」保持同向，避免锁序反转）。
func (tc *turnCtx) outstandingToolNames() []string {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	names := map[string]struct{}{}
	add := func(callID string) {
		if name := tc.toolCallMeta[callID].name; name != "" {
			names[name] = struct{}{}
		}
	}
	tc.frames.EachPending(func(_ string, p pendingTool) { add(p.toolCallID) })
	tc.frames.EachInflight(func(callID string, _ time.Time) { add(callID) })
	if len(names) == 0 {
		return nil
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// loop 调度循环 = 唯一执行路径（A4-P4b）：一轮完整 turn（首个输入等待 → LLM step →
// 工具循环 → 中途插话 → 异步回执续轮 → 自动续写 → 终态）由 `runAgentLoop` 执行；
// 终态仍由 `server.finish` 唯一收口（运行时不发 `turn_complete`，避免二次终态）。
func (tc *turnCtx) loop() {
	defer func() {
		// 清理只作用于仍指向本 turnCtx 的登记：tool-retry 死 turn 恢复会沿用原 {session, turn}
		// 重建新 turnCtx（同键换实例），旧 loop 收尾不得误删新轮次的登记（进程重启后无旧 loop；
		// 超时回收 → 立即重试的场景需此守卫）。
		tc.server.mu.Lock()
		// 运行态键 = instKey(instance, id)（缺口 5：按 instance 分桶）；清理只作用于仍指向
		// 本 turnCtx 的登记，不误删其他 instance / 新轮次的登记。
		key := tc.server.runKey(tc.req.InstanceID, tc.req.Turn)
		// 轮次关闭 → 摘除本轮 pending 的 task_id 运行态索引（不再有等待任务）。**无条件**执行：
		// 仅删仍指向本 turnCtx 的项（同键换实例时，旧 tc 的陈旧索引也须清掉，避免 taskTurnFor
		// 命中已关闭的旧 tc 而漏续轮）。
		tc.server.forgetPendingTaskIndexLocked(tc)
		if tc.server.turns[key] == tc {
			delete(tc.server.turns, key)
			if tc.server.busy[tc.server.runKey(tc.req.InstanceID, tc.req.Session)] == tc.req.Turn {
				delete(tc.server.busy, tc.server.runKey(tc.req.InstanceID, tc.req.Session))
			}
			delete(tc.server.continuePending, key)
			// AskUser S4：轮次**正常结束不摘除** ask 登记 —— 非阻塞提问允许本轮先收尾，
			// 用户稍后作答时经批次投递（同轮插入或新轮）。显式取消在 onLLMCancel 中清理，
			// 实例退出由 exitInstance 清理。
		}
		tc.server.mu.Unlock()
		// §5.3 轮末冲刷兜底：finish 的冲刷 goroutine 可能在 busy 尚未摘除时先跑到（Done 先于
		// defer 的 busy 清理关闭）→ 由这里在 busy 已释放后再触发一次（幂等：队列空即 no-op）。
		go tc.server.flushNoticeQueue(tc.req.InstanceID, tc.req.Session, false)
		// 空闲自动结束 → **只释放该 dialog** 的运行态归属（SCOPE-1 第二条释放路径：turn 结束
		// ∧ inbox 无 pending ∧ 无 async task）。放在 busy 已摘除之后、tc.Close 之前；仍有排队
		// 输入 / 异步任务 → 归属保留（不释放）。
		tc.server.releaseOwnerIfIdle(tc.req.InstanceID, tc.req.Session)
		// 轮次已彻底摘除（busy 已释放）后，若仍有 pending inbox（含 finish 的消费 goroutine
		// 与 append 交错时漏掉的项），补发一次消费；consumeNextTurn 幂等（无项即 no-op）。
		// 错误终态已决定丢弃 LLM 排队项（discardNextRun）→ 不在此兜底起轮。
		if !tc.discardNextRun.Load() && tc.server.inboxHasPending(tc.req.InstanceID, tc.req.Session) {
			go tc.server.consumeNextTurn(tc.req.InstanceID, tc.req.Session)
		}
		tc.Close()
	}()
	tc.runAgentLoop()
}

// registerPending 登记「转异步挂起」（task_id → 发起信息）并同步 task_id → 本 turn 运行态索引
// （onGatewayTaskDone 定位用）。两步各自加锁（不嵌套 tc.mu 与 s.mu，避免与 onGatewayTaskDone 的
// 锁定序冲突）；即使两者之间被回执插入，onGatewayTaskDone 的索引未命中会回退全表扫描命中 pending
// → 不漏续轮。
func (tc *turnCtx) registerPending(taskID, toolCallID string) {
	tc.mu.Lock()
	tc.frames.CurrentPending()[taskID] = pendingTool{toolCallID: toolCallID, movedAt: time.Now().UTC().Format(time.RFC3339)}
	tc.mu.Unlock()
	tc.server.mu.Lock()
	if tc.server.taskTurnIndex != nil {
		tc.server.taskTurnIndex[tc.server.runKey(tc.req.InstanceID, taskID)] = tc
	}
	tc.server.mu.Unlock()
}

// markInflight 登记一个已派发、结果异步回喂的 tool_call（ask_user / llm_run 子作业），
// 并记录派发时刻（帧归属判定用）。
func (tc *turnCtx) markInflight(toolCallID string) {
	if toolCallID == "" {
		return
	}
	tc.mu.Lock()
	tc.frames.CurrentInflight()[toolCallID] = time.Now()
	tc.mu.Unlock()
}

// clearInflight 摘除一个在飞 ask/子作业登记（工具结果被 loop 消费时调用；未知 id 幂等无操作）。
// 返回登记所属帧（nil = 主帧 or 未登记）。
func (tc *turnCtx) clearInflight(toolCallID string) *sessionrunner.Frame[pendingTool] {
	if toolCallID == "" {
		return nil
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.frames.ClearInflight(toolCallID)
}

// ── 帧栈（TURNRUN-1 批次 5 起由 session/runner.Frames 持有；本文件只做取值适配）────

// insertable 报告当前帧是否处于可插入相位（`toolPending` / `awaitJoin`）：本帧有在飞工具。
//
// 流式输出期本帧 pending/inflight 恒为空（工具尚未派发）→ 不可插入（S2：消息入 inbox）。
// 跨 goroutine 调用（llm-inbox-add 在总线派发线程），故经 tc.mu 读栈顶。
func (tc *turnCtx) insertable() bool {
	return sessioninbox.Insertable(tc.inboxPhase())
}

// inboxPhase 取一次相位快照（运行轮存在 + 当前帧是否有在飞工具），供
// `chonkpilot-session/inbox` 的纯策略判定使用。
func (tc *turnCtx) inboxPhase() sessioninbox.Phase {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return sessioninbox.Phase{
		TurnOpen:  true,
		FrameBusy: !tc.frames.OpenCurrent(),
	}
}

// pushInbox 非阻塞投递一条 insert 项给 loop（队列满 / 轮次已关 → false，调用方降级 next_turn）。
func (tc *turnCtx) pushInbox(item facade.InboxItem) bool {
	if tc.inboxCh == nil {
		return false
	}
	select {
	case tc.inboxCh <- item:
		return true
	case <-tc.Done():
		return false
	default:
		return false
	}
}

// handleAsyncDone 处理异步任务完成：落一条 role=tool 记录（call + async + result，一条记录承载
// 三段）→ 结果投递到 Chat.SubmitToolResult（与 ask 回执同形），由 runner 的轮内等待消费。
// 2026-09-18（用户决定）：结果取自保留的通知面 mcp-tasks-report（`result_summary` = 结果全文，
// 见 gateway reportTaskDone），**不再经 `tasks/result` 方法面**；落库后该记录即
// tool_result / 后续查询的读取源（message 表）。
func (tc *turnCtx) handleAsyncDone(m asyncDoneMsg) {
	tc.mu.Lock()
	pt, _, ok := tc.takePendingLocked(m.taskID)
	tc.mu.Unlock()
	// 消费回执 → 摘除 task_id 运行态索引（onGatewayTaskDone 定位用；仅当仍指向本 turn）。
	tc.server.forgetPendingTaskIndex(tc.req.InstanceID, m.taskID, tc)
	if !ok {
		// 未知 / 重复回执（task_id 未登记或已完成消费，B-02）：直接返回——不构造
		// ToolCallID 为空串的畸形 role=tool 消息、不续轮（否则污染上下文）。
		logf("[chonkpilot-server] onAsyncDone: 未登记的 task_id %q（重复回执？）→ 忽略\n", m.taskID)
		return
	}

	status := "completed"
	resultText := m.result
	switch m.state {
	case "done":
		// 结果 = 通知面携带的终态全文（与旧 tasks/result 取回的文本同源）。
	case "cancelled":
		status = "cancelled"
		resultText = "任务结束(" + m.state + ")" // 保持既有文案（该状态下通知面摘要为取消摘要）
	default:
		status = "failed"
		resultText = "任务结束(" + m.state + ")" // 保持既有文案（错误详情由任务节点承载）
	}
	// 转异步：async 段记录 task_id + 转后台时间（一条记录，完成时落库，避免同一结果两条）。
	tc.persistToolResult(pt.toolCallID, resultText, status, &persist.ToolAsyncContent{
		TaskID: m.taskID, MovedAt: pt.movedAt,
	})
	// 结果已被本轮取走 → 登记 consumed（§5.3：之后即使再收到完成回报/调用方离开，也不再发通知）。
	tc.server.markTaskResultConsumed(tc.req.InstanceID, m.taskID, pt.toolCallID)
	// 结果进入统一输入队列（与 ask 回执同形）→ Chat.SubmitToolResult。
	tc.pushRuntimeToolResult(pt.toolCallID, resultText, status != "completed")
	// 回执清空一个 pending → 若本帧仍有其他在飞项，则仍处于可插入相位；把待插意向立即投递
	// （事件驱动，不依赖轮询）。无待插项 / 已不可插入时 flush 内部会直接返回。
	tc.server.flushInsertIntents(tc)
}

// takePendingLocked 从各帧摘除一个 task_id 并返回其发起信息与所属帧（nil = 主帧）。
// 查找顺序 = 栈顶向栈底 → 主帧（同一 task_id 只会登记在一帧）。**须持 tc.mu**。
func (tc *turnCtx) takePendingLocked(taskID string) (pendingTool, *sessionrunner.Frame[pendingTool], bool) {
	return tc.frames.TakePending(taskID)
}

// llmTools 组装本轮回发给 LLM 的工具面（25 §4.3 白名单语义，T1 缺陷修正）：
//   - `agent.tools` **空（nil）** → 缺省下发面 = hot 集（`toolsForLLM`，含 meta 工具）；
//   - **非空** → 下发面 = **白名单里的工具（不论是否 hot）** —— 从**全量可见工具**（非 hot 过滤）
//     按暴露名取，修「白名单里的非 hot 工具被 hot 过滤吞掉（配了却永远传不到 LLM）」的既有缺陷。
//
// 名字口径 = LLM 工具面的**暴露名**（与 `toolAllowed` 同一名字空间）。
func (tc *turnCtx) llmTools() []ToolDef {
	if tc.allowedTools == nil {
		return tc.filterDeniedTools(tc.server.toolsForLLM(tc.req.InstanceID, tc.req.WorkDir))
	}
	out := make([]ToolDef, 0, len(tc.allowedTools))
	for _, t := range tc.server.visibleTools(tc.req.InstanceID, tc.req.WorkDir) {
		if toolNameIn(tc.allowedTools, t.Name) && !tc.toolDenied(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

// filterDeniedTools 从下发面剔除本轮**硬拒**工具（denyTools 空 → 原样返回，零拷贝）。
func (tc *turnCtx) filterDeniedTools(in []ToolDef) []ToolDef {
	if len(tc.denyTools) == 0 {
		return in
	}
	out := make([]ToolDef, 0, len(in))
	for _, t := range in {
		if !tc.toolDenied(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

// errToolDenied 标记「策略在派发前拒绝」（白名单/旁路加固）。
// 适配器据此把回执映射为内核 ToolDenied，而不是普通工具错误。
var errToolDenied = errors.New("tool_denied")

// toolDenied 判定该工具名是否被本轮**硬拒**（调用面收窄，见 turnCtx.denyTools）。名字口径 =
// LLM 工具面**暴露名**（= 原名）；空集 → 恒 false。
func (tc *turnCtx) toolDenied(name string) bool {
	if len(tc.denyTools) == 0 {
		return false
	}
	return toolNameIn(tc.denyTools, name)
}

// toolNameIn 判定工具名 name 是否命中名字集 set（白名单 / 硬拒集）。
// 网关暴露名 = 原名（61 §4.6），按**精确名字**匹配；不做任何前缀改写。
func toolNameIn(set map[string]struct{}, name string) bool {
	if len(set) == 0 {
		return false
	}
	_, ok := set[name]
	return ok
}

// toolAllowed 判定本轮是否允许调用该工具（AG-C4 白名单语义；**调用处硬拒** G-45 ③）：
// allowedTools 为空（agent 未配 tools / 配 `[]` / 解析不到名字）= **不限制**（全量放行）；
// 非空 = 仅白名单内。名字口径 = LLM 工具面的**暴露名**（与 llmTools 过滤同一名字空间）。
func (tc *turnCtx) toolAllowed(name string) bool {
	if tc.toolDenied(name) {
		return false // 硬拒（work_session 排除 subchat_finish 等）先于白名单判定
	}
	if tc.allowedTools == nil {
		return true
	}
	return toolNameIn(tc.allowedTools, name)
}

// filterWhitelistByLevel 按**场景级别的可用工具级别矩阵**过滤白名单（P4 2026-10-01，25 §4）：
// 保留**在场景级别可用集合内**（同级或更高级）**且在本实例可见工具面内**的名字；
// 越权（级别不在矩阵里）/ 不存在（不在可见工具面）的名字**静默剔除**（不报错、不中断）。
//
// 语义边界（不得影响既有行为）：
//   - 入参 raw 非 nil（调用方已判空白名单 = nil）→ 只做**收窄**，不回退"不限制"；
//   - 场景级别无法判定（scenarioLevel 空）→ **原样返回**（保守放行，不误剔除）；
//   - **可见工具缓存为空（冷缓存 / 未预热）→ 原样返回**（放行，见下）；
//   - 工具级别无法判定（第三方 / 无 _meta.server，LevelOfNode 空）→ **放行**（不误剔除）。
//
// 冷缓存退化放行（2026-10-01）：本函数以「本实例可见工具面」为收窄基准，但该工具面来自
// gateway `tools/list` 缓存（visibleTools → gc.ToolsFor）——**缓存未预热（空）时**若照旧按
// "只保留可见集内名字"处理，会把白名单里的**合法工具全部误剔**（冷启动 / 实例刚注册尚未刷新
// 时，本轮下发面反而比场景级别矩阵更窄）。故可见集为空 → 视为"无法判定可见面"→ 原样返回
// （退化为保守放行的纯级别判定，行为与"缓存不可用"一致，不误剔）。
//
// 矩阵单源 = persist.AgentToolLevels / LevelAllowed（= capfs；与前端 AGENT_LEVEL_MATRIX 逐字一致）。
func (s *Server) filterWhitelistByLevel(instance, scenarioLevel string, raw map[string]struct{}) map[string]struct{} {
	if scenarioLevel == "" {
		return raw
	}
	visible := s.visibleTools(instance)
	if len(visible) == 0 {
		return raw // 冷缓存（可见工具面空）→ 放行，不误剔
	}
	out := make(map[string]struct{}, len(raw))
	for _, t := range visible {
		if !toolNameIn(raw, t.Name) {
			continue
		}
		lvl := toolNodeLevel(t)
		if lvl != "" && !persist.LevelAllowed(scenarioLevel, lvl) {
			continue // 越权 → 静默剔除
		}
		out[t.Name] = struct{}{}
	}
	return out
}

// toolNodeLevel 取工具的 capability 级别（`_meta.server.node` → capfs.LevelOfNode）；
// 无 `_meta.server` / 无法判定 → ""（调用方放行）。
func toolNodeLevel(t ToolDef) string {
	srv, _ := t.Meta["server"].(map[string]any)
	node, _ := srv["node"].(string)
	return persist.LevelOfNode(node)
}

// dispatchToolCall 复刻生产「单个工具调用」的完整处理（策略 → running 落库 → 任务节点 →
// ask/异步/worker → 结果落库 → 任务终态）。
//
// ToolInvoker 端口直连本函数——逐字搬迁自原内联块，
// 文案 / 顺序 / 通知 / 任务节点字段 / `tasks.start|complete` / `taskTurnIndex` / `markInflight` /
// task·dsl 特判一律未改；异步/超时策略由 gateway 按界面 > md > 默认裁决。
//
// 2026-11-04：**不再在 turn 协调线程上执行 `gc.Call`**——同步 / 异步 / 裁决工具统一交
// `dispatchToolWorker`（独立 goroutine），本函数恒在毫秒级返回；结果经运行轮输入队列回喂。
//
// pending=true 表示结果将经回执异步到达（ask_user / 全部 gateway 工具），此时 toolMsg 为空、
// 本次调用不参与聚合回喂。err 非 nil = 该次调用在**派发前**已被拒绝（白名单 / 建节点失败），
// toolMsg 已含落库的失败文本；端口实现据此填 IsError。
func (tc *turnCtx) dispatchToolCall(call ToolCall) (toolMsg ChatMsg, pending bool, err error) {
	name := call.Name
	args := parseArgs(call.Arguments)
	// 该工具自身的 _meta（gateway tools/list 缓存，已预热；I-60）：随 tool-call 通知与
	// role=tool 消息落库推前端，使前端无需依赖一次性 mcp-tools-timeout 事件即可本地判断
	// 裁决项（manual→detach/cancel）。
	toolMeta := tc.server.gc.ToolMeta(name)
	notifyPayload := map[string]any{
		"tool_call_id": call.ID, "tool": name, "arguments": args,
	}
	// 调用展示名（gateway 注入的 `tool_call_display_name`）随 live 事件下发：chat 窗口
	// 工具卡标题与历史 `brief`（kernel.ToolBrief）同源，避免流式中显示工具名/参数、
	// 重载后才变成展示名。
	if display := strings.TrimSpace(str(args["tool_call_display_name"])); display != "" {
		notifyPayload["display_name"] = display
	}
	if len(toolMeta) > 0 {
		notifyPayload["_meta"] = toolMeta
	}
	tc.server.notify(tc, NotifyTypeToolCall, notifyPayload)

	// 网关暴露名 = 原名；canon 与 name 同值，仅作为「契约名」语义别名供分类/展示使用。
	canon := name

	// 白名单**调用处硬拒**（G-45 ③ / 42 §2 (165)）：下发面过滤（llmTools）挡不住模型幻觉
	// 调用未列工具 —— 此处按本轮 agent 的 `tools` 白名单在**调用处分发前**拒绝，不落 gateway
	// （不真正执行）；结果以失败文本回喂，使 LLM 改用白名单内工具。空白名单 = 不限制（AG-C4）。
	if !tc.toolAllowed(name) {
		errText := fmt.Sprintf("错误: 工具 %q 不在本轮 agent 的工具白名单内，已拒绝执行（可用工具见本轮 tools 参数；白名单 = 场景 agent 的「工具过滤」配置）", name)
		tc.persistToolResult(call.ID, errText, "failed", nil)
		return ChatMsg{Role: "tool", ToolCallID: call.ID, Content: errText}, false, fmt.Errorf("%w: %s", errToolDenied, errText)
	}

	// 白名单**旁路加固**（项 5a，2026-09-25）：白名单是「调用面」过滤而非沙箱 —— 若
	// mcp_invoke 本身在白名单内，LLM 可经它转调**任意**工具绕过白名单。故白名单非空时，
	// mcp_invoke 的**目标工具**也必须落在同一白名单内；否则同样在分发前拒绝、不落 gateway
	// （不真正调用）。判白口径 = 目标名（gateway 暴露名，与白名单 / toolAllowed 同一名字
	// 空间，findFor 亦按该名路由）。目标名缺失/非法 → 不在此改写语义，交由 gateway 既有校验。
	if isMetaInvokeTool(canon) && tc.allowedTools != nil {
		if target := strings.TrimSpace(str(args["name"])); target != "" && !tc.toolAllowed(target) {
			errText := fmt.Sprintf("错误: mcp_invoke 的目标工具 %q 不在本轮 agent 的工具白名单内，已拒绝执行（白名单 = 场景 agent 的「工具过滤」配置；白名单内工具可直接调用）", target)
			tc.persistToolResult(call.ID, errText, "failed", nil)
			return ChatMsg{Role: "tool", ToolCallID: call.ID, Content: errText}, false, fmt.Errorf("%w: %s", errToolDenied, errText)
		}
	}

	// 前置门禁（B5：approval → sandbox；默认配置 = 一律放行）。deny 同白名单拒绝语义
	// （不落 gateway、不建任务节点，回失败结果并标记 ToolDenied）；rewrite 用改写参数执行。
	gate := tc.toolGateCheck(name, args)
	switch gate.Action {
	case gateDeny:
		errText := "错误: " + gate.Reason
		tc.persistToolResult(call.ID, errText, "failed", nil)
		return ChatMsg{Role: "tool", ToolCallID: call.ID, Content: errText}, false, fmt.Errorf("%w: %s", errToolDenied, errText)
	case gateAsk, gateAllow:
		if gate.Args != nil {
			args = gate.Args
		}
	}

	// 发起即落 running（I-176）：先落一条非终态 role=tool 行，终态由 persistToolResult
	// 回填**同一行**——使进程重启后 cleanupStaleToolPairs 能把遗留 pair 标 interrupted
	//（前端"已中断 + 可重试"生效），且同一调用恒只一行（不破坏 LLM 重放/前端卡片）。
	// MOD-1 M6b：ask_user 的 ask_id 同落该行（messages.ask_id）→ 重启/过期后按 ask_id 回查。
	askID := ""
	if isAskTool(canon) {
		askID = "ask-" + newID()
	}
	tc.persistToolRunning(call.ID, name, args, askID)

	// 树归属：子会话内节点挂该子会话的 kind=llm 节点之下（top_session 归主会话聚合根）；
	// 主会话节点仍为顶层（parent_id 空）。见 taskNodeBase。
	topSession, parentID := tc.server.taskNodeBase(tc)
	// 2026-10-21（GATEWAY-2/L1）：DSL 退役 —— 不再有 `dsl_run` 的 dsl_job 根，
	// 所有工具调用都建自己的节点。
	node := &TaskNode{
		Tool:       name,
		ToolCallID: call.ID,
		ParentID:   parentID,
		TopSession: topSession,
		Kind:       taskKindOf(canon),
		SessionID:  tc.req.Session,
		TurnID:     tc.req.Turn,
		InstanceID: tc.req.InstanceID,
		WorkDir:    tc.req.WorkDir,
	}
	// 标题取值用**契约名**（canon = 网关暴露名，与 domainNode 同源）：注入展示名优先，
	// 无注入回退契约工具名（I-38）。
	node.Name, node.Purpose, node.Simplified = taskDisplay(canon, args)
	node.SetToolArgs(args) // 保存参数（tool-retry 重跑用）
	if isAskTool(canon) {
		node.Args = args // 展示用（I-50）：ask 追问内容/选项随 tasks.* 广播给前端任务详情
	}
	started, serr := tc.server.tasks.start(node) // 广播 tasks.started
	if serr != nil {
		errText := "错误: " + serr.Error()
		tc.persistToolResult(call.ID, errText, "failed", nil)
		return ChatMsg{Role: "tool", ToolCallID: call.ID, Content: errText}, false, serr
	}
	node = started
	// 通知轮内派生的任务节点打标（§5.3 防循环）：完成时只落库/广播，不再级联触发通知轮。
	if tc.isNotifyTurn && node != nil {
		tc.server.markTaskNotifyOrigin(node.InstanceID, node.TaskID)
	}

	parentTask := parentID
	if node != nil {
		parentTask = node.TaskID
	}
	ctxMsg := mcpgateway.Context{
		WorkDir:    tc.req.WorkDir,
		DataDir:    tc.req.DataDir,
		Session:    tc.req.Session,
		Turn:       tc.req.Turn,
		InstanceID: tc.req.InstanceID,
		ToolCallID: call.ID,
		// I-90 增补：树归属随调用上下文下发 → gateway 随 mcp-tasks-report 回传 →
		// 任务层在「未登记」时仍能为该执行**独立建节点**（parent = 本调用的 llm 侧节点，
		// 由调用层给出；层不猜不重排 —— 21 §4-2）。
		TopSession: topSession,
		Parent:     parentTask,
	}
	// 主路径工具调用**不设硬 deadline**（评估结论，2026-10-11）：worker 沿 tc.ctx（仅 WithCancel，
	// 无 deadline）出网，与 onToolRetry 的 15s 重试超时**口径不同、有意为止**——
	//   - 异步工具（gateway 契约声明 async / 超阈值转后台）经 gwClient.Call 立即返回 pending +
	//     task_id（见 worker 的 taskID 分支），turn 挂起等回执；
	//   - 同步长时工具（read/build/… 无异步能力者）在**独立 worker goroutine** 中跑完，turn
	//     协调器不阻塞（2026-11-04 去阻塞）；加硬上限会**误杀**长时工具（破坏功能），故不加；
	//   - 收敛途径：用户停止（llm-cancel → tc.Close 取消 ctx）或实例退出（exitInstance → tc.Close →
	//     cancel）会取消 tc.ctx，Call 随 ctx 取消返回；上游 gateway 自身的执行超时策略另行兜底。
	// 异步/超时策略由 gateway 按界面 > md > 默认 auto/30s/background 裁决；派发层不再改参数。
	//
	// 审批 ask（B5）：先落 running 行 + 任务节点（UI/历史一致），再发确认卡并**返回 Pending**
	// ——答复到达后由 settleApprovalAnswer 走同一 worker 执行（或拒绝）。答复/超时/轮次取消
	// 均由既有 ask 生命周期回收。
	if gate.Action == gateAsk {
		if !tc.registerApprovalAsk(call, name, args, node, ctxMsg, gate) {
			errText := "错误: 审批确认登记失败，已拒绝执行该工具调用"
			tc.persistToolResult(call.ID, errText, "failed", nil)
			return ChatMsg{Role: "tool", ToolCallID: call.ID, Content: errText}, false, fmt.Errorf("%w: %s", errToolDenied, errText)
		}
		return ChatMsg{}, true, nil
	}
	tc.dispatchToolWorker(call, name, args, node, ctxMsg)
	return ChatMsg{}, true, nil
}

// dispatchToolWorker 把一次 gateway 工具调用交给**独立 worker** 执行：
//   - 发起立刻登记 inflight（续轮闸门 / 插话相位判定与 ask 同口径）后返回，调用方（
//     工具循环）立即进入轮内等待回执，**不占用 turn 协调线程**；
//   - 结果（同步完成 / 失败 / 超时裁决取消）由 worker 落库并经运行轮输入队列回喂 → 同一 turn
//     续轮；转异步（task_id）则由既有的 `registerPending` + `onGatewayTaskDone` 通道回喂。
//
// node 可空（task 型域工具由 domain handler 自行建节点）。
func (tc *turnCtx) dispatchToolWorker(call ToolCall, name string, args map[string]any, node *TaskNode, ctxMsg mcpgateway.Context) {
	tc.markInflight(call.ID)
	// 工具进入在飞 = 可插入窗口打开（流式期登记为 pending 的插话意向在此时投递）。
	tc.server.flushInsertIntents(tc)
	// ask_user（2026-11-08 迁 task 插件后仍由本 turn 先落 ask_id）：终态回填同一 running 行时
	// 必须保留 messages.ask_id（AskUser S4 / 失效回执回查）。
	askID := tc.askIDOf(call.ID)
	canon := name
	go func() {
		res, taskID, cerr := tc.server.gc.Call(tc.ctx, name, cloneToolArgs(args), ctxMsg)
		if cerr != nil {
			if tc.ctx.Err() != nil {
				// 轮次已取消：终态由取消路径统一推进（不落伪失败、不续轮）。
				tc.clearInflight(call.ID)
				return
			}
			errText := "错误: " + cerr.Error()
			tc.persistToolResultAsk(call.ID, errText, "failed", nil, askID)
			if node != nil {
				tc.server.tasks.done(node.TaskID, TaskStateError, "", cerr.Error())
			}
			tc.finishBackgroundTool(call.ID, errText, "failed")
			return
		}
		if taskID != "" {
			// 转异步：登记 task_id → 发起信息；任务节点挂 gateway 任务，turn 挂起等回执。
			tc.clearInflight(call.ID)
			tc.registerPending(taskID, call.ID)
			// pending 已登记（本帧仍忙）→ 再幂等投递一次（覆盖 clear→register 之间的相位观察）。
			tc.server.flushInsertIntents(tc)
			if node != nil {
				tc.server.tasks.setGwTask(node.TaskID, taskID)
				tc.server.tasks.setState(node.TaskID, TaskStatePending)
			}
			return
		}
		text := resultTextFromMap(res)
		// 工具级错误（MCP CallToolResult.IsError → gateway result.isError）：
		// ask_user 的参数校验失败走这里。异步/同步模式都把工具行落 failed、任务节点置 error，
		// 并让模型看到 isError=true；不能沿用「占位成功」分支，否则行/节点永久停在 running。
		toolErr, _ := res["isError"].(bool)
		if resultStatus(res) == "cancelled" {
			// 超时裁决「取消」的同步返回（gateway 结构化标记）：任务节点落 cancelled（而非 done，
			// I-62）；结果照常喂回续轮（LLM 需感知该工具已取消）。done 幂等：若回报路径已先落终态，
			// 此处不重复广播、也不把 cancelled 覆盖成 done。
			tc.persistToolResultAsk(call.ID, text, "cancelled", nil, askID)
			if node != nil {
				tc.server.tasks.done(node.TaskID, TaskStateCancelled, "", text)
			}
			tc.finishBackgroundTool(call.ID, text, "cancelled")
			return
		}
		// ask_user：占位结果已由 ask 能力在广播前落库（答复可能已就地更新同一行）；worker
		// 不再重复写，避免把答复覆盖回占位文本。其余工具照常落终态。
		// 例外：IsError=true 时提问并未登记（参数校验失败等），必须落 failed + 任务节点 error。
		status := "completed"
		if toolErr {
			status = "failed"
		}
		if !isAskTool(canon) || toolErr {
			tc.persistToolResultAsk(call.ID, text, status, nil, askID)
		}
		// ask_user：占位结果返回 ≠ 提问完成（AskUser S4）——任务节点保持 running，答复到达后
		// 由 onAskUserReply / onAskResolve 收尾；其余工具正常落 done。工具级错误除外（见上）。
		if node != nil && (!isAskTool(canon) || toolErr) {
			if toolErr {
				tc.server.tasks.done(node.TaskID, TaskStateError, "", text)
			} else {
				tc.server.tasks.done(node.TaskID, TaskStateDone, text, "")
			}
		}
		tc.finishBackgroundTool(call.ID, text, status)
	}()
}

// finishBackgroundTool 摘除 inflight 登记并把 worker 结果投递进运行轮输入队列（tool_result）：
// 与 `onAsyncDone` / ask 回执同一消费点（轮内等待），保证只续轮一次。
func (tc *turnCtx) finishBackgroundTool(callID, text, status string) {
	tc.clearInflight(callID)
	tc.pushRuntimeToolResult(callID, text, status != "completed")
	// 同步 / 失败 / 取消结果回填 → 若本帧仍有其他在飞项，立即投递待插意向。
	tc.server.flushInsertIntents(tc)
}

// publishInterrupted 发布 `session-interrupted`（前端 `llm-interrupted`）：载荷与
// 运行侧补发同形（避免两处漂移）。
func (tc *turnCtx) publishInterrupted(code, message string, retryable bool, delay time.Duration) {
	payload := map[string]any{
		"instance_id": tc.req.InstanceID, "session": tc.req.Session, "turn": tc.req.Turn,
		"code": code, "retryable": retryable,
		"auto_continue_delay_ms": int(delay / time.Millisecond),
	}
	if message != "" {
		payload["message"] = message
	}
	tc.server.publish("llm-interrupted", payload)
}

// persistMessage 落库 user/assistant 消息；走 AppendFullKeyed：完整保留 Kind / tool_calls /
// reasoning，供快照组装、压缩定位与协议回传。（role=tool 结果经 persistToolResult 落库。）
func (tc *turnCtx) persistMessage(msg ChatMsg) error {
	_, err := tc.persistMessageKeyed(msg, "")
	return err
}

// persistMessageKeyed 落库 user/assistant 消息；key 非空 = 就地更新该行（assistant 增量落库
// 回填同一行，I-176），空 = 新键。返回落库主键（供后续回填复用）。
func (tc *turnCtx) persistMessageKeyed(msg ChatMsg, key string) (string, error) {
	store := tc.server.newSessionStore(tc.req.InstanceID, tc.scope())
	return store.AppendFullKeyed(tc.req.Turn, msg, key)
}

// toolCallInfo 在当前轮已落库消息中按 tool_call_id 反查工具名与参数（role=tool 的 call 段）。
func (tc *turnCtx) toolCallInfo(toolCallID string) (string, any) {
	if toolCallID == "" {
		return "", nil
	}
	msgs := tc.server.newSessionStore(tc.req.InstanceID, tc.scope()).LoadMessages(tc.req.Turn)
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.ToolCalls {
			if c.ID == toolCallID {
				return c.Name, parseArgs(c.Arguments)
			}
		}
	}
	return "", nil
}

// persistToolRunning 发起即落一条非终态（running）role=tool 行（I-176）：content 仅含 call 段，
// 终态由 persistToolResult 回填**同一行**（主键登记于 tc.toolMsgKeys，供终态/重试回填复用）。
// 落库失败静默（不阻断执行）：此时终态仍按新键落一条完整记录（退化为旧行为）。
func (tc *turnCtx) persistToolRunning(toolCallID, name string, args map[string]any, askID string) {
	content := persist.ToolContent{
		Call: &persist.ToolCallContent{ToolCallID: toolCallID, Name: name, Arguments: args},
	}
	b, _ := json.Marshal(content)
	msg := map[string]any{
		"role":             "tool",
		"content":          string(b),
		"tool_call_id":     toolCallID,
		"tool_call_status": persist.ToolStatusRunning,
	}
	// MOD-1 M6b：ask 关联 id（仅 ask_user 行；普通工具行形状不变）→ 失效回执可回查会话。
	if askID != "" {
		msg["ask_id"] = askID
	}
	if meta := tc.server.gc.ToolMeta(name); len(meta) > 0 {
		msg["_meta"] = meta
	}
	id, err := tc.server.newSessionStore(tc.req.InstanceID, tc.scope()).AppendMsgMap(tc.req.Turn, msg, "")
	if err != nil || id == "" {
		// B-42：落库失败仅留痕（不阻断执行，语义不变；与终态侧 B-33 对称）。
		logf("[chonkpilot-server] 工具 running 落库失败（turn=%s tool_call_id=%s）: err=%v id=%q\n",
			tc.req.Turn, toolCallID, err, id)
		return
	}
	tc.mu.Lock()
	if tc.toolMsgKeys == nil {
		tc.toolMsgKeys = map[string]string{}
	}
	if tc.toolCallMeta == nil {
		tc.toolCallMeta = map[string]toolCallMeta{}
	}
	tc.toolMsgKeys[toolCallID] = id
	tc.toolCallMeta[toolCallID] = toolCallMeta{name: name, args: args, askID: askID}
	tc.mu.Unlock()
}

// persistToolResult 落一条 role=tool 消息（content = {call,result,async}）：
//   - call   = 发起（tool_call_id + 工具名 + 参数）；
//   - result = 结束（结果文本 + 状态）；
//   - async  = 转异步（非异步传 nil；转异步传 {task_id, moved_at}）。
//
// 一次工具调用只落**一条**记录（I-176）：发起时已落 running 行（persistToolRunning）→ 此处带
// 该行主键**就地回填**（recovered 轮次无内存主键时由 data 面按 (turn_id, tool_call_id) 复用）；
// 未落过 running（白名单拒绝 / 落库失败）→ 新键落一条完整记录。status 与 tool_call_status 同源。
func (tc *turnCtx) persistToolResult(toolCallID, result, status string, async *persist.ToolAsyncContent) {
	tc.persistToolResultAsk(toolCallID, result, status, async, "")
}

// persistToolResultAsk 同 persistToolResult，但保留 `messages.ask_id`（AskUser S4：占位结果
// 回填同一 running 行时不能丢掉提问关联 id，供失效回执 / 历史回查）。
func (tc *turnCtx) persistToolResultAsk(toolCallID, result, status string, async *persist.ToolAsyncContent, askID string) {
	// 发起信息（工具名/参数）优先取本进程内存登记（persistToolRunning 时写入，B-05）：
	// 正常流程零额外读库；仅恢复轮次等未登记路径回落库内反查（toolCallInfo）。
	tc.mu.Lock()
	tcm, hasMeta := tc.toolCallMeta[toolCallID]
	key := tc.toolMsgKeys[toolCallID]
	tc.mu.Unlock()
	var (
		name string
		args any
	)
	if hasMeta {
		name, args = tcm.name, tcm.args
	} else {
		name, args = tc.toolCallInfo(toolCallID)
	}
	content := persist.ToolContent{
		Call:   &persist.ToolCallContent{ToolCallID: toolCallID, Name: name, Arguments: args},
		Result: &persist.ToolResultContent{Content: result, Status: status},
		Async:  async,
	}
	b, _ := json.Marshal(content)
	msg := map[string]any{
		"role":             "tool",
		"content":          string(b),
		"tool_call_id":     toolCallID,
		"tool_call_status": status,
	}
	if askID != "" {
		msg["ask_id"] = askID
	}
	// _meta：该工具自身的 meta 子集（gateway tools/list 缓存原文；I-60），随消息落库并回带
	// 前端（data-session-history / load-messages），供前端本地判断超时裁决项。
	if meta := tc.server.gc.ToolMeta(name); len(meta) > 0 {
		msg["_meta"] = meta
	}
	// 工具终态结果落库失败仅留痕（B-33）：该结果仍会喂给 LLM，但 DB（message 表）缺此条时，
	// 重载/重启后上下文出现「助理发起 tool_call 但无 tool 结果」断链；返回值语义不变。
	id, err := tc.server.newSessionStore(tc.req.InstanceID, tc.scope()).AppendMsgMap(tc.req.Turn, msg, key)
	if err != nil {
		logf("[chonkpilot-server] 工具结果落库失败（turn=%s key=%s）: %v\n", tc.req.Turn, key, err)
		return
	}
	// 派发前拒绝（白名单 / 建节点失败）等路径此前未落 running 行 → 终态按新键落库。
	// 登记该主键，使 Pending 占位（SavePendingTool）识别为「事实已在」，不再补 running 行
	// （否则同一 tool_call 会出现两条行，且 LoadToolContent 可能读到后写的空结果占位）。
	if key == "" && id != "" {
		tc.mu.Lock()
		if _, exists := tc.toolMsgKeys[toolCallID]; !exists {
			if tc.toolMsgKeys == nil {
				tc.toolMsgKeys = map[string]string{}
			}
			if tc.toolCallMeta == nil {
				tc.toolCallMeta = map[string]toolCallMeta{}
			}
			tc.toolMsgKeys[toolCallID] = id
			argMap, _ := args.(map[string]any)
			tc.toolCallMeta[toolCallID] = toolCallMeta{name: name, args: argMap, askID: askID}
		}
		tc.mu.Unlock()
	}
}

// parseArgs 解析 tool-call arguments JSON（失败返回空 map）。
func parseArgs(s string) map[string]any {
	if s == "" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return map[string]any{}
	}
	return m
}

// isAskTool 判断工具是否为 ask_user 类（需要用户输入）。
// 实现唯一在组件（任务树展示映射共用同一判据，`session.IsAskTool`）。
func isAskTool(name string) bool { return session.IsAskTool(name) }

// isMetaInvokeTool 判断工具是否为 mcp_invoke（gateway 域 meta 工具，契约名口径 = canon）：
// 该工具可转调**任意**工具 → 工具白名单必须对其「目标工具」二次判白（项 5a 旁路加固）。
func isMetaInvokeTool(name string) bool {
	return name == "mcp_invoke"
}

// askQuestion 从 ask_user 参数取问题文本（实现唯一在组件 `session.AskQuestion`）。
func askQuestion(args map[string]any) string { return session.AskQuestion(args) }

// ─── S6/RETRY-2 辅助：重试判定 / 可见上报 / 取消感知等待 ─────────────

// retryableErr 判断错误是否可自动重试（*LLMError.Retryable）。
func retryableErr(err error) bool {
	var le *LLMError
	if errors.As(err, &le) {
		return le.Retryable
	}
	return false
}
