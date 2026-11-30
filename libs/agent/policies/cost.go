// LLM 计费策略（B6）：内核只带 provider/model/usage 事实，**不算钱**；
// 本包提供默认实现（UniformCost：按价格表线性计价），宿主决定是否启用 / 如何落库与广播。
//
// 金额用**整数最小货币单位**（Scale = 小数位，例如 USD 价格表 Scale=6 → 金额单位 = 微美元），
// 按「每百万 token 单价 × token 数」计算并四舍五入；不使用浮点，避免累计误差与平台差异。
package policies

import "strconv"

// Price 是某模型的单价（每 1M token，单位 = 最小货币单位）。
type Price struct {
	InputPerMTok  int64 `json:"input_per_mtok"`
	OutputPerMTok int64 `json:"output_per_mtok"`
	// CachedPerMTok 是缓存命中输入 token 的单价（0 = 未区分，按 InputPerMTok 计）。
	CachedPerMTok int64 `json:"cached_per_mtok,omitempty"`
}

// Empty 报告价格是否未设置。
func (p Price) Empty() bool {
	return p.InputPerMTok == 0 && p.OutputPerMTok == 0 && p.CachedPerMTok == 0
}

// PriceTable 是价格表（币种 / 版本 / 按 provider/model 的单价）。
//
// Prices 的键按以下优先级查找（首个命中）：
//   - "provider/model"（provider 与 model 均非空时）
//   - "model"
//   - "provider"
//   - "*"（通配）
//
// 全部未命中 → Default（未设置则按「未知价格」处理：金额 0 + Unknown=true）。
type PriceTable struct {
	Version  string           `json:"version,omitempty"`
	Currency string           `json:"currency,omitempty"` // CNY / USD
	Scale    int              `json:"scale"`              // 金额最小单位小数位（0 = 元/美元）
	Default  Price            `json:"default,omitempty"`
	Prices   map[string]Price `json:"prices,omitempty"`
}

// CostInput 是一次 step 的计费输入（token 事实；来自内核 step 事件）。
type CostInput struct {
	Provider     string
	Model        string
	InputTokens  int
	OutputTokens int
	TotalTokens  int
	// CachedTokens 是缓存命中的输入 token（含在 InputTokens 内；0 = 上游未提供）。
	CachedTokens int
}

// CostResult 是一次 step 的计价结果。
type CostResult struct {
	Amount   int64  // 最小货币单位
	Currency string // CNY / USD（价格表币种）
	Scale    int
	Version  string // 价格表版本（审计用）
	Price    Price
	Unknown  bool // 未命中价格（Amount 恒 0）
	Reason   string
}

// CostPolicy 是计费策略端口（纯决策）。
type CostPolicy interface {
	Cost(in CostInput) CostResult
}

// UniformCost 是按价格表线性计价的默认策略。
type UniformCost struct{ table PriceTable }

func NewUniformCost(t PriceTable) *UniformCost { return &UniformCost{table: t} }

// Table 返回构造时的价格表（只读快照，供宿主展示/审计）。
func (p *UniformCost) Table() PriceTable {
	if p == nil {
		return PriceTable{}
	}
	return p.table
}

func (p *UniformCost) Cost(in CostInput) CostResult {
	if p == nil {
		return CostResult{Unknown: true, Reason: "未配置计费策略"}
	}
	res := CostResult{Currency: p.table.Currency, Scale: p.table.Scale, Version: p.table.Version}
	price, ok := p.lookup(in.Provider, in.Model)
	if !ok {
		res.Unknown = true
		res.Reason = "价格表未命中 provider/model"
		return res
	}
	res.Price = price
	// 缓存命中部分按缓存单价（未区分时并入普通输入；InputTokens 含缓存命中）。
	billableInput := in.InputTokens
	cachedBill := int64(0)
	if in.CachedTokens > 0 && price.CachedPerMTok > 0 {
		billableInput = in.InputTokens - in.CachedTokens
		if billableInput < 0 {
			billableInput = 0
		}
		cachedBill = tokensCost(in.CachedTokens, price.CachedPerMTok)
	}
	res.Amount = tokensCost(billableInput, price.InputPerMTok) + tokensCost(in.OutputTokens, price.OutputPerMTok) + cachedBill
	return res
}

// lookup 按 provider/model → model → provider → "*" → Default 的顺序取单价。
func (p *UniformCost) lookup(provider, model string) (Price, bool) {
	if p.table.Prices != nil {
		if provider != "" && model != "" {
			if v, ok := p.table.Prices[provider+"/"+model]; ok {
				return v, true
			}
		}
		if model != "" {
			if v, ok := p.table.Prices[model]; ok {
				return v, true
			}
		}
		if provider != "" {
			if v, ok := p.table.Prices[provider]; ok {
				return v, true
			}
		}
		if v, ok := p.table.Prices["*"]; ok {
			return v, true
		}
	}
	if !p.table.Default.Empty() {
		return p.table.Default, true
	}
	return Price{}, false
}

// tokensCost 计算 tokens × 每百万单价（四舍五入到最小单位；负值按 0）。
func tokensCost(tokens int, perMTok int64) int64 {
	if tokens <= 0 || perMTok <= 0 {
		return 0
	}
	// 单项上限留出求和余量（三项相加不溢出 int64）。
	const maxTerm = int64(1<<62) / 2
	n := int64(tokens)
	if n > maxTerm/perMTok {
		return maxTerm / 1000000
	}
	return (n*perMTok + 500000) / 1000000
}

// FormatAmount 把最小货币单位金额格式化为带小数位的字符串（展示用；纯函数）。
func FormatAmount(amount int64, scale int) string {
	if scale <= 0 {
		return strconv.FormatInt(amount, 10)
	}
	neg := amount < 0
	if neg {
		amount = -amount
	}
	s := strconv.FormatInt(amount, 10)
	for len(s) <= scale {
		s = "0" + s
	}
	out := s[:len(s)-scale] + "." + s[len(s)-scale:]
	if neg {
		out = "-" + out
	}
	return out
}

// 编译期断言。
var _ CostPolicy = (*UniformCost)(nil)
