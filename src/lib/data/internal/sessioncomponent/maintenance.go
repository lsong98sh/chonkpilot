// maintenance.go —— 启动清理（SESSION-COMP-1 P4-2 批次 A：`TurnCleanupStale`）。
//
// 口径与数据面 `TurnCleanupStale` / `cleanupStaleIn` / `cleanupStaleToolPairs` /
// `cleanupInboxTTL` 对齐（同触发点、同上限、同终态）：
//   - 遗留 running 轮次 → `interrupted`（每库上限 500，返回**实际命中**条数）；
//   - 残留非终态 tool_pair（`tool_call_status ∈ {pending, running, provisional}`）→ `interrupted`
//     （每状态上限 500；有 result 段时同步 `content.result.status`）；
//   - 终态 inbox 行（consumed / discarded）超过 7 天 → 删除（pending 永不自动删）。
//
// 错误口径（2026-11-18 收敛）：Query / Update / Delete 失败一律上抛 `E_BACKEND`，不再静默跳过；
// 「行已消失」只在回调内放弃写入，且不计入处理条数。
//
// 一次调用只处理**一本库**：`DialogID` 为空 = 目录库（prjusr 存量层），非空 = 该对话库。
// 跨库枚举留在门面（`sessionstore.ListDialogFiles`），组件不感知「有哪些对话」。
package sessioncomponent

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// tool_pair 生命周期状态（与数据面 kernel.ToolStatus* 同值）。
const (
	toolStatusPending     = "pending"
	toolStatusRunning     = "running"
	toolStatusProvisional = "provisional"
	toolStatusInterrupted = "interrupted"
)

// inboxRetention 是终态 inbox 行的保留时长（设计 §5.2：7 天）。
const inboxRetention = 7 * 24 * time.Hour

// staleScanCap 是单库/单状态的扫描上限（与数据面同值：500）。
const staleScanCap = 500

// CleanupStaleCmd 启动清理（`DialogID` 空 = 目录库）。
type CleanupStaleCmd struct {
	DialogID string
	// TurnID 非空 = **定向清理单轮**（恢复预演前置修复，2026-12-01）：只收敛该轮行
	// （running → interrupted）与本轮的遗留非终态 tool_pair，不扫其它轮次 / inbox TTL。
	TurnID string
	// ExcludeTurnIDs = 本进程正在运行的轮次（启动清理跳过其轮次行与 tool_pair，
	// 防止同进程并发会话/恢复中的轮次被误标 interrupted）。
	ExcludeTurnIDs []string
}

// CleanupStale 收敛一本库内的遗留状态，返回被标记 interrupted 的轮次数。
func (c *Component) CleanupStale(cmd CleanupStaleCmd) (int, error) {
	var db store.DB
	var release func()
	var err error
	if cmd.DialogID == "" {
		db, release, err = c.catalog()
	} else {
		db, release, err = c.store.ExistingDialog(cmd.DialogID)
	}
	if err != nil {
		return 0, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()

	// 定向单轮：只修该轮（恢复预演前置修复）——全库启动清理另有入口，互不替代。
	skip := make(map[string]bool, len(cmd.ExcludeTurnIDs))
	for _, id := range cmd.ExcludeTurnIDs {
		if id != "" {
			skip[id] = true
		}
	}
	if cmd.TurnID != "" {
		if skip[cmd.TurnID] {
			return 0, nil
		}
		n := 0
		var rec store.Record
		ok, err := db.Table("turns").Get(cmd.TurnID, &rec)
		if err != nil {
			return 0, Err(CodeBackend, "读取轮次 %s: %v", cmd.TurnID, err)
		}
		if ok && sval(rec["status"]) == TurnRunning {
			now := c.nowStr()
			found := false
			if err := db.Table("turns").UpdateIn(cmd.TurnID, func(cur store.Record) store.Record {
				if len(cur) == 0 {
					return nil
				}
				found = true
				cur["status"] = string(llmtypes.TurnStatusInterrupted)
				cur["finish_reason"] = string(llmtypes.TurnStatusInterrupted)
				cur["updated_at"] = now
				return cur
			}); err != nil {
				return 0, Err(CodeBackend, "收敛轮次 %s: %v", cmd.TurnID, err)
			}
			if found {
				n++
			}
		}
		if err := c.cleanupStaleToolPairsOfTurn(db, cmd.TurnID); err != nil {
			return n, Err(CodeBackend, "清理工具对: %v", err)
		}
		return n, nil
	}

	n := 0
	recs, _, err := db.Table("turns").Query(store.Query{
		Where: store.Record{"status": TurnRunning}, Limit: staleScanCap,
	})
	if err != nil {
		return 0, Err(CodeBackend, "扫描 running 轮次: %v", err)
	}
	for _, r := range recs {
		id := turnIDOf(r)
		if id == "" || skip[id] {
			continue
		}
		now := c.nowStr()
		found := false
		// 单事务 RMW；行已消失 → 放弃写入（不建残行），且不计入处理条数。
		if err := db.Table("turns").UpdateIn(id, func(rec store.Record) store.Record {
			if len(rec) == 0 {
				return nil
			}
			found = true
			rec["status"] = string(llmtypes.TurnStatusInterrupted)
			rec["finish_reason"] = string(llmtypes.TurnStatusInterrupted)
			rec["updated_at"] = now
			return rec
		}); err != nil {
			return n, Err(CodeBackend, "收敛轮次 %s: %v", id, err)
		}
		if found {
			n++
		}
	}
	if err := c.cleanupStaleToolPairs(db, skip); err != nil {
		return n, Err(CodeBackend, "清理工具对: %v", err)
	}
	if err := c.cleanupInboxTTL(db); err != nil {
		return n, Err(CodeBackend, "清理收件箱: %v", err)
	}
	return n, nil
}

// cleanupStaleToolPairs 把残留的非终态 tool_pair 标 `interrupted`（每状态上限 500）。
func (c *Component) cleanupStaleToolPairs(db store.DB, skip map[string]bool) error {
	stale := []string{toolStatusPending, toolStatusRunning, toolStatusProvisional}
	isStale := map[string]bool{}
	for _, st := range stale {
		isStale[st] = true
	}
	counts := map[string]int{}
	targets := map[string][]store.Record{}
	stop := errors.New("cleanup: all statuses capped")
	if err := db.Table("messages").ForEach(func(_ string, rec store.Record) error {
		if skip[sval(rec["turn_id"])] {
			return nil // 本进程运行中的轮次：其非终态工具对是正常的
		}
		if st := sval(rec["tool_call_status"]); isStale[st] && counts[st] < staleScanCap {
			counts[st]++
			targets[st] = append(targets[st], rec)
		}
		for _, st := range stale {
			if counts[st] < staleScanCap {
				return nil
			}
		}
		return stop
	}); err != nil && !errors.Is(err, stop) {
		return fmt.Errorf("扫描 messages: %w", err)
	}
	all := make([]store.Record, 0, len(targets))
	for _, st := range stale {
		all = append(all, targets[st]...)
	}
	return c.markToolPairsInterrupted(db, all)
}

// cleanupStaleToolPairsOfTurn 定向清理**单轮**的遗留非终态 tool_pair（恢复预演前置修复）：
// 只按 turn_id 索引读该轮消息（≤ staleScanCap），不扫整库。
func (c *Component) cleanupStaleToolPairsOfTurn(db store.DB, turnID string) error {
	recs, _, err := db.Table("messages").Query(store.Query{
		Where: store.Record{"turn_id": turnID}, Limit: staleScanCap,
	})
	if err != nil {
		return fmt.Errorf("扫描本轮 messages: %w", err)
	}
	targets := make([]store.Record, 0, len(recs))
	for _, rec := range recs {
		switch sval(rec["tool_call_status"]) {
		case toolStatusPending, toolStatusRunning, toolStatusProvisional:
			targets = append(targets, rec)
		}
	}
	return c.markToolPairsInterrupted(db, targets)
}

// markToolPairsInterrupted 把给定 tool_pair 行标 `interrupted`（行级状态 + content.result.status）。
func (c *Component) markToolPairsInterrupted(db store.DB, recs []store.Record) error {
	for _, rec := range recs {
		key := sval(rec[store.KeyField])
		if key == "" {
			continue
		}
		if err := db.Table("messages").UpdateIn(key, func(cur store.Record) store.Record {
			if len(cur) == 0 {
				return nil
			}
			cur["tool_call_status"] = toolStatusInterrupted
			if tc, ok := parseToolContent(sval(cur["content"])); ok && tc.Result != nil {
				tc.Result.Status = toolStatusInterrupted
				if b, err := json.Marshal(tc); err == nil {
					cur["content"] = string(b)
				}
			}
			return cur
		}); err != nil {
			return fmt.Errorf("收敛工具对 %s: %w", key, err)
		}
	}
	return nil
}

// cleanupInboxTTL 删除超过保留期的终态 inbox 行（pending 永不自动删）。
func (c *Component) cleanupInboxTTL(db store.DB) error {
	cutoff := c.nowTime().Add(-inboxRetention)
	var keys []string
	if err := db.Table("inbox_items").ForEach(func(k string, rec store.Record) error {
		st := llmtypes.InboxStatus(sval(rec["status"]))
		if st != llmtypes.InboxStatusConsumed && st != llmtypes.InboxStatusDiscarded {
			return nil
		}
		ts := sval(rec["updated_at"])
		if ts == "" {
			ts = sval(rec["created_at"])
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil || !t.Before(cutoff) {
			return nil // 时间不可解析 → 保守保留
		}
		keys = append(keys, k)
		return nil
	}); err != nil {
		return fmt.Errorf("扫描 inbox_items: %w", err)
	}
	for _, k := range keys {
		if err := db.Table("inbox_items").Delete(k); err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("删除 inbox %s: %w", k, err)
		}
	}
	return nil
}

// nowTime 返回当前时间（UTC；测试可注入 Clock）。
func (c *Component) nowTime() time.Time {
	t := time.Now()
	if c.clock != nil {
		t = c.clock.Now()
	}
	return t.UTC()
}

// ── role=tool 消息 content（{call,result,async}）最小镜像 ────────────

// toolContent 是 role=tool 消息 content 的 JSON 结构（与数据面 kernel.ToolContent 同形）。
type toolContent struct {
	Call   *toolCallContent   `json:"call,omitempty"`
	Result *toolResultContent `json:"result,omitempty"`
	Async  *toolAsyncContent  `json:"async,omitempty"`
}

type toolCallContent struct {
	ToolCallID string `json:"tool_call_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Arguments  any    `json:"arguments,omitempty"`
}

type toolResultContent struct {
	Content string `json:"content,omitempty"`
	Status  string `json:"status,omitempty"`
}

type toolAsyncContent struct {
	Pending bool   `json:"pending,omitempty"`
	TaskID  string `json:"task_id,omitempty"`
	MovedAt string `json:"moved_at,omitempty"`
}

// parseToolContent 解析 {call,result,async}（无法识别 → ok=false）。
func parseToolContent(content string) (toolContent, bool) {
	if content == "" {
		return toolContent{}, false
	}
	var tc toolContent
	if json.Unmarshal([]byte(content), &tc) == nil && (tc.Call != nil || tc.Result != nil || tc.Async != nil) {
		return tc, true
	}
	return toolContent{}, false
}
