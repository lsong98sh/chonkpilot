// Package policies 是 agent 内核策略的**默认实现**集合。
//
// 定位：内核只定义接口与调用时机；本包提供"与改造前逐项一致"的默认实现，
// 宿主默认装配它，也可整体替换为自定义策略。
//
// 约束：默认实现必须是纯决策（无 IO、无事件、无阻塞）。
package policies

import "github.com/lsong98sh/chonkpilot-agent/agent"

// DefaultCancel 是工具取消模式的默认策略。
//
// 与改造前 resolveCancelMode 逐项一致：
//   - 不可逆 → cooperative（绝不 abort）
//   - 只读 → abort（不改外部状态，杀掉安全）
//   - 其余 → cooperative
type DefaultCancel struct{}

func (DefaultCancel) CancelMode(m agent.ToolMeta) agent.CancelMode {
	switch {
	case m.Risk == agent.RiskIrreversible:
		return agent.CancelCooperativeMode
	case m.ReadOnly:
		return agent.CancelAbortMode
	default:
		return agent.CancelCooperativeMode
	}
}

// DefaultContinue 是自动续写的默认策略。
//
// 与改造前 canContinue 逐项一致：开关关闭 / 上限 <= 0 / 已用尽 → 不续写；
// 文案原样透传（空 = 内核回落 ContinuePrompt）。
type DefaultContinue struct{}

func (DefaultContinue) Continue(in agent.ContinueInput) agent.ContinueDecision {
	if !in.Enabled || in.Max <= 0 || in.Continues >= in.Max {
		return agent.ContinueDecision{}
	}
	return agent.ContinueDecision{Continue: true, Text: in.Text}
}

// Default 返回内核默认策略集合（宿主装配入口）。
func Default() agent.Policies {
	return agent.Policies{
		Cancel:   DefaultCancel{},
		Continue: DefaultContinue{},
	}
}
