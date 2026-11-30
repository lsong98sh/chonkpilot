// ask.go —— 未答 ask 回查（SESSION-COMP-1 P4-2 批次 D）。
//
// 口径与数据面 `AskPending` / `askPendingIn` **逐字等价**：
//   - 来源 = `messages` 中 `ask_id` 非空的行（**不建 ask 表**）；
//   - `AskID` 精确回查（含已终态）→ **命中首条即收**；
//   - `PendingOnly` 只对 `AskID` 为空的扫描生效（非终态 = 空 / pending / running / provisional）；
//   - 返回原始行（DTO 整形与排序留在门面）。
package sessioncomponent

import (
	"errors"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// errAskScanHit 是「AskID 精确回查命中首条 → 结束扫描」的内部哨兵。
var errAskScanHit = errors.New("session: ask scan hit")

// AskPendingCmd 回查 ask 行（`DialogID` 必填；`AskID` 空 = 按 PendingOnly 过滤）。
type AskPendingCmd struct {
	DialogID    string
	AskID       string
	PendingOnly bool
}

// AskPending 返回带 `ask_id` 的消息原始行（桶序遍历，与数据面同序）。
func (c *Component) AskPending(cmd AskPendingCmd) ([]store.Record, error) {
	if cmd.DialogID == "" {
		return nil, Err(CodeDialogRequired, "dialog_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return nil, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	items := make([]store.Record, 0, 4)
	err = sdb.Table("messages").ForEach(func(_ string, r store.Record) error {
		askID := sval(r["ask_id"])
		if askID == "" {
			return nil
		}
		if cmd.AskID != "" && askID != cmd.AskID {
			return nil
		}
		status := sval(r["tool_call_status"])
		if cmd.AskID == "" && cmd.PendingOnly && !askNonTerminal(status) {
			return nil
		}
		items = append(items, r)
		if cmd.AskID != "" {
			return errAskScanHit
		}
		return nil
	})
	if err != nil && !errors.Is(err, errAskScanHit) {
		return nil, Err(CodeBackend, "扫描 ask 行: %v", err)
	}
	return items, nil
}

// askNonTerminal 非终态判定（与 tool_call_status 生命周期一致）。
func askNonTerminal(status string) bool {
	switch status {
	case "", "pending", "running", "provisional":
		return true
	}
	return false
}
