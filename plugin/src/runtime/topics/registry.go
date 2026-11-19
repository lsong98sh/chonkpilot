// 主题注册表（阶段 3a）：统一登记 MQ 主题的 scope（与可选 schema），并提供
// 「订阅校验 / 发布校验」两道统一入口。
//
// 设计口径（用户已确认）：
//   - MQ 全部 fire-and-forget；主题注册**不含** Kind / Direction / Owner 语义字段
//     （owner 仅作为注册来源的内部元数据，用于插件销毁清理，不进入注册载荷）。
//   - `scope` 必填：global / workdir / instance / session / local（见 Scope 常量）。
//   - 订阅时**不校验**主题是否存在（插件可能在 topic 注册前订阅）；等所有插件加载后
//     由宿主调用 Seal 统一校验（一次性 strict，不设 warn 期）。
//   - 插件销毁时其 topic 消失（UnregisterOwner），但既有订阅保留；重新注册后投递恢复。
//   - 预置控制主题（topic-*）由注册表内置（owner=system，scope=global），不可被普通 owner
//     反注册 / 覆盖。
//
// 本包**不依赖** runtime/bus（避免环）；通配匹配复用 chonkpilot-util/mqmatch。
package topics

import (
	"fmt"
	"reflect"
	"sort"
	"sync"

	"github.com/lsong98sh/chonkpilot-util/mqmatch"
)

// Scope 是主题的作用域（必须声明）。
type Scope string

const (
	ScopeGlobal   Scope = "global"
	ScopeWorkdir  Scope = "workdir"
	ScopeInstance Scope = "instance"
	ScopeSession  Scope = "session"
	ScopeLocal    Scope = "local"
)

// 内部 owner 标识：预置内置主题 / 控制主题。
const (
	OwnerBuiltin = "builtin"
	OwnerSystem  = "system"
)

// 预置控制主题（registry 内置，不属于 61 契约消息面）。
const (
	// TopicRegister 前端 / 插件注册一个主题。
	TopicRegister = "topic-register"
	// TopicUnregister 反注册一个主题（仅限注册来源自己）。
	TopicUnregister = "topic-unregister"
	// TopicSeal 封存注册表并统一校验既有订阅。
	TopicSeal = "topic-seal"
	// TopicRegistered 注册成功事件（下发给前端）。
	TopicRegistered = "topic-registered"
	// TopicUnregistered 反注册成功事件（订阅者可自行决定是否退订）。
	TopicUnregistered = "topic-unregistered"
	// TopicRegisterError 注册失败事件（下发给前端）。
	TopicRegisterError = "topic-register-error"
	// TopicValidation Seal 的校验结果事件。
	TopicValidation = "topic-validation"
)

// Spec 是一个主题的注册载荷（对外契约）。
type Spec struct {
	Topic  string         `json:"topic"`
	Scope  Scope          `json:"scope"`
	Schema map[string]any `json:"schema,omitempty"`
}

// Entry 是注册表条目 = Spec + 注册来源（owner 不进入注册载荷，仅内部清理用）。
type Entry struct {
	Spec
	Owner string `json:"owner"`
}

// Registry 是主题注册表（并发安全）。
type Registry struct {
	mu      sync.Mutex
	entries map[string]Entry
	builtin map[string]bool
	subs    map[uint64]string // 仅存订阅 pattern；不校验存在性
	nextSub uint64
	sealed  bool
}

// NewRegistry 构造注册表：先预注册传入的 specs（owner=builtin），再预注册控制主题
// （scope=global，owner=system）。所有预注册项均不可被普通 owner 覆盖 / 反注册。
func NewRegistry(specs ...Spec) *Registry {
	r := &Registry{
		entries: make(map[string]Entry, len(specs)+8),
		builtin: make(map[string]bool, len(specs)+8),
		subs:    make(map[uint64]string),
	}
	for _, s := range specs {
		if err := validateSpec(s); err != nil {
			// 生成的内置全集应恒合法；开发期显式 panic，避免带着坏契约启动。
			panic("topics: invalid builtin spec: " + err.Error())
		}
		r.entries[s.Topic] = Entry{Spec: s, Owner: OwnerBuiltin}
		r.builtin[s.Topic] = true
	}
	for _, t := range []string{
		TopicRegister, TopicUnregister, TopicSeal,
		TopicRegistered, TopicUnregistered, TopicRegisterError, TopicValidation,
	} {
		s := Spec{Topic: t, Scope: ScopeGlobal}
		r.entries[t] = Entry{Spec: s, Owner: OwnerSystem}
		r.builtin[t] = true
	}
	return r
}

// Register 注册一个主题。
//
//   - topic 非空、不得含 `*` / `>`；scope 必须是合法 Scope。
//   - 同 owner + 同 spec = 幂等成功；不同 owner = 冲突；builtin 主题不可覆盖。
func (r *Registry) Register(spec Spec, owner string) error {
	if err := validateSpec(spec); err != nil {
		return err
	}
	owner = normalizeOwner(owner)
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.entries[spec.Topic]; ok {
		if r.builtin[spec.Topic] || old.Owner != owner {
			if old.Owner == owner && specEqual(old.Spec, spec) {
				return nil
			}
			return fmt.Errorf("topics: 主题 %q 已被 %s 注册，不可被 %s 覆盖", spec.Topic, old.Owner, owner)
		}
		if specEqual(old.Spec, spec) {
			return nil // 重复同 owner + 同 spec：幂等
		}
		return fmt.Errorf("topics: 主题 %q 已由 %s 以不同 spec 注册", spec.Topic, owner)
	}
	r.entries[spec.Topic] = Entry{Spec: spec, Owner: owner}
	return nil
}

// Unregister 反注册一个主题：只能删自己注册的（owner 必须匹配）；builtin 拒绝。
// 订阅表不受影响（既有订阅保留）。
func (r *Registry) Unregister(topic, owner string) error {
	owner = normalizeOwner(owner)
	r.mu.Lock()
	defer r.mu.Unlock()
	old, ok := r.entries[topic]
	if !ok {
		return fmt.Errorf("topics: 主题 %q 未注册", topic)
	}
	if r.builtin[topic] {
		return fmt.Errorf("topics: 主题 %q 是内置主题，不可反注册", topic)
	}
	if old.Owner != owner {
		return fmt.Errorf("topics: 主题 %q 属于 %s，不能由 %s 反注册", topic, old.Owner, owner)
	}
	delete(r.entries, topic)
	return nil
}

// UnregisterOwner 删除某注册来源的全部主题（插件销毁清理用），返回删除数量。
func (r *Registry) UnregisterOwner(owner string) int {
	owner = normalizeOwner(owner)
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for topic, e := range r.entries {
		if r.builtin[topic] || e.Owner != owner {
			continue
		}
		delete(r.entries, topic)
		n++
	}
	return n
}

// Lookup 查询主题。
func (r *Registry) Lookup(topic string) (Entry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[topic]
	return e, ok
}

// List 返回全部条目（按 topic 排序，稳定输出）。
func (r *Registry) List() []Entry {
	r.mu.Lock()
	out := make([]Entry, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, e)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Topic < out[j].Topic })
	return out
}

// Sealed 报告注册表是否已封存。
func (r *Registry) Sealed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sealed
}

// AddSubscription 记录一个订阅 pattern，返回订阅 id。
// **不校验** pattern / topic 是否存在（订阅先于注册是允许的）。
func (r *Registry) AddSubscription(pattern string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSub++
	r.subs[r.nextSub] = pattern
	return r.nextSub
}

// RemoveSubscription 移除一个订阅记录（Unsubscribe 调用）。
func (r *Registry) RemoveSubscription(id uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.subs, id)
}

// Seal 封存注册表并统一校验既有订阅；返回错误列表（不 panic）。
func (r *Registry) Seal() []error {
	r.mu.Lock()
	r.sealed = true
	r.mu.Unlock()
	return r.ValidateSubscriptions()
}

// ValidateSubscriptions 校验订阅表：
//   - 精确 pattern 必须已注册；
//   - 含 `*` / `>` 的 pattern 必须至少匹配一个已注册 topic；
//   - 空 pattern / 非法 pattern 报错（错误信息含 pattern）。
func (r *Registry) ValidateSubscriptions() []error {
	r.mu.Lock()
	patterns := make([]string, 0, len(r.subs))
	for _, p := range r.subs {
		patterns = append(patterns, p)
	}
	registered := make([]string, 0, len(r.entries))
	for t := range r.entries {
		registered = append(registered, t)
	}
	r.mu.Unlock()

	sort.Strings(patterns)
	sort.Strings(registered)

	var errs []error
	seen := map[string]bool{}
	for _, p := range patterns {
		if seen[p] {
			continue
		}
		seen[p] = true
		if err := validatePattern(p); err != nil {
			errs = append(errs, fmt.Errorf("subscription %q: %v", p, err))
			continue
		}
		if !hasWildcard(p) {
			if _, ok := findEntry(registered, p); !ok {
				errs = append(errs, fmt.Errorf("subscription %q: 主题未注册", p))
			}
			continue
		}
		matched := false
		for _, t := range registered {
			if mqmatch.Match(p, t) {
				matched = true
				break
			}
		}
		if !matched {
			errs = append(errs, fmt.Errorf("subscription %q: 未匹配任何已注册主题", p))
		}
	}
	return errs
}

// AllowPublish 发布校验：未 sealed → 恒允许（启动期）；sealed 且未注册 → 报错。
func (r *Registry) AllowPublish(topic string) error {
	r.mu.Lock()
	sealed := r.sealed
	_, ok := r.entries[topic]
	r.mu.Unlock()
	if !sealed {
		return nil
	}
	if !ok {
		return fmt.Errorf("mq: 主题 %q 未注册（注册表已 sealed）", topic)
	}
	return nil
}

// OwnerTopics 返回某注册来源登记的全部主题（排序）。
func (r *Registry) OwnerTopics(owner string) []string {
	owner = normalizeOwner(owner)
	r.mu.Lock()
	out := make([]string, 0, 8)
	for topic, e := range r.entries {
		if e.Owner == owner {
			out = append(out, topic)
		}
	}
	r.mu.Unlock()
	sort.Strings(out)
	return out
}

// ── 内部工具 ──────────────────────────────────────────────────────────

func normalizeOwner(owner string) string {
	if owner == "" {
		return OwnerSystem
	}
	return owner
}

func validateSpec(s Spec) error {
	if s.Topic == "" {
		return fmt.Errorf("topics: topic 不能为空")
	}
	if hasWildcard(s.Topic) {
		return fmt.Errorf("topics: topic %q 不能包含通配符（* / >）", s.Topic)
	}
	if !s.Scope.valid() {
		return fmt.Errorf("topics: topic %q 的 scope 非法: %q", s.Topic, string(s.Scope))
	}
	return nil
}

func (s Scope) valid() bool {
	switch s {
	case ScopeGlobal, ScopeWorkdir, ScopeInstance, ScopeSession, ScopeLocal:
		return true
	default:
		return false
	}
}

func hasWildcard(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '*' || s[i] == '>' {
			return true
		}
	}
	return false
}

// validatePattern 校验订阅 pattern 的语法：
// 段间以 `.` 分隔；`*` / `>` 必须是独立段；`>` 只允许出现在最后一段；不允许空段。
func validatePattern(p string) error {
	if p == "" {
		return fmt.Errorf("pattern 不能为空")
	}
	segs := mqmatch.Split(p)
	for i, seg := range segs {
		if seg == "" {
			return fmt.Errorf("pattern 含空段")
		}
		if seg == "*" {
			continue
		}
		if seg == ">" {
			if i != len(segs)-1 {
				return fmt.Errorf("`>` 只允许作为最后一段")
			}
			continue
		}
		if hasWildcard(seg) {
			return fmt.Errorf("通配符必须是独立段")
		}
	}
	return nil
}

func findEntry(sortedTopics []string, topic string) (string, bool) {
	i := sort.SearchStrings(sortedTopics, topic)
	if i < len(sortedTopics) && sortedTopics[i] == topic {
		return sortedTopics[i], true
	}
	return "", false
}

func specEqual(a, b Spec) bool {
	if a.Topic != b.Topic || a.Scope != b.Scope {
		return false
	}
	return schemaEqual(a.Schema, b.Schema)
}

func schemaEqual(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true // nil 与空 map 视为等价
	}
	return reflect.DeepEqual(a, b)
}
