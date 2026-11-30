// inbox.go —— 收件箱（`inbox_items`）与 next_run 计数器（SESSION-COMP-1 P4-2 批次 B）。
//
// 口径与数据面 `InboxAppend` / `InboxList` / `InboxCommit` / `InboxUpdate` 与
// `SessionNextRun*` **逐字等价**：
//   - 追加：**单事务**内「幂等键命中 + pending 计数 + 插入」（并发 append 不会突破 50 上限 /
//     幂等键竞态）；命中即返回既有主键；每会话 pending 上限 50；主键 = `I` + UTC 时间 +
//     微秒 + 4 位随机（同数据面口径）；
//   - 消费：**单事务**内「幂等插入消息（键 = `M-INBOX-<inbox_id>`）+ 置 consumed」；
//     discarded 拒绝；会话 id 缺省取 inbox 行；
//   - 列表：返回原始行（DTO 整形留门面）；排序 created_at 升序；
//   - next_run：判上限 + 自增 / 归零 / 减一均是单事务 RMW；计数**仅 > 0 才写键**。
package sessioncomponent

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"time"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
	"github.com/lsong98sh/chonkpilot-util/jsonval"
)

const (
	inboxTable = "inbox_items"
	// InboxSourceLLM 是 `source` 的唯一合法取值（模型经 `next_run` 登记）。
	InboxSourceLLM = "llm"
	// inboxMaxPending 是单会话 pending 上限。
	inboxMaxPending = 50
	// nextRunCountKey 是 sessions 行的计数器键名。
	nextRunCountKey = "next_run_count"
)

// 收件箱消费的明确失败（门面映射为既有错误文案，不改变消息面）。
var (
	// ErrInboxFull 单会话 pending 已达上限。
	ErrInboxFull = errors.New("inbox: full")
	// ErrInboxNotFound 目标 inbox 行不存在。
	ErrInboxNotFound = errors.New("inbox: not found")
	// ErrInboxDiscarded 已丢弃的 inbox 不可消费。
	ErrInboxDiscarded = errors.New("inbox: discarded")
)

// errInboxScanHit 是「幂等键命中 → 提前结束扫描」的内部哨兵。
var errInboxScanHit = errors.New("inbox: idempotency hit")

// ── 追加 ───────────────────────────────────────────────────────

// InboxAppendCmd 追加一条待处理发送（字段校验留门面）。
type InboxAppendCmd struct {
	DialogID       string
	SessionID      string
	TurnID         string
	Type           string
	Content        string
	LLM            string
	Think          any
	Effort         any
	ScenarioID     string
	IdempotencyKey string
	Source         string
}

// InboxAppend 追加（幂等键命中 → 返回既有主键；pending 满 → ErrInboxFull）。
//
// 原子性（2026-11-16 inbox 架构整理）：幂等键扫描、pending 计数与插入在**同一写事务**内完成。
// 此前 ForEach 与 Insert 分属两个事务，并发 append 可同时看到 pending=49 而双双写入（突破 50
// 上限 / 幂等键竞态）；单事务把「查重 + 计上限 + 写入」串行化。主键碰撞仍按 store.ErrExists
// 在同一事务内换键重试。
func (c *Component) InboxAppend(cmd InboxAppendCmd) (string, error) {
	if cmd.DialogID == "" {
		return "", Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return "", Err(CodeInvalid, "session_id required")
	}
	if !llmtypes.InboxTypeDurable(llmtypes.InboxType(cmd.Type)) {
		return "", Err(CodeInvalid, "inbox type 非法: %q（insert|next_turn）", cmd.Type)
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return "", c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()

	id := ""
	err = sdb.Update(func(tx store.Tx) error {
		pending := 0
		idemHit := ""
		scanErr := tx.ForEach(inboxTable, func(k string, rec store.Record) error {
			if sval(rec["session_id"]) != cmd.SessionID {
				return nil
			}
			if cmd.IdempotencyKey != "" && sval(rec["idempotency_key"]) == cmd.IdempotencyKey {
				idemHit = k
				return errInboxScanHit
			}
			if sval(rec["status"]) == llmtypes.InboxStatusPending {
				pending++
			}
			return nil
		})
		if scanErr != nil && !errors.Is(scanErr, errInboxScanHit) {
			return fmt.Errorf("扫描收件箱: %w", scanErr)
		}
		if idemHit != "" {
			id = idemHit
			return nil
		}
		if pending >= inboxMaxPending {
			return ErrInboxFull
		}

		rec := store.Record{
			"session_id": cmd.SessionID,
			"type":       cmd.Type,
			"content":    cmd.Content,
			"status":     llmtypes.InboxStatusPending,
			"created_at": c.nowStr(),
		}
		if cmd.TurnID != "" {
			rec["turn_id"] = cmd.TurnID
		}
		if cmd.LLM != "" {
			rec["llm"] = cmd.LLM
		}
		if cmd.Think != nil {
			rec["think"] = cmd.Think
		}
		if cmd.Effort != nil {
			rec["effort"] = cmd.Effort
		}
		if cmd.ScenarioID != "" {
			rec["scenario_id"] = cmd.ScenarioID
		}
		if cmd.IdempotencyKey != "" {
			rec["idempotency_key"] = cmd.IdempotencyKey
		}
		if cmd.Source != "" {
			rec["source"] = cmd.Source
		}
		// 主键 = 时间（秒+微秒）+ 4 位随机；固定时钟 / 高并发下仍有极小概率碰撞 →
		// 命中 store.ErrExists 时在同一事务内换键重试（同一 rec，不改语义）。
		const keyAttempts = 8
		var lastErr error
		for attempt := 0; attempt < keyAttempts; attempt++ {
			key, kerr := newInboxKey(c.nowTime())
			if kerr != nil {
				return fmt.Errorf("生成 inbox 主键: %w", kerr)
			}
			if ierr := tx.Insert(inboxTable, key, rec); ierr != nil {
				if errors.Is(ierr, store.ErrExists) {
					lastErr = ierr
					continue
				}
				return fmt.Errorf("写收件箱: %w", ierr)
			}
			id = key
			return nil
		}
		return fmt.Errorf("写收件箱: 主键冲突（重试 %d 次仍重复）: %w", keyAttempts, lastErr)
	})
	if errors.Is(err, ErrInboxFull) {
		return "", ErrInboxFull
	}
	if err != nil {
		return "", Err(CodeBackend, "%v", err)
	}
	return id, nil
}

// newInboxKey 生成 inbox 主键：I + UTC 时间戳 + 微秒 + 4 位随机（与数据面同口径）。
func newInboxKey(now time.Time) (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("gen inbox key: %w", err)
	}
	n := (int(b[0])<<8 | int(b[1])) % 10000
	return fmt.Sprintf("I%s%06d%04d", now.Format("20060102150405"), now.Nanosecond()/1000, n), nil
}

// ── 列表 ───────────────────────────────────────────────────────

// InboxListCmd 按会话读 inbox 行（`Status` 空 = pending；`all` = 不过滤）。
type InboxListCmd struct {
	DialogID  string
	SessionID string
	Status    string
}

// InboxList 返回原始行（按 created_at 升序；DTO 整形留门面）。
func (c *Component) InboxList(cmd InboxListCmd) ([]store.Record, error) {
	if cmd.DialogID == "" {
		return nil, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return nil, Err(CodeInvalid, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return nil, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	status := cmd.Status
	if status == "" {
		status = llmtypes.InboxStatusPending
	}
	where := store.Record{"session_id": cmd.SessionID}
	if status != "all" {
		where["status"] = status
	}
	recs, _, err := sdb.Table(inboxTable).Query(store.Query{Where: where})
	if err != nil {
		return nil, Err(CodeBackend, "读收件箱: %v", err)
	}
	sort.SliceStable(recs, func(i, j int) bool {
		return sval(recs[i]["created_at"]) < sval(recs[j]["created_at"])
	})
	return recs, nil
}

// ── 消费 ───────────────────────────────────────────────────────

// InboxCommitCmd 原子消费一条 inbox：`Message` 为门面已构造好的 messages 行（不含 `inbox_id`）。
type InboxCommitCmd struct {
	DialogID  string
	InboxID   string
	TurnID    string
	SessionID string
	Message   store.Record
}

// InboxCommit 同事务「幂等插入消息 + 置 consumed」，返回消息主键。
//
// 只使用 inbox 行的 `session_id`；调用方给的 session_id / turn_id 与行不一致 → E_INVALID。
// 仅 pending 可消费：consumed 幂等返回消息主键（不重复落库），discarded 拒绝。
func (c *Component) InboxCommit(cmd InboxCommitCmd) (string, error) {
	if cmd.DialogID == "" {
		return "", Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.InboxID == "" {
		return "", Err(CodeInvalid, "inbox_id required")
	}
	if cmd.TurnID == "" {
		return "", Err(CodeInvalid, "turn_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return "", c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	key := "M-INBOX-" + cmd.InboxID
	now := c.nowStr()
	err = sdb.Update(func(tx store.Tx) error {
		var inbox store.Record
		ok, err := tx.Get(inboxTable, cmd.InboxID, &inbox)
		if err != nil {
			return err
		}
		if !ok {
			return ErrInboxNotFound
		}
		rowSession := sval(inbox["session_id"])
		if cmd.SessionID != "" && cmd.SessionID != rowSession {
			return Err(CodeInvalid, "session_id 与 inbox 行不一致（行=%s 请求=%s）", rowSession, cmd.SessionID)
		}
		if rowTurn := sval(inbox["turn_id"]); rowTurn != "" && rowTurn != cmd.TurnID {
			return Err(CodeInvalid, "turn_id 与 inbox 行不一致（行=%s 请求=%s）", rowTurn, cmd.TurnID)
		}
		switch llmtypes.InboxStatus(sval(inbox["status"])) {
		case llmtypes.InboxStatusDiscarded:
			return ErrInboxDiscarded
		case llmtypes.InboxStatusConsumed:
			return nil // 幂等：消息已在首次消费时落库
		case llmtypes.InboxStatusPending:
			// 继续消费
		default:
			return Err(CodeInvalid, "inbox status 非法: %q", sval(inbox["status"]))
		}
		if _, ok, err := getRow(tx, "messages", key); err != nil {
			return err
		} else if !ok {
			rec := store.Record{}
			for k, v := range cmd.Message {
				rec[k] = v
			}
			rec["session_id"] = rowSession
			rec["turn_id"] = cmd.TurnID
			rec["inbox_id"] = cmd.InboxID
			if _, has := rec["created_at"]; !has {
				rec["created_at"] = now
			}
			if err := tx.Insert("messages", key, rec); err != nil {
				return err
			}
		}
		inbox["status"] = llmtypes.InboxStatusConsumed
		inbox["updated_at"] = now
		return tx.Put(inboxTable, cmd.InboxID, inbox)
	})
	switch {
	case errors.Is(err, ErrInboxNotFound), errors.Is(err, ErrInboxDiscarded):
		return "", err
	case CodeOf(err) != "":
		return "", err
	case err != nil:
		return "", Err(CodeBackend, "消费收件箱: %v", err)
	}
	return key, nil
}

// ── 更新（状态迁移与类型仍按本组件白名单校验）──────────────────────

// InboxUpdateCmd 更新 inbox 行（空字段 = 不改）。
type InboxUpdateCmd struct {
	DialogID string
	ID       string
	Status   string
	Type     string
	TurnID   string
	Content  string
}

// InboxUpdate 单事务 RMW：行不存在 → E_TURN_NOT_FOUND（沿用现有码，不静默成功）。
//
// 状态迁移只允许 pending → consumed / discarded；其它迁移 → E_INVALID。
// 非状态的字段更新（type / turn_id / content）仍允许。
func (c *Component) InboxUpdate(cmd InboxUpdateCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.ID == "" {
		return Err(CodeInvalid, "inbox_id required")
	}
	if cmd.Type != "" && !llmtypes.InboxTypeDurable(llmtypes.InboxType(cmd.Type)) {
		return Err(CodeInvalid, "inbox type 非法: %q（insert|next_turn）", cmd.Type)
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	now := c.nowStr()
	found, invalid := false, false
	invalidMsg := ""
	if err := sdb.Table(inboxTable).UpdateIn(cmd.ID, func(cur store.Record) store.Record {
		if len(cur) == 0 {
			return nil
		}
		found = true
		if cmd.Status != "" {
			target := llmtypes.InboxStatus(cmd.Status)
			if target != llmtypes.InboxStatusConsumed && target != llmtypes.InboxStatusDiscarded {
				invalid, invalidMsg = true, fmt.Sprintf("inbox status 非法: %q（consumed|discarded）", cmd.Status)
				return nil
			}
			if llmtypes.InboxStatus(sval(cur["status"])) != llmtypes.InboxStatusPending {
				invalid, invalidMsg = true, fmt.Sprintf("inbox 状态不可迁移: %s → %s", sval(cur["status"]), cmd.Status)
				return nil
			}
			cur["status"] = cmd.Status
		}
		if cmd.Type != "" {
			cur["type"] = cmd.Type
		}
		if cmd.TurnID != "" {
			cur["turn_id"] = cmd.TurnID
		}
		if cmd.Content != "" {
			cur["content"] = cmd.Content
		}
		cur["updated_at"] = now
		return cur
	}); err != nil {
		return Err(CodeBackend, "更新收件箱: %v", err)
	}
	if !found {
		return Err(CodeTurnNotFound, "inbox 行不存在: %s", cmd.ID)
	}
	if invalid {
		return Err(CodeInvalid, "%s", invalidMsg)
	}
	return nil
}

// ── next_run 计数器 ────────────────────────────────────────────

// NextRunCheckAndAddCmd 判上限 + 自增（`Max <= 0` = 关闭，不自增）。
type NextRunCheckAndAddCmd struct {
	DialogID  string
	SessionID string
	Max       int
}

// NextRunCheckAndAddResult 是判定结果（`Found=false` = 会话不存在）。
type NextRunCheckAndAddResult struct {
	Count   int  `json:"count"`
	Allowed bool `json:"allowed"`
	Found   bool `json:"found"`
}

// NextRunCheckAndAdd 单事务「判上限 + 自增」。
func (c *Component) NextRunCheckAndAdd(cmd NextRunCheckAndAddCmd) (NextRunCheckAndAddResult, error) {
	if cmd.DialogID == "" {
		return NextRunCheckAndAddResult{}, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return NextRunCheckAndAddResult{}, Err(CodeInvalid, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return NextRunCheckAndAddResult{}, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	res := NextRunCheckAndAddResult{Found: true}
	if err := sdb.Table("sessions").UpdateIn(cmd.SessionID, func(rec store.Record) store.Record {
		if len(rec) == 0 {
			res.Found = false
			return nil
		}
		cur := jsonval.Int(rec[nextRunCountKey])
		if cmd.Max <= 0 || cur >= cmd.Max {
			res.Count, res.Allowed = cur, false
			return nil
		}
		cur++
		res.Count, res.Allowed = cur, true
		rec[nextRunCountKey] = cur
		return rec
	}); err != nil {
		return NextRunCheckAndAddResult{}, Err(CodeBackend, "next_run 自增: %v", err)
	}
	return res, nil
}

// NextRunResetCmd 计数器归零（会话不存在 → 幂等成功）。
type NextRunResetCmd struct {
	DialogID  string
	SessionID string
}

// NextRunReset 归零（已是 0 → 不写键，保持行形状）。
func (c *Component) NextRunReset(cmd NextRunResetCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return Err(CodeInvalid, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	if err := sdb.Table("sessions").UpdateIn(cmd.SessionID, func(rec store.Record) store.Record {
		if len(rec) == 0 {
			return nil
		}
		if jsonval.Int(rec[nextRunCountKey]) == 0 {
			return nil
		}
		delete(rec, nextRunCountKey)
		return rec
	}); err != nil {
		return Err(CodeBackend, "next_run 归零: %v", err)
	}
	return nil
}

// NextRunGetCmd 读当前计数。
type NextRunGetCmd struct {
	DialogID  string
	SessionID string
}

// NextRunGet 读计数（会话不存在 / 未写键 → 0）。
func (c *Component) NextRunGet(cmd NextRunGetCmd) (int, error) {
	if cmd.DialogID == "" {
		return 0, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return 0, Err(CodeInvalid, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return 0, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	var rec store.Record
	ok, err := sdb.Table("sessions").Get(cmd.SessionID, &rec)
	if err != nil {
		return 0, Err(CodeBackend, "读 sessions: %v", err)
	}
	if !ok {
		return 0, nil
	}
	return jsonval.Int(rec[nextRunCountKey]), nil
}

// NextRunDecCmd 计数器补偿 -1（不小于 0）。
type NextRunDecCmd struct {
	DialogID  string
	SessionID string
}

// NextRunDec 减一（归零即删键；行缺失 → 0）。
func (c *Component) NextRunDec(cmd NextRunDecCmd) (int, error) {
	if cmd.DialogID == "" {
		return 0, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return 0, Err(CodeInvalid, "session_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return 0, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	count := 0
	if err := sdb.Table("sessions").UpdateIn(cmd.SessionID, func(rec store.Record) store.Record {
		if len(rec) == 0 {
			return nil
		}
		cur := jsonval.Int(rec[nextRunCountKey])
		if cur <= 0 {
			count = 0
			return nil
		}
		cur--
		count = cur
		if cur == 0 {
			delete(rec, nextRunCountKey)
		} else {
			rec[nextRunCountKey] = cur
		}
		return rec
	}); err != nil {
		return 0, Err(CodeBackend, "next_run 减一: %v", err)
	}
	return count, nil
}

// getRow 事务内读一行（存在性判定用）。
func getRow(tx store.Tx, table, key string) (store.Record, bool, error) {
	var rec store.Record
	ok, err := tx.Get(table, key, &rec)
	return rec, ok, err
}
