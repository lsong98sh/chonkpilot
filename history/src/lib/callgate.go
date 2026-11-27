// callgate.go：history_* 四个工具的工具面（S5，2026-11-27 迁 MCP）。
//
// 唯一注册入口 = 插件自带的 MCP server（`plugin.mcp.register`，manifest `mcp.mode=http`）：
// 工具声明见 ToolSpecs()，插件进程注册后由 gateway `servers/register` 接入、与 file/session
// 等插件同一路径。旧的 gateway `tools/register` 旁路注册与 `handler_subject` 回调已删除（D4）。
//
// 「执行任意工具前同步打点」由 **server 级** `mcp.pre_hook_subject` 承载：manifest 声明 →
// 随 plugin.mcp.register 上报 → gateway 在任意工具执行前向该主题发一次同步请求；本进程
// 经 `plugin.tool.bind` 接收（`onPreToolHook`），失败即拒绝该次工具调用（与改造前等价）。
package history

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ToolSpec 是 history_* 工具的对外声明（名称 / 描述 / JSON Schema properties）。
// 单一来源：MCP 注册（插件 main）与契约测试都读它，避免 schema 与实现两处漂移。
type ToolSpec struct {
	Name        string
	Description string
	Props       map[string]any
}

// Schema 返回该工具的参数 JSON Schema（object + properties）。
func (t ToolSpec) Schema() map[string]any {
	return map[string]any{"type": "object", "properties": t.Props}
}

// toProp `to` 参数（三态：相对步 / turn-start / 绝对 commit id）。
func toProp(desc string) map[string]any {
	return map[string]any{
		"type": []string{"integer", "string"},
		"description": desc + "（负整数 = 相对步：-1 最近一步、-2 再上一步…；\"turn-start\" = 当前轮起点；" +
			"或绝对 commit id。缺省 -1）",
	}
}

// toolSpecs 是对外工具全集（manifest `mcp.namespace = "-"` → 原名暴露；注册 ≠ hot）。
var toolSpecs = []ToolSpec{
	{
		Name: "history_status",
		Description: "查看本项目的文件检查点链与状态：每步的相对编号（-1=最近一步）、时间、工具名、来源会话、" +
			"文件数与 +n/−m，以及 mode/脏标记/失败次数。检查点是执行工具前自动打点的快照（独立 ref，不在你的分支上）。",
		Props: map[string]any{},
	},
	{
		Name: "history_diff",
		Description: "查看某一步检查点相对其前一步的 diff 文本（超 32KB 截断并标注）。用于了解某步改了什么、" +
			"再决定用文件工具改回或 history_restore。",
		Props: map[string]any{
			"to":   toProp("目标检查点"),
			"path": map[string]any{"type": "string", "description": "只显示该文件的 diff（workdir 相对路径；可选）"},
		},
	},
	{
		Name:        "history_show",
		Description: "读取某一步检查点里某个文件的内容（用于对照/复制回写；超 32KB 截断并标注）。",
		Props: map[string]any{
			"to":   toProp("目标检查点"),
			"path": map[string]any{"type": "string", "description": "文件路径（workdir 相对）"},
		},
	},
	{
		Name: "history_restore",
		Description: "把某一步检查点里的**单个文件**写回工作区（删除恢复 / 仅撤本会话自己的单文件改动）。" +
			"强制校验：该文件工作区当前内容必须等于链头检查点里的内容，或该文件已被删除；否则拒绝" +
			"（本会话之外被改动过 → 请用 history_diff 查看后用文件工具自行修改）。path 必填、单文件、禁止批量。",
		Props: map[string]any{
			"path": map[string]any{"type": "string", "description": "要写回的文件（workdir 相对路径；必填）"},
			"to":   toProp("来源检查点"),
		},
	},
}

// ToolSpecs 返回工具声明副本（调用方可安全持有）。
func ToolSpecs() []ToolSpec {
	out := make([]ToolSpec, len(toolSpecs))
	copy(out, toolSpecs)
	return out
}

// CallTool 执行一个 history_* 工具（MCP 工具面入口）：实例 → workdir → 门控 → 分派。
//
// 定位：instanceID 非空 → 实例视图取 work_dir（未知实例 = 明确错误）；workDir 非空可作为
// 显式兜底（无实例视图的直连调用）。门控与改造前一致：非 git / 未启用 → 文本错误（工具存在，
// 但对本次调用不可用）；打点/分派失败同样返回 isError。
func (h *History) CallTool(instanceID, session, topSession, workDir, tool string, args map[string]any) (string, bool) {
	if h.im == nil {
		return "history: 文件历史不可用（git 未安装）", true
	}
	inst := strings.TrimSpace(instanceID)
	wd := strings.TrimSpace(workDir)
	if inst != "" {
		rec, ok := h.im.Lookup(inst)
		if !ok || rec.WorkDir == "" {
			return "history: 未知实例 " + inst, true
		}
		wd = rec.WorkDir
	}
	if wd == "" {
		return "history: 无法定位调用实例（context.instance_id 缺失）", true
	}
	ws := h.work(wd)
	if ws == nil || !ws.hasGit {
		return "history: 该项目不是 git 仓库——文件历史不可用", true
	}
	if !ws.enabled.Load() {
		return "history: 文件历史未启用（项目配置 history.enabled 需为 \"true\"）", true
	}
	root := strings.TrimSpace(topSession)
	if root == "" {
		root = strings.TrimSpace(session)
	}
	h.rememberSession(session, root, wd, inst)
	slug := chainSlug(root)

	return h.dispatch(ws, slug, tool, args)
}

// dispatch 按工具名分派（返回人类/LLM 可读文本 + isError）。
//
// 持 ws.mu 全程：与本 workdir 的打点（checkpointSync）串行——restore 的
// checkConsistency→WriteFile 与并发打点（git add -A）之间不再有 TOCTOU 窗口；
// diff/show/status 的 git 读同口径串行（baseStatus / resolveTo 的 turn-start 分支
// 已改为“须持 ws.mu”，不在内部重复加锁，避免自锁）。
func (h *History) dispatch(ws *workState, slug, tool string, args map[string]any) (string, bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	switch tool {
	case "history_status":
		st, entries := h.buildStatus(ws, slug)
		out := statusOut{chainStatus: st, Checkpoints: entries}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return "history: 序列化状态失败: " + err.Error(), true
		}
		return string(b), false

	case "history_diff":
		rel := ""
		if s, ok := args["path"].(string); ok && strings.TrimSpace(s) != "" {
			r, err := safeRel(s)
			if err != nil {
				return "history: " + err.Error(), true
			}
			rel = r
		}
		ckpt, err := h.resolveTo(ws, slug, args["to"])
		if err != nil {
			return "history: " + err.Error(), true
		}
		text, err := h.diffText(ws, ckpt, rel)
		if err != nil {
			return "history: " + err.Error(), true
		}
		if strings.TrimSpace(text) == "" {
			return fmt.Sprintf("（检查点 %s 无差异）", shortID(ckpt)), false
		}
		return text, false

	case "history_show":
		rel, err := safeRel(strArg(args["path"]))
		if err != nil {
			return "history: " + err.Error(), true
		}
		ckpt, err := h.resolveTo(ws, slug, args["to"])
		if err != nil {
			return "history: " + err.Error(), true
		}
		blob, truncated, err := h.showBlob(ws, ckpt, rel, showMaxBytes)
		if err != nil {
			return "history: " + err.Error(), true
		}
		text := string(blob)
		if truncated {
			text += fmt.Sprintf("\n…（文件内容超 %d 字节已截断；大文件请分段查看）", showMaxBytes)
		}
		return text, false

	case "history_restore":
		rel, err := safeRel(strArg(args["path"]))
		if err != nil {
			return "history: " + err.Error(), true
		}
		ckpt, err := h.resolveTo(ws, slug, args["to"])
		if err != nil {
			return "history: " + err.Error(), true
		}
		if err := h.restoreFile(ws, slug, rel, ckpt); err != nil {
			return "history: " + err.Error(), true
		}
		b, _ := json.Marshal(map[string]any{"restored": rel, "from": ckpt})
		return string(b), false
	}
	return "history: 未知工具 " + tool, true
}

// statusOut 是 history_status 的返回（状态字段 + 检查点列表）。
type statusOut struct {
	chainStatus
	Checkpoints []timelineEntry `json:"checkpoints"`
}

// strArg 取字符串参数（非字符串 → ""）。
func strArg(v any) string {
	s, _ := v.(string)
	return s
}