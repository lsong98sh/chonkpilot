// 运行时缓存适配器（装配层唯一转换点）：
// `data/runtimecache` 是**持久层 DTO**（不依赖 server 包），`server.CostStore` 是服务层端口。
// 二者字段同构但类型不同 —— 在此单点转换，避免 data 依赖 llm/server 形成反向依赖。
package appwire

import (
	"github.com/chonkpilot/chonkpilot-data/runtimecache"
	"github.com/chonkpilot/chonkpilot-llm/server"
)

// costStoreAdapter 把 runtimecache.CostStore 适配为 server.CostStore。
type costStoreAdapter struct{ inner *runtimecache.CostStore }

// PersistentCostStore 返回 server.CostStore 的持久实现（inner 为 nil → 返回 nil，保持
// server 的进程内默认行为）。
func PersistentCostStore(inner *runtimecache.CostStore) server.CostStore {
	if inner == nil {
		return nil
	}
	return costStoreAdapter{inner: inner}
}

// Append 转换 DTO 后入缓冲（批量落库由 runtimecache 负责）。
func (a costStoreAdapter) Append(rec server.CostRecord) {
	a.inner.Append(runtimecache.CostRecord{
		InstanceID: rec.InstanceID,
		WorkDir:    rec.WorkDir,
		Session:    rec.Session,
		Turn:       rec.Turn,
		Step:       rec.Step,
		Provider:   rec.Provider,
		Model:      rec.Model,

		InputTokens:  rec.InputTokens,
		OutputTokens: rec.OutputTokens,
		TotalTokens:  rec.TotalTokens,
		CachedTokens: rec.CachedTokens,

		Amount:       rec.Amount,
		Currency:     rec.Currency,
		Scale:        rec.Scale,
		PriceVersion: rec.PriceVersion,
		Unknown:      rec.Unknown,
		At:           rec.At,
	})
}

// Flush 是 server.Stop 的关停落库点（见 boot.go）。
func (a costStoreAdapter) Flush() error { return a.inner.Flush() }