// chonkpilot-plugin-todo —— 待办插件（TODO-1 迁出主仓）。
//
// 形态：独立 exe（插件桥 UDS + 自建 MCP HTTP + 自持 webui）。
//
//	工具：todo_list / todo_add / todo_update / todo_delete（LLM）
//	UI  ：预览区「待办」页（增删改查 / 筛选 / 搜索 / 清除已完成 / 多窗口同步）
//	存储：prjusr 层 `plugins.todo.prjusr.items`（**键与数据形状与迁移前完全一致**）
//
// 工具与 UI 走同一个 Service（services.go）：不存在第二套数据逻辑。每次写操作后宿主广播
// `data-prj-config-refresh`，插件页订阅该既有主题实现多窗口同步。
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sort"
	"strings"

	"github.com/lsong98sh/chonkpilot-plugin-framework/contract"
	pluginsdk "github.com/lsong98sh/chonkpilot-plugin-framework/sdk"
)

const toolsRoot = "tools/todo"

//go:embed manifest.json
var embeddedManifest []byte

//go:embed all:tools
var toolsFS embed.FS

//go:embed all:webui
var webuiFS embed.FS

func main() {
	p, err := pluginsdk.New(pluginsdk.Options{
		Manifest: embeddedManifest,
		Features: map[string]any{
			"mcp": "http",
			"ui":  true,
		},
	})
	if err != nil {
		slog.Error("todo: 连接插件桥失败", "err", err)
		os.Exit(1)
	}
	defer p.Close()

	svc := NewService(&prjUsrStore{call: p}, nil)

	contracts, err := loadContracts()
	if err != nil {
		p.Logger().Error("todo: 加载工具契约失败", "err", err)
		os.Exit(1)
	}
	if missing := registerTools(p, svc, contracts); len(missing) > 0 {
		p.Logger().Error("todo: 契约缺少实现", "tools", strings.Join(missing, ","))
		os.Exit(1)
	}

	// UI 动作面：与工具共用 Service（动作名 = `/plugins/todo/api/<action>`）。
	p.OnRequest("list", uiList(p, svc))
	p.OnRequest("add", uiAdd(p, svc))
	p.OnRequest("update", uiUpdate(p, svc))
	p.OnRequest("delete", uiDelete(p, svc))
	p.OnRequest("clear-done", uiClearDone(p, svc))
	p.OnRequest("status", pluginsdk.StatusHandler(p.Version(), nil))
	p.OnRequest("ping", pluginsdk.PingHandler(p.Version()))
	p.OnRequest("plugin/v1/ui.asset.get", uiAssetGet)

	if err := p.Run(context.Background()); err != nil {
		p.Logger().Warn("todo: 运行结束", "err", err)
	}
}

// loadContracts 读取 embed 内的工具契约（按名称排序）。
func loadContracts() ([]contract.Tool, error) {
	entries, err := fs.ReadDir(toolsFS, toolsRoot)
	if err != nil {
		return nil, fmt.Errorf("读取契约目录 %s: %w", toolsRoot, err)
	}
	out := make([]contract.Tool, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tool.md") {
			continue
		}
		raw, err := fs.ReadFile(toolsFS, toolsRoot+"/"+e.Name())
		if err != nil {
			return nil, err
		}
		tool, err := contract.Parse(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if tool.Name == "" {
			continue
		}
		out = append(out, tool)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// registerTools 按契约注册工具（handler 表按工具名分派），返回缺少实现的工具名。
func registerTools(p *pluginsdk.Plugin, svc *Service, tools []contract.Tool) []string {
	handlers := map[string]pluginsdk.ToolFunc{
		"todo_list":   toolList(p, svc),
		"todo_add":    toolAdd(p, svc),
		"todo_update": toolUpdate(p, svc),
		"todo_delete": toolDelete(p, svc),
	}
	seen := make(map[string]bool, len(handlers))
	for _, tool := range tools {
		fn, ok := handlers[tool.Name]
		if !ok {
			continue
		}
		p.ToolWithMeta(tool.Name, tool.Description, tool.Schema, contract.MetaFor(tool), withJSONError(fn))
		seen[tool.Name] = true
	}
	var missing []string
	for name := range handlers {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing
}

// withJSONError 把 handler 的 Go error 转成 `{"ok":false,"error":"…"}` 文本。
func withJSONError(fn pluginsdk.ToolFunc) pluginsdk.ToolFunc {
	return func(ctx context.Context, args map[string]any, cx pluginsdk.CallContext) (any, error) {
		out, err := fn(ctx, args, cx)
		if err == nil {
			return out, nil
		}
		b, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error()})
		return nil, errors.New(string(b))
	}
}

// ── 工具实现（输出面向 LLM：变更后只回单条 + 计数，全量用 todo_list） ──

func toolList(p *pluginsdk.Plugin, svc *Service) pluginsdk.ToolFunc {
	return func(ctx context.Context, args map[string]any, cx pluginsdk.CallContext) (any, error) {
		inst, err := instanceForTool(ctx, p, cx)
		if err != nil {
			return nil, err
		}
		filter := pluginsdk.Str(args["filter"])
		query := pluginsdk.Str(args["query"])
		res, err := svc.List(ctx, inst, filter, query)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":     true,
			"items":  res.Items,
			"count":  len(res.Items),
			"total":  res.Total,
			"active": res.Active,
			"done":   res.Done,
			"filter": res.Filter,
			"query":  res.Query,
		}, nil
	}
}

func toolAdd(p *pluginsdk.Plugin, svc *Service) pluginsdk.ToolFunc {
	return func(ctx context.Context, args map[string]any, cx pluginsdk.CallContext) (any, error) {
		inst, err := instanceForTool(ctx, p, cx)
		if err != nil {
			return nil, err
		}
		res, err := svc.Add(ctx, inst, pluginsdk.Str(args["text"]))
		if err != nil {
			return nil, err
		}
		return mutationView(res), nil
	}
}

func toolUpdate(p *pluginsdk.Plugin, svc *Service) pluginsdk.ToolFunc {
	return func(ctx context.Context, args map[string]any, cx pluginsdk.CallContext) (any, error) {
		inst, err := instanceForTool(ctx, p, cx)
		if err != nil {
			return nil, err
		}
		text, hasText := stringArg(args, "text")
		done, hasDone := boolArg(args, "done")
		if !hasText && !hasDone {
			return nil, fmt.Errorf("invalid_args: 至少提供 text 或 done 之一")
		}
		res, err := svc.Update(ctx, inst, pluginsdk.Str(args["id"]), text, done)
		if err != nil {
			return nil, err
		}
		return mutationView(res), nil
	}
}

func toolDelete(p *pluginsdk.Plugin, svc *Service) pluginsdk.ToolFunc {
	return func(ctx context.Context, args map[string]any, cx pluginsdk.CallContext) (any, error) {
		inst, err := instanceForTool(ctx, p, cx)
		if err != nil {
			return nil, err
		}
		res, err := svc.Delete(ctx, inst, pluginsdk.Str(args["id"]))
		if err != nil {
			return nil, err
		}
		return mutationView(res), nil
	}
}

// mutationView 是写操作的精简返回（不含全量列表）。
func mutationView(res Result) map[string]any {
	out := map[string]any{
		"ok":      true,
		"changed": res.Changed,
		"total":   res.Total,
		"active":  res.Active,
		"done":    res.Done,
	}
	if res.Item != nil {
		out["item"] = res.Item
	}
	if res.Deleted > 0 {
		out["deleted"] = res.Deleted
	}
	return out
}

// ── UI 动作实现（输出面向页面：总是回全量列表，便于一次渲染） ──

func uiList(p *pluginsdk.Plugin, svc *Service) pluginsdk.RequestFunc {
	return func(ctx context.Context, params map[string]any) (any, error) {
		inst, err := instanceForUI(params)
		if err != nil {
			return nil, err
		}
		return svc.List(ctx, inst, pluginsdk.Str(params["filter"]), pluginsdk.Str(params["query"]))
	}
}

func uiAdd(p *pluginsdk.Plugin, svc *Service) pluginsdk.RequestFunc {
	return func(ctx context.Context, params map[string]any) (any, error) {
		inst, err := instanceForUI(params)
		if err != nil {
			return nil, err
		}
		return svc.Add(ctx, inst, pluginsdk.Str(params["text"]))
	}
}

func uiUpdate(p *pluginsdk.Plugin, svc *Service) pluginsdk.RequestFunc {
	return func(ctx context.Context, params map[string]any) (any, error) {
		inst, err := instanceForUI(params)
		if err != nil {
			return nil, err
		}
		text, hasText := stringArg(params, "text")
		done, hasDone := boolArg(params, "done")
		if !hasText && !hasDone {
			return nil, fmt.Errorf("invalid_args: 至少提供 text 或 done 之一")
		}
		return svc.Update(ctx, inst, pluginsdk.Str(params["id"]), text, done)
	}
}

func uiDelete(p *pluginsdk.Plugin, svc *Service) pluginsdk.RequestFunc {
	return func(ctx context.Context, params map[string]any) (any, error) {
		inst, err := instanceForUI(params)
		if err != nil {
			return nil, err
		}
		return svc.Delete(ctx, inst, pluginsdk.Str(params["id"]))
	}
}

func uiClearDone(p *pluginsdk.Plugin, svc *Service) pluginsdk.RequestFunc {
	return func(ctx context.Context, params map[string]any) (any, error) {
		inst, err := instanceForUI(params)
		if err != nil {
			return nil, err
		}
		return svc.ClearDone(ctx, inst)
	}
}

// ── 入参 / 实例解析 ──

// stringArg 区分「未提供」与「显式空串」（update 需要后者报 empty 而不是当作省略）。
func stringArg(args map[string]any, key string) (*string, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, false
	}
	s := pluginsdk.Str(v)
	return &s, true
}

// boolArg 区分「未提供」与「显式 false」。
func boolArg(args map[string]any, key string) (*bool, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, false
	}
	b := pluginsdk.Bool(v, false)
	return &b, true
}

// instanceForTool 取工具调用所属的项目实例（prjusr 按实例 work_dir 选库）。
// 无注入实例（后台 / 无窗口场景）→ 按 work_dir 解析主窗口实例。
func instanceForTool(ctx context.Context, p *pluginsdk.Plugin, cx pluginsdk.CallContext) (string, error) {
	if id := strings.TrimSpace(cx.InstanceID); id != "" {
		return id, nil
	}
	if wd := strings.TrimSpace(cx.WorkDir); wd != "" {
		if id, ok, err := p.ResolveMainInstance(ctx, wd); err == nil && ok {
			return id, nil
		}
	}
	return "", fmt.Errorf("missing_instance: 缺少项目实例（工具调用未注入 instance_id）")
}

// instanceForUI 取承载插件页的窗口实例（宿主把 `?instance_id=` 拼进 iframe URL）。
func instanceForUI(params map[string]any) (string, error) {
	id := strings.TrimSpace(pluginsdk.Str(params["instance_id"]))
	if id == "" {
		return "", fmt.Errorf("missing_instance: 缺少 instance_id（插件页应由宿主注入）")
	}
	return id, nil
}
