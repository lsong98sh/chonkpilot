// history.go —— 历史分页（SESSION-COMP-1 P4-2 批次 A：`TurnHistory`）。
//
// 口径与数据面 `TurnHistory`（`data-session-history`）**逐字等价**：
//   - 轮次按 `created_at` 升序取全量，再从最新往回累计到分页目标（缺省 50 条 / 200KB）；
//   - 每轮消息按 `turn_id` 单查（≤ messagePerTurnCap），轮内 `created_at` 升序；
//   - `before_turn_id` 命中轮及其之后（更新）的轮次全部跳过；
//   - 累计已达标才置 `has_more`（达标即停，与既有判定同序）。
//
// 返回**原始行**（`store.Record`）：视图整形（tool_pair 卡片字段、思维链截断等）留在门面
// 翻译层（data `messageViewToFacade`），两侧共用同一套 kernel helper —— 避免组件内再实现一份
// 与 wire 形状耦合的视图逻辑（23 §7「门面 = 翻译层」）。
package sessioncomponent

import (
	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// messagePerTurnCap 单轮消息读取上限（与数据面同值）。
const messagePerTurnCap = 500

// TurnHistoryCmd 读会话历史分页（`DialogID` + `SessionID` 必填）。
type TurnHistoryCmd struct {
	DialogID       string
	SessionID      string
	BeforeTurnID   string
	TargetMessages int // <=0 → 50
	TargetBytes    int // <=0 → 200KB
}

// TurnHistoryResult 是分页结果：`Turns` 升序；`Messages` 按轮序、轮内升序的原始行。
type TurnHistoryResult struct {
	Turns    []store.Record `json:"turns"`
	Messages []store.Record `json:"messages"`
	HasMore  bool           `json:"has_more"`
}

// TurnHistory 读会话历史分页（对话库必须已存在：读路径不建库）。
func (c *Component) TurnHistory(cmd TurnHistoryCmd) (TurnHistoryResult, error) {
	if cmd.DialogID == "" {
		return TurnHistoryResult{}, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.SessionID == "" {
		return TurnHistoryResult{}, Err(CodeSessionNotFound, "session_id required")
	}
	targetMessages := cmd.TargetMessages
	if targetMessages <= 0 {
		targetMessages = 50
	}
	targetBytes := cmd.TargetBytes
	if targetBytes <= 0 {
		targetBytes = 200 * 1024
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return TurnHistoryResult{}, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()

	turnRecs, _, err := sdb.Table("turns").Query(store.Query{
		Where:   store.Record{"session_id": cmd.SessionID},
		OrderBy: "created_at",
	})
	if err != nil {
		return TurnHistoryResult{}, Err(CodeBackend, "query turns: %v", err)
	}

	byTurn := make(map[string][]store.Record)
	var selected []store.Record
	accMessages, accBytes, hasMore := 0, 0, false
	skip := cmd.BeforeTurnID != ""
	for i := len(turnRecs) - 1; i >= 0; i-- {
		t := turnRecs[i]
		if skip {
			if turnIDOf(t) == cmd.BeforeTurnID {
				skip = false
			}
			continue
		}
		if accMessages >= targetMessages || accBytes >= targetBytes {
			hasMore = true
			break
		}
		tid := turnIDOf(t)
		if _, loaded := byTurn[tid]; !loaded {
			recs, _, err := sdb.Table("messages").Query(store.Query{
				Where:   store.Record{"turn_id": tid},
				OrderBy: "created_at", Limit: messagePerTurnCap,
			})
			if err != nil {
				return TurnHistoryResult{}, Err(CodeBackend, "query messages: %v", err)
			}
			byTurn[tid] = recs
		}
		cnt, sz := turnStats(byTurn, tid)
		selected = append(selected, t)
		accMessages += cnt
		accBytes += sz
	}
	for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
		selected[i], selected[j] = selected[j], selected[i]
	}
	if skip {
		return TurnHistoryResult{}, Err(CodeTurnNotFound, "before_turn_id %s 不在会话 %s 的历史中", cmd.BeforeTurnID, cmd.SessionID)
	}

	res := TurnHistoryResult{Turns: make([]store.Record, 0, len(selected)), HasMore: hasMore}
	res.Turns = append(res.Turns, selected...)
	for _, t := range selected {
		res.Messages = append(res.Messages, byTurn[turnIDOf(t)]...)
	}
	return res, nil
}

// turnIDOf 取 turn 记录 id（turn_id 优先，回落桶主键）。
func turnIDOf(r store.Record) string {
	if id := sval(r["turn_id"]); id != "" {
		return id
	}
	return sval(r[store.KeyField])
}

// turnStats 统计一轮的消息数与内容字节（content + brief 长度和）。
func turnStats(byTurn map[string][]store.Record, turnID string) (int, int) {
	cnt, sz := 0, 0
	for _, m := range byTurn[turnID] {
		cnt++
		sz += len(sval(m["content"]))
		sz += len(sval(m["brief"]))
	}
	return cnt, sz
}
