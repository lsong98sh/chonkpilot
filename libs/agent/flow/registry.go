package flow

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// DefinitionSpec 是可序列化的 Flow 模板。动态函数通过注册名引用：
// Cond/Key/TimeoutResult/Fanout。只有注册过的回调才能被模板使用。
type DefinitionSpec struct {
	ID       string     `json:"id"`
	Version  int        `json:"version"`
	Entry    string     `json:"entry"`
	Complete string     `json:"complete"`
	Nodes    []NodeSpec `json:"nodes"`
}

// NodeSpec 是节点模板。
type NodeSpec struct {
	ID            string        `json:"id"`
	Kind          Kind          `json:"kind"`
	Action        string        `json:"action,omitempty"`
	Idempotent    bool          `json:"idempotent,omitempty"`
	ForkMode      ForkMode      `json:"forkMode,omitempty"`
	Join          string        `json:"join,omitempty"`
	JoinMode      JoinMode      `json:"joinMode,omitempty"`
	Fanout        string        `json:"fanout,omitempty"`
	Key           string        `json:"key,omitempty"`
	Timeout       time.Duration `json:"timeout,omitempty"`
	TimeoutResult string        `json:"timeoutResult,omitempty"`
	Retry         Retry         `json:"retry,omitempty"`
	Edges         []EdgeSpec    `json:"edges,omitempty"`
}

// EdgeSpec 是边模板；Cond 为注册的条件名。
type EdgeSpec struct {
	To   string   `json:"to"`
	Kind EdgeKind `json:"kind,omitempty"`
	Cond string   `json:"cond,omitempty"`
}

// Registry 是模板版本仓库：同 ID/Version 只允许注册一次（不可变），
// 动态回调按名字注册，模板 Spec 可 JSON 持久化。
type Registry struct {
	mu     sync.RWMutex
	defs   map[string]map[int]*registeredDef
	latest map[string]int
	conds  map[string]func(*Instance) bool
	keys   map[string]func(*Instance, *Activation) string
	times  map[string]func(*Instance, *Activation) any
	fans   map[string]func(*Instance, *Activation) []Edge
}

type registeredDef struct {
	def  *Definition
	spec *DefinitionSpec
}

// NewRegistry 创建模板仓库。
func NewRegistry() *Registry {
	return &Registry{
		defs:   make(map[string]map[int]*registeredDef),
		latest: make(map[string]int),
		conds:  make(map[string]func(*Instance) bool),
		keys:   make(map[string]func(*Instance, *Activation) string),
		times:  make(map[string]func(*Instance, *Activation) any),
		fans:   make(map[string]func(*Instance, *Activation) []Edge),
	}
}

// RegisterCond 注册条件回调；同名重复注册 fail-closed。
func (r *Registry) RegisterCond(name string, fn func(*Instance) bool) error {
	if name == "" || fn == nil {
		return fmt.Errorf("flow: invalid condition registration")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.conds[name]; ok {
		return fmt.Errorf("flow: condition %s already registered", name)
	}
	r.conds[name] = fn
	return nil
}

// RegisterKey 注册 Wait/Park key 生成器。
func (r *Registry) RegisterKey(name string, fn func(*Instance, *Activation) string) error {
	if name == "" || fn == nil {
		return fmt.Errorf("flow: invalid key registration")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.keys[name]; ok {
		return fmt.Errorf("flow: key %s already registered", name)
	}
	r.keys[name] = fn
	return nil
}

// RegisterTimeoutResult 注册等待超时结果生成器。
func (r *Registry) RegisterTimeoutResult(name string, fn func(*Instance, *Activation) any) error {
	if name == "" || fn == nil {
		return fmt.Errorf("flow: invalid timeout result registration")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.times[name]; ok {
		return fmt.Errorf("flow: timeout result %s already registered", name)
	}
	r.times[name] = fn
	return nil
}

// RegisterFanout 注册动态 fan-out 生成器。
func (r *Registry) RegisterFanout(name string, fn func(*Instance, *Activation) []Edge) error {
	if name == "" || fn == nil {
		return fmt.Errorf("flow: invalid fanout registration")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.fans[name]; ok {
		return fmt.Errorf("flow: fanout %s already registered", name)
	}
	r.fans[name] = fn
	return nil
}

// RegisterSpec 解析并注册一个可序列化模板。
func (r *Registry) RegisterSpec(spec DefinitionSpec) error {
	def, err := r.Resolve(spec)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.registerLocked(def, &spec); err != nil {
		return err
	}
	return nil
}

// Register 注册代码构建的模板（无 Spec，不可序列化，仅用于兼容/测试）。
func (r *Registry) Register(def *Definition) error {
	if err := def.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registerLocked(def, nil)
}

func (r *Registry) registerLocked(def *Definition, spec *DefinitionSpec) error {
	if def == nil {
		return fmt.Errorf("flow: nil definition")
	}
	if def.Version <= 0 {
		return fmt.Errorf("flow: definition %s has invalid version %d", def.ID, def.Version)
	}
	byVer := r.defs[def.ID]
	if byVer == nil {
		byVer = make(map[int]*registeredDef)
		r.defs[def.ID] = byVer
	}
	if _, ok := byVer[def.Version]; ok {
		return fmt.Errorf("flow: definition %s@%d already registered", def.ID, def.Version)
	}
	copySpec := spec
	if copySpec != nil {
		s := *spec
		s.Nodes = append([]NodeSpec(nil), spec.Nodes...)
		copySpec = &s
	}
	byVer[def.Version] = &registeredDef{def: cloneDefinition(def), spec: copySpec}
	if def.Version > r.latest[def.ID] {
		r.latest[def.ID] = def.Version
	}
	return nil
}

// Get 取固定版本模板。
func (r *Registry) Get(id string, version int) (*Definition, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	byVer := r.defs[id]
	if byVer == nil {
		return nil, fmt.Errorf("flow: unknown definition %s", id)
	}
	entry := byVer[version]
	if entry == nil {
		return nil, fmt.Errorf("flow: unknown definition %s@%d", id, version)
	}
	return cloneDefinition(entry.def), nil
}

// Latest 取最新版本模板。
func (r *Registry) Latest(id string) (*Definition, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.latest[id]
	if !ok {
		return nil, fmt.Errorf("flow: unknown definition %s", id)
	}
	return cloneDefinition(r.defs[id][v].def), nil
}

// Spec 返回已注册模板的 JSON Spec；代码构建的模板没有 Spec。
func (r *Registry) Spec(id string, version int) (DefinitionSpec, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry := r.defs[id][version]
	if entry == nil || entry.spec == nil {
		return DefinitionSpec{}, false
	}
	return *entry.spec, true
}

// Versions 返回某模板已注册版本。
func (r *Registry) Versions(id string) []int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	byVer := r.defs[id]
	out := make([]int, 0, len(byVer))
	for v := range byVer {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func cloneDefinition(d *Definition) *Definition {
	if d == nil {
		return nil
	}
	out := *d
	out.Nodes = make(map[string]*Node, len(d.Nodes))
	for id, n := range d.Nodes {
		if n == nil {
			out.Nodes[id] = nil
			continue
		}
		cp := *n
		cp.Edges = append([]Edge(nil), n.Edges...)
		cp.Retry = n.Retry
		out.Nodes[id] = &cp
	}
	return &out
}

// Resolve 把 Spec 解析成可执行 Definition（不注册）。
func (r *Registry) Resolve(spec DefinitionSpec) (*Definition, error) {
	if spec.ID == "" {
		return nil, fmt.Errorf("flow: spec id is required")
	}
	if spec.Version <= 0 {
		return nil, fmt.Errorf("flow: spec %s has invalid version %d", spec.ID, spec.Version)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	def := &Definition{ID: spec.ID, Version: spec.Version, Entry: spec.Entry, Complete: spec.Complete, Nodes: make(map[string]*Node, len(spec.Nodes))}
	for _, ns := range spec.Nodes {
		if ns.ID == "" {
			return nil, fmt.Errorf("flow: spec %s has node without id", spec.ID)
		}
		if _, ok := def.Nodes[ns.ID]; ok {
			return nil, fmt.Errorf("flow: spec %s duplicate node %s", spec.ID, ns.ID)
		}
		n := &Node{ID: ns.ID, Kind: ns.Kind, Action: ns.Action, Idempotent: ns.Idempotent, ForkMode: ns.ForkMode, Join: ns.Join, JoinMode: ns.JoinMode, Timeout: ns.Timeout, Retry: ns.Retry}
		if ns.Key != "" {
			fn, ok := r.keys[ns.Key]
			if !ok {
				return nil, fmt.Errorf("flow: spec %s node %s unknown key %s", spec.ID, ns.ID, ns.Key)
			}
			n.Key = fn
		}
		if ns.TimeoutResult != "" {
			fn, ok := r.times[ns.TimeoutResult]
			if !ok {
				return nil, fmt.Errorf("flow: spec %s node %s unknown timeout result %s", spec.ID, ns.ID, ns.TimeoutResult)
			}
			n.TimeoutResult = fn
		}
		if ns.Fanout != "" {
			fn, ok := r.fans[ns.Fanout]
			if !ok {
				return nil, fmt.Errorf("flow: spec %s node %s unknown fanout %s", spec.ID, ns.ID, ns.Fanout)
			}
			n.Fanout = fn
		}
		for _, es := range ns.Edges {
			e := Edge{To: es.To, Kind: es.Kind}
			if es.Cond != "" {
				fn, ok := r.conds[es.Cond]
				if !ok {
					return nil, fmt.Errorf("flow: spec %s node %s unknown condition %s", spec.ID, ns.ID, es.Cond)
				}
				e.Cond = fn
			}
			n.Edges = append(n.Edges, e)
		}
		def.Nodes[ns.ID] = n
	}
	if err := def.Validate(); err != nil {
		return nil, err
	}
	return def, nil
}
