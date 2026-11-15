// contract 把 `*.tool.md` 契约直接变成 MCP 工具（插件复用层）。
//
// 契约仍是唯一源（`# 基本信息` YAML + `# 摘要` + `# 参数` JSON Schema），
// 本包只做「解析 + 注册 + 分发」，不关心具体怎么执行：
//
//	tools, _ := contract.LoadDir(filepath.Join(root, "tools", "file"))
//	contract.Register(srv, tools, func(ctx, name, args) (string, bool, error) { ... })
package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool 是一条已解析的工具契约。
//
// 字段对应 `.tool.md` 的 `# 基本信息` YAML 头；未声明的行为字段在 Parse 时填默认值：
// async=auto、timeout=30、on_timeout=background。*Set 用于区分「契约显式声明」与「默认值」，
// gateway/UI 据此计算 source（md/default）。
type Tool struct {
	Name        string
	Title       string
	Description string
	Hot         bool
	HotSet      bool
	Category    string

	Async        string // sync | async | auto | manual（兼容 never→sync / always→async）
	AsyncSet     bool
	Timeout      int // 秒；0 = 无超时；默认 30
	TimeoutSet   bool
	OnTimeout    string // fail | background（background = 转异步）；默认 background
	OnTimeoutSet bool
	// TouchFiles（touch_files: true|false）：该工具是否会在**项目工作区**产生文件变动
	// （true = 涉及 → 前置打点钩子打检查点；false = 不涉及 → 直接放行）。
	// 仅显式声明时写入 `_meta.touch_files`（缺省 = 未声明，由 gateway 回落来源启发式）。
	TouchFiles    bool
	TouchFilesSet bool
	PolicyLock    bool // true = 界面不可覆盖（ask_user / task_status）

	Idempotent    bool
	IdempotentSet bool
	Output        string // stdout | code | file
	OutputSet     bool
	Runtime       string
	Args          string

	Schema map[string]any
}

// Handler 执行一次工具调用：返回文本 + 是否错误。
type Handler func(ctx context.Context, name string, args map[string]any) (text string, isError bool, err error)

// LoadDir 读取目录下所有 `*.tool.md`（按名称排序）。
func LoadDir(dir string) ([]Tool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取契约目录 %s: %w", dir, err)
	}
	out := make([]Tool, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tool.md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		t, err := Parse(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if t.Name == "" {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Parse 解析单个契约文本。
func Parse(text string) (Tool, error) {
	var t Tool
	if head := blockAfter(text, "```yaml"); head != "" {
		for _, line := range strings.Split(head, "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch k {
			case "name":
				t.Name = v
			case "title":
				t.Title = v
			case "hot":
				t.Hot, t.HotSet = parseBool(v)
			case "category":
				t.Category = v
			case "async":
				a, ok := normalizeAsync(v)
				if !ok {
					return t, fmt.Errorf("async 取值非法: %q（支持 sync|async|auto|manual；兼容 never|always）", v)
				}
				t.Async, t.AsyncSet = a, true
			case "timeout":
				n, err := parseTimeout(v)
				if err != nil {
					return t, err
				}
				t.Timeout, t.TimeoutSet = n, true
			case "on_timeout":
				o, ok := normalizeOnTimeout(v)
				if !ok {
					return t, fmt.Errorf("on_timeout 取值非法: %q（支持 fail|background）", v)
				}
				t.OnTimeout, t.OnTimeoutSet = o, true
			case "touch_files":
				b, ok := parseBool(v)
				if !ok {
					return t, fmt.Errorf("touch_files 取值非法: %q（支持 true|false）", v)
				}
				t.TouchFiles, t.TouchFilesSet = b, true
			case "policy_lock":
				t.PolicyLock, _ = parseBool(v)
			case "idempotent":
				t.Idempotent, t.IdempotentSet = parseBool(v)
			case "output":
				t.Output, t.OutputSet = v, true
			case "runtime":
				t.Runtime = v
			case "args":
				t.Args = v
			}
		}
	}
	if js := blockAfter(text, "```json"); js != "" {
		if err := json.Unmarshal([]byte(js), &t.Schema); err != nil {
			return t, fmt.Errorf("参数 JSON 解析失败: %w", err)
		}
	}
	if t.Schema == nil {
		t.Schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	// 行为字段默认值（缺省即用默认；*Set 保留「是否显式声明」供 gateway/UI 判定 source）。
	if !t.AsyncSet {
		t.Async = "auto"
	}
	if !t.TimeoutSet {
		t.Timeout = 30
	}
	if !t.OnTimeoutSet {
		t.OnTimeout = "background"
	}
	t.Description = describe(text, t.Title, t.Name)
	return t, nil
}

// Register 把契约注册成 MCP 工具（统一参数解析 / 错误封装 / hot 标记）。
func Register(srv *mcp.Server, tools []Tool, h Handler) error {
	if srv == nil {
		return fmt.Errorf("contract.Register: server is required")
	}
	for _, tool := range tools {
		tool := tool
		mt := &mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Schema}
		mt.Meta = mcp.Meta(MetaFor(tool))
		srv.AddTool(mt, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := map[string]any{}
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return Error("参数解析失败: " + err.Error()), nil
				}
			}
			// 协议 _meta 透传到 handler（如宿主 `chonkpilot.instance_id` 等调用上下文）。
			ctx = WithMeta(ctx, map[string]any(req.Params.Meta))
			text, isErr, err := h(ctx, tool.Name, args)
			if err != nil {
				return Error(err.Error()), nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: text}},
				IsError: isErr,
			}, nil
		})
	}
	return nil
}

// metaCtxKey 是协议 _meta 在 ctx 中的键。
type metaCtxKey struct{}

// WithMeta 把一次工具调用的协议 _meta 注入 ctx（无内容时原样返回）。
func WithMeta(ctx context.Context, meta map[string]any) context.Context {
	if len(meta) == 0 {
		return ctx
	}
	return context.WithValue(ctx, metaCtxKey{}, meta)
}

// Meta 返回本次工具调用的协议 _meta（无则 nil）。
func Meta(ctx context.Context) map[string]any {
	m, _ := ctx.Value(metaCtxKey{}).(map[string]any)
	return m
}

// MetaFor 把契约行为字段转成 MCP tool `_meta`（gateway/UI 的唯一契约面）。
// source 固定为 "md"；*_set 表示该字段是否在 YAML 中显式声明（false = 用了默认值）。
func MetaFor(t Tool) map[string]any {
	m := map[string]any{
		"hot":            t.Hot,
		"async":          t.Async,
		"timeout":        t.Timeout,
		"on_timeout":     t.OnTimeout,
		"idempotent":     t.Idempotent,
		"source":         "md",
		"async_set":      t.AsyncSet,
		"timeout_set":    t.TimeoutSet,
		"on_timeout_set": t.OnTimeoutSet,
	}
	if t.Category != "" {
		m["category"] = t.Category
	}
	if t.TouchFilesSet {
		m["touch_files"] = t.TouchFiles
	}
	if t.PolicyLock {
		m["policy_lock"] = true
	}
	if t.OutputSet && t.Output != "" {
		m["output"] = t.Output
	}
	if t.Runtime != "" {
		m["runtime"] = t.Runtime
	}
	if t.Args != "" {
		m["args"] = t.Args
	}
	return m
}

// HotNames 返回需要注入 LLM 的工具名。
func HotNames(tools []Tool) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		if t.Hot {
			out = append(out, t.Name)
		}
	}
	return out
}

// Error 构造一个 isError 的工具结果。
func Error(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}}, IsError: true}
}

func blockAfter(text, lang string) string {
	i := strings.Index(text, lang)
	if i < 0 {
		return ""
	}
	rest := text[i+len(lang):]
	j := strings.Index(rest, "```")
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:j])
}

func describe(text, title, name string) string {
	label := title
	if label == "" {
		label = name
	}
	i := strings.Index(text, "# 摘要")
	if i < 0 {
		return label
	}
	rest := text[i+len("# 摘要"):]
	// 下一个一级标题（行首 `# `）才是分区边界；正文里的 `#` 不截断。
	if j := strings.Index(rest, "\n# "); j >= 0 {
		rest = rest[:j]
	}
	body := strings.TrimSpace(rest)
	if body == "" {
		return label
	}
	return body
}

func parseBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "yes", "1":
		return true, true
	case "false", "no", "0":
		return false, true
	}
	return false, false
}

func parseTimeout(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("timeout 取值非法: %q（秒；0/-1 = 无超时）", v)
	}
	if n == -1 {
		return 0, nil
	}
	if n < 0 {
		return 0, fmt.Errorf("timeout 取值非法: %q（秒；0/-1 = 无超时）", v)
	}
	return n, nil
}

func normalizeAsync(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "auto":
		return "auto", true
	case "manual":
		return "manual", true // 四模式：手动异步（到阈值交用户裁决），不再折叠为 auto
	case "sync", "never":
		return "sync", true
	case "async", "always":
		return "async", true
	}
	return "", false
}

func normalizeOnTimeout(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "fail":
		return "fail", true
	case "background", "async", "detach":
		return "background", true
	}
	return "", false
}
