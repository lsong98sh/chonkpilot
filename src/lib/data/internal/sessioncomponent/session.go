// session.go —— 会话 CRUD（P4-2 批次一，2026-10-28）：`GetSession` / `SetSessionLifecycle` /
// `DeleteSession`，以及 `sessions` 行的可选属性列（`SessionAttrs`）；
// `EnsureSession` 由批次二（2026-10-28）补齐（幂等建会话）。
//
// 口径与 data 侧 `internal/session`（`dialog_route.go` / `session_facade.go`）逐项对齐：
//   - `EnsureSession`   = `sessionEnsureInDialog`（已存在不覆盖；缺失写一行；**不建库**、不发 MQ）；
//   - `GetSession`      = `sessionGetInDialog`（字段映射同 `wire.SessionFromWire`，组件内自持等价结构）；
//   - `SetSessionLifecycle` = `SessionLifecycleSet`（只改 lifecycle + updated_at；行不存在 → 报错，不建残行）；
//   - `DeleteSession`   = `sessionDeleteInDialog`（主 session = 删整对话；子会话 = 库内单事务级联）。
//
// 本批次边界（**不切换任何调用方**；data 侧并行实现保留）：
//   - **不新增事件**：组件事件 → MQ（`session-new` / `data-session-title-changed`）映射仍在装配层；
//     删除类操作本来就不广播。
//   - **删主 session = 删整对话**：组件只做「目录行 + 对话库文件」（经**可选端口** `store.DialogPurger`）；
//     **清 `active_session_id`（活动位）属宿主编排** —— 配置库不在本组件端口内，两库无跨库事务，
//     由宿主作为补偿点完成（2G §8 / 49 §2.3）。端口未实现 → `E_UNSUPPORTED` 且**不改任何数据**。
package sessioncomponent

import (
	"errors"
	"fmt"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// 会话生命周期（`sessions.lifecycle`；与 data 侧 `facade.SessionLifecycle*` 同值）。
// 仅子聊天域有意义：chatting（进行中）/ ready（子 agent 建议结束，可逆）/ finished（用户拍板的唯一终态）。
const (
	SessionLifecycleChatting = "chatting"
	SessionLifecycleReady    = "ready"
	SessionLifecycleFinished = "finished"
)

// SessionKindSubSession 是**读侧**回退值：行缺 `kind` 键（历史行）且 `parent_id` 非空 → 视为
// `dsl_run` 派生的子会话（同 `wire.SessionFromWire` 的保守口径）。
const SessionKindSubSession = "sub_session"

// errMainSessionExists 是 EnsureSession 扫描命中已有根会话的内部哨兵。
var errMainSessionExists = errors.New("session: main exists")

// ── 会话行可选属性 ─────────────────────────────────────────────

// SessionAttrs 是 `sessions` 行的**可选属性列**（data 侧 `sessionRowFromEnsure` 的等价集）。
//
// 形状契约：**仅非空才写键** —— 空值不落键，普通会话行的形状与序列化口径逐字节不变。
type SessionAttrs struct {
	Lifecycle   string
	Agent       string
	ScenarioID  string
	LLM         string
	Purpose     string
	Goal        string
	Playbook    string
	Convergence string
	// Origin 执行主体标识（SANDBOX-WRITE-1 P4 / C11）：空 = 用户会话；`scheduler` = 定时任务。
	Origin string
}

// putTo 把非空属性写入行（键序固定；空值跳过）。
func (a SessionAttrs) putTo(rec store.Record) {
	for _, kv := range [...]struct {
		key string
		val string
	}{
		{"lifecycle", a.Lifecycle},
		{"agent", a.Agent},
		{"scenario_id", a.ScenarioID},
		{"llm", a.LLM},
		{"purpose", a.Purpose},
		{"goal", a.Goal},
		{"playbook", a.Playbook},
		{"convergence", a.Convergence},
		{"origin", a.Origin},
	} {
		if kv.val != "" {
			rec[kv.key] = kv.val
		}
	}
}

// ── EnsureSession ──────────────────────────────────────────────

// EnsureSessionCmd 幂等建会话（`DialogID` + `SessionID` 必填；对话库必须**已存在**）。
//
// 与 data 侧 `sessionEnsureInDialog` 同语义：已存在 → 不覆盖、不重复写入；缺失 → 写一行会话。
type EnsureSessionCmd struct {
	DialogID  string
	SessionID string
	// ParentSessionID 非空 = 子会话（写入 `sessions.parent_id`）。
	ParentSessionID string
	// Title 会话标题（"" → 取 SessionID，同 data 侧 `sessionRowFromEnsure`）。
	Title string
	// Kind 会话类型（"" → **不落 `kind` 键**，同 data 侧「仅非空才写键」）。
	Kind string
	// SessionAttrs 是会话行的可选属性列（仅非空才写键）。
	SessionAttrs
}

// EnsureSessionResult 是幂等结果。
//
// `Created=true` 只有首次落库（宿主据此决定是否广播 `session-new`；**组件不发事件**）。
type EnsureSessionResult struct {
	DialogID  string `json:"dialog_id"`
	SessionID string `json:"session_id"`
	Created   bool   `json:"created"`
}

// EnsureSession 幂等建会话：已存在 → 原样返回（`Created=false`，行**不变**，含 `updated_at`）；
// 缺失 → 写一行会话（字段形状同 data 侧 `sessionRowFromEnsure`）。
//
// 对话库**必须已存在**：缺失 → 报错（**不静默建空库**）。「判存在 + 主/父校验 + 插入」在
// **单事务**内完成（并发下不会覆盖：后到者看到已存在即放弃写入），并保证：
//   - 根会话（`parent_id == ""`）最多 1 个：库内已有其它根行 → `E_MAIN_LIMIT`；
//   - 子会话的父行必须存在且在同一对话库 → 否则 `E_SESSION_NOT_FOUND`。
func (c *Component) EnsureSession(cmd EnsureSessionCmd) (EnsureSessionResult, error) {
	if cmd.DialogID == "" {
		return EnsureSessionResult{}, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return EnsureSessionResult{}, Err(CodeSessionNotFound, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return EnsureSessionResult{}, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	created := false
	row := sessionRowFromEnsureCmd(cmd, c.nowStr())
	if err := sdb.Update(func(tx store.Tx) error {
		var cur store.Record
		ok, err := tx.Get("sessions", cmd.SessionID, &cur)
		if err != nil {
			return err
		}
		if ok {
			return nil // 已存在：不覆盖、不重复写入
		}
		if cmd.ParentSessionID == "" {
			// 根会话唯一：同一事务内扫描是否已有其它 parent_id=="" 行。
			existingMain := ""
			if err := tx.ForEach("sessions", func(k string, rec store.Record) error {
				if sval(rec["parent_id"]) == "" {
					existingMain = k
					return errMainSessionExists
				}
				return nil
			}); err != nil && !errors.Is(err, errMainSessionExists) {
				return err
			}
			if existingMain != "" {
				return Err(CodeMainLimit, "对话 %s 已有主会话 %s，不能再建根会话", cmd.DialogID, existingMain)
			}
		} else {
			// 子会话：父行必须存在（tx.Get 与插入同库，天然满足「同库」）。
			var parent store.Record
			has, err := tx.Get("sessions", cmd.ParentSessionID, &parent)
			if err != nil {
				return err
			}
			if !has {
				return Err(CodeSessionNotFound, "父会话 %s 不在对话 %s", cmd.ParentSessionID, cmd.DialogID)
			}
		}
		if err := tx.Insert("sessions", cmd.SessionID, row); err != nil {
			return err
		}
		created = true
		return nil
	}); err != nil {
		if CodeOf(err) != "" {
			return EnsureSessionResult{}, err
		}
		return EnsureSessionResult{}, Err(CodeBackend, "写 sessions: %v", err)
	}
	return EnsureSessionResult{DialogID: cmd.DialogID, SessionID: cmd.SessionID, Created: created}, nil
}

// sessionRowFromEnsureCmd 构造会话行（与 data 侧 `sessionRowFromEnsure` 同形状）：
// `parent_id` 恒写（顶层 = ""，与缺键在读取侧等价），`kind` 与 8 个可选列**仅非空才写键**。
func sessionRowFromEnsureCmd(cmd EnsureSessionCmd, now string) store.Record {
	rec := store.Record{
		"session_id": cmd.SessionID,
		"title":      firstNonEmpty(cmd.Title, cmd.SessionID),
		"created_at": now,
		"updated_at": now,
		"parent_id":  cmd.ParentSessionID,
	}
	if cmd.Kind != "" {
		rec["kind"] = cmd.Kind
	}
	cmd.SessionAttrs.putTo(rec)
	return rec
}

// ── GetSession ─────────────────────────────────────────────────

// GetSessionCmd 读单个会话行（`DialogID` + `SessionID` 必填）。
type GetSessionCmd struct {
	DialogID  string
	SessionID string
}

// Session 是 `sessions` 表一行的完整视图（字段映射与 data 侧 `wire.SessionFromWire` 同口径）。
//
// `Found=false` = 该会话不存在（**不是错误**）。上下文快照不在本表 → 见 `GetSnapshot`。
type Session struct {
	Found        bool   `json:"found"`
	ID           string `json:"session_id"`
	DialogID     string `json:"dialog_id"`
	Title        string `json:"title"`
	ParentID     string `json:"parent_id"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	LastActivity string `json:"last_activity,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Lifecycle    string `json:"lifecycle,omitempty"`
	Agent        string `json:"agent,omitempty"`
	ScenarioID   string `json:"scenario_id,omitempty"`
	LLM          string `json:"llm,omitempty"`
	Purpose      string `json:"purpose,omitempty"`
	Goal         string `json:"goal,omitempty"`
	Playbook     string `json:"playbook,omitempty"`
	Convergence  string `json:"convergence,omitempty"`
	Origin       string `json:"origin,omitempty"`
}

// GetSession 读会话行（不存在 → `Found=false`，不报错）。
func (c *Component) GetSession(cmd GetSessionCmd) (Session, error) {
	if cmd.DialogID == "" {
		return Session{}, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return Session{}, Err(CodeSessionNotFound, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return Session{}, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	rec, ok, err := sessionByID(sdb, cmd.SessionID)
	if err != nil {
		return Session{}, Err(CodeBackend, "读 sessions: %v", err)
	}
	if !ok {
		return Session{}, nil
	}
	return sessionFromRecord(cmd.DialogID, cmd.SessionID, rec), nil
}

// sessionFromRecord 把行映射为 Session（`wire.SessionFromWire` 的组件内等价实现）。
func sessionFromRecord(dialogID, sessionID string, rec store.Record) Session {
	s := Session{
		Found:        true,
		ID:           firstNonEmpty(sval(rec["session_id"]), sessionID),
		DialogID:     dialogID,
		Title:        sval(rec["title"]),
		ParentID:     sval(rec["parent_id"]),
		CreatedAt:    sval(rec["created_at"]),
		UpdatedAt:    sval(rec["updated_at"]),
		LastActivity: sval(rec["last_activity"]),
		Kind:         sval(rec["kind"]),
		Lifecycle:    sval(rec["lifecycle"]),
		Agent:        sval(rec["agent"]),
		ScenarioID:   sval(rec["scenario_id"]),
		LLM:          sval(rec["llm"]),
		Purpose:      sval(rec["purpose"]),
		Goal:         sval(rec["goal"]),
		Playbook:     sval(rec["playbook"]),
		Convergence:  sval(rec["convergence"]),
		Origin:       sval(rec["origin"]),
	}
	if s.Kind == "" && s.ParentID != "" {
		s.Kind = SessionKindSubSession
	}
	return s
}

// ── SetSessionLifecycle ────────────────────────────────────────

// SetSessionLifecycleCmd 改会话生命周期（只接受三态；行不存在 → 报错）。
type SetSessionLifecycleCmd struct {
	DialogID  string
	SessionID string
	Lifecycle string
}

// SetSessionLifecycle 只改 `lifecycle` + `updated_at`（UTC 纳秒固定 9 位），其余字段原样保留。
//
// 行不存在 → `E_SESSION_NOT_FOUND`（**不静默建行**）；非法取值 → `E_INVALID`（不落库）。
// 用 `UpdateIn` 单事务「读-改-写」：跨事务整行覆盖会与并发写（如 SetSnapshot 的同事务 RMW）互丢字段。
func (c *Component) SetSessionLifecycle(cmd SetSessionLifecycleCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return Err(CodeSessionNotFound, "session_id required")
	}
	switch cmd.Lifecycle {
	case SessionLifecycleChatting, SessionLifecycleReady, SessionLifecycleFinished:
	default:
		return Err(CodeInvalid, "lifecycle 非法: %q（chatting|ready|finished）", cmd.Lifecycle)
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	found := false
	now := c.nowStr()
	if err := sdb.Table("sessions").UpdateIn(cmd.SessionID, func(rec store.Record) store.Record {
		if len(rec) == 0 {
			return nil // 行不存在：放弃写入（不建残行）
		}
		found = true
		rec["lifecycle"] = cmd.Lifecycle
		rec["updated_at"] = now
		return rec
	}); err != nil {
		return Err(CodeBackend, "改会话生命周期: %v", err)
	}
	if !found {
		return Err(CodeSessionNotFound, "session %s 不在对话 %s", cmd.SessionID, cmd.DialogID)
	}
	return nil
}

// ── DeleteSession ──────────────────────────────────────────────

// DeleteSessionCmd 删会话（幂等）。
//
//   - 主 session（`parent_id == ""`）→ 删整对话：`dialogs` 目录行 + 对话库文件（经可选端口
//     `store.DialogPurger`）。**清活动位与 MQ 广播不在组件内做**（宿主编排，见文件头）。
//   - 子会话 → 库内单事务级联删 `sessions` / `snapshot` / `turns` / `messages` / `inbox_items`。
type DeleteSessionCmd struct {
	DialogID  string
	SessionID string
}

// DeleteSession 删会话；不存在视为成功（幂等）。
func (c *Component) DeleteSession(cmd DeleteSessionCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return Err(CodeSessionNotFound, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		// 对话库缺失 = 整对话已删（幂等）→ 不再改任何数据，直接成功。
		// 目录行仍在 → 库缺失属异常（损坏 / 被外部删），报错上抛（2G §3.3，不静默当成功）。
		exists, rowErr := c.dialogRowExists(cmd.DialogID)
		if rowErr != nil {
			return Err(CodeBackend, "读 dialogs 行: %v", rowErr)
		}
		if exists {
			return c.mapOpenErr(err, cmd.DialogID)
		}
		return nil
	}

	rec, ok, err := sessionByID(sdb, cmd.SessionID)
	if err != nil {
		release()
		return Err(CodeBackend, "读 sessions: %v", err)
	}
	if !ok {
		// 会话行不存在 = 已删（幂等）；仍收敛该 session 的 inbox 孤儿行（同 data 侧口径：
		// 历史遗留 / 旧版本先删会话留下的无主行，避免长期占空间）。
		err := deleteRowsBySessionIn(sdb, "inbox_items", cmd.SessionID)
		release()
		if err != nil {
			return Err(CodeBackend, "清 inbox 孤儿行: %v", err)
		}
		return nil
	}

	if sval(rec["parent_id"]) == "" {
		// 主 session = 对话本体：删整对话（目录行 + 库文件）。
		// 能力探测必须在**任何写入之前**：端口未实现 → 一行数据都不动。
		purger, supported := c.store.(store.DialogPurger)
		release() // 删库文件前必须先释放对话库句柄
		if !supported {
			return Err(CodeUnsupported, "删主 session = 删整对话，但存储端口 %T 未实现 store.DialogPurger", c.store)
		}
		if err := purger.PurgeDialog(cmd.DialogID); err != nil {
			return Err(CodeBackend, "删整对话: %v", err)
		}
		return nil
	}

	// 子会话：库内单事务级联（任一行失败整体回滚）。
	err = sdb.Update(func(tx store.Tx) error {
		if err := deleteInTx(tx, "sessions", cmd.SessionID); err != nil {
			return err
		}
		if err := deleteInTx(tx, "snapshot", cmd.SessionID); err != nil { // snapshot 主键 = session_id
			return err
		}
		for _, table := range []string{"turns", "messages", "inbox_items"} {
			if err := deleteRowsBySessionTx(tx, table, cmd.SessionID); err != nil {
				return err
			}
		}
		return nil
	})
	release()
	if err != nil {
		return Err(CodeBackend, "删会话级联: %v", err)
	}
	return nil
}

// dialogRowExists 判定对话目录行是否存在（删主 session 的幂等判定）。
func (c *Component) dialogRowExists(dialogID string) (bool, error) {
	cat, release, err := c.catalog()
	if err != nil {
		return false, err
	}
	defer release()
	_, ok, err := getDialogRow(cat, dialogID)
	return ok, err
}

// deleteInTx 事务内删单行（不存在视为已删，幂等）。
func deleteInTx(tx store.Tx, table, key string) error {
	if err := tx.Delete(table, key); err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("delete %s/%s: %w", table, key, err)
	}
	return nil
}

// deleteRowsBySessionTx 事务内按 `session_id` 批删某表的行（先收集键再删；同 data 侧 `deleteBySessionIn`）。
func deleteRowsBySessionTx(tx store.Tx, table, sessionID string) error {
	var keys []string
	if err := tx.ForEach(table, func(k string, rec store.Record) error {
		if sval(rec["session_id"]) == sessionID {
			keys = append(keys, k)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("query %s: %w", table, err)
	}
	for _, k := range keys {
		if err := tx.Delete(table, k); err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("delete %s/%s: %w", table, k, err)
		}
	}
	return nil
}

// deleteRowsBySessionIn 单事务批删（无外层事务时的写法；幂等分支的 inbox 收敛用）。
func deleteRowsBySessionIn(db store.DB, table, sessionID string) error {
	return db.Update(func(tx store.Tx) error { return deleteRowsBySessionTx(tx, table, sessionID) })
}
