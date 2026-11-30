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

	n := 0
	recs, _, err := db.Table("turns").Query(store.Query{
		Where: store.Record{"status": TurnRunning}, Limit: staleScanCap,
	})
	if err != nil {
		return 0, Err(CodeBackend, "扫描 running 轮次: %v", err)
	}
	for _, r := range recs {
		id := turnIDOf(r)
		if id == "" {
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
	if err := c.cleanupStaleToolPairs(db); err != nil {
		return n, Err(CodeBackend, "清理工具对: %v", err)
	}
	if err := c.cleanupInboxTTL(db); err != nil {
		return n, Err(CodeBackend, "清理收件箱: %v", err)
	}
	return n, nil
}

// cleanupStaleToolPairs 把残留的非终态 tool_pair 标 `interrupted`（每状态上限 500）。
func (c *Component) cleanupStaleToolPairs(db store.DB) error {
	stale := []string{toolStatusPending, toolStatusRunning, toolStatusProvisional}
	isStale := map[string]bool{}
	for _, st := range stale {
		isStale[st] = true
	}
	counts := map[string]int{}
	targets := map[string][]store.Record{}
	stop := errors.New("cleanup: all statuses capped")
	if err := db.Table("messages").ForEach(func(_ string, rec store.Record) error {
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
	for _, st := range stale {
		for _, rec := range targets[st] {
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
