// Package runtimecache 是 agent 运行时的两类**跨进程可复用**小状态持久化：
//
//   - ApprovalCache：审批「本次允许」缓存的落库实现（宿主注入 llm/server `Options.ApprovalStore`）；
//   - CostStore：LLM step 计费明细的批量落库实现（宿主注入 `Options.CostStore`）。
//
// 落库位置 = **usr 层** `~/.chonkpilot/chonkpilot.db`（跨项目、跨窗口的机器级事实；项目
// 关闭后仍可查计费）。表：
//
//	ai_approval_cache   key → {expiry_ns}                 主表（读命中判过期）
//	ai_approval_exp     "<20位expiry_ns>\x1f<key>" → {key} 过期索引（升序扫描 = 最早过期在前）
//	cost_records        "<20位at_ns>\x1f<id>" → CostRecord 计费明细（升序扫描 = 最旧在前）
//	ai_meta             counter:<name> → {v:"十进制"}      行数计数（保留策略用，免全表统计）
//
// 设计约束（对齐企业级口径）：
//   - **短开**：每次操作 OpenSharedLayer → 用后立即 release。usr 库是 bbolt 单文件排他锁，
//     长持会让同用户第二个实例（GUI × CLI）读配置超时（同 hostProjectStore 的口径）。
//   - **批量**：CostStore 在内存缓冲，满批/定时/关停时**单事务**写入；不得逐条开事务。
//   - **有界**：审批缓存按 maxEntries 淘汰最早过期项；计费按 TTL 天数 + maxRecords 双上限，
//     每次 flush 的清理量有上限（剩余留到下次），不会因一次清理长时间持写锁。
//   - **fail-open 的只是缓存**：审批缓存读/写失败 → 当作未命中（会再次询问，安全）；
//     计费写失败 → 保留在内存缓冲，下次 flush 重试（不阻断轮次）。
package runtimecache

import (
	"fmt"
	"strconv"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
)

// Table 名称（= bbolt 桶名；与 data/buckets.go 的 usr 建桶清单一致）。
const (
	ApprovalTable    = "ai_approval_cache"
	ApprovalExpTable = "ai_approval_exp"
	CostTable        = "cost_records"
	MetaTable        = "ai_meta"
)

// Logf 是诊断 sink（nil = 静默）。
type Logf func(format string, args ...any)

func logfOr(fn Logf, format string, args ...any) {
	if fn != nil {
		fn(format, args...)
	}
}

// expKey 生成过期索引键：定宽纳秒 + 分隔符 + 主键（升序 = 最早过期在前）。
func expKey(expiry time.Time, key string) string {
	return fmt.Sprintf("%020d\x1f%s", expiry.UnixNano(), key)
}

// parseExpKey 从过期索引键解析过期时刻（非法 → zero,false）。
func parseExpKey(k string) (time.Time, bool) {
	if len(k) < 21 || k[20] != 0x1f {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(k[:20], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, n), true
}

// costKey 生成计费行键：定宽纳秒 + id（升序 = 最旧在前）。
func costKey(at time.Time, id string) string {
	return fmt.Sprintf("%020d\x1f%s", at.UnixNano(), id)
}

// counterKey 是 meta 表里的行数计数键。
func counterKey(name string) string { return "counter:" + name }

// counterGet 读计数（缺失 → 0）。
func counterGet(tx *data.Tx, name string) (int, error) {
	var rec data.Record
	ok, err := tx.Get(MetaTable, counterKey(name), &rec)
	if err != nil || !ok {
		return 0, err
	}
	return recInt(rec, "v"), nil
}

// counterAdd 增量写计数（delta 可为负；结果不小于 0）。
func counterAdd(tx *data.Tx, name string, delta int) error {
	cur, err := counterGet(tx, name)
	if err != nil {
		return err
	}
	next := cur + delta
	if next < 0 {
		next = 0
	}
	return tx.Put(MetaTable, counterKey(name), data.Record{"v": strconv.Itoa(next)})
}

// recInt 读十进制字符串数字列（兼容 float64/int64）。
func recInt(rec data.Record, key string) int {
	v, ok := rec[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case string:
		n, _ := strconv.Atoi(x)
		return n
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// recInt64 读十进制字符串 int64 列（兼容数字）。
func recInt64(rec data.Record, key string) int64 {
	v, ok := rec[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

// recStr 读字符串列。
func recStr(rec data.Record, key string) string {
	if v, ok := rec[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// recBool 读布尔列（兼容 "true"/"1"）。
func recBool(rec data.Record, key string) bool {
	switch v := rec[key].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	case float64:
		return v != 0
	}
	return false
}