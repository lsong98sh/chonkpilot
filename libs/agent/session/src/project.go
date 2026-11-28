// 投影 + reasoning 协议规则（纯函数）。
//
// 两条路径：
//   - **四步压缩策略（2026-11-14，生产路径）**：2.1 全量（原文，`ModeFull`）、2.2 简化
//     （`ProjectSimplified`：历史轮仅 text，当前轮恒完整）；
//   - **旧三段投影（`Project`）**：完整区 / 简化区 / 摘要区；**非生产路径** ——
//     `Composer.Build` 已不再调度（批次 3 删除 ModeZones / 默认分支），仅保留作诊断 / 测试工具。
//
// 旧三段结构（2026-09-25 口径 X）：
//   - 完整区（最近 `keepFullTurns` 轮 / `keepFullTokens` 内，**本轮恒保留**）→ 该 turn 的
//     全部消息原文（用户提问 / 中间文本 / 带 tool_calls 的 assistant / role=tool 结果 / 思考）；
//   - 简化区（再往前，brief token 累计 <= `briefBudget`）→ **【简化态原文】仅 text**
//     （`BriefMessages`：去 reasoning / tool_call / tool_result）；
//   - 摘要区（更早）→ 已由压缩落为前导 system 摘要（原样透传）；若仍有残留（压缩未及）→ 同按简化态投影。
//   - 被重试 / 恢复的 turn → 强制全量（forceFullLast）。
//
// 三段边界算法唯一来源 = `LocateZones`（**与压缩侧同一函数**）；token 估算唯一来源 =
// `EstimateTokensOfMessages`（字符数 / 2）。两者均已内化到本组件（不依赖 data）。
package session

import "github.com/lsong98sh/chonkpilot-agent/session/store"

// Project 按 turn 分组拼接（**三段结构**），另返回本次投影使用的三段计数
// （`LocateZones` 原样带回；组装结果 `Assembly.Zones` 据此换算 turn id，避免二次定位漂移）。
//
// storedFull/storedBrief = 各轮**预存** token（随 turn_tokens 伴随数组带回；升序、可短可长，
// 按**尾部对齐**，缺值回退实时估算，见 `ResolveStoredTokens`）。
// 只返回新切片（不修改入参元素），保证历史 / 快照不被污染。
func Project(msgs []Message, keepFullTurns, keepFullTokens, briefBudget int, storedFull, storedBrief []int, forceFullLast bool) ([]Message, store.Zones) {
	if len(msgs) == 0 {
		return msgs, store.Zones{}
	}
	// 以首个轮边界把前导（system 摘要等）与各 turn 切开；无用户提问 → 原样透传。
	first := FirstTurnBoundary(msgs)
	if first < 0 {
		return msgs, store.Zones{}
	}
	turns := SplitTurns(msgs[first:])
	// 各轮完整态 / 简化态 token（简化态构造 = BriefMessages，与压缩侧/预存同源）→ 预存优先。
	fullTokens := make([]int, len(turns))
	briefTokens := make([]int, len(turns))
	for i, t := range turns {
		raw := toDataMessages(t)
		fullTokens[i] = EstimateTokensOfMessages(raw)
		briefTokens[i] = EstimateTokensOfMessages(BriefMessages(raw))
	}
	fullTokens = ResolveStoredTokens(storedFull, fullTokens)
	briefTokens = ResolveStoredTokens(storedBrief, briefTokens)
	z := LocateZones(fullTokens, briefTokens, keepFullTurns, keepFullTokens, briefBudget)
	fullStart := len(turns) - z.FullTurns
	out := make([]Message, 0, len(msgs))
	out = append(out, msgs[:first]...)
	for i, t := range turns {
		if i >= fullStart || (forceFullLast && i == len(turns)-1) {
			out = append(out, t...) // 完整区：原文
			continue
		}
		// 简化区 / 摘要区残留：仅 text（去 reasoning / tool_call / tool_result）。
		out = append(out, fromDataMessages(BriefMessages(toDataMessages(t)))...)
	}
	return out, z
}

// TurnTokenCounts 计算一轮的**完整态**与**简化态** token 数（轮次结束时预存）。
//   - 完整态 = 该轮全部消息（与组装侧 `Project` 同一估算源）；
//   - 简化态 = **仅 text**（`BriefMessages`）——与组装侧简化区投影、压缩侧预算同一构造。
func TurnTokenCounts(turn []Message) (full, brief int) {
	raw := toDataMessages(turn)
	full = EstimateTokensOfMessages(raw)
	brief = EstimateTokensOfMessages(BriefMessages(raw))
	return full, brief
}

// HistoryAndCurrent 把「历史 + 当前轮」按轮边界切成两段（纯函数，四步策略 2.1/2.2 用）：
//   - history = 首个轮边界之前的全部消息（system 提示词 / 摘要）+ 除最后一轮外的全部轮次；
//   - current = **最后一轮**（当前进行中的 turn；恒保持完整原文）；
//   - histTurns = history 中的轮数（不含 current）。
//
// ok=false = 没有任何 user 轮边界（无从区分历史 / 当前）。只返回新切片，不修改入参元素。
func HistoryAndCurrent(msgs []Message) (history, current []Message, histTurns int, ok bool) {
	first := FirstTurnBoundary(msgs)
	if first < 0 {
		return nil, nil, 0, false
	}
	turns := SplitTurns(msgs[first:])
	histTurns = len(turns) - 1 // 最后一轮 = 当前轮
	if histTurns < 0 {
		histTurns = 0
	}
	history = append(history, msgs[:first]...)
	for _, t := range turns[:histTurns] {
		history = append(history, t...)
	}
	for _, t := range turns[histTurns:] {
		current = append(current, t...)
	}
	if len(current) == 0 {
		current = nil
	}
	return history, current, histTurns, true
}

// ProjectSimplified 按四步策略 2.2 投影：**历史轮**改为简化态（`BriefMessages`：去 reasoning /
// tool_calls / tool 结果），**当前轮保持完整原文**；首个轮边界之前的 system 前缀原样保留。
//
// histTurns = 历史轮数（`HistoryAndCurrent` / `TurnGroups` 口径）。histTurns <= 0 → 原样返回。
// 只返回新切片（不修改入参元素）。
func ProjectSimplified(msgs []Message, histTurns int) []Message {
	if len(msgs) == 0 || histTurns <= 0 {
		return msgs
	}
	first := FirstTurnBoundary(msgs)
	if first < 0 {
		return msgs
	}
	turns := SplitTurns(msgs[first:])
	out := make([]Message, 0, len(msgs))
	out = append(out, msgs[:first]...)
	for i, t := range turns {
		if i >= histTurns {
			out = append(out, t...) // 当前轮（及之后）：完整原文
			continue
		}
		out = append(out, fromDataMessages(BriefMessages(toDataMessages(t)))...)
	}
	return out
}

// ApplyReasoningRule 按 DeepSeek 协议规则决定思维链回传（对最终请求消息列表生效）：
//   - 带 tool_calls 的 assistant：reasoning 必须回传（后续所有轮次，线格式 reasoning_content）；
//   - 不带 tool_calls 的 assistant（及 tool/user/system）：不回传（协议会忽略，传了也无效）。
//
// 只返回新切片（不修改入参元素），保证历史 / 快照不被污染。
func ApplyReasoningRule(msgs []Message) []Message {
	out := make([]Message, len(msgs))
	copy(out, msgs)
	for i := range out {
		if out[i].Role != "assistant" || len(out[i].ToolCalls) == 0 {
			out[i].Reasoning = ""
		}
	}
	return out
}
