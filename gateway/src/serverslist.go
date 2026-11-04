// servers.list 解析（分组式格式，对齐 26-mcp-gateway）：
//
//	# 注释
//	mcp.alias=core
//	core.url=http://127.0.0.1:5700/core/tools/mcp
//	core.category=core
//	core.description=内置 core 分类
package mcpgateway

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/lsong98sh/chonkpilot-util/strlist"
	"github.com/lsong98sh/chonkpilot-util/strx"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 池化档位与缺省值（L6 池化；JSON/键名与设计稿 §3.6 一致）。
const (
	// PoolKeyShared 按 (workdir, exe) 复用实例（缺省；2026-10-28 起 = 动态池，见 pool.go）。
	PoolKeyShared = "shared"
	// PoolKeyCall 每次调用独占一条连接槽（键含 call_id），调用结束即销毁。
	PoolKeyCall = "call"

	// KillPolicyCascadeReport 取消杀进程时**报告**同槽被连带打断的在飞调用（固定策略）。
	KillPolicyCascadeReport = "cascade-report"

	// defaultPoolSize 仅保留配置解析兼容：动态池已不消费 pool_size（见 26 §9 L6）。
	defaultPoolSize      = 1
	defaultMaxConcurrent = 5
	defaultGraceMs       = 2000
)

// Server 来源（Origin）：决定是否向该 server 注入内部调用上下文（`_meta["chonkpilot"]`）。
// 内部上下文只注入「本仓自有/内置」来源；第三方（用户定义）一律不注入、也不给 CHONKPILOT_*。
const (
	OriginBuiltin = "builtin" // 本仓自有/内置：内嵌 self/本仓 mcp-server、系统级 config.json mcpServers、三级 capability dir 节点
	OriginUser    = "user"    // 用户定义/第三方（usr mcps 等）
)

// normalizeOrigin 归一来源取值：`builtin`（大小写/空白容忍）→ builtin；其余/空 → user（安全默认）。
// 用于显式取值（servers.list 的 `origin=` 键 / register 载荷）与裸构造的兜底；静态条目缺省由
// parseServersList 显式填 builtin（部署方文件视为本仓自有），动态 register 缺省仍为 user。
func normalizeOrigin(s string) string {
	return strx.NormalizeEnum(s, []string{OriginBuiltin, OriginUser}, OriginUser)
}

// SandboxRule 是一条安全目录配置（prj `security-*` 的 value 形状：`{dir}`）。
//
// 2026-10-21：类型从 core/sandbox 收归 gateway —— 它是 gateway 公开契约（ServerEntry.SandboxDirs）
// 的一部分，而沙箱执行能力随 gateway 发布（见 sandbox 子包）。**配置的读取与持有仍在宿主**
// （llm/server 解析 security-* 后填入），gateway 只接收结果。
//
// 2026-11-03（C1）：安全配置收敛为**只写白名单**——`Writable` 仅为兼容旧值保留（读取时忽略），
// 列出的目录**一律视为可写**（递归）。写入侧只写 `{dir}`。
type SandboxRule struct {
	Dir      string `json:"dir"`
	Writable bool   `json:"writable,omitempty"`
}

// WritableRoots 从规则集提取可写目录（TrimSpace、跳过空 Dir、去重、保序）。
// Windows 下按大小写不敏感去重（盘符/路径名不区分大小写），其它平台原样比较。
//
// 2026-11-03（C1）：安全配置 = 只写白名单，**不再按 Writable 过滤**（旧值字段忽略）。
//
// 2026-10-21：从 core/sandbox 收归 gateway（与 SandboxRule 同处；spawn 时据此打 Low IL 标签）。
func WritableRoots(rules []SandboxRule) []string {
	var out []string
	seen := make(map[string]bool, len(rules))
	for _, r := range rules {
		d := strings.TrimSpace(r.Dir)
		if d == "" {
			continue
		}
		key := d
		if runtime.GOOS == "windows" {
			key = strings.ToLower(d)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, d)
	}
	return out
}

// ServerEntry 是 servers.list 中一个 server 组。
type ServerEntry struct {
	ID          string            // mcp.alias= 分组 id（唯一，别名）
	Name        string            // 显示名
	Description string            // 可选：server 描述（servers/list 视图/UI 用）
	Category    string            // 分类（供 tools/list 的 _meta.category；UI 分组浏览用）
	Runtime     string            // 可执行/解释器（spawned；单个 token，如 node.exe / C:\Program Files\X\y.exe）
	Args        []string          // 启动参数（spawned；逐个作为 exec 参数传递，不做 shell/引号解析）
	URL         string            // 连接端点（proxied；或 runtime 拉起的连接点）
	Transport   string            // stdio / http / sse（缺省：url 存在 → http[runtime+url=spawn 后连]；仅 runtime → stdio）
	Enabled     bool              // 默认 true
	TimeoutSec  int               // 调用超时（秒），缺省 0 = 取全局
	Namespace   string            // 工具前缀（默认 <id>_；"-" = 禁前缀）
	Aliases     map[string]string // 原名 → 别名
	Env         []string          // K=V
	Headers     map[string]string // K=V
	Cwd         string            // 子进程工作目录
	HotTools    []string          // 高频固定工具
	CBDisabled  bool              // 熔断豁免
	Isolate     *bool             // 按 workdir 隔离连接（nil = 按 transport 推断：stdio→true / http|sse→false）
	Scope       string            // 归属域："" = global（servers.list/静态缺省）；servers/register 载荷 scope（instance id uuid）
	Origin      string            // 来源：builtin（本仓自有/内置）/ user（用户定义/第三方）；空 = user（安全默认；`servers.list` 解析器显式填 builtin，见 parseServersList）
	// Sandbox 是 agentbox 沙箱开关的**旧载体**（usr `mcps` 条目的 `sandbox` 键；register 载荷
	// mcp_server.sandbox）：nil/未设置 = 不隔离（与引入前行为一致）；true = 对该上游 spawn 生效。
	//
	// **已废弃为开关来源（2026-10-12 重整）**：沙箱开关统一收敛到 usr `tool_sandbox.mcps`
	// （key = MCP 条目名），gateway 在 stdio spawn 时按 entry.Name 查该表决定是否注入
	// `CHONKPILOT_SANDBOX`。本字段仅作**读取时迁移**输入（gateway 把 true 并入 tool_sandbox.mcps，
	// 见 tooloverride.go mergeLegacySandboxMCP），**不再直接作为开关**。
	// **与 Isolate 语义不同、互不替代**：Isolate = 连接池按 (instance, workdir) 隔离；
	// Sandbox = 把「可读 / 可写目录（递归）」策略下发到 spawn 出的上游进程。
	// **仅 stdio 传输生效**（http/sse 不隔离，见 14-安全域-agentbox）。
	Sandbox *bool `json:"sandbox,omitempty"`
	// SandboxDirs 是该 server 的安全目录快照（prj `security-*` → {dir, writable}），
	// 由装配层注入；仅开关开启（tool_sandbox.mcps）+ 传输 stdio + 非空时随 spawn 环境变量下发。
	SandboxDirs []SandboxRule `json:"sandbox_dirs,omitempty"`

	// 池化配置（L6；键名与设计稿 §3.6 一致）。缺省值见 PoolKeyMode / PoolSizeOrDefault /
	// MaxConcurrentOrDefault / GraceOrDefault / KillPolicyName。
	PoolKey       string `json:"pool_key,omitempty"`       // shared（缺省）| call
	PoolSize      int    `json:"pool_size,omitempty"`      // **已不消费**（动态池不预建；仅保留解析兼容）
	MaxConcurrent int    `json:"max_concurrent,omitempty"` // 每键实例上限（缺省 5；且 ≤ Params.MaxTasks）
	GraceMs       int    `json:"grace_ms,omitempty"`       // 取消阶梯 L1 宽限期（毫秒，缺省 2000）
	KillPolicy    string `json:"kill_policy,omitempty"`    // 固定 cascade-report（连带影响显式上报）

	// Session 是**预连接的下游会话**（GATEWAY-2 L5 收口；非消息面字段，json:"-"）：
	// 装配方（assembly）把进程内能力源经内存传输对连成标准 ClientSession 后随 ServerEntry
	// 传入 → gateway 只把它当普通下游（ListTools/Call/prompts/resources 全走标准 client），
	// **不持有能力源、不感知其实现**。非 nil 时忽略 Runtime/URL/Transport（buildConn 直接复用它）。
	Session *mcp.ClientSession `json:"-"`
}

// PoolKeyMode 返回池键档位（`call` / `shared`；未知/空 → shared）。
func (e ServerEntry) PoolKeyMode() string {
	if strings.EqualFold(strings.TrimSpace(e.PoolKey), PoolKeyCall) {
		return PoolKeyCall
	}
	return PoolKeyShared
}

// PoolSizeOrDefault 返回每池键连接槽数（<=0 → 1）。
func (e ServerEntry) PoolSizeOrDefault() int {
	if e.PoolSize > 0 {
		return e.PoolSize
	}
	return defaultPoolSize
}

// MaxConcurrentOrDefault 返回每 server 在途调用上限（<=0 → 5）。
func (e ServerEntry) MaxConcurrentOrDefault() int {
	if e.MaxConcurrent > 0 {
		return e.MaxConcurrent
	}
	return defaultMaxConcurrent
}

// GraceOrDefault 返回取消阶梯 L1 宽限期（<=0 → 2000ms）。
func (e ServerEntry) GraceOrDefault() time.Duration {
	ms := e.GraceMs
	if ms <= 0 {
		ms = defaultGraceMs
	}
	return time.Duration(ms) * time.Millisecond
}

// KillPolicyName 返回杀进程连带策略（固定 cascade-report；其他取值归一为该策略）。
func (e ServerEntry) KillPolicyName() string { return KillPolicyCascadeReport }

// IsBuiltin 是否本仓自有/内置来源——**唯一**决定是否注入内部上下文 `_meta["chonkpilot"]` 的条件；
// 空/未知来源按 user 处理（安全默认：不注入）。
func (e ServerEntry) IsBuiltin() bool { return normalizeOrigin(e.Origin) == OriginBuiltin }

// SandboxName 返回该 server 在 usr `tool_sandbox.mcps` 中的键：显示名 Name 优先，缺省回落 ID。
func (e ServerEntry) SandboxName() string {
	if s := strings.TrimSpace(e.Name); s != "" {
		return s
	}
	return strings.TrimSpace(e.ID)
}

// TransportName 返回归一传输名：显式 transport 优先；缺省按连接点推断（url → http；仅 runtime → stdio）。
// buildConn 与隔离推断共用同一判据（单一来源）。
func (e ServerEntry) TransportName() string {
	if t := strings.TrimSpace(e.Transport); t != "" {
		return t
	}
	if strings.TrimSpace(e.URL) != "" {
		return "http" // 仅 url = proxied；runtime+url = spawn 后按 url 连
	}
	return "stdio" // 仅 runtime
}

// IsolateEnabled 判定该 server 是否**按 workdir 隔离**连接（同 server 不同项目各持独立管道/子进程）：
// 显式 Isolate 优先；缺省按 transport 推断——stdio 只有一条管道、无法并发处理（共享会互相阻塞），
// 故默认隔离 true；http/sse 可多连接并发，默认 false（共享单连接，与既有行为一致）。
func (e ServerEntry) IsolateEnabled() bool {
	if e.Isolate != nil {
		return *e.Isolate
	}
	return e.TransportName() == "stdio"
}

// SandboxPolicyJSON 返回 spawn 上游进程时注入的 agentbox 策略 JSON（`""` = **不注入**）。
// sandboxOn 由调用方按 **usr `tool_sandbox.mcps[entry.SandboxName()]`** 决定（不再来自
// entry.Sandbox——该字段已废弃为开关来源、仅作迁移输入）。生效条件（三者同时满足）：
// 开关开启 + 传输为 stdio + 允许目录非空。
//
//   - **仅 stdio**：http/sse 上游不经我们 spawn（或子进程与连接解耦），不施加隔离（用户口径）；
//   - **空目录不注入**：上游进程非本仓实现、无法验证其 agentbox 行为；空允许集若被严格实现
//     会成为「全拒」→ 宁可不下发（由调用方记 warn）。
//
// 注：上游进程是否真正据此限制文件访问，取决于该进程是否实现 agentbox 消费方
// （本仓 executor 已实现；第三方进程仅「透传」，不构成强制）。
func (e ServerEntry) SandboxPolicyJSON(sandboxOn bool) string {
	if !sandboxOn {
		return ""
	}
	if e.TransportName() != "stdio" {
		return ""
	}
	if len(e.SandboxDirs) == 0 {
		return ""
	}
	b, err := json.Marshal(e.SandboxDirs)
	if err != nil {
		return ""
	}
	return string(b)
}

// defaultServersList 已移除（2026-09-07 收敛）：能力面由装配方经 `Params.Servers` 传入，
// 不再存在"对接本机 chonkpilot-mcp-server 的隐式默认"——内嵌形态（chonkpilot-server）
// 与独立 exe（chonkpilot-gateway）都**无回退**；无源 = 空列表（不报错，工具面为空但不 fatal）。

// loadServersList 已移除（RB-2，2026-09-21）：gateway lib **不读「源」**——读 servers.list 由
// 面层（exe main / 装配方）完成后经 `Params.Servers` 传入，gateway 只接成品（解析可留 lib，
// 见 ParseServersList）。

// ParseServersList 解析分组式 servers.list 文本（导出：供 chonkpilot-server 等复用/测试）。
func ParseServersList(data []byte) ([]ServerEntry, error) {
	return parseServersList(data)
}

// parseServersList 解析分组式文本。
func parseServersList(data []byte) ([]ServerEntry, error) {
	var entries []ServerEntry
	cur := -1
	lines := strings.Split(string(data), "\n")
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue // 非法行忽略 + 由调用方 warn
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if key == "mcp.alias" { // 分组标记（硬切：旧 tool= 不再解析）
			if val == "" {
				return nil, fmt.Errorf("line %d: mcp.alias= id empty", i+1)
			}
			// 静态来源（部署方文件）缺省 = builtin（本仓自有/内置）；第三方条目须显式 `origin=user`。
			entries = append(entries, ServerEntry{ID: val, Enabled: true, Aliases: map[string]string{}, Headers: map[string]string{}, Origin: OriginBuiltin})
			cur = len(entries) - 1
			continue
		}
		if cur < 0 {
			continue // 字段在 tool= 之前 → 忽略
		}
		e := &entries[cur]
		// key = <id>.<field>，须带本组前缀
		if !strings.HasPrefix(key, e.ID+".") {
			continue
		}
		field := strings.TrimPrefix(key, e.ID+".")
		switch field {
		case "name":
			e.Name = val
		case "description":
			e.Description = val
		case "category":
			e.Category = val
		case "runtime":
			e.Runtime = expandVars(val)
		case "args":
			// 逗号分隔（与 env 同风格）；每项为**完整**一个 exec 参数（含空格不再二次切分）。
			for _, a := range splitComma(val) {
				e.Args = append(e.Args, expandVars(a))
			}
		case "url":
			e.URL = expandVars(val)
		case "transport":
			e.Transport = val
		case "enabled":
			e.Enabled = val == "true" || val == "1"
		case "timeout":
			fmt.Sscanf(val, "%d", &e.TimeoutSec)
		case "namespace":
			e.Namespace = val
		case "alias":
			kv := strings.SplitN(val, "=", 2)
			if len(kv) == 2 {
				e.Aliases[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
			}
		case "env":
			e.Env = splitKVList(val)
		case "headers":
			e.Headers = splitHeaders(val)
		case "cwd":
			e.Cwd = val
		case "hot_tools":
			e.HotTools = splitComma(val)
		case "isolate":
			e.Isolate = boolPtr(val == "true" || val == "1")
		case "circuit_breaker":
			e.CBDisabled = val == "disable"
		case "origin":
			e.Origin = normalizeOrigin(val)
		case "pool_key":
			e.PoolKey = val
		case "pool_size":
			fmt.Sscanf(val, "%d", &e.PoolSize)
		case "max_concurrent":
			fmt.Sscanf(val, "%d", &e.MaxConcurrent)
		case "grace_ms":
			fmt.Sscanf(val, "%d", &e.GraceMs)
		case "kill_policy":
			e.KillPolicy = val
		}
	}
	return entries, nil
}

// boolPtr 返回布尔字面量的指针（ServerEntry.Isolate 三态：nil = 未设置 → 按 transport 推断）。
func boolPtr(b bool) *bool { return &b }

// expandVars 展开 %VAR% 与 ${VAR}（环境变量）。
func expandVars(s string) string {
	s = os.Expand(s, func(k string) string { return os.Getenv(k) })
	for {
		start := strings.Index(s, "%")
		if start < 0 {
			break
		}
		end := strings.Index(s[start+1:], "%")
		if end < 0 {
			break
		}
		key := s[start+1 : start+1+end]
		s = s[:start] + os.Getenv(key) + s[start+2+end:]
	}
	return s
}

func splitComma(s string) []string {
	return strlist.TrimDropEmpty(strings.Split(s, ","))
}

func splitKVList(s string) []string {
	return splitComma(s)
}

func splitHeaders(s string) map[string]string {
	m := map[string]string{}
	for _, p := range splitComma(s) {
		kv := strings.SplitN(p, "=", 2)
		if len(kv) == 2 {
			m[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
		}
	}
	return m
}
