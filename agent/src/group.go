// GroupPolicy 是群聊发言者仲裁的纯决策端口（P5.1，§5.9）。
//
// 契约：
//   - Next 只读 GroupState，不读写 Chat、不发事件、不阻塞、不缓存可变状态；
//     相同输入必须得到相同输出（callbacks 只观察，不能决定发言者）。
//   - Chat 保存返回的 NextCursor，并在下一次决策时作为 GroupState.Cursor 回填；
//     round_robin 的游标推进因此只发生在 Chat loop 内，不在策略里。
//   - Index 越界（含空参与者集）由 Chat 回退到 0（空集则不分派）。
package agent

// GroupState 是 GroupPolicy.Next 的唯一输入。
type GroupState struct {
	Targets  []Target // 只读；按成员顺序
	Mentions []string // 触发消息的 @提示，原样传入（agent 或 role）
	Policy   string   // ChatOptions.Group.Policy：round_robin（默认）/ mention / first
	Cursor   int      // 上一轮 NextCursor 的回填值
}

// GroupDecision 是下一轮发言者在 Targets 中的下标与下一游标。
type GroupDecision struct {
	Index      int
	NextCursor int
}

// GroupPolicy 是纯决策接口；实现不得持有跨轮可变状态。
type GroupPolicy interface {
	Next(GroupState) GroupDecision
}

// GroupPolicyFunc 让函数直接满足 GroupPolicy（便于宿主注入简单策略）。
type GroupPolicyFunc func(GroupState) GroupDecision

func (f GroupPolicyFunc) Next(s GroupState) GroupDecision {
	if f == nil {
		return defaultGroupPolicy{}.Next(s)
	}
	return f(s)
}

// DefaultGroupPolicy 返回与旧运行时一致的内置策略：
//   - 显式 @mention（agent 或 role）优先命中第一个匹配目标，且不推进游标；
//   - 无 mention 时：first / mention → 0；round_robin（默认）→ Cursor % N，
//     并返回 NextCursor = Cursor + 1；
//   - 单目标恒为 0；空参与者集返回 -1。
func DefaultGroupPolicy() GroupPolicy { return defaultGroupPolicy{} }

type defaultGroupPolicy struct{}

func (defaultGroupPolicy) Next(s GroupState) GroupDecision {
	n := len(s.Targets)
	if n == 0 {
		return GroupDecision{Index: -1}
	}
	if n == 1 {
		return GroupDecision{Index: 0, NextCursor: s.Cursor}
	}
	for i, t := range s.Targets {
		for _, mention := range s.Mentions {
			if (t.Agent != "" && string(t.Agent) == mention) ||
				(t.Role != "" && string(t.Role) == mention) {
				return GroupDecision{Index: i, NextCursor: s.Cursor}
			}
		}
	}
	switch s.Policy {
	case "first", "mention":
		return GroupDecision{Index: 0, NextCursor: s.Cursor}
	default: // round_robin
		cursor := s.Cursor
		if cursor < 0 {
			cursor = 0
		}
		return GroupDecision{Index: cursor % n, NextCursor: cursor + 1}
	}
}
