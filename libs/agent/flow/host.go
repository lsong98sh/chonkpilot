package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

const childLinkPrefix = "flow.child:"

// ChildLinkKey 是父快照里记录子 Flow ID 的保留键（恢复整棵树用）。
func ChildLinkKey(callKey string) string { return childLinkPrefix + callKey }

// ChildCallKeyFromVar 从保留键还原 callKey。
func ChildCallKeyFromVar(key string) (string, bool) {
	if len(key) <= len(childLinkPrefix) || key[:len(childLinkPrefix)] != childLinkPrefix {
		return "", false
	}
	return key[len(childLinkPrefix):], true
}

// ChildResult 是子 Flow 完成后回传给父 Flow 的最终结果。
// 它只描述“子流程最后处理结果”，父流程不解释子流程内部的插话决策。
type ChildResult struct {
	FlowID string
	Final  ActStatus
	Output any
	Error  string
}

// MarshalJSON 保留 ChildResult 类型，避免快照/父子结果 JSON 往返后退化成 map。
func (r ChildResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"__flow_type": "ChildResult",
		"flowId":      r.FlowID,
		"final":       string(r.Final),
		"output":      r.Output,
		"error":       r.Error,
	})
}

// UnmarshalJSON 兼容 HostState/Store 直接反序列化 ChildResult。
func (r *ChildResult) UnmarshalJSON(b []byte) error {
	var wire struct {
		FlowID string    `json:"flowId"`
		Final  ActStatus `json:"final"`
		Output any       `json:"output"`
		Error  string    `json:"error"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	r.FlowID, r.Final, r.Output, r.Error = wire.FlowID, wire.Final, decodeAny(wire.Output), wire.Error
	return nil
}

// FlowNode 是 Host 管理的一个 Flow 实例节点。
type FlowNode struct {
	ID       string
	Engine   *Engine
	Parent   string
	CallKey  string
	Children map[string]string // callKey -> child flow ID
	Result   ChildResult
	done     bool
}

// LateChildResult 是父流程已经结束后才到达的子结果；驱动层必须显式处理，
// 不能静默丢弃。
type LateChildResult struct {
	Parent  string
	CallKey string
	Result  ChildResult
}

// Host 是多 Flow 运行时：每个 Flow 实例有自己的 Engine/ mailbox / 单写者，
// 父子之间只通过两条边通信：
//   - 下行：Interject 把 steer/interrupt 路由到活动后代；
//   - 上行：子 Flow 完成 → ChildResult 信号 → 父 Wait/InFlight。
//
// Host 不把子 Flow 的步骤 inline 到父 Flow 的 loop 里执行。RunAll 只是测试/
// 单线程驱动的便利调度器，生产驱动应为每个活动 Flow 提供独立执行单元。
type Host struct {
	flows   map[string]*FlowNode
	seq     uint64
	Late    []LateChildResult
	OnEvent func(flowID string, ev Event)
	Driver  *Driver
}

// NewHost 创建多 Flow 运行时。
func NewHost() *Host {
	return &Host{flows: make(map[string]*FlowNode)}
}

// Start 创建根 Flow，返回唯一 flow ID。
func (h *Host) Start(def *Definition, handlers map[string]Handler, now time.Time, input any) (string, error) {
	if def == nil {
		return "", fmt.Errorf("flow: nil definition")
	}
	var id string
	for {
		h.seq++
		id = fmt.Sprintf("%s#%d", def.ID, h.seq)
		if _, exists := h.flows[id]; !exists {
			break
		}
	}
	e, err := New(def, handlers, now)
	if err != nil {
		return "", err
	}
	if h.OnEvent != nil {
		e.RecordEvents = false
	}
	e.OnEvent = func(ev Event) {
		if h.OnEvent != nil {
			h.OnEvent(id, ev)
		}
	}
	if err := e.StartWithID(id, input); err != nil {
		return "", err
	}
	e.Host = h
	h.flows[id] = &FlowNode{ID: id, Engine: e, Children: make(map[string]string)}
	return id, nil
}

// StartChild 在父 Flow 下启动子 Flow。同一 callKey 幂等：重复调用返回同一
// 子实例，避免重试/恢复时重复起子流程。
func (h *Host) StartChild(parentID, callKey string, def *Definition, handlers map[string]Handler, input any) (string, error) {
	if h.Driver != nil {
		return h.Driver.StartChild(parentID, callKey, def, handlers, input)
	}
	if callKey == "" {
		return "", fmt.Errorf("flow: child call key is required")
	}
	parent := h.flows[parentID]
	if parent == nil {
		return "", fmt.Errorf("flow: unknown parent %s", parentID)
	}
	if parent.Engine == nil || parent.Engine.Inst == nil || parent.Engine.Inst.Done {
		return "", fmt.Errorf("flow: parent %s is not active", parentID)
	}
	if childID, ok := parent.Children[callKey]; ok {
		return childID, nil
	}
	childID, err := h.Start(def, handlers, parent.Engine.Now, input)
	if err != nil {
		return "", err
	}
	child := h.flows[childID]
	child.Parent = parentID
	child.CallKey = callKey
	parent.Children[callKey] = childID
	if parent.Engine.Inst.Vars == nil {
		parent.Engine.Inst.Vars = map[string]any{}
	}
	parent.Engine.Inst.Vars[ChildLinkKey(callKey)] = childID
	return childID, nil
}

// Attach 绑定一个已从 checkpoint 恢复的 Engine（用于 Runtime.Load）。
func (h *Host) Attach(id string, e *Engine) error {
	if id == "" || e == nil || e.Inst == nil {
		return fmt.Errorf("flow: attach requires id and started engine")
	}
	if _, ok := h.flows[id]; ok {
		return fmt.Errorf("flow: flow %s already attached", id)
	}
	e.Inst.ID = id
	e.Host = h
	if h.OnEvent != nil {
		e.RecordEvents = false
		e.OnEvent = func(ev Event) { h.OnEvent(id, ev) }
	}
	h.flows[id] = &FlowNode{ID: id, Engine: e, Children: make(map[string]string)}
	return nil
}

// Flow 返回节点。
func (h *Host) Flow(id string) *FlowNode {
	if h.Driver != nil {
		return nil // Driver 模式下没有同步 FlowNode；用 Driver API
	}
	return h.flows[id]
}

// Run 驱动一个 Flow 到 idle；若它完成，向上投递 ChildResult。
func (h *Host) Run(id string) error {
	n := h.flows[id]
	if n == nil {
		return fmt.Errorf("flow: unknown flow %s", id)
	}
	if n.Engine == nil || n.Engine.Inst == nil {
		return fmt.Errorf("flow: flow %s not started", id)
	}
	n.Engine.Run()
	h.settle(n)
	return nil
}

// RunAll 驱动所有活动 Flow 各一步，直到全部完成或没有推进。
// 这是单线程测试/驱动便利方法；生产环境每个 Flow 应有自己的执行单元。
func (h *Host) RunAll(maxRounds int) error {
	if maxRounds <= 0 {
		maxRounds = 10000
	}
	for round := 0; round < maxRounds; round++ {
		progress := false
		for _, id := range h.flowIDs() {
			n := h.flows[id]
			if n == nil || n.done || n.Engine == nil || n.Engine.Inst == nil {
				continue
			}
			if n.Engine.Inst.Done {
				h.settle(n)
				progress = true
				continue
			}
			if n.Engine.Step() {
				progress = true
			}
			if n.Engine.Inst.Done {
				h.settle(n)
				progress = true
			}
		}
		if !progress {
			return nil
		}
	}
	return fmt.Errorf("flow: host run exceeded %d rounds", maxRounds)
}

// Interject 把插话信号路由到活动的后代 Flow。优先精确匹配 Wait/InFlight key，
// 否则投递到最深的活子流程，由子流程自己决定 continue/return/detach。
func (h *Host) Interject(rootID string, sig Signal) error {
	root := h.flows[rootID]
	if root == nil {
		return fmt.Errorf("flow: unknown flow %s", rootID)
	}
	target := h.findWaiter(root, sig.Key)
	if target == nil {
		target = h.deepestActive(root)
	}
	if target == nil {
		target = root
	}
	return target.Engine.Deliver(sig)
}

// NotifyParent 让活动子 Flow 在未结束时向父 Flow 的 inbox 投递一条非终态通知
// （如 ToolFlow detach ack）。普通 ChildResult 仍只在子 Flow 结束时上行。
func (h *Host) NotifyParent(childID string, payload any) error {
	if h.Driver != nil {
		return h.Driver.NotifyParent(childID, payload)
	}
	n := h.flows[childID]
	if n == nil || n.Parent == "" || n.Engine == nil {
		return fmt.Errorf("flow: child %s has no active parent", childID)
	}
	parent := h.flows[n.Parent]
	if parent == nil || parent.Engine == nil || parent.Engine.Inst == nil || parent.Engine.Inst.Done {
		return fmt.Errorf("flow: parent %s is not active", n.Parent)
	}
	return parent.Engine.Deliver(Signal{Kind: SigChild, Key: n.CallKey, Payload: payload})
}

// Deliver 直接向指定 Flow 投递信号。Driver 模式下必须转交 Driver 命令队列，
// 否则外部 goroutine（如工具结果回灌）会绕过单写者直接改 Engine。
func (h *Host) Deliver(id string, sig Signal) error {
	if h.Driver != nil {
		return h.Driver.Deliver(id, sig)
	}
	n := h.flows[id]
	if n == nil || n.Engine == nil {
		return fmt.Errorf("flow: unknown flow %s", id)
	}
	return n.Engine.Deliver(sig)
}

// Cancel 级联取消一个 Flow 及其所有子 Flow。
func (h *Host) Cancel(id string) {
	if h.Driver != nil {
		h.Driver.Cancel(id)
		return
	}
	n := h.flows[id]
	if n == nil {
		return
	}
	for _, childID := range h.childIDs(n) {
		h.Cancel(childID)
	}
	if n.Engine != nil && n.Engine.Inst != nil && !n.Engine.Inst.Done {
		n.Engine.CancelFlow()
	}
	h.settle(n)
}

// CancelCall 取消父 Flow 下指定 callKey 的子 Flow。
func (h *Host) CancelCall(parentID, callKey string) {
	if h.Driver != nil {
		h.Driver.CancelCall(parentID, callKey)
		return
	}
	if p := h.flows[parentID]; p != nil {
		if childID, ok := p.Children[callKey]; ok {
			h.Cancel(childID)
		}
	}
}

// Result 返回已完成 Flow 的最终结果。
func (h *Host) Result(id string) (ChildResult, bool) {
	if h.Driver != nil {
		return h.Driver.Result(id)
	}
	n := h.flows[id]
	if n == nil || !n.done {
		return ChildResult{}, false
	}
	return n.Result, true
}

// Done 报告 Flow 是否已完成并已结算。
func (h *Host) Done(id string) bool {
	if h.Driver != nil {
		return h.Driver.Done(id)
	}
	n := h.flows[id]
	return n != nil && n.done
}

func (h *Host) settle(n *FlowNode) {
	if n == nil || n.done || n.Engine == nil || n.Engine.Inst == nil || !n.Engine.Inst.Done {
		return
	}
	n.done = true
	n.Result = ChildResult{
		FlowID: n.ID,
		Final:  n.Engine.Inst.Final,
		Output: n.Engine.Output(),
		Error:  engineError(n.Engine),
	}
	if n.Parent == "" {
		return
	}
	parent := h.flows[n.Parent]
	if parent == nil || parent.Engine == nil || parent.Engine.Inst == nil || parent.Engine.Inst.Done {
		h.Late = append(h.Late, LateChildResult{Parent: n.Parent, CallKey: n.CallKey, Result: n.Result})
		return
	}
	if err := parent.Engine.Deliver(Signal{Kind: SigChild, Key: n.CallKey, Payload: n.Result}); err != nil {
		h.Late = append(h.Late, LateChildResult{Parent: n.Parent, CallKey: n.CallKey, Result: n.Result})
	}
}

func engineError(e *Engine) string {
	if e == nil || e.Inst == nil || e.Inst.Final == ActCompleted {
		return ""
	}
	if e.Inst.FinalReason != "" {
		return e.Inst.FinalReason
	}
	ids := make([]int64, 0, len(e.Inst.Acts))
	for id := range e.Inst.Acts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		act := e.Inst.Acts[id]
		if act == nil || act.Error == "" {
			continue
		}
		if act.Status == ActFailed || act.Status == ActUnknown {
			return act.Error
		}
	}
	return ""
}

func (h *Host) findWaiter(n *FlowNode, key string) *FlowNode {
	if n == nil || n.Engine == nil || n.Engine.Inst == nil || n.Engine.Inst.Done {
		return nil
	}
	if n.Engine.WaiterForKey(key) || n.Engine.HasInFlight(key) {
		return n
	}
	for _, childID := range h.childIDs(n) {
		if found := h.findWaiter(h.flows[childID], key); found != nil {
			return found
		}
	}
	return nil
}

func (h *Host) deepestActive(n *FlowNode) *FlowNode {
	if n == nil || n.Engine == nil || n.Engine.Inst == nil || n.Engine.Inst.Done {
		return nil
	}
	for _, childID := range h.childIDs(n) {
		if deep := h.deepestActive(h.flows[childID]); deep != nil {
			return deep
		}
	}
	return n
}

func (h *Host) childIDs(n *FlowNode) []string {
	if n == nil || len(n.Children) == 0 {
		return nil
	}
	keys := make([]string, 0, len(n.Children))
	for key := range n.Children {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, n.Children[key])
	}
	return out
}

func (h *Host) flowIDs() []string {
	ids := make([]string, 0, len(h.flows))
	for id := range h.flows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// HostState 是父子 Flow 树的可持久化状态。
type HostState struct {
	Nodes []HostNodeState
	Late  []LateChildResult
}

// HostNodeState 是单个 Flow 的绑定关系 + checkpoint。子快照独立保存，
// 恢复时由 Factory 解析 Definition/Handlers。
type HostNodeState struct {
	ID       string
	Parent   string
	CallKey  string
	Children map[string]string
	Snapshot Snapshot
	Done     bool
	Result   ChildResult
}

// FlowFactory 在恢复时按快照的 DefID/Version 绑定 Definition 与 Handlers。
type FlowFactory func(snap Snapshot) (*Definition, map[string]Handler, error)

// State 导出完整父子 Flow 树（含活动子 Flow 的 checkpoint）。
func (h *Host) State() HostState {
	st := HostState{Nodes: h.NodeStates(), Late: append([]LateChildResult(nil), h.Late...)}
	return st
}

// NodeStates 返回所有节点状态的确定性快照。
func (h *Host) NodeStates() []HostNodeState {
	ids := h.flowIDs()
	out := make([]HostNodeState, 0, len(ids))
	for _, id := range ids {
		n := h.flows[id]
		if n == nil || n.Engine == nil || n.Engine.Inst == nil {
			continue
		}
		children := make(map[string]string, len(n.Children))
		for k, v := range n.Children {
			children[k] = v
		}
		n.Engine.CompactHistory()
		out = append(out, HostNodeState{
			ID: n.ID, Parent: n.Parent, CallKey: n.CallKey,
			Children: children, Snapshot: n.Engine.Snapshot(),
			Done: n.done, Result: n.Result,
		})
	}
	return out
}

// RestoreHost 从 HostState 重建父子 Flow 树。快照必须处于稳定点（无 running）。
func RestoreHost(st HostState, factory FlowFactory) (*Host, error) {
	if factory == nil {
		return nil, fmt.Errorf("flow: host restore requires factory")
	}
	h := NewHost()
	h.Late = append(h.Late, st.Late...)
	byID := make(map[string]*FlowNode, len(st.Nodes))
	for _, ns := range st.Nodes {
		if ns.ID == "" {
			return nil, fmt.Errorf("flow: host state node without id")
		}
		if _, ok := byID[ns.ID]; ok {
			return nil, fmt.Errorf("flow: host state duplicate node %s", ns.ID)
		}
		def, handlers, err := factory(ns.Snapshot)
		if err != nil {
			return nil, err
		}
		if ns.Snapshot.FlowID != ns.ID {
			return nil, fmt.Errorf("flow: host state %s snapshot flow id %s", ns.ID, ns.Snapshot.FlowID)
		}
		e, err := Restore(def, handlers, ns.Snapshot.Now, ns.Snapshot)
		if err != nil {
			return nil, fmt.Errorf("flow: restore %s: %w", ns.ID, err)
		}
		e.Inst.ID = ns.ID
		e.Host = h
		if h.OnEvent != nil {
			e.RecordEvents = false
			e.OnEvent = func(ev Event) { h.OnEvent(ns.ID, ev) }
		}
		node := &FlowNode{ID: ns.ID, Engine: e, Parent: ns.Parent, CallKey: ns.CallKey, Children: make(map[string]string)}
		for k, v := range ns.Children {
			node.Children[k] = v
		}
		node.done = ns.Done
		node.Result = ns.Result
		byID[ns.ID] = node
		h.flows[ns.ID] = node
	}
	roots := 0
	for id, n := range byID {
		if n.Parent == "" {
			roots++
			continue
		}
		p := byID[n.Parent]
		if p == nil {
			return nil, fmt.Errorf("flow: host state %s unknown parent %s", id, n.Parent)
		}
		if n.CallKey == "" {
			return nil, fmt.Errorf("flow: host state %s missing call key", id)
		}
		if p.Children[n.CallKey] != id {
			return nil, fmt.Errorf("flow: host state %s parent link mismatch", id)
		}
	}
	if roots != 1 {
		return nil, fmt.Errorf("flow: host state has %d roots, want 1", roots)
	}
	for id, n := range byID {
		for key, childID := range n.Children {
			c := byID[childID]
			if c == nil || c.Parent != id || c.CallKey != key {
				return nil, fmt.Errorf("flow: host state %s bad child link %s", id, key)
			}
		}
	}
	// 环/不可达校验。
	visited := map[string]bool{}
	var walk func(string) error
	walk = func(id string) error {
		if visited[id] {
			return fmt.Errorf("flow: host state cycle at %s", id)
		}
		visited[id] = true
		for _, child := range byID[id].Children {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	for id, n := range byID {
		if n.Parent == "" {
			if err := walk(id); err != nil {
				return nil, err
			}
		}
	}
	if len(visited) != len(byID) {
		return nil, fmt.Errorf("flow: host state has %d unreachable nodes", len(byID)-len(visited))
	}
	// 对账：子已结算但父仍等待/InFlight、父快照尚无同一 key 信号时补投。
	for id, n := range byID {
		if !n.done || n.Parent == "" {
			continue
		}
		parent := byID[n.Parent]
		if parent == nil || parent.done {
			continue
		}
		ready := parent.Engine.WaiterForKey(n.CallKey) || parent.Engine.HasInFlight(n.CallKey)
		if !ready || parent.Engine.HasQueuedSignal(n.CallKey) {
			continue
		}
		if err := parent.Engine.Deliver(Signal{Kind: SigChild, Key: n.CallKey, Payload: n.Result}); err != nil {
			return nil, fmt.Errorf("flow: reconcile child %s: %w", id, err)
		}
	}
	return h, nil
}

// ChildFlowHandler 把子 Flow 当作工具执行：
//   - Async=false：父 Action Park 在 child:{actID}，等子 Flow 最终结果；
//   - Async=true：父 Action 以 ack 完成并登记 InFlight，Complete 前等子结果。
//
// 父 Flow 不 inline 执行子 Flow；子 Flow 由 Host 驱动。插话/中断由 Host
// 路由到子 Flow，子 Flow 自己决定 continue/return/detach。
type ChildFlowHandler struct {
	Def      *Definition
	Handlers map[string]Handler
	Async    bool
}

func (h *ChildFlowHandler) Execute(ctx *ExecCtx) (Outcome, error) {
	if ctx.HasWake {
		// detach ack 是非终态通知：父 Action 继续 Park，等子流程最终结果。
		switch v := ctx.Wake.(type) {
		case ToolFlowAck, *ToolFlowAck:
			return Outcome{Park: &Park{Key: childCallKey(ctx.Act.ID)}}, nil
		case map[string]any:
			if typ, _ := v["__flow_type"].(string); typ == "ToolFlowAck" {
				return Outcome{Park: &Park{Key: childCallKey(ctx.Act.ID)}}, nil
			}
		}
		// 子流程完成信号唤醒父 Action：返回子流程最终结果，不再启动子流程。
		return Outcome{Result: &Result{Output: ctx.Wake}}, nil
	}
	if ctx.Host == nil {
		return Outcome{}, &ActionError{Code: "child flow requires host", Effect: EffectNone}
	}
	key := childCallKey(ctx.Act.ID)
	childID, err := ctx.Host.StartChild(ctx.Inst.ID, key, h.Def, h.Handlers, ctx.Act.Input)
	if err != nil {
		return Outcome{}, &ActionError{Code: "child flow: " + err.Error(), Effect: EffectUnknown}
	}
	if cr, ok := ctx.Host.Result(childID); ok {
		return Outcome{Result: &Result{Output: cr}}, nil
	}
	if h.Async {
		return Outcome{Async: &Async{Key: key, Output: childID}}, nil
	}
	return Outcome{Park: &Park{Key: key}}, nil
}

func (h *ChildFlowHandler) CancelAsync(ctx context.Context, host *Host, key string, handle any) {
	if host == nil {
		return
	}
	if childID, ok := handle.(string); ok {
		host.Cancel(childID)
	}
}

func (h *ChildFlowHandler) Cancel(ctx *ExecCtx) (Outcome, bool) {
	if ctx.Host != nil {
		ctx.Host.CancelCall(ctx.Inst.ID, childCallKey(ctx.Act.ID))
	}
	return Outcome{}, false
}

func childCallKey(actID int64) string { return fmt.Sprintf("child:%d", actID) }

var _ Handler = (*ChildFlowHandler)(nil)
var _ CancelHandler = (*ChildFlowHandler)(nil)
