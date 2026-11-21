// execPool：异步执行生命周期（pending/running/done/error/cancelled）。
// 对齐 26-mcp-gateway：执行归属（instance_id + session/turn）、
// 完成回报回调（tasks.done 仅回报 server，不对前端广播——任务编排提升 server，gateway 纯执行层）。
//
// 命名收口（RB-1，2026-09-21）：本文件是 gateway 的**执行池**（执行控制：超时/pending/后台
// goroutine/取消），与任务层（`src/lib/task`，任务树/级联/持久化）是两层不同概念，故内部标识符
// 与任务层区分：`execPool` / `ExecTask` / `execs` / `ex-%04d`；**JSON 字段 `task_id` 保持不动**
// （跨 [61-消息一览] 消息面，零变更）。
package mcpgateway

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// cancelLadderBudget 是取消阶梯（onDone 后的 provider CancelCall/Terminate 串行执行）
// 的**总预算**：取消动作必须离开调用方线程异步执行，但不能无限占用后台协程——
// 到点后停止剩余阶梯并记日志（未终止的任务由后续调用/Stop 的收口兜底）。
const cancelLadderBudget = 5 * time.Second

// ExecTask 是异步执行运行态（网关执行池所有权的权威状态）。
type ExecTask struct {
	ID            string              `json:"task_id"`
	Tool          string              `json:"tool"`
	State         llmtypes.TaskState  `json:"state"` // llmtypes.TaskState*（pending / running / done / error / cancelled）
	OwnerInstance string              `json:"instance_id,omitempty"`
	Session       string              `json:"session,omitempty"`
	Turn          string              `json:"turn,omitempty"`
	WorkDir       string              `json:"work_dir,omitempty"`
	CreatedAt     time.Time           `json:"created_at"`
	StartedAt     time.Time           `json:"started_at,omitempty"`
	DoneAt        time.Time           `json:"done_at,omitempty"`
	Result        *mcp.CallToolResult `json:"result,omitempty"`
	Error         string              `json:"error,omitempty"`
	ToolCallID    string              `json:"tool_call_id,omitempty"` // 关联 LLM tool-call id（manual 解绑定位）
	// CallID 是本次执行的**调用 id**（L6.3/L7/L8：per-call 池键 / 取消定位 / progressToken 路由
	// 共用标识；不序列化到任何消息）。
	CallID      string `json:"-"`
	TopSession  string `json:"top_session,omitempty"` // 任务树归属主会话（I-90：随 mcp-tasks-report 回报）
	Parent      string `json:"parent,omitempty"`      // 已登记的 llm 侧节点 task_id（I-90：随回报下发）
	ProviderKey string `json:"-"`                     // 归属 provider（取消 → 作废/重建）
	cancel      context.CancelFunc

	// 任务化同步裁决内部状态（不序列化到任何消息）：
	asyncReport bool          // 终态是否经 onDone 回报 mcp-tasks-report（async / 转异步恒 true）
	reported    bool          // 终态是否已回报（cancel 与执行 goroutine 竞态时保证**恰好一次**）
	detached    bool          // 是否已解绑转后台
	allowDetach bool          // 是否允许 detach（manual/auto；sync/async = false → options 无 detach）
	doneCh      chan struct{} // 终态信号（无上限同步等待据此醒来）
	detachCh    chan struct{} // 解绑信号（tools/background 或 auto 阈值）
	doneOnce    sync.Once
	// detachReported = 「解绑」执行态（ExecPhaseDetached）已上报（锁内去重：DetachExec 与
	// 等待侧的 awaitThreshold 都可能观察到同一解绑，同一解绑只发一次）。
	detachReported bool
}

// ── 执行态上报（P3-①：gateway 执行态纳入任务层）────────────────────────────
//
// 执行态经**层内 API 直调**（`ExecSink.OnExecState`，同进程同步调用）落库 —— **不新增 MQ 主题**
// （61 消息面零变更，见 chonkpilot-task/exec.go · 21 §9.3 P3）。未注入 sink（库内 / 单测 /
// gateway 单体 exe）→ 全部 no-op，行为与引入前逐字节等价。

// 执行态上报点（phase）：取值统一来自 llmtypes.TaskState*（单一来源）。
const (
	ExecPhaseStarted   = llmtypes.TaskStateStarted   // doCall spawn 后（执行启动）
	ExecPhaseDetached  = llmtypes.TaskStateDetached  // 转后台（auto 阈值命中 / manual tools/background）
	ExecPhaseDone      = llmtypes.TaskStateDone      // 终态：成功（不经本通道；保留常量供层侧同名映射）
	ExecPhaseError     = llmtypes.TaskStateError     // 异常：上游调用失败 / 取消后 respawn 失败（带简短 message）
	ExecPhaseCancelled = llmtypes.TaskStateCancelled // 终态：取消（不经本通道；保留常量供层侧同名映射）
)

// ExecState 是 gateway → 任务层的**执行态**载荷（层内直调，不走 MQ）：
// `gw_task_id` = gateway 执行 id；`state` = gateway 执行池状态；`workdir` / `provider_key` = 隔离键
// 来源与归属 provider；`message` = 异常摘要（error 路径，简短、不含堆栈）；`detail` = 上报点明细
// （detached 的 trigger/threshold_s）→ 层写入 `exec_json`。
type ExecState struct {
	GWTaskID    string         `json:"gw_task_id"`
	InstanceID  string         `json:"instance_id,omitempty"`
	TopSession  string         `json:"top_session,omitempty"`
	Tool        string         `json:"tool,omitempty"`
	ToolCallID  string         `json:"tool_call_id,omitempty"`
	WorkDir     string         `json:"workdir,omitempty"`
	ProviderKey string         `json:"provider_key,omitempty"`
	Phase       string         `json:"phase"`
	State       string         `json:"state,omitempty"`
	Message     string         `json:"message,omitempty"`
	Detail      map[string]any `json:"detail,omitempty"`
	At          string         `json:"at,omitempty"`
}

// ExecSink 是 gateway 持有的**任务层窄接口**（在 gateway 包内声明，避免反向依赖；由装配方
// （chonkpilot-llm/server）注入层或其适配器；未注入 → 全部 no-op）：
//   - OnExecState：执行态上报（P3-①）；层失败只告警（无返回值，绝不影响 gateway 调用路径）。
//   - ExecStateOf：按 gateway 执行 id 查层**权威状态**（P3-②；第二个返回值 false = 层未登记该执行
//     → 调用方回落自身视图判定，行为等价）。
//   - CancelExec / DetachExec：**层 → 执行侧**控制回调（2026-09-18：`mcp-tasks-cancel` /
//     `mcp-tools-background` 方法面移除后，取消/转后台改由层 + 进程内 sink 提供）。
//     语义 = 让 gateway 执行池执行取消 / 转后台（gateway 侧实现转调公开方法
//     `(*Gateway).CancelExec` / `(*Gateway).DetachExec`，复用既有 `ep.cancel` / `ep.detach`）；
//     **未注入 / 装配方未就绪（nil）→ 调用方返回明确错误、不动作**（gateway 可独立运行）。
//     **2026-09-19（实例隔离第二批，缺口 2）**：两个回调**带 instance 归属**（层侧取
//     `tasklayer.Exec.InstanceID` / 方法面载荷 `instance_id`）→ 执行池只在本 instance 桶内定位，
//     跨实例任务互不可见、互不可取消。
type ExecSink interface {
	OnExecState(ev ExecState)
	ExecStateOf(gwTaskID string) (state string, ok bool)
	CancelExec(instanceID, gwTaskID string) (ok bool, err error)
	DetachExec(instanceID, idOrCall string) (taskID string, err error)
}

// markDone 关闭终态信号（幂等；无上限同步等待据此醒来）。
func (t *ExecTask) markDone() { t.doneOnce.Do(func() { close(t.doneCh) }) }

// execPool 管理全部异步执行。
// 定位（2026-08-30 §9.9）：gateway 为纯执行层——只负责执行控制
// （超时三层判定 / pending / 后台 goroutine / 取消），完成回报回调仅服务 server：
// onDone 发出的 tasks.done 只回报 server（订阅方收敛为 server），
// 不对前端广播任务事件（任务树/级联/状态事件由 server 编排，21-llm-server）。
//
// 2026-09-19（实例隔离第二批，缺口 2）：执行池**按 instance 分桶**（`execs[instance_id][exec_id]`），
// `max` 成为「**每 instance** 上限」；所有读写路径（spawn / locate / detach / cancel /
// 执行态上报）一律带 instance 归属，仅在本 instance 桶内定位；instance 为空 → 明确错误。
type execPool struct {
	mu       sync.Mutex
	execs    map[string]map[string]*ExecTask // instance_id → (exec_id → ExecTask)
	max      int
	seq      int
	onDone   func(*ExecTask) // tasks.done 完成回报（仅 server 订阅）
	onCancel func(*ExecTask) // 取消后置钩子（gateway：作废/重建归属 provider）
	onExec   func(ExecState) // 执行态上报（P3-①；nil = 未注入 = no-op）

	// wg 跟踪全部执行 goroutine（spawn 时在 ep.mu 内 Add，退出时 Done）：Stop 用它等待
	// 在飞执行收口，避免进程退出后仍有 goroutine 触碰已关闭的 provider。
	wg sync.WaitGroup
	// shuttingDown 由 execPool.close 置位：此后拒绝 spawn、取消路径抑制 onDone/onCancel
	// （Stop 不制造「停止后又回报完成」的自相矛盾事件）。
	shuttingDown bool
}

func newExecPool(max int, onDone, onCancel func(*ExecTask), onExec func(ExecState)) *execPool {
	if max <= 0 {
		max = 8
	}
	return &execPool{execs: map[string]map[string]*ExecTask{}, max: max, onDone: onDone, onCancel: onCancel, onExec: onExec}
}

// taskOf 在指定 instance 桶内按 exec id 直取（须在 ep.mu 内调用）。
func (ep *execPool) taskOf(instance, id string) (*ExecTask, bool) {
	b := ep.execs[instance]
	if b == nil {
		return nil, false
	}
	t, ok := b[id]
	return t, ok
}

// terminalRetainPerInstance 是每 instance 桶保留的**终态**执行上限（有界回收）：终态执行供
// 终态查询/结果交付保留，但不得随执行次数无界增长 → 终态/取消后淘汰更旧的终态，仅留最近 N 个。
const terminalRetainPerInstance = 16

// pruneTerminal 在锁内淘汰 instance 桶中超出保留上限的终态执行（按 DoneAt 保留最近 N 个），
// 桶因此清空则删除 instance 键（避免空桶与键无界驻留）。须在 ep.mu 内调用。
func (ep *execPool) pruneTerminal(instance string) {
	b := ep.execs[instance]
	if b == nil {
		return
	}
	var term []*ExecTask
	for _, t := range b {
		if llmtypes.TaskStateTerminal(t.State) {
			term = append(term, t)
		}
	}
	if len(term) > terminalRetainPerInstance {
		sort.Slice(term, func(i, j int) bool { return term[i].DoneAt.Before(term[j].DoneAt) })
		for _, t := range term[:len(term)-terminalRetainPerInstance] {
			delete(b, t.ID)
		}
	}
	if len(b) == 0 {
		delete(ep.execs, instance)
	}
}

// execStateOf 构造执行态上报载荷（须在 ep.mu 内调用：快照执行字段，避免与执行 goroutine 写竞争）。
// error 路径附**简短摘要**（`message` = 执行错误，不含堆栈）。
func execStateOf(t *ExecTask, phase llmtypes.TaskState, detail map[string]any) ExecState {
	ev := ExecState{
		GWTaskID: t.ID, InstanceID: t.OwnerInstance, TopSession: t.TopSession,
		Tool: t.Tool, ToolCallID: t.ToolCallID, WorkDir: t.WorkDir, ProviderKey: t.ProviderKey,
		Phase: string(phase), State: string(t.State), Detail: detail, At: time.Now().UTC().Format(time.RFC3339),
	}
	if phase == ExecPhaseError {
		ev.Message = t.Error
	}
	return ev
}

// notifyExec 上报执行态（锁外调用；未注入 sink → no-op）。
func (ep *execPool) notifyExec(ev ExecState) {
	if ep.onExec != nil {
		ep.onExec(ev)
	}
}

// emitExec 按 (instance, exec id) 上报执行态（锁内取快照 → 锁外上报；未注入 / 未命中 → no-op）。
func (ep *execPool) emitExec(instance, id string, phase llmtypes.TaskState, detail map[string]any) {
	if ep.onExec == nil {
		return
	}
	ep.mu.Lock()
	t, ok := ep.taskOf(instance, id)
	var ev ExecState
	if ok {
		ev = execStateOf(t, phase, detail)
	}
	ep.mu.Unlock()
	if ok {
		ep.notifyExec(ev)
	}
}

// emitExecError 按 (instance, exec id) 上报 error 执行态（message 覆盖池内摘要，如取消后
// respawn 失败的具体原因）；锁内取快照 → 锁外上报；未注入 / 未命中 → no-op。
func (ep *execPool) emitExecError(instance, id, message string, detail map[string]any) {
	if ep.onExec == nil {
		return
	}
	ep.mu.Lock()
	t, ok := ep.taskOf(instance, id)
	var ev ExecState
	if ok {
		ev = execStateOf(t, ExecPhaseError, detail)
	}
	ep.mu.Unlock()
	if !ok {
		return
	}
	if message != "" {
		ev.Message = message
	}
	ep.notifyExec(ev)
}

// taskSpec 是任务化启动参数（四模式 sync/async/auto/manual 复用同一路径）。
type taskSpec struct {
	tool        string
	instanceID  string
	session     string
	turn        string
	workDir     string
	toolCallID  string
	topSession  string // 任务树归属主会话（I-90：随 mcp-tasks-report 回报；空 = 回报不带）
	parent      string // 已登记的 llm 侧节点 task_id（I-90；空 = 回报不带）
	providerKey string // 归属 provider（取消 → Invalidate 作废/重建）
	callID      string // 本次调用的调用 id（per-call 池键 / CancelCall 定位 / progressToken）
	asyncReport bool   // 终态是否经 onDone 回报 mcp-tasks-report
	allowDetach bool   // 允许 detach（manual/auto）
}

// start 创建后台执行并立即回报终态（always 路径）。
func (ep *execPool) start(ctx context.Context, spec taskSpec, run func(ctx context.Context, t *ExecTask) (*mcp.CallToolResult, error)) (*ExecTask, error) {
	spec.asyncReport = true
	return ep.spawn(ctx, spec, run)
}

// spawn 创建执行并后台运行 run；asyncReport 决定终态是否经 onDone 回报
// （async 恒 true；sync/auto/manual 初始 false；detach 后置 true；cancel 立即回报）。
// 上限 `max` 为**每 instance 上限**（缺口 2）：只统计本 instance 桶内的活跃（pending/running）执行。
// run 接收本任务指针（供 provider 实际 call_id 回写 ExecTask.CallID，取消定位与 progressToken 共用）。
func (ep *execPool) spawn(ctx context.Context, spec taskSpec, run func(ctx context.Context, t *ExecTask) (*mcp.CallToolResult, error)) (*ExecTask, error) {
	if strings.TrimSpace(spec.instanceID) == "" {
		return nil, fmt.Errorf("gateway: instance_id is required for exec")
	}
	ep.mu.Lock()
	if ep.shuttingDown {
		ep.mu.Unlock()
		return nil, fmt.Errorf("gateway: shutting down, refusing new exec")
	}
	bucket := ep.execs[spec.instanceID] // 只统计本 instance 桶
	active := 0
	for _, t := range bucket {
		if llmtypes.TaskStateActive(t.State) {
			active++
		}
	}
	if active >= ep.max {
		ep.mu.Unlock()
		return nil, fmt.Errorf("并发任务数已达上限（%d），请稍后再试", ep.max)
	}
	ep.seq++
	id := fmt.Sprintf("ex-%04d", ep.seq) // gw 执行 id 全局唯一（跨 instance 不冲突）
	ctx2, cancel := context.WithCancel(ctx)
	t := &ExecTask{
		ID: id, Tool: spec.tool, State: llmtypes.TaskStatePending,
		OwnerInstance: spec.instanceID, Session: spec.session, Turn: spec.turn, WorkDir: spec.workDir,
		ToolCallID: spec.toolCallID, TopSession: spec.topSession, Parent: spec.parent,
		ProviderKey: spec.providerKey, CallID: spec.callID, CreatedAt: time.Now(), cancel: cancel,
		asyncReport: spec.asyncReport, allowDetach: spec.allowDetach,
		doneCh:   make(chan struct{}),
		detachCh: make(chan struct{}),
	}
	if bucket == nil {
		bucket = map[string]*ExecTask{}
		ep.execs[spec.instanceID] = bucket
	}
	bucket[id] = t
	// wg.Add 必须在锁内、go 之前完成：否则 close 的 Wait 可能在 Add 之前返回，
	// 漏掉刚启动的执行 goroutine。
	ep.wg.Add(1)
	ep.mu.Unlock()

	go func() {
		defer ep.wg.Done()
		ep.setState(t, llmtypes.TaskStateRunning)
		res, err := run(ctx2, t)
		ep.mu.Lock()
		if ctx2.Err() == context.Canceled && t.State != llmtypes.TaskStateDone {
			// 连带取消（L7 cancelCascade）已置 State=cancelled 且写入 slot_killed 错误 →
			// 保留该终态与错误（不得改写成笼统的 "cancelled"，不假装干净）。
			if t.State != llmtypes.TaskStateCancelled {
				t.State = llmtypes.TaskStateCancelled
			}
			if t.Error == "" {
				t.Error = "cancelled"
			}
		} else if err != nil {
			t.State = llmtypes.TaskStateError
			t.Error = err.Error()
		} else {
			t.State = llmtypes.TaskStateDone
			t.Result = res
		}
		t.DoneAt = time.Now()
		// 终态回收：淘汰更旧的终态，桶满则删 instance 键（保留终态查询能力的同时有界）。
		ep.pruneTerminal(t.OwnerInstance)
		// 执行态上报（P3-① 上报点 ⑤-异常）：仅**失败**路径走层内上报（带简短 message → 层记
		// exec.error）；done / cancelled 终态**不经本通道**（仍走既有 mcp-tasks-report → 层
		// applyReport），避免造出第二条终态通道。
		reportError := t.State == llmtypes.TaskStateError
		var execEv ExecState
		if reportError {
			execEv = execStateOf(t, ExecPhaseError, nil)
		}
		report := t.asyncReport && !t.reported
		if report {
			t.reported = true
		}
		done := ep.onDone
		t.markDone()
		ep.mu.Unlock()
		if report && done != nil {
			done(t)
		}
		if reportError {
			ep.notifyExec(execEv)
		}
	}()
	return t, nil
}

// baseCallID 返回 call_id 的基名（provider 注册冲突时会加 `#n` 后缀：同一 tool_call_id 并发）。
func baseCallID(id string) string {
	if i := strings.LastIndex(id, "#"); i > 0 {
		return id[:i]
	}
	return id
}

// locate 在**指定 instance 桶内**按 exec_id、实际 call_id 或 tool_call_id 定位执行（须在锁内调用）。
// 全名优先：exec_id / 实际 call_id / tool_call_id 精确命中先于基名（`base#n` 去掉后缀）匹配；
// 基名匹配按 (CreatedAt, CallID) 取最早者，保证 map 遍历顺序不影响结果。
// 只扫本 instance 桶 → 跨实例执行互不可见（缺口 2）；instance 空 → 不命中。
func (ep *execPool) locate(instance, idOrCall string) *ExecTask {
	if strings.TrimSpace(instance) == "" || idOrCall == "" {
		return nil
	}
	b := ep.execs[instance]
	if b == nil {
		return nil
	}
	if t, ok := b[idOrCall]; ok {
		return t
	}
	for _, cand := range b {
		if cand.CallID != "" && cand.CallID == idOrCall {
			return cand
		}
	}
	for _, cand := range b {
		if cand.ToolCallID != "" && cand.ToolCallID == idOrCall {
			return cand
		}
	}
	base := baseCallID(idOrCall)
	var best *ExecTask
	for _, cand := range b {
		if cand.CallID == "" || baseCallID(cand.CallID) != base {
			continue
		}
		if best == nil || cand.CreatedAt.Before(best.CreatedAt) ||
			(cand.CreatedAt.Equal(best.CreatedAt) && cand.CallID < best.CallID) {
			best = cand
		}
	}
	return best
}

// detach 把在飞的 manual/auto 执行解绑转后台（`Gateway.DetachExec`；原 tools/background）：
// 命中非终态执行 → 置解绑标记（终态回报 + 结果异步交付）并唤醒等待方。
// sync（options 无 detach）→ 拒绝。返回执行 id；未命中 / 已终态 / 已解绑 → error。
// instance 归属：只在本 instance 桶内定位（跨实例不可见）。
func (ep *execPool) detach(instance, idOrCall string) (string, error) {
	ep.mu.Lock()
	t := ep.locate(instance, idOrCall)
	if t == nil {
		ep.mu.Unlock()
		return "", fmt.Errorf("task for %s not found", idOrCall)
	}
	if llmtypes.TaskStateTerminal(t.State) {
		ep.mu.Unlock()
		return "", fmt.Errorf("task %s is not running (state: %s)", t.ID, t.State)
	}
	if !t.allowDetach {
		ep.mu.Unlock()
		return "", fmt.Errorf("task %s does not allow detach", t.ID)
	}
	if t.detached {
		ep.mu.Unlock()
		return "", fmt.Errorf("task %s already in background", t.ID)
	}
	t.detached = true
	t.asyncReport = true
	close(t.detachCh)
	// 解绑即上报（2026-11-21）：detached 执行态必须**与解绑同刻**占用上报权并取快照。
	// 原实现由同步等待侧的 `pending("manual")` 补发 —— 与执行体完成竞态时（工具在解绑后
	// 立刻结束、执行池已移除该任务）`emitExec` 查不到任务 → detached 事件静默丢失，
	// 任务层权威行停在 pending（e2e S-TOOL-ASYNC-01 满载复现）。
	// 锁内 claim + 快照，锁外 notify；等待侧的 pending 见 claim=false → 不重复上报。
	var ev ExecState
	report := claimDetachReportLocked(t)
	if report {
		ev = execStateOf(t, ExecPhaseDetached, map[string]any{"trigger": "manual"})
	}
	id := t.ID
	ep.mu.Unlock()
	if report {
		ep.notifyExec(ev)
	}
	return id, nil
}

// autoDetach 把到达 async-threshold 的在飞 auto 执行标记为已转后台（**不重跑**）：
// 仅置标记（终态回报 + 结果异步交付），调用方（doCall）自行返回 pending。
func (ep *execPool) autoDetach(t *ExecTask) error {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if llmtypes.TaskStateTerminal(t.State) {
		return fmt.Errorf("task %s already terminal (%s)", t.ID, t.State)
	}
	if t.detached {
		return fmt.Errorf("task %s already in background", t.ID)
	}
	t.detached = true
	t.asyncReport = true
	return nil
}

// thresholdNoticeState 在 manual 阈值点做一次**原子复核**（2026-11-15 新语义）：
// 只判定任务是否仍可通知，**不改 asyncReport**：
//   - 已终态 → "terminal"（调用方交付真实结果，成功优先）；
//   - 已解绑 → "detached"（调用方返回 pending，不重复上报 detached）；
//   - 否则 → "waiting"（调用方发「可转异步」通知后**继续同步等待**）。
func (ep *execPool) thresholdNoticeState(t *ExecTask) string {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if t == nil {
		return "terminal"
	}
	if llmtypes.TaskStateTerminal(t.State) {
		return "terminal"
	}
	if t.detached {
		return string(llmtypes.TaskStateDetached)
	}
	return "waiting"
}

// currentState 返回执行状态（锁内读取；doCall 计时交付判定「硬上限取消」vs「真实完成」用）。
func (ep *execPool) currentState(t *ExecTask) llmtypes.TaskState {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if t == nil {
		return ""
	}
	return t.State
}

// manualResult 取执行终态结果快照（锁内构建）——任务化同步调用交付用；不持锁读会与执行
// goroutine 的终态写入竞争（cancel 路径的 doneCh 关闭方可能非执行 goroutine）。
func (ep *execPool) manualResult(t *ExecTask) map[string]any {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return manualResultMap(t)
}

// statusMap 返回执行状态快照（锁内构建，避免与执行 goroutine 写字段竞争）。
// instance 归属：只在本 instance 桶内定位（跨实例不可见）。
func (ep *execPool) statusMap(instance, id string) (map[string]any, bool) {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	t, ok := ep.taskOf(instance, id)
	if !ok {
		return nil, false
	}
	return taskStatusMap(t), true
}

// cancel 取消执行（非终态才可取消）——**含已 detached 的后台执行**（用户硬约束）：
// 置 cancelled 终态 + 取消执行 ctx；随后（锁外）触发 onCancel 钩子作废/重建归属 provider
// （kill stdio 子进程 + respawn），使取消真实打断在飞调用。
//
// 终态回报（**恰好一次**）：取消路径在此立即回报 mcp-tasks-report{state:cancelled}
// （携带 tool_call_id 供 server 定位未登记 gwTaskID 的节点）——包括已 detached 的
// 执行，避免执行体不响应取消时终态迟迟不到（
// 若仍只等执行 goroutine，取消回报可能被不消费 ctx 的执行体拖到看门狗超时）。
// 执行 goroutine 随后按 `reported` 标志跳过重复回报（先完成者胜：执行 goroutine 先拿到锁且
// 已终态 → 本方法直接拒绝，真实结果优先）。
// instance 归属：只在本 instance 桶内定位（跨实例不可见）。
func (ep *execPool) cancel(instance, id string) error {
	ep.mu.Lock()
	t, ok := ep.taskOf(instance, id)
	if !ok {
		ep.mu.Unlock()
		return fmt.Errorf("task %s not found", id)
	}
	if llmtypes.TaskStateTerminal(t.State) {
		ep.mu.Unlock()
		return fmt.Errorf("cannot cancel task in terminal state: %s", t.State)
	}
	if t.cancel != nil {
		t.cancel()
	}
	// 锁内终态化 + 回报权占用（与 cancelRefAsync / cancelTurn 共用同一助手，
	// 保证 report 恰好一次）。
	report := ep.terminalizeCancelLocked(t)
	ep.pruneTerminal(instance) // 取消终态回收：有界保留终态，桶满则删 instance 键
	done := ep.onDone
	t.markDone()
	onCancel := ep.onCancel
	ep.mu.Unlock()
	if report && done != nil {
		done(t)
	}
	if onCancel != nil {
		onCancel(t)
	}
	return nil
}

// execIDFor 在指定 instance 桶内把任意引用（exec id / 实际 call_id / tool_call_id）归一为
// gateway 执行 id（未命中 → ""）。层权威查询（ExecStateOf）只接受 gw exec id。
func (ep *execPool) execIDFor(instance, idOrCall string) string {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if t := ep.locate(instance, idOrCall); t != nil {
		return t.ID
	}
	return ""
}

// setCallID 把 provider 实际登记的 call_id（冲突时带 `#n`）写回任务：取消定位 / progressToken
// 与该实际 id 保持一致（锁内写入，onTaskCancel 锁内快照读取）。
func (ep *execPool) setCallID(t *ExecTask, callID string) {
	if t == nil || callID == "" {
		return
	}
	ep.mu.Lock()
	t.CallID = callID
	ep.mu.Unlock()
}

// claimDetachReportLocked 占用一次「解绑执行态上报」权（须在 ep.mu 内调用）；
// 返回 false = 同一解绑已上报（幂等去重）。
func claimDetachReportLocked(t *ExecTask) bool {
	if t == nil || t.detachReported {
		return false
	}
	t.detachReported = true
	return true
}

// claimDetachReport 按任务指针占用解绑上报权（awaitThreshold 等待侧用）。
func (ep *execPool) claimDetachReport(t *ExecTask) bool {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return claimDetachReportLocked(t)
}

// claimDetachReportByID 按 (instance, exec id) 占用解绑上报权（DetachExec 用）。
func (ep *execPool) claimDetachReportByID(instance, id string) bool {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return claimDetachReportLocked(ep.locate(instance, id))
}

// cancelRef 在**指定 instance 桶内**按 exec_id **或** LLM tool-call id 取消（前者直取；后者
// locate 归一到 exec id）：`Gateway.CancelExec` 的双引用口径（与 detach 一致）。
// instance 归属：只在本 instance 桶内定位 → 跨实例执行互不可取消。
func (ep *execPool) cancelRef(instance, idOrCall string) error {
	ep.mu.Lock()
	id := ""
	if t := ep.locate(instance, idOrCall); t != nil {
		id = t.ID
	}
	ep.mu.Unlock()
	if id == "" {
		return fmt.Errorf("task %s not found", idOrCall)
	}
	return ep.cancel(instance, id)
}

// cancelRefAsync 是 cancelRef 的**调用方等待窗口**变体：终态置位仍在锁内同步完成（调用方
// 立刻能取到 cancelled 结果），但 onDone / 取消阶梯（provider CancelCall/Terminate）交给
// 后台协程串行执行 —— 发布线程（MQ 同步派发）不得被阶梯的 grace/杀进程阻塞。
func (ep *execPool) cancelRefAsync(instance, idOrCall string) error {
	ep.mu.Lock()
	t := ep.locate(instance, idOrCall)
	if t == nil {
		ep.mu.Unlock()
		return fmt.Errorf("task %s not found", idOrCall)
	}
	if llmtypes.TaskStateTerminal(t.State) {
		ep.mu.Unlock()
		return fmt.Errorf("cannot cancel task in terminal state: %s", t.State)
	}
	report := ep.terminalizeCancelLocked(t)
	ep.pruneTerminal(t.OwnerInstance)
	done, onCancel := ep.onDone, ep.onCancel
	shuttingDown := ep.shuttingDown
	ep.mu.Unlock()
	ep.finishCancel(t, report, done, onCancel, shuttingDown)
	return nil
}

// terminalizeCancelledLocked 把任务转为 cancelled 终态（状态/摘要/DoneAt/裁决标记），
// 不占用回报权 —— 供「终态由执行 goroutine 回报」的 cancelCascade 使用。须在 ep.mu 内调用。
func terminalizeCancelledLocked(t *ExecTask, msg string) {
	t.State = llmtypes.TaskStateCancelled
	if msg != "" {
		t.Error = msg
	} else if t.Error == "" {
		t.Error = "cancelled" // 终态摘要（result_summary 取此值）
	}
	t.DoneAt = time.Now()
}

// terminalizeCancelLocked 把任务转为 cancelled 终态并返回「是否需要经 onDone 回报」
// （按 reported 恰好一次语义）。cancel / cancelRefAsync / cancelTurn 共用。
// 须在 ep.mu 内调用。
func (ep *execPool) terminalizeCancelLocked(t *ExecTask) bool {
	terminalizeCancelledLocked(t, "")
	report := !t.reported
	if report {
		t.reported = true
	}
	return report
}

// finishCancel 在锁外完成取消的「快动作」（cancel ctx + 唤醒等待方），随后把 onDone 与
// 取消阶梯交给后台协程。shuttingDown = Stop 已置位 → 跳过回报与阶梯（不制造停止后完成）。
func (ep *execPool) finishCancel(t *ExecTask, report bool, done, onCancel func(*ExecTask), shuttingDown bool) {
	if t.cancel != nil {
		t.cancel()
	}
	t.markDone()
	if shuttingDown {
		return
	}
	var reports, ladder []*ExecTask
	if report {
		reports = append(reports, t)
	}
	ladder = append(ladder, t)
	go ep.runCancelLadder(reports, ladder, done, onCancel)
}

// runCancelLadder 在后台串行执行取消收尾：先 onDone（若需回报），再逐项调用 onCancel
// （provider 取消阶梯）。总预算 cancelLadderBudget，超时停止剩余阶梯并记录数量。
// onDone 可能被 server 重入 gateway（Hooks 回调）→ 必须在后台，不得阻塞发布线程。
func (ep *execPool) runCancelLadder(reports, ladder []*ExecTask, done, onCancel func(*ExecTask)) {
	deadline := time.Now().Add(cancelLadderBudget)
	for _, t := range reports {
		if done != nil {
			done(t)
		}
	}
	for i, t := range ladder {
		if time.Now().After(deadline) {
			log.Printf("[gateway] cancel ladder budget %s exhausted, %d exec(s) left un-terminated", cancelLadderBudget, len(ladder)-i)
			return
		}
		if onCancel != nil {
			onCancel(t)
		}
	}
}

// cancelTurn 取消 **(instance, turn)** 的全部在飞执行（pending/running，**含已 detached /
// detached 的后台任务**）：sync/async/auto/manual 一律，取消是 turn 级权威通道。
//
// 锁内只做终态迁移与收集（很快）；锁外同步 cancel ctx + markDone 唤醒等待方，onDone /
// provider 取消阶梯交给后台协程（CancelTurn 必须立即返回，不阻塞 UI 发布线程）。
// instance 为空 → 跨全部 instance 桶匹配（turn 可能由多实例共享）；返回本次真正从非终态
// 转为 cancelled 的数量。
type execRef struct {
	instance, id string
}

// activeRefsForTurn 返回匹配 (instance, turn) 的**活跃**执行引用快照（按创建顺序；同刻按 id）。
// 调用方（Gateway.CancelTurn）据此先归一成 gw exec id 查层权威状态，再回传 cancelRefs。
func (ep *execPool) activeRefsForTurn(instance, turn string) []execRef {
	if turn == "" {
		return nil
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	var tasks []*ExecTask
	for _, bucket := range ep.execs {
		for _, t := range bucket {
			if t.Turn != turn {
				continue
			}
			if instance != "" && t.OwnerInstance != instance {
				continue
			}
			if !llmtypes.TaskStateActive(t.State) {
				continue
			}
			tasks = append(tasks, t)
		}
	}
	// 按创建顺序（同刻按 id）稳定排序：onDone / 取消阶梯按「任务顺序」串行执行，
	// 避免 map 遍历顺序导致阶梯次序随机。
	sort.SliceStable(tasks, func(i, j int) bool {
		if tasks[i].CreatedAt.Equal(tasks[j].CreatedAt) {
			return tasks[i].ID < tasks[j].ID
		}
		return tasks[i].CreatedAt.Before(tasks[j].CreatedAt)
	})
	refs := make([]execRef, 0, len(tasks))
	for _, t := range tasks {
		refs = append(refs, execRef{instance: t.OwnerInstance, id: t.ID})
	}
	return refs
}

// cancelRefs 批量取消**已选定且仍活跃**的执行（锁内只做终态迁移与收集；锁外同步 cancel ctx +
// markDone 唤醒等待方，onDone / provider 取消阶梯交给后台协程）。返回本次真正转为 cancelled 的数量。
func (ep *execPool) cancelRefs(refs []execRef) int {
	if len(refs) == 0 {
		return 0
	}
	ep.mu.Lock()
	var tasks []*ExecTask
	for _, ref := range refs {
		t, ok := ep.taskOf(ref.instance, ref.id)
		if !ok || !llmtypes.TaskStateActive(t.State) {
			continue
		}
		tasks = append(tasks, t)
	}
	var reports []*ExecTask
	for _, t := range tasks {
		if ep.terminalizeCancelLocked(t) {
			reports = append(reports, t)
		}
	}
	for _, t := range tasks {
		ep.pruneTerminal(t.OwnerInstance) // 取消终态回收：有界保留终态，桶满则删 instance 键
	}
	done, onCancel := ep.onDone, ep.onCancel
	shuttingDown := ep.shuttingDown
	ep.mu.Unlock()

	for _, t := range tasks {
		if t.cancel != nil {
			t.cancel()
		}
		t.markDone()
	}
	if len(tasks) > 0 && !shuttingDown {
		go ep.runCancelLadder(reports, tasks, done, onCancel)
	}
	return len(tasks)
}

// cancelTurn 取消 **(instance, turn)** 的全部在飞执行（pending/running，**含已 detached /
// detached 的后台任务**）：sync/async/auto/manual 一律，取消是 turn 级权威通道。
// instance 为空 → 跨全部 instance 桶匹配（turn 可能由多实例共享）；返回本次真正从非终态
// 转为 cancelled 的数量。层权威过滤由 Gateway.CancelTurn 在选定 refs 前完成。
func (ep *execPool) cancelTurn(instance, turn string) int {
	return ep.cancelRefs(ep.activeRefsForTurn(instance, turn))
}

// cancelCascade 把**同槽被连带打断**的执行（call_id 命中 callIDs）置为取消终态，错误摘要为
// `slot_killed: aborted with cancelled call <cause> (affected call_id: …)`（L7 cascade-report：
// 显式报告、不假装干净）。不触发 onCancel（避免对同一 provider 重复执行取消阶梯）；
// 完成后由各自执行 goroutine 按既有路径回报终态（保留已写入的错误摘要）。
func (ep *execPool) cancelCascade(cause string, callIDs []string) int {
	if len(callIDs) == 0 {
		return 0
	}
	// 全名优先：实际 call_id 精确命中先于基名（provider 冲突时会加 `#n` 后缀）。
	wantFull := make(map[string]struct{}, len(callIDs))
	wantBase := make(map[string]struct{}, len(callIDs))
	for _, id := range callIDs {
		wantFull[id] = struct{}{}
		wantBase[baseCallID(id)] = struct{}{}
	}
	ep.mu.Lock()
	var victims []*ExecTask
	for _, bucket := range ep.execs {
		for _, t := range bucket {
			if t.CallID == "" {
				continue
			}
			if _, hit := wantFull[t.CallID]; !hit {
				if _, hit := wantBase[baseCallID(t.CallID)]; !hit {
					continue
				}
			}
			if !llmtypes.TaskStateActive(t.State) {
				continue
			}
			victims = append(victims, t)
		}
	}
	msg := fmt.Sprintf("%s: aborted with cancelled call %s (affected call_id: %s)",
		ErrKindSlotKilled, cause, strings.Join(callIDs, ", "))
	for _, t := range victims {
		// 终态由各自执行 goroutine 按既有路径回报（cancelCascade 不占用 reported 权）。
		terminalizeCancelledLocked(t, msg)
	}
	for _, t := range victims {
		ep.pruneTerminal(t.OwnerInstance)
	}
	ep.mu.Unlock()
	for _, t := range victims {
		if t.cancel != nil {
			t.cancel()
		}
		t.markDone()
	}
	return len(victims)
}

func (ep *execPool) setState(t *ExecTask, s llmtypes.TaskState) {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	// 终态守卫：cancel 可在执行 goroutine 起手前把任务置为 cancelled（终态）；
	// 此时执行 goroutine 的 setState(running) 不得把状态翻回 running。
	if llmtypes.TaskStateTerminal(t.State) {
		return
	}
	t.State = s
	if s == llmtypes.TaskStateRunning && t.StartedAt.IsZero() {
		t.StartedAt = time.Now()
	}
}

// isShuttingDown 报告执行池是否已进入 Stop 收口（onTaskCancel 等钩子据此短路）。
func (ep *execPool) isShuttingDown() bool {
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return ep.shuttingDown
}

// close 是 Stop 的执行池收口：置 shuttingDown（拒绝新 spawn）→ 快照全部非终态执行
// → 逐个 cancel ctx + markDone（**不调用 onDone / onCancel**：Stop 抑制回报，也不在
// 关停期执行 provider 重建阶梯）→ 用 ctx 等待全部执行 goroutine 退出。
// 返回 ctx 到期时仍未收口的执行数量（0 = 全部收口）。
//
// 锁内同时把 victims 标记 reported，使执行 goroutine 的终态路径跳过回报——
// 否则会出现「进程/服务停止后又收到 mcp-tasks-report 完成」的矛盾事件。
func (ep *execPool) close(ctx context.Context) (int, error) {
	ep.mu.Lock()
	ep.shuttingDown = true
	var victims []*ExecTask
	for _, bucket := range ep.execs {
		for _, t := range bucket {
			if !llmtypes.TaskStateActive(t.State) {
				continue
			}
			t.reported = true // 抑制执行 goroutine 的终态回报
			victims = append(victims, t)
		}
	}
	ep.mu.Unlock()

	for _, t := range victims {
		if t.cancel != nil {
			t.cancel()
		}
	}
	for _, t := range victims {
		t.markDone()
	}

	done := make(chan struct{})
	go func() {
		ep.wg.Wait()
		close(done)
	}()
	var err error
	if ctx != nil {
		select {
		case <-done:
		case <-ctx.Done():
			err = ctx.Err()
		}
	} else {
		<-done
	}

	ep.mu.Lock()
	remaining := 0
	for _, bucket := range ep.execs {
		for _, t := range bucket {
			if llmtypes.TaskStateActive(t.State) {
				remaining++
			}
		}
	}
	ep.mu.Unlock()
	return remaining, err
}
