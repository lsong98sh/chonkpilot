// session / turn / message 三域门面实现（`chonkpilot-data/facade` 的 SessionAPI / TurnAPI /
// MessageAPI）：会话 CRUD 与查询 + 轮次 + 消息（= `data-session-*` 全量 promise 面）。
//
// 位置（23-工程与部署拓扑 §7「门面 = 翻译层」）：本文件是**实现侧**——把「域名 + 领域标识」
// 翻译成 prjusr 库的表访问（sessions / turns / messages），再落到既有视图与消息 helper。
//
// 阶段 4「internal 下沉」：本文件由 `chonkpilot-data/persist` 整体下移（逻辑逐字未改；
// 视图/消息 helper 取自 internal/kernel，M 表落库键取自 kernel.NewMessageKey）。
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/facade"
	"github.com/chonkpilot/chonkpilot-data/facade/wire"
	"github.com/chonkpilot/chonkpilot-data/internal/kernel"
	"github.com/chonkpilot/chonkpilot-data/internal/sessionstore"
	"github.com/chonkpilot/chonkpilot-data/internal/snapshot"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// 编译期断言：实现完整 session / turn / message 三域门面面（缺方法即编译不过）。
var (
	_ facade.SessionAPI = (*Service)(nil)
	_ facade.TurnAPI    = (*Service)(nil)
	_ facade.MessageAPI = (*Service)(nil)
)

// emitSessionNew 广播会话创建事件 session-new（会话行首次落库成功后发；幂等由 SessionEnsure
// 的存在性检查保证）。payload = {instance_id, session_id, dialog_id[, parent_session_id]}
// （snake_case，61-消息一览 §命名约定）。
func (s *Service) emitSessionNew(sessionID, parentSessionID, instanceID, dialogID string, scopes ...facade.Scope) {
	if s == nil || s.Bus == nil || sessionID == "" {
		return // 无总线（测试/无订阅场景）：静默跳过
	}
	payload := map[string]any{"instance_id": instanceID, "session_id": sessionID}
	if dialogID != "" {
		payload["dialog_id"] = dialogID
	}
	if parentSessionID != "" {
		payload["parent_session_id"] = parentSessionID
	}
	if len(scopes) > 0 && scopes[0].WorkDir != "" {
		payload["work_dir"] = scopes[0].WorkDir
		if scopes[0].DataDir != "" {
			payload["data_dir"] = scopes[0].DataDir
		}
	}
	b, _ := json.Marshal(payload)
	_ = s.Bus.Publish(msgkeys.TopicSessionNew, b)
}

// emitSessionTitleChanged 广播会话标题变更事件 data-session-title-changed（61 §3.2）：由
// SessionTitle 在写库**成功后**发出。payload = {session_id, title}，**不带 instance_id**
// —— 61 §3.2 明载「不带 instance_id → 全局」：每个窗口的桥各自转发 → **所有窗口都收到**
// （含**另一 instance 的对话窗口**，即本主题的用途；发起窗口重复应用幂等）。用途 = 主窗侧
// 改会话标题 → 已开对话窗口标题跟随（G-48 ⑦ / #12）；与 data-<domain>-refresh 家族的区别
// 正在于此（后者带 instance_id → 只到来源窗口）。
func (s *Service) emitSessionTitleChanged(sessionID, title, dialogID string) {
	if s == nil || s.Bus == nil || sessionID == "" {
		return // 无总线（测试/无订阅场景）或空会话 id：无接收方/无内容，静默跳过
	}
	payload := map[string]any{"session_id": sessionID, "title": title}
	if dialogID != "" {
		payload["dialog_id"] = dialogID
	}
	b, _ := json.Marshal(payload)
	_ = s.Bus.Publish(msgkeys.TopicDataSessionTitleChanged, b)
}

// ── session 域 ────────────────────────────────────────────────────

// SessionList 读顶层会话列表（每对话一行，ID = 主会话 id；按最近活动降序）。
//
// 一树一库：列表由 prjusr `dialogs` 目录派生（不为每个对话开库）。
// G-99：crontab 顶层对话缺省排除；插件配置 `plugins.crontab.show-in-session-list=true` 时一并返回。
func (s *Service) SessionList(req facade.SessionListRequest) (facade.SessionListResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionListResponse{}, err
	}
	list, err := s.sessionListDialogs(prj, s.showCrontabInSessionList(), req.IncludeArchived)
	if err != nil {
		return facade.SessionListResponse{}, err
	}
	return facade.SessionListResponse{List: list}, nil
}

// SessionGet 读单个会话详情（不存在 → Found=false，不是错误）。
func (s *Service) SessionGet(req facade.SessionGetRequest) (facade.SessionGetResponse, error) {
	if req.SessionID == "" {
		return facade.SessionGetResponse{}, errors.New("session: id required")
	}
	if req.DialogID == "" {
		return facade.SessionGetResponse{}, kernel.ErrDialogRequired
	}
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionGetResponse{}, err
	}
	return s.sessionGetInDialog(prj, req)
}

// SessionLatest 读最近活动顶层会话 id（无 → 空串）。
func (s *Service) SessionLatest(req facade.SessionLatestRequest) (facade.SessionLatestResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionLatestResponse{}, err
	}
	sid, dlg := s.latestDialogSession(prj)
	return facade.SessionLatestResponse{SessionID: sid, DialogID: dlg}, nil
}

// SessionTitle 改会话标题（刷新更新时间）；写库**成功后**广播 data-session-title-changed
// （61 §3.2：不带 instance_id = 全局 → 已开的**对话窗口**标题跟随；失败不广播）。
func (s *Service) SessionTitle(req facade.SessionTitleRequest) (facade.SessionTitleResponse, error) {
	if req.SessionID == "" {
		return facade.SessionTitleResponse{}, errors.New("session: id required")
	}
	// INPUTVAL-1：标题 ≤128 字符、不含控制字符（空 = 未命名，允许）。
	if err := validateSessionTitle(req.Title); err != nil {
		return facade.SessionTitleResponse{}, err
	}
	if req.DialogID == "" {
		return facade.SessionTitleResponse{}, kernel.ErrDialogRequired
	}
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionTitleResponse{}, err
	}
	return s.sessionTitleInDialog(prj, req)
}

// SessionDelete 删会话及其轮次/消息（不存在 → OK=true 幂等）；若删的是活动会话则清活动态。
func (s *Service) SessionDelete(req facade.SessionDeleteRequest) (facade.SessionDeleteResponse, error) {
	if req.SessionID == "" {
		return facade.SessionDeleteResponse{}, errors.New("session: id required")
	}
	if req.DialogID == "" {
		return facade.SessionDeleteResponse{}, kernel.ErrDialogRequired
	}
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionDeleteResponse{}, err
	}
	return s.sessionDeleteInDialog(prj, req)
}

// SessionActiveSet 写「当前活动会话」（活动态单值存 prj config 表 active_session_id）。
func (s *Service) SessionActiveSet(req facade.SessionActiveSetRequest) (facade.SessionActiveSetResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionActiveSetResponse{}, err
	}
	if err := kernel.PrjConfigSetVal(prj, "active_session_id", req.SessionID); err != nil {
		return facade.SessionActiveSetResponse{}, err
	}
	// 打开/切到该会话 = 已读：清掉该对话的未读任务通知与 idle 未读水位（持久化，跨重启）。
	// 失败不阻断活动态写入（未读清理是附加语义）。
	_ = setActiveReadWatermarks(prj, req.SessionID, req.DialogID)
	return facade.SessionActiveSetResponse{OK: true}, nil
}

// SessionMetaSet 写会话归档/置顶标记（dialogs 目录行；nil = 不改该字段）。
//
// 归档/置顶只动目录副本的标记列，不动对话库正文；会话不存在 → 明确失败。
// 运行中会话的优雅结束由调用方（前端先 llm-cancel）负责，本方法不取消运行态。
func (s *Service) SessionMetaSet(req facade.SessionMetaSetRequest) (facade.SessionMetaSetResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionMetaSetResponse{}, err
	}
	r, ok, err := findNotifyDialog(prj, req.SessionID, req.DialogID)
	if err != nil {
		return facade.SessionMetaSetResponse{}, err
	}
	if !ok {
		return facade.SessionMetaSetResponse{}, errors.New("session: not found")
	}
	now := time.Now().UTC().Format(kernel.RFC3339FixedNano)
	var (
		archived, pinned bool
	)
	// 单事务读-改-写（A-09）：消息追加/轮次终态等并发写者不得被本写入的旧快照覆盖
	// （反之亦然）——只改归档/置顶列。
	updated, err := sessionstore.UpdateDialog(prj, r.DialogID, func(row *sessionstore.DialogRow) {
		if req.Archived != nil {
			if *req.Archived {
				row.ArchivedAt = now
			} else {
				row.ArchivedAt = ""
			}
		}
		if req.Pinned != nil {
			if *req.Pinned {
				row.PinnedAt = now
			} else {
				row.PinnedAt = ""
			}
		}
		archived, pinned = row.ArchivedAt != "", row.PinnedAt != ""
	})
	if err != nil {
		return facade.SessionMetaSetResponse{}, err
	}
	if !updated {
		return facade.SessionMetaSetResponse{}, errors.New("session: not found")
	}
	// 写成功后**全局**广播（不带 instance_id，口径同 data-session-title-changed）：
	// 归档/置顶可能来自本窗口菜单、另一窗口或 LLM 工具（workspace-action），所有窗口据此收敛。
	sid := r.MainSessionID
	if sid == "" {
		sid = req.SessionID
	}
	s.emitSessionMetaChanged(sid, r.DialogID, archived, pinned)
	return facade.SessionMetaSetResponse{OK: true}, nil
}

// emitSessionMetaChanged 广播会话归档/置顶变更（data-session-meta-changed，61 §3.2）：
// 不带 instance_id → 全局；每个窗口的桥各自转发（发起窗口重复应用幂等）。
func (s *Service) emitSessionMetaChanged(sessionID, dialogID string, archived, pinned bool) {
	if s == nil || s.Bus == nil || sessionID == "" {
		return
	}
	payload := map[string]any{
		"session_id": sessionID,
		"archived":   archived,
		"pinned":     pinned,
	}
	if dialogID != "" {
		payload["dialog_id"] = dialogID
	}
	b, _ := json.Marshal(payload)
	_ = s.Bus.Publish(msgkeys.TopicDataSessionMetaChanged, b)
}

// setActiveReadWatermarks 标记该对话的通知/idle 未读已读（同一行一次写入）。
func setActiveReadWatermarks(prj *data.DB, sessionID, dialogID string) error {
	r, ok, err := findNotifyDialog(prj, sessionID, dialogID)
	if err != nil || !ok {
		return err
	}
	now := time.Now().UTC().Format(kernel.RFC3339FixedNano)
	_, err = sessionstore.UpdateDialog(prj, r.DialogID, func(row *sessionstore.DialogRow) {
		row.NotifyReadAt = now
		row.IdleReadAt = now
	})
	return err
}

// SessionNotifyUnreadSet 写任务完成通知的未读水位（append-notice 置未读 / 激活会话置已读）。
func (s *Service) SessionNotifyUnreadSet(req facade.SessionNotifyUnreadSetRequest) (facade.SessionNotifyUnreadSetResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionNotifyUnreadSetResponse{}, err
	}
	found, err := setNotifyWatermark(prj, req.SessionID, req.DialogID, req.Unread)
	if err != nil {
		return facade.SessionNotifyUnreadSetResponse{}, err
	}
	if !found && s.Warnf != nil {
		// 目录行缺失 = 通知未读点不可见（可诊断；附加语义不报错、不阻断通知消息）。
		s.Warnf("session: notify 水位目标目录行不存在（session=%s dialog=%s）", req.SessionID, req.DialogID)
	}
	return facade.SessionNotifyUnreadSetResponse{OK: true}, nil
}

// setNotifyWatermark 在 dialogs 目录行上写未读水位（unread=true → notify_at；
// false → notify_read_at）。优先按 dialog_id 定位；否则按 main_session_id 反查。
// 目标对话不存在 → 无操作（通知是附加语义，不因目录未同步而失败）。
func setNotifyWatermark(prj *data.DB, sessionID, dialogID string, unread bool) (bool, error) {
	r, ok, err := findNotifyDialog(prj, sessionID, dialogID)
	if err != nil || !ok {
		return false, err
	}
	now := time.Now().UTC().Format(kernel.RFC3339FixedNano)
	// 单事务读-改-写：只改水位列，不覆盖并发写者（消息追加/轮次终态/归档置顶）的其它列。
	updated, err := sessionstore.UpdateDialog(prj, r.DialogID, func(row *sessionstore.DialogRow) {
		if unread {
			row.NotifyAt = now
		} else {
			row.NotifyReadAt = now
		}
	})
	return updated, err
}

// findNotifyDialog 定位会话所属的 dialogs 目录行（含隐藏的 crontab 对话）。
func findNotifyDialog(prj *data.DB, sessionID, dialogID string) (sessionstore.DialogRow, bool, error) {
	dialogID = strings.TrimSpace(dialogID)
	sessionID = strings.TrimSpace(sessionID)
	if dialogID != "" {
		r, ok, err := sessionstore.GetDialog(prj, dialogID)
		if err != nil || ok {
			return r, ok, err
		}
	}
	if sessionID == "" {
		return sessionstore.DialogRow{}, false, nil
	}
	rows, err := sessionstore.ListVisibleDialogs(prj, true)
	if err != nil {
		return sessionstore.DialogRow{}, false, err
	}
	for _, r := range rows {
		if r.MainSessionID == sessionID || r.DialogID == sessionID {
			return r, true, nil
		}
	}
	return sessionstore.DialogRow{}, false, nil
}

// SessionActiveGet 读「当前活动会话」。
//
// SESSION-DB-2（2026-10-28）：活动位是**宿主推送的 UI 运行态**，落在宿主/server 独占库
// （prjusr `config.active_session_id`，61 §3.2 `data-session-active-set` / `-active-get`）。
// 因此这里**只回读宿主写入的值**，不再跨 owner 去对话库（Session 独占）里校验它是否仍存在 ——
// 配置库与对话库之间没有跨库事务，有效性由**写入方**保证（删会话时 `clearActiveIfMatches`
// 幂等补偿清空，见 dialog_route.go）。仅当活动位为空时保留既有「回落最近活动」缺省。
func (s *Service) SessionActiveGet(req facade.SessionActiveGetRequest) (facade.SessionActiveGetResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionActiveGetResponse{}, err
	}
	v, err := kernel.PrjConfigVal(prj, "active_session_id")
	if err != nil {
		return facade.SessionActiveGetResponse{}, err // A-41：读失败须上报，不得静默回落
	}
	id := v       // 宿主推送值优先，原样回读
	if id == "" { // 活动位为空 → 回落最近更新的对话主 session
		id = latestDialogMainSession(prj)
	}
	return facade.SessionActiveGetResponse{SessionID: id}, nil
}

// SessionEnsure 幂等建会话（已存在直接返回，不覆盖、不重复广播）；**首次**落库成功后
// 广播 session-new（主/子会话唯一发布点，payload 形状不变：61 §4.1）。
func (s *Service) SessionEnsure(req facade.SessionEnsureRequest) (facade.SessionEnsureResponse, error) {
	if req.SessionID == "" {
		return facade.SessionEnsureResponse{}, errors.New("session: session_id required")
	}
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionEnsureResponse{}, err
	}
	if req.DialogID != "" {
		return s.sessionEnsureInDialog(prj, req)
	}
	// 根会话自举（唯一允许缺 dialog_id 的写入口）：确定性建对话并回带 id。
	// 子会话必须由调用方带父会话的 dialog_id（未带即明确失败）。
	if req.ParentSessionID == "" {
		return s.sessionEnsureProvisionDialog(prj, req)
	}
	return facade.SessionEnsureResponse{}, kernel.ErrDialogRequired
}

// sessionRowFromEnsure 由 Ensure 请求构造会话行（新旧布局共用；空字段不写键形状不变）。
func sessionRowFromEnsure(req facade.SessionEnsureRequest, now string) data.Record {
	// parent_id 恒写：顶层 = ""（供 sessions_by_top 索引顶层前缀 "\x00" 等值过滤），子会话 = 父 id。
	// 空串与会话行缺该键在读取侧等价（Sval/str 均得 ""），故返回形状/MQ payload 不变。
	row := data.Record{
		"session_id": req.SessionID, "title": firstNonEmptyStr(req.Title, req.SessionID),
		"created_at": now, "updated_at": now,
		"parent_id": req.ParentSessionID,
	}
	// 子聊天 / 群聊的固定参数与生命周期（单聊方案 D28，2026-10-15 新增）——
	// **仅非空才写键**：普通会话行形状与既有行为逐字节不变。
	if req.Kind != "" {
		row["kind"] = req.Kind
	}
	if req.Lifecycle != "" {
		row["lifecycle"] = req.Lifecycle
	}
	if req.Agent != "" {
		row["agent"] = req.Agent
	}
	if req.ScenarioID != "" {
		row["scenario_id"] = req.ScenarioID
	}
	if req.LLM != "" {
		row["llm"] = req.LLM
	}
	if req.Purpose != "" {
		row["purpose"] = req.Purpose
	}
	// 群聊「目标 / 剧本 / 收敛条件」（SUBCHAT-3 阶段 F / 群聊方案 §18.2）：**仅非空才写键** ——
	// 普通会话 / 单聊行形状与既有逐字节不变。
	if req.Goal != "" {
		row["goal"] = req.Goal
	}
	if req.Playbook != "" {
		row["playbook"] = req.Playbook
	}
	if req.Convergence != "" {
		row["convergence"] = req.Convergence
	}
	// 执行主体标识（P4 / C11）：**仅非空才写键** —— 用户会话行形状零变化。
	if req.Origin != "" {
		row["origin"] = req.Origin
	}
	return row
}

// isSubChatKind 判定会话类型是否属「子聊天」体系（`sub_chat` / `group_chat`；单聊方案 §3.4.4）：
// 会话列表下挂、状态条、注入层都只认这两类；`sub_session`（dsl_run 的 LLM 步骤派生）走任务树。
func isSubChatKind(kind string) bool {
	return kind == facade.SessionKindSubChat || kind == facade.SessionKindGroupChat
}

// SessionLifecycleSet 更新子聊天生命周期（单聊方案 §3.4.4 / D24）。
//
// 与 SessionTitle 同形（读改写收进 UpdateIn 单事务，A-23）：只改 lifecycle / updated_at，
// 其余字段（history / snapshot_turn / kind / agent / …）原样保留 —— 跨两事务的整行覆盖会与
// 并发写（如 snapshot.Set 的同事务 RMW）互丢字段。行不存在 → fn 放弃写入并报错（不建残行）。
//
// 取值校验：仅接受 SessionLifecycle* 三态；非法值报错（**不落库**）——生命周期是子会话域的
// 状态机，写坏值会污染后续读取方。
func (s *Service) SessionLifecycleSet(req facade.SessionLifecycleSetRequest) (facade.SessionLifecycleSetResponse, error) {
	if req.SessionID == "" {
		return facade.SessionLifecycleSetResponse{}, errors.New("session: id required")
	}
	switch req.Lifecycle {
	case facade.SessionLifecycleChatting, facade.SessionLifecycleReady, facade.SessionLifecycleFinished:
	default:
		return facade.SessionLifecycleSetResponse{}, fmt.Errorf("session: invalid lifecycle %q", req.Lifecycle)
	}
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.SessionLifecycleSetResponse{}, err
	}
	// 一树一库：对话间寻址（低频：子聊天状态机）。
	var db *data.DB
	if req.DialogID != "" {
		sdb, release, err := data.OpenExistingDialog(prj.Path(), req.DialogID)
		if err != nil {
			return facade.SessionLifecycleSetResponse{}, err
		}
		defer release()
		db = sdb
	} else {
		updated, err := s.forEachDialogDB(prj, func(dlg string, sdb *data.DB) (bool, error) {
			found, err := updateLifecycleIn(sdb, req.SessionID, req.Lifecycle)
			return found, err
		})
		if err != nil {
			return facade.SessionLifecycleSetResponse{}, err
		}
		if !updated {
			return facade.SessionLifecycleSetResponse{}, fmt.Errorf("session not found: %s", req.SessionID)
		}
		return facade.SessionLifecycleSetResponse{OK: true}, nil
	}
	found, err := updateLifecycleIn(db, req.SessionID, req.Lifecycle)
	if err != nil {
		return facade.SessionLifecycleSetResponse{}, err
	}
	if !found {
		return facade.SessionLifecycleSetResponse{}, fmt.Errorf("session not found: %s", req.SessionID)
	}
	return facade.SessionLifecycleSetResponse{OK: true}, nil
}

// updateLifecycleIn 在单个库内改 lifecycle（行不存在 → found=false，不建残行）。
func updateLifecycleIn(db *data.DB, sessionID, lifecycle string) (bool, error) {
	found := false
	if err := db.Table("sessions").UpdateIn(sessionID, func(rec data.Record) data.Record {
		if len(rec) == 0 {
			return nil
		}
		found = true
		rec["lifecycle"] = lifecycle
		rec["updated_at"] = time.Now().UTC().Format(kernel.RFC3339FixedNano)
		return rec
	}); err != nil {
		return false, err
	}
	return found, nil
}

// SessionSubChats 按父会话列举子聊天（单聊方案 §3.4.4 / §3.4.6；**含已结束**，交给消费方过滤）。
//
// 只返回 `kind ∈ {sub_chat, group_chat}`（经 SessionFromWire 的读侧回退归一）——`sub_session`
// （dsl_run 的 LLM 步骤派生的子会话）仍走任务执行树，不在此列（D39）。
// 数据来源 = sessions_by_top 索引（Fields=parent_id，Order=created_at）→ 按创建时间升序。
// **不改** data-session-list 的"只返回顶层会话"语义（§3.4.6）。
func (s *Service) SessionSubChats(req facade.SessionSubChatsRequest) (facade.SessionSubChatsResponse, error) {
	if req.ParentSessionID == "" {
		return facade.SessionSubChatsResponse{}, errors.New("session: parent_session_id required")
	}
	list, err := s.subChatsAcrossDialogs(req.InstanceID, req.Scope, req.DialogID, req.ParentSessionID)
	if err != nil {
		return facade.SessionSubChatsResponse{}, err
	}
	return facade.SessionSubChatsResponse{List: list}, nil
}

// subChatsAcrossDialogs 是子聊天列举的**唯一实现**（SessionSubChats / SessionSubChatsAll 共用，
// S-2 · DATA-OPT-1 P3）：`parentID` 非空只列该父会话的子聊天，空 = 不限父会话（全局列举）；
// `dialogID` 非空 → 只查该对话库（库缺失即报错），空 → 跨对话库聚合（打不开的库跳过）后稳定排序。
func (s *Service) subChatsAcrossDialogs(instanceID string, scope facade.Scope, dialogID, parentID string) ([]facade.Session, error) {
	prj, err := s.PrjUsrFor(instanceID, scope)
	if err != nil {
		return nil, err
	}
	if dialogID != "" {
		db, release, err := data.OpenExistingDialog(prj.Path(), dialogID)
		if err != nil {
			return nil, err
		}
		defer release()
		return subChatsIn(db, parentID)
	}
	list := make([]facade.Session, 0, 8)
	if _, err := s.forEachDialogDB(prj, func(_ string, db *data.DB) (bool, error) {
		got, err := subChatsIn(db, parentID)
		if err != nil {
			return false, err
		}
		list = append(list, got...)
		return false, nil
	}); err != nil {
		return nil, err
	}
	sortSubChatList(list)
	return list, nil
}

// subChatsIn 在单个库内列举子聊天（`parentID == ""` = 不限父会话；只认 sub_chat / group_chat）。
func subChatsIn(db *data.DB, parentID string) ([]facade.Session, error) {
	query := data.Query{OrderBy: "created_at"}
	if parentID != "" {
		query.Where = data.Record{"parent_id": parentID}
	}
	recs, _, err := db.Table("sessions").Query(query)
	if err != nil {
		return nil, fmt.Errorf("list subchats: %v", err)
	}
	list := make([]facade.Session, 0, len(recs))
	for _, r := range recs {
		sess := wire.SessionFromWire(kernel.RecordView(r, "session_id"))
		if !isSubChatKind(sess.Kind) {
			continue // 子会话（sub_session）不进子聊天清单
		}
		list = append(list, sess)
	}
	return list, nil
}

// sortSubChatList 按创建时间升序、session_id 次键（跨对话库聚合结果稳定）。
func sortSubChatList(list []facade.Session) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].CreatedAt != list[j].CreatedAt {
			return list[i].CreatedAt < list[j].CreatedAt
		}
		return list[i].ID < list[j].ID
	})
}

// SessionSubChatsAll 全局列举子聊天（单聊方案 §3.4.7 启动提醒：跨会话枚举；**含已结束**）。
//
// 与 SessionSubChats 同一口径（`kind ∈ {sub_chat, group_chat}` 经 SessionFromWire 读侧归一后过滤；
// `sub_session` 不入列），差别只在**不限父会话**：全表扫描 sessions 行后按 kind 过滤（无 kind 索引
// → O(N)，N = 本实例会话数；启动时调用一次，可接受）。"未结束"过滤交消费方（状态条 / 启动提醒不同）。
func (s *Service) SessionSubChatsAll(req facade.SessionSubChatsAllRequest) (facade.SessionSubChatsAllResponse, error) {
	list, err := s.subChatsAcrossDialogs(req.InstanceID, req.Scope, req.DialogID, "")
	if err != nil {
		return facade.SessionSubChatsAllResponse{}, err
	}
	return facade.SessionSubChatsAllResponse{List: list}, nil
}

// ── turn 域 ──────────────────────────────────────────────────────

// TurnHistory 读会话历史分页（按 before_turn_id 向前翻页；target_messages/target_bytes 上限，
// 缺省 50 条 / 200KB）→ 轮次数组 + 消息视图数组 + has_more。
//
// P4-2 批次 A（2026-10-31）：分页/选择实现体切到会话组件（`componentTurnHistory`）；
// 视图整形仍在门面（同一组 kernel helper），输出逐字等价。
func (s *Service) TurnHistory(req facade.TurnHistoryRequest) (facade.TurnHistoryResponse, error) {
	if req.SessionID == "" {
		return facade.TurnHistoryResponse{}, errors.New("session: session_id required")
	}
	if req.DialogID == "" {
		return facade.TurnHistoryResponse{}, kernel.ErrDialogRequired
	}
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.TurnHistoryResponse{}, err
	}
	return s.componentTurnHistory(prj, req)
}

// TurnEnsure 幂等建轮次（已存在复用，不覆盖）。
func (s *Service) TurnEnsure(req facade.TurnEnsureRequest) (facade.TurnEnsureResponse, error) {
	if req.TurnID == "" {
		return facade.TurnEnsureResponse{}, errors.New("session: turn_id required")
	}
	_, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.TurnEnsureResponse{}, err
	}
	defer releaseDB()
	var rec data.Record
	ok, err := db.Table("turns").Get(req.TurnID, &rec)
	if err != nil {
		return facade.TurnEnsureResponse{}, err
	}
	if ok {
		return facade.TurnEnsureResponse{OK: true}, nil
	}
	now := time.Now().UTC().Format(kernel.RFC3339FixedNano)
	if err := db.Table("turns").Upsert(req.TurnID, data.Record{
		"turn_id": req.TurnID, "session_id": req.SessionID, "status": "running",
		"created_at": now, "updated_at": now,
	}); err != nil {
		return facade.TurnEnsureResponse{}, err
	}
	return facade.TurnEnsureResponse{OK: true}, nil
}

// TurnSetSummary 写/更新某轮次摘要（有值 = 该轮已被压缩，turns.summary）。
func (s *Service) TurnSetSummary(req facade.TurnSetSummaryRequest) (facade.TurnSetSummaryResponse, error) {
	if req.TurnID == "" {
		return facade.TurnSetSummaryResponse{}, errors.New("session: turn_id required")
	}
	_, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.TurnSetSummaryResponse{}, err
	}
	defer releaseDB()
	// 单事务 RMW（A-09）：读-改-写原子化，避免并发 lost update；updated_at 用纳秒（A-11）。
	// 行不存在 → 放弃写入（fn 返回 nil，不建残行；A-34 与 SessionTitle 同判据）。
	if err := db.Table("turns").UpdateIn(req.TurnID, func(rec data.Record) data.Record {
		if len(rec) == 0 {
			return nil
		}
		rec["summary"] = req.Summary
		rec["updated_at"] = time.Now().UTC().Format(kernel.RFC3339FixedNano)
		return rec
	}); err != nil {
		return facade.TurnSetSummaryResponse{}, err
	}
	return facade.TurnSetSummaryResponse{OK: true}, nil
}

// TurnComplete 结束轮次（写 status/finish_reason；保留原字段）。
//
// P3（2026-09-25）：另接受**预存 token**（`FullTokens`/`BriefTokens`，各为指针）——非 nil 才写键，
// nil（如 ReopenTurn 复用本面置回 running）= 不触碰既有值（避免把"未提供"写成 0）。
func (s *Service) TurnComplete(req facade.TurnCompleteRequest) (facade.TurnCompleteResponse, error) {
	if req.TurnID == "" || req.Status == "" {
		return facade.TurnCompleteResponse{}, errors.New("session: turn_id and status required")
	}
	// INPUTVAL-1 P0-4：轮次状态枚举白名单（写坏值会污染恢复 / 清理判定）。
	if !turnStatusValid(req.Status) {
		return facade.TurnCompleteResponse{}, fmt.Errorf("session: invalid turn status %q", req.Status)
	}
	prj, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.TurnCompleteResponse{}, err
	}
	defer releaseDB()
	turnSessionID := ""
	// 单事务 RMW（A-09）：读-改-写原子化，避免并发 lost update；updated_at 用纳秒（A-11）。
	// 行不存在 → 放弃写入（fn 返回 nil，不建残行；A-34 与 SessionTitle 同判据）。
	if err := db.Table("turns").UpdateIn(req.TurnID, func(rec data.Record) data.Record {
		if len(rec) == 0 {
			return nil
		}
		turnSessionID = kernel.Sval(rec["session_id"])
		rec["status"] = req.Status
		rec["finish_reason"] = req.FinishReason
		if req.FullTokens != nil {
			rec["full_tokens"] = *req.FullTokens
		}
		if req.BriefTokens != nil {
			rec["brief_tokens"] = *req.BriefTokens
		}
		rec["updated_at"] = time.Now().UTC().Format(kernel.RFC3339FixedNano)
		return rec
	}); err != nil {
		return facade.TurnCompleteResponse{}, err
	}
	// 目录行状态副本（列表展示用的「错误暂停 / idle 未读」）：只对主会话生效；子会话轮次
	// 不改变主会话状态。写失败只告警——目录是可重建索引，不能阻断轮次终态落库。
	if turnSessionID != "" && isMainSession(db, turnSessionID) {
		s.touchTurnStatus(prj, turnSessionID, req.DialogID, req.Status)
	}
	return facade.TurnCompleteResponse{OK: true}, nil
}

// touchTurnStatus 把轮次终态写到 dialogs 目录行（last_status / idle 水位）。
//
// idle 未读口径：complete/incomplete 且该会话不是当前 active → 写 idle_at（未读）；
// active 正看着 → 直接写 idle_read_at（不制造未读）。error/interrupted 只写 last_status；
// running（同轮次继续 ReopenTurn）刷新 last_status 并清掉上一轮 idle 未读。
func (s *Service) touchTurnStatus(prj *data.DB, sessionID, dialogID, status string) {
	r, ok, err := findNotifyDialog(prj, sessionID, dialogID)
	if err != nil || !ok {
		return
	}
	now := time.Now().UTC().Format(kernel.RFC3339FixedNano)
	// 单事务读-改-写（只改 last_status / idle 水位）：与 append-notice 的 notify_at 水位
	// 并发时不得互相覆盖（2026-11-29 lost update：S-CRON-03 未读点被 last_status 写回抹掉）。
	_, err = sessionstore.UpdateDialog(prj, r.DialogID, func(row *sessionstore.DialogRow) {
		row.LastStatus = status
		switch status {
		case "complete", "incomplete":
			active, _ := kernel.PrjConfigVal(prj, "active_session_id")
			if active == sessionID {
				row.IdleReadAt = now
			} else {
				row.IdleAt = now
			}
		case "running":
			row.IdleReadAt = now
		}
	})
	if err != nil && s.Warnf != nil {
		s.Warnf("session: 写 last_status 失败（列表附加语义）dialog=%s: %v", r.DialogID, err)
	}
}

// TurnCleanupStale 启动/首次使用清理（`data-session-cleanup-stale` 触发点 = 启动/首次 llm-start）：
//   - 遗留 running 的轮次标 interrupted（上限 500 条/库，返回处理条数）；
//   - 一并执行 pair 级清理（残留非终态 tool_pair → interrupted）与终态 inbox TTL。
//
// 一树一库：**扫每个对话库**（新布局轮次/收件箱都在对话库）；目录库也扫一遍
// （存量库遗留行一并收敛）。两者共用同一启动触发点与同一消息（不新增消息主题/payload，
// 返回仍为 {ok, count}，count = 轮次数）。
//
// P4-2 批次 A（2026-10-31）：单库收敛逻辑切到会话组件（`componentCleanupStale`）；
// 跨库枚举与「打不开即跳过」口径留在门面，行为逐字等价。
func (s *Service) TurnCleanupStale(req facade.TurnCleanupStaleRequest) (facade.TurnCleanupStaleResponse, error) {
	prj, err := s.PrjUsrFor(req.InstanceID, req.Scope)
	if err != nil {
		return facade.TurnCleanupStaleResponse{}, err
	}
	// 定向单轮（恢复预演前置修复，2026-12-01）：只在该对话库内收敛该轮 + 本轮遗留 tool_pair。
	if req.TurnID != "" {
		if req.DialogID == "" {
			return facade.TurnCleanupStaleResponse{}, kernel.ErrDialogRequired
		}
		cnt, cerr := s.componentCleanupStaleTurn(prj, req.DialogID, req.TurnID)
		if cerr != nil {
			return facade.TurnCleanupStaleResponse{}, cerr
		}
		return facade.TurnCleanupStaleResponse{OK: true, Count: cnt}, nil
	}
	return facade.TurnCleanupStaleResponse{OK: true, Count: s.componentCleanupStale(prj)}, nil
}

// ── message 域 ───────────────────────────────────────────────────

// MessageAppend 落一条完整消息（role/kind/content/tool_calls/tool_call_id/reasoning/_meta）：
// 恒写 session_id/turn_id/role/content/created_at；非空才写 brief/kind/tool_call_id/
// tool_call_status/tool_calls/reasoning/_meta；role=tool 的正文规整为工具载荷结构。
func (s *Service) MessageAppend(req facade.MessageAppendRequest) (facade.MessageAppendResponse, error) {
	if req.TurnID == "" {
		return facade.MessageAppendResponse{}, errors.New("session: turn_id required")
	}
	prj, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.MessageAppendResponse{}, err
	}
	defer releaseDB()
	m := data.MessageFromFacade(req.Message)
	// INPUTVAL-1 P0-4：角色枚举 + 正文长度（写侧拒绝，不截断）。
	if !messageRoleValid(m.Role) {
		return facade.MessageAppendResponse{}, fmt.Errorf("session: invalid message role %q", m.Role)
	}
	if err := validateMessageContent(m.Role, m.Content); err != nil {
		return facade.MessageAppendResponse{}, err
	}

	// session_id：显式优先；否则由轮次记录回填（messages 表恒写 session_id）。
	sessionID := req.SessionID
	if sessionID == "" {
		var trec data.Record
		ok, err := db.Table("turns").Get(req.TurnID, &trec)
		if err != nil {
			return facade.MessageAppendResponse{}, err // A-41：回填 session_id 读失败须上报，不得落成空 session_id
		}
		if ok {
			sessionID = kernel.Sval(trec["session_id"])
		}
	}

	// role=tool 的 content 由调用方按 {call,result,async} 结构给出，原样落库（见 buildMessageRecord）。

	// 主键（I-176）：显式 key 优先（running → 终态就地回填）；未给 key 且为带 tool_call_id 的
	// role=tool 行 → 复用同轮同 call 的既有行（重启后重试路径无内存主键，避免重复 tool_pair）；
	// 否则生成新键。就地更新时保留原 created_at（消息在轮内的时间序位置不变）。
	key := req.Key
	if key == "" && m.Role == "tool" && m.ToolCallID != "" {
		key = kernel.FindToolMessageKey(db, req.TurnID, m.ToolCallID)
	}
	createdAt := time.Now().UTC().Format(kernel.RFC3339FixedNano)
	if key != "" { // 就地更新（显式 key / 复用同轮同 call 既有行）：保留原 created_at
		var old data.Record
		ok, err := db.Table("messages").Get(key, &old)
		if err != nil {
			return facade.MessageAppendResponse{}, err // A-41：读既有行失败须上报，不得静默改用当前时刻
		}
		if ok {
			if v := kernel.Sval(old["created_at"]); v != "" {
				createdAt = v
			}
		}
	}

	rec := buildMessageRecord(req.TurnID, sessionID, createdAt, m, req.ToolCallStatus, req.Brief, req.SenderAgent, req.AskID, req.Mentions)
	tb := db.Table("messages")
	if key == "" {
		// 新消息用 Insert（A-10）：NewMessageKey 仅 4 位随机，同微秒内仍可能碰撞，
		// Upsert 会**静默覆盖**已存在消息（丢消息）；Insert 命中 ErrExists 时重生成 key 重试一次。
		mk, genErr := kernel.NewMessageKey()
		if genErr != nil {
			return facade.MessageAppendResponse{}, genErr
		}
		key = mk
		if err := tb.Insert(key, rec); err != nil {
			if !errors.Is(err, data.ErrExists) {
				return facade.MessageAppendResponse{}, err
			}
			mk, genErr := kernel.NewMessageKey()
			if genErr != nil {
				return facade.MessageAppendResponse{}, genErr
			}
			key = mk
			if err := tb.Insert(key, rec); err != nil {
				return facade.MessageAppendResponse{}, err
			}
		}
	} else if err := tb.Upsert(key, rec); err != nil { // 就地更新：同键覆盖
		return facade.MessageAppendResponse{}, err
	}
	// 会话列表排序键：只有「用户发消息」刷新 user_activity_at（agent/任务/通知/改名都不算）。
	// 子会话、crontab 调度对话不参与（列表里也不以它们为条目）。失败只告警，不影响消息落库。
	if m.Role == "user" && sessionID != "" && isMainSession(db, sessionID) {
		s.touchUserActivity(prj, sessionID, req.DialogID, createdAt)
	}
	return facade.MessageAppendResponse{OK: true, ID: key}, nil
}

// isMainSession 判定 session 是否为对话库内的主会话（parent_id 为空）。
// 读失败/不存在 → false（附加语义，不阻断消息写入）。
func isMainSession(db *data.DB, sessionID string) bool {
	var rec data.Record
	ok, err := db.Table("sessions").Get(sessionID, &rec)
	if err != nil || !ok {
		return false
	}
	return kernel.Sval(rec["parent_id"]) == ""
}

// touchUserActivity 在 dialogs 目录行上写「用户最近发消息」时间（排序用）。
// 目录行缺失 / 隐藏对话（crontab）/ 写失败 → 静默跳过（不阻断消息落库）。
func (s *Service) touchUserActivity(prj *data.DB, sessionID, dialogID, at string) {
	r, ok, err := findNotifyDialog(prj, sessionID, dialogID)
	if err != nil || !ok || sessionstore.IsHiddenDialogKind(r.Kind) {
		return
	}
	if at == "" {
		at = time.Now().UTC().Format(kernel.RFC3339FixedNano)
	}
	// 单事务读-改-写：只改排序列（不得覆盖并发的 notify_at / last_status 等）。
	_, err = sessionstore.UpdateDialog(prj, r.DialogID, func(row *sessionstore.DialogRow) {
		row.UserActivityAt = at
	})
	if err != nil && s.Warnf != nil {
		s.Warnf("session: 写 user_activity_at 失败（排序附加语义）dialog=%s: %v", r.DialogID, err)
	}
}

// buildMessageRecord 组装 messages 行（append-message / inbox-commit 共用，落库形状单源）。
func buildMessageRecord(turnID, sessionID, createdAt string, m data.ChatMsg, toolCallStatus, briefIn, senderAgent, askID string, mentions []string) data.Record {
	rec := data.Record{
		"session_id": sessionID, "turn_id": turnID, "role": m.Role, "content": m.Content,
		"created_at": createdAt,
	}
	if m.ToolCallID != "" {
		rec["tool_call_id"] = m.ToolCallID
	}
	if m.Kind != "" {
		rec["kind"] = m.Kind
	}
	if toolCallStatus != "" {
		rec["tool_call_status"] = toolCallStatus
	}
	// ask 关联 id（MOD-1 M6b）：仅 ask_user 运行行写键 → 重启 / 超时后按 ask_id 回查会话。
	if askID != "" {
		rec["ask_id"] = askID
	}
	if m.Reasoning != "" {
		rec["reasoning"] = m.Reasoning
	}
	if len(m.Meta) > 0 {
		rec["_meta"] = m.Meta
	}
	if len(m.ToolCalls) > 0 {
		if b, err := json.Marshal(m.ToolCalls); err == nil {
			rec["tool_calls"] = string(b)
		}
	}
	// 群聊发言标识（SUBCHAT-3 阶段 E / 群聊方案 §10 C2·C6）：**仅非空才写键** —— 普通会话 /
	// 单聊消息的行形状与既有逐字节一致。`sender_agent` = 发言人标识；`mentions` = 发言末行
	// `@` 名单（JSON 数组；供调度器定向叫号与下一轮投递过滤，D27/D33）。
	if senderAgent != "" {
		rec["sender_agent"] = senderAgent
	}
	if len(mentions) > 0 {
		rec["mentions"] = mentions
	}
	brief := briefIn
	if brief == "" {
		if m.Role == "tool" {
			tc, _ := kernel.ParseToolContent(m.Content)
			brief = kernel.ToolBrief(tc)
		} else if m.Reasoning != "" {
			brief = kernel.ReasoningBrief(m.Reasoning)
		}
	}
	if brief != "" {
		rec["brief"] = brief
	}
	return rec
}

// MessageLoad 读该轮次全部消息（created_at 升序，limit 500；供 LLM 会话重建）。
func (s *Service) MessageLoad(req facade.MessageLoadRequest) (facade.MessageLoadResponse, error) {
	if req.TurnID == "" {
		return facade.MessageLoadResponse{}, errors.New("session: turn_id required")
	}
	_, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.MessageLoadResponse{}, err
	}
	defer releaseDB()
	recs, _, err := db.Table("messages").Query(data.Query{
		Where: data.Record{"turn_id": req.TurnID}, OrderBy: "created_at", Limit: 500,
	})
	if err != nil {
		return facade.MessageLoadResponse{}, err
	}
	msgs := make([]facade.Message, 0, len(recs))
	for _, rec := range recs {
		if m, ok := kernel.MsgRowToChat(rec); ok {
			msgs = append(msgs, data.MessageToFacade(m))
		}
	}
	return facade.MessageLoadResponse{Messages: msgs}, nil
}

// messagePerTurnCap 单轮消息读取上限（与 MessageLoad 的 Limit 一致）：按轮分批读会话消息时
// 每轮上限（A-39）。
const messagePerTurnCap = 500

// queryTurnMessages 读某轮消息（≤ messagePerTurnCap，created_at 升序；命中 messages_by_turn 索引
// → 有界流式，非全桶扫）。A-39：以「按轮分批」替代「整会话一次性全量读入内存」。
// A-44：Where 仅用 turn_id（全局唯一，同 MessageLoad 口径）——若并带 session_id，indexFor 等长
// 前缀平局会取先声明的 messages_by_session → 按轮读退化为 O(轮×会话消息)。
func queryTurnMessages(prj *data.DB, turnID string) ([]data.Record, error) {
	recs, _, err := prj.Table("messages").Query(data.Query{
		Where:   data.Record{"turn_id": turnID},
		OrderBy: "created_at", Limit: messagePerTurnCap,
	})
	if err != nil {
		return nil, err
	}
	return recs, nil
}

// snapshotBoundaryPresent 报告快照覆盖轮（boundary = snap.SnapshotTurn）是否仍在当前轮次
// 集合内：空串（快照无覆盖轮，全部轮次都拼）→ true；否则须在 turnRecs（排除 excludeTurn）中
// 存在。**边界轮已被删除**（compaction 后清理等）→ false —— 若不判此，快照拼接循环里
// `found` 恒假，会把快照之后的**全部轮次静默丢弃**（A-xx）；返回 false 供调用方回落全量历史分支。
func snapshotBoundaryPresent(turnRecs []data.Record, boundary, excludeTurn string) bool {
	if boundary == "" {
		return true
	}
	for _, r := range turnRecs {
		if id := kernel.TurnIDOf(r); id == boundary && id != excludeTurn {
			return true
		}
	}
	return false
}

// MessageContext 组装会话历史（llm-start 恢复上下文一次到位）：
// IncludeSnapshot 且快照非空 → 快照前缀 + 覆盖轮之后的消息（跳过 interrupted / ExcludeTurn）；
// 否则全量历史（从最新往回找首个有 summary 的轮次作起点；summary → system "[历史摘要] "+…）。
func (s *Service) MessageContext(req facade.MessageContextRequest) (facade.MessageContextResponse, error) {
	if req.SessionID == "" {
		return facade.MessageContextResponse{}, errors.New("session: session_id required")
	}
	prj, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.MessageContextResponse{}, err
	}
	defer releaseDB()
	turnRecs, _, err := db.Table("turns").Query(data.Query{
		Where: data.Record{"session_id": req.SessionID}, OrderBy: "created_at", Limit: 500,
	})
	if err != nil {
		return facade.MessageContextResponse{}, fmt.Errorf("query turns: %v", err)
	}
	// A-39：改「整会话一次性全量读 messages」为**按轮分批读**（每轮 ≤ messagePerTurnCap，索引
	// messages_by_turn）。
	//
	// F-3（DATA-OPT-1 P4）：装载**下沉到两个分支**——原实现先按轮装载**全部**消息，再判定是否走
	// 快照分支；快照命中时快照前缀已含边界前内容，之前的装载纯属空转。现在快照命中只在拼接
	// 循环里装载「边界之后且未 interrupted」的轮次，未命中才走全量装载（两侧读库结果逐项不变）。

	// 快照分支：快照非空才走快照上下文，否则回退全量历史。
	turnTokens := turnTokensOf(turnRecs, req.ExcludeTurn) // P3 伴随数组（只增；升序、排除 ExcludeTurn）
	if req.IncludeSnapshot {
		// 快照读取**唯一实现 = 会话组件**（component.GetSnapshot，经 snapshot.GetInDialog）。
		snap, ok, err := snapshot.GetInDialog(prj.Path(), req.DialogID, req.SessionID)
		if err != nil {
			return facade.MessageContextResponse{}, fmt.Errorf("snapshot: %v", err) // A-41：读快照失败须上报，不得退化为「无快照」
		}
		if ok && len(snap.History) > 0 && snapshotBoundaryPresent(turnRecs, snap.SnapshotTurn, req.ExcludeTurn) {
			msgs := append([]data.ChatMsg{}, snap.History...)
			found := snap.SnapshotTurn == "" // 快照无覆盖轮 → 全部轮次都拼
			// G-79（2026-10-31）：边界之后被跳过的 interrupted 轮**同步从 turn_tokens 移除**，
			// 保证「消息 ↔ 轮 token」尾部对齐不错位（否则更早轮的 turn id 会整体偏移一格，
			// 压缩锚点 LastTurnID / 三段边界随之偏移）。边界之前的残留 interrupted 轮在尾部
			// 对齐窗口之外，不影响结果。
			var skippedTurns []string
			var loadIDs []string
			for _, r := range turnRecs {
				id := kernel.TurnIDOf(r)
				if id == "" || id == req.ExcludeTurn {
					continue
				}
				if !found {
					found = id == snap.SnapshotTurn // 命中覆盖轮 → 其自身已含在快照内，跳过
					continue
				}
				if kernel.Sval(r["status"]) == "interrupted" {
					skippedTurns = append(skippedTurns, id)
					continue // interrupted 轮不进上下文 → 其消息也不必装载（原实现装载后丢弃）
				}
				loadIDs = append(loadIDs, id)
			}
			batch, err := loadTurnMessagesBatch(db, loadIDs)
			if err != nil {
				return facade.MessageContextResponse{}, fmt.Errorf("query messages: %v", err)
			}
			for _, id := range loadIDs {
				msgs = append(msgs, batch[id]...)
			}
			return facade.MessageContextResponse{Messages: messagesToFacade(msgs), TurnTokens: turnTokensExcept(turnTokens, skippedTurns)}, nil
		}
	}

	// 全量历史分支
	turnByID := map[string]data.Record{}
	var ids []string
	for _, r := range turnRecs {
		if id := kernel.TurnIDOf(r); id != "" && id != req.ExcludeTurn {
			turnByID[id] = r
			ids = append(ids, id)
		}
	}
	start := 0
	for i := len(ids) - 1; i >= 0; i-- {
		if kernel.Sval(turnByID[ids[i]]["summary"]) != "" {
			start = i
			break
		}
	}
	var loadIDs []string
	for i := start; i < len(ids); i++ {
		if i == start && kernel.Sval(turnByID[ids[i]]["summary"]) != "" {
			continue
		}
		loadIDs = append(loadIDs, ids[i])
	}
	batch, err := loadTurnMessagesBatch(db, loadIDs)
	if err != nil {
		return facade.MessageContextResponse{}, fmt.Errorf("query messages: %v", err)
	}
	var msgs []data.ChatMsg
	for i := start; i < len(ids); i++ {
		t := turnByID[ids[i]]
		if i == start && kernel.Sval(t["summary"]) != "" {
			msgs = append(msgs, data.ChatMsg{Role: "system", Content: "[历史摘要] " + kernel.Sval(t["summary"])})
			continue
		}
		msgs = append(msgs, batch[ids[i]]...)
	}
	return facade.MessageContextResponse{Messages: messagesToFacade(msgs), TurnTokens: turnTokens}, nil
}

// loadTurnMessagesBatch 一次 IN 查询装载多轮消息（SQL backend 一条 IN；bbolt 按轮索引查询），
// 按 messagePerTurnCap 逐轮截断，返回 turnID → ChatMsg 列表（无消息的轮也有空切片）。
func loadTurnMessagesBatch(db *data.DB, turnIDs []string) (map[string][]data.ChatMsg, error) {
	out := make(map[string][]data.ChatMsg, len(turnIDs))
	if len(turnIDs) == 0 {
		return out, nil
	}
	recs, err := db.Table("messages").QueryIn("turn_id", turnIDs, nil, "created_at", 0)
	if err != nil {
		return nil, err
	}
	for _, m := range recs {
		turnID := kernel.Sval(m["turn_id"])
		if turnID == "" || len(out[turnID]) >= messagePerTurnCap {
			continue
		}
		if cm, ok := kernel.MsgRowToChat(m); ok {
			out[turnID] = append(out[turnID], cm)
		}
	}
	return out, nil
}

// loadTurnMessages 读单轮消息并折算为 ChatMsg（`cache` 保证同一轮只读一次；轮 id 重复出现在
// turnRecs 时与原 `byTurn` 去重口径一致）。读失败上抛（调用方决定口径）。
func loadTurnMessages(db *data.DB, cache map[string][]data.ChatMsg, turnID string) ([]data.ChatMsg, error) {
	if msgs, ok := cache[turnID]; ok {
		return msgs, nil
	}
	recs, err := queryTurnMessages(db, turnID)
	if err != nil {
		return nil, err
	}
	msgs := make([]data.ChatMsg, 0, len(recs))
	for _, m := range recs {
		if cm, ok := kernel.MsgRowToChat(m); ok {
			msgs = append(msgs, cm)
		}
	}
	cache[turnID] = msgs
	return msgs, nil
}

// turnTokensOf 组装轮次 token **伴随数组**（P3，2026-09-25；**只增**通道的取值）：
// 会话各轮按传入顺序（Query OrderBy created_at 升序）、排除 excludeTurn，每项
// `{turn_id, full?, brief?}`——turns 行预存字段存在才带（缺值省略键 → 消费方回退实时估算）。
//
// 代价：**不额外扫表**（复用 MessageContext 已查到的 turnRecs，只读行内 token 列）。
func turnTokensOf(recs []data.Record, excludeTurn string) []facade.TurnToken {
	out := make([]facade.TurnToken, 0, len(recs))
	for _, r := range recs {
		id := kernel.TurnIDOf(r)
		if id == "" || id == excludeTurn {
			continue
		}
		tt := facade.TurnToken{TurnID: id}
		if v, ok := tokenIntOf(r["full_tokens"]); ok {
			tt.Full = &v
		}
		if v, ok := tokenIntOf(r["brief_tokens"]); ok {
			tt.Brief = &v
		}
		out = append(out, tt)
	}
	return out
}

// turnTokensExcept 从伴随数组移除指定 turn id（G-79：与「消息侧跳过的 interrupted 轮」对齐）。
// drop 为空 → 原样返回（与引入前逐项一致）；否则保序过滤。
func turnTokensExcept(tokens []facade.TurnToken, drop []string) []facade.TurnToken {
	if len(drop) == 0 {
		return tokens
	}
	skip := make(map[string]bool, len(drop))
	for _, id := range drop {
		skip[id] = true
	}
	out := make([]facade.TurnToken, 0, len(tokens))
	for _, t := range tokens {
		if skip[t.TurnID] {
			continue
		}
		out = append(out, t)
	}
	return out
}

// tokenIntOf 解析 turns 行 token 列（存储值可能是数值或字符串；缺失/非法 → false = 无预存值）。
func tokenIntOf(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// MessageContent 按 key 批量取正文（message:<id> / tool_call:<id> / tool_result:<调用id>）；
// 未命中的 key 省略。
func (s *Service) MessageContent(req facade.MessageContentRequest) (facade.MessageContentResponse, error) {
	if req.SessionID == "" || len(req.Keys) == 0 {
		return facade.MessageContentResponse{}, errors.New("session: session_id and keys required")
	}
	_, db, releaseDB, err := s.openContentDB(req.InstanceID, req.Scope, req.DialogID)
	if err != nil {
		return facade.MessageContentResponse{}, err
	}
	defer releaseDB()
	raw := kernel.MessageContentsByKey(db, req.SessionID, req.Keys)
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = kernel.Sval(v)
	}
	return facade.MessageContentResponse{Contents: out}, nil
}

// messagesToFacade 把内核消息数组翻成门面 DTO 数组（上下文组装共用）。
func messagesToFacade(msgs []data.ChatMsg) []facade.Message {
	out := make([]facade.Message, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, data.MessageToFacade(m))
	}
	return out
}

// messageViewToFacade 把 messages 表记录转成门面消息视图 DTO（与既有 MessageView 同口径）：
//   - role=tool 消息 → 工具卡片字段组（参数打平、结果摘要、状态）；
//   - 思维链类消息 → 正文截断 3 行 + HasMore；
//   - 其余 → 消息字段直出。
func messageViewToFacade(m data.Record, brief bool) facade.MessageView {
	role := kernel.Sval(m["role"])
	typ := kernel.Sval(m["type"])
	msgID := kernel.Sval(m["message_id"])
	if msgID == "" {
		msgID = kernel.Sval(m[data.KeyField])
	}
	if role == "tool" {
		toolCallID, taskID, name, argsJSON, result, status := kernel.ToolViewFields(m)
		if status == "" {
			status = kernel.ToolStatusCompleted
		}
		success := status == kernel.ToolStatusCompleted
		v := facade.MessageView{
			ToolPair:         true,
			Role:             role,
			Type:             "tool_pair",
			MessageID:        msgID,
			TurnID:           kernel.Sval(m["turn_id"]),
			ToolCallID:       toolCallID,
			TaskID:           taskID,
			Tool:             name,
			Arguments:        argsJSON,
			Brief:            kernel.Sval(m["brief"]),
			Simplified:       name + "(" + kernel.CompactArgs(argsJSON) + ")",
			ResultSimplified: kernel.SummarizeResult(result),
			ResultSuccess:    &success,
			Status:           status,
			CreatedAt:        kernel.Sval(m["created_at"]),
		}
		if brief {
			v.Result = ""
			hasMore := result != ""
			v.HasMore = &hasMore
		} else {
			v.Result = result
		}
		if meta := kernel.MetaOfRecord(m); len(meta) > 0 {
			v.Meta = meta
		}
		return v
	}
	v := facade.MessageView{
		Role:           role,
		Type:           typ,
		MessageID:      msgID,
		TurnID:         kernel.Sval(m["turn_id"]),
		SessionID:      kernel.Sval(m["session_id"]),
		Content:        kernel.Sval(m["content"]),
		Kind:           kernel.Sval(m["kind"]),
		Brief:          kernel.Sval(m["brief"]),
		ToolCallID:     kernel.Sval(m["tool_call_id"]),
		ToolCallStatus: kernel.Sval(m["tool_call_status"]),
		Reasoning:      kernel.Sval(m["reasoning"]),
		Meta:           kernel.MetaOfRecord(m),
		CreatedAt:      kernel.Sval(m["created_at"]),
		// 群聊发言标识（SUBCHAT-3 阶段 E）：行内非空才带 → 非群聊消息的视图与既有逐字节一致。
		SenderAgent: kernel.Sval(m["sender_agent"]),
		Mentions:    groupStrList(m["mentions"]),
	}
	if tc := m["tool_calls"]; tc != nil {
		var b []byte
		switch t := tc.(type) {
		case string:
			b = []byte(t)
		default:
			b, _ = json.Marshal(t)
		}
		var calls []data.ToolCall
		if json.Unmarshal(b, &calls) == nil {
			for _, c := range calls {
				v.ToolCalls = append(v.ToolCalls, data.ToolCallToFacade(c))
			}
		}
	}
	if brief && role == "assistant" && typ == "reasoning" {
		preview, hasMore := kernel.TruncateLines(kernel.Sval(m["content"]), 3)
		v.Content = preview
		v.HasMore = &hasMore
	}
	return v
}
