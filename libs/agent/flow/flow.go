// Package flow 是一个小型、可持久的 token 流程引擎原型。
//
// 设计目标（见 docs/agent-kernel/场景目录与内核目标.md）：
//   - 节点只有六类：Entry / Action / Wait / Fork / Join / Complete；
//   - 边只有 forward / on_error；分支收敛到 Fork 的条件出边；
//   - 运行时单位是 Activation（不是 Node）：循环新激活、重试同激活；
//   - Wait 挂起直到信号/超时；Park 返回调度器但不结束；
//   - Async 接受即返回并登记执行中容器；Complete 前必须等容器清空（wait for complete）；
//   - 失败/中断/未知三态分开；重试由内核执行；
//   - 单写者（每个 Flow 实例一个引擎循环），结果以 Signal 回灌。
package flow

import (
	"fmt"
	"time"
)

// Kind 是节点类型。
type Kind string

const (
	KindEntry    Kind = "entry"
	KindAction   Kind = "action"
	KindWait     Kind = "wait"
	KindFork     Kind = "fork"
	KindJoin     Kind = "join"
	KindComplete Kind = "complete"
)

// ForkMode 决定 Fork 的条件出边如何求值。
type ForkMode string

const (
	ForkParallel  ForkMode = "parallel"
	ForkInclusive ForkMode = "inclusive"
	ForkExclusive ForkMode = "exclusive"
)

// JoinMode 决定汇合条件。
type JoinMode string

const (
	JoinAll JoinMode = "all"
	JoinAny JoinMode = "any"
)

// EdgeKind 是边类型。
type EdgeKind string

const (
	EdgeForward EdgeKind = "forward"
	EdgeError   EdgeKind = "on_error"
)

// Edge 是一条有向边。Cond 仅用于 Fork 的出边（纯谓词，只读实例变量）。
type Edge struct {
	To   string
	Kind EdgeKind
	Cond func(*Instance) bool
}

// Retry 是节点策略：失败重试次数与退避。
type Retry struct {
	MaxAttempts int           // 含首次；<=1 表示不重试
	Backoff     time.Duration // 指数退避基数
}

// Node 是一个流程节点。策略字段只对适用的节点类型生效。
type Node struct {
	ID   string
	Kind Kind

	// Action 节点使用。
	Action     string
	Idempotent bool

	// Fork 节点使用；Join 是与之配对的 Join 节点 ID。
	ForkMode ForkMode
	Join     string
	// Fanout 非 nil 时按运行时集合动态展开分支（parallel-for）。
	Fanout func(*Instance, *Activation) []Edge

	// Join 节点使用。
	JoinMode JoinMode

	// Wait 节点使用：Key 生成关联键；Timeout 到期后 TimeoutResult 非 nil 则
	// 以该值完成等待，否则按失败处理。
	Key           func(*Instance, *Activation) string
	Timeout       time.Duration
	TimeoutResult func(*Instance, *Activation) any

	Retry Retry
	Edges []Edge
}

// Definition 是流程定义（数据）。Version 用于恢复时固定模板版本。
type Definition struct {
	ID       string
	Version  int
	Entry    string
	Complete string
	Nodes    map[string]*Node
}

func hasForward(n *Node) bool {
	for _, e := range n.Edges {
		if e.Kind != EdgeError {
			return true
		}
	}
	return false
}

// Node 返回节点定义。
func (d *Definition) Node(id string) *Node { return d.Nodes[id] }

// Validate 校验结构不变量：唯一 Entry/Complete、可达性、边与 Fork/Join 配对。
func (d *Definition) Validate() error {
	if d == nil || len(d.Nodes) == 0 {
		return fmt.Errorf("flow: empty definition")
	}
	if d.ID == "" {
		return fmt.Errorf("flow: definition id is required")
	}
	entry, ok := d.Nodes[d.Entry]
	if !ok || entry.Kind != KindEntry {
		return fmt.Errorf("flow: invalid entry %q", d.Entry)
	}
	complete, ok := d.Nodes[d.Complete]
	if !ok || complete.Kind != KindComplete {
		return fmt.Errorf("flow: invalid complete %q", d.Complete)
	}
	for id, n := range d.Nodes {
		if n == nil {
			return fmt.Errorf("flow: node %s is nil", id)
		}
		if n.ID != id {
			return fmt.Errorf("flow: node %s has mismatched id %q", id, n.ID)
		}
		for _, e := range n.Edges {
			if _, ok := d.Nodes[e.To]; !ok {
				return fmt.Errorf("flow: node %s edge to unknown %s", id, e.To)
			}
			switch e.Kind {
			case "", EdgeForward, EdgeError:
			default:
				return fmt.Errorf("flow: node %s edge has invalid kind %q", id, e.Kind)
			}
		}
		switch n.Kind {
		case KindEntry, KindAction, KindWait:
			if !hasForward(n) {
				return fmt.Errorf("flow: node %s has no forward edge", id)
			}
		case KindFork:
			switch n.ForkMode {
			case "", ForkParallel, ForkInclusive, ForkExclusive:
			default:
				return fmt.Errorf("flow: fork %s has invalid mode %q", id, n.ForkMode)
			}
			if n.Join != "" {
				j, ok := d.Nodes[n.Join]
				if !ok || j.Kind != KindJoin {
					return fmt.Errorf("flow: fork %s has invalid join %q", id, n.Join)
				}
			}
			if len(n.Edges) == 0 && n.Fanout == nil {
				return fmt.Errorf("flow: fork %s has no branches", id)
			}
			for _, e := range n.Edges {
				if e.To == n.Join {
					return fmt.Errorf("flow: fork %s has branch to its own join %s", id, n.Join)
				}
			}
		case KindJoin:
			switch n.JoinMode {
			case "", JoinAll, JoinAny:
			default:
				return fmt.Errorf("flow: join %s has invalid mode %q", id, n.JoinMode)
			}
			if !hasForward(n) {
				return fmt.Errorf("flow: join %s has no forward edge", id)
			}
		case KindComplete:
			if len(n.Edges) > 0 {
				return fmt.Errorf("flow: complete %s must not have outgoing edges", id)
			}
		default:
			return fmt.Errorf("flow: node %s has invalid kind %q", id, n.Kind)
		}
	}
	completeCount := 0
	for id, n := range d.Nodes {
		if n.Kind == KindComplete {
			completeCount++
			if id != d.Complete {
				return fmt.Errorf("flow: node %s is an extra complete (want %s)", id, d.Complete)
			}
		}
	}
	if completeCount != 1 {
		return fmt.Errorf("flow: definition has %d complete nodes", completeCount)
	}
	// 可达性：从 Entry 出发能到达所有节点，且所有路径不越过 Complete。
	seen := map[string]bool{}
	var walk func(string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		n := d.Nodes[id]
		if n.Kind == KindComplete {
			return
		}
		for _, e := range n.Edges {
			walk(e.To)
		}
		if n.Kind == KindFork && n.Join != "" {
			if j, ok := d.Nodes[n.Join]; ok {
				walk(j.ID)
			}
		}
	}
	walk(d.Entry)
	for id := range d.Nodes {
		if !seen[id] {
			return fmt.Errorf("flow: node %s is not reachable from entry", id)
		}
	}
	// 入边检查：Entry 无入边。
	for id, n := range d.Nodes {
		if id == d.Entry {
			continue
		}
		for _, in := range d.Nodes {
			for _, e := range in.Edges {
				if e.To == d.Entry {
					return fmt.Errorf("flow: entry %s must not have incoming edges", d.Entry)
				}
			}
		}
		_ = n
	}
	return nil
}
