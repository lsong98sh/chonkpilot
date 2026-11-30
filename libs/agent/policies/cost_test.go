// B6：UniformCost 计费策略测试（整数最小单位、缓存单价、未知价格回落）。
package policies

import (
	"testing"
)

func testPriceTable() PriceTable {
	return PriceTable{
		Version:  "2026-11",
		Currency: "USD",
		Scale:    6,
		Default:  Price{InputPerMTok: 1_000_000, OutputPerMTok: 2_000_000},
		Prices: map[string]Price{
			"prov/big":  {InputPerMTok: 3_000_000, OutputPerMTok: 6_000_000, CachedPerMTok: 1_000_000},
			"small":     {InputPerMTok: 500_000, OutputPerMTok: 1_000_000},
			"otherprov": {InputPerMTok: 700_000, OutputPerMTok: 900_000},
			"*":         {InputPerMTok: 100_000, OutputPerMTok: 200_000, CachedPerMTok: 50_000},
		},
	}
}

// TestUniformCostBasic：每百万单价线性计价（1M 输入 + 1M 输出）。
func TestUniformCostBasic(t *testing.T) {
	p := NewUniformCost(testPriceTable())
	got := p.Cost(CostInput{Provider: "prov", Model: "big", InputTokens: 1_000_000, OutputTokens: 1_000_000, TotalTokens: 2_000_000})
	if got.Unknown {
		t.Fatalf("应命中价格: %+v", got)
	}
	if got.Amount != 9_000_000 { // 3.0 + 6.0 USD（微美元）
		t.Fatalf("amount = %d want 9000000", got.Amount)
	}
	if got.Currency != "USD" || got.Scale != 6 || got.Version != "2026-11" {
		t.Fatalf("币种/版本 = %+v", got)
	}
	if FormatAmount(got.Amount, got.Scale) != "9.000000" {
		t.Fatalf("格式化 = %q", FormatAmount(got.Amount, got.Scale))
	}
}

// TestUniformCostCached：缓存命中部分按缓存单价，且不重复计入普通输入。
func TestUniformCostCached(t *testing.T) {
	p := NewUniformCost(testPriceTable())
	// 1M 输入（其中 400k 命中缓存）+ 0 输出：
	// 600k × 3.0 + 400k × 1.0 = 1.8 + 0.4 = 2.2 USD。
	got := p.Cost(CostInput{Provider: "prov", Model: "big", InputTokens: 1_000_000, CachedTokens: 400_000})
	if got.Amount != 2_200_000 {
		t.Fatalf("amount = %d want 2200000", got.Amount)
	}
	// 未区分缓存单价（CachedPerMTok=0）→ 全部计入输入，不重复。
	p2 := NewUniformCost(PriceTable{Currency: "CNY", Scale: 4,
		Prices: map[string]Price{"m": {InputPerMTok: 1_000_000, OutputPerMTok: 1_000_000}}})
	if got := p2.Cost(CostInput{Model: "m", InputTokens: 1_000_000, CachedTokens: 400_000}); got.Amount != 1_000_000 {
		t.Fatalf("无缓存单价时应按输入计: %d", got.Amount)
	}
}

// TestUniformCostLookupOrder：provider/model → model → provider → "*" → Default。
func TestUniformCostLookupOrder(t *testing.T) {
	p := NewUniformCost(testPriceTable())
	cases := []struct {
		provider, model string
		want            int64 // 1M 输入的金额
	}{
		{"prov", "big", 3_000_000},
		{"unknown", "small", 500_000},       // model 命中
		{"otherprov", "notlisted", 700_000}, // provider 命中
		{"prov", "weird", 100_000},          // "*" 命中
	}
	for _, c := range cases {
		got := p.Cost(CostInput{Provider: c.provider, Model: c.model, InputTokens: 1_000_000})
		if got.Unknown || got.Amount != c.want {
			t.Fatalf("%s/%s = %+v want %d", c.provider, c.model, got, c.want)
		}
	}
	// 无 "*" 且无匹配 → Default。
	p2 := NewUniformCost(PriceTable{Currency: "CNY", Default: Price{InputPerMTok: 2_000_000}})
	if got := p2.Cost(CostInput{Provider: "x", Model: "y", InputTokens: 1_000_000}); got.Amount != 2_000_000 {
		t.Fatalf("Default 回落 = %+v", got)
	}
}

// TestUniformCostUnknown：全部未命中 → Amount=0 + Unknown（不报错、不猜价格）。
func TestUniformCostUnknown(t *testing.T) {
	p := NewUniformCost(PriceTable{Currency: "CNY"})
	got := p.Cost(CostInput{Provider: "x", Model: "y", InputTokens: 1_000_000})
	if !got.Unknown || got.Amount != 0 || got.Reason == "" {
		t.Fatalf("未知价格应标记 Unknown 且金额 0: %+v", got)
	}
	// nil 策略同样按未知处理（宿主未启用/未配置）。
	var nilPolicy *UniformCost
	if got := nilPolicy.Cost(CostInput{InputTokens: 1}); !got.Unknown {
		t.Fatalf("nil 策略应 Unknown: %+v", got)
	}
}

// TestTokensCostRounding：四舍五入到最小单位。
func TestTokensCostRounding(t *testing.T) {
	// 3 tokens × 1,000,000 / 1M = 3（精确）；1 token × 500,000 / 1M = 0.5 → 四舍五入 1。
	if got := tokensCost(1, 500_000); got != 1 {
		t.Fatalf("0.5 应进位: %d", got)
	}
	if got := tokensCost(1, 499_999); got != 0 {
		t.Fatalf("0.499999 应舍去: %d", got)
	}
	if got := tokensCost(0, 1_000_000); got != 0 {
		t.Fatalf("0 tokens = %d", got)
	}
}
