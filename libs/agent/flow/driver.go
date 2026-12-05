package flow

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Driver 是生产形态的多 Flow 执行器：每个 Flow 一个 goroutine + 命令 inbox。
// 父/子之间只通过 Driver 的命令队列通信，任何 goroutine 都不直接改别的 Engine。
//
// Host 仍可作为单线程测试/兼容驱动；Driver 不依赖 Host.flows。
type Driver struct {
	Host  *Host
	Ctx   context.Context
	Tick  time.Duration
	Store Store // 可选：每个 Flow 每次 Run 后提交 checkpoint+事件
	// MaxSteps 限制每个 Flow 单次 Run 的最大推进步数（0=不限）；由宿主按轮配置。
	MaxSteps int

	mu         sync.Mutex
	seq        uint64
	nodes      map[string]*driverNode
	closed     bool
	paused     bool
	stateMu    sync.Mutex
	late       []LateChildResult
	Leases     LeaseStore
	Owner      string
	TTL        time.Duration
	leaseStop  chan struct{}
	keeperOnce sync.Once
}

type driverNode struct {
	id         string
	engine     *Engine
	parent     string
	callKey    string
	children   map[string]string
	done       bool
	result     ChildResult
	revision   uint64
	cursor     uint64
	events     []Event
	persistErr error
	lease      Lease
	cmds       chan driverCmd
	stop       chan struct{}
	finished   chan struct{}
}

type driverCmd struct {
	sig     *Signal
	advance time.Duration
	cancel  bool
	barrier chan struct{}
	reply   chan error
}

// NewDriver 创建每 Flow 独立 goroutine 的执行器；ctx 取消时所有 Flow 的
// ExecCtx 也会收到取消。
func NewDriver(ctx context.Context) *Driver {
	if ctx == nil {
		ctx = context.Background()
	}
	d := &Driver{Host: &Host{}, Ctx: ctx, Tick: 5 * time.Millisecond, nodes: make(map[string]*driverNode), Owner: "driver", TTL: 30 * time.Second, leaseStop: make(chan struct{})}
	d.Host.Driver = d
	return d
}

// Start 启动根 Flow，返回唯一 ID。
func (d *Driver) Start(def *Definition, handlers map[string]Handler, now time.Time, input any) (string, error) {
	if def == nil {
		return "", fmt.Errorf("flow: nil definition")
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return "", fmt.Errorf("flow: driver closed")
	}
	if d.paused {
		d.mu.Unlock()
		return "", fmt.Errorf("flow: driver paused")
	}
	var id string
	for {
		d.seq++
		id = fmt.Sprintf("%s#%d", def.ID, d.seq)
		if _, exists := d.nodes[id]; !exists {
			break
		}
	}
	d.mu.Unlock()
	return d.startWithID(id, def, handlers, now, input)
}

// StartWithID 用调用方提供的稳定 ID 启动根 Flow（持久化恢复/每轮固定根）。
func (d *Driver) StartWithID(id string, def *Definition, handlers map[string]Handler, now time.Time, input any) (string, error) {
	if id == "" {
		return "", fmt.Errorf("flow: root id is required")
	}
	if def == nil {
		return "", fmt.Errorf("flow: nil definition")
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return "", fmt.Errorf("flow: driver closed")
	}
	if d.paused {
		d.mu.Unlock()
		return "", fmt.Errorf("flow: driver paused")
	}
	if _, exists := d.nodes[id]; exists {
		d.mu.Unlock()
		return "", fmt.Errorf("flow: root %s already exists", id)
	}
	d.mu.Unlock()
	return d.startWithID(id, def, handlers, now, input)
}

func (d *Driver) startWithID(id string, def *Definition, handlers map[string]Handler, now time.Time, input any) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return "", fmt.Errorf("flow: driver closed")
	}
	if d.paused {
		return "", fmt.Errorf("flow: driver paused")
	}
	if id == "" || d.nodes[id] != nil {
		return "", fmt.Errorf("flow: invalid root id %q", id)
	}
	e, err := New(def, handlers, now)
	if err != nil {
		return "", err
	}
	e.SetContext(d.Ctx)
	e.Host = d.Host
	e.MaxSteps = d.MaxSteps
	n := &driverNode{id: id, engine: e, children: make(map[string]string), cmds: make(chan driverCmd, 64), stop: make(chan struct{}), finished: make(chan struct{})}
	if d.Store != nil {
		e.RecordEvents = false
		e.OnEvent = func(ev Event) { n.events = append(n.events, ev) }
	}
	if err := e.StartWithID(id, input); err != nil {
		return "", err
	}
	if err := d.acquireNode(n); err != nil {
		return "", err
	}
	if err := d.saveNode(n); err != nil {
		return "", err
	}
	d.nodes[id] = n
	d.ensureKeeper()
	go d.run(n)
	return id, nil
}

// StartChild 由 Handler 在父 Flow 的 goroutine 中调用；创建后立即拥有独立
// 执行单元，父继续自己的流程。
func (d *Driver) StartChild(parentID, callKey string, def *Definition, handlers map[string]Handler, input any) (string, error) {
	if callKey == "" {
		return "", fmt.Errorf("flow: child call key is required")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return "", fmt.Errorf("flow: driver closed")
	}
	if d.paused {
		return "", fmt.Errorf("flow: driver paused")
	}
	parent := d.nodes[parentID]
	if parent == nil {
		return "", fmt.Errorf("flow: unknown parent %s", parentID)
	}
	if parent.done {
		return "", fmt.Errorf("flow: parent %s is done", parentID)
	}
	if childID, ok := parent.children[callKey]; ok {
		return childID, nil
	}
	var id string
	for {
		d.seq++
		id = fmt.Sprintf("%s#%d", def.ID, d.seq)
		if _, exists := d.nodes[id]; !exists {
			break
		}
	}
	e, err := New(def, handlers, parent.engine.Now)
	if err != nil {
		return "", err
	}
	e.SetContext(d.Ctx)
	e.Host = d.Host
	e.MaxSteps = d.MaxSteps
	child := &driverNode{id: id, engine: e, parent: parentID, callKey: callKey, children: make(map[string]string), cmds: make(chan driverCmd, 64), stop: make(chan struct{}), finished: make(chan struct{})}
	if d.Store != nil {
		e.RecordEvents = false
		e.OnEvent = func(ev Event) { child.events = append(child.events, ev) }
	}
	if err := e.StartWithID(id, input); err != nil {
		return "", err
	}
	if err := d.acquireNode(child); err != nil {
		return "", err
	}
	if err := d.saveNode(child); err != nil {
		return "", err
	}
	d.nodes[id] = child
	parent.children[callKey] = id
	// 持久化父子边：父快照的 Vars 记录 childID，恢复时据此递归加载整棵树。
	if parent.engine.Inst.Vars == nil {
		parent.engine.Inst.Vars = map[string]any{}
	}
	parent.engine.Inst.Vars[ChildLinkKey(callKey)] = id
	d.ensureKeeper()
	go d.run(child)
	return id, nil
}

// Deliver 向指定 Flow 投递信号。
func (d *Driver) Deliver(id string, sig Signal) error { return d.deliver(id, sig, false) }

func (d *Driver) deliver(id string, sig Signal, internal bool) error {
	d.mu.Lock()
	n := d.nodes[id]
	closed := d.closed
	paused := d.paused
	done := n != nil && n.done
	d.mu.Unlock()
	if closed {
		return fmt.Errorf("flow: driver closed")
	}
	if paused && !internal {
		return fmt.Errorf("flow: driver paused")
	}
	if n == nil {
		return fmt.Errorf("flow: unknown flow %s", id)
	}
	if done {
		return fmt.Errorf("flow: flow %s is done", id)
	}
	select {
	case n.cmds <- driverCmd{sig: &sig}:
		return nil
	default:
		return fmt.Errorf("flow: flow %s inbox full", id)
	}
}

// Advance 推进指定 Flow 的逻辑时钟（用于 wait/retry 超时）。
func (d *Driver) Advance(id string, dur time.Duration) error {
	d.mu.Lock()
	n := d.nodes[id]
	d.mu.Unlock()
	if n == nil {
		return fmt.Errorf("flow: unknown flow %s", id)
	}
	select {
	case n.cmds <- driverCmd{advance: dur}:
		return nil
	default:
		return fmt.Errorf("flow: flow %s inbox full", id)
	}
}

// NotifyParent 让活动子 Flow 向父 inbox 投递非终态通知（detach ack 等）。
// 不结束子 Flow，也不写 ChildResult。
func (d *Driver) NotifyParent(childID string, payload any) error {
	d.mu.Lock()
	n := d.nodes[childID]
	if n == nil {
		d.mu.Unlock()
		return fmt.Errorf("flow: unknown flow %s", childID)
	}
	parentID, callKey := n.parent, n.callKey
	d.mu.Unlock()
	if parentID == "" || callKey == "" {
		return fmt.Errorf("flow: flow %s has no parent", childID)
	}
	return d.deliver(parentID, Signal{Kind: SigChild, Key: callKey, Payload: payload}, true)
}

// Interject 把插话路由到最深的未完成后代（不查询 Engine 内部等待表，避免
// 跨 goroutine 读 Engine）。需要精确目标时用 Deliver(id, sig)。
func (d *Driver) Interject(rootID string, sig Signal) error {
	d.mu.Lock()
	target := d.deepestActiveLocked(rootID)
	d.mu.Unlock()
	if target == "" {
		return fmt.Errorf("flow: unknown flow %s", rootID)
	}
	return d.Deliver(target, sig)
}

// Children 返回某 Flow 当前已知的子 Flow ID（用于驱动/测试等待子启动）。
func (d *Driver) Children(id string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.childIDsLocked(d.nodes[id])
}

// Result 返回已完成 Flow 的最终结果。
func (d *Driver) Result(id string) (ChildResult, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.nodes[id]
	if n == nil || !n.done {
		return ChildResult{}, false
	}
	return n.result, true
}

// Done 报告 Flow 是否完成。
func (d *Driver) Done(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.nodes[id]
	return n != nil && n.done
}

// Wait 等待 Flow 完成；timeout<=0 表示不设超时。
func (d *Driver) Wait(id string, timeout time.Duration) (ChildResult, error) {
	d.mu.Lock()
	n := d.nodes[id]
	d.mu.Unlock()
	if n == nil {
		return ChildResult{}, fmt.Errorf("flow: unknown flow %s", id)
	}
	if timeout <= 0 {
		<-n.finished
	} else {
		select {
		case <-n.finished:
		case <-time.After(timeout):
			return ChildResult{}, fmt.Errorf("flow: wait %s timeout", id)
		}
	}
	d.mu.Lock()
	perr := n.persistErr
	d.mu.Unlock()
	if perr != nil {
		return ChildResult{}, perr
	}
	r, ok := d.Result(id)
	if !ok {
		return ChildResult{}, fmt.Errorf("flow: flow %s has no result", id)
	}
	return r, nil
}

// Cancel 级联取消 Flow 及所有子 Flow。
func (d *Driver) Cancel(id string) {
	d.mu.Lock()
	n := d.nodes[id]
	children := d.childIDsLocked(n)
	d.mu.Unlock()
	if n == nil {
		return
	}
	for _, childID := range children {
		d.Cancel(childID)
	}
	// 先取消 ExecCtx，唤醒阻塞中的 Handler；状态变更仍由 runner 命令处理。
	n.engine.CancelContext()
	select {
	case n.cmds <- driverCmd{cancel: true}:
	default:
	}
}

// CancelCall 取消父 Flow 下 callKey 的子 Flow。
func (d *Driver) CancelCall(parentID, callKey string) {
	d.mu.Lock()
	parent := d.nodes[parentID]
	var childID string
	if parent != nil {
		childID = parent.children[callKey]
	}
	d.mu.Unlock()
	if childID != "" {
		d.Cancel(childID)
	}
}

// Close 停止所有 Flow 执行单元。
func (d *Driver) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	nodes := make([]*driverNode, 0, len(d.nodes))
	for _, n := range d.nodes {
		nodes = append(nodes, n)
	}
	d.mu.Unlock()
	select {
	case <-d.leaseStop:
	default:
		close(d.leaseStop)
	}
	for _, n := range nodes {
		close(n.stop)
	}
	for _, n := range nodes {
		<-n.finished
		d.releaseNode(n)
	}
}

func (d *Driver) acquireNode(n *driverNode) error {
	if d.Leases == nil {
		return nil
	}
	ttl := d.TTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	owner := d.Owner
	if owner == "" {
		owner = "driver"
	}
	lease, err := d.Leases.Acquire(n.id, owner, ttl)
	if err != nil {
		return err
	}
	n.lease = lease
	return nil
}

func (d *Driver) releaseNode(n *driverNode) {
	if d.Leases == nil || n == nil || n.lease.Epoch == 0 {
		return
	}
	_ = d.Leases.Release(n.id, n.lease.Owner, n.lease.Epoch)
	n.lease = Lease{}
}

func (d *Driver) ensureKeeper() {
	if d.Leases == nil {
		return
	}
	d.keeperOnce.Do(func() { go d.leaseKeeper() })
}

func (d *Driver) leaseKeeper() {
	ttl := d.TTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	interval := ttl / 3
	if interval < time.Second {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			d.renewAll()
		case <-d.leaseStop:
			return
		}
	}
}

func (d *Driver) renewAll() {
	d.mu.Lock()
	nodes := make([]*driverNode, 0, len(d.nodes))
	for _, n := range d.nodes {
		if !n.done {
			nodes = append(nodes, n)
		}
	}
	d.mu.Unlock()
	for _, n := range nodes {
		if n.lease.Epoch == 0 {
			continue
		}
		renewed, err := d.Leases.Renew(n.id, n.lease.Owner, n.lease.Epoch, d.TTL)
		if err != nil {
			d.mu.Lock()
			n.persistErr = err
			d.mu.Unlock()
			select {
			case n.cmds <- driverCmd{cancel: true}:
			default:
			}
			continue
		}
		n.lease = renewed
	}
}

func (d *Driver) run(n *driverNode) {
	defer close(n.finished)
	tick := d.Tick
	var ticker *time.Ticker
	if tick > 0 {
		ticker = time.NewTicker(tick)
		defer ticker.Stop()
	}
	last := time.Now()
	n.engine.Run()
	if err := d.saveNode(n); err != nil {
		d.mu.Lock()
		n.persistErr = err
		d.mu.Unlock()
		n.engine.CancelFlow()
		d.finish(n)
		return
	}
	if n.engine.Inst.Done {
		d.finish(n)
		return
	}
	for {
		var cmd *driverCmd
		select {
		case c := <-n.cmds:
			cmd = &c
		case <-func() <-chan time.Time {
			if ticker == nil {
				return nil
			}
			return ticker.C
		}():
			cmd = nil
		case <-n.stop:
			return
		}
		if cmd != nil {
			if cmd.barrier != nil {
				close(cmd.barrier)
				continue
			}
			if cmd.cancel {
				n.engine.CancelFlow()
			} else if cmd.sig != nil {
				_ = n.engine.Deliver(*cmd.sig)
			}
			if cmd.advance > 0 {
				n.engine.Advance(cmd.advance)
			}
			if cmd.reply != nil {
				cmd.reply <- nil
			}
		} else if ticker != nil {
			d.mu.Lock()
			paused := d.paused
			d.mu.Unlock()
			if !paused {
				now := time.Now()
				n.engine.Advance(now.Sub(last))
				last = now
			}
		}
		n.engine.Run()
		if err := d.saveNode(n); err != nil {
			n.persistErr = err
			n.engine.CancelFlow()
			d.finish(n)
			return
		}
		if n.engine.Inst.Done {
			d.finish(n)
			return
		}
	}
}

func (d *Driver) saveNode(n *driverNode) error {
	if d.Store == nil || n == nil || n.engine == nil {
		return nil
	}
	snap, err := n.engine.Checkpoint()
	if err != nil {
		return err
	}
	events := n.events
	req := CommitRequest{
		Checkpoint:       Checkpoint{FlowID: n.id, Snapshot: snap},
		Events:           events,
		ExpectedRevision: n.revision,
		ExpectedCursor:   n.cursor,
	}
	var cp Checkpoint
	if fs, ok := d.Store.(FencedStore); ok && d.Leases != nil {
		lease, held := d.Leases.Current(n.id)
		if !held {
			return ErrLeaseLost
		}
		cp, err = fs.CommitFenced(req, lease.Epoch)
	} else {
		cp, err = d.Store.Commit(req)
	}
	if err != nil {
		return err
	}
	n.revision = cp.Revision
	n.cursor = cp.EventCursor
	n.events = nil
	return nil
}

// LoadRoot 从 Store 恢复一个根 Flow 到 Driver 的独立执行单元。
func (d *Driver) LoadRoot(id string, def *Definition, handlers map[string]Handler) error {
	if d.Store == nil {
		return fmt.Errorf("flow: driver load requires store")
	}
	if id == "" || def == nil {
		return fmt.Errorf("flow: load requires id and definition")
	}
	cp, ok, err := d.Store.LoadCheckpoint(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("flow: no checkpoint for %s", id)
	}
	e, err := Restore(def, handlers, cp.Snapshot.Now, cp.Snapshot)
	if err != nil {
		return err
	}
	e.SetContext(d.Ctx)
	e.Host = d.Host
	n := &driverNode{id: id, engine: e, revision: cp.Revision, cursor: cp.EventCursor, children: make(map[string]string), cmds: make(chan driverCmd, 64), stop: make(chan struct{}), finished: make(chan struct{})}
	if d.Store != nil {
		e.RecordEvents = false
		e.OnEvent = func(ev Event) { n.events = append(n.events, ev) }
	}
	if err := d.acquireNode(n); err != nil {
		return err
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return fmt.Errorf("flow: driver closed")
	}
	d.nodes[id] = n
	d.mu.Unlock()
	d.ensureKeeper()
	if e.Inst.Done {
		n.done = true
		n.result = ChildResult{FlowID: id, Final: e.Inst.Final, Output: e.Output(), Error: engineError(e)}
		close(n.finished)
		return nil
	}
	go d.run(n)
	return nil
}

func (d *Driver) finish(n *driverNode) {
	result := ChildResult{FlowID: n.id, Final: n.engine.Inst.Final, Output: n.engine.Output(), Error: engineError(n.engine)}
	d.mu.Lock()
	if n.done {
		d.mu.Unlock()
		return
	}
	n.done = true
	n.result = result
	parentID, callKey := n.parent, n.callKey
	d.mu.Unlock()
	if parentID != "" {
		if err := d.deliver(parentID, Signal{Kind: SigChild, Key: callKey, Payload: result}, true); err != nil {
			d.mu.Lock()
			d.late = append(d.late, LateChildResult{Parent: parentID, CallKey: callKey, Result: result})
			d.mu.Unlock()
		}
	}
}

// LateResults 返回父已结束/无法投递的子结果，驱动层必须消费。
func (d *Driver) LateResults() []LateChildResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]LateChildResult(nil), d.late...)
}

func (d *Driver) deepestActiveLocked(id string) string {
	n := d.nodes[id]
	if n == nil || n.done {
		return ""
	}
	children := make([]string, 0, len(n.children))
	for _, childID := range n.children {
		children = append(children, childID)
	}
	sort.Strings(children)
	for _, childID := range children {
		if got := d.deepestActiveLocked(childID); got != "" {
			return got
		}
	}
	return id
}

func (d *Driver) childIDsLocked(n *driverNode) []string {
	if n == nil {
		return nil
	}
	keys := make([]string, 0, len(n.children))
	for key := range n.children {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, n.children[key])
	}
	return out
}
