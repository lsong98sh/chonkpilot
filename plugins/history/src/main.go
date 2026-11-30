// chonkpilot-history —— 文件历史插件（**进程外 exe 形态**，2026-10-24 从宿主编译期内嵌改为外挂）。
//
// 业务实现 **逐字复用** `github.com/chonkpilot/chonkpilot-plugin-history`（原 server 内嵌包）：
// 独立 ref 的检查点链（`commit-tree` + `update-ref refs/chonkpilot/<slug>`、临时 index 在
// `<workdir>/.chonkpilot/history/index`）、四个触发点（gateway 前置打点钩子 / session-complete
// 轮末补点 / filesys.changed 置脏 / instance-register 建 workState）、`history_*` 四个工具的
// 名称与 schema、`history.status` 回写、熔断（fuseThreshold）与 git 缺失降级（摘工具）
// **全部不变** —— 本 main 只做「通道适配」（见 bridgebus）。
//
// 工具面（2026-11-27，S5）：4 个 history_* 工具经**本进程内嵌 MCP server** 暴露
// （manifest `mcp.mode=http`，与 file/session 等插件同一路径），不再直连 gateway
// `tools/register`（D4：注册唯一入口 = MCP）。manifest 声明 `mcp.pre_hook_subject`，
// 随 plugin.mcp.register 上报；gateway 在执行**任意**工具前向该主题发一次同步请求，
// 本进程经 `plugin.tool.bind` 绑定该主题（见 pluginsdk.BindSubject）→ bridgebus 派发 →
// 打点成功写回结果、失败返回 error → gateway **拒绝该次工具调用**（与改造前等价）。
// 超时口径：gateway PreHookTimeout（缺省 10min）决定拒绝时刻；插件桥单次调用兜底 11min。
//
// 「注册 ≠ hot」：manifest `hot_tools` 为空 → 默认不下发给 LLM；发现走 mcp_find /
// mcp_match / mcp_load（覆盖非 hot），用户可在工具配置页用 usr `tool_hot` 打开常驻下发。
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	history "github.com/chonkpilot/chonkpilot-plugin-history"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bridgebus"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	plugin "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/hook"
	"github.com/lsong98sh/chonkpilot-plugin-framework/sdk"
)

// embeddedManifest 是插件 manifest（构建期嵌入 exe，随 `plugin.hello` 上报；宿主不再读盘）。
//
//go:embed manifest.json
var embeddedManifest []byte

func main() {
	p, err := pluginsdk.New(pluginsdk.Options{
		Timeout:  120 * time.Second,
		Manifest: embeddedManifest,
		Features: map[string]any{"mq": true, "mcp": "http"},
		// 工具面动态暴露（2026-11-29）：history_* 默认**不登记**；仅当有实例
		// `history.enabled=true` 且其 workdir 是 git 仓库时才登记 MCP（4 工具热注册），
		// 条件不再满足即注销 → 工具从工具面消失（契约「默认关闭/开启后热注册/非 git 摘除」）。
		MCPDeferred: true,
	})
	if err != nil {
		slog.Error("history: 连接插件桥失败", "err", err)
		os.Exit(1)
	}
	defer p.Close()

	local, err := mq.New(mq.Options{})
	if err != nil {
		slog.Error("history: 建本地派发总线失败", "err", err)
		os.Exit(1)
	}
	bus := bridgebus.New(local, bridgebus.Options{
		Read:  p.DataRead,
		Write: p.DataWrite,
		Call:  p.Call,
		Subscribe: func(pattern string, fn func(ctx context.Context, topic string, payload []byte)) {
			p.Subscribe(pattern, fn)
		},
		Bind: func(subject string, fn func(ctx context.Context, payload json.RawMessage) (any, error)) error {
			return p.BindSubject(subject, fn)
		},
	})
	defer bus.Close()

	logf := func(format string, args ...any) { p.Logger().Info(fmt.Sprintf(format, args...)) }

	plug := history.New()
	// 工具面可见性 → MCP 登记/注销：插件在实例/门控变化时回调（值变化才触发），
	// 工具面可见性 → MCP 登记/注销：回调只**记录期望值**（不阻塞总线分发），
	// 单一 worker 串行收敛到最新值（避免多次快速切换时 Start/Stop 乱序：独立 goroutine 无法保证
	// 到达顺序，false 的 Stop 可能先于 true 的 Start 执行 → 最终错误地暴露工具面）。
	var (
		visMu             sync.Mutex
		visWanted         bool
		visWake           = make(chan struct{}, 1)
		visCtx, visCancel = context.WithCancel(context.Background())
	)
	defer visCancel()
	wake := func() {
		select {
		case visWake <- struct{}{}:
		default: // 已有待处理唤醒（worker 会重读最新期望值）
		}
	}
	plug.SetToolsVisibilityHook(func(visible bool) {
		visMu.Lock()
		visWanted = visible
		visMu.Unlock()
		wake()
	})
	go func() {
		for {
			select {
			case <-visCtx.Done():
				return
			case <-visWake:
			}
			for {
				visMu.Lock()
				want := visWanted
				visMu.Unlock()
				ctx, cancel := context.WithTimeout(visCtx, 30*time.Second)
				if want {
					if err := p.StartMCP(ctx); err != nil {
						logf("history: 工具面开启失败（mcp.register）：%v", err)
					}
				} else {
					p.StopMCP(ctx)
				}
				cancel()
				visMu.Lock()
				changed := visWanted != want
				visMu.Unlock()
				if !changed {
					break
				}
			}
		}
	}()
	// git 不存在 → Start 返回 nil（功能禁用；工具面按可见性不登记）。
	if err := plug.Start(plugin.Deps{Bus: bus, Logf: logf, LogfWD: p.Logf}); err != nil {
		slog.Error("history: 启动失败", "err", err)
		os.Exit(1)
	}
	defer plug.Stop()

	// MCP 工具面：4 个 history_* 工具（schema 单源 = history.ToolSpecs）。
	// 工具结果文本原样下发；isError → MCP error（gateway 透传 isError，LLM 可读原因）。
	for _, spec := range history.ToolSpecs() {
		spec := spec
		p.Tool(spec.Name, spec.Description, spec.Schema(), func(_ context.Context, args map[string]any, cx pluginsdk.CallContext) (any, error) {
			text, isErr := plug.CallTool(cx.InstanceID, cx.Session, cx.TopSession, cx.WorkDir, spec.Name, args)
			if isErr {
				return nil, errors.New(text)
			}
			return pluginsdk.Text(text), nil
		})
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := p.Run(ctx); err != nil && ctx.Err() == nil {
		slog.Error("history: 运行结束", "err", err)
	}
}
