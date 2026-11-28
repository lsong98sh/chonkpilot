// Package dispatch 是 MQ **分发出口的机制层**（清单 49 §2.22.7，S1）：
// 单订阅 ">" → 组装 Event → 问 Policy → 对返回的每个 sink 调其 SendFunc。
//
// 分层边界（强制）：
//   - framework（本包）只做「单订阅 + sink 注册表 + 逐目标投递」；**不得**内置任何主题家族
//     判断（`data-*` / `filesys.*` 等）、`instance_id` / `work_dir` 字段语义、前端 type 映射
//     或兼容事件 —— 这些是业务规则；
//   - 业务规则 = 主仓注入的 Policy（`chonkpilot-gui/mqpolicy` 的 `WorkDirPolicy`）。
//     Policy 未注入 → `AllowAll()`（全投），保证 framework 可独立运行/测试。
//
// sink 的 id / workDir / kind 由注册方提供，SendFunc 决定投递方式（窗口 = Eval
// `window.mq.emitRemote`、插件 = 帧）。本包除总线外不持有任何状态。
package dispatch

import (
	"context"
	"errors"
	"sync"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// SinkKind 是 sink 类型（窗口 / 插件）。framework 不据此做主题判定，仅透传给 Policy。
type SinkKind string

const (
	// SinkWindow 是窗口 sink（GUI 窗口前端）。
	SinkWindow SinkKind = "window"
	// SinkPlugin 是插件 sink（插件进程桥）。
	SinkPlugin SinkKind = "plugin"
)

// Sink 是一个投递目标（字段全部由注册方提供，framework 不解释其语义）。
type Sink struct {
	// ID 是目标标识（窗口 sink = 该窗口的实例 id）。同一 Dispatcher 内唯一：
	// 重复注册同 ID = 覆盖其投递函数。
	ID      string
	WorkDir string
	Kind    SinkKind
	// Instance 是该 sink 的**可选实例归属**（空 = 未声明 / 不限）。framework 不解释其语义，
	// 仅原样透传给 Policy（窗口 sink 通常留空，其 `ID` 即实例 id；插件 sink 由桥在
	// `plugin.hello` 后按会话身份填写）。
	Instance string
}

// Event 是一条待分发事件的只读视图。
type Event struct {
	Topic   string
	Payload []byte
	// Src 是发布方标识（由 Options.Origin 解析；总线载荷无来源字段时为**空**）。
	Src string
}

// Policy 决定一条事件投给哪些 sink（返回空 = 丢弃整条事件）。
type Policy interface {
	Deliver(evt Event, sinks []Sink) []Sink
}

// AllowAll 是全投策略（未注入 Policy 时的缺省）。
func AllowAll() Policy { return allowAll{} }

type allowAll struct{}

// Deliver 原样返回全部 sink。
func (allowAll) Deliver(_ Event, sinks []Sink) []Sink { return sinks }

// SendFunc 把一条事件投递到单个 sink。
type SendFunc func(topic string, payload []byte)

// Origin 解析一条总线事件的发布方标识（写入 Event.Src）。nil = 不解析（Src 恒空）。
// framework 不理解返回值的语义（实例 id / 窗口 id / 其它）；由 Policy 自行约定。
type Origin func(topic string, payload []byte) string

// Options 是分发器构造参数。
type Options struct {
	// Bus 是被订阅的总线（Start 时订阅 ">" 一次）。
	Bus mq.Bus
	// Policy 是分发策略；nil → AllowAll()。
	Policy Policy
	// Origin 是发布方解析钩子；nil → Event.Src 恒空。
	Origin Origin
}

// Dispatcher 是分发出口：**单订阅** ">"，按 Policy 逐目标投递。
type Dispatcher struct {
	bus    mq.Bus
	origin Origin

	mu      sync.RWMutex
	policy  Policy
	entries []entry

	subMu sync.Mutex
	sub   mq.Sub
}

type entry struct {
	sink Sink
	send SendFunc
}

// New 构造分发器（不订阅；由 Start 订阅）。
func New(opts Options) *Dispatcher {
	return &Dispatcher{bus: opts.Bus, policy: opts.Policy, origin: opts.Origin}
}

// SetPolicy 替换分发策略（nil → AllowAll()）。运行期并发安全。
func (d *Dispatcher) SetPolicy(p Policy) {
	d.mu.Lock()
	d.policy = p
	d.mu.Unlock()
}

// RegisterSink 注册一个投递目标（同 ID 覆盖）。send == nil 的注册被忽略。
func (d *Dispatcher) RegisterSink(s Sink, send SendFunc) {
	if send == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.entries {
		if d.entries[i].sink.ID == s.ID {
			d.entries[i] = entry{sink: s, send: send}
			return
		}
	}
	d.entries = append(d.entries, entry{sink: s, send: send})
}

// UnregisterSink 注销该 ID 的注册（幂等；未注册 = 空操作）。
func (d *Dispatcher) UnregisterSink(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.entries[:0]
	for _, e := range d.entries {
		if e.sink.ID != id {
			out = append(out, e)
		}
	}
	d.entries = out
}

// Sinks 返回当前注册目标的快照（注册序）。
func (d *Dispatcher) Sinks() []Sink {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]Sink, 0, len(d.entries))
	for _, e := range d.entries {
		out = append(out, e.sink)
	}
	return out
}

// Start 订阅总线 ">"（相对全通配；前缀由总线 Options.Prefix 注入）。重复调用幂等。
func (d *Dispatcher) Start() error {
	if d.bus == nil {
		return errors.New("dispatch: 总线未注入")
	}
	d.subMu.Lock()
	defer d.subMu.Unlock()
	if d.sub != nil {
		return nil
	}
	sub, err := d.bus.On(">", 0, func(_ context.Context, topic string, v *mq.Value) error {
		d.dispatch(topic, v.Payload)
		return nil
	})
	if err != nil {
		return err
	}
	d.sub = sub
	return nil
}

// Stop 退订（幂等）。
func (d *Dispatcher) Stop() error {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	if d.sub == nil {
		return nil
	}
	err := d.sub.Unsubscribe()
	d.sub = nil
	return err
}

// dispatch 把一条总线事件交给 Policy，再按注册序投递到被选中的 sink。
func (d *Dispatcher) dispatch(topic string, payload []byte) {
	d.mu.RLock()
	policy := d.policy
	origin := d.origin
	sinks := make([]Sink, 0, len(d.entries))
	for _, e := range d.entries {
		sinks = append(sinks, e.sink)
	}
	d.mu.RUnlock()

	evt := Event{Topic: topic, Payload: payload}
	if origin != nil {
		evt.Src = origin(topic, payload)
	}
	if policy == nil {
		policy = allowAll{}
	}
	targets := policy.Deliver(evt, sinks)
	if len(targets) == 0 {
		return
	}

	// 以注册表为准取 SendFunc（Policy 只决定「投给谁」，不持有投递能力），并按**注册序**投递。
	d.mu.RLock()
	sends := make([]SendFunc, 0, len(targets))
	for _, e := range d.entries {
		for _, t := range targets {
			if e.sink == t {
				sends = append(sends, e.send)
				break
			}
		}
	}
	d.mu.RUnlock()

	for _, send := range sends {
		sendSafely(send, topic, payload)
	}
}

// sendSafely 投递到单个 sink：**panic 只波及该 sink**（与改造前「每窗口各自订阅、互不牵连」
// 等价 —— 否则一个 sink 的 panic 会中断其余 sink 的投递）。
func sendSafely(send SendFunc, topic string, payload []byte) {
	defer func() { _ = recover() }()
	send(topic, payload)
}
