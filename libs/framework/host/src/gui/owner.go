//go:build windows

package gui

// 运行态归属镜像（SCOPE-1 强制不变式，2026-10-28）：**同一 dialog 不得在两个窗口打开**。
//
// 判据 = **运行态归属**，**不是「显示」**（视图不参与：session 与 view 没有必然联系 —— 不显示、
// 没有 view 也可以有活动 session；view 只是订阅某个 session 的内容）。归属只由运行态决定：
//
//	owner = 该 session 在某个窗口实例上**有活动运行态**（turn 未结束 / inbox 有 pending /
//	        有 async task）；三者皆无 = 无主。
//
// 本文件只做「谁在跑」的**镜像**（不进 `windowRegistry.byID`、不参与列表/广播/`--test-port`
// 路由；主窗口照常纳入，见 24 §4.3 订正）：
//
//	产生   = 既有事件 `session-turn-start{instance_id, session, turn}`（受理 llm-start / 子轮次）
//	释放①  = 窗口关闭 → 整窗释放（windowHost.finish → forgetOwnersOfInstance）
//	释放②  = 空闲自动结束 → 只释放该 dialog：收到 `session-complete` 后按**既有只读数据面**
//	         `data-inbox-list{status:pending}` + `data-tasktree-list` 复核（取不到 → 按「无活动」
//	         处理，宁放不挡），并核对「镜像里的 turn == 完成的 turn」（新一轮已起 → 不释放）。
//
// 消费点 = `windowRegistry.open`（`gui.window.open-chat`）：目标 session 有活动 owner → **激活该
// 窗口**并返回其 `window_id`（主窗口 = 空串，与 `--test-port` 既有约定一致），不新建窗口；
// 无主 → 维持既有行为。**消息面零变更**（复用既有事件与既有只读数据面，不新增主题/字段）。

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// ownerRec 是某 session 的运行态归属（实例 + 产生归属的那一轮）。
// turn 用于区分「同一 session 的连续两轮」：上一轮 session-complete 的异步复核不得清掉
// 新一轮（turn-start 已重占）的归属。
type ownerRec struct {
	instance string
	turn     string
}

// OwnerStore 是运行态归属的**存储单源**（SANDBOX-WRITE-1 P5 / 41 G-101）。
//
// 依赖方向：framework **不得** import 主仓 `workspace`，故反转 —— 由 PM
// （`workspace.Manager`）实现本接口并在装配期经 [Env.SetOwnerStore] 注入；
// 注入后本包的归属读写全部委托它（不再自持副本）。nil = 回落内置 map（测试 / 无 PM 形态）。
type OwnerStore interface {
	OwnerOf(sessionID string) (instanceID, turn string, ok bool)
	SetOwner(sessionID, instanceID, turn string)
	ClearOwnerIf(sessionID, instanceID, turn string)
	ForgetInstance(instanceID string)
}

// SetOwnerStore 注入归属存储（装配期一次；nil = 回落内置 map）。
func (e *Env) SetOwnerStore(s OwnerStore) {
	e.ownerMu.Lock()
	e.ownerStore = s
	e.ownerMu.Unlock()
}

// startOwnerTracking 订阅既有事件维护归属镜像（进程级一次；`e.bus` 为空 = 不启用）。
// 不改动事件本身：只读 payload 的 instance_id / session / turn。
func (e *hostEnv) startOwnerTracking() {
	if e.bus == nil || e.ownerTracked {
		return
	}
	e.ownerTracked = true
	sub, err := e.bus.On(msgkeys.TopicSessionTurnStart, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m struct {
			InstanceID string `json:"instance_id"`
			Session    string `json:"session"`
			Turn       string `json:"turn"`
		}
		if json.Unmarshal(v.Payload, &m) != nil || m.InstanceID == "" || m.Session == "" {
			return nil
		}
		e.setOwner(m.Session, m.InstanceID, m.Turn)
		return nil
	})
	if err != nil {
		e.ownerTracked = false
		slog.Warn("owner tracking: subscribe turn-start failed", "err", err)
		return
	}
	subDone, err := e.bus.On(msgkeys.TopicSessionComplete, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m struct {
			InstanceID string `json:"instance_id"`
			Session    string `json:"session"`
			Turn       string `json:"turn"`
		}
		if json.Unmarshal(v.Payload, &m) != nil || m.InstanceID == "" || m.Session == "" {
			return nil
		}
		// 空闲复核要经既有只读数据面（inbox / 任务树）两次往返 → 放后台，不阻塞事件派发线程。
		go func(session, instance, turn string) {
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("owner tracking: release check panic", "session", session, "err", rec)
				}
			}()
			e.releaseIfIdle(session, instance, turn)
		}(m.Session, m.InstanceID, m.Turn)
		return nil
	})
	if err != nil {
		slog.Warn("owner tracking: subscribe session-complete failed", "err", err)
		_ = sub.Unsubscribe()
		e.ownerTracked = false
		return
	}
	e.ownerMu.Lock()
	e.ownerSubs = []mq.Sub{sub, subDone}
	e.ownerMu.Unlock()
}

// stopOwnerTracking 退订（进程收尾；幂等）。
func (e *hostEnv) stopOwnerTracking() {
	e.ownerMu.Lock()
	subs := e.ownerSubs
	e.ownerSubs = nil
	e.ownerTracked = false
	e.ownerMu.Unlock()
	for _, s := range subs {
		_ = s.Unsubscribe()
	}
}

// ownerStoreOf 取注入的归属存储（nil = 未注入 → 用内置 map）。
func (e *hostEnv) ownerStoreOf() OwnerStore {
	e.ownerMu.Lock()
	s := e.ownerStore
	e.ownerMu.Unlock()
	return s
}

// ownerOf 返回该 session 的归属镜像（无 → false）。
func (e *hostEnv) ownerOf(sessionID string) (ownerRec, bool) {
	if sessionID == "" {
		return ownerRec{}, false
	}
	if s := e.ownerStoreOf(); s != nil {
		inst, turn, ok := s.OwnerOf(sessionID)
		return ownerRec{instance: inst, turn: turn}, ok
	}
	e.ownerMu.Lock()
	defer e.ownerMu.Unlock()
	rec, ok := e.owners[sessionID]
	return rec, ok
}

// ownerInstance 返回该 session 归属的实例 id（无主 → 空串）。
func (e *hostEnv) ownerInstance(sessionID string) string {
	rec, ok := e.ownerOf(sessionID)
	if !ok {
		return ""
	}
	return rec.instance
}

// setOwner 登记归属（turn-start；同一 session 的更新轮次覆盖旧轮次）。
func (e *hostEnv) setOwner(sessionID, instanceID, turnID string) {
	if sessionID == "" || instanceID == "" {
		return
	}
	if s := e.ownerStoreOf(); s != nil {
		s.SetOwner(sessionID, instanceID, turnID)
		return
	}
	e.ownerMu.Lock()
	if e.owners == nil {
		e.owners = map[string]ownerRec{}
	}
	e.owners[sessionID] = ownerRec{instance: instanceID, turn: turnID}
	e.ownerMu.Unlock()
}

// clearOwnerIf 仅当镜像仍是「该实例 + 该轮」时清空（并发换代 / 已释放 → 无操作）。
func (e *hostEnv) clearOwnerIf(sessionID, instanceID, turnID string) {
	if s := e.ownerStoreOf(); s != nil {
		s.ClearOwnerIf(sessionID, instanceID, turnID)
		return
	}
	e.ownerMu.Lock()
	rec, ok := e.owners[sessionID]
	if ok && rec.instance == instanceID && rec.turn == turnID {
		delete(e.owners, sessionID)
	}
	e.ownerMu.Unlock()
}

// forgetOwnersOfInstance 整窗释放（窗口关闭 / instance-exit）：清空该实例名下全部归属。
func (e *hostEnv) forgetOwnersOfInstance(instanceID string) {
	if instanceID == "" {
		return
	}
	if s := e.ownerStoreOf(); s != nil {
		s.ForgetInstance(instanceID)
		return
	}
	e.ownerMu.Lock()
	for session, rec := range e.owners {
		if rec.instance == instanceID {
			delete(e.owners, session)
		}
	}
	e.ownerMu.Unlock()
}

// releaseIfIdle 空闲自动结束的复核（只在**该 dialog** 上释放）：
// 归属未变（同实例同轮）+ inbox 无 pending + 任务树无非终态节点 → 清空。任一不满足 / 复核取不到
// 实例绑定的窗口 → 保留（取不到窗口时按「无活动」处理，宁放不挡）。
func (e *hostEnv) releaseIfIdle(sessionID, instanceID, turnID string) {
	rec, ok := e.ownerOf(sessionID)
	if !ok || rec.instance != instanceID || rec.turn != turnID {
		return
	}
	h := e.findWindowByInstance(instanceID)
	if h == nil || h.br == nil {
		e.clearOwnerIf(sessionID, instanceID, turnID)
		return
	}
	dlg := h.br.SessionDialogID(sessionID)
	if h.br.InboxHasPending(sessionID, dlg) || h.br.TaskActive(sessionID, dlg) {
		return
	}
	e.clearOwnerIf(sessionID, instanceID, turnID)
}

// findWindowByInstance 按实例 id 找窗口句柄：先本项目/进程级小窗口表，再各项目表
// （归属判定跨项目也要认得出「谁在跑」）；找不到 → nil。
func (e *hostEnv) findWindowByInstance(instanceID string) *windowHost {
	if instanceID == "" {
		return nil
	}
	if e.windows != nil {
		if h := e.windows.findByInstance(instanceID); h != nil {
			return h
		}
	}
	for _, p := range e.projectsSnapshot() {
		if h := p.windows.findByInstance(instanceID); h != nil {
			return h
		}
	}
	return nil
}

// ownerRedirect 是 `gui.window.open-chat` 的归属分支：目标 session 有**活动** owner 且该窗口仍在
// → 激活它并返回 (该窗口 window_id, true)（主窗口 window_id = 空串）；无归属 / 归属窗口已不存在
// → ("", false) 由调用方维持既有行为（bySession 幂等 / 上限 / 建窗）。
func (r *windowRegistry) ownerRedirect(env *hostEnv, sessionID string) (string, bool) {
	if env == nil || sessionID == "" {
		return "", false
	}
	owner := env.ownerInstance(sessionID)
	if owner == "" {
		return "", false
	}
	h := r.findByInstance(owner)
	if h == nil {
		// 归属窗口不在本表（主窗口已关 / 跨项目）→ 全局找一次；仍找不到 → 视为无归属。
		h = env.findWindowByInstance(owner)
	}
	if h == nil {
		return "", false
	}
	activateWindow(h.hwnd)
	return h.windowID, true
}
