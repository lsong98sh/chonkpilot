package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lsong98sh/chonkpilot-util/pathx"
)

func handlePing(_ context.Context, _ *Session, _ json.RawMessage) (any, error) {
	return map[string]any{"pong": true, "ts": time.Now().UnixMilli()}, nil
}

func handleHello(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	var in struct {
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Version  string          `json:"version"`
		WorkDir  string          `json:"work_dir"`
		Features map[string]any  `json:"features"`
		// Manifest = 插件自读的完整 manifest（PLUGIN-LOAD-1 D12；桥方法字段，非 MQ 主题）。
		Manifest json.RawMessage `json:"manifest"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if sanitizePluginID(in.ID) == "" {
		return nil, errf(CodeArgsInvalid, "plugin.hello 需要非空 id")
	}
	s.mu.Lock()
	if s.pluginID != "" && s.pluginID != in.ID {
		s.mu.Unlock()
		return nil, errf(CodePluginUnauthorized, "plugin id 不可变更（已注册 %s）", s.pluginID)
	}
	s.pluginID = in.ID
	if s.instanceID == "" {
		s.instanceID = newPluginInstanceID(in.ID)
	}
	// `work_dir`（可选，49 §2.22.7 S3）：本连接声明服务的项目目录。非空 → 该连接的分发器 sink
	// 带 workdir，workdir 级事件由宿主强制隔离（只收同 workdir）；空 → 未声明（放行，跨项目）。
	if wd := strings.TrimSpace(in.WorkDir); wd != "" {
		s.workDir = wd
	}
	if in.Features != nil {
		s.features = in.Features
	}
	instanceID := s.instanceID
	s.mu.Unlock()

	// 身份就绪即注册 sink（不依赖插件先订阅；见 registerSink）。未 hello 不注册。
	s.srv.registerSink(s)

	// 插件自读的完整 manifest（D12）：先合并再补发 server-ready，保证 UI 首次广播即带 views/statusbar。
	if len(in.Manifest) > 0 && string(in.Manifest) != "null" {
		if h := s.srv.pluginHooks(); h.RegisterManifest != nil {
			if err := h.RegisterManifest(in.ID, in.Manifest); err != nil {
				return nil, errf(CodeArgsInvalid, "manifest 无效: %v", err)
			}
		}
	}

	// 晚连接插件：宿主已就绪 → 立即补发 server-ready，保证索引可启动。
	if ready, payload := s.srv.Ready(); ready {
		s.Emit("server-ready", payload)
	}

	return map[string]any{
		"plugin_id":   in.ID,
		"instance_id": instanceID,
		"version":     s.srv.opts.Version,
		"methods":     s.srv.methods(),
	}, nil
}

func (s *Server) methods() []string {
	out := make([]string, 0, len(controlNames)+8)
	out = append(out, controlNames...)
	out = append(out, s.reg.Methods()...)
	sort.Strings(out)
	return out
}

func handleInfo(_ context.Context, s *Session, _ json.RawMessage) (any, error) {
	return map[string]any{
		"version": s.srv.opts.Version,
		"form":    s.srv.opts.Form,
		"methods": s.srv.methods(),
	}, nil
}

func handleRegister(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		Features      map[string]any `json:"features"`
		Subscriptions []Subscription `json:"subscriptions"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	subs, err := normalizeSubscriptions(in.Subscriptions, s.WorkDir())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if in.Features != nil {
		s.features = in.Features
	}
	s.subs = subs
	s.mu.Unlock()
	// 晚连接插件：补发活动实例登记（插件 spawn 晚于窗口登记 → 否则拿不到 work_dir，
	// 自管索引插件不会启动；与 handleHello 的 server-ready 补发同法）。
	s.srv.replayInstances(s)
	return map[string]any{"ok": true, "plugin_id": s.PluginID(), "instance_id": s.InstanceID(), "subscriptions": len(subs)}, nil
}

func handleReady(_ context.Context, s *Session, _ json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	return map[string]any{"ok": true}, nil
}

func handleExit(_ context.Context, s *Session, _ json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	return map[string]any{"ok": true}, nil
}

func handleSubscribe(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		Subscriptions []Subscription `json:"subscriptions"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	subs, err := normalizeSubscriptions(in.Subscriptions, s.WorkDir())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.subs = append(s.subs, subs...)
	n := len(s.subs)
	s.mu.Unlock()
	// 晚连接插件：补发活动实例登记（同 plugin.register 口径）。
	s.srv.replayInstances(s)
	return map[string]any{"ok": true, "count": n}, nil
}

func handleUnsubscribe(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		IDs []string `json:"ids"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	drop := make(map[string]struct{}, len(in.IDs))
	for _, id := range in.IDs {
		drop[id] = struct{}{}
	}
	s.mu.Lock()
	kept := s.subs[:0]
	for _, sub := range s.subs {
		if _, ok := drop[sub.ID]; ok {
			continue
		}
		kept = append(kept, sub)
	}
	s.subs = kept
	n := len(s.subs)
	s.mu.Unlock()
	return map[string]any{"ok": true, "count": n}, nil
}

func handleFilterRegister(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in FilterRegistration
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.Stage == "" {
		return nil, errf(CodeArgsInvalid, "filter.register 需要 stage")
	}
	s.mu.Lock()
	if in.ID == "" {
		in.ID = fmt.Sprintf("filter-%d", len(s.filters)+1)
	}
	s.filters = append(s.filters, in)
	n := len(s.filters)
	s.mu.Unlock()
	return map[string]any{"ok": true, "stage": in.Stage, "count": n}, nil
}

func handleInstanceClaim(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		InstanceID string `json:"instance_id"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	own := s.InstanceID()
	if in.InstanceID != "" && in.InstanceID != own {
		return nil, errf(CodeInstanceForbidden, "插件只能使用服务端分配的 instance_id")
	}
	return map[string]any{"instance_id": own, "client_type": "plugin"}, nil
}

func handleInstanceList(_ context.Context, s *Session, _ json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	ids := make([]string, 0, 8)
	seen := make(map[string]struct{})
	s.srv.existingMu.RLock()
	existing := s.srv.existing
	s.srv.existingMu.RUnlock()
	if existing != nil {
		for _, id := range existing() {
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	if own := s.InstanceID(); own != "" {
		if _, ok := seen[own]; !ok {
			ids = append(ids, own)
		}
	}
	sort.Strings(ids)
	return map[string]any{"instances": ids}, nil
}

// normalizeSubscriptions 校验并补全订阅 id。
//
// `Filter.work_dir`（49 §2.22.7 S3）在此做**注册期**校验（不参与 matches）：
//   - 空 / `"*"` → 不限；
//   - `"self"` → 只收本插件自身 workdir 的事件（该保证由分发器的 sink 侧判定承担，此处显式
//     接受该取值，避免插件按文档写 `"self"` 反被拒）；
//   - 显式路径 → 必须等于本连接声明的 workdir（`pathx.Same`，大小写 / 分隔符 / `..` 归一），
//     否则拒绝（`subscription_denied`）——不允许多余的「按别的工作目录收事件」声明。
func normalizeSubscriptions(in []Subscription, selfWorkDir string) ([]Subscription, error) {
	out := make([]Subscription, 0, len(in))
	for i, sub := range in {
		if sub.Pattern == "" {
			return nil, errf(CodeArgsInvalid, "subscription.pattern 不能为空")
		}
		if sub.Mode != "" && sub.Mode != "async" {
			return nil, errf(CodeSubscriptionDenied, "v1 订阅只有 async（收到 %s）", sub.Mode)
		}
		if err := checkSubscriptionWorkDir(sub.Filter.WorkDir, selfWorkDir); err != nil {
			return nil, err
		}
		if sub.ID == "" {
			sub.ID = fmt.Sprintf("sub-%d", i+1)
		}
		out = append(out, sub)
	}
	return out, nil
}

// checkSubscriptionWorkDir 校验订阅的 workdir 声明（语义见 normalizeSubscriptions）。
func checkSubscriptionWorkDir(want, self string) error {
	switch want {
	case "", "*", "self":
		return nil
	}
	if self == "" {
		return errf(CodeSubscriptionDenied,
			"filter.work_dir=%q 需要 plugin.hello 先声明 work_dir（本连接未声明，不能按指定目录订阅）", want)
	}
	if !pathx.Same(want, self) {
		return errf(CodeSubscriptionDenied,
			"filter.work_dir=%q 与本插件 work_dir=%q 不一致（只能订阅自身工作目录）", want, self)
	}
	return nil
}
