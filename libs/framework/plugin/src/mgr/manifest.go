// Package pluginmgr 是插件平台宿主侧：发现 / 校验 / 拉起 / 守护 manifest 插件，
// 并把插件的 MCP / UI / 状态接入宿主。
//
// 设计见 docs/plugin-platform/插件与MCP统一设计方案.md；
// 开发规范见 docs/plugin-platform/插件与MCP-Server开发指南.md。
package mgr

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Manifest 是插件**上报**的完整 manifest（`plugin.hello` 的 `manifest` 字段）。
//
// 归属：完整 manifest 由插件**内嵌**（构建期注入 exe，如 Go 的 go:embed）后随 hello 上报；
// 宿主不读目录里的 manifest 文件，只校验 `id`（D13），其余字段一律信任。
type Manifest struct {
	Schema      string `json:"schema"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Publisher   string `json:"publisher"`
	Product     bool   `json:"product"`

	// Runtime 只保留宿主监管参数（D15：宿主默认 + 上报可选覆盖）。
	Runtime struct {
		Restart struct {
			BackoffMS    int `json:"backoff_ms"`
			MaxBackoffMS int `json:"max_backoff_ms"`
			MaxFails     int `json:"max_fails"`
		} `json:"restart"`
		Health struct {
			IntervalMS    int `json:"interval_ms"`
			TimeoutMS     int `json:"timeout_ms"`
			FailThreshold int `json:"fail_threshold"`
		} `json:"health"`
		Stop struct {
			GraceMS int `json:"grace_ms"`
		} `json:"stop"`
	} `json:"runtime"`

	MCP struct {
		Mode      string            `json:"mode"`
		Namespace string            `json:"namespace"`
		HotTools  []string          `json:"hot_tools"`
		Timeout   int               `json:"timeout_sec"`
		Category  string            `json:"category"`
		Origin    string            `json:"origin"`
		Tools     []json.RawMessage `json:"tools"`
		// PreHookSubject/PreHookScope：server 级前置钩子（manifest 声明；plugin.mcp.register
		// 的显式值优先）。Scope 缺省 self，global = 全工具面（history 打点）。
		PreHookSubject string `json:"pre_hook_subject"`
		PreHookScope   string `json:"pre_hook_scope"`
	} `json:"mcp"`

	Config struct {
		Scope  string        `json:"scope"`
		Fields []ConfigField `json:"fields"`
	} `json:"config"`

	UI struct {
		Views     []View         `json:"views"`
		Menus     []Menu         `json:"menus"`
		Statusbar []BarItem      `json:"statusbar"`
		Actions   []ButtonAction `json:"actions"`
		RPC       []string       `json:"rpc"`
		// SelfServe = 插件自持 webui（PLUGIN-UI-1）：资源由插件经 `plugin/v1/ui.asset.get` 提供；
		// 前端路由已统一 `/plugins/<id>/…`（旧宿主直读磁盘前缀 `/plugin-ui/<id>/…` 已下线），
		// 本字段保留用于遥测 / 兼容（前端不再据此分流）。
		SelfServe bool `json:"selfServe"`
		// Assets 声明 webui 资源的来源（PLUGIN-ASSET-1，28-plugins §3A.3）；
		// 缺省 nil = bytes（旧插件零改动）。
		Assets *UIAssets `json:"assets"`
	} `json:"ui"`

	Permissions struct {
		Data    []string       `json:"data"`
		Hooks   []string       `json:"hooks"`
		LLM     map[string]any `json:"llm"`
		Session []string       `json:"session"`
		UI      map[string]any `json:"ui"`
		Network []string       `json:"network"`
	} `json:"permissions"`

	// Topics 是插件声明的 MQ 主题（阶段 3a，纯元数据）：宿主在 hello 后以
	// owner=plugin:<id> 登记到主题注册表；**不强制拦截**插件的 publish/subscribe。
	Topics []TopicDecl `json:"topics"`
}

// TopicDecl 是插件声明的一个 MQ 主题（topic + scope）。
type TopicDecl struct {
	Topic string `json:"topic"`
	Scope string `json:"scope"`
}

// UIAssets 是 webui 资源来源声明（PLUGIN-ASSET-1）。
//
//	Mode = bytes（默认/缺省）| dir | resource
//	Root = dir 模式下的相对子目录（必须是插件安装目录内的相对路径）
type UIAssets struct {
	Mode    string `json:"mode"`
	Root    string `json:"root"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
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
}

// View / Menu / BarItem 是 UI 声明。
type View struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Icon        string         `json:"icon"`
	Entry       string         `json:"entry"`
	Containers  []string       `json:"containers"`
	DefaultSize map[string]int `json:"default_size"`
}

type Menu struct {
	Location string `json:"location"`
	Label    string `json:"label"`
	Icon     string `json:"icon"`
	View     string `json:"view"`
}

type BarItem struct {
	ID      string         `json:"id"`
	Zone    string         `json:"zone"`
	Icon    string         `json:"icon"`
	Tooltip string         `json:"tooltip"`
	Command map[string]any `json:"command"`
	// View = 该栏条目要内嵌的**插件视图 id**（PLUGIN-UI-2）：非空时前端渲染 `plugin:<id>:<view>`
	// 的 iframe（尺寸取 `ui.views[].default_size`），`command` 不再使用。
	// 典型用途 = 状态栏里的紧凑索引进度徽标（内容由插件自持，宿主不读插件业务键）。
	View string `json:"view"`
}

// ButtonAction 是插件向宿主**注册的动作按钮**（插件维护视图里每张卡片上的按钮，
// 与布局栏按钮同形：名称 + 图标 + 命令 + 打开方式）。两种写法：
//
//  1. 便捷式：`view` + `container`（preview | tab | drawer | dialog）→ 按容器打开本插件已注册的
//     某个 `ui.views` 视图；缺省容器 = 该 view 的 `containers[0]`。
//  2. 命令式：`command`（与布局栏按钮同一命令对象，见 `layout-free/utils/commands.js`
//     `commandToMq`：open-dialog / open-tabs / open-drawer / toggle-drawer / publish-mq）
//     → 前端原样执行。
//
// `icon` 既可以是宿主图标名（`components/icon/icons.js` 的键），也可以是内联 `<svg>…</svg>`。
type ButtonAction struct {
	ID        string         `json:"id"`
	Label     string         `json:"label"`
	Icon      string         `json:"icon"`
	Tooltip   string         `json:"tooltip"`
	Style     string         `json:"style"`     // icon | icon-text | text（缺省 icon-text）
	View      string         `json:"view"`      // 便捷式：目标 view id（须在 ui.views 注册）
	Container string         `json:"container"` // 便捷式：preview | tab | drawer | dialog
	Command   map[string]any `json:"command"`   // 命令式：布局命令对象（优先于 view）
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// PluginMeta 是 `plugin.ini` 的最小视图（2026-11-18 简化模型）：
// 插件目录只放 `plugin.ini` + exe，目录名 = 插件 id。
//
//	[plugin]
//	cmd=chonkpilot-plugin-codegraph.exe
//	args=--foo --bar
//
// `cmd` 必填；`args` 可选（空白分隔或 JSON 字符串数组）。name/icon/version 等展示信息
// 一律由插件在 `plugin.hello` 上报，宿主不再从磁盘读取。
type PluginMeta struct {
	ID   string
	Cmd  string
	Args []string
}

// loadPluginMeta 读取一个插件目录的 `plugin.ini`。
//
// 目录 id 必须合法；`cmd` 必填；缺 `plugin.ini` 返回 `os.ErrNotExist`（调用方据此静默跳过）。
func loadPluginMeta(root, dirID string) (*PluginMeta, error) {
	if !idPattern.MatchString(dirID) {
		return nil, fmt.Errorf("id 非法（^[a-z][a-z0-9-]{1,31}$）")
	}
	ini, err := parseINI(filepath.Join(root, "plugin.ini"))
	if err != nil {
		return nil, err
	}
	cmd := strings.TrimSpace(ini["plugin"]["cmd"])
	if cmd == "" {
		return nil, fmt.Errorf("plugin.ini: [plugin].cmd 必填")
	}
	args, err := parseINIArgs(ini["plugin"]["args"])
	if err != nil {
		return nil, err
	}
	return &PluginMeta{ID: dirID, Cmd: cmd, Args: args}, nil
}

// command 返回启动命令 (exe, args)。
func (p *PluginMeta) command() (string, []string) {
	if p == nil {
		return "", nil
	}
	return p.Cmd, p.Args
}

// normalizeManifest 给**上报的** manifest 补宿主侧默认值（D13：不校验、不拒绝，按上报内容使用）。
//
// 安全兜底（§5 资源侧防护）：`ui.assets.mode=dir` 的 root 越界 → 降级为 bytes（不拒绝启动）。
func normalizeManifest(m *Manifest) {
	if m == nil {
		return
	}
	if m.MCP.Mode == "" {
		m.MCP.Mode = "http"
	}
	if m.MCP.Namespace == "" {
		m.MCP.Namespace = "-"
	}
	if m.MCP.Origin == "" {
		if m.Product {
			m.MCP.Origin = "builtin"
		} else {
			m.MCP.Origin = "user"
		}
	}
	if a := m.UI.Assets; a != nil {
		switch a.Mode {
		case "", "bytes":
			a.Mode = "bytes"
		case "dir":
			if validateAssetsRoot(a.Root) != nil {
				a.Mode = "bytes"
			}
		case "resource":
		default:
			a.Mode = "bytes"
		}
	}
	for i := range m.UI.Actions {
		a := &m.UI.Actions[i]
		if strings.TrimSpace(a.Label) == "" {
			a.Label = a.ID
		}
		if a.Style == "" {
			a.Style = "icon-text"
		}
	}
	// 主题声明：scope 缺省补 global（仅补默认，不校验；非法 scope 在登记时 log + skip）。
	for i := range m.Topics {
		if strings.TrimSpace(m.Topics[i].Scope) == "" {
			m.Topics[i].Scope = topicScopeGlobal
		}
	}
}

// validateAssetsRoot 校验 dir 模式的 root：必须是插件安装目录内的相对子路径。
func validateAssetsRoot(root string) error {
	root = strings.TrimSpace(root)
	if root == "" {
		return fmt.Errorf("ui.assets.root 在 mode=dir 时必填")
	}
	if filepath.IsAbs(root) || filepath.VolumeName(root) != "" || path.IsAbs(root) || strings.HasPrefix(root, `\`) {
		return fmt.Errorf("ui.assets.root 必须是相对路径")
	}
	if strings.ContainsAny(root, `\:`) {
		return fmt.Errorf("ui.assets.root 不允许反斜杠 / 盘符")
	}
	clean := path.Clean(root)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("ui.assets.root 不允许 `..` 或指向插件目录之外")
	}
	return nil
}

// configViewID 返回插件的**配置视图** id（约定 ui.views 中 id=config 的那一项）。
func (m *Manifest) configViewID() string {
	for _, v := range m.UI.Views {
		if v.ID == "config" {
			return v.ID
		}
	}
	return ""
}

// launchCommand 是插件维护卡片上展示的「启动命令」（来自 plugin.ini 的 `cmd`）。
func (p *PluginMeta) launchCommand() string {
	if p == nil {
		return ""
	}
	exe, args := p.command()
	if len(args) == 0 {
		return exe
	}
	return exe + " " + strings.Join(args, " ")
}

// uiPayload 把 manifest 的 UI 段转成前端可直接消费的 JSON。
func (m *Manifest) uiPayload() json.RawMessage {
	if len(m.UI.Views) == 0 && len(m.UI.Menus) == 0 && len(m.UI.Statusbar) == 0 && len(m.UI.Actions) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]any{
		"views":      m.UI.Views,
		"menus":      m.UI.Menus,
		"statusbar":  m.UI.Statusbar,
		"actions":    m.UI.Actions,
		"rpc":        m.UI.RPC,
		"self_serve": m.UI.SelfServe,
	})
	return b
}
