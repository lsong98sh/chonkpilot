package flow

import (
	"context"
	"fmt"
	"sort"
)

// DriverState 是 Driver 的整棵 Flow 树快照。
type DriverState struct {
	Nodes []DriverNodeState
	Late  []LateChildResult
}

// DriverNodeState 是单个 Flow 的绑定关系 + checkpoint + 持久化游标。
type DriverNodeState struct {
	ID          string
	Parent      string
	CallKey     string
	Children    map[string]string
	Snapshot    Snapshot
	Done        bool
	Result      ChildResult
	Revision    uint64
	EventCursor uint64
}

// State 导出 Driver 树。调用前应确保各 Flow 处于 idle（无 Step 正在执行）；
// 运行中的 Engine 快照会被 Restore 拒绝（running 保护）。
func (d *Driver) State() DriverState {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	d.mu.Lock()
	d.paused = true
	nodes := make([]*driverNode, 0, len(d.nodes))
	for _, n := range d.nodes {
		nodes = append(nodes, n)
	}
	d.mu.Unlock()

	barriers := make([]chan struct{}, len(nodes))
	for i, n := range nodes {
		b := make(chan struct{})
		barriers[i] = b
		select {
		case n.cmds <- driverCmd{barrier: b}:
		case <-n.finished:
		case <-n.stop:
		}
	}
	for i, n := range nodes {
		select {
		case <-barriers[i]:
		case <-n.finished:
		case <-n.stop:
		}
	}

	d.mu.Lock()
	defer func() {
		d.paused = false
		d.mu.Unlock()
	}()
	ids := make([]string, 0, len(d.nodes))
	for id := range d.nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	st := DriverState{Late: append([]LateChildResult(nil), d.late...)}
	for _, id := range ids {
		n := d.nodes[id]
		if n == nil || n.engine == nil {
			continue
		}
		children := make(map[string]string, len(n.children))
		for k, v := range n.children {
			children[k] = v
		}
		st.Nodes = append(st.Nodes, DriverNodeState{
			ID: n.id, Parent: n.parent, CallKey: n.callKey, Children: children,
			Snapshot: n.engine.Snapshot(), Done: n.done, Result: n.result,
			Revision: n.revision, EventCursor: n.cursor,
		})
	}
	return st
}

// LoadTreeFromStore 递归加载整棵已持久化 Flow 树：父快照的保留 Vars 记录子
// FlowID，子 Flow 各自有 checkpoint。root 不存在返回 ok=false（新轮）。
func LoadTreeFromStore(ctx context.Context, rootID string, factory FlowFactory, store Store) (*Driver, bool, error) {
	if rootID == "" || factory == nil || store == nil {
		return nil, false, fmt.Errorf("flow: tree load requires root id, factory and store")
	}
	root, ok, err := store.LoadCheckpoint(rootID)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, nil
	}
	st := DriverState{}
	visited := map[string]bool{}
	var walk func(id, parent, callKey string) error
	walk = func(id, parent, callKey string) error {
		if id == "" {
			return fmt.Errorf("flow: tree link has empty flow id")
		}
		if visited[id] {
			return fmt.Errorf("flow: tree cycle/duplicate at %s", id)
		}
		visited[id] = true
		cp := root
		if id != rootID {
			var ok bool
			var err error
			cp, ok, err = store.LoadCheckpoint(id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("flow: tree references missing flow %s", id)
			}
		}
		snap := cp.Snapshot
		if snap.FlowID != id {
			return fmt.Errorf("flow: tree checkpoint %s snapshot flow id %s", id, snap.FlowID)
		}
		def, _, err := factory(snap)
		if err != nil {
			return err
		}
		ns := DriverNodeState{
			ID: id, Parent: parent, CallKey: callKey, Children: map[string]string{},
			Snapshot: snap, Done: snap.Done, Revision: cp.Revision, EventCursor: cp.EventCursor,
		}
		ns.Result = childResultFromSnapshot(def, snap)
		keys := make([]string, 0, len(snap.Vars))
		for key := range snap.Vars {
			if _, ok := ChildCallKeyFromVar(key); ok {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			childCallKey, _ := ChildCallKeyFromVar(key)
			childID, _ := snap.Vars[key].(string)
			if childID == "" {
				return fmt.Errorf("flow: %s child link %s has invalid id", id, key)
			}
			ns.Children[childCallKey] = childID
			if err := walk(childID, id, childCallKey); err != nil {
				return err
			}
		}
		st.Nodes = append(st.Nodes, ns)
		return nil
	}
	if err := walk(rootID, "", ""); err != nil {
		return nil, false, err
	}
	d, err := LoadTree(ctx, st, factory, store)
	if err != nil {
		return nil, false, err
	}
	return d, true, nil
}

func childResultFromSnapshot(def *Definition, snap Snapshot) ChildResult {
	res := ChildResult{FlowID: snap.FlowID, Final: snap.Final, Error: snap.FinalReason}
	for _, act := range snap.Acts {
		if act.Node == def.Complete {
			res.Output = act.Output
			break
		}
	}
	return res
}

// LoadTree 从 DriverState 重建整棵 Flow 树（每个活动 Flow 恢复独立 goroutine）。
// 快照必须来自 idle 状态的 Driver；Done 子节点会向仍等待的父节点补投结果。
func LoadTree(ctx context.Context, st DriverState, factory FlowFactory, store Store) (*Driver, error) {
	if factory == nil {
		return nil, fmt.Errorf("flow: driver load requires factory")
	}
	d := NewDriver(ctx)
	d.Store = store
	d.late = append(d.late, st.Late...)
	byID := make(map[string]*driverNode, len(st.Nodes))
	for _, ns := range st.Nodes {
		if ns.ID == "" {
			return nil, fmt.Errorf("flow: driver state node without id")
		}
		if _, ok := byID[ns.ID]; ok {
			return nil, fmt.Errorf("flow: driver state duplicate node %s", ns.ID)
		}
		if ns.Snapshot.FlowID != ns.ID {
			return nil, fmt.Errorf("flow: driver state %s snapshot flow id %s", ns.ID, ns.Snapshot.FlowID)
		}
		def, handlers, err := factory(ns.Snapshot)
		if err != nil {
			return nil, err
		}
		e, err := Restore(def, handlers, ns.Snapshot.Now, ns.Snapshot)
		if err != nil {
			return nil, fmt.Errorf("flow: restore %s: %w", ns.ID, err)
		}
		e.SetContext(d.Ctx)
		e.Host = d.Host
		e.MaxSteps = d.MaxSteps
		n := &driverNode{
			id: ns.ID, engine: e, parent: ns.Parent, callKey: ns.CallKey,
			children: make(map[string]string), done: ns.Done, result: ns.Result,
			revision: ns.Revision, cursor: ns.EventCursor,
			cmds: make(chan driverCmd, 64), stop: make(chan struct{}), finished: make(chan struct{}),
		}
		if d.Store != nil {
			e.RecordEvents = false
			e.OnEvent = func(ev Event) { n.events = append(n.events, ev) }
		}
		for k, v := range ns.Children {
			n.children[k] = v
		}
		byID[ns.ID] = n
		d.nodes[ns.ID] = n
	}
	roots := 0
	for id, n := range byID {
		if n.parent == "" {
			roots++
			continue
		}
		p := byID[n.parent]
		if p == nil {
			return nil, fmt.Errorf("flow: driver state %s unknown parent %s", id, n.parent)
		}
		if n.callKey == "" || p.children[n.callKey] != id {
			return nil, fmt.Errorf("flow: driver state %s parent link mismatch", id)
		}
	}
	if roots != 1 {
		return nil, fmt.Errorf("flow: driver state has %d roots, want 1", roots)
	}
	for id, n := range byID {
		for key, childID := range n.children {
			c := byID[childID]
			if c == nil || c.parent != id || c.callKey != key {
				return nil, fmt.Errorf("flow: driver state %s bad child link %s", id, key)
			}
		}
	}
	// cycle/reachability
	visited := map[string]bool{}
	var walk func(string) error
	walk = func(id string) error {
		if visited[id] {
			return fmt.Errorf("flow: driver state cycle at %s", id)
		}
		visited[id] = true
		for _, child := range byID[id].children {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	for id, n := range byID {
		if n.parent == "" {
			if err := walk(id); err != nil {
				return nil, err
			}
		}
	}
	if len(visited) != len(byID) {
		return nil, fmt.Errorf("flow: driver state has %d unreachable nodes", len(byID)-len(visited))
	}
	for _, n := range byID {
		if n.done {
			close(n.finished)
			continue
		}
		go d.run(n)
	}
	// 已完成子结果对账：父仍等待/InFlight 且父 mailbox 无同 key 信号时补投。
	for _, n := range byID {
		if !n.done || n.parent == "" {
			continue
		}
		p := byID[n.parent]
		if p == nil || p.done {
			continue
		}
		if (p.engine.WaiterForKey(n.callKey) || p.engine.HasInFlight(n.callKey)) && !p.engine.HasQueuedSignal(n.callKey) {
			_ = d.Deliver(p.id, Signal{Kind: SigChild, Key: n.callKey, Payload: n.result})
		}
	}
	return d, nil
}
