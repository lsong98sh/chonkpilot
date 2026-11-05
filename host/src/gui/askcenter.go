//go:build windows

package gui

// Ask 中心（独立待办窗口，2026-11-04）：每项目一个 `#ask` 窗口 + 宿主侧待办表。
//
// 设计（docs/ask-user/AskUser专题设计方案.md §4.1-§4.3 目标形态）：
//   - 窗口：`?work-dir=<wd>#ask`，原生标题栏，不绑定会话、不占对话窗口额度；
//     首次 `gui.window.open-ask` 建窗，之后幂等激活。
//   - 投递：归属窗口收到 ask 后调用 `gui.window.open-ask {ask}`；宿主把 ask 并入待办表，
//     已开窗 → 直推 `ask-center-add`（未就绪/未开 → Ask 中心挂载时 `gui.ask.list` 回填）。
//   - 作答：Ask 中心直接发既有 `ask-user-reply`（ask_id 全局唯一；server 按 ask_id 路由）。
//   - 聊一聊：`gui.chat.insert-text` 把问题引用注入源会话输入框（不发送）。
//
// 宿主是"哪些 ask 还在等"的运行时权威（内存表；不落库）——server 的 ask 等待登记仍是
// 作答路由的唯一权威，两者以 ask_id 关联；关窗不影响等待登记与 turn（设计 §6.1）。

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// 窗口放置常量（SetWindowPos）：SW_SHOW = 5；SWP_NOZORDER = 0x4（不改 Z 序）。
const (
	swShow      = uintptr(5)
	swpNoZOrder = 0x0004
)

// chatInsertTextTopic 是前端本地 UI 事件（不在 61 契约主题面：`chat-insert-text` 由 InputBox
// 订阅、Ask 中心/预览区等本地动作触发）。宿主跨窗口注入时直接用该稳定前端 type。
const chatInsertTextTopic = "chat-insert-text"

// askEntry 是一条待办（宿主侧视图）。raw = session-ask 原载荷（保留 question/options/... 全部字段，
// 不重新建模），workDir/receivedAt 由宿主补入列表与推送事件。
type askEntry struct {
	askID      string
	raw        json.RawMessage
	workDir    string
	receivedAt int64
}

// askIDOf 从 ask 载荷取 ask_id（缺失 = 非法载荷）。
func askIDOf(raw json.RawMessage) string {
	var p struct {
		AskID string `json:"ask_id"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	return p.AskID
}

// askEventPayload 把待办拼成下行对象：ask 原字段 + work_dir + received_at（ask-center-add /
// gui.ask.list 同形；前端按 payload.ask 读取问题内容）。
func askEventPayload(e askEntry) (json.RawMessage, bool) {
	var obj map[string]any
	if json.Unmarshal(e.raw, &obj) != nil {
		return nil, false
	}
	obj[msgkeys.FieldWorkDir] = e.workDir
	obj[msgkeys.FieldReceivedAt] = e.receivedAt
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, false
	}
	return b, true
}

// upsertAskLocked 写入/更新一条待办（ask_id 去重；保持首次到达顺序）。
func (r *windowRegistry) upsertAskLocked(askID string, raw json.RawMessage, workDir string) {
	if askID == "" {
		return
	}
	if _, ok := r.askEntries[askID]; !ok {
		r.askOrder = append(r.askOrder, askID)
	}
	r.askEntries[askID] = askEntry{
		askID: askID, raw: append(json.RawMessage(nil), raw...),
		workDir: workDir, receivedAt: time.Now().UnixMilli(),
	}
}

// askWindowID 返回当前 Ask 中心窗口 id（未开 = 空串）。
func (r *windowRegistry) askWindowID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.askHost == nil {
		return ""
	}
	return r.askHost.windowID
}

// listAsks 返回本项目的待办快照（按到达顺序）。供 `gui.ask.list`。
func (r *windowRegistry) listAsks() []json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]json.RawMessage, 0, len(r.askOrder))
	for _, id := range r.askOrder {
		e, ok := r.askEntries[id]
		if !ok {
			continue
		}
		if b, ok2 := askEventPayload(e); ok2 {
			out = append(out, b)
		}
	}
	return out
}

// removeAsk 摘除一条待办（幂等）并通知 Ask 中心。返回是否命中。
func (r *windowRegistry) removeAsk(askID string) bool {
	if askID == "" {
		return false
	}
	r.mu.Lock()
	_, hit := r.askEntries[askID]
	if hit {
		delete(r.askEntries, askID)
		kept := r.askOrder[:0]
		for _, id := range r.askOrder {
			if id != askID {
				kept = append(kept, id)
			}
		}
		r.askOrder = kept
	}
	h := r.askHost
	r.mu.Unlock()
	if hit && h != nil {
		h.br.EmitFrontend(msgkeys.TopicAskCenterRemove, mustJSON(map[string]any{
			msgkeys.AskCenterRemoveEventAskId: askID,
		}))
	}
	return hit
}

// removeAsksByWorkDir 摘除某项目的全部待办（项目主窗口关闭时；待办随项目实例退出失效）。
func (r *windowRegistry) removeAsksByWorkDir(workDir string) {
	if workDir == "" {
		return
	}
	r.mu.Lock()
	var removed []string
	kept := r.askOrder[:0]
	for _, id := range r.askOrder {
		e, ok := r.askEntries[id]
		if ok && sameWorkDir(e.workDir, workDir) {
			delete(r.askEntries, id)
			removed = append(removed, id)
			continue
		}
		kept = append(kept, id)
	}
	r.askOrder = kept
	h := r.askHost
	r.mu.Unlock()
	if h != nil {
		for _, id := range removed {
			h.br.EmitFrontend(msgkeys.TopicAskCenterRemove, mustJSON(map[string]any{
				msgkeys.AskCenterRemoveEventAskId:   id,
				msgkeys.AskCenterRemoveEventReason: "project_closed",
			}))
		}
	}
}

// pushAsk 把一条待办推给已开的 Ask 中心窗口（窗口未就绪时事件可能丢失 —— 由 gui.ask.list
// 在挂载时回填，故不采用队列）。
func (r *windowRegistry) pushAsk(h *windowHost, askID string) {
	if h == nil || askID == "" {
		return
	}
	r.mu.Lock()
	e, ok := r.askEntries[askID]
	r.mu.Unlock()
	if !ok {
		return
	}
	b, ok2 := askEventPayload(e)
	if !ok2 {
		return
	}
	h.br.EmitFrontend(msgkeys.TopicAskCenterAdd, mustJSON(map[string]any{
		msgkeys.AskCenterAddEventAsk:        json.RawMessage(b),
		msgkeys.AskCenterAddEventWorkDir:    e.workDir,
		msgkeys.AskCenterAddEventReceivedAt: e.receivedAt,
	}))
}

// openAsk 打开/激活本项目唯一的 Ask 中心窗口，并把 ask 并入待办表。
// 返回 (window_id, activated, ok)。建窗同步（与 open-chat 同口径，见 registry.open 的说明）。
func (r *windowRegistry) openAsk(env *hostEnv, proj *projectCtx, br Bridge, ask json.RawMessage) (string, bool, bool) {
	askID := askIDOf(ask)
	if askID == "" {
		return "", false, false
	}
	workDir := env.workDir
	if proj != nil {
		workDir = proj.workDir
	}
	r.mu.Lock()
	if h := r.askHost; h != nil {
		r.upsertAskLocked(askID, ask, workDir)
		r.mu.Unlock()
		// 焦点策略（2026-11-05）：Ask 中心本来就是前景窗口时**不抢焦点**（用户正在看/填当前
		// 待办，新问题只入列）；否则打开/激活，保证后台提问可见。
		if !windowIsActive(h.hwnd) {
			activateWindow(h.hwnd)
		}
		r.pushAsk(h, askID)
		return h.windowID, true, true
	}
	// 单例：建窗期间持锁（并发 openAsk 会等待完成，避免双窗）。startWindow 不回调本表。
	windowID := env.nextWindowID()
	r.upsertAskLocked(askID, ask, workDir)
	main := r.main
	if proj != nil && proj.mainHost != nil {
		main = proj.mainHost
	}
	h, err := startWindow(env, windowSpec{
		role:      roleAsk,
		proj:      proj,
		windowID:  windowID,
		title:     askWindowTitle(),
		url:       askWindowURL(),
		frameless: false, // 原生标题栏（最大化/最小化/resize 由系统提供）
		width:     1100,
		height:    760,
		// 父子链（"谁开的指谁"）：Ask 中心实例是**子实例** → 不参与托盘顶层实例菜单；
		// server 的失效 ask 回执（转新轮）据此把新轮投回顶层/源会话窗口，而不是 Ask 中心。
		parentInstance: br.InstanceID(),
		onWired: func(h *windowHost) error {
			if s := env.testServer(); s != nil {
				s.RegisterChat(h)
				s.InjectConsoleCapture(h.chromium)
			}
			return nil
		},
	})
	if err != nil {
		r.mu.Unlock()
		slog.Error("ask center window create failed", "work_dir", workDir, "err", err)
		return "", false, false
	}
	r.askHost = h
	r.mu.Unlock()
	placeAskWindow(main, h)
	r.pushAsk(h, askID)
	return windowID, false, true
}

// removeAskWindow 是 Ask 中心窗口关闭收尾（窗口线程 finish 调用）：解除单例 + 广播关闭。
func (r *windowRegistry) removeAskWindow(env *hostEnv, h *windowHost) {
	r.mu.Lock()
	if r.askHost == h {
		r.askHost = nil
	}
	r.mu.Unlock()
	if s := env.testServer(); s != nil {
		s.UnregisterChat(h.windowID)
	}
	r.broadcast(h.windowID, msgkeys.TopicGuiWindowClosed, map[string]any{
		msgkeys.GuiWindowClosedEventWindowId:  h.windowID,
		msgkeys.GuiWindowClosedEventSessionId: "",
		msgkeys.GuiWindowClosedEventKind:      "ask",
	})
}

// insertText 把文本注入会话窗口输入框（Ask 中心「聊一聊」）：已有窗口 → 推前端本地事件；
// 未开 → 建对话窗口并以 URL `draft` 参数在挂载后注入；会话归属主窗口 → 注入主窗口。
// workDir 非空 → 路由到该项目窗口表（全局 Ask 中心跨项目）；项目未打开 → 失败（调用方提示）。
// 返回 (window_id, activated, ok)。
func (r *windowRegistry) insertText(env *hostEnv, proj *projectCtx, br Bridge, workDir, sessionID, dialogID, text, parentInstance string) (string, bool, bool) {
	if sessionID == "" || text == "" {
		return "", false, false
	}
	targetProj := proj
	if workDir != "" {
		if p := env.lookupProject(workDir); p != nil {
			targetProj = p
		} else {
			// 跨项目注入但目标项目未打开：明确失败（不把文本投到错误项目）。
			return "", false, false
		}
	}
	targetWins := r
	targetBridge := br
	if targetProj != nil {
		targetWins = targetProj.windows
		if targetProj.mainHost != nil {
			targetBridge = targetProj.mainHost.br
		}
	}
	payload := mustJSON(map[string]any{msgkeys.FieldText: text})
	// 运行态归属优先（与 open-chat 同一判据）：归属主窗口（id == ""）或某个已开对话窗口。
	if id, ok := targetWins.ownerRedirect(env, sessionID); ok {
		targetWins.mu.Lock()
		h := targetWins.main
		if id != "" {
			h = targetWins.byID[id]
		}
		targetWins.mu.Unlock()
		if h != nil {
			if h.windowID != "" && !windowIsActive(h.hwnd) {
				activateWindow(h.hwnd)
			}
			h.br.EmitFrontend(chatInsertTextTopic, payload)
			return id, true, true
		}
	}
	targetWins.mu.Lock()
	h := targetWins.byID[targetWins.bySession[sessionID]]
	targetWins.mu.Unlock()
	if h != nil {
		activateWindow(h.hwnd)
		h.br.EmitFrontend(chatInsertTextTopic, payload)
		return h.windowID, true, true
	}
	return targetWins.open(env, targetProj, targetBridge, sessionID, dialogID, parentInstance, text)
}

// askWindowURL 是 Ask 中心窗口的加载 URL：全局窗口（2026-11-05 起跨项目），只带 `#ask` 视图。
func askWindowURL() string {
	return appOrigin + "/#ask"
}

// askWindowTitle 是全局 Ask 中心窗口标题（原生标题栏，2026-11-05 起不绑定项目）。
func askWindowTitle() string {
	return "待办"
}

// placeAskWindow 把 Ask 中心窗口放到主窗口右侧并夹取到工作区（不持久化几何）。
func placeAskWindow(main *windowHost, h *windowHost) {
	if h == nil {
		return
	}
	const w, hgt, gap = 1100, 760, 20
	x, y := 0, 0
	if main != nil {
		var rc RECT
		if r, _, _ := procGetWindowRect.Call(main.hwnd, uintptr(unsafe.Pointer(&rc))); r != 0 {
			hmon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), 0)
			if wa, ok := monitorWorkArea(hmon); ok {
				// 主窗右侧放不下 → 与主窗左对齐；再夹取到工作区内。
				x = int(rc.Right) + gap
				if x+w > int(wa.Right) {
					x = int(rc.Left)
				}
				y = int(rc.Top)
				if x+w > int(wa.Right) {
					x = int(wa.Right) - w
				}
				if y+hgt > int(wa.Bottom) {
					y = int(wa.Bottom) - hgt
				}
				if x < int(wa.Left) {
					x = int(wa.Left)
				}
				if y < int(wa.Top) {
					y = int(wa.Top)
				}
			}
		}
	}
	showWindow(h.hwnd, swShow)
	_, _, _ = procSetWindowPos.Call(h.hwnd, 0, uintptr(x), uintptr(y), w, hgt, swpNoZOrder)
}

// startAskCenterBus 订阅 server 的 Ask 中心推送，保持宿主进程级缓存与后端权威一致。
// --no-server / 无总线 → 不启用（本地注入的 ask 仍经 gui.window.open-ask 入缓存）。
func (e *hostEnv) startAskCenterBus() {
	if e == nil || e.bus == nil || e.windows == nil {
		return
	}
	_, err := e.bus.On(msgkeys.TopicAskCenterAdd, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var p struct {
			Ask        json.RawMessage `json:"ask"`
			WorkDir    string          `json:"work_dir"`
			ReceivedAt int64           `json:"received_at"`
		}
		if json.Unmarshal(v.Payload, &p) != nil {
			return nil
		}
		askID := askIDOf(p.Ask)
		if askID == "" {
			return nil
		}
		e.windows.mu.Lock()
		e.windows.upsertAskLocked(askID, p.Ask, p.WorkDir)
		e.windows.mu.Unlock()
		return nil
	})
	if err != nil {
		slog.Error("ask center cache subscribe(add) failed", "err", err)
	}
	_, err = e.bus.On(msgkeys.TopicAskCenterRemove, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var p struct {
			AskID string `json:"ask_id"`
		}
		if json.Unmarshal(v.Payload, &p) != nil || p.AskID == "" {
			return nil
		}
		e.windows.removeAsk(p.AskID)
		return nil
	})
	if err != nil {
		slog.Error("ask center cache subscribe(remove) failed", "err", err)
	}
}

// mustJSON 序列化固定结构（宿主内部事件；失败返回 "{}"）。
func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// sameWorkDir 比较两个工作目录（Windows 大小写不敏感；路径归一后比较）。
func sameWorkDir(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}
