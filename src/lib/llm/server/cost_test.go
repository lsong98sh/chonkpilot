// B6（宿主侧）：计费订阅 —— 内核 step 事件带 provider/model/usage，宿主按 CostPolicy 计算、
// 落宿主 store 并广播 `session-cost`；未启用（无策略/无配置）→ 不统计。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/policies"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// usageLLM 返回一条文本 + 上游 usage（含 400k cached），供端到端计费断言。
func usageLLM() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", sseChunk(map[string]any{"content": "ok"}, "stop"))
		fmt.Fprintf(w, "data: %s\n\n",
			`{"choices":[],"usage":{"prompt_tokens":1000000,"completion_tokens":2000000,"total_tokens":3000000,"prompt_tokens_details":{"cached_tokens":400000}}}`)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func costTestTable() policies.PriceTable {
	return policies.PriceTable{
		Version: "v1", Currency: "USD", Scale: 6,
		Prices: map[string]policies.Price{
			"mock": {InputPerMTok: 3_000_000, OutputPerMTok: 6_000_000, CachedPerMTok: 1_000_000},
		},
	}
}

// TestCostRecordedAndBroadcast：启用计费 → 每个完成 step 记一条 + 广播 `session-cost`。
func TestCostRecordedAndBroadcast(t *testing.T) {
	llm := usageLLM()
	defer llm.Close()
	store := newMemoryCostStore()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
		o.Cost = policies.NewUniformCost(costTestTable())
		o.CostStore = store
	})

	var (
		costEv map[string]any
	)
	sub, err := s.bus.On("session-cost", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		_ = json.Unmarshal(v.Payload, &m)
		costEv = m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()

	evs := runGateTurn(t, s, "s-cost", "t-cost", "hello")
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("轮次应完成：%+v", evs)
	}

	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("计费记录数 = %d want 1：%+v", len(recs), recs)
	}
	rec := recs[0]
	// 600k × 3.0 + 400k × 1.0 + 2M × 6.0 = 1.8 + 0.4 + 12.0 = 14.2 USD（微美元 14,200,000）。
	if rec.Amount != 14_200_000 || rec.Currency != "USD" || rec.Scale != 6 || rec.PriceVersion != "v1" {
		t.Fatalf("计费记录 = %+v", rec)
	}
	if rec.CachedTokens != 400_000 || rec.Provider == "" || rec.Model == "" {
		t.Fatalf("记录应带 provider/model/缓存明细：%+v", rec)
	}
	if costEv == nil {
		t.Fatal("应广播 session-cost")
	}
	cost, _ := costEv["cost"].(map[string]any)
	if intFromAny(cost["amount"]) != 14_200_000 || cost["formatted"] != "14.200000" || cost["currency"] != "USD" {
		t.Fatalf("session-cost 载荷 = %+v", costEv)
	}
	usage, _ := costEv["usage"].(map[string]any)
	if intFromAny(usage["input_tokens"]) != 1_000_000 || intFromAny(usage["cached_tokens"]) != 400_000 {
		t.Fatalf("session-cost usage = %+v", usage)
	}
}

// TestCostDisabledNotRecorded：不启用（无策略、无配置）→ 不统计、不广播。
func TestCostDisabledNotRecorded(t *testing.T) {
	llm := usageLLM()
	defer llm.Close()
	s := newTestServer(t, llm)
	var got int
	sub, err := s.bus.On("session-cost", 0, func(_ context.Context, _ string, _ *mq.Value) error {
		got++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()

	evs := runGateTurn(t, s, "s-cost-off", "t-cost-off", "hello")
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("轮次应完成：%+v", evs)
	}
	if got != 0 {
		t.Fatalf("未启用计费不应广播 session-cost（got %d）", got)
	}
	if store, ok := s.costStore().(*memoryCostStore); !ok || len(store.Records()) != 0 {
		t.Fatalf("未启用计费不应写入记录：%+v", s.costStore())
	}
}

// TestCostViaProjectConfig：未注入策略时按项目配置 `cost.prices` 构建（未知价格 → Unknown）。
func TestCostViaProjectConfig(t *testing.T) {
	llm := usageLLM()
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	// 价格表未含 mock 模型 → 未知价格（金额 0 + unknown，不猜价、不阻断）。
	saveTestPrjConfig(t, s, costPriceTableKey, `{"version":"v2","currency":"CNY","scale":4,"prices":{"other":{"input_per_mtok":1000}}}`)

	var costEv map[string]any
	sub, err := s.bus.On("session-cost", 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		_ = json.Unmarshal(v.Payload, &m)
		costEv = m
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()

	evs := runGateTurn(t, s, "s-cost-cfg", "t-cost-cfg", "hello")
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("轮次应完成：%+v", evs)
	}
	if costEv == nil {
		t.Fatal("配置了价格表应广播 session-cost")
	}
	cost, _ := costEv["cost"].(map[string]any)
	if cost["unknown"] != true || intFromAny(cost["amount"]) != 0 || cost["currency"] != "CNY" {
		t.Fatalf("未知价格应 unknown+0：%+v", costEv)
	}
}

// TestCostConfigInvalidNoop：价格表 JSON 非法 → 不统计（留痕），不阻断轮次。
func TestCostConfigInvalidNoop(t *testing.T) {
	llm := usageLLM()
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	saveTestPrjConfig(t, s, costPriceTableKey, `{not-json`)
	if p := s.costFor(map[string]string{costPriceTableKey: `{not-json`}); p != nil {
		t.Fatalf("非法配置应返回 nil 策略: %+v", p)
	}
	evs := runGateTurn(t, s, "s-cost-bad", "t-cost-bad", "hello")
	if c := lastComplete(evs); c == nil || c["status"] != "complete" {
		t.Fatalf("非法计费配置不应阻断轮次：%+v", evs)
	}
}

// TestReportStepCostFromKernelState：宿主消费内核 step 事实（provider/model/usage{+raw}），
// 不依赖内核价格（内核不算钱），缓存命中按 raw.cached_tokens 计价。
func TestReportStepCostFromKernelState(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	store := newMemoryCostStore()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
		o.Cost = policies.NewUniformCost(costTestTable())
		o.CostStore = store
	})
	tc := &turnCtx{
		server: s,
		req:    StartReq{InstanceID: "ins-test", Session: "s-k", Turn: "t-k", Parents: []string{"p"}},
		cost:   s.costFor(nil),
	}
	tc.reportStepCost(agent.StepState{
		Index: 2, Status: agent.StepComplete, Provider: "mock", Model: "m",
		Usage: agent.StepUsage{InputTokens: 1_000_000, OutputTokens: 2_000_000, TotalTokens: 3_000_000,
			Raw: map[string]any{"cached_tokens": 400_000}},
	})
	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("记录数 = %d", len(recs))
	}
	rec := recs[0]
	if rec.Step != 2 || rec.Provider != "mock" || rec.Model != "m" || rec.CachedTokens != 400_000 {
		t.Fatalf("记录未携带内核事实：%+v", rec)
	}
	if rec.Amount != 14_200_000 {
		t.Fatalf("amount = %d want 14200000", rec.Amount)
	}
}
