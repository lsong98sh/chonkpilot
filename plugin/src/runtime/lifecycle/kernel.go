package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Plugin 是 Kernel 编排的最小插件契约。
//
// Start 收到的是本插件的子 Scope：插件可向其登记 goroutine（Scope.Go）与
// 逆序收尾（Scope.Defer）。Kernel.Stop 会先调用 Plugin.Stop，再停止该子 Scope
// （幂等，重复 Stop 无副作用）。
type Plugin interface {
	ID() string
	Depends() []string
	Start(ctx context.Context, scope *Scope) error
	Stop(ctx context.Context) error
}

// Kernel 是插件启停编排器：拓扑排序启动（依赖先于被依赖者），逆序停止，
// 启动失败时回滚已启动插件。进程内模块（agent/file/persist 等）可直接以
// Plugin 形式接入，无需进程外拆包。
type Kernel struct {
	name string
	root *Scope

	// opMu 串行化 Start / Stop（同一时刻只允许一个生命周期操作）。
	opMu sync.Mutex

	mu      sync.Mutex
	plugins map[string]Plugin
	order   []string
	scopes  map[string]*Scope
	// stoppedPlugins 记录本次生命周期内已执行过 Stop 的插件（回滚 / 重复 Stop 去重）。
	// 每次 Start 尝试开始时重置（失败后允许修复并重试）。
	stoppedPlugins map[string]bool
	started        bool
	starting       bool
}

// NewKernel 构造 Kernel（root Scope 名称 = name）。
func NewKernel(name string) *Kernel {
	return &Kernel{
		name:           name,
		root:           NewScope(name),
		plugins:        map[string]Plugin{},
		scopes:         map[string]*Scope{},
		stoppedPlugins: map[string]bool{},
	}
}

// Add 登记插件（必须在 Start 前；ID 非空且唯一）。
func (k *Kernel) Add(p Plugin) error {
	if p == nil {
		return errors.New("kernel: plugin 不能为 nil")
	}
	id := strings.TrimSpace(p.ID())
	if id == "" {
		return errors.New("kernel: plugin.ID 不能为空")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.started || k.starting {
		return fmt.Errorf("kernel: 不能在 %s 后 Add(%s)", "Start", id)
	}
	if k.root.Stopped() {
		return fmt.Errorf("kernel: 已停止，不能 Add(%s)", id)
	}
	if _, ok := k.plugins[id]; ok {
		return fmt.Errorf("kernel: 插件 %q 重复登记", id)
	}
	k.plugins[id] = p
	k.order = append(k.order, id)
	return nil
}

// Scope 返回 Kernel 根 Scope（可用于登记进程级 goroutine / disposer）。
func (k *Kernel) Scope() *Scope { return k.root }

// Started 报告 Kernel 是否已完成 Start。
func (k *Kernel) Started() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.started
}

// Start 按拓扑序启动全部插件。
//
// 未知依赖 / 依赖循环 → 返回错误且不启动任何插件。
// 某个插件 Start 失败 → 逆序 Stop 已启动插件（先 Plugin.Stop 再停其子 Scope），
// 并返回聚合错误；Kernel 保持未启动，可修复后重试。
func (k *Kernel) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	k.opMu.Lock()
	defer k.opMu.Unlock()

	if k.root.Stopped() {
		return fmt.Errorf("kernel %q: 已停止，不能重新 Start", k.name)
	}

	k.mu.Lock()
	if k.started {
		k.mu.Unlock()
		return nil
	}
	if k.starting {
		k.mu.Unlock()
		return fmt.Errorf("kernel %q: Start 已在进行中", k.name)
	}
	k.starting = true
	// 每次 Start 尝试重置去重标记：失败回滚后允许修复并重试。
	k.stoppedPlugins = map[string]bool{}
	order := append([]string(nil), k.order...)
	plugins := make(map[string]Plugin, len(k.plugins))
	for id, p := range k.plugins {
		plugins[id] = p
	}
	k.mu.Unlock()

	defer func() {
		k.mu.Lock()
		k.starting = false
		k.mu.Unlock()
	}()

	sorted, err := topoSort(order, plugins)
	if err != nil {
		return err
	}

	started := make([]string, 0, len(sorted))
	var errs []error
	for _, id := range sorted {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("kernel %q: start cancelled: %w", k.name, err))
			break
		}
		p := plugins[id]
		sc := k.root.Child(id)
		if err := p.Start(ctx, sc); err != nil {
			errs = append(errs, fmt.Errorf("kernel %q: start %s: %w", k.name, id, err))
			if serr := sc.Stop(ctx); serr != nil {
				errs = append(errs, fmt.Errorf("kernel %q: stop scope %s after start failure: %w", k.name, id, serr))
			}
			// Start 失败的插件不再参与后续 Stop（其子 Scope 已停）。
			k.markStopped(id)
			// 回滚：逆序停止已启动插件（先 Plugin.Stop，再停对应子 Scope）。
			for i := len(started) - 1; i >= 0; i-- {
				sid := started[i]
				if serr := plugins[sid].Stop(ctx); serr != nil {
					errs = append(errs, fmt.Errorf("kernel %q: rollback stop %s: %w", k.name, sid, serr))
				}
				if sc := k.takeScope(sid); sc != nil {
					if serr := sc.Stop(ctx); serr != nil {
						errs = append(errs, fmt.Errorf("kernel %q: rollback stop scope %s: %w", k.name, sid, serr))
					}
				}
				k.markStopped(sid)
			}
			return errors.Join(errs...)
		}
		k.mu.Lock()
		k.scopes[id] = sc
		k.mu.Unlock()
		started = append(started, id)
	}

	if len(errs) > 0 {
		// ctx 在启动途中取消：同样回滚。
		for i := len(started) - 1; i >= 0; i-- {
			sid := started[i]
			if serr := plugins[sid].Stop(ctx); serr != nil {
				errs = append(errs, fmt.Errorf("kernel %q: rollback stop %s: %w", k.name, sid, serr))
			}
			if sc := k.takeScope(sid); sc != nil {
				if serr := sc.Stop(ctx); serr != nil {
					errs = append(errs, fmt.Errorf("kernel %q: rollback stop scope %s: %w", k.name, sid, serr))
				}
			}
			k.markStopped(sid)
		}
		return errors.Join(errs...)
	}

	k.mu.Lock()
	k.started = true
	k.mu.Unlock()
	return nil
}

// Stop 逆序停止全部插件（尚未 Start 的也调用一次 Plugin.Stop，由插件自行守卫），
// 每个插件 Stop 后停对应子 Scope，最后停止根 Scope。
//
// 关键：**未 Start / Start 失败时也必须停止根 Scope**（root.Defer 注册的资源，如
// bus.Close，必须被执行）；已回滚 / 已 Stop 的插件经 stoppedPlugins 去重，不会重复
// 调用。幂等；Kernel 停止后不可重新 Start。
func (k *Kernel) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	k.opMu.Lock()
	defer k.opMu.Unlock()

	k.mu.Lock()
	k.started = false
	order := append([]string(nil), k.order...)
	plugins := make(map[string]Plugin, len(k.plugins))
	for id, p := range k.plugins {
		plugins[id] = p
	}
	k.mu.Unlock()

	var errs []error
	for i := len(order) - 1; i >= 0; i-- {
		id := order[i]
		if k.pluginStopped(id) {
			continue
		}
		if p := plugins[id]; p != nil {
			if err := p.Stop(ctx); err != nil {
				errs = append(errs, fmt.Errorf("kernel %q: stop %s: %w", k.name, id, err))
			}
		}
		if sc := k.takeScope(id); sc != nil {
			if err := sc.Stop(ctx); err != nil {
				errs = append(errs, fmt.Errorf("kernel %q: stop scope %s: %w", k.name, id, err))
			}
		}
		k.markStopped(id)
	}
	if err := k.root.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("kernel %q: stop root: %w", k.name, err))
	}
	return errors.Join(errs...)
}

// pluginStopped 报告插件在本轮生命周期内是否已执行过 Stop。
func (k *Kernel) pluginStopped(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.stoppedPlugins[id]
}

// markStopped 标记插件已停止（回滚 / Stop 去重）。
func (k *Kernel) markStopped(id string) {
	k.mu.Lock()
	if k.stoppedPlugins == nil {
		k.stoppedPlugins = map[string]bool{}
	}
	k.stoppedPlugins[id] = true
	k.mu.Unlock()
}

func (k *Kernel) takeScope(id string) *Scope {
	k.mu.Lock()
	defer k.mu.Unlock()
	sc := k.scopes[id]
	delete(k.scopes, id)
	return sc
}

// topoSort 按依赖做稳定拓扑排序（依赖先于依赖者；输入顺序作为同层顺序）。
// 未知依赖 / 循环依赖 → 错误。
func topoSort(order []string, plugins map[string]Plugin) ([]string, error) {
	const (
		white = iota
		gray
		black
	)
	state := make(map[string]int, len(plugins))
	out := make([]string, 0, len(plugins))

	var visit func(id string) error
	visit = func(id string) error {
		switch state[id] {
		case black:
			return nil
		case gray:
			return fmt.Errorf("kernel: dependency cycle at plugin %q", id)
		}
		p, ok := plugins[id]
		if !ok {
			return fmt.Errorf("kernel: unknown plugin %q", id)
		}
		state[id] = gray
		for _, dep := range p.Depends() {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			if _, ok := plugins[dep]; !ok {
				return fmt.Errorf("kernel: plugin %q depends on unknown plugin %q", id, dep)
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[id] = black
		out = append(out, id)
		return nil
	}

	for _, id := range order {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return out, nil
}
