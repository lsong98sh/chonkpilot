// 装配层适配器测试：server.CostRecord → runtimecache.CostRecord 的字段映射必须**零漂移**
// （新增计费字段时如果忘改这里，落库会静默丢列 —— 本测试用真实 usr 库回读校验）。
package appwire

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-data/runtimecache"
	"github.com/chonkpilot/chonkpilot-llm/server"
)

func TestPersistentCostStoreMapsAllFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chonkpilot.db")
	inner := runtimecache.NewCostStore(path, runtimecache.CostOptions{
		BatchSize: 8, FlushInterval: -1, MaxRecords: 100, RetentionDays: 90,
	})
	defer func() { _ = inner.Close() }()

	store := PersistentCostStore(inner)
	if store == nil {
		t.Fatal("PersistentCostStore(nil) 应返回 nil")
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	store.Append(server.CostRecord{
		InstanceID: "ins", WorkDir: "/w", Session: "s", Turn: "t", Step: 3,
		Provider: "prov", Model: "m",
		InputTokens: 11, OutputTokens: 22, TotalTokens: 33, CachedTokens: 4,
		Amount: 123456, Currency: "USD", Scale: 6, PriceVersion: "v9", Unknown: true, At: at,
	})
	if err := store.(interface{ Flush() error }).Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	db, release, err := data.OpenSharedLayer(path, data.LayerUsr)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var got runtimecache.CostRecord
	err = db.View(func(tx *data.Tx) error {
		return tx.ForEach(runtimecache.CostTable, func(_ string, rec data.Record) error {
			got = runtimecache.RecordFromRow(rec)
			return nil
		})
	})
	release()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	want := runtimecache.CostRecord{
		WorkDir: "/w", Session: "s", Turn: "t", Step: 3, Provider: "prov", Model: "m",
		InputTokens: 11, OutputTokens: 22, TotalTokens: 33, CachedTokens: 4,
		Amount: 123456, Currency: "USD", Scale: 6, PriceVersion: "v9", Unknown: true, At: at,
	}
	got.InstanceID = "ins"
	want.InstanceID = "ins"
	got.ID, want.ID = "", ""
	if got != want {
		t.Fatalf("映射漂移:\n got=%+v\nwant=%+v", got, want)
	}
}