// 审批缓存落库实现（llm/server `ApprovalStore` 的持久后端）。
//
// Get/Put 无 error 返回（接口口径）：读失败 = 未命中（会再次询问，fail-closed 方向安全），
// 写失败 = 留痕丢弃（缓存可重建，不阻断工具执行路径）。
package runtimecache

import (
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
)

// ApprovalCache 是审批缓存的 usr 库实现（可跨进程/重启复用）。
type ApprovalCache struct {
	path string
	logf Logf
	// maxEntries 是主表上限（超出淘汰**最早过期**的项；<=0 → 缺省 4096）。
	maxEntries int
	puts       atomic.Uint64
}

// ApprovalOptions 是 ApprovalCache 的可选项。
type ApprovalOptions struct {
	// MaxEntries 是主表上限（<=0 → 4096）。
	MaxEntries int
	// Logf 是诊断 sink（nil = 静默）。
	Logf Logf
}

// 清理预算：单次 Put 的清理量上限（剩余留到后续 Put，避免长持写锁）。
const (
	approvalPruneExpiredMax = 256
	approvalPruneOverflowMax = 64
	// 每 N 次 Put 做一次过期清理（摊薄成本；过期项也会在 Get 命中时按需删除）。
	approvalPruneEveryPuts = 32
)

// NewApprovalCache 创建落库审批缓存（path = usr 层 chonkpilot.db 路径）。
func NewApprovalCache(path string, opts ApprovalOptions) *ApprovalCache {
	max := opts.MaxEntries
	if max <= 0 {
		max = 4096
	}
	return &ApprovalCache{path: path, logf: opts.Logf, maxEntries: max}
}

// Get 查询缓存（过期即未命中，并尽力删除过期行）。
func (c *ApprovalCache) Get(key string) (time.Time, bool) {
	if c == nil || c.path == "" || key == "" {
		return time.Time{}, false
	}
	var expiry time.Time
	var found bool
	err := c.withDB(false, func(tx *data.Tx) error {
		var rec data.Record
		ok, err := tx.Get(ApprovalTable, key, &rec)
		if err != nil || !ok {
			return err
		}
		n := recInt64(rec, "expiry_ns")
		expiry = time.Unix(0, n)
		found = true
		return nil
	})
	if err != nil {
		logfOr(c.logf, "[runtimecache] 审批缓存读取失败（按未命中处理）: %v", err)
		return time.Time{}, false
	}
	if !found {
		return time.Time{}, false
	}
	if !expiry.IsZero() && time.Now().After(expiry) {
		// 过期：尽力清（失败只留痕；下次 Put/清理会再处理）。
		if delErr := c.deleteOne(key, expiry); delErr != nil {
			logfOr(c.logf, "[runtimecache] 审批缓存过期清理失败: %v", delErr)
		}
		return time.Time{}, false
	}
	return expiry, true
}

// Put 写入缓存（expiry 为零值 = 永不过期，宿主策略不会这样传）。
func (c *ApprovalCache) Put(key string, expiry time.Time) {
	if c == nil || c.path == "" || key == "" {
		return
	}
	n := c.puts.Add(1)
	prune := n%approvalPruneEveryPuts == 0
	err := c.withDB(true, func(tx *data.Tx) error {
		return c.putLocked(tx, key, expiry, prune)
	})
	if err != nil {
		logfOr(c.logf, "[runtimecache] 审批缓存写入失败（丢弃该条）: %v", err)
	}
}

// deleteOne 删除一条（主表 + 过期索引 + 计数）。
func (c *ApprovalCache) deleteOne(key string, expiry time.Time) error {
	return c.withDB(true, func(tx *data.Tx) error {
		_, err := c.deleteLocked(tx, key, expiry)
		return err
	})
}

// putLocked 在事务内写一条并维护索引/计数/清理。
func (c *ApprovalCache) putLocked(tx *data.Tx, key string, expiry time.Time, pruneExpired bool) error {
	// 旧行（覆盖写）：先摘旧过期索引。
	var old data.Record
	existed, err := tx.Get(ApprovalTable, key, &old)
	if err != nil {
		return err
	}
	if existed {
		if oldExp := recInt64(old, "expiry_ns"); oldExp != 0 {
			_ = tx.Delete(ApprovalExpTable, expKey(time.Unix(0, oldExp), key))
		}
	}
	if err := tx.Put(ApprovalTable, key, data.Record{
		"key":       key,
		"expiry_ns": strconv.FormatInt(expiry.UnixNano(), 10),
	}); err != nil {
		return err
	}
	if !expiry.IsZero() {
		if err := tx.Put(ApprovalExpTable, expKey(expiry, key), data.Record{"key": key}); err != nil {
			return err
		}
	}
	if !existed {
		if err := counterAdd(tx, "approval", 1); err != nil {
			return err
		}
	}
	// 清理：过期（摊薄）+ 超上限（每次 Put 都检查，按最早过期淘汰）。
	if pruneExpired {
		if err := c.pruneExpiredLocked(tx, time.Now(), approvalPruneExpiredMax); err != nil {
			return err
		}
	}
	return c.pruneOverflowLocked(tx, approvalPruneOverflowMax)
}

// pruneExpiredLocked 删除过期项（升序扫描过期索引；遇到未过期即停）。n<=0 = 不限。
func (c *ApprovalCache) pruneExpiredLocked(tx *data.Tx, now time.Time, n int) error {
	var keys []string
	err := tx.ForEachPrefix(ApprovalExpTable, "", func(k string, _ data.Record) error {
		exp, ok := parseExpKey(k)
		if !ok || !now.After(exp) {
			return errStopScan // 升序 → 后面都不会过期
		}
		keys = append(keys, k)
		if n > 0 && len(keys) >= n {
			return errStopScan
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopScan) {
		return err
	}
	for _, k := range keys {
		exp, ok := parseExpKey(k)
		if !ok {
			_ = tx.Delete(ApprovalExpTable, k)
			continue
		}
		key := k[21:]
		if _, derr := c.deleteLocked(tx, key, exp); derr != nil {
			return derr
		}
	}
	return nil
}

// pruneOverflowLocked 按最早过期淘汰到 maxEntries 以内（每事务最多 n 条）。
func (c *ApprovalCache) pruneOverflowLocked(tx *data.Tx, n int) error {
	count, err := counterGet(tx, "approval")
	if err != nil || count <= c.maxEntries {
		return err
	}
	var keys []string
	limit := count - c.maxEntries
	if n > 0 && limit > n {
		limit = n
	}
	err = tx.ForEachPrefix(ApprovalExpTable, "", func(k string, _ data.Record) error {
		keys = append(keys, k)
		if len(keys) >= limit {
			return errStopScan
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopScan) {
		return err
	}
	for _, k := range keys {
		exp, ok := parseExpKey(k)
		if !ok {
			_ = tx.Delete(ApprovalExpTable, k)
			continue
		}
		if _, derr := c.deleteLocked(tx, k[21:], exp); derr != nil {
			return derr
		}
	}
	return nil
}

// deleteLocked 删除主表 + 过期索引并递减计数（不存在 → 幂等）。返回是否删到了主表行。
func (c *ApprovalCache) deleteLocked(tx *data.Tx, key string, expiry time.Time) (bool, error) {
	if !expiry.IsZero() {
		_ = tx.Delete(ApprovalExpTable, expKey(expiry, key))
	}
	err := tx.Delete(ApprovalTable, key)
	if errors.Is(err, data.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := counterAdd(tx, "approval", -1); err != nil {
		return true, err
	}
	return true, nil
}

// Len 返回主表行数（诊断/测试）。
func (c *ApprovalCache) Len() int {
	if c == nil || c.path == "" {
		return 0
	}
	n := 0
	_ = c.withDB(false, func(tx *data.Tx) error {
		var err error
		n, err = counterGet(tx, "approval")
		return err
	})
	return n
}

// withDB 短开 usr 库执行 fn（write=true → 写事务）。
func (c *ApprovalCache) withDB(write bool, fn func(tx *data.Tx) error) error {
	db, release, err := data.OpenSharedLayer(c.path, data.LayerUsr)
	if err != nil {
		return err
	}
	defer release()
	if write {
		return db.Update(fn)
	}
	return db.View(fn)
}

// errStopScan 是扫描提前终止哨兵（回调返回 → ForEach* 原样透传，随后被调用方吞掉）。
var errStopScan = errors.New("runtimecache: stop scan")