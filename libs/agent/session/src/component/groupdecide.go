// groupdecide.go —— 群聊决策（纯函数，SESSION-1 外移 2026-10-31）。
//
// 2G §1.1 / §6：群聊不另立组件。群聊投递策略（历史 Relay / Fanout / Record）已随组件
// Dispatch 入口删除（生产不使用；2026-11-16 inbox 架构整理）。本文件承载群聊的**纯判定**：
// `@` 解析与归一、公开/定向、收敛/无关/未达标记、下一轮投递对象、本轮输入拼装、断点补跑计划、
// 展示板结论计数与末条发言。**无 IO、无 goroutine、不持锁**。
//
// 宿主（`src/lib/llm/server/groupchat_sched.go`）只保留副作用：读名册 / 读写展示板 /
// 起子轮次 / 生命周期回写 / 消息广播。语义与抽取前**逐字一致**（同一套机读约定与名册顺序）。
package component

import (
	"hash/fnv"
	"strings"
)

// 群聊机读约定常量（与宿主历史取值逐字一致，见群聊设计方案 §2/§5）。
const (
	// GroupIrrelevantMarker 判「无关」：回复首个非空行恰为此。
	GroupIrrelevantMarker = "无关"
	// GroupConvergedMarker 判「收敛」：文本中单独一行恰为此。
	GroupConvergedMarker = "【已收敛】"
	// GroupNotMetMarker 判「未达成」：到顶终审文本中出现此标记。
	GroupNotMetMarker = "【未达成】"
	// GroupAllMention 是 `@全体` 的归一标记（`@所有人`/`@all` 等亦归一为此）。
	GroupAllMention = "全体"
)

// GroupMember 是名册项（`seq` = 名单固定顺序，依次叫号）。
type GroupMember struct {
	Agent string
	Role  string
	Seq   int
}

// GroupSay 是一条已上屏的群聊发言（或用于计算下一轮投递的本轮发言快照）。
type GroupSay struct {
	Agent    string
	Body     string
	Mentions []string
	Public   bool
}

// GroupRow 是展示板上的一行原始消息（只保留决策需要的字段；顺序 = 展示板顺序）。
type GroupRow struct {
	Agent    string
	Body     string
	Mentions []string
}

// GroupRound 是一个大轮次的投递记录（`group_round_targets` 的一行）。
type GroupRound struct {
	Round  int
	Agents []string
}

// GroupMentions 解析发言**末行**的 `@` 名单并归一到名册 agent：
// `@全体` / `@所有人` / `@all` → 归一为 `[GroupAllMention]`；未点名册内 → 忽略。
func GroupMentions(body string, roster []GroupMember) []string {
	line := groupLastNonEmptyLine(body)
	if line == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(line, isMentionDelim) {
		tok = strings.TrimSpace(tok)
		if !strings.HasPrefix(tok, "@") {
			continue
		}
		name := strings.Trim(strings.TrimSpace(strings.TrimPrefix(tok, "@")), "。，,.、:：；;!！?？\"'（）()[]【】<>")
		if name == "" {
			continue
		}
		if isAllMentionName(name) {
			return []string{GroupAllMention} // @全体 → 公开条
		}
		if a, ok := resolveMention(name, roster); ok && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// GroupIsPublic 判定一条发言是否公开（无 `@` 或 `@全体` → 投给全体）。
func GroupIsPublic(mentions []string) bool {
	if len(mentions) == 0 {
		return true
	}
	for _, m := range mentions {
		if m == GroupAllMention {
			return true
		}
	}
	return false
}

// GroupIrrelevant 判定参与者回复是否「无关」：首个非空行恰为「无关」。
func GroupIrrelevant(body string) bool {
	return groupFirstNonEmptyLine(body) == GroupIrrelevantMarker
}

// GroupConverged 判定主 agent 是否判「收敛」：文本中**单独一行**为「【已收敛】」。
func GroupConverged(body string) bool {
	return hasMarkerLine(body, GroupConvergedMarker)
}

// GroupNotMet 判定终审是否「未达成」：文本中**单独一行**为「【未达成】」。
func GroupNotMet(body string) bool {
	return hasMarkerLine(body, GroupNotMetMarker)
}

// GroupRoundInput 组装本轮喂给某参与者的输入（上一轮发言合并成一条，按 `@` 过滤）。
// prev 为空（首轮 / 无人认领后的兜底轮）→ 喂布置任务（opening）。
func GroupRoundInput(agent, opening string, prev []GroupSay) string {
	if len(prev) == 0 {
		return opening
	}
	var b strings.Builder
	b.WriteString("【本轮群聊发言】\n")
	n := 0
	for _, m := range prev {
		if !m.Public && !containsString(m.Mentions, agent) {
			continue // 定向条（@某人）未点到我 → 不投递
		}
		b.WriteString("- " + m.Agent + "：" + m.Body + "\n")
		n++
	}
	if n == 0 {
		return opening
	}
	b.WriteString("（以上为本轮投递给你的发言。判断与你是否相关：相关就直接给出结论；无关则只回复「无关」。用回复的最后一行 @ 下一个叫谁。）")
	return b.String()
}

// GroupNextTargets 由本轮发言算下一轮投递对象：公开条 → 全体；定向条 → 仅被 `@` 者。
// 无人认领（本轮无人发言）→ 主 agent 兜底；算不出 → 亦回落主 agent。
func GroupNextTargets(roster []GroupMember, mainAgent string, spoken []GroupSay) []GroupMember {
	if len(spoken) == 0 {
		return GroupMainOnly(roster, mainAgent)
	}
	anyPublic := false
	want := map[string]bool{}
	for _, m := range spoken {
		if m.Public {
			anyPublic = true
			continue
		}
		for _, a := range m.Mentions {
			want[a] = true
		}
	}
	out := make([]GroupMember, 0, len(roster))
	for _, p := range roster { // 保持名单固定顺序
		if anyPublic || want[p.Agent] {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return GroupMainOnly(roster, mainAgent)
	}
	return out
}

// GroupMainOnly 返回主 agent 单项（兜底）；主 agent 不在名册 → nil。
func GroupMainOnly(roster []GroupMember, mainAgent string) []GroupMember {
	for _, p := range roster {
		if p.Agent == mainAgent {
			return []GroupMember{p}
		}
	}
	return nil
}

// GroupConclusionCounts 统计展示板上各 `sender_agent` 的**结论文数**：
// 首条消息 = 主 agent 的布置任务（`role=user`，**不是结论**）→ 从主 agent 计数中扣除 1。
func GroupConclusionCounts(rows []GroupRow, mainAgent string) map[string]int {
	counts := map[string]int{}
	for _, m := range rows {
		if m.Agent != "" {
			counts[m.Agent]++
		}
	}
	if counts[mainAgent] > 0 {
		counts[mainAgent]-- // 扣掉首条布置任务
	}
	return counts
}

// GroupLastSays 返回展示板上各 `sender_agent` 的**末条**发言（断点补跑重建「本轮已发生发言」）。
// 跳过首条（= 布置任务）；按名册顺序稳定输出。
func GroupLastSays(rows []GroupRow, roster []GroupMember) []GroupSay {
	if len(rows) == 0 {
		return nil
	}
	last := map[string]GroupSay{}
	for i, m := range rows {
		if i == 0 {
			continue // 首条 = 布置任务，非本轮发言
		}
		if m.Agent == "" {
			continue
		}
		last[m.Agent] = GroupSay{
			Agent: m.Agent, Body: m.Body, Mentions: m.Mentions, Public: GroupIsPublic(m.Mentions),
		}
	}
	out := make([]GroupSay, 0, len(last))
	for _, p := range roster { // 名单固定顺序
		if m, ok := last[p.Agent]; ok {
			out = append(out, m)
		}
	}
	return out
}

// GroupResumePlan 计算续跑计划（断点补跑；纯读 + 纯计算）：
//   - 读最后一个大轮次的投递对象 → 逐个比对「本轮是否已产结论」
//     （展示板结论计数 vs 该 agent 截至该轮的累计被投递次数）→ 无结论者 = 待补跑；
//   - 有待补跑者 → (start=该轮, targets=待补跑者, prev=已产结论者末条发言, saveFirst=false)；
//   - 无待补跑者（本轮已齐 / 无轮次记录）→ (start=该轮+1 或 1, targets=nil(全体), prev=nil, saveFirst=true)。
func GroupResumePlan(rounds []GroupRound, rows []GroupRow, roster []GroupMember, mainAgent string) (int, []GroupMember, []GroupSay, bool) {
	if len(rounds) == 0 {
		return 1, nil, nil, true
	}
	last := rounds[len(rounds)-1]
	start := last.Round
	// 各 agent 被投递的**累计**次数（截至最后一个大轮次）。
	targeted := map[string]int{}
	for _, t := range rounds {
		for _, a := range t.Agents {
			targeted[a]++
		}
	}
	concluded := GroupConclusionCounts(rows, mainAgent)
	pending := map[string]bool{}
	for _, a := range last.Agents {
		if concluded[a] < targeted[a] {
			pending[a] = true // 本轮尚未产结论 → 补跑
		}
	}
	if len(pending) == 0 {
		return last.Round + 1, nil, nil, true
	}
	// 已产结论者：取其在展示板上的**末条**发言，重建「本轮已发生发言」作为首轮输入。
	lastSpoken := map[string]GroupSay{}
	for _, m := range GroupLastSays(rows, roster) {
		if !pending[m.Agent] {
			lastSpoken[m.Agent] = m
		}
	}
	targets := make([]GroupMember, 0, len(pending))
	for _, p := range roster { // 保持名单固定顺序
		if pending[p.Agent] {
			targets = append(targets, p)
		}
	}
	var prev []GroupSay
	for _, p := range roster {
		if m, ok := lastSpoken[p.Agent]; ok {
			prev = append(prev, m)
		}
	}
	return start, targets, prev, false
}

// GroupWorkSessionID 计算参与者干活子会话的**确定性 id**（跨轮复用；同一 `(群聊, agent)` 恒同 id）。
// agent 名可能含 `/`（`<场景id>/<agent名>`）等非安全字符 → 净化 + 追加短哈希防碰撞。
func GroupWorkSessionID(groupID, agent string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(agent))
	return "work-" + groupID + "-" + sanitizeIDSeg(agent) + "-" + u32hex(h.Sum32())
}

// GroupEnsureMain 保证主 agent 在名册内：不在 → 置首位（角色标注「发起者 / 兜底裁判」）。
func GroupEnsureMain(roster []GroupMember, mainAgent string) []GroupMember {
	if mainAgent == "" {
		return roster
	}
	for _, p := range roster {
		if p.Agent == mainAgent {
			return roster
		}
	}
	return append([]GroupMember{{Agent: mainAgent, Role: "发起者 / 兜底裁判"}}, roster...)
}

// ── 内部纯工具 ────────────────────────────────────────────────────

// isMentionDelim 是 mention 分词分隔符（空白 / 常见中英标点）。
func isMentionDelim(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '，', ',', '、', '；', ';', '。', '|', '/':
		return true
	}
	return false
}

// resolveMention 把 `@` 名归一到名册 agent：精确命中 → 命中；否则按裸名（`<场景id>/<agent名>`
// 的末段）命中名册中唯一同名者。
func resolveMention(name string, roster []GroupMember) (string, bool) {
	for _, p := range roster {
		if p.Agent == name {
			return name, true
		}
	}
	hit, n := "", 0
	for _, p := range roster {
		if _, bare := splitAgentName(p.Agent); bare == name {
			hit, n = p.Agent, n+1
		}
	}
	if n == 1 {
		return hit, true
	}
	return "", false
}

// splitAgentName 拆分 agent 引用（`<场景id>/<agent名>` 或裸名）为 (场景id, agent名)。
func splitAgentName(ref string) (scenarioID, name string) {
	if i := strings.Index(ref, "/"); i >= 0 {
		return strings.TrimSpace(ref[:i]), strings.TrimSpace(ref[i+1:])
	}
	return "", strings.TrimSpace(ref)
}

// isAllMentionName 判定是否为「全体」类 mention 名。
func isAllMentionName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "全体", "所有人", "大家", "all", "everyone", "everybody":
		return true
	}
	return false
}

// hasMarkerLine 判定文本中是否有**单独一行**恰为目标标记（去首尾空白后逐行比较）。
func hasMarkerLine(text, marker string) bool {
	for _, ln := range strings.Split(text, "\n") {
		if strings.TrimSpace(ln) == marker {
			return true
		}
	}
	return false
}

// groupFirstNonEmptyLine 返回首个非空行（去首尾空白）；全空 → ""。
func groupFirstNonEmptyLine(text string) string {
	for _, ln := range strings.Split(text, "\n") {
		if strings.TrimSpace(ln) != "" {
			return strings.TrimSpace(ln)
		}
	}
	return ""
}

// groupLastNonEmptyLine 返回最后一个非空行（去首尾空白）；全空 → ""。
func groupLastNonEmptyLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.TrimSpace(lines[i])
		}
	}
	return ""
}

// containsString 判定字符串切片是否含目标。
func containsString(list []string, v string) bool {
	for _, e := range list {
		if e == v {
			return true
		}
	}
	return false
}

// sanitizeIDSeg 保留字母数字与 `_`/`-`，其余替换为 `_`（会话 id 安全段）。
// utilguard:allow: 字符集不含 '.'，且空值回落 "agent"，与 strx.SafeSeg（保留 '.'、回落参数）不同。
func sanitizeIDSeg(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "agent"
	}
	return b.String()
}

// u32hex 32 位无符号整数 → 8 位小写十六进制。
func u32hex(v uint32) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		out[i] = digits[v&0xf]
		v >>= 4
	}
	return string(out)
}
