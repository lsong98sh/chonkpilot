// 压缩策略的默认参数与决策（四步顺序的编排逐步迁入；本文件先收口参数/阈值）。
package policies

// CompactionConfig 是压缩策略的构造参数（宿主构建时传入）。
type CompactionConfig struct {
	Enabled            bool
	TriggerTokens      int     // 显式阈值；0 = 用比例
	TriggerRatio       float64 // 默认 0.7（maxContext 的百分比）
	Prompt             string  // 压缩话术（capability/system/summary.md）
	CompactSubsessions bool
}

// CompactionSettings 是宿主可替换的压缩参数视图。
type CompactionSettings interface {
	Enabled() bool
	Trigger(maxContext *int) int
	Prompt() string
	CompactSubsessions() bool
}

// DefaultCompaction 是默认参数实现（与改造前 effectiveCompressTrigger 逐项一致）。
type DefaultCompaction struct{ cfg CompactionConfig }

// NewCompactionSettings 构造默认压缩参数；Ratio <= 0 → 0.7。
func NewCompactionSettings(cfg CompactionConfig) *DefaultCompaction {
	if cfg.TriggerRatio <= 0 {
		cfg.TriggerRatio = 0.7
	}
	return &DefaultCompaction{cfg: cfg}
}

func (d *DefaultCompaction) Enabled() bool { return d.cfg.Enabled }

// Trigger 返回实际生效阈值：显式 TriggerTokens > 0 优先；否则 maxContext（缺省 128000）× Ratio。
func (d *DefaultCompaction) Trigger(maxContext *int) int {
	if d.cfg.TriggerTokens > 0 {
		return d.cfg.TriggerTokens
	}
	window := 128000
	if maxContext != nil && *maxContext > 0 {
		window = *maxContext
	}
	return int(float64(window) * d.cfg.TriggerRatio)
}

func (d *DefaultCompaction) Prompt() string { return d.cfg.Prompt }

func (d *DefaultCompaction) CompactSubsessions() bool { return d.cfg.CompactSubsessions }
