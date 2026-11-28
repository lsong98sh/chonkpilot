package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/buscall"
	msgkeys "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// mqMethod 是「对外方法 → 对内既有 MQ 主题」的映射。
type mqMethod struct {
	Method string
	Topic  string
}

// defaultMQMethods 是 v1 开放清单（对齐 61 主题；命名见设计方案 §4.3 / §11.7）。
// 只做白名单映射：未列出的方法不可达，不暴露任意主题。
var defaultMQMethods = []mqMethod{
	// LLM / 会话
	{"plugin/v1/llm.step", "llm-simple"},
	{"plugin/v1/session.start", "session-start"},
	{"plugin/v1/session.send", "session-send"},
	{"plugin/v1/session.cancel", "session-cancel"},
	{"plugin/v1/session.list", "data-session-list"},
	{"plugin/v1/session.get", "data-session-get"},
	{"plugin/v1/session.history", "data-session-history"},
	{"plugin/v1/session.content", "data-session-content"},
	{"plugin/v1/session.snapshot", "data-snapshot-get"},
	{"plugin/v1/session.rename", "data-session-title"},
	{"plugin/v1/session.delete", "data-session-delete"},
	{"plugin/v1/session.active", "data-session-active-set"},
	{"plugin/v1/session.active.get", "data-session-active-get"},
	// 中途插话 inbox
	{"plugin/v1/session.inbox.add", "llm-inbox-add"},
	{"plugin/v1/session.inbox.list", "llm-inbox-list"},
	{"plugin/v1/session.inbox.discard", "llm-inbox-discard"},
	{"plugin/v1/session.inbox.promote", "llm-inbox-promote"},
	{"plugin/v1/session.inbox.revert", "llm-inbox-revert"},
	// 任务
	{"plugin/v1/task.tree", "data-tasktree-list"},
	{"plugin/v1/task.tasks", "data-tasktree-tasks"},
	{"plugin/v1/task.stop", "task-stop"},
	{"plugin/v1/task.background", "task-background"},
	{"plugin/v1/task.verify", "task-verify"},
	{"plugin/v1/tool.retry", "tool-retry"},
	{"plugin/v1/ask.reply", "ask-user-reply"},
	// 配置 / 只读（2026-10-22 订正：原映射的 data-user-config / data-prj-config /
	// data-memory / data-prompt 均非真实主题，改为 *-load / *-list）
	//
	// 注：`plugin/v1/config.user.get|load` **不在此表** —— usr 配置读同样必须走「请求 + 同主题
	// 应答」（raw Emit 的 v.Result 恒空 → 读不到结果），且读侧要按调用方身份收窄到自身键空间，
	// 见 configuser.go 的 configUserMethods。
	{"plugin/v1/config.project.get", "data-prj-config-load"},
	{"plugin/v1/config.project.load", "data-prj-config-load"},
	{"plugin/v1/config.project.set", "data-prj-config-save"},
	{"plugin/v1/config.project.delete", "data-prj-config-delete"},
	{"plugin/v1/config.memory.list", "data-memory-list"},
	{"plugin/v1/config.mcp.list", "data-mcp-list"},
	{"plugin/v1/config.scenario.list", "data-scenario-list"},
	{"plugin/v1/config.prompt.get", "data-prompt-load"},
	{"plugin/v1/config.prompt.load", "data-prompt-load"},
	{"plugin/v1/config.prompt.set", "data-prompt-save"},
	{"plugin/v1/config.prompt.delete", "data-prompt-delete"},
	// 记忆域写（memory 插件配置页：删除自定义类别）
	{"plugin/v1/memory.delete", "data-memory-delete"},
	{"plugin/v1/knowledge.list", "data-knowledge-list"},
	{"plugin/v1/knowledge.read", "data-knowledge-read"},
	// 会话写（压缩插件）
	{"plugin/v1/session.snapshot.set", "data-snapshot-set"},
	{"plugin/v1/session.summary.set", "data-session-set-summary"},
	{"plugin/v1/session.messages", "data-session-load-messages"},
	{"plugin/v1/session.context", "data-session-context"},
	// 通知
	{"plugin/v1/tool.notify", "tool-notify"},
	// 文件
	{"plugin/v1/file.list", "filesys.list"},
	{"plugin/v1/file.read", "filesys.content"},
	{"plugin/v1/file.write", "filesys.create"},
	{"plugin/v1/file.mkdir", "filesys.mkdir"},
	{"plugin/v1/file.remove", "filesys.remove"},
	{"plugin/v1/file.rename", "filesys.rename"},
	{"plugin/v1/file.copy", "filesys.copy"},
	// 工具 / server
	{"plugin/v1/tools.list", "mcp-tools-list"},
	// 注：`plugin/v1/tools.call` 的 handler 由 Server.New 覆盖为**准入校验版**
	// （toolgate.go，49 §2.19）；此处只保留主题映射，供无 Server 的纯映射场景使用。
	{"plugin/v1/tools.call", "mcp-tools-call"},
	{"plugin/v1/tools.wait", "mcp-tools-wait"},
	{"plugin/v1/tools.timeout", "mcp-tools-timeout"},
	{"plugin/v1/tools.register", "mcp-tools-register"},
	{"plugin/v1/tools.unregister", "mcp-tools-unregister"},
	// 资产（只读）：gateway 节点原语 / 注册资产（BRIDGE-2 T7：外部元工具 mcp_find/mcp_load 取数）。
	// prompts = prompt/skill 原语（skill 的 type 由条目 type 区分）；resources = 资源原语。
	{"plugin/v1/prompts.list", "mcp-prompts-list"},
	{"plugin/v1/prompts.get", "mcp-prompts-get"},
	{"plugin/v1/resources.list", "mcp-resources-list"},
	{"plugin/v1/resources.read", "mcp-resources-read"},
	{"plugin/v1/servers.list", "mcp-servers-list"},
	{"plugin/v1/servers.get", "mcp-servers-get"},
	{"plugin/v1/servers.register", "mcp-servers-register"},
	{"plugin/v1/servers.unregister", "mcp-servers-unregister"},
	{"plugin/v1/gateway.check", "mcp-gateway-check"},
	// 插件运维
	{"plugin/v1/memory.flush", "memory.flush"},
	{"plugin/v1/vfts.reindex", "vfts.reindex"},
	{"plugin/v1/vfts.dict.set", "vfts.dict.set"},
	{"plugin/v1/prompt.optimise", "prompt-optimise"},
}

// commandMethods 是「命令类」方法：默认不等待完成（ack 后由事件回传），
// 带 `request_id` 时仍等待结果（便于调用方拿校验错误）。
var commandMethods = map[string]bool{
	"plugin/v1/session.start":         true,
	"plugin/v1/session.send":          true,
	"plugin/v1/session.cancel":        true,
	"plugin/v1/session.rename":        true,
	"plugin/v1/session.delete":        true,
	"plugin/v1/session.active":        true,
	"plugin/v1/session.inbox.add":     true,
	"plugin/v1/session.inbox.discard": true,
	"plugin/v1/session.inbox.promote": true,
	"plugin/v1/session.inbox.revert":  true,
	"plugin/v1/task.stop":             true,
	"plugin/v1/task.background":       true,
	"plugin/v1/task.verify":           true,
	"plugin/v1/tool.retry":            true,
	"plugin/v1/ask.reply":             true,
	"plugin/v1/file.write":            true,
	"plugin/v1/file.mkdir":            true,
	"plugin/v1/file.remove":           true,
	"plugin/v1/file.rename":           true,
	"plugin/v1/file.copy":             true,
	"plugin/v1/tools.call":            true,
	// `plugin/v1/tools.register` / `tools.unregister` **不是**命令类（2026-10-31，G-83②）：
	// 注册必须拿到 gateway 的真实应答（{kind,name,registered} 或错误），否则插件会把
	// 「网关拒绝 / 未就绪」误判为注册成功，工具静默缺失。二者走 Emit+等待（5s 超时）。
	"plugin/v1/servers.register":      true,
	"plugin/v1/servers.unregister":    true,
	"plugin/v1/memory.flush":          true,
	"plugin/v1/vfts.reindex":          true,
	"plugin/v1/vfts.dict.set":         true,
	"plugin/v1/session.snapshot.set":  true,
	"plugin/v1/session.summary.set":   true,
	"plugin/v1/config.project.set":    true,
	"plugin/v1/config.project.delete": true,
	"plugin/v1/config.prompt.set":     true,
	"plugin/v1/tool.notify":           true,
}

// asyncEmitter 是 mq 内部总线的可选异步派发能力。
type asyncEmitter interface {
	EmitAsync(ctx context.Context, subject string, payload any)
}

// configProjectMethods 是 prj 配置读写能力（PLUGIN-UI-1 第三段：插件配置统一由 data 层管理）。
//
// 它们**必须**走「请求 + 同主题应答」面：persist 把应答重新发布到**请求同一主题**并按 req_id
// 关联（见 data/persist envelope），raw Emit 的 v.Result 恒为空、命令类还会被当成 fire-and-forget
// → 读写都拿不到结果。故单独注册为 EmitData 实现（与 plugin/v1/data.* 同一套收发）。
var configProjectMethods = []mqMethod{
	{"plugin/v1/config.project.get", msgkeys.TopicDataPrjConfigLoad},
	{"plugin/v1/config.project.load", msgkeys.TopicDataPrjConfigLoad},
	{"plugin/v1/config.project.set", msgkeys.TopicDataPrjConfigSave},
	{"plugin/v1/config.project.delete", msgkeys.TopicDataPrjConfigDelete},
}

// registerMQCapabilities 把默认映射注册进 Registry。
func registerMQCapabilities(reg *Registry, bus mq.Bus) {
	if bus == nil {
		return
	}
	for _, m := range defaultMQMethods {
		m := m
		command := commandMethods[m.Method]
		reg.Register(m.Method, func(ctx context.Context, _ *Session, args json.RawMessage) (any, error) {
			// data-* 是 persist 的「请求 + 同主题应答」异步面：Emit().Wait() 的 v.Result 恒空，
			// 必须走 EmitData（挂临时订阅收 req_id 应答），否则读类方法永远拿到空结果。
			if !command && strings.HasPrefix(m.Topic, "data-") {
				payload := map[string]any{}
				if len(args) > 0 {
					if err := json.Unmarshal(args, &payload); err != nil {
						return nil, &Error{Code: CodeArgsInvalid, Msg: "payload 解析失败: " + err.Error()}
					}
				}
				res, err := EmitData(ctx, bus, m.Topic, payload)
				if err != nil {
					return nil, &Error{Code: CodeInternal, Msg: err.Error()}
				}
				// EmitData 成功时返回的是 data 应答的 result（如 `{list:[...]}`），不是外层信封。
				return res, nil
			}
			return forwardMQ(ctx, bus, m.Topic, command, args)
		})
	}
	for _, m := range configProjectMethods {
		m := m
		reg.Register(m.Method, func(ctx context.Context, _ *Session, args json.RawMessage) (any, error) {
			payload := map[string]any{}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &payload); err != nil {
					return nil, &Error{Code: CodeArgsInvalid, Msg: "payload 解析失败: " + err.Error()}
				}
			}
			res, err := EmitData(ctx, bus, m.Topic, payload)
			if err != nil {
				return nil, &Error{Code: CodeInternal, Msg: err.Error()}
			}
			return res, nil
		})
	}
	registerUserConfigCapabilities(reg, bus)
	registerPrjUsrConfigCapabilities(reg, bus)
}

// forwardMQ 把一个桥方法调用原样转发到既有 MQ 主题：命令类且未带 `request_id` → 两次 publish
// （立即 ack，完成/错误走事件主题）；否则 buscall 按 req_id 回执等待（2026-11-19 总线
// promise 退场；服务端经总线 Emit 自动信封回执兼容层应答）。
//
// 抽成公共入口的原因：`plugin/v1/tools.call` 由桥入口单独接管做准入校验
// （toolgate.go，49 §2.19），放行后必须与其它映射**逐字同语义**转发。
func forwardMQ(ctx context.Context, bus mq.Bus, topic string, command bool, args json.RawMessage) (any, error) {
	if command && !hasRequestID(args) {
		if ae, ok := bus.(asyncEmitter); ok {
			ae.EmitAsync(ctx, topic, args)
		} else {
			go func() { _ = bus.Publish(topic, args) }()
		}
		return map[string]any{"accepted": true, "topic": topic}, nil
	}
	// 载荷注入 req_id（复用已有的 request_id 键，或生成新 req_id）→ buscall 回执。
	var payload map[string]any
	if len(args) > 0 {
		_ = json.Unmarshal(args, &payload)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if _, ok := payload["request_id"]; !ok {
		if _, ok2 := payload["req_id"]; !ok2 {
			payload["req_id"] = fmt.Sprintf("fwd-%d", time.Now().UnixNano())
		}
	}
	c := buscall.New(bus)
	defer c.Close()
	res, err := c.CallWithTimeout(ctx, forwardMQTimeout, topic, payload)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	return res, nil
}

// forwardMQTimeout 转发调用的回执等待上限（对齐桥调用 15s 缺省）。
const forwardMQTimeout = 15 * time.Second

func hasRequestID(args json.RawMessage) bool {
	if len(args) == 0 {
		return false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(args, &m) != nil {
		return false
	}
	raw, ok := m["request_id"]
	return ok && len(raw) > 0 && string(raw) != `""` && string(raw) != "null"
}
