// groupdecide_test.go —— 群聊纯决策 L1（SESSION-1 外移：语义与宿主逐字等价）。
package component

import "testing"

func testRoster() []GroupMember {
	return []GroupMember{{Agent: "scn/main", Role: "发起者"}, {Agent: "b"}, {Agent: "c"}}
}

func TestGroupMentions(t *testing.T) {
	roster := testRoster()
	cases := []struct {
		name string
		body string
		want []string
	}{
		{"多条 @", "结论\n@b @c", []string{"b", "c"}},
		{"裸名归一到名册 agent", "结论\n@main", []string{"scn/main"}},
		{"@全体 归一", "结论\n@全体", []string{GroupAllMention}},
		{"@所有人 归一", "结论\n@所有人", []string{GroupAllMention}},
		{"无 @", "结论（无 @）", nil},
		{"未点名册内忽略", "结论\n@zzz", nil},
		{"标点剥离", "结论\n@b，@c。", []string{"b", "c"}},
		{"只看末行", "第一行 @b\n第二行无", nil},
	}
	for _, tc := range cases {
		if got := GroupMentions(tc.body, roster); len(got) != len(tc.want) ||
			(len(got) > 0 && (got[0] != tc.want[0] || (len(got) > 1 && got[1] != tc.want[1]))) {
			t.Errorf("%s: GroupMentions=%v，want %v", tc.name, got, tc.want)
		}
	}
}

func TestGroupIsPublic(t *testing.T) {
	if !GroupIsPublic(nil) || !GroupIsPublic([]string{GroupAllMention}) {
		t.Fatal("无 @ / @全体 应为公开条")
	}
	if GroupIsPublic([]string{"b"}) {
		t.Fatal("定向条不应判公开")
	}
}

func TestGroupMarkers(t *testing.T) {
	if !GroupIrrelevant("无关\n（本轮与我无关）") || GroupIrrelevant("这条有关") {
		t.Fatal("「无关」判定不符（首个非空行须恰为「无关」）")
	}
	if !GroupConverged("说明\n【已收敛】\n收尾") || GroupConverged("这是【已收敛】的内联说法") {
		t.Fatal("「已收敛」判定不符（须单独一行）")
	}
	if !GroupNotMet("摘要\n【未达成】") || GroupNotMet("未达成，但无标记") {
		t.Fatal("「未达成」判定不符（须单独一行）")
	}
}

func TestGroupRoundInput(t *testing.T) {
	if got := GroupRoundInput("b", "opening", nil); got != "opening" {
		t.Fatalf("prev 为空应喂布置任务，got %q", got)
	}
	prev := []GroupSay{
		{Agent: "b", Body: "公开结论", Public: true},
		{Agent: "c", Body: "只投给 c", Mentions: []string{"c"}},
		{Agent: "c", Body: "也投给 b", Mentions: []string{"b"}},
	}
	got := GroupRoundInput("b", "opening", prev)
	if want := "【本轮群聊发言】\n- b：公开结论\n- c：也投给 b\n"; len(got) < len(want) || got[:len(want)] != want {
		t.Fatalf("定向过滤不符：%q", got)
	}
	// 定向条未点到我且无公开条 → 回落布置任务。
	if got := GroupRoundInput("a", "opening", []GroupSay{{Agent: "c", Body: "x", Mentions: []string{"c"}}}); got != "opening" {
		t.Fatalf("无人投递应回落布置任务，got %q", got)
	}
}

func TestGroupNextTargets(t *testing.T) {
	roster := testRoster()
	if got := GroupNextTargets(roster, "scn/main", nil); len(got) != 1 || got[0].Agent != "scn/main" {
		t.Fatalf("无人发言应回落主 agent，got %v", got)
	}
	if got := GroupNextTargets(roster, "scn/main", []GroupSay{{Agent: "b", Body: "x", Public: true}}); len(got) != 3 {
		t.Fatalf("公开条应投给全体，got %v", got)
	}
	got := GroupNextTargets(roster, "scn/main", []GroupSay{{Agent: "b", Body: "x", Mentions: []string{"c"}}})
	if len(got) != 1 || got[0].Agent != "c" {
		t.Fatalf("定向条应只投被 @ 者，got %v", got)
	}
	// 名册顺序稳定（即使发言顺序相反）。
	got = GroupNextTargets(roster, "scn/main", []GroupSay{
		{Agent: "c", Body: "x", Mentions: []string{"c", "b"}},
	})
	if len(got) != 2 || got[0].Agent != "b" || got[1].Agent != "c" {
		t.Fatalf("应保持名册顺序，got %v", got)
	}
}

func TestGroupBoardHelpers(t *testing.T) {
	roster := testRoster()
	rows := []GroupRow{
		{Agent: "scn/main", Body: "布置任务"},                    // 首条不是结论
		{Agent: "b", Body: "b1", Mentions: []string{"c"}},    //
		{Agent: "c", Body: "c1", Mentions: []string{"b"}},    //
		{Agent: "b", Body: "b2"},                            //
	}
	counts := GroupConclusionCounts(rows, "scn/main")
	if counts["b"] != 2 || counts["c"] != 1 || counts["scn/main"] != 0 {
		t.Fatalf("结论计数不符：%v", counts)
	}
	last := GroupLastSays(rows, roster)
	if len(last) != 2 || last[0].Agent != "b" || last[0].Body != "b2" || !last[0].Public ||
		last[1].Agent != "c" || last[1].Body != "c1" {
		t.Fatalf("末条发言不符：%v", last)
	}
}

func TestGroupResumePlan(t *testing.T) {
	roster := testRoster()
	// 无轮次记录 → 从第 1 轮起、全体、saveFirst。
	if start, targets, prev, saveFirst := GroupResumePlan(nil, nil, roster, "scn/main"); start != 1 ||
		targets != nil || prev != nil || !saveFirst {
		t.Fatalf("无记录计划不符：%d %v %v %v", start, targets, prev, saveFirst)
	}
	// 最后一轮 b/c 都被叫到，仅 b 产结论 → 补跑 c。
	rounds := []GroupRound{{Round: 1, Agents: []string{"b", "c"}}}
	rows := []GroupRow{
		{Agent: "scn/main", Body: "布置任务"},
		{Agent: "b", Body: "b 的结论"},
	}
	start, targets, prev, saveFirst := GroupResumePlan(rounds, rows, roster, "scn/main")
	if start != 1 || saveFirst || len(targets) != 1 || targets[0].Agent != "c" {
		t.Fatalf("断点补跑计划不符：%d %v %v", start, targets, saveFirst)
	}
	if len(prev) != 1 || prev[0].Agent != "b" {
		t.Fatalf("已产结论者末条发言应作为首轮输入：%v", prev)
	}
	// 本轮已齐 → 从下一轮起、全体。
	rows = append(rows, GroupRow{Agent: "c", Body: "c 的结论"})
	if start, targets, prev, saveFirst := GroupResumePlan(rounds, rows, roster, "scn/main"); start != 2 ||
		targets != nil || prev != nil || !saveFirst {
		t.Fatalf("已齐计划不符：%d %v %v %v", start, targets, prev, saveFirst)
	}
}

func TestGroupWorkSessionID(t *testing.T) {
	if GroupWorkSessionID("g-1", "scn/a") == GroupWorkSessionID("g-1", "scn/b") ||
		GroupWorkSessionID("g-1", "scn/a") != GroupWorkSessionID("g-1", "scn/a") {
		t.Fatal("work_session id 应确定性且可区分")
	}
}

func TestGroupEnsureMain(t *testing.T) {
	roster := []GroupMember{{Agent: "b"}}
	got := GroupEnsureMain(roster, "main")
	if len(got) != 2 || got[0].Agent != "main" || got[0].Role != "发起者 / 兜底裁判" {
		t.Fatalf("主 agent 应置首位：%v", got)
	}
	if got := GroupEnsureMain(roster, "b"); len(got) != 1 || got[0].Agent != "b" {
		t.Fatalf("已在名册内不应改动：%v", got)
	}
}
