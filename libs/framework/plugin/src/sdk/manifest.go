package pluginsdk

import (
	"encoding/json"
)

// Manifest 是插件 manifest 的客户端只读视图（构建期嵌入 exe，随 `plugin.hello` 上报）。
type Manifest struct {
	Schema      string `json:"schema"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Product     bool   `json:"product"`

	Runtime struct {
		Mode      string            `json:"mode"`
		Exe       string            `json:"exe"`
		Args      []string          `json:"args"`
		Env       map[string]string `json:"env"`
		Autostart *bool             `json:"autostart"`
	} `json:"runtime"`

	MCP struct {
		Mode      string         `json:"mode"`
		Namespace string         `json:"namespace"`
		HotTools  []string       `json:"hot_tools"`
		Timeout   int            `json:"timeout_sec"`
		Category  string         `json:"category"`
		Origin    string         `json:"origin"`
		Tools     []ManifestTool `json:"tools"`
		// PreHookSubject：server 级前置钩子主题（可选）。随 plugin.mcp.register 上报给宿主，
		// 由 gateway 在工具执行前调用（失败即拒绝）。history 使用（S5）。
		PreHookSubject string `json:"pre_hook_subject"`
		// PreHookScope：钩子作用域（可选）："" / "self"（缺省）= 仅该 server 名下工具；
		// "global" = 全工具面（任何 server 的任意工具）—— 文件历史这类「执行工具前打点」
		// 必须覆盖其它 server 的写文件工具，故 history 显式声明 global（2026-11-29）。
		PreHookScope string `json:"pre_hook_scope"`
	} `json:"mcp"`

	Config struct {
		Scope  string        `json:"scope"`
		Fields []ConfigField `json:"fields"`
	} `json:"config"`

	UI struct {
		Views     []View    `json:"views"`
		Menus     []Menu    `json:"menus"`
		Statusbar []BarItem `json:"statusbar"`
		RPC       []string  `json:"rpc"`
	} `json:"ui"`

	Permissions struct {
		Data    []string       `json:"data"`
		Hooks   []string       `json:"hooks"`
		LLM     map[string]any `json:"llm"`
		Session []string       `json:"session"`
		UI      map[string]any `json:"ui"`
		Network []string       `json:"network"`
	} `json:"permissions"`

	// Topics 是插件声明的 MQ 主题（阶段 3a，纯元数据）：宿主 hello 后登记到主题注册表，
	// 不强制拦截 publish/subscribe。
	Topics []TopicDecl `json:"topics"`
}

// TopicDecl 是插件声明的一个 MQ 主题（topic + scope）。
type TopicDecl struct {
	Topic string `json:"topic"`
	Scope string `json:"scope"`
}

// ManifestTool 是 tools 模式的工具声明。
type ManifestTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema"`
	Hot         bool           `json:"hot"`
	Idempotent  bool           `json:"idempotent"`
}

// View 是插件视图声明。
type View struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Icon        string         `json:"icon"`
	Entry       string         `json:"entry"`
	Containers  []string       `json:"containers"`
	DefaultSize map[string]int `json:"default_size"`
}

// Menu 是插件菜单声明。
type Menu struct {
	Location string `json:"location"`
	Label    string `json:"label"`
	Icon     string `json:"icon"`
	View     string `json:"view"`
}

// BarItem 是状态栏/顶栏条目声明。
type BarItem struct {
	ID      string         `json:"id"`
	Zone    string         `json:"zone"`
	Icon    string         `json:"icon"`
	Tooltip string         `json:"tooltip"`
	Command map[string]any `json:"command"`
}

// ConfigField 是配置字段声明。
type ConfigField struct {
	Key      string `json:"key"`
	Type     string `json:"type"`
	Default  any    `json:"default"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
	Min      *int   `json:"min"`
	Max      *int   `json:"max"`
	Label    string `json:"label"`
	Options  []any  `json:"options"`
}

// parseManifest 解析插件**内嵌**的 manifest 原始 JSON（Options.Manifest）。
// SDK 不再从 `<EnvRoot>/manifest.json|plugin.json` 读盘。
func parseManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}
