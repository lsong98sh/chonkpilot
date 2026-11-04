package gui

// 项目级窗口动作的**对外口子**（SANDBOX-WRITE-1 P5 步骤 2 / 41 G-100）。
//
// 背景：PM（主仓 `workspace.Manager`）的门面 `CreateWindow / Hide / Close` 需要落到
// 既有窗口实现上；而 PM 在**主仓**、窗口句柄在**框架**，依赖方向不允许框架 import PM，
// 也不允许 PM 直接拿窗口句柄（§7.4：无 GUI 形态要能跑）。故由框架导出下列**薄动作**，
// 主仓 `gui/host` 的 ProjectOps 实现调用它们（与 `gui.window.open-chat` / 托盘同一实现，
// 不新增第二套开窗逻辑）。
//
// 注意：**不改**任何窗口行为/消息面 —— 这里只是把既有内部函数暴露给装配层。

// HideProject 隐藏项目主窗口（不关闭实例、不发 `instance-exit` / `workdir-closed`）。
// 未打开 → false。
func (e *Env) HideProject(workDir string) bool {
	p := e.lookupProject(workDir)
	if p == nil || p.mainHost == nil {
		return false
	}
	p.mainHost.hide()
	return true
}

// CloseProject 关闭项目主窗口：连带关闭本项目全部对话窗口并移除项目上下文
// （主窗口 `finish` → `instance-exit` → `workdir-closed`）。未打开 → false。
func (e *Env) CloseProject(workDir string) bool {
	p := e.lookupProject(workDir)
	if p == nil || p.mainHost == nil {
		return false
	}
	p.windows.destroyMain()
	return true
}

// OpenChatWindow 打开/激活项目下的对话窗口（与 `gui.window.open-chat` 同一实现：
// 归属重定向 → 同 session 幂等 → 上限 → 建窗）。dialogID 可选（G-105）：非空时窗口 URL
// 携带 `dialog-id`，前端直连该 dialog；空 = 行为不变。返回 (window_id, activated, ok)。
func (e *Env) OpenChatWindow(workDir, sessionID, dialogID, parentInstance string) (string, bool, bool) {
	p := e.lookupProject(workDir)
	if p == nil {
		return "", false, false
	}
	var br Bridge
	if p.mainHost != nil {
		br = p.mainHost.br
	}
	return p.windows.open(e, p, br, sessionID, dialogID, parentInstance)
}

// ProjectBridge 返回项目主窗口的桥（只读数据面用；未打开 → nil）。
func (e *Env) ProjectBridge(workDir string) Bridge {
	p := e.lookupProject(workDir)
	if p == nil || p.mainHost == nil {
		return nil
	}
	return p.mainHost.br
}
