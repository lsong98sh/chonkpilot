//go:build windows

package gui

import (
	"context"

	mq "github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// Bridge 是一个窗口的 MQ 桥**端口**（framework 侧声明、业务宿主实现）。
//
// 依赖反置的理由（TOPO-1 §2.22）：窗口层（本包）提供 frameless move/resize、多窗口工厂、
// 测试通道等**机制**；而真正的桥实现（`chonkpilot-gui/bridge`）依赖业务数据面
// （`chonkpilot-data` / `persist`，含 `data-*` 应答、会话/任务状态读取）→ 必须留在业务仓。
// 故本包只声明它**用到**的方法，由 `gui/host` 装配时经 [SetBridgeFactory] 注入具体实现。
type Bridge interface {
	// ── 生命周期 ────────────────────────────────────────────────────────
	Start() error
	CloseInstance()
	InstanceID() string
	SetHWND(h uintptr)
	// ── 窗口 → 桥 的注入面（窗口线程建窗时一次性设置）────────────────────
	SetLogDir(dir string)
	SetPrjUsrRoot(dir string)
	SetProjectOpener(fn func(dir string) error)
	SetDataOffline(v bool)
	SetDevToolsOpener(fn func())
	SetWindowResizer(fn func(uintptr))
	// SetWindowPlacementSource 注入「读宿主窗口当前放置信息」能力（窗口几何落盘权威校正用，
	// 2026-11-04）：返回 GetWindowPlacement.NormalPosition（最大化/最小化前的还原边界，物理 px）
	// 与是否最大化；ok=false = 读取失败（调用方回落前端上报值）。
	SetWindowPlacementSource(fn func() (x, y, w, h int, maximized, ok bool))
	SetInstanceExitSuppressed(v bool)
	SetNoInstance()
	SetParentInstance(id string)
	SetSessionID(id string)
	// ── 消息面 ──────────────────────────────────────────────────────────
	EmitFrontend(typ, payloadJSON string)
	PublishEvent(typ, payloadJSON string) (result any, errs []error)
	WaitForEvent(ctx context.Context, typ string) (map[string]any, error)
	// SetEventSink 注入**前端事件出口**（S3，2026-11-27）：非 nil 时优先于 WebView Eval 派发；
	// 返回 false（无 WS 客户端）→ 回落 Eval。窗口关闭 / 切换时传 nil 复位。
	SetEventSink(fn func(typ, payloadJSON, src string) bool)
	// ── 只读业务视图（主窗口接线 / 运行态归属判定用）──────────────────────
	PrjConfigList() map[string]any
	SessionKind(sessionID string) string
	SessionDialogID(sessionID string) string
	InboxHasPending(sessionID, dialogID string) bool
	TaskActive(sessionID, dialogID string) bool
}

// BridgeFactory 建一个窗口桥（每窗口一份）。eval 把脚本派发到**本窗口** WebView。
type BridgeFactory func(instanceID, workDir, dataDir string, eval func(script string), bus mq.Bus) Bridge

// bridgeFactory 由业务宿主注入（见 SetBridgeFactory）；nil = 未接线 → 建窗明确失败。
var bridgeFactory BridgeFactory

// SetBridgeFactory 注入窗口桥工厂（`gui/host` 装配期调用，先于任何建窗）。
func SetBridgeFactory(f BridgeFactory) { bridgeFactory = f }
