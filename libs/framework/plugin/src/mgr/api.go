package mgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginbridge "github.com/lsong98sh/chonkpilot-plugin-framework/bridge"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// ── 管理消息 ─────────────────────────

func (m *Manager) installMessages() {
	on := func(topic string, fn func(ctx context.Context, v *mq.Value) error) {
		sub, err := m.opts.Bus.On(topic, 0, func(ctx context.Context, _ string, v *mq.Value) error {
			return fn(ctx, v)
		})
		if err != nil {
			m.logf("pluginmgr: 订阅 %s 失败: %v", topic, err)
			return
		}
		m.mu.Lock()
		m.subs = append(m.subs, sub)
		m.mu.Unlock()
	}
	on(TopicList, func(_ context.Context, v *mq.Value) error {
		v.Result = map[string]any{"plugins": m.snapshot()}
		return nil
	})
	// D2：重扫插件根 + 差量收敛 + 拉起新插件，返回与 plugin-list 同结构的全量快照。
	on(TopicRefresh, func(ctx context.Context, v *mq.Value) error {
		v.Result = map[string]any{"plugins": m.refresh(ctx)}
		return nil
	})
	on(TopicSetEnabled, func(_ context.Context, v *mq.Value) error {
		var in struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := v.JSON(&in); err != nil {
			return err
		}
		if err := m.setEnabled(in.ID, in.Enabled); err != nil {
			return err
		}
		v.Result = map[string]any{"ok": true, "id": in.ID, "enabled": in.Enabled}
		return nil
	})
	on(TopicConfigGet, func(_ context.Context, v *mq.Value) error {
		var in struct {
			ID string `json:"id"`
		}
		if err := v.JSON(&in); err != nil {
			return err
		}
		fields, values, err := m.configGet(in.ID)
		if err != nil {
			return err
		}
		v.Result = map[string]any{"fields": fields, "values": values}
		return nil
	})
	on(TopicConfigSet, func(_ context.Context, v *mq.Value) error {
		var in struct {
			ID     string         `json:"id"`
			Values map[string]any `json:"values"`
		}
		if err := v.JSON(&in); err != nil {
			return err
		}
		if err := m.configSet(in.ID, in.Values); err != nil {
			return err
		}
		v.Result = map[string]any{"ok": true, "id": in.ID}
		return nil
	})
	on(TopicCommand, func(ctx context.Context, v *mq.Value) error {
		var in struct {
			ID     string         `json:"id"`
			Name   string         `json:"name"`
			Params map[string]any `json:"params"`
		}
		if err := v.JSON(&in); err != nil {
			return err
		}
		res, err := m.command(ctx, in.ID, in.Name, in.Params)
		if err != nil {
			return err
		}
		v.Result = map[string]any{"ok": true, "result": res}
		return nil
	})
	on(TopicCall, func(ctx context.Context, v *mq.Value) error {
		var in struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := v.JSON(&in); err != nil {
			return err
		}
		res, err := m.call(ctx, in.ID, in.Method, in.Params)
		if err != nil {
			return err
		}
		v.Result = res
		return nil
	})
}

func (m *Manager) setEnabled(id string, enabled bool) error {
	p := m.plugin(id)
	if p == nil {
		return fmt.Errorf("插件不存在: %s", id)
	}
	// 权威 = plugin_state（宿主 DB）；不再写 DataDir/plugins/enabled.json。
	if err := m.patchPluginState(id, map[string]any{"enabled": enabled}); err != nil {
		return fmt.Errorf("plugin_state 写入失败: %w", err)
	}
	p.mu.Lock()
	already := p.enabled
	p.enabled = enabled
	p.lifeSeq++
	p.mu.Unlock()
	// 让 UI 立即刷新 enabled 标记（状态另有 plugin-status 事件）。
	m.publishRegistered(p)
	if enabled {
		if already && m.running(p) {
			return nil
		}
		p.mu.Lock()
		p.stopReq = false
		p.mu.Unlock()
		// D14：插件一律由宿主 spawn。
		m.startSupervise(p)
		return nil
	}
	go m.stopPlugin(p, true)
	return nil
}

func (m *Manager) running(p *Plugin) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status == StatusRunning || p.status == StatusStarting || p.status == StatusRegistering
}

func (m *Manager) command(ctx context.Context, id, name string, params map[string]any) (any, error) {
	if m.opts.RequestPlugin == nil {
		return nil, errors.New("宿主未启用插件命令通道")
	}
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("command.name 不能为空")
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return m.opts.RequestPlugin(cctx, id, "plugin.command", map[string]any{"name": name, "params": params})
}

// 前端 iframe 桥：config.* / data.* / rpc / log。
func (m *Manager) call(ctx context.Context, id, method string, params map[string]any) (any, error) {
	switch method {
	case "config.get":
		fields, values, err := m.configGet(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "fields": fields, "values": values}, nil
	case "config.set":
		values := params
		if v, ok := params["values"].(map[string]any); ok {
			values = v
		}
		if err := m.configSet(id, values); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "config.reset":
		if err := m.configReset(id); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "data.read", "data.write":
		resource, _ := params["resource"].(string)
		op, _ := params["op"].(string)
		instanceID, _ := params["instance_id"].(string)
		inner, _ := params["params"].(map[string]any)
		res, err := m.dataCall(ctx, id, resource, op, instanceID, inner, method == "data.write")
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "result": res}, nil
	case "rpc":
		if m.opts.RequestPlugin == nil {
			return nil, errors.New("宿主未启用插件 RPC")
		}
		methodName, _ := params["method"].(string)
		// 白名单 = manifest `ui.rpc` 声明（2C §4 / D13 收紧，2026-11-05）：未声明的方法一律拒绝，
		// 避免 iframe 借通用 RPC 面调用插件任意 OnRequest 方法。
		if !m.rpcDeclared(id, methodName) {
			return nil, fmt.Errorf("rpc 方法未在 ui.rpc 声明: %s", methodName)
		}
		rpcParams, _ := params["params"].(map[string]any)
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		res, err := m.opts.RequestPlugin(cctx, id, "plugin.ui.rpc", map[string]any{"method": methodName, "params": rpcParams})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "result": res}, nil
	case "log":
		msg, _ := params["message"].(string)
		if len(msg) > 4096 {
			msg = msg[:4096]
		}
		m.appendLog(id, msg)
		return map[string]any{"ok": true}, nil
	default:
		return nil, fmt.Errorf("未知 iframe 方法: %s", method)
	}
}

// rpcDeclared 判定插件是否在 manifest `ui.rpc` 中声明了该 RPC 方法（空 = 未声明 → 拒绝）。
func (m *Manager) rpcDeclared(id, method string) bool {
	if method == "" {
		return false
	}
	p := m.plugin(id)
	if p == nil {
		return false
	}
	mf := p.manifest()
	if mf == nil {
		return false
	}
	for _, name := range mf.UI.RPC {
		if name == method {
			return true
		}
	}
	return false
}

func (m *Manager) dataCall(ctx context.Context, pluginID, resource, op, instanceID string, params map[string]any, write bool) (any, error) {
	if resource == "" || op == "" {
		return nil, errors.New("data: resource/op 必填")
	}
	if instanceID == "" && resource != "storage.self" {
		return nil, errors.New("data: instance_id 必填")
	}
	if resource == "storage.self" {
		return m.storage(pluginID, op, params)
	}
	if err := m.dataGuard(pluginID, resource, op); err != nil {
		return nil, err
	}
	topic, err := pluginbridge.DataTopic(resource, op, write)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"instance_id": instanceID}
	for k, v := range params {
		payload[k] = v
	}
	return pluginbridge.EmitData(ctx, m.opts.Bus, topic, payload)
}

// ── 插件桥回调 ─────────────────────────

func (m *Manager) registerMCP(ctx context.Context, pluginID string, req pluginbridge.PluginMCPRegister) error {
	p := m.plugin(pluginID)
	if p == nil {
		return fmt.Errorf("插件未登记: %s", pluginID)
	}
	mf := p.manifest()
	if mf.MCP.Mode == "tools" || req.Mode == "tools" {
		return errors.New("tools 模式暂未实现（请使用 mcp.mode=http）")
	}
	name := "plugin-" + pluginID
	ns := strings.TrimSpace(req.Namespace)
	if ns == "" {
		ns = mf.MCP.Namespace
	}
	if ns == "" {
		ns = "-"
	}
	hot := hotToolsFor(req.HotTools, mf.MCP.HotTools)
	category := req.Category
	if category == "" {
		category = mf.MCP.Category
	}
	if category == "" {
		category = "plugin"
	}
	// D15：MCP 调用超时 = 宿主默认 60s + 上报可选覆盖。
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = mf.MCP.Timeout
	}
	if timeout <= 0 {
		timeout = 60
	}
	// 前置钩子作用域：上报值优先，其次 manifest（缺省 = self：仅本 server 名下工具）。
	hookScope := strings.TrimSpace(req.PreHookScope)
	if hookScope == "" {
		hookScope = strings.TrimSpace(mf.MCP.PreHookScope)
	}
	if m.opts.RegisterMCP != nil {
		if err := m.opts.RegisterMCP(ctx, pluginbridge.MCPRegistration{
			Name:           name,
			URL:            req.URL,
			Token:          req.Token,
			Namespace:      ns,
			Category:       category,
			Origin:         mf.MCP.Origin,
			HotTools:       hot,
			TimeoutSec:     timeout,
			PreHookSubject: req.PreHookSubject,
			PreHookScope:   hookScope,
		}); err != nil {
			m.setStatus(p, StatusError, "MCP 注册失败: "+err.Error())
			return err
		}
	}
	p.mu.Lock()
	p.tools = hot
	p.status = StatusRunning
	p.detail = ""
	p.mu.Unlock()
	m.signalHello(p)
	m.publishRegistered(p)
	m.broadcast(TopicStatus, map[string]any{"id": p.ID, "status": StatusRunning})
	return nil
}

func (m *Manager) unregisterMCP(_ context.Context, pluginID string) error {
	if m.opts.UnregisterMCP != nil {
		m.opts.UnregisterMCP("plugin-" + pluginID)
	}
	return nil
}

// hotToolsFor 决定下游注册时上报的 hot 列表：插件自报优先，其次 manifest，都空 = **无 hot**。
//
// 语义（2026-11-27，S0）：注册 ≠ hot。hot 只是 LLM 下发面的过滤条件（`_meta.hot` →
// `toolsForLLM`），渐进式发现（mcp_find / mcp_match / mcp_load）覆盖全部已注册工具；
// hot 由 UI 定制（usr `tool_hot`）。原「空 → ["*"]」回落会让插件一注册就整面下发给 LLM，
// 已删除（内置插件均在 manifest 显式声明，不受影响）。
func hotToolsFor(reported, manifest []string) []string {
	if len(reported) > 0 {
		return reported
	}
	if len(manifest) > 0 {
		return manifest
	}
	return nil
}

func (m *Manager) registerUI(pluginID string, payload json.RawMessage) {
	p := m.plugin(pluginID)
	if p == nil {
		return
	}
	p.mu.Lock()
	p.ui = payload
	p.mu.Unlock()
	m.signalHello(p)
	m.publishRegistered(p)
}

// registerManifest 接收插件在 `plugin.hello` 上报的完整 manifest（PLUGIN-LOAD-1 D12/D13）：
// 宿主**只校验 id**（必须等于插件 id），其余字段一律信任；合并后重发 `plugin-registered`
// （此时才带 views / statusbar / actions / version）。
func (m *Manager) registerManifest(pluginID string, raw json.RawMessage) error {
	p := m.plugin(pluginID)
	if p == nil {
		return fmt.Errorf("插件未登记: %s", pluginID)
	}
	var mf Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return fmt.Errorf("manifest 解析失败: %w", err)
	}
	if mf.ID != pluginID {
		m.setStatus(p, StatusError, fmt.Sprintf("manifest.id(%s) 与插件 id(%s) 不一致", mf.ID, pluginID))
		return fmt.Errorf("manifest.id(%s) 必须等于插件 id(%s)", mf.ID, pluginID)
	}
	// name/icon 缺失时用 plugin_state 的上次缓存兜底（不再读 plugin.json）。
	if mf.Name == "" || mf.Icon == "" {
		if row, ok, err := m.stateStore().Get(pluginID); err == nil && ok {
			if mf.Name == "" {
				mf.Name = stateString(row["name"])
			}
			if mf.Icon == "" {
				mf.Icon = stateString(row["icon"])
			}
		}
	}
	normalizeManifest(&mf)
	// 插件声明的 topics 登记（纯元数据；失败只 log，不阻塞 hello）。
	m.registerPluginTopics(pluginID, mf.Topics)
	p.mu.Lock()
	p.Manifest = &mf
	p.ui = mf.uiPayload()
	p.mu.Unlock()
	m.recordHelloState(pluginID, &mf)
	m.signalHello(p)
	m.publishRegistered(p)
	return nil
}

func (m *Manager) pluginStatus(pluginID, state, detail string) {
	p := m.plugin(pluginID)
	if p == nil {
		return
	}
	switch state {
	case StatusRunning:
		p.mu.Lock()
		p.status = StatusRunning
		p.detail = detail
		p.mu.Unlock()
		m.signalHello(p)
		m.publishRegistered(p)
	case StatusDegraded, StatusError:
		m.setStatus(p, state, detail)
	default:
		m.setStatus(p, state, detail)
		return
	}
	m.broadcast(TopicStatus, map[string]any{"id": pluginID, "status": state, "detail": detail})
}

func (m *Manager) dataGuard(pluginID, resource, op string) error {
	p := m.plugin(pluginID)
	if p == nil {
		return nil
	}
	perms := p.manifest().Permissions.Data
	if len(perms) == 0 {
		return nil // 未声明 → 兼容放行（第三方 legacy）
	}
	want := resource + "." + op
	for _, perm := range perms {
		base := perm
		if i := strings.Index(base, ":"); i >= 0 {
			base = base[:i]
		}
		if base == want || base == resource+".*" || base == "*" {
			return nil
		}
	}
	return fmt.Errorf("permission_denied: %s 未声明 %s", pluginID, want)
}

// ── 配置 ─────────────────────────

func (m *Manager) pluginDataDir(id string) string {
	return filepath.Join(m.opts.DataDir, "plugins", id)
}

func (m *Manager) configGet(id string) ([]ConfigField, map[string]any, error) {
	p := m.plugin(id)
	if p == nil {
		return nil, nil, fmt.Errorf("插件不存在: %s", id)
	}
	config, secrets, err := m.readConfig(id)
	if err != nil {
		return nil, nil, err
	}
	values := map[string]any{}
	fields := p.manifest().Config.Fields
	for _, f := range fields {
		if f.Default != nil {
			values[f.Key] = f.Default
		}
	}
	for k, v := range config {
		values[k] = v
	}
	for _, f := range fields {
		if !f.Secret {
			continue
		}
		if v, ok := secrets[f.Key]; ok {
			values[f.Key] = maskSecret(fmt.Sprint(v))
		}
	}
	return fields, values, nil
}

func (m *Manager) configSet(id string, values map[string]any) error {
	p := m.plugin(id)
	if p == nil {
		return fmt.Errorf("插件不存在: %s", id)
	}
	allowed := map[string]ConfigField{}
	fields := p.manifest().Config.Fields
	for _, f := range fields {
		allowed[f.Key] = f
	}
	config, secrets, err := m.readConfig(id)
	if err != nil {
		return err
	}
	for k, v := range values {
		f, ok := allowed[k]
		if !ok {
			return fmt.Errorf("config_invalid: 未声明的配置键 %s", k)
		}
		if f.Secret {
			if s, _ := v.(string); strings.HasPrefix(s, "****") || s == "" {
				continue // 空/掩码 = 不修改
			}
			secrets[k] = v
			continue
		}
		config[k] = v
	}
	for _, f := range fields {
		if !f.Required || f.Secret {
			continue
		}
		if v, ok := config[f.Key]; !ok || strings.TrimSpace(fmt.Sprint(v)) == "" {
			return fmt.Errorf("config_invalid: %s 必填", f.Key)
		}
	}
	for _, f := range fields {
		if !f.Required || !f.Secret {
			continue
		}
		if _, ok := secrets[f.Key]; !ok {
			return fmt.Errorf("config_invalid: %s 必填", f.Key)
		}
	}
	if m.cfgStore == nil {
		// 降级：库不可用时仍以文件为准（首次直跑/测试环境）。
		dir := m.pluginDataDir(id)
		if err := writeJSONAtomic(filepath.Join(dir, "config.json"), config, 0o644); err != nil {
			return err
		}
		if err := writeJSONAtomic(filepath.Join(dir, "secrets.json"), secrets, 0o600); err != nil {
			return err
		}
	} else {
		// 权威落库（宿主 ConfigStore 端口）→ 物化运行时快照供插件读取。
		if err := writeConfigRow(m.cfgStore, pluginConfigTable, id, config); err != nil {
			return err
		}
		if err := writeConfigRow(m.cfgStore, pluginSecretTable, id, secrets); err != nil {
			return err
		}
		if err := m.materializeConfig(id); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	m.broadcast(TopicConfigChanged, map[string]any{"id": id, "keys": keys})
	if m.opts.RequestPlugin != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = m.opts.RequestPlugin(ctx, id, "plugin.config.changed", map[string]any{"keys": keys})
		}()
	}
	return nil
}

func (m *Manager) configReset(id string) error {
	// 恢复默认 = 删除权威行 + 清掉运行时快照（下次读取回落到 manifest 默认值）。
	if err := deleteConfigRow(m.cfgStore, pluginConfigTable, id); err != nil {
		return err
	}
	if err := deleteConfigRow(m.cfgStore, pluginSecretTable, id); err != nil {
		return err
	}
	dir := m.pluginDataDir(id)
	_ = os.Remove(filepath.Join(dir, "config.json"))
	_ = os.Remove(filepath.Join(dir, "secrets.json"))
	return nil
}

// ── 插件自持 webui 资源（PLUGIN-UI-1，28-plugins §3A.2）─────────────────

// MethodUIAssetGet 是「宿主 → 插件」资源请求的方法名（插件侧 `OnRequest` 同名注册）。
//
// 复用既有下行请求/应答通道（transport req/res + `RequestPlugin`），**不新增 MQ 主题**。
const MethodUIAssetGet = "plugin/v1/ui.asset.get"

// uiAssetTimeout 是单次资源请求超时；超时 / 未就绪 / 未命中由宿主一律按 404 处理。
const uiAssetTimeout = 5 * time.Second

// UIAssetsSpec 是生效中的 webui 资源来源（PLUGIN-ASSET-1，28-plugins §3A.3）。
type UIAssetsSpec struct {
	Mode    string // bytes（默认）| dir | resource
	Root    string // dir：已约束在插件目录内的绝对路径
	Version string
	SHA256  string
}

// Assets 返回插件声明的资源来源；未声明 → bytes（旧插件零改动）。
func (m *Manager) Assets(id string) (UIAssetsSpec, bool) {
	p := m.plugin(id)
	if p == nil {
		return UIAssetsSpec{}, false
	}
	spec := UIAssetsSpec{Mode: "bytes"}
	if a := p.manifest().UI.Assets; a != nil {
		spec.Mode = a.Mode
		if spec.Mode == "" {
			spec.Mode = "bytes"
		}
		spec.Version = a.Version
		spec.SHA256 = a.SHA256
		if spec.Mode == "dir" {
			spec.Root = filepath.Join(p.Root, filepath.FromSlash(a.Root))
		}
	}
	return spec, true
}

// UIAsset 按声明来源取一条插件 webui 资源：
//   - dir：宿主直读 `<root>/<path>`（不经桥，插件无需就绪）；
//   - resource：读插件 exe 的 PE `RT_RCDATA`（manifest 或单次响应声明）；
//   - bytes（默认 / 兼容）：经 `plugin/v1/ui.asset.get` 向插件请求。
//
// 返回 (data, found, err)：found=false → 未命中（宿主按 404 处理）；
// err 仅供宿主日志诊断，不向浏览器暴露细节。
func (m *Manager) UIAsset(ctx context.Context, id, path string) ([]byte, bool, error) {
	p := m.plugin(id)
	if p == nil {
		return nil, false, fmt.Errorf("插件未登记: %s", id)
	}
	if a := p.manifest().UI.Assets; a != nil {
		switch a.Mode {
		case "dir":
			return readDirAsset(filepath.Join(p.Root, filepath.FromSlash(a.Root)), path)
		case "resource":
			return loadExeResource(m.pluginExe(p), path)
		}
	}
	if m.opts.RequestPlugin == nil {
		return nil, false, errors.New("宿主未启用插件请求通道")
	}
	p.mu.Lock()
	status := p.status
	p.mu.Unlock()
	if status != StatusRunning {
		return nil, false, fmt.Errorf("插件未就绪: %s(%s)", id, status)
	}
	cctx, cancel := context.WithTimeout(ctx, uiAssetTimeout)
	defer cancel()
	res, err := m.opts.RequestPlugin(cctx, id, MethodUIAssetGet, map[string]any{"path": path})
	if err != nil {
		return nil, false, err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return nil, false, err
	}
	// data 用 *[]byte：`null` / 缺字段 = nil（未命中），空文件 = 非 nil 空切片（合法）。
	var out struct {
		Data       *[]byte `json:"data"`
		Size       int     `json:"size"`
		Mode       string  `json:"mode"`
		ResourceID string  `json:"resource_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false, fmt.Errorf("ui.asset.get 响应解析失败: %w", err)
	}
	// 可选：个别文件改走 exe 资源（PLUGIN-ASSET-1）；缺省 = bytes。
	if out.Mode == "resource" {
		rid := out.ResourceID
		if rid == "" {
			rid = path
		}
		return loadExeResource(m.pluginExe(p), rid)
	}
	if out.Data == nil {
		return nil, false, errors.New("ui.asset.get 响应缺少 data")
	}
	if out.Size != 0 && out.Size != len(*out.Data) {
		return nil, false, fmt.Errorf("ui.asset.get size 不符: size=%d got=%d", out.Size, len(*out.Data))
	}
	return *out.Data, true, nil
}

// UIAssetVersion 返回插件 webui 资源的缓存版本分量。
//
// 基础分量 = `manifest.version#运行代次`；再按来源追加：
//   - dir：root 的 mtime+size（开发期改文件即时生效）；
//   - resource：exe 的 mtime+size。
//
// 非 running 状态返回空串：宿主 `/plugins/<id>/…` 的短缓存（pluginAssetHandler）按
// 「版本相等」命中，空版本与任何已缓存条目都不相等 → 失效重取；而插件未就绪时
// `UIAsset` 只放行 running，故重取即 404（否则禁用/停止后仍会命中旧缓存返回 200，
// 与「未就绪一律 404」的契约相悖）。
func (m *Manager) UIAssetVersion(id string) string {
	p := m.plugin(id)
	if p == nil {
		return ""
	}
	p.mu.Lock()
	gen := p.gen
	status := p.status
	p.mu.Unlock()
	if status != StatusRunning {
		return ""
	}
	mf := p.manifest()
	ver := mf.Version + "#" + strconv.FormatUint(gen, 10)
	if a := mf.UI.Assets; a != nil {
		switch a.Mode {
		case "dir":
			if st, err := os.Stat(filepath.Join(p.Root, filepath.FromSlash(a.Root))); err == nil {
				ver += fmt.Sprintf("#%d-%d", st.ModTime().UnixNano(), st.Size())
			}
		case "resource":
			if st, err := os.Stat(m.pluginExe(p)); err == nil {
				ver += fmt.Sprintf("#%d-%d", st.ModTime().UnixNano(), st.Size())
			}
		}
	}
	return ver
}

// pluginExe 返回插件可执行文件路径（与 runOnce 同口径；PATH 上的解释器按原样返回）。
func (m *Manager) pluginExe(p *Plugin) string {
	p.mu.Lock()
	meta := p.Meta
	root := p.Root
	p.mu.Unlock()
	exe, _ := meta.command()
	if !filepath.IsAbs(exe) && (strings.ContainsAny(exe, `/\`) || strings.HasSuffix(strings.ToLower(exe), ".exe")) {
		exe = filepath.Join(root, exe)
	}
	return exe
}

// readDirAsset 直读 `<root>/<sub>`（PLUGIN-ASSET-1 dir 模式）。
//
// 只接受宿主拼出的相对子路径；Clean + EvalSymlinks 后必须仍在 root 内，否则按未命中处理
// （URL 层的 `..` / `%2e` 已由宿主 handler 以 403 拒绝）。
func readDirAsset(root, sub string) ([]byte, bool, error) {
	if root == "" {
		return nil, false, errors.New("ui.assets.root 为空")
	}
	clean := path.Clean("/" + sub)
	rel := strings.TrimPrefix(clean, "/")
	if rel == "" || rel == "." {
		return nil, false, errors.New("资源路径为空")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, false, err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, false, err
	}
	full := filepath.Join(rootReal, filepath.FromSlash(rel))
	fullReal, err := filepath.EvalSymlinks(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	relToRoot, err := filepath.Rel(rootReal, fullReal)
	if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
		return nil, false, errors.New("资源路径越权")
	}
	data, err := os.ReadFile(fullReal)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

// ── 插件 UI 动作面（PLUGIN-UI-1 第二段）────────────────────────────

// MethodUIRPC 是宿主 → 插件的通用 RPC 信封（插件侧按 `method` 分派到 `OnRequest` 同名处理器）。
//
// UI 动作面直接复用本通道（`POST /plugins/<id>/api/<action>` → `{method:action, params:payload}`），
// **不新增** MQ 主题 / 插件能力名。
const MethodUIRPC = "plugin.ui.rpc"

// uiActionTimeout 是单次 UI 动作请求超时；超时由宿主回 504（错误信封统一）。
const uiActionTimeout = 30 * time.Second

// UIAction 把一条 UI 动作透传给**已就绪插件**（`plugin.ui.rpc`），原样返回插件结果。
//
// 参数 `action` = 插件 `OnRequest` 注册的方法名；`params` = 该动作的业务参数（不解析）。
// 插件未登记 / 未就绪 / 通道未装配 / 插件返回错误 → err（宿主据此回 5xx 错误信封）。
func (m *Manager) UIAction(ctx context.Context, id, action string, params map[string]any) (any, error) {
	if strings.TrimSpace(action) == "" {
		return nil, errors.New("ui action 不能为空")
	}
	p := m.plugin(id)
	if p == nil {
		return nil, fmt.Errorf("插件未登记: %s", id)
	}
	if m.opts.RequestPlugin == nil {
		return nil, errors.New("宿主未启用插件请求通道")
	}
	p.mu.Lock()
	status := p.status
	p.mu.Unlock()
	if status != StatusRunning {
		return nil, fmt.Errorf("插件未就绪: %s(%s)", id, status)
	}
	cctx, cancel := context.WithTimeout(ctx, uiActionTimeout)
	defer cancel()
	return m.opts.RequestPlugin(cctx, id, MethodUIRPC, map[string]any{"method": action, "params": params})
}

// ── 插件私有存储（storage.self）─────────────────────────

var storageKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (m *Manager) storage(pluginID, op string, params map[string]any) (any, error) {
	key, _ := params["key"].(string)
	if key != "" && !storageKeyPattern.MatchString(key) {
		return nil, errors.New("storage: key 非法")
	}
	dir := filepath.Join(m.pluginDataDir(pluginID), "storage")
	switch op {
	case "list":
		entries, err := os.ReadDir(dir)
		if err != nil {
			return map[string]any{"keys": []string{}}, nil
		}
		keys := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				keys = append(keys, strings.TrimSuffix(e.Name(), ".json"))
			}
		}
		sort.Strings(keys)
		return map[string]any{"keys": keys}, nil
	case "get":
		raw, err := os.ReadFile(filepath.Join(dir, key+".json"))
		if err != nil {
			return map[string]any{"found": false}, nil
		}
		var v any
		_ = json.Unmarshal(raw, &v)
		return map[string]any{"found": true, "value": v}, nil
	case "set":
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, writeJSONAtomic(filepath.Join(dir, key+".json"), params["value"], 0o644)
	case "del":
		_ = os.Remove(filepath.Join(dir, key+".json"))
		return map[string]any{"ok": true}, nil
	default:
		return nil, fmt.Errorf("storage: 未知操作 %s", op)
	}
}

func (m *Manager) appendLog(id, msg string) {
	path := filepath.Join(m.pluginDataDir(id), "logs", "plugin.log")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(time.Now().Format(time.RFC3339) + " [ui] " + msg + "\n")
}

// ── 工具函数 ─────────────────────────

func mergeFile(dst map[string]any, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		for k, v := range m {
			dst[k] = v
		}
	}
}

func writeJSONAtomic(path string, v any, perm os.FileMode) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, raw, perm)
}

func writeFileAtomic(path string, raw []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, perm); err != nil {
		return err
	}
	_ = os.Remove(path)
	return os.Rename(tmp, path)
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "****" + s[len(s)-4:]
}
