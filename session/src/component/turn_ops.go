// turn_ops.go —— 轮次域补充 API（SESSION-COMP-1 P4-2 批次「turn/message」第一步）：
// TurnSetSummary / TurnComplete。
//
// 口径与既有数据面（data 侧 `TurnSetSummary` / `TurnComplete`）逐字等价：
//   - 单事务 RMW（读-改-写），行不存在 → 放弃写入（不建残行）；
//   - `updated_at` 用组件统一的 UTC 纳秒固定 9 位；
//   - token 预存为**指针**：nil = 本次不写该键（避免把"未提供"写成 0）。
package component

import (
	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// 轮次终态白名单（与数据面 validate.turnStatusValid 同集）。
var turnStatusWhitelist = map[string]bool{
	"running": true, "done": true, "complete": true, "incomplete": true,
	"error": true, "interrupted": true, "cancelled": true,
}

// TurnSetSummaryCmd 写 / 更新某轮摘要（有值 = 该轮已被压缩）。
type TurnSetSummaryCmd struct {
	DialogID string
	TurnID   string
	Summary  string
}

// TurnSetSummary 写轮次摘要（行不存在 → 不写、不建残行）。
func (c *Component) TurnSetSummary(cmd TurnSetSummaryCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.TurnID == "" {
		return Err(CodeTurnNotFound, "turn_id required")
	}
	sdb, release, err := c.openDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	now := c.nowStr()
	if err := sdb.Table("turns").UpdateIn(cmd.TurnID, func(rec store.Record) store.Record {
		if len(rec) == 0 {
			return nil
		}
		rec["summary"] = cmd.Summary
		rec["updated_at"] = now
		return rec
	}); err != nil {
		return Err(CodeBackend, "写轮次摘要: %v", err)
	}
	return nil
}

// TurnCompleteCmd 轮次终态写入（保留原字段，只更新状态侧；token 为 nil = 不写该键）。
type TurnCompleteCmd struct {
	DialogID     string
	TurnID       string
	Status       string
	FinishReason string
	FullTokens   *int
	BriefTokens  *int
}

// TurnComplete 结束轮次（写 status / finish_reason / 可选 token；行不存在 → 不写）。
func (c *Component) TurnComplete(cmd TurnCompleteCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.TurnID == "" {
		return Err(CodeTurnNotFound, "turn_id required")
	}
	if cmd.Status == "" {
		return Err(CodeInvalid, "status required")
	}
	if !turnStatusWhitelist[cmd.Status] {
		return Err(CodeInvalid, "turn status 非法: %q", cmd.Status)
	}
	sdb, release, err := c.openDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	now := c.nowStr()
	if err := sdb.Table("turns").UpdateIn(cmd.TurnID, func(rec store.Record) store.Record {
		if len(rec) == 0 {
			return nil
		}
		rec["status"] = cmd.Status
		rec["finish_reason"] = cmd.FinishReason
		if cmd.FullTokens != nil {
			rec["full_tokens"] = *cmd.FullTokens
		}
		if cmd.BriefTokens != nil {
			rec["brief_tokens"] = *cmd.BriefTokens
		}
		rec["updated_at"] = now
		return rec
	}); err != nil {
		return Err(CodeBackend, "写轮次终态: %v", err)
	}
	return nil
}
