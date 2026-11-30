// runtimecache 单测：审批缓存（持久化/过期/上限）与计费 store（批量/保留/关停 flush）。
package runtimecache

import (
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
)

func tempDB(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "chonkpilot.db")
}

func TestApprovalCachePersistsAndExpires(t *testing.T) {
	path := tempDB(t)
	c := NewApprovalCache(path, ApprovalOptions{})
	future := time.Now().Add(time.Hour).Truncate(time.Nanosecond)
	c.Put("k1", future)
	if exp, ok := c.Get("k1"); !ok || !exp.Equal(future) {
		t.Fatalf("Get(k1)=%v,%v；期望 %v", exp, ok, future)
	}
	// 新实例（等价进程重启）仍可见。
	c2 := NewApprovalCache(path, ApprovalOptions{})
	if exp, ok := c2.Get("k1"); !ok || !exp.Equal(future) {
		t.Fatalf("重启后 Get(k1)=%v,%v；期望 %v", exp, ok, future)
	}
	// 过期项：未命中且被尽力清理。
	c.Put("k2", time.Now().Add(-time.Second))
	if _, ok := c.Get("k2"); ok {
		t.Fatal("过期项应未命中")
	}
	if n := c.Len(); n != 1 {
		t.Fatalf("Len=%d；期望 1（过期项已清）", n)
	}
}

func TestApprovalCacheOverwriteKeepsSingle(t *testing.T) {
	c := NewApprovalCache(tempDB(t), ApprovalOptions{})
	first := time.Now().Add(time.Minute)
	second := time.Now().Add(2 * time.Minute)
	c.Put("k", first)
	c.Put("k", second)
	if n := c.Len(); n != 1 {
		t.Fatalf("覆盖写后 Len=%d；期望 1", n)
	}
	if exp, ok := c.Get("k"); !ok || !exp.Equal(second) {
		t.Fatalf("覆盖后 expiry=%v,%v；期望 %v", exp, ok, second)
	}
}

func TestApprovalCacheMaxEntriesEvictsEarliest(t *testing.T) {
	c := NewApprovalCache(tempDB(t), ApprovalOptions{MaxEntries: 3})
	base := time.Now()
	for i := 1; i <= 5; i++ {
		c.Put("k"+string(rune('0'+i)), base.Add(time.Duration(i)*time.Minute))
	}
	if n := c.Len(); n > 3 {
		t.Fatalf("Len=%d；上限 3", n)
	}
	// 最早过期（k1/k2）应被淘汰，最新（k5）保留。
	if _, ok := c.Get("k1"); ok {
		t.Fatal("k1（最早过期）应已淘汰")
	}
	if _, ok := c.Get("k5"); !ok {
		t.Fatal("k5（最新）应保留")
	}
}

func TestCostStoreBatchFlushAndPersistence(t *testing.T) {
	path := tempDB(t)
	s := NewCostStore(path, CostOptions{BatchSize: 4, FlushInterval: -1, MaxRecords: 1000, RetentionDays: 90})
	base := time.Now().UTC().Truncate(time.Millisecond)
	for i := 0; i < 10; i++ {
		s.Append(CostRecord{
			InstanceID: "ins-1", WorkDir: "/w", Session: "s-1", Turn: "t-1", Step: i,
			Provider: "p", Model: "m",
			InputTokens: 100 + i, OutputTokens: 10, TotalTokens: 110 + i, CachedTokens: 1,
			Amount: int64(i) * 7, Currency: "USD", Scale: 6, PriceVersion: "v1",
			At: base.Add(time.Duration(i) * time.Second),
		})
	}
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n := s.Count(); n != 10 {
		t.Fatalf("Count=%d；期望 10", n)
	}

	// 新实例读回（等价进程重启）：行序按时间升序，字段完整。
	s2 := NewCostStore(path, CostOptions{FlushInterval: -1})
	if n := s2.Count(); n != 10 {
		t.Fatalf("重启后 Count=%d；期望 10", n)
	}
	db, release, err := data.OpenSharedLayer(path, data.LayerUsr)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var rows []CostRecord
	err = db.View(func(tx *data.Tx) error {
		return tx.ForEach(CostTable, func(_ string, rec data.Record) error {
			rows = append(rows, RecordFromRow(rec))
			return nil
		})
	})
	release()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(rows) != 10 {
		t.Fatalf("行数=%d；期望 10", len(rows))
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].At.Before(rows[j].At) })
	if rows[0].WorkDir != "/w" || rows[0].Amount != 0 || rows[9].Amount != 63 || rows[9].Step != 9 {
		t.Fatalf("字段不符：first=%+v last=%+v", rows[0], rows[9])
	}
	if rows[0].Provider != "p" || rows[0].CachedTokens != 1 || rows[0].Scale != 6 || rows[0].PriceVersion != "v1" {
		t.Fatalf("字段不符：%+v", rows[0])
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s2.Close(); err != nil {
		t.Fatalf("Close(s2): %v", err)
	}
}

func TestCostStoreCloseFlushesBuffered(t *testing.T) {
	s := NewCostStore(tempDB(t), CostOptions{BatchSize: 64, FlushInterval: -1})
	now := time.Now().UTC()
	s.Append(CostRecord{Session: "a", Amount: 1, At: now})
	s.Append(CostRecord{Session: "b", Amount: 2, At: now.Add(time.Second)})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if n := s.Count(); n != 2 {
		t.Fatalf("Close 后 Count=%d；期望 2", n)
	}
}

func TestCostStoreRetentionTTL(t *testing.T) {
	s := NewCostStore(tempDB(t), CostOptions{
		BatchSize: 10, FlushInterval: -1, MaxRecords: 1000, RetentionDays: 1,
	})
	now := time.Now().UTC()
	s.Append(CostRecord{Session: "old", Amount: 1, At: now.Add(-48 * time.Hour)})
	s.Append(CostRecord{Session: "new", Amount: 2, At: now})
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n := s.Count(); n != 1 {
		t.Fatalf("TTL 清理后 Count=%d；期望 1", n)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCostStoreMaxRecordsKeepsNewest(t *testing.T) {
	path := tempDB(t)
	s := NewCostStore(path, CostOptions{
		BatchSize: 10, FlushInterval: -1, MaxRecords: 3, RetentionDays: 90,
	})
	base := time.Now().UTC().Truncate(time.Millisecond)
	for i := 0; i < 5; i++ {
		s.Append(CostRecord{Session: "s" + string(rune('0'+i)), Step: i, Amount: int64(i), At: base.Add(time.Duration(i) * time.Second)})
	}
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n := s.Count(); n != 3 {
		t.Fatalf("上限后 Count=%d；期望 3", n)
	}
	db, release, err := data.OpenSharedLayer(path, data.LayerUsr)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var got []string
	err = db.View(func(tx *data.Tx) error {
		return tx.ForEach(CostTable, func(_ string, rec data.Record) error {
			got = append(got, RecordFromRow(rec).Session)
			return nil
		})
	})
	release()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	// 键升序 → 应保留最新 3 条 s2/s3/s4。
	if len(got) != 3 || got[0] != "s2" || got[2] != "s4" {
		t.Fatalf("保留行=%v；期望 [s2 s3 s4]", got)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}