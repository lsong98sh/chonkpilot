//go:build windows

// chonkpilot-desktop（桌面单体，产物 `chonkpilot.exe`）：webview2 宿主外壳。
//
// 本壳只做两件事 —— **嵌入前端 dist**（embed 落点 = `src/desktop/frontend/dist`，由
// build-desktop.ps1 投放）与**声明形态** `gui.FormDesktop`；单体装配宿主（窗口/桥/内嵌
// server→persist→filesys/gateway/插件装配）**唯一一份**在 `chonkpilot-gui/host`
// （`src/lib/gui/host`，方案 B：零重复）。
package main

import (
	"embed"
	"errors"
	"io/fs"
	"os"

	"github.com/chonkpilot/chonkpilot-gui/host"
	"github.com/lsong98sh/chonkpilot-framework/host/gui"
	"github.com/lsong98sh/chonkpilot-framework/host/singleinstance"
)

//go:embed all:frontend/dist
var distFS embed.FS

func main() {
	// TOPO-1 §2.22.6（2026-11-28 修订）：启动第一件事 = **整机级**实例 UDS 独占 listen 判单例。
	// 作用域 = `%ProgramData%\chonkpilot\ipc`（不随 Windows 用户 / HOME / 数据根 / --work-dir 变化）：
	// usr 库与工作区都是单进程形态，任何第二次启动（包括测试实例）都必须先退出既有进程；
	// 需要多实例的测试显式设置 `CHONKPILOT_INSTANCE_DIR`（仅测试隔离）。
	// 第二实例经 `CmdActivate{work_dir}` 交给既有进程打开/前置项目后退出。
	inst, err := singleinstance.AcquireGlobal()
	switch {
	case errors.Is(err, singleinstance.ErrAlreadyRunning):
		// 已有实例：不弹框 —— 让它按本次启动解析出的 work_dir 精确前置，未开则新开 webview 窗口。
		serr := singleinstance.SendGlobal(singleinstance.Command{
			Cmd:     singleinstance.CmdActivate,
			WorkDir: host.DesktopWorkDir(),
		})
		if serr != nil {
			// 交付失败（既有实例刚退出等）→ 退化为旧提示，避免「双击没反应」。
			gui.NativeAlert("ChonkPilot", "已有实例在运行，激活失败："+serr.Error())
		}
		os.Exit(0)
	case err != nil:
		gui.NativeAlert("ChonkPilot", err.Error())
		os.Exit(1)
	}
	defer func() { _ = inst.Close() }()

	// 既有实例收到的激活命令 → 交给装配宿主（项目窗口就绪后消费）；只保留最新一条。
	activations := make(chan singleinstance.Command, 1)
	inst.SetHandler(func(cmd singleinstance.Command) {
		select {
		case activations <- cmd:
		default:
			select {
			case <-activations:
			default:
			}
			select {
			case activations <- cmd:
			default:
			}
		}
	})

	host.Main(distFS, gui.Options{Form: gui.FormDesktop}, activations)
}

// 编译期断言：embed 产物满足宿主入口要求的文件系统形态（fs.FS）。
var _ fs.FS = distFS
