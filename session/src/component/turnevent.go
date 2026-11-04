// turnevent.go —— 轮次事件（`turn_events`，SESSION-COMP-1 P4-2 批次 D）。
//
// 口径与数据面 `TurnEventAppend` / `TurnEventCleanup` **逐字等价**：
//   - 主键 = `<turn_id>/<seq 12 位零填充>`（同 turn 按 seq 字典序 = 数值序）；
//   - 写入幂等：同 turn+seq 已存在且 type 一致 → 成功；type 不一致 → 失败；
//   - 清理：由调用方给出「终态且超期」的 turn id 集合，本方法**单事务批删**其全部事件；
//   - 表在**目录库（prjusr）**，不随对话库切分（与数据面同口径）。
package component

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

const turnEventTable = "turn_events"

// turnEventKey 生成事件主键（turn 内按 seq 字典序 = 数值序）。
func turnEventKey(turnID string, seq uint64) string {
	return fmt.Sprintf("%s/%012d", turnID, seq)
}

// TurnEventAppendCmd 追加一条事件（字段校验留门面）。
type TurnEventAppendCmd struct {
	SessionID string
	TurnID    string
	Seq       uint64
	Type      string
	At        string
	Payload   json.RawMessage
}

// TurnEventAppend 追加（幂等；同 seq 不同类型 → 错误）。
func (c *Component) TurnEventAppend(cmd TurnEventAppendCmd) error {
	if strings.TrimSpace(cmd.TurnID) == "" {
		return Err(CodeInvalid, "turn_id required")
	}
	if strings.Contains(cmd.TurnID, "/") {
		return Err(CodeInvalid, "turn_id must not contain '/'")
	}
	if cmd.Seq == 0 {
		return Err(CodeInvalid, "seq must be > 0")
	}
	if strings.TrimSpace(cmd.Type) == "" {
		return Err(CodeInvalid, "type required")
	}
	cat, release, err := c.catalog()
	if err != nil {
		return Err(CodeBackend, "打开目录库: %v", err)
	}
	defer release()

	key := turnEventKey(cmd.TurnID, cmd.Seq)
	var existing store.Record
	if ok, err := cat.Table(turnEventTable).Get(key, &existing); err != nil {
		return Err(CodeBackend, "读事件: %v", err)
	} else if ok {
		if got := sval(existing["type"]); got != cmd.Type {
			return Err(CodeInvalid, "seq %d already used by %q (want %q)", cmd.Seq, got, cmd.Type)
		}
		return nil // 幂等
	}

	at := cmd.At
	if at == "" {
		at = c.nowTime().Format(time.RFC3339Nano)
	}
	rec := store.Record{
		"session_id": cmd.SessionID,
		"turn_id":    cmd.TurnID,
		"seq":        cmd.Seq,
		"type":       cmd.Type,
		"at":         at,
	}
	if len(cmd.Payload) > 0 {
		rec["payload"] = cmd.Payload
	}
	if err := cat.Table(turnEventTable).Insert(key, rec); err != nil {
		return Err(CodeBackend, "写事件: %v", err)
	}
	return nil
}

// TurnEventCleanupCmd 删除给定 turn 集合的全部事件（`OldTurnIDs` 由调用方判定）。
type TurnEventCleanupCmd struct {
	OldTurnIDs map[string]bool
}

// TurnEventCleanup 单事务批删；返回删除条数（要么全删、要么一条不删）。
func (c *Component) TurnEventCleanup(cmd TurnEventCleanupCmd) (int, error) {
	if len(cmd.OldTurnIDs) == 0 {
		return 0, nil
	}
	cat, release, err := c.catalog()
	if err != nil {
		return 0, Err(CodeBackend, "打开目录库: %v", err)
	}
	defer release()
	var keys []string
	if err := cat.Table(turnEventTable).ForEach(func(k string, rec store.Record) error {
		if cmd.OldTurnIDs[sval(rec["turn_id"])] {
			keys = append(keys, k)
		}
		return nil
	}); err != nil {
		return 0, Err(CodeBackend, "扫描事件: %v", err)
	}
	deleted := 0
	if err := cat.Update(func(tx store.Tx) error {
		for _, k := range keys {
			if err := tx.Delete(turnEventTable, k); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			deleted++
		}
		return nil
	}); err != nil {
		return 0, Err(CodeBackend, "批删事件: %v", err)
	}
	return deleted, nil
}
