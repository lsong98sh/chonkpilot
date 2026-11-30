// LLM 计费（B6）：内核 step 事件携带 provider/model/usage{input/output/total/raw}，
// **内核不算钱**；宿主在此订阅默认计费策略（`libs/agent/policies`）计算、落宿主 store、
// 广播 `session-cost`。
//
// 启用方式（任选其一）：
//   - `Options.Cost` 注入策略（宿主装配；nil 且无配置 = 不统计）；
//   - 项目配置 `cost.prices`（JSON `PriceTable`：币种/版本/单价表）。
//
// 计费不是安全门禁：价格表缺失/非法 → 不统计（留痕），不阻断轮次；未知价格按 Unknown 记录
// （金额 0，不猜价）。内核侧只透传事实，价格与币种不出现在 `libs/agent`。
package server

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/policies"
)

// costPriceTableKey 是项目级价格表配置键（JSON PriceTable）。
const costPriceTableKey = "cost.prices"

// costStoreMax 是进程内默认 store 的保留条数（超出淘汰最旧；持久实现可注入 Options.CostStore）。
const costStoreMax = 4096

// CostRecord 是一次 step 的计费落库记录（宿主 store 的 DTO）。
type CostRecord struct {
	InstanceID string
	WorkDir    string
	Session    string
	Turn       string
	Step       int
	Provider   string
	Model      string

	InputTokens  int
	OutputTokens int
	TotalTokens  int
	CachedTokens int

	Amount       int64
	Currency     string
	Scale        int
	PriceVersion string
	Unknown      bool
	At           time.Time
}

// CostStore 是计费记录的宿主 store（默认进程内；宿主可注入持久实现）。
type CostStore interface {
	Append(CostRecord)
}

type memoryCostStore struct {
	mu    sync.Mutex
	items []CostRecord
}

func newMemoryCostStore() *memoryCostStore { return &memoryCostStore{items: make([]CostRecord, 0, 64)} }

func (s *memoryCostStore) Append(rec CostRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) >= costStoreMax {
		// 有界：丢最旧一半（计费明细可重算/可导出，不阻塞主路径）。
		copy(s.items, s.items[len(s.items)/2:])
		s.items = s.items[:len(s.items)-len(s.items)/2]
	}
	s.items = append(s.items, rec)
}

// Records 返回副本（测试/导出用）。
func (s *memoryCostStore) Records() []CostRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]CostRecord(nil), s.items...)
}

// costStore 取后端（Options 注入优先；进程内惰性初始化）。
func (s *Server) costStore() CostStore {
	if s == nil {
		return nil
	}
	if s.opts.CostStore != nil {
		return s.opts.CostStore
	}
	s.costStoreMu.Lock()
	defer s.costStoreMu.Unlock()
	if s.costStoreLocal == nil {
		s.costStoreLocal = newMemoryCostStore()
	}
	return s.costStoreLocal
}

// costFor 构建本轮计费策略（Options 注入优先；否则按 `cost.prices` 配置）。
// 未配置 / 配置非法 → nil（不统计；非法仅留痕，不阻断轮次）。
func (s *Server) costFor(prj map[string]string) policies.CostPolicy {
	if s != nil && s.opts.Cost != nil {
		return s.opts.Cost
	}
	raw := strings.TrimSpace(prj[costPriceTableKey])
	if raw == "" {
		return nil
	}
	var table policies.PriceTable
	if err := json.Unmarshal([]byte(raw), &table); err != nil {
		logf("[chonkpilot-server] %s 配置非法（不统计计费）: %v\n", costPriceTableKey, err)
		return nil
	}
	return policies.NewUniformCost(table)
}

// reportStepCost 在 step 完成时计算并记录一次用量成本（内核只给事实）。
func (tc *turnCtx) reportStepCost(ev agent.StepState) {
	if tc == nil || tc.cost == nil || tc.server == nil {
		return
	}
	cached := intFromAny(ev.Usage.Raw["cached_tokens"])
	res := tc.cost.Cost(policies.CostInput{
		Provider:     ev.Provider,
		Model:        ev.Model,
		InputTokens:  ev.Usage.InputTokens,
		OutputTokens: ev.Usage.OutputTokens,
		TotalTokens:  ev.Usage.TotalTokens,
		CachedTokens: cached,
	})
	at := time.Now().UTC()
	if store := tc.server.costStore(); store != nil {
		store.Append(CostRecord{
			InstanceID: tc.req.InstanceID, WorkDir: tc.req.WorkDir,
			Session: tc.req.Session, Turn: tc.req.Turn, Step: ev.Index,
			Provider: ev.Provider, Model: ev.Model,
			InputTokens: ev.Usage.InputTokens, OutputTokens: ev.Usage.OutputTokens,
			TotalTokens: ev.Usage.TotalTokens, CachedTokens: cached,
			Amount: res.Amount, Currency: res.Currency, Scale: res.Scale,
			PriceVersion: res.Version, Unknown: res.Unknown, At: at,
		})
	}
	tc.server.publish(msgkeys.TopicSessionCost, map[string]any{
		"instance_id": tc.req.InstanceID,
		"session":     tc.req.Session,
		"turn":        tc.req.Turn,
		"parents":     tc.req.Parents,
		"step":        ev.Index,
		"provider":    ev.Provider,
		"model":       ev.Model,
		"usage": map[string]any{
			"input_tokens":  ev.Usage.InputTokens,
			"output_tokens": ev.Usage.OutputTokens,
			"total_tokens":  ev.Usage.TotalTokens,
			"cached_tokens": cached,
			"raw":           ev.Usage.Raw,
		},
		"cost": map[string]any{
			"amount":        res.Amount,
			"formatted":     policies.FormatAmount(res.Amount, res.Scale),
			"currency":      res.Currency,
			"scale":         res.Scale,
			"price_version": res.Version,
			"unknown":       res.Unknown,
		},
		"ts": at.Format(time.RFC3339Nano),
	})
}
