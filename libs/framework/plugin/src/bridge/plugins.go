package bridge

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/buscall"
	msgkeys "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// PluginMCPRegister 是 plugin.mcp.register 的载荷。
type PluginMCPRegister struct {
	URL       string            `json:"url"`
	Token     string            `json:"token"`
	HotTools  []string          `json:"hot_tools"`
	Mode      string            `json:"mode"` // http（默认）| tools
	Namespace string            `json:"namespace"`
	Category  string            `json:"category"`
	Timeout   int               `json:"timeout_sec"`
	Tools     []json.RawMessage `json:"tools"`
	// PreHookSubject 是该 MCP server 级前置钩子主题（可选）：gateway 在执行工具前向该主题
	// 发一次请求，失败即拒绝该次调用（history 的打点钩子，S5/2026-11-27）。
	PreHookSubject string `json:"pre_hook_subject"`
	// PreHookScope 是钩子作用域（可选）：缺省/self = 仅该 server 名下工具；global = 全工具面
	// （history 需要覆盖其它 server 的文件写工具，2026-11-29）。
	PreHookScope string `json:"pre_hook_scope"`
}

// MCPRegistration 是归一后的 MCP 登记参数（manager → 宿主）：由 plugin.mcp.register 载荷
// 与 manifest 合并而来，宿主据此生成 gateway `servers/register`。用结构体而非长参数列表，
// 避免多个同型字符串（token/namespace/category/origin/pre_hook_subject）位置错配。
type MCPRegistration struct {
	Name           string   `json:"name"`
	URL            string   `json:"url"`
	Token          string   `json:"token"`
	Namespace      string   `json:"namespace"`
	Category       string   `json:"category"`
	Origin         string   `json:"origin"`
	HotTools       []string `json:"hot_tools,omitempty"`
	TimeoutSec     int      `json:"timeout_sec"`
	PreHookSubject string   `json:"pre_hook_subject,omitempty"`
	PreHookScope   string   `json:"pre_hook_scope,omitempty"`
}

// PluginHooks 是宿主（PluginManager）注入的插件平台回调；nil 字段 = 对应能力不可用。
type PluginHooks struct {
	// RegisterMCP 把插件上报的 MCP 端点登记到 gateway（name 由宿主决定）。
	RegisterMCP func(ctx context.Context, pluginID string, req PluginMCPRegister) error
	// UnregisterMCP 注销插件的 MCP 端点（幂等）。
	UnregisterMCP func(ctx context.Context, pluginID string) error
	// RegisterUI 登记/覆盖插件 UI（视图/菜单/状态栏）。
	RegisterUI func(pluginID string, payload json.RawMessage)
	// RegisterManifest 接收插件内嵌并在 `plugin.hello` 上报的完整 manifest；
	// 宿主只校验 id，返回错误 = hello 失败（插件进程退出）。
	RegisterManifest func(pluginID string, payload json.RawMessage) error
	// Status 接收插件自报状态（running / degraded / error）。
	Status func(pluginID, state, detail string)
	// Publish 接收插件推送给自己 UI 的事件（topic 固定 plugin-event）。
	// instanceID 为空 = 广播给所有窗口；非空 = 只投给该窗口实例（PLUGIN-INSTANCE-1）。
	Publish func(pluginID, instanceID, topic string, payload json.RawMessage)
	// DataGuard 校验插件是否有权执行某个业务数据操作（manifest permissions）。
	DataGuard func(pluginID, resource, op string) error
	// Storage 是 storage.self 的宿主实现（插件私有 KV）。
	Storage func(pluginID, op string, params map[string]any) (any, error)
	// SandboxResolve 是 `plugin/v1/sandbox.resolve{work_dir}` 的宿主实现（SANDBOX-WRITE-1 P2）：
	// 返回该 work_dir 的**可写白名单**（prj `security-*` 快照 + 内置默认项，去重）。
	// nil = 未启用该能力（插件按 fail-open 处理：不隔离执行并留痕）。
	SandboxResolve func(workDir string) ([]string, error)
	// WorkdirEnsure 是 `plugin/v1/workdir.ensure{work_dir, hidden?}` 的宿主实现（SANDBOX-WRITE-1 P3）：
	// 确保该 work_dir 的项目已打开（未打开 → **隐藏打开**，C13/C17），返回主实例 id。
	// nil = 未启用该能力（插件按「本轮跳过 + 记错」处理，不 disable 任务）。
	WorkdirEnsure func(workDir string, hidden bool) (WorkdirEnsureResult, error)
	// Data 是**数据能力端点**的宿主实现（SANDBOX-WRITE-1 P6 / 方案 §9.1）：
	// `data.kv.*` / `data.bucket.*` / `prj.users.list` / `session.export`。
	// 零值 = 全部不可用（桥回 method_not_found）；实现方负责键空间隔离 / 跨用户默认拒绝 / 审计。
	Data PluginDataHooks
}

// SetPluginHooks 注入插件平台回调（可重复调用，后者覆盖）。
func (s *Server) SetPluginHooks(h PluginHooks) {
	s.pluginsMu.Lock()
	s.plugins = h
	s.pluginsMu.Unlock()
}

func (s *Server) pluginHooks() PluginHooks {
	s.pluginsMu.Lock()
	defer s.pluginsMu.Unlock()
	return s.plugins
}

// SessionByPluginID 返回指定插件的当前会话（同 id 多连接取第一个）。
func (s *Server) SessionByPluginID(pluginID string) *Session {
	if pluginID == "" {
		return nil
	}
	s.mu.Lock()
	list := s.sessionListLocked()
	s.mu.Unlock()
	for _, sess := range list {
		if sess.PluginID() == pluginID {
			return sess
		}
	}
	return nil
}

// RequestPlugin 向插件发一条反向请求（plugin.ui.rpc / plugin.command），并等待应答。
func (s *Server) RequestPlugin(ctx context.Context, pluginID, method string, payload any) (any, error) {
	sess := s.SessionByPluginID(pluginID)
	if sess == nil {
		return nil, errf(CodePluginUnregistered, "插件 %s 未连接", pluginID)
	}
	res, err := sess.conn.Call(ctx, method, payload)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, &Error{Code: CodeInternal, Msg: strings.Join(res.Errors, "; ")}
	}
	return res.Value, nil
}

func handleMCPRegister(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in PluginMCPRegister
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.Mode == "" {
		in.Mode = "http"
	}
	if in.Mode == "stdio" {
		return nil, errf(CodeArgsInvalid, "插件捆绑 MCP 不支持 stdio（会与插件进程产生双所有者）")
	}
	if in.Mode == "http" {
		u, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" {
			return nil, errf(CodeArgsInvalid, "mcp.register: url 必须是 http://127.0.0.1:<port>")
		}
		if strings.TrimSpace(in.Token) == "" {
			return nil, errf(CodeArgsInvalid, "mcp.register: token 不能为空")
		}
	}
	h := sess.srv.pluginHooks()
	if h.RegisterMCP == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件 MCP 登记")
	}
	if err := h.RegisterMCP(ctx, sess.PluginID(), in); err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	return map[string]any{"ok": true, "mode": in.Mode}, nil
}

func handleMCPUnegister(ctx context.Context, sess *Session, _ json.RawMessage) (any, error) {
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	h := sess.srv.pluginHooks()
	if h.UnregisterMCP != nil {
		if err := h.UnregisterMCP(ctx, sess.PluginID()); err != nil {
			return nil, &Error{Code: CodeInternal, Msg: err.Error()}
		}
	}
	return map[string]any{"ok": true}, nil
}

func handleUIRegister(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	h := sess.srv.pluginHooks()
	if h.RegisterUI != nil {
		h.RegisterUI(sess.PluginID(), args)
	}
	return map[string]any{"ok": true}, nil
}

func handleStatusReport(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		State  string `json:"state"`
		Detail string `json:"detail"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.State == "" {
		in.State = "running"
	}
	if h := sess.srv.pluginHooks(); h.Status != nil {
		h.Status(sess.PluginID(), in.State, in.Detail)
	}
	return map[string]any{"ok": true}, nil
}

func handlePublish(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		Topic string `json:"topic"`
		// InstanceID 为**可选**定向目标（PLUGIN-INSTANCE-1，61 §7.2 只增）：
		// 空 = 广播给所有窗口（旧口径）；非空 = 宿主提升到广播载荷顶层，GUI 桥按精确相等过滤。
		InstanceID string          `json:"instance_id"`
		Payload    json.RawMessage `json:"payload"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Topic) != "plugin-event" {
		return nil, errf(CodePermissionDenied, "plugin.publish 只允许 plugin-event")
	}
	if h := sess.srv.pluginHooks(); h.Publish != nil {
		h.Publish(sess.PluginID(), strings.TrimSpace(in.InstanceID), in.Topic, in.Payload)
	}
	return map[string]any{"ok": true}, nil
}

// ── 业务数据面 ─────────────────────────

type dataRequest struct {
	Resource   string         `json:"resource"`
	Op         string         `json:"op"`
	InstanceID string         `json:"instance_id"`
	Params     map[string]any `json:"params"`
}

func handleDataRead(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
	return handleData(ctx, sess, args, false)
}

func handleDataWrite(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
	return handleData(ctx, sess, args, true)
}

func handleData(ctx context.Context, sess *Session, args json.RawMessage, write bool) (any, error) {
	if sess.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in dataRequest
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.Resource == "" || in.Op == "" {
		return nil, errf(CodeArgsInvalid, "data: resource/op 必填")
	}
	if in.InstanceID == "" {
		return nil, errf(CodeArgsInvalid, "data: instance_id 必填")
	}
	h := sess.srv.pluginHooks()
	if h.DataGuard != nil {
		if err := h.DataGuard(sess.PluginID(), in.Resource, in.Op); err != nil {
			return nil, &Error{Code: CodePermissionDenied, Msg: err.Error()}
		}
	}
	if in.Resource == "storage.self" {
		if h.Storage == nil {
			return nil, errf(CodeMethodNotFound, "宿主未启用插件私有存储")
		}
		v, err := h.Storage(sess.PluginID(), in.Op, in.Params)
		if err != nil {
			return nil, &Error{Code: CodeInternal, Msg: err.Error()}
		}
		return map[string]any{"ok": true, "result": v}, nil
	}
	topic, err := DataTopic(in.Resource, in.Op, write)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"instance_id": in.InstanceID}
	for k, v := range in.Params {
		payload[k] = v
	}
	res, err := EmitData(ctx, sess.srv.opts.Bus, topic, payload)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	return map[string]any{"ok": true, "result": res}, nil
}

// EmitData 调一次数据面主题并等待其应答。
//
// 数据面（persist）采用「同主题应答」：请求带 `req_id`，应答 = {req_id, ok, result|error}
// 再次发布到同一主题（见 data/persist envelope）。
// 2026-11-19（总线 promise 退场）：改走共享 buscall（长驻订阅按 req_id 路由；
// 30s 超时口径保留——桥调用面向插件，插件侧调用可能较慢）。
func EmitData(ctx context.Context, bus mq.Bus, topic string, payload map[string]any) (any, error) {
	c := buscall.New(bus)
	defer c.Close()
	return c.CallWithTimeout(ctx, 30*time.Second, topic, payload)
}

// DataTopic 把「资源.操作」映射到既有数据面主题（闭集；未列出 = 不支持）。
func DataTopic(resource, op string, write bool) (string, error) {
	key := resource + "." + op
	table := map[string]string{
		"session.list":          msgkeys.TopicDataSessionList,
		"session.get":           msgkeys.TopicDataSessionGet,
		"session.history":       msgkeys.TopicDataSessionHistory,
		"session.content":       msgkeys.TopicDataSessionContent,
		"session.context":       msgkeys.TopicDataSessionContext,
		"session.messages":      msgkeys.TopicDataSessionLoadMessages,
		"session.snapshot.get":  msgkeys.TopicDataSnapshotGet,
		"session.snapshot.set":  msgkeys.TopicDataSnapshotSet,
		"session.summary.set":   msgkeys.TopicDataSessionSetSummary,
		"session.inbox.list":    msgkeys.TopicLlmInboxList,
		"session.inbox.add":     msgkeys.TopicLlmInboxAdd,
		"session.inbox.discard": msgkeys.TopicLlmInboxDiscard,
		"session.inbox.promote": msgkeys.TopicLlmInboxPromote,
		"session.inbox.revert":  msgkeys.TopicLlmInboxRevert,
		"config.prj.get":        msgkeys.TopicDataPrjConfigLoad,
		"config.prj.list":       msgkeys.TopicDataPrjConfigList,
		"config.prj.set":        msgkeys.TopicDataPrjConfigSave,
		"config.prj.delete":     msgkeys.TopicDataPrjConfigDelete,
		"config.usr.get":        msgkeys.TopicDataUserConfigLoad,
		"prompt.get":            msgkeys.TopicDataPromptLoad,
		"prompt.set":            msgkeys.TopicDataPromptSave,
		"memory.list":           msgkeys.TopicDataMemoryList,
		"memory.read":           msgkeys.TopicDataMemoryRead,
		"memory.write":          msgkeys.TopicDataMemorySave,
		// 提取进度专用表（memory 沉淀的锚点推进；2026-10-24 外挂为独立插件 exe 后开放，
		// 主题与载荷不变，见 61-消息一览）。
		"memory.extract.load": msgkeys.TopicDataMemoryExtractLoad,
		"memory.extract.save": msgkeys.TopicDataMemoryExtractSave,
		"knowledge.list":      msgkeys.TopicDataKnowledgeList,
		"knowledge.read":      msgkeys.TopicDataKnowledgeRead,
		"filesys.list":        "filesys.list",
		"filesys.read":        "filesys.content",
		"filesys.write":       "filesys.create",
		"filesys.mkdir":       "filesys.mkdir",
		"filesys.remove":      "filesys.remove",
		"filesys.rename":      "filesys.rename",
		"filesys.copy":        "filesys.copy",
		"task.tree":           msgkeys.TopicDataTasktreeList,
		"task.tasks":          msgkeys.TopicDataTasktreeTasks,
		"task.stop":           msgkeys.TopicTaskStop,
		"task.background":     msgkeys.TopicTaskBackground,
		"task.verify":         msgkeys.TopicTaskVerify,
	}
	if topic, ok := table[key]; ok {
		return topic, nil
	}
	if write {
		return "", errf(CodeArgsInvalid, "未知数据写操作 %s", key)
	}
	return "", errf(CodeArgsInvalid, "未知数据读操作 %s", key)
}
