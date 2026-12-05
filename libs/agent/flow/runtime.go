package flow

import (
	"fmt"
	"time"
)

// Runtime 把 Host、Store、Lease 组合成一个可接入业务的驱动：
// 单写者租约、checkpoint + 事件游标原子提交、命令去重。
//
// Runtime 不是“一个 loop 跑所有子流程”：每个 Flow 仍由自己的 Engine 推进；
// Runtime 只是驱动层的一层事务边界。
type Runtime struct {
	Host   *Host
	Store  Store
	Leases LeaseStore
	Owner  string
	TTL    time.Duration

	leases    map[string]Lease
	revisions map[string]uint64
	cursors   map[string]uint64
	events    map[string][]Event
}

// NewRuntime 创建驱动；Store 必填，Leases 可为 nil（单进程无租约）。
func NewRuntime(host *Host, store Store, leases LeaseStore, owner string, ttl time.Duration) (*Runtime, error) {
	if store == nil {
		return nil, fmt.Errorf("flow: runtime requires store")
	}
	if host == nil {
		host = NewHost()
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if owner == "" {
		owner = "runtime"
	}
	r := &Runtime{
		Host: host, Store: store, Leases: leases, Owner: owner, TTL: ttl,
		leases: make(map[string]Lease), revisions: make(map[string]uint64), cursors: make(map[string]uint64),
		events: make(map[string][]Event),
	}
	prev := host.OnEvent
	host.OnEvent = func(flowID string, ev Event) {
		r.events[flowID] = append(r.events[flowID], ev)
		if prev != nil {
			prev(flowID, ev)
		}
	}
	return r, nil
}

// Start 启动根 Flow，获取租约并提交初始 checkpoint/事件。
func (r *Runtime) Start(def *Definition, handlers map[string]Handler, now time.Time, input any) (string, error) {
	id, err := r.Host.Start(def, handlers, now, input)
	if err != nil {
		return "", err
	}
	if n := r.Host.Flow(id); n != nil && n.Engine != nil {
		n.Engine.RecordEvents = false
	}
	if err := r.acquire(id); err != nil {
		r.Host.Cancel(id)
		return "", err
	}
	if err := r.commit(id); err != nil {
		return "", err
	}
	return id, nil
}

// Load 从 Store 恢复一个已有 Flow，并回填 revision/事件游标；之后 Run 可继续。
func (r *Runtime) Load(id string, def *Definition, handlers map[string]Handler) error {
	if id == "" || def == nil {
		return fmt.Errorf("flow: load requires id and definition")
	}
	cp, ok, err := r.Store.LoadCheckpoint(id)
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
	if err := r.Host.Attach(id, e); err != nil {
		return err
	}
	if err := r.acquire(id); err != nil {
		return err
	}
	r.revisions[id] = cp.Revision
	r.cursors[id] = cp.EventCursor
	return nil
}

// Run 驱动一个 Flow 到 idle，并原子提交 checkpoint + 新增事件。
func (r *Runtime) Run(id string) error {
	n := r.Host.Flow(id)
	if n == nil || n.Engine == nil {
		return fmt.Errorf("flow: unknown flow %s", id)
	}
	if err := r.renew(id); err != nil {
		return err
	}
	if err := r.Host.Run(id); err != nil {
		return err
	}
	return r.commit(id)
}

// Deliver 向指定 Flow 投递信号；commandID 写入 Signal.Dedupe，由 Engine 的
// Seen 随 checkpoint 原子持久化。不要先 MarkCommand 再投递：那会在崩溃窗口
// 丢命令。
func (r *Runtime) Deliver(id, commandID string, sig Signal) error {
	if commandID != "" && sig.Dedupe == "" {
		sig.Dedupe = commandID
	}
	return r.Host.Deliver(id, sig)
}

// Interject 把插话路由到活动后代；去重同样交给目标 Flow 的 Engine.Seen。
func (r *Runtime) Interject(rootID, commandID string, sig Signal) error {
	if commandID != "" && sig.Dedupe == "" {
		sig.Dedupe = commandID
	}
	return r.Host.Interject(rootID, sig)
}

// Result 返回 Flow 最终结果。
func (r *Runtime) Result(id string) (ChildResult, bool) { return r.Host.Result(id) }

// Close 释放本 Runtime 持有的租约。
func (r *Runtime) Close() {
	if r.Leases == nil {
		return
	}
	for id, lease := range r.leases {
		_ = r.Leases.Release(id, r.Owner, lease.Epoch)
		delete(r.leases, id)
	}
}

func (r *Runtime) acquire(id string) error {
	if r.Leases == nil {
		return nil
	}
	lease, err := r.Leases.Acquire(id, r.Owner, r.TTL)
	if err != nil {
		return err
	}
	r.leases[id] = lease
	return nil
}

func (r *Runtime) renew(id string) error {
	if r.Leases == nil {
		return nil
	}
	lease, ok := r.leases[id]
	if ok {
		renewed, err := r.Leases.Renew(id, r.Owner, lease.Epoch, r.TTL)
		if err == nil {
			r.leases[id] = renewed
			return nil
		}
		delete(r.leases, id)
	}
	return r.acquire(id)
}

func (r *Runtime) commit(id string) error {
	n := r.Host.Flow(id)
	if n == nil || n.Engine == nil {
		return fmt.Errorf("flow: unknown flow %s", id)
	}
	snap, err := n.Engine.Checkpoint()
	if err != nil {
		return err
	}
	pending := append([]Event(nil), r.events[id]...)
	req := CommitRequest{
		Checkpoint:       Checkpoint{FlowID: id, Snapshot: snap},
		Events:           pending,
		ExpectedRevision: r.revisions[id],
		ExpectedCursor:   r.cursors[id],
	}
	var cp Checkpoint
	if fs, ok := r.Store.(FencedStore); ok && r.Leases != nil {
		lease, held := r.leases[id]
		if !held {
			return ErrLeaseLost
		}
		cp, err = fs.CommitFenced(req, lease.Epoch)
	} else {
		cp, err = r.Store.Commit(req)
	}
	if err != nil {
		return err
	}
	r.revisions[id] = cp.Revision
	r.cursors[id] = cp.EventCursor
	delete(r.events, id)
	return nil
}
