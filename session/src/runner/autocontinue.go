package runner

import "time"

// DefaultAutoContinueMax 是每次中断最多自动续写次数（方式 B，迁移前 llm/server `maxAutoContinue`）。
const DefaultAutoContinueMax = 3

// ContinueConfig 是 usr 级自动续写配置（宿主解析后的快照；runner 不读配置）。
type ContinueConfig struct {
	Enabled bool          // usr `autoContinue` 开关
	Delay   time.Duration // usr `autoContinueDelaySec`（0 = 立即续写）
	Text    string        // 续写注入的 user 文本（空 → 引擎缺省「继续」）
}

// AutoContinue 是本轮**实际生效**的自动续写参数（2H §3.1「自动续写参数推导」）。
type AutoContinue struct {
	Enabled bool
	Delay   time.Duration
	Text    string
	Max     int
}

// DeriveAutoContinue 折算本轮自动续写参数：usr 开关 && 非子轮次（子轮次恒不续写，
// 活动会话恒为主会话 / 群聊窗口）；其余参数原样透传，次数上限取 DefaultAutoContinueMax。
func DeriveAutoContinue(cfg ContinueConfig, subTurn bool) AutoContinue {
	return AutoContinue{
		Enabled: cfg.Enabled && !subTurn,
		Delay:   cfg.Delay,
		Text:    cfg.Text,
		Max:     DefaultAutoContinueMax,
	}
}

// EngineDelay 返回传给执行引擎的宽限期：生产 `delay<=0` = 立即续写，而引擎零值表示
// 「未设」（回落 600s）→ 非正值折成正的最小时长。`llm-interrupted.auto_continue_delay_ms`
// 仍按原值（0）上报，与本折算无关。
func (a AutoContinue) EngineDelay() time.Duration {
	if a.Delay <= 0 {
		return time.Nanosecond
	}
	return a.Delay
}
