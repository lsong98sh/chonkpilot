package flow

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync/atomic"
	"time"
)

// ActStatus 是激活状态。
type ActStatus string

const drainWaitKey = "drain_tools"

const (
	ActPending   ActStatus = "pending"
	ActRunning   ActStatus = "running"
	ActWaiting   ActStatus = "waiting"
	ActCompleted ActStatus = "completed"
	ActFailed    ActStatus = "failed"
	ActCancelled ActStatus = "cancelled"
	ActUnknown   ActStatus = "unknown"
)

// SignalKind 是外部事件类型（仅用于审计/路由提示）。
type SignalKind string

const (
	SigUser     SignalKind = "user"
	SigSteer    SignalKind = "steer"
	SigTool     SignalKind = "tool"
	SigAsk      SignalKind = "ask"
	SigApproval SignalKind = "approval"
	SigTask     SignalKind = "task"
	SigChild    SignalKind = "child"
	SigCancel   SignalKind = "cancel"
	// SigToolCtrl 是父流程下发给工具子流程的控制信号；Payload 为 ToolControl。
	// 结果回执仍用 SigTool，控制与结果使用不同 Key，避免被 InFlight 误解为完成。
	SigToolCtrl SignalKind = "tool_ctrl"
)

// Signal 是 mailbox 中的一条外部事件。
type Signal struct {
	Seq        uint64     `json:"seq,omitempty"`
	Kind       SignalKind `json:"kind,omitempty"`
	Key        string     `json:"key,omitempty"`
	Dedupe     string     `json:"dedupe,omitempty"`
	Payload    any        `json:"payload,omitempty"`
	ReceivedAt time.Time  `json:"receivedAt,omitzero"` // Deliver 时的逻辑时钟
}

// Activation 是一次节点激活。循环经过 = 新激活；重试 = 同激活 attempt+1。
type Activation struct {
	ID           int64     `json:"id"`
	Node         string    `json:"node"`
	Iteration    int       `json:"iteration,omitempty"`
	Attempt      int       `json:"attempt,omitempty"`
	Status       ActStatus `json:"status"`
	Input        any       `json:"input,omitempty"`
	Output       any       `json:"output,omitempty"`
	Error        string    `json:"error,omitempty"`
	Scope        int64     `json:"scope,omitempty"`
	Branch       int64     `json:"branch,omitempty"`
	JoinID       string    `json:"joinId,omitempty"`
	JoinAct      int64     `json:"joinAct,omitempty"`
	WaitKey      string    `json:"waitKey,omitempty"`
	WaitDeadline time.Time `json:"waitDeadline,omitzero"`
	NextRetry    time.Time `json:"nextRetry,omitzero"`
	Checkpoint   any       `json:"checkpoint,omitempty"`
	Wake         any       `json:"wake,omitempty"`
	HasWake      bool      `json:"hasWake,omitempty"`

	JoinExpected map[int64]bool `json:"joinExpected,omitempty"`
	JoinArrived  map[int64]any  `json:"joinArrived,omitempty"`
	JoinScope    int64          `json:"joinScope,omitempty"`
}

// Scope 是取消作用域（Fork 创建子作用域）。
type Scope struct {
	ID        int64   `json:"id"`
	Parent    int64   `json:"parent,omitempty"`
	Children  []int64 `json:"children,omitempty"`
	Cancelled bool    `json:"cancelled,omitempty"`
}

// Timer 是内核定时器（retry / wait 超时）。
type Timer struct {
	At   time.Time `json:"at"`
	Act  int64     `json:"act"`
	Kind string    `json:"kind"` // retry | wait
}

// Event 是生命周期事件（观察/测试用）。
type Event struct {
	Type string
	Act  int64
	Node string
	Data any
}

// Instance 是一个 Flow 实例的完整状态。
type Instance struct {
	ID          string
	Def         *Definition
	Acts        map[int64]*Activation
	Scopes      map[int64]*Scope
	NextAct     int64
	NextScope   int64
	Seq         uint64
	Mailbox     []Signal
	Late        []Signal
	Seen        map[string]bool
	InFlight    map[string]AsyncCall
	Vars        map[string]any
	Events      []Event
	Timers      []Timer
	Done        bool
	Final       ActStatus
	FinalReason string
}

// ActionError 是动作错误契约：Code + 是否可重试 + effect 状态。
type ActionError struct {
	Code      string
	Retryable bool
	Effect    string // none | applied | unknown
}

func (e *ActionError) Error() string { return e.Code }

const (
	EffectNone    = "none"
	EffectApplied = "applied"
	EffectUnknown = "unknown"
)

// FailResult / CancelledResult 是失败/取消分支到达 Join 时的载荷。
type FailResult struct{ Error string }
type CancelledResult struct{}

// JoinOutput 是 Join 的输出：键是分支 activation ID，必须保留 int64 键类型。
type JoinOutput map[int64]any

func (j JoinOutput) MarshalJSON() ([]byte, error) {
	type entry struct {
		K int64 `json:"k"`
		V any   `json:"v"`
	}
	entries := make([]entry, 0, len(j))
	keys := make([]int64, 0, len(j))
	for k := range j {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, k int) bool { return keys[i] < keys[k] })
	for _, k := range keys {
		entries = append(entries, entry{K: k, V: j[k]})
	}
	return json.Marshal(map[string]any{"__flow_type": "JoinOutput", "entries": entries})
}

// MarshalJSON 保留内核载荷类型，避免 Snapshot JSON 往返后变成 map。
func (f FailResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"__flow_type": "FailResult", "error": f.Error})
}

// MarshalJSON 保留内核载荷类型。
func (c CancelledResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"__flow_type": "CancelledResult"})
}

// ExecCtx 传给 Handler。
type ExecCtx struct {
	Inst       *Instance
	Act        *Activation
	Wake       any
	HasWake    bool
	Checkpoint any
	Host       *Host
	Context    context.Context
}

// Result / Park / Outcome 是动作返回。
type Result struct{ Output any }
type Park struct {
	Key        string
	Deadline   time.Time
	Checkpoint any
}

// Async 让异步工具"接受即返回"：激活以 handle 完成，工具登记进 InFlight
// 容器；Flow 可以继续其他工作，但 Complete 前必须等容器清空（wait for complete）。
type Async struct {
	Key    string
	Output any
}

// AsyncCall 是执行中工具的句柄与归属。Scope 用于取消级联清理；Handle 交给
// 外部适配器取消/查询。结果仍以同 Key 的 Signal 回灌。
type AsyncCall struct {
	Handle    any       `json:"handle,omitempty"`
	Scope     int64     `json:"scope,omitempty"`
	Action    string    `json:"action,omitempty"`
	StartedAt time.Time `json:"startedAt,omitzero"`
}

// AsyncCancelEvent 是取消/失败时交给驱动层的外部任务取消信号。
type AsyncCancelEvent struct {
	Key    string
	Handle any
	Action string
}

// AsyncCanceller 可选：Handler 可真正取消外部异步任务。
type AsyncCanceller interface {
	CancelAsync(ctx context.Context, host *Host, key string, handle any)
}

type Outcome struct {
	Result *Result
	Park   *Park
	Async  *Async
}

// Handler 是一个动作实现。
type Handler interface {
	Execute(*ExecCtx) (Outcome, error)
}

// CancelHandler 可选：取消时尝试"正常返回"（工具被打断后返回结果）。
type CancelHandler interface {
	Cancel(*ExecCtx) (Outcome, bool)
}

// HookPoint 是扩展点。
type HookPoint string

const (
	HookBeforeAction   HookPoint = "before_action"
	HookBeforeWait     HookPoint = "before_wait"
	HookBeforeRetry    HookPoint = "before_retry"
	HookBeforeComplete HookPoint = "before_complete"
)

// HookCtx 传给 Hook。
type HookCtx struct {
	Inst *Instance
	Act  *Activation
}

// HookDecision 可否决当前动作（fail-closed）。
type HookDecision struct {
	Veto   bool
	Reason string
}

// Hook 是有序扩展：Priority 小者先执行，首个 Veto 短路。
type Hook struct {
	ID       string
	Point    HookPoint
	Priority int
	Fn       func(*HookCtx) HookDecision
}

// Policy 是节点/动作策略包（覆盖节点默认值）。
type Policy struct {
	Retry       *Retry
	Timeout     *time.Duration
	ExecTimeout *time.Duration
	Authorize   func(*ExecCtx) (allow bool, reason string)
}

// Engine 是单实例流程引擎（单写者）。
type Engine struct {
	Def      *Definition
	Handlers map[string]Handler
	Now      time.Time
	Inst     *Instance

	Hooks        []Hook
	Policies     map[string]Policy // key: node ID 或 action 名
	OnEvent      func(Event)       // 监听器（panic 被隔离）
	Host         *Host             // 多 Flow 运行时（可为 nil）
	Ctx          context.Context   // ExecCtx 的父 context
	RecordEvents bool              // 是否在 Instance.Events 保留历史（Runtime 关闭并走 sink）
	cancel       context.CancelFunc

	// MaxSteps 限制单次 Run 的最大推进步数（0=不限）。用于防住无等待的
	// 业务死循环；集成层应设置有限预算。
	MaxSteps int

	stepping bool

	// 活跃索引：避免 Step/waiterFor 每次扫描全部历史激活。
	pending      actHeap
	pendingSet   map[int64]bool
	waitIndex    map[string]int64
	mailboxByKey map[string][]Signal
	scopeActs    map[int64]map[int64]bool
	drainWait    int64
}

type actHeap []int64

func (h actHeap) Len() int           { return len(h) }
func (h actHeap) Less(i, j int) bool { return h[i] < h[j] }
func (h actHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *actHeap) Push(x any)        { *h = append(*h, x.(int64)) }
func (h *actHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// New 创建引擎（不启动实例）。
func New(def *Definition, handlers map[string]Handler, now time.Time) (*Engine, error) {
	if err := def.Validate(); err != nil {
		return nil, err
	}
	for id, n := range def.Nodes {
		if n.Kind == KindAction && handlers[n.Action] == nil {
			return nil, fmt.Errorf("flow: node %s has no handler %q", id, n.Action)
		}
	}
	if now.IsZero() {
		now = time.Unix(0, 0).UTC()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{
		Def: def, Handlers: handlers, Now: now, Ctx: ctx, cancel: cancel, RecordEvents: true,
		pendingSet: make(map[int64]bool), waitIndex: make(map[string]int64), mailboxByKey: make(map[string][]Signal), scopeActs: make(map[int64]map[int64]bool),
	}, nil
}

// SetContext 把 Engine 的 ExecCtx 绑定到驱动/轮次的父 context。
func (e *Engine) SetContext(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	e.Ctx, e.cancel = context.WithCancel(parent)
}

// CancelContext 只取消 ExecCtx 的 context，可安全地从其他 goroutine 调用；
// 引擎状态变更仍必须回到单写者循环。
func (e *Engine) CancelContext() {
	if e.cancel != nil {
		e.cancel()
	}
}

var instanceSeq uint64

// Start 创建实例并发出 Entry 激活；实例 ID 默认由 Definition ID + 全局序号
// 生成，保证同一模板的多个实例 FlowID 不冲突。需要固定 ID 时用 StartWithID。
func (e *Engine) Start(input any) error {
	id := fmt.Sprintf("%s#%d", e.Def.ID, atomic.AddUint64(&instanceSeq, 1))
	return e.StartWithID(id, input)
}

// StartWithID 用调用方提供的唯一 FlowID 启动实例（持久化/重放场景）。
func (e *Engine) StartWithID(id string, input any) error {
	if id == "" {
		return errors.New("flow: instance id is required")
	}
	if e.Inst != nil {
		return errors.New("flow: instance already started")
	}
	for id, n := range e.Def.Nodes {
		if n.Kind == KindAction && e.Handlers[n.Action] == nil {
			return fmt.Errorf("flow: node %s has no handler %q", id, n.Action)
		}
	}
	inst := &Instance{
		ID:        id,
		Def:       e.Def,
		Acts:      make(map[int64]*Activation),
		Scopes:    make(map[int64]*Scope),
		NextAct:   1,
		NextScope: 2,
		Seen:      make(map[string]bool),
		InFlight:  make(map[string]AsyncCall),
		Vars:      make(map[string]any),
	}
	root := &Scope{ID: 1}
	inst.Scopes[1] = root
	act := &Activation{ID: inst.NextAct, Node: e.Def.Entry, Status: ActPending, Input: input, Scope: 1}
	inst.NextAct++
	inst.Acts[act.ID] = act
	e.Inst = inst
	e.addScopeAct(1, act.ID)
	e.pushPending(act)
	e.event("flow_started", act, nil)
	return nil
}

// Deliver 投递一条外部信号；同 Dedupe 的信号只接受一次。
func (e *Engine) Deliver(sig Signal) error {
	if e.Inst == nil {
		return errors.New("flow: not started")
	}
	if sig.Key == "" {
		return errors.New("flow: signal without key")
	}
	if sig.Dedupe != "" && e.Inst.Seen[sig.Dedupe] {
		return nil
	}
	e.Inst.Seq++
	sig.Seq = e.Inst.Seq
	if sig.ReceivedAt.IsZero() {
		sig.ReceivedAt = e.Now
	}
	if sig.Dedupe != "" {
		e.Inst.Seen[sig.Dedupe] = true
	}
	if e.Inst.Done {
		e.Inst.Late = append(e.Inst.Late, sig)
		e.event("late_signal", nil, sig.Key)
		return nil
	}
	e.Inst.Mailbox = append(e.Inst.Mailbox, sig)
	e.mailboxByKey[sig.Key] = append(e.mailboxByKey[sig.Key], sig)
	return nil
}

// LateSignals 返回终态后到达/未消费的信号副本。
func (e *Engine) LateSignals() []Signal {
	if e.Inst == nil {
		return nil
	}
	return append([]Signal(nil), e.Inst.Late...)
}

// DrainLate 取走并清空 Late 信号。
func (e *Engine) DrainLate() []Signal {
	if e.Inst == nil {
		return nil
	}
	out := e.Inst.Late
	e.Inst.Late = nil
	return out
}

// Advance 推进虚拟时钟。
func (e *Engine) Advance(d time.Duration) {
	e.Now = e.Now.Add(d)
}

// Run 驱动引擎直到 idle（没有可推进的工作）。
func (e *Engine) Run() {
	steps := 0
	for e.Step() {
		steps++
		if e.MaxSteps > 0 && steps > e.MaxSteps {
			e.failFlow("run: max steps exceeded")
			return
		}
	}
}

// Step 推进一个工作单元：drain 对账 → 定时器 → 匹配信号 → 执行一个激活。
func (e *Engine) Step() (progress bool) {
	if e.Inst == nil || e.Inst.Done {
		return false
	}
	e.stepping = true
	defer func() {
		e.stepping = false
		if r := recover(); r != nil {
			e.failFlow(fmt.Sprintf("panic: %v", r))
			progress = true
		}
	}()
	e.wakeComplete()
	if e.fireTimer() {
		return true
	}
	if e.deliverSignal() {
		return true
	}
	return e.execOne()
}

func (e *Engine) execOne() bool {
	for len(e.pending) > 0 {
		id := heap.Pop(&e.pending).(int64)
		delete(e.pendingSet, id)
		act := e.Inst.Acts[id]
		if act == nil || act.Status != ActPending {
			continue
		}
		e.execute(act)
		return true
	}
	return false
}

func (e *Engine) rebuildIndexes() {
	e.pending = nil
	e.pendingSet = make(map[int64]bool)
	e.waitIndex = make(map[string]int64)
	e.scopeActs = make(map[int64]map[int64]bool)
	e.drainWait = 0
	for _, act := range e.Inst.Acts {
		e.addScopeAct(act.Scope, act.ID)
		switch act.Status {
		case ActPending:
			e.pendingSet[act.ID] = true
			e.pending = append(e.pending, act.ID)
		case ActWaiting:
			if act.WaitKey == drainWaitKey {
				if node := e.Def.Node(act.Node); node != nil && node.Kind == KindComplete {
					e.drainWait = act.ID
				}
				continue
			}
			if act.WaitKey == "" {
				continue
			}
			node := e.Def.Node(act.Node)
			if node != nil && (node.Kind == KindWait || node.Kind == KindAction) {
				e.waitIndex[act.WaitKey] = act.ID
			}
		}
	}
	heap.Init(&e.pending)
}

func (e *Engine) pushPending(act *Activation) {
	if act == nil || e.pendingSet[act.ID] {
		return
	}
	e.pendingSet[act.ID] = true
	heap.Push(&e.pending, act.ID)
}

func (e *Engine) execute(act *Activation) {
	node := e.Def.Node(act.Node)
	// Complete 是 idle/最后一轮文本后的收敛点：执行中工具容器非空则等待，
	// 不进入节点（避免重复 node_enter），容器清空后由调度器重新唤醒。
	if node.Kind == KindComplete && len(e.Inst.InFlight) > 0 {
		act.Status = ActWaiting
		act.WaitKey = drainWaitKey
		e.drainWait = act.ID
		e.event("wait_tools", act, len(e.Inst.InFlight))
		return
	}
	act.Status = ActRunning
	e.event("node_enter", act, nil)
	if e.aborted(act) {
		return
	}
	switch node.Kind {
	case KindEntry:
		e.complete(act, act.Input)
	case KindComplete:
		if d := e.runHooks(HookBeforeComplete, act); d != nil {
			act.Status = ActFailed
			e.failFlow("hook_veto: " + d.Reason)
			return
		}
		if e.aborted(act) {
			return
		}
		if orphan := e.orphanCheck(act); orphan != "" {
			act.Status = ActFailed
			e.failFlow(orphan)
			return
		}
		act.Status = ActCompleted
		act.Output = act.Input
		e.CancelContext()
		e.stashLate()
		e.Inst.Done = true
		e.Inst.Final = ActCompleted
		e.event("flow_completed", act, act.Input)
	case KindWait:
		if act.HasWake {
			out := act.Wake
			act.HasWake = false
			act.Wake = nil
			e.complete(act, out)
			return
		}
		e.enterWait(act, node, "", time.Time{})
	case KindAction:
		e.runAction(act, node)
	case KindFork:
		e.runFork(act, node)
	case KindJoin:
		// Join 只允许由 Fork 创建（waiting + 期望集合）；普通边直接到达
		// 没有对应 Fork，等待会永久悬挂，必须 fail-closed。
		e.failFlow("join " + act.Node + " reached without fork")
	}
}

func (e *Engine) runAction(act *Activation, node *Node) {
	if p := e.policyFor(node); p.Authorize != nil {
		ctx := &ExecCtx{Inst: e.Inst, Act: act, Host: e.Host, Context: e.Ctx}
		allow, reason := callAuthorize(p.Authorize, ctx)
		if e.aborted(act) {
			return
		}
		if !allow {
			e.fail(act, &ActionError{Code: "policy_denied: " + reason, Effect: EffectNone})
			return
		}
	}
	if d := e.runHooks(HookBeforeAction, act); d != nil {
		e.fail(act, &ActionError{Code: "hook_veto: " + d.Reason, Effect: EffectNone})
		return
	}
	if e.aborted(act) {
		return
	}
	h := e.Handlers[node.Action]
	if h == nil {
		e.fail(act, &ActionError{Code: "no handler: " + node.Action, Effect: EffectNone})
		return
	}
	base := e.Ctx
	if base == nil {
		base = context.Background()
	}
	execCtx := &ExecCtx{Inst: e.Inst, Act: act, Wake: act.Wake, HasWake: act.HasWake, Checkpoint: act.Checkpoint, Host: e.Host, Context: base}
	if p := e.policyFor(node); p.ExecTimeout != nil && *p.ExecTimeout > 0 {
		var cancel context.CancelFunc
		execCtx.Context, cancel = context.WithTimeout(base, *p.ExecTimeout)
		defer cancel()
	}
	out, err := callHandler(h, execCtx)
	if ctxErr := execCtx.Context.Err(); ctxErr != nil {
		// 超时/取消优先于 Handler 返回的错误：副作用是否发生未知，不能按普通
		// retryable error 处理。
		e.fail(act, &ActionError{Code: "handler context: " + ctxErr.Error(), Effect: EffectUnknown})
		return
	}
	act.HasWake = false
	act.Wake = nil
	if e.aborted(act) {
		return
	}
	if err != nil {
		e.fail(act, asActionError(err))
		return
	}
	n := 0
	if out.Result != nil {
		n++
	}
	if out.Park != nil {
		n++
	}
	if out.Async != nil {
		n++
	}
	if n > 1 {
		e.fail(act, &ActionError{Code: "multiple outcomes", Effect: EffectNone})
		return
	}
	if out.Async != nil {
		key := out.Async.Key
		if key == "" {
			e.fail(act, &ActionError{Code: "async without key", Effect: EffectNone})
			return
		}
		if _, ok := e.Inst.InFlight[key]; ok {
			e.fail(act, &ActionError{Code: "duplicate async key: " + key, Effect: EffectNone})
			return
		}
		if w := e.waiterFor(key); w != nil {
			e.fail(act, &ActionError{Code: "async key conflicts with active wait: " + key, Effect: EffectNone})
			return
		}
		handle := out.Async.Output
		if handle == nil {
			handle = key
		}
		e.Inst.InFlight[key] = AsyncCall{Handle: handle, Scope: act.Scope, Action: node.Action, StartedAt: e.Now}
		e.event("async_started", act, key)
		e.complete(act, handle)
		return
	}
	if out.Park != nil {
		act.Checkpoint = out.Park.Checkpoint
		e.enterWait(act, node, out.Park.Key, out.Park.Deadline)
		return
	}
	if out.Result == nil {
		e.fail(act, &ActionError{Code: "nil result", Effect: EffectNone})
		return
	}
	e.complete(act, out.Result.Output)
}

func (e *Engine) enterWait(act *Activation, node *Node, key string, deadline time.Time) {
	if d := e.runHooks(HookBeforeWait, act); d != nil {
		e.fail(act, &ActionError{Code: "hook_veto: " + d.Reason, Effect: EffectNone})
		return
	}
	if e.aborted(act) {
		return
	}
	timeout := node.Timeout
	if p := e.policyFor(node); p.Timeout != nil {
		timeout = *p.Timeout
	}
	e.removeTimers(act.ID, "wait")
	if key == "" {
		if node.Key != nil {
			k, reason := callKey(node.Key, e.Inst, act)
			if reason != "" {
				e.fail(act, &ActionError{Code: reason, Effect: EffectNone})
				return
			}
			key = k
		} else if node.Kind == KindWait {
			key = act.Node
		}
	}
	if e.aborted(act) {
		return
	}
	if key == drainWaitKey {
		e.fail(act, &ActionError{Code: "reserved wait key: " + drainWaitKey, Effect: EffectNone})
		return
	}
	if key == "" && deadline.IsZero() && timeout <= 0 {
		e.fail(act, &ActionError{Code: "wait without key or timeout", Effect: EffectNone})
		return
	}
	if key != "" {
		if _, ok := e.Inst.InFlight[key]; ok {
			e.fail(act, &ActionError{Code: "wait key conflicts with in-flight tool: " + key, Effect: EffectNone})
			return
		}
		if w := e.waiterFor(key); w != nil && w.ID != act.ID {
			e.fail(act, &ActionError{Code: "duplicate wait key: " + key, Effect: EffectNone})
			return
		}
	}
	act.Status = ActWaiting
	act.WaitDeadline = deadline
	act.WaitKey = key
	if key != "" {
		e.waitIndex[key] = act.ID
	}
	if deadline.IsZero() && timeout > 0 {
		deadline = e.Now.Add(timeout)
		act.WaitDeadline = deadline
	}
	if !deadline.IsZero() {
		e.addTimer(Timer{At: deadline, Act: act.ID, Kind: "wait"})
	}
	e.event("wait_enter", act, key)
}

func (e *Engine) complete(act *Activation, output any) {
	if terminal(act.Status) {
		return
	}
	act.Status = ActCompleted
	act.Output = output
	act.Error = ""
	e.unindexWait(act)
	act.WaitKey = ""
	e.removeTimers(act.ID, "")
	e.event("node_exit", act, output)
	e.follow(act, output)
}

func (e *Engine) follow(act *Activation, output any) {
	if e.Inst.Done {
		return
	}
	node := e.Def.Node(act.Node)
	if node.Kind == KindComplete {
		return
	}
	target, condErr := forwardTarget(node, e.Inst)
	if condErr != "" {
		e.failFlow(condErr)
		return
	}
	if act.JoinID != "" && target == act.JoinID {
		if act.JoinAct == 0 {
			e.failFlow("join identity missing for " + act.Node)
			return
		}
		e.joinArrive(act.JoinAct, act.Branch, output)
		return
	}
	if target == "" {
		e.failFlow("no forward edge from " + act.Node)
		return
	}
	if e.scopeCancelled(act.Scope) {
		if act.JoinID != "" && act.JoinAct != 0 {
			e.joinArrive(act.JoinAct, act.Branch, CancelledResult{})
		}
		return
	}
	child := e.newActivation(target, act.Scope, act.Branch, act.JoinID, output)
	child.JoinAct = act.JoinAct
	child.Status = ActPending
}

func (e *Engine) newActivation(nodeID string, scope, branch int64, joinID string, input any) *Activation {
	act := &Activation{
		ID:     e.Inst.NextAct,
		Node:   nodeID,
		Status: ActPending,
		Input:  input,
		Scope:  scope,
		Branch: branch,
		JoinID: joinID,
	}
	e.Inst.NextAct++
	e.Inst.Acts[act.ID] = act
	e.addScopeAct(scope, act.ID)
	e.pushPending(act)
	return act
}

func (e *Engine) addScopeAct(scope, actID int64) {
	m := e.scopeActs[scope]
	if m == nil {
		m = make(map[int64]bool)
		e.scopeActs[scope] = m
	}
	m[actID] = true
}

func (e *Engine) unindexWait(act *Activation) {
	if act == nil || act.WaitKey == "" {
		return
	}
	if id, ok := e.waitIndex[act.WaitKey]; ok && id == act.ID {
		delete(e.waitIndex, act.WaitKey)
	}
}

func (e *Engine) scopeCancelled(id int64) bool {
	sc := e.Inst.Scopes[id]
	return sc != nil && sc.Cancelled
}

// aborted 用于用户回调（event/hook/policy/fanout/handler）返回后：回调里
// 可能直接调用了 CancelFlow/CancelActivation，当前 Step 必须立刻停手。
func (e *Engine) aborted(act *Activation) bool {
	return e.Inst.Done || terminal(act.Status) || e.scopeCancelled(act.Scope)
}

func (e *Engine) newScope(parent int64) *Scope {
	sc := &Scope{ID: e.Inst.NextScope, Parent: parent}
	e.Inst.NextScope++
	e.Inst.Scopes[sc.ID] = sc
	if p := e.Inst.Scopes[parent]; p != nil {
		p.Children = append(p.Children, sc.ID)
	}
	return sc
}

func (e *Engine) runFork(act *Activation, node *Node) {
	var branches []Edge
	if node.Fanout != nil {
		var reason string
		branches, reason = callFanout(node.Fanout, e.Inst, act)
		if reason != "" {
			e.fail(act, &ActionError{Code: reason, Effect: EffectNone})
			return
		}
	} else {
		var reason string
		branches, reason = selectBranches(node, e.Inst)
		if reason != "" {
			e.fail(act, &ActionError{Code: reason, Effect: EffectNone})
			return
		}
	}
	if e.aborted(act) {
		return
	}
	kept := make([]Edge, 0, len(branches))
	for _, edge := range branches {
		if edge.Kind == EdgeError {
			continue
		}
		if e.Def.Node(edge.To) == nil {
			e.fail(act, &ActionError{Code: "fork branch to unknown " + edge.To, Effect: EffectNone})
			return
		}
		kept = append(kept, edge)
	}
	branches = kept
	if len(branches) == 0 {
		e.fail(act, &ActionError{Code: "fork selected no branches", Effect: EffectNone})
		return
	}
	if node.Join == "" {
		// 条件/分离分支：没有自己的同步点。若当前激活本身属于外层 Join，
		// 则把外层分支槽位交给每个子 token（删除自身、登记子激活），
		// 否则外层 Join 会永远等一个不会到达的分支。
		if act.JoinID != "" {
			if act.JoinAct == 0 {
				e.failFlow("join identity missing for " + act.Node)
				return
			}
			outer := e.Inst.Acts[act.JoinAct]
			if outer == nil {
				e.failFlow("outer join activation missing for " + act.Node)
				return
			}
			delete(outer.JoinExpected, act.Branch)
			for _, edge := range branches {
				child := e.newActivation(edge.To, act.Scope, 0, act.JoinID, act.Input)
				child.JoinAct = act.JoinAct
				child.Branch = child.ID
				child.Status = ActPending
				outer.JoinExpected[child.ID] = true
			}
		} else {
			for _, edge := range branches {
				child := e.newActivation(edge.To, act.Scope, 0, "", act.Input)
				child.Status = ActPending
			}
		}
		act.Status = ActCompleted
		e.event("fork", act, len(branches))
		return
	}
	sc := e.newScope(act.Scope)
	// Join 激活继承 Fork 激活在外层 Join 中的分支身份；它结束后作为
	// 单个 token 向外层报到。
	join := e.newActivation(node.Join, act.Scope, act.Branch, act.JoinID, nil)
	join.JoinAct = act.JoinAct
	join.Status = ActWaiting
	join.JoinExpected = make(map[int64]bool, len(branches))
	join.JoinArrived = make(map[int64]any, len(branches))
	join.JoinScope = sc.ID
	for _, edge := range branches {
		child := e.newActivation(edge.To, sc.ID, 0, node.Join, act.Input)
		child.JoinAct = join.ID
		child.Branch = child.ID
		child.Status = ActPending
		join.JoinExpected[child.ID] = true
	}
	act.Status = ActCompleted
	e.event("fork", act, len(branches))
}

func (e *Engine) joinArrive(joinAct, branch int64, output any) {
	join := e.Inst.Acts[joinAct]
	if join == nil || join.Status != ActWaiting {
		return
	}
	if _, ok := join.JoinExpected[branch]; !ok {
		return
	}
	if join.JoinArrived == nil {
		join.JoinArrived = make(map[int64]any)
	}
	if _, ok := join.JoinArrived[branch]; ok {
		return
	}
	join.JoinArrived[branch] = output
	e.event("join_arrive", join, branch)
	node := e.Def.Node(join.Node)
	if node.JoinMode != JoinAny && len(join.JoinArrived) < len(join.JoinExpected) {
		return
	}
	join.Status = ActCompleted
	join.WaitKey = ""
	join.Output = JoinOutput(join.JoinArrived)
	// 输出已持有结果；释放 Join 期望/到达 map，避免 checkpoint 三份重复载荷。
	join.JoinExpected = nil
	join.JoinArrived = nil
	if node.JoinMode == JoinAny && join.JoinScope != 0 {
		e.cancelScope(join.JoinScope)
	}
	e.event("node_exit", join, join.Output)
	e.follow(join, join.Output)
}

// CancelActivation 取消一个激活：优先让 Handler 正常返回（工具被打断），
// 否则 settle cancelled；若在分支中则向 Join 报到，避免悬挂。取消 Join
// 激活时一并取消它的分支作用域。
func (e *Engine) CancelActivation(id int64) {
	if e.Inst == nil {
		return
	}
	if act := e.Inst.Acts[id]; act != nil && !terminal(act.Status) {
		if node := e.Def.Node(act.Node); node != nil && node.Kind == KindJoin && act.JoinScope != 0 {
			e.cancelScope(act.JoinScope)
		}
	}
	e.cancelActivation(id)
	e.settleIfStalled()
}

// CancelScope 级联取消一个作用域。根作用域（1）等价于取消整个 Flow。
func (e *Engine) CancelScope(id int64) {
	if e.Inst == nil {
		return
	}
	if id == 1 {
		e.CancelFlow()
		return
	}
	e.cancelScope(id)
	e.settleIfStalled()
}

// settleIfStalled：取消后如果已没有任何可推进状态，Flow 不能悬在
// Done=false/Final=""；否则 Session 会永远 Active，快照也会变成僵尸。
func (e *Engine) settleIfStalled() {
	if e.Inst == nil || e.Inst.Done || len(e.Inst.Timers) > 0 || len(e.Inst.InFlight) > 0 {
		return
	}
	for _, act := range e.Inst.Acts {
		switch act.Status {
		case ActPending, ActRunning, ActWaiting:
			return
		}
	}
	e.waitIndex = make(map[string]int64)
	e.scopeActs = make(map[int64]map[int64]bool)
	e.pending = nil
	e.pendingSet = make(map[int64]bool)
	e.drainWait = 0
	e.stashLate()
	e.Inst.Done = true
	e.Inst.Final = ActCancelled
	e.event("flow_cancelled", nil, "cancelled")
}

// CancelFlow 取消整个 Flow：级联取消所有作用域，未终态激活统一 settle cancelled，
// Flow 进入 cancelled 终态（不再等待 Complete）。
func (e *Engine) CancelFlow() {
	if e.Inst == nil || e.Inst.Done {
		return
	}
	// 先置终态：cancelScope → CancelHandler → complete/follow 不能再派生，
	// OnEvent 里的重入取消也会立即返回。
	e.CancelContext()
	e.Inst.Done = true
	e.Inst.Final = ActCancelled
	e.cancelScope(1)
	for _, act := range e.Inst.Acts {
		if !terminal(act.Status) {
			act.Status = ActCancelled
			act.WaitKey = ""
		}
	}
	for _, key := range e.sortedInFlightKeys() {
		e.cancelAsync(key, e.Inst.InFlight[key])
	}
	e.Inst.InFlight = map[string]AsyncCall{}
	e.Inst.Timers = nil
	e.mailboxByKey = make(map[string][]Signal)
	e.waitIndex = make(map[string]int64)
	e.scopeActs = make(map[int64]map[int64]bool)
	e.pending = nil
	e.pendingSet = make(map[int64]bool)
	e.drainWait = 0
	e.stashLate()
	e.event("flow_cancelled", nil, nil)
}

func (e *Engine) cancelActivation(id int64) {
	act := e.Inst.Acts[id]
	if act == nil || terminal(act.Status) {
		return
	}
	node := e.Def.Node(act.Node)
	if h := e.Handlers[node.Action]; h != nil {
		if ch, ok := h.(CancelHandler); ok {
			out, handled := callCancel(ch, &ExecCtx{Inst: e.Inst, Act: act, Checkpoint: act.Checkpoint, Host: e.Host, Context: e.Ctx})
			if handled && out.Result != nil {
				act.WaitKey = ""
				e.complete(act, out.Result.Output)
				return
			}
		}
	}
	act.Status = ActCancelled
	act.Error = "cancelled"
	e.unindexWait(act)
	if e.drainWait == act.ID {
		e.drainWait = 0
	}
	act.WaitKey = ""
	e.removeTimers(act.ID, "")
	e.event("node_exit", act, "cancelled")
	if act.JoinID != "" && act.JoinAct != 0 {
		e.joinArrive(act.JoinAct, act.Branch, CancelledResult{})
	}
}

func (e *Engine) cancelScope(id int64) {
	sc := e.Inst.Scopes[id]
	if sc == nil || sc.Cancelled {
		return
	}
	sc.Cancelled = true
	ids := make([]int64, 0, len(e.scopeActs[id]))
	for aid := range e.scopeActs[id] {
		ids = append(ids, aid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, aid := range ids {
		if act := e.Inst.Acts[aid]; act != nil && act.Scope == id {
			e.cancelActivation(aid)
			e.removeTimers(aid, "")
		}
	}
	delete(e.scopeActs, id)
	for _, key := range e.sortedInFlightKeys() {
		call := e.Inst.InFlight[key]
		if call.Scope == id {
			e.cancelAsync(key, call)
		}
	}
	for _, child := range sc.Children {
		e.cancelScope(child)
	}
}

func (e *Engine) fail(act *Activation, ae *ActionError) {
	if terminal(act.Status) {
		return
	}
	act.Error = ae.Code
	// unknown：不得重试（除非幂等），显式终态。
	if ae.Effect == EffectUnknown {
		node := e.Def.Node(act.Node)
		if node.Idempotent && ae.Retryable {
			retry := node.Retry
			if p := e.policyFor(node); p.Retry != nil {
				retry = *p.Retry
			}
			if retry.MaxAttempts > act.Attempt+1 {
				if d := e.runHooks(HookBeforeRetry, act); d == nil {
					e.scheduleRetry(act, retry)
					return
				}
			}
		}
		act.Status = ActUnknown
		e.Inst.Final = ActUnknown
		e.event("node_exit", act, "unknown")
		e.failFlow("unknown effect: " + ae.Code)
		return
	}
	node := e.Def.Node(act.Node)
	retry := node.Retry
	if p := e.policyFor(node); p.Retry != nil {
		retry = *p.Retry
	}
	if ae.Retryable && retry.MaxAttempts > act.Attempt+1 && ae.Effect != EffectApplied {
		if d := e.runHooks(HookBeforeRetry, act); d == nil {
			e.scheduleRetry(act, retry)
			return
		}
	}
	act.Status = ActFailed
	e.event("node_exit", act, ae.Code)
	// on_error 边优先。
	for _, edge := range node.Edges {
		if edge.Kind == EdgeError {
			if e.scopeCancelled(act.Scope) {
				if act.JoinID != "" && act.JoinAct != 0 {
					e.joinArrive(act.JoinAct, act.Branch, FailResult{Error: ae.Code})
				}
				return
			}
			child := e.newActivation(edge.To, act.Scope, act.Branch, act.JoinID, ae.Code)
			child.JoinAct = act.JoinAct
			child.Status = ActPending
			return
		}
	}
	if act.JoinID != "" && act.JoinAct != 0 {
		e.joinArrive(act.JoinAct, act.Branch, FailResult{Error: ae.Code})
		return
	}
	e.failFlow(ae.Code)
}

func (e *Engine) scheduleRetry(act *Activation, retry Retry) {
	act.Attempt++
	act.Status = ActWaiting
	act.WaitKey = ""
	backoff := retry.Backoff
	if backoff <= 0 {
		backoff = time.Millisecond
	}
	delay := backoff
	for i := 1; i < act.Attempt; i++ {
		delay *= 2
	}
	act.NextRetry = e.Now.Add(delay)
	e.addTimer(Timer{At: act.NextRetry, Act: act.ID, Kind: "retry"})
	e.event("retry", act, act.Attempt)
}

func (e *Engine) failFlow(reason string) {
	if e.Inst.Done {
		return
	}
	e.CancelContext()
	e.Inst.Done = true
	if e.Inst.Final == "" {
		e.Inst.Final = ActFailed
	}
	if e.Inst.FinalReason == "" {
		e.Inst.FinalReason = reason
	}
	// teardown 必达：先标记所有作用域已取消（阻止 CancelHandler 正常返回后
	// 再派生新激活），再按 ID 顺序给非终态激活一次取消/清理机会。
	for _, sc := range e.Inst.Scopes {
		sc.Cancelled = true
	}
	ids := make([]int64, 0, len(e.Inst.Acts))
	for id := range e.Inst.Acts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if act := e.Inst.Acts[id]; act != nil && !terminal(act.Status) {
			e.cancelActivation(id)
			e.removeTimers(id, "")
		}
	}
	// 兜底：任何仍未终态的激活统一 settle，终态不变量不允许遗留 token。
	for _, act := range e.Inst.Acts {
		if terminal(act.Status) {
			continue
		}
		act.Status = ActCancelled
		act.Error = "flow failed: " + reason
		act.WaitKey = ""
	}
	for _, key := range e.sortedInFlightKeys() {
		e.cancelAsync(key, e.Inst.InFlight[key])
	}
	e.Inst.InFlight = map[string]AsyncCall{}
	e.Inst.Timers = nil
	e.mailboxByKey = make(map[string][]Signal)
	e.waitIndex = make(map[string]int64)
	e.scopeActs = make(map[int64]map[int64]bool)
	e.pending = nil
	e.pendingSet = make(map[int64]bool)
	e.drainWait = 0
	e.stashLate()
	e.event("flow_failed", nil, reason)
}

func (e *Engine) fireTimer() bool {
	if len(e.Inst.Timers) == 0 {
		return false
	}
	idx := -1
	for i, t := range e.Inst.Timers {
		if t.At.After(e.Now) {
			continue
		}
		if idx == -1 || t.At.Before(e.Inst.Timers[idx].At) {
			idx = i
		}
	}
	if idx == -1 {
		return false
	}
	t := e.Inst.Timers[idx]
	e.Inst.Timers = append(e.Inst.Timers[:idx], e.Inst.Timers[idx+1:]...)
	act := e.Inst.Acts[t.Act]
	if act == nil || terminal(act.Status) {
		return true
	}
	if t.Kind == "retry" {
		if act.Status == ActWaiting && act.WaitKey == "" {
			act.Status = ActPending
			act.NextRetry = time.Time{}
			e.pushPending(act)
		}
		return true
	}
	// 信号可能先于定时器到达：等待已被唤醒（pending）或取消/完成，该 wait
	// 定时器已作废。空 key 的 sleep 仍处于 waiting，必须正常触发超时。
	if act.Status != ActWaiting {
		return true
	}
	// 信号在 deadline 之前已到达（只是尚未被调度消费）→ 信号赢，超时作废。
	if e.signalBeforeDeadline(act) {
		return true
	}
	node := e.Def.Node(act.Node)
	if node.TimeoutResult != nil {
		out, reason := callTimeout(node.TimeoutResult, e.Inst, act)
		if reason != "" {
			act.WaitKey = ""
			e.fail(act, &ActionError{Code: reason, Effect: EffectNone})
			return true
		}
		act.WaitKey = ""
		e.complete(act, out)
		return true
	}
	act.WaitKey = ""
	e.fail(act, &ActionError{Code: "timeout", Effect: EffectNone})
	return true
}

func (e *Engine) signalBeforeDeadline(act *Activation) bool {
	if act.WaitDeadline.IsZero() {
		return false
	}
	for _, sig := range e.mailboxByKey[act.WaitKey] {
		if sig.ReceivedAt.IsZero() || !sig.ReceivedAt.After(act.WaitDeadline) {
			return true
		}
	}
	return false
}

func (e *Engine) deliverSignal() bool {
	keys := make([]string, 0, len(e.mailboxByKey))
	for key, q := range e.mailboxByKey {
		if len(q) > 0 {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		return e.mailboxByKey[keys[i]][0].Seq < e.mailboxByKey[keys[j]][0].Seq
	})
	for _, key := range keys {
		q := e.mailboxByKey[key]
		if len(q) == 0 {
			continue
		}
		sig := q[0]
		if _, ok := e.Inst.InFlight[key]; ok {
			// detach ack 不是异步结果，不能清空 InFlight；Async 父没有等待激活，
			// 丢弃 ack 并继续等最终 result（普通 Park 父由 waiter 分支消费 ack）。
			if isToolFlowAckSignal(sig.Payload) {
				e.popMailbox(key)
				e.event("tool_detached_ack", nil, key)
				return true
			}
			delete(e.Inst.InFlight, key)
			if e.Inst.Vars == nil {
				e.Inst.Vars = map[string]any{}
			}
			e.Inst.Vars[key] = sig.Payload
			e.popMailbox(key)
			e.event("async_done", nil, key)
			if len(e.Inst.InFlight) == 0 {
				e.wakeComplete()
				e.settleIfStalled()
			}
			return true
		}
		act := e.waiterFor(key)
		if act == nil {
			continue
		}
		e.popMailbox(key)
		act.WaitKey = ""
		act.WaitDeadline = time.Time{}
		act.Wake = sig.Payload
		act.HasWake = true
		act.Status = ActPending
		e.unindexWait(act)
		e.pushPending(act)
		e.removeTimers(act.ID, "wait")
		e.event("signal", act, key)
		return true
	}
	return false
}

func (e *Engine) popMailbox(key string) {
	q := e.mailboxByKey[key]
	if len(q) == 0 {
		return
	}
	sig := q[0]
	if len(q) == 1 {
		delete(e.mailboxByKey, key)
	} else {
		e.mailboxByKey[key] = q[1:]
	}
	for i, s := range e.Inst.Mailbox {
		if s.Seq == sig.Seq {
			e.Inst.Mailbox = append(e.Inst.Mailbox[:i], e.Inst.Mailbox[i+1:]...)
			break
		}
	}
}

func (e *Engine) wakeComplete() {
	if e.drainWait == 0 || len(e.Inst.InFlight) > 0 {
		return
	}
	act := e.Inst.Acts[e.drainWait]
	if act == nil || act.Status != ActWaiting || act.WaitKey != drainWaitKey || act.Node != e.Def.Complete {
		e.drainWait = 0
		return
	}
	for _, other := range e.Inst.Acts {
		if other.ID == act.ID || terminal(other.Status) {
			continue
		}
		return // 还有其他活动激活，等它们终态后再次检查
	}
	act.Status = ActPending
	act.WaitKey = ""
	e.drainWait = 0
	e.pushPending(act)
	e.event("wait_tools_done", act, nil)
}

// WaiterForKey 报告当前是否有 Wait/Park 在等该 key（供 Host 路由插话）。
func (e *Engine) WaiterForKey(key string) bool { return e.waiterFor(key) != nil }

// HasQueuedSignal 报告 mailbox/Late 中是否已有该 key 的信号（恢复对账去重）。
func (e *Engine) HasQueuedSignal(key string) bool {
	if len(e.mailboxByKey[key]) > 0 {
		return true
	}
	for _, sig := range e.Inst.Late {
		if sig.Key == key {
			return true
		}
	}
	return false
}

// HasInFlight 报告 key 是否在异步工具容器中。
func (e *Engine) HasInFlight(key string) bool {
	_, ok := e.Inst.InFlight[key]
	return ok
}

func (e *Engine) waiterFor(key string) *Activation {
	if key == "" {
		return nil
	}
	id, ok := e.waitIndex[key]
	if !ok {
		return nil
	}
	act := e.Inst.Acts[id]
	if act == nil || act.Status != ActWaiting || act.WaitKey != key {
		delete(e.waitIndex, key)
		return nil
	}
	node := e.Def.Node(act.Node)
	if node == nil || (node.Kind != KindWait && node.Kind != KindAction) {
		delete(e.waitIndex, key)
		return nil
	}
	return act
}

func (e *Engine) addTimer(t Timer) {
	e.Inst.Timers = append(e.Inst.Timers, t)
	sort.Slice(e.Inst.Timers, func(i, j int) bool { return e.Inst.Timers[i].At.Before(e.Inst.Timers[j].At) })
}

// removeTimers 删除某激活的指定类型定时器（信号先到 → 等待定时器作废）。
// cancelAsync 删除在途工具并通知外部取消适配器；适配器 panic 被隔离。
func (e *Engine) sortedInFlightKeys() []string {
	keys := make([]string, 0, len(e.Inst.InFlight))
	for key := range e.Inst.InFlight {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (e *Engine) cancelAsync(key string, call AsyncCall) {
	delete(e.Inst.InFlight, key)
	e.event("async_cancelled", nil, AsyncCancelEvent{Key: key, Handle: call.Handle, Action: call.Action})
	if h := e.Handlers[call.Action]; h != nil {
		if c, ok := h.(AsyncCanceller); ok {
			func() {
				defer func() { _ = recover() }()
				c.CancelAsync(e.Ctx, e.Host, key, call.Handle)
			}()
		}
	}
}

// stashLate 把终态时仍未消费的 mailbox 信号移入 Late，供驱动层做
// late_result/dead-letter，不能静默丢弃。
func (e *Engine) stashLate() {
	if len(e.Inst.Mailbox) == 0 {
		return
	}
	e.Inst.Late = append(e.Inst.Late, e.Inst.Mailbox...)
	e.Inst.Mailbox = nil
	e.mailboxByKey = make(map[string][]Signal)
}

func (e *Engine) removeTimers(actID int64, kind string) {
	out := e.Inst.Timers[:0]
	for _, t := range e.Inst.Timers {
		if t.Act == actID && (kind == "" || t.Kind == kind) {
			continue
		}
		out = append(out, t)
	}
	e.Inst.Timers = out
}

func callHandler(h Handler, ctx *ExecCtx) (out Outcome, err error) {
	defer func() {
		if r := recover(); r != nil {
			out = Outcome{}
			err = &ActionError{Code: fmt.Sprintf("handler panic: %v", r), Effect: EffectUnknown}
		}
	}()
	return h.Execute(ctx)
}

func callCancel(h CancelHandler, ctx *ExecCtx) (out Outcome, handled bool) {
	defer func() {
		if recover() != nil {
			out, handled = Outcome{}, false
		}
	}()
	return h.Cancel(ctx)
}

func callHook(h Hook, ctx *HookCtx) (d HookDecision, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			d = HookDecision{Veto: true, Reason: fmt.Sprintf("hook panic: %v", r)}
			panicked = true
		}
	}()
	return h.Fn(ctx), false
}

func callAuthorize(fn func(*ExecCtx) (bool, string), ctx *ExecCtx) (allow bool, reason string) {
	defer func() {
		if r := recover(); r != nil {
			allow, reason = false, fmt.Sprintf("authorize panic: %v", r)
		}
	}()
	return fn(ctx)
}

func callFanout(fn func(*Instance, *Activation) []Edge, inst *Instance, act *Activation) (edges []Edge, reason string) {
	defer func() {
		if r := recover(); r != nil {
			edges, reason = nil, fmt.Sprintf("fanout panic: %v", r)
		}
	}()
	return fn(inst, act), ""
}

func callKey(fn func(*Instance, *Activation) string, inst *Instance, act *Activation) (key string, reason string) {
	defer func() {
		if r := recover(); r != nil {
			key, reason = "", fmt.Sprintf("wait key panic: %v", r)
		}
	}()
	return fn(inst, act), ""
}

func callCond(fn func(*Instance) bool, inst *Instance) (ok bool, reason string) {
	if fn == nil {
		return true, ""
	}
	defer func() {
		if r := recover(); r != nil {
			ok, reason = false, fmt.Sprintf("condition panic: %v", r)
		}
	}()
	return fn(inst), ""
}

func callTimeout(fn func(*Instance, *Activation) any, inst *Instance, act *Activation) (out any, reason string) {
	defer func() {
		if r := recover(); r != nil {
			out, reason = nil, fmt.Sprintf("timeout result panic: %v", r)
		}
	}()
	return fn(inst, act), ""
}

func (e *Engine) event(typ string, act *Activation, data any) {
	ev := Event{Type: typ, Data: data}
	if act != nil {
		ev.Act = act.ID
		ev.Node = act.Node
	}
	if e.RecordEvents {
		e.Inst.Events = append(e.Inst.Events, ev)
	}
	if e.OnEvent != nil {
		func() {
			defer func() { _ = recover() }()
			e.OnEvent(ev)
		}()
	}
}

func (e *Engine) policyFor(node *Node) Policy {
	if e.Policies == nil {
		return Policy{}
	}
	if p, ok := e.Policies[node.ID]; ok {
		return p
	}
	if p, ok := e.Policies[node.Action]; ok {
		return p
	}
	return Policy{}
}

func (e *Engine) runHooks(point HookPoint, act *Activation) *HookDecision {
	if len(e.Hooks) == 0 {
		return nil
	}
	hs := append([]Hook(nil), e.Hooks...)
	sort.SliceStable(hs, func(i, j int) bool { return hs[i].Priority < hs[j].Priority })
	for _, h := range hs {
		if h.Point != point || h.Fn == nil {
			continue
		}
		d, panicked := callHook(h, &HookCtx{Inst: e.Inst, Act: act})
		if panicked {
			return &HookDecision{Veto: true, Reason: d.Reason}
		}
		if d.Veto {
			return &d
		}
	}
	return nil
}

func (e *Engine) orphanCheck(complete *Activation) string {
	for _, a := range e.Inst.Acts {
		if a.ID == complete.ID {
			continue
		}
		if !terminal(a.Status) {
			return fmt.Sprintf("orphan activation %d (%s)", a.ID, a.Node)
		}
	}
	for key := range e.Inst.InFlight {
		return "orphan in-flight tool: " + key
	}
	return ""
}

func terminal(s ActStatus) bool {
	switch s {
	case ActCompleted, ActFailed, ActCancelled, ActUnknown:
		return true
	}
	return false
}

func asActionError(err error) *ActionError {
	var ae *ActionError
	if errors.As(err, &ae) {
		return ae
	}
	return &ActionError{Code: err.Error(), Effect: EffectNone}
}

func selectBranches(node *Node, inst *Instance) ([]Edge, string) {
	var out []Edge
	forward := func(e Edge) bool { return e.Kind != EdgeError }
	cond := func(e Edge) (bool, string) {
		return callCond(e.Cond, inst)
	}
	switch node.ForkMode {
	case ForkExclusive:
		for _, e := range node.Edges {
			if !forward(e) {
				continue
			}
			ok, reason := cond(e)
			if reason != "" {
				return nil, reason
			}
			if e.Cond == nil || ok {
				return []Edge{e}, ""
			}
		}
	case ForkInclusive:
		for _, e := range node.Edges {
			if !forward(e) {
				continue
			}
			ok, reason := cond(e)
			if reason != "" {
				return nil, reason
			}
			if e.Cond == nil || ok {
				out = append(out, e)
			}
		}
		if len(out) == 0 {
			for _, e := range node.Edges {
				if forward(e) && e.Cond == nil {
					out = append(out, e)
				}
			}
		}
	default: // parallel
		for _, e := range node.Edges {
			if forward(e) {
				out = append(out, e)
			}
		}
	}
	return out, ""
}

func forwardTarget(node *Node, inst *Instance) (string, string) {
	for _, e := range node.Edges {
		if e.Kind == EdgeError {
			continue
		}
		ok, reason := callCond(e.Cond, inst)
		if reason != "" {
			return "", reason
		}
		if e.Cond == nil || ok {
			return e.To, ""
		}
	}
	return "", ""
}

// SnapshotSchemaVersion 是快照结构版本；升级字段时必须递增并迁移。
const SnapshotSchemaVersion = 2

// Snapshot 是引擎的可序列化状态（不含 Definition / Handler）。
// 生命周期事件是实时流，不进入快照（避免 checkpoint 随历史线性增长）；
// 审计/投影由 OnEvent sink 负责。
type Snapshot struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Now           time.Time            `json:"now,omitzero"`
	FlowID        string               `json:"flowId"`
	DefID         string               `json:"defId"`
	Version       int                  `json:"version"`
	NextAct       int64                `json:"nextAct"`
	NextScope     int64                `json:"nextScope"`
	Seq           uint64               `json:"seq,omitempty"`
	Acts          []Activation         `json:"acts,omitempty"`
	Scopes        []Scope              `json:"scopes,omitempty"`
	Mailbox       []Signal             `json:"mailbox,omitempty"`
	Late          []Signal             `json:"late,omitempty"`
	Seen          map[string]bool      `json:"seen,omitempty"`
	InFlight      map[string]AsyncCall `json:"inFlight,omitempty"`
	Vars          map[string]any       `json:"vars,omitempty"`
	Timers        []Timer              `json:"timers,omitempty"`
	Done          bool                 `json:"done,omitempty"`
	Final         ActStatus            `json:"final,omitempty"`
	FinalReason   string               `json:"finalReason,omitempty"`
}

// CompactHistory 裁剪不影响执行的终态历史激活：保留非终态激活、Complete、
// 仍被 Join 期望/到达集合或 JoinAct 引用的激活，以及它们的作用域。
// 用于“等待中 Flow”的 checkpoint，避免每次落盘全历史。
func (e *Engine) CompactHistory() {
	if e.Inst == nil {
		return
	}
	keep := make(map[int64]*Activation)
	for id, act := range e.Inst.Acts {
		if !terminal(act.Status) || act.Node == e.Def.Complete {
			keep[id] = act
		}
	}
	for changed := true; changed; {
		changed = false
		for _, act := range keep {
			for child := range act.JoinExpected {
				if _, ok := keep[child]; !ok {
					if a := e.Inst.Acts[child]; a != nil {
						keep[child] = a
						changed = true
					}
				}
			}
			for child := range act.JoinArrived {
				if _, ok := keep[child]; !ok {
					if a := e.Inst.Acts[child]; a != nil {
						keep[child] = a
						changed = true
					}
				}
			}
			if act.JoinAct != 0 {
				if _, ok := keep[act.JoinAct]; !ok {
					if a := e.Inst.Acts[act.JoinAct]; a != nil {
						keep[act.JoinAct] = a
						changed = true
					}
				}
			}
		}
	}
	if len(keep) == len(e.Inst.Acts) {
		return
	}
	e.Inst.Acts = keep
	keepScope := map[int64]bool{1: true}
	for _, act := range keep {
		if act.Scope != 0 {
			keepScope[act.Scope] = true
		}
		if act.JoinScope != 0 {
			keepScope[act.JoinScope] = true
		}
	}
	for id := range keepScope {
		for sc := e.Inst.Scopes[id]; sc != nil && sc.Parent != 0; sc = e.Inst.Scopes[sc.Parent] {
			keepScope[sc.Parent] = true
		}
	}
	for id, sc := range e.Inst.Scopes {
		if !keepScope[id] {
			delete(e.Inst.Scopes, id)
			continue
		}
		children := sc.Children[:0]
		for _, child := range sc.Children {
			if keepScope[child] {
				children = append(children, child)
			}
		}
		sc.Children = children
	}
	e.scopeActs = make(map[int64]map[int64]bool)
	for _, act := range keep {
		e.addScopeAct(act.Scope, act.ID)
	}
}

// Compact 压缩终态 Flow 的历史激活/作用域：长期运行时只保留最终 Complete
// 结果（若有）和根作用域，避免 checkpoint 随执行历史线性增长。终态之后
// 不再执行节点，因此不影响语义；Vars/Late/Seen 保留。
func (e *Engine) Compact() {
	if e.Inst == nil || !e.Inst.Done {
		return
	}
	var keep *Activation
	for _, act := range e.Inst.Acts {
		if act.Node == e.Def.Complete && act.Status == ActCompleted {
			if keep == nil || act.ID > keep.ID {
				keep = act
			}
		}
	}
	acts := make(map[int64]*Activation, 1)
	if keep != nil {
		cp := *keep
		cp.Scope = 1
		cp.JoinID = ""
		cp.JoinAct = 0
		cp.JoinExpected = nil
		cp.JoinArrived = nil
		cp.WaitKey = ""
		acts[cp.ID] = &cp
	}
	e.Inst.Acts = acts
	e.Inst.Scopes = map[int64]*Scope{1: {ID: 1}}
	if e.Inst.NextScope < 2 {
		e.Inst.NextScope = 2
	}
	e.Inst.InFlight = map[string]AsyncCall{}
	e.Inst.Timers = nil
	e.waitIndex = make(map[string]int64)
	e.scopeActs = make(map[int64]map[int64]bool)
	e.pending = nil
	e.pendingSet = make(map[int64]bool)
	e.drainWait = 0
}

// Output 返回 Complete 节点的输出（未完成时为 nil）。
func (e *Engine) Output() any {
	if e.Inst == nil {
		return nil
	}
	var best *Activation
	for _, act := range e.Inst.Acts {
		if act.Node != e.Def.Complete {
			continue
		}
		if best == nil || act.ID < best.ID {
			best = act
		}
	}
	if best == nil {
		return nil
	}
	return best.Output
}

// Checkpoint 在两次 Step 之间生成稳定快照。Step 进行中（含 Handler/Hook/
// OnEvent 回调）返回错误；驱动层必须用 Checkpoint 落库，不能用 Snapshot。
func (e *Engine) Checkpoint() (Snapshot, error) {
	if e.Inst == nil {
		return Snapshot{}, errors.New("flow: not started")
	}
	if e.stepping {
		return Snapshot{}, errors.New("flow: checkpoint during step")
	}
	for _, act := range e.Inst.Acts {
		if act.Status == ActRunning {
			return Snapshot{}, fmt.Errorf("flow: checkpoint with running activation %d", act.ID)
		}
	}
	e.CompactHistory()
	snap := e.Snapshot()
	if err := validateSnapshot(e.Def, snap); err != nil {
		return Snapshot{}, fmt.Errorf("flow: checkpoint invalid: %w", err)
	}
	return snap, nil
}

func cloneAny(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case ChildResult:
		x.Output = cloneAny(x.Output)
		return x
	case JoinOutput:
		out := make(JoinOutput, len(x))
		for k, vv := range x {
			out[k] = cloneAny(vv)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[k] = cloneAny(vv)
		}
		return out
	case map[int64]any:
		out := make(map[int64]any, len(x))
		for k, vv := range x {
			out[k] = cloneAny(vv)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = cloneAny(x[i])
		}
		return out
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			cv := cloneAny(iter.Value().Interface())
			if cv == nil {
				out.SetMapIndex(iter.Key(), reflect.Zero(rv.Type().Elem()))
			} else {
				out.SetMapIndex(iter.Key(), reflect.ValueOf(cv))
			}
		}
		return out.Interface()
	case reflect.Slice:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := 0; i < rv.Len(); i++ {
			cv := cloneAny(rv.Index(i).Interface())
			if cv != nil {
				out.Index(i).Set(reflect.ValueOf(cv))
			}
		}
		return out.Interface()
	default:
		return v
	}
}

func cloneSignal(sig Signal) Signal {
	sig.Payload = cloneAny(sig.Payload)
	return sig
}

func cloneSignals(in []Signal) []Signal {
	if in == nil {
		return nil
	}
	out := make([]Signal, len(in))
	for i, sig := range in {
		out[i] = cloneSignal(sig)
	}
	return out
}

func cloneAsyncCalls(in map[string]AsyncCall) map[string]AsyncCall {
	if in == nil {
		return nil
	}
	out := make(map[string]AsyncCall, len(in))
	for k, call := range in {
		call.Handle = cloneAny(call.Handle)
		out[k] = call
	}
	return out
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneAny(v)
	}
	return out
}

// Snapshot 生成可序列化快照。它是只读导出，不保证“稳定点”：在 OnEvent/
// Hook/Handler 内调用会包含 running 激活；此类快照会被 Restore 拒绝。
func (e *Engine) Snapshot() Snapshot {
	if e.Inst == nil {
		return Snapshot{}
	}
	s := Snapshot{
		SchemaVersion: SnapshotSchemaVersion,
		Now:           e.Now,
		FlowID:        e.Inst.ID,
		DefID:         e.Def.ID,
		Version:       e.Def.Version,
		NextAct:       e.Inst.NextAct,
		NextScope:     e.Inst.NextScope,
		Seq:           e.Inst.Seq,
		Mailbox:       cloneSignals(e.Inst.Mailbox),
		Late:          cloneSignals(e.Inst.Late),
		Seen:          cloneMap(e.Inst.Seen),
		InFlight:      cloneAsyncCalls(e.Inst.InFlight),
		Vars:          cloneAnyMap(e.Inst.Vars),
		Timers:        append([]Timer(nil), e.Inst.Timers...),
		Done:          e.Inst.Done,
		Final:         e.Inst.Final,
		FinalReason:   e.Inst.FinalReason,
	}
	ids := make([]int64, 0, len(e.Inst.Acts))
	for id := range e.Inst.Acts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		a := *e.Inst.Acts[id]
		a.Input = cloneAny(a.Input)
		a.Output = cloneAny(a.Output)
		a.Checkpoint = cloneAny(a.Checkpoint)
		a.Wake = cloneAny(a.Wake)
		a.JoinExpected = cloneMap(a.JoinExpected)
		a.JoinArrived = cloneMap(a.JoinArrived)
		for k, v := range a.JoinArrived {
			a.JoinArrived[k] = cloneAny(v)
		}
		s.Acts = append(s.Acts, a)
	}
	scopeIDs := make([]int64, 0, len(e.Inst.Scopes))
	for id := range e.Inst.Scopes {
		scopeIDs = append(scopeIDs, id)
	}
	sort.Slice(scopeIDs, func(i, j int) bool { return scopeIDs[i] < scopeIDs[j] })
	for _, id := range scopeIDs {
		sc := *e.Inst.Scopes[id]
		sc.Children = append([]int64(nil), sc.Children...)
		s.Scopes = append(s.Scopes, sc)
	}
	return s
}

func cloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func validStatus(s ActStatus) bool {
	switch s {
	case ActPending, ActRunning, ActWaiting, ActCompleted, ActFailed, ActCancelled, ActUnknown:
		return true
	}
	return false
}

// validateSnapshot 校验恢复不变量，损坏/旧格式快照 fail-closed，不允许带病运行。
func validateSnapshot(def *Definition, s Snapshot) error {
	if s.FlowID == "" {
		return errors.New("flow: snapshot missing flow id")
	}
	if s.NextAct <= 0 || s.NextScope <= 0 {
		return errors.New("flow: snapshot invalid counters")
	}
	scopes := make(map[int64]bool, len(s.Scopes))
	scopeByID := make(map[int64]*Scope, len(s.Scopes))
	maxScope := int64(0)
	for i := range s.Scopes {
		sc := &s.Scopes[i]
		if sc.ID <= 0 || scopes[sc.ID] {
			return fmt.Errorf("flow: snapshot duplicate/invalid scope %d", sc.ID)
		}
		scopes[sc.ID] = true
		scopeByID[sc.ID] = sc
		if sc.ID > maxScope {
			maxScope = sc.ID
		}
	}
	if s.NextScope <= maxScope {
		return fmt.Errorf("flow: snapshot NextScope %d <= max %d", s.NextScope, maxScope)
	}
	if !scopes[1] {
		return errors.New("flow: snapshot missing root scope")
	}
	for _, sc := range s.Scopes {
		if sc.ID == 1 {
			continue
		}
		if !scopes[sc.Parent] {
			return fmt.Errorf("flow: snapshot scope %d unknown parent %d", sc.ID, sc.Parent)
		}
	}
	for _, sc := range s.Scopes {
		for _, child := range sc.Children {
			cs := scopeByID[child]
			if cs == nil {
				return fmt.Errorf("flow: snapshot scope %d unknown child %d", sc.ID, child)
			}
			if cs.Parent != sc.ID {
				return fmt.Errorf("flow: snapshot scope %d child %d parent mismatch", sc.ID, child)
			}
		}
	}
	// 从 root DFS：不允许环，也不允许不可达 scope。
	state := make(map[int64]int, len(s.Scopes))
	var visit func(int64) error
	visit = func(id int64) error {
		switch state[id] {
		case 1:
			return fmt.Errorf("flow: snapshot scope cycle at %d", id)
		case 2:
			return nil
		}
		state[id] = 1
		for _, child := range scopeByID[id].Children {
			if err := visit(child); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	if err := visit(1); err != nil {
		return err
	}
	for id := range scopeByID {
		if state[id] != 2 {
			return fmt.Errorf("flow: snapshot scope %d unreachable from root", id)
		}
	}
	acts := make(map[int64]*Activation, len(s.Acts))
	maxAct := int64(0)
	for i := range s.Acts {
		a := &s.Acts[i]
		if a.ID <= 0 || acts[a.ID] != nil {
			return fmt.Errorf("flow: snapshot duplicate/invalid activation %d", a.ID)
		}
		acts[a.ID] = a
		if a.ID > maxAct {
			maxAct = a.ID
		}
		if !validStatus(a.Status) {
			return fmt.Errorf("flow: snapshot activation %d invalid status %q", a.ID, a.Status)
		}
		if a.Status == ActRunning {
			return fmt.Errorf("flow: snapshot activation %d is running; checkpoint must be taken between steps", a.ID)
		}
		node := def.Node(a.Node)
		if node == nil {
			return fmt.Errorf("flow: snapshot activation %d unknown node %q", a.ID, a.Node)
		}
		if !scopes[a.Scope] {
			return fmt.Errorf("flow: snapshot activation %d unknown scope %d", a.ID, a.Scope)
		}
		if a.JoinID != "" && a.JoinAct <= 0 {
			return fmt.Errorf("flow: snapshot activation %d missing join identity", a.ID)
		}
	}
	// 第二遍：Join 引用可能在数组任意位置，必须在收集完所有激活后再校验。
	for i := range s.Acts {
		a := &s.Acts[i]
		if a.JoinAct == 0 {
			continue
		}
		j := acts[a.JoinAct]
		if j == nil {
			return fmt.Errorf("flow: snapshot activation %d unknown join act %d", a.ID, a.JoinAct)
		}
		if jn := def.Node(j.Node); jn == nil || jn.Kind != KindJoin {
			return fmt.Errorf("flow: snapshot activation %d join target %d is not a join", a.ID, a.JoinAct)
		}
		if a.JoinID != j.Node {
			return fmt.Errorf("flow: snapshot activation %d join node %q != %q", a.ID, a.JoinID, j.Node)
		}
		if j.JoinScope != 0 && !scopes[j.JoinScope] {
			return fmt.Errorf("flow: snapshot join %d unknown scope %d", j.ID, j.JoinScope)
		}
		for child := range j.JoinExpected {
			if acts[child] == nil {
				return fmt.Errorf("flow: snapshot join %d expects unknown branch %d", j.ID, child)
			}
		}
		for branch := range j.JoinArrived {
			if _, ok := j.JoinExpected[branch]; !ok {
				return fmt.Errorf("flow: snapshot join %d arrived unknown branch %d", j.ID, branch)
			}
		}
		// 已终态 token 不再需要槽位（如 no-join Fork 把槽位交接给子 token 后自身完成）。
		if _, ok := j.JoinExpected[a.Branch]; !ok && !terminal(a.Status) {
			return fmt.Errorf("flow: snapshot activation %d branch %d not expected by join %d", a.ID, a.Branch, a.JoinAct)
		}
	}
	for key, call := range s.InFlight {
		if key == "" {
			return errors.New("flow: snapshot in-flight call without key")
		}
		if !scopes[call.Scope] {
			return fmt.Errorf("flow: snapshot in-flight %s unknown scope %d", key, call.Scope)
		}
	}
	for _, t := range s.Timers {
		if acts[t.Act] == nil {
			return fmt.Errorf("flow: snapshot timer references unknown activation %d", t.Act)
		}
		if t.Kind != "retry" && t.Kind != "wait" {
			return fmt.Errorf("flow: snapshot timer has invalid kind %q", t.Kind)
		}
	}
	for _, sig := range s.Mailbox {
		if sig.Key == "" {
			return errors.New("flow: snapshot mailbox signal without key")
		}
		if sig.Seq > s.Seq {
			return fmt.Errorf("flow: snapshot mailbox seq %d > flow seq %d", sig.Seq, s.Seq)
		}
	}
	for _, sig := range s.Late {
		if sig.Key == "" {
			return errors.New("flow: snapshot late signal without key")
		}
		if sig.Seq > s.Seq {
			return fmt.Errorf("flow: snapshot late seq %d > flow seq %d", sig.Seq, s.Seq)
		}
	}
	if s.NextAct <= maxAct {
		return fmt.Errorf("flow: snapshot NextAct %d <= max %d", s.NextAct, maxAct)
	}
	if s.Done {
		if !terminal(s.Final) {
			return fmt.Errorf("flow: snapshot done with non-terminal final %q", s.Final)
		}
		for _, a := range s.Acts {
			if !terminal(a.Status) {
				return fmt.Errorf("flow: snapshot done with non-terminal activation %d (%s)", a.ID, a.Status)
			}
		}
		if len(s.InFlight) != 0 || len(s.Timers) != 0 {
			return fmt.Errorf("flow: snapshot done with in-flight=%d timers=%d", len(s.InFlight), len(s.Timers))
		}
		if s.Final == ActCompleted {
			done := 0
			for i := range s.Acts {
				if s.Acts[i].Node == def.Complete && s.Acts[i].Status == ActCompleted {
					done++
				}
			}
			if done != 1 {
				return fmt.Errorf("flow: snapshot completed with %d complete activations", done)
			}
		}
	} else {
		if s.Final != "" {
			return fmt.Errorf("flow: snapshot not done but final %q", s.Final)
		}
		progress := len(s.Timers) > 0 || len(s.InFlight) > 0
		for _, a := range s.Acts {
			switch a.Status {
			case ActPending, ActRunning, ActWaiting:
				progress = true
			}
		}
		if !progress {
			return errors.New("flow: snapshot not done but no runnable/waiting activation")
		}
	}
	return nil
}

// EncodeSnapshot / DecodeSnapshot 是可序列化状态边界。内核已知载荷
// （FailResult/CancelledResult/ChildResult）带类型标记往返；其他 any 载荷
// 仍要求 JSON 归一化或由集成层提供 codec。
func EncodeSnapshot(s Snapshot) ([]byte, error) { return json.Marshal(s) }

func DecodeSnapshot(b []byte) (Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	decodeSnapshotPayloads(&s)
	return s, nil
}

func decodeSnapshotPayloads(s *Snapshot) {
	for i := range s.Acts {
		a := &s.Acts[i]
		a.Input = decodeAny(a.Input)
		a.Output = decodeAny(a.Output)
		a.Checkpoint = decodeAny(a.Checkpoint)
		a.Wake = decodeAny(a.Wake)
		for k, v := range a.JoinArrived {
			a.JoinArrived[k] = decodeAny(v)
		}
	}
	for i := range s.Mailbox {
		s.Mailbox[i].Payload = decodeAny(s.Mailbox[i].Payload)
	}
	for i := range s.Late {
		s.Late[i].Payload = decodeAny(s.Late[i].Payload)
	}
	for k, v := range s.Vars {
		s.Vars[k] = decodeAny(v)
	}
	for k, v := range s.InFlight {
		v.Handle = decodeAny(v.Handle)
		s.InFlight[k] = v
	}
}

func isToolFlowAckSignal(v any) bool {
	switch x := v.(type) {
	case ToolFlowAck, *ToolFlowAck:
		return true
	case map[string]any:
		typ, _ := x["__flow_type"].(string)
		return typ == "ToolFlowAck"
	}
	return false
}

func decodeAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, vv := range x {
			x[k] = decodeAny(vv)
		}
		typ, _ := x["__flow_type"].(string)
		switch typ {
		case "FailResult":
			err, _ := x["error"].(string)
			return FailResult{Error: err}
		case "CancelledResult":
			return CancelledResult{}
		case "JoinOutput":
			out := JoinOutput{}
			if entries, ok := x["entries"].([]any); ok {
				for _, raw := range entries {
					e, ok := raw.(map[string]any)
					if !ok {
						continue
					}
					kf, _ := e["k"].(float64)
					out[int64(kf)] = decodeAny(e["v"])
				}
			}
			return out
		case "ChildResult":
			r := ChildResult{}
			r.FlowID, _ = x["flowId"].(string)
			final, _ := x["final"].(string)
			r.Final = ActStatus(final)
			r.Error, _ = x["error"].(string)
			r.Output = decodeAny(x["output"])
			return r
		case "ToolControl":
			cmd, _ := x["command"].(string)
			reason, _ := x["reason"].(string)
			return ToolControl{Command: ToolCommand(cmd), Reason: reason}
		case "ToolFlowResult":
			status, _ := x["status"].(string)
			cmd, _ := x["command"].(string)
			errText, _ := x["error"].(string)
			return ToolFlowResult{
				Status:  ToolFlowStatus(status),
				Command: ToolCommand(cmd),
				Output:  decodeAny(x["output"]),
				Error:   errText,
			}
		case "ToolFlowAck":
			status, _ := x["status"].(string)
			cmd, _ := x["command"].(string)
			return ToolFlowAck{Status: ToolFlowStatus(status), Command: ToolCommand(cmd)}
		}
		return x
	case []any:
		for i := range x {
			x[i] = decodeAny(x[i])
		}
		return x
	default:
		return v
	}
}

// Restore 从快照恢复引擎（Definition 必须同 ID/Version）。
func Restore(def *Definition, handlers map[string]Handler, now time.Time, snap Snapshot) (*Engine, error) {
	if def == nil {
		return nil, errors.New("flow: nil definition")
	}
	if def.ID != snap.DefID || def.Version != snap.Version {
		return nil, fmt.Errorf("flow: definition mismatch: snapshot %s@%d, definition %s@%d",
			snap.DefID, snap.Version, def.ID, def.Version)
	}
	if snap.SchemaVersion != SnapshotSchemaVersion {
		return nil, fmt.Errorf("flow: snapshot schema %d, want %d", snap.SchemaVersion, SnapshotSchemaVersion)
	}
	decodeSnapshotPayloads(&snap)
	if err := validateSnapshot(def, snap); err != nil {
		return nil, err
	}
	// 定时器是绝对逻辑时间：优先使用快照内时钟，避免调用方传入墙钟导致
	// “恢复即超时”或超时延后数十年。旧快照没有 Now 时才回退到参数。
	restoredNow := snap.Now
	if restoredNow.IsZero() {
		restoredNow = now
	}
	e, err := New(def, handlers, restoredNow)
	if err != nil {
		return nil, err
	}
	inst := &Instance{
		ID:          snap.FlowID,
		Def:         def,
		Acts:        make(map[int64]*Activation, len(snap.Acts)),
		Scopes:      make(map[int64]*Scope, len(snap.Scopes)),
		NextAct:     snap.NextAct,
		NextScope:   snap.NextScope,
		Seq:         snap.Seq,
		Mailbox:     append([]Signal(nil), snap.Mailbox...),
		Late:        append([]Signal(nil), snap.Late...),
		Seen:        cloneMap(snap.Seen),
		InFlight:    cloneMap(snap.InFlight),
		Vars:        cloneMap(snap.Vars),
		Timers:      append([]Timer(nil), snap.Timers...),
		Done:        snap.Done,
		Final:       snap.Final,
		FinalReason: snap.FinalReason,
	}
	if inst.Seen == nil {
		inst.Seen = map[string]bool{}
	}
	if inst.InFlight == nil {
		inst.InFlight = map[string]AsyncCall{}
	}
	if inst.Vars == nil {
		inst.Vars = map[string]any{}
	}
	for i := range snap.Acts {
		a := snap.Acts[i]
		a.JoinExpected = cloneMap(a.JoinExpected)
		a.JoinArrived = cloneMap(a.JoinArrived)
		if a.JoinExpected != nil && a.JoinArrived == nil {
			a.JoinArrived = make(map[int64]any)
		}
		inst.Acts[a.ID] = &a
	}
	for i := range snap.Scopes {
		s := snap.Scopes[i]
		s.Children = append([]int64(nil), s.Children...)
		inst.Scopes[s.ID] = &s
	}
	e.Inst = inst
	e.rebuildIndexes()
	e.mailboxByKey = make(map[string][]Signal)
	for _, sig := range e.Inst.Mailbox {
		e.mailboxByKey[sig.Key] = append(e.mailboxByKey[sig.Key], sig)
	}
	return e, nil
}
