// group_test.go —— 群聊两表的 L1（P4-2 批次 E）：
// 名单（顺序 = Seq、去重、空 agent 跳过、整表替换、会话隔离）· 投递对象（幂等覆盖、轮次升序、
// 非法轮次拒绝、缺省读空）。
package sessioncomponent

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

func newGroupFixture(t *testing.T) *Component {
	t.Helper()
	c, err := New(Options{Store: store.NewMemory(), Clock: fixedClock{t: mustTime()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestGroupParticipants(t *testing.T) {
	c := newGroupFixture(t)
	const g1, g2 = "g1", "g2"
	if list, err := c.GroupParticipantsLoad(GroupParticipantsLoadCmd{SessionID: g1}); err != nil || len(list) != 0 {
		t.Fatalf("空名单应返回空数组：%v err=%v", list, err)
	}
	if err := c.GroupParticipantsSave(GroupParticipantsSaveCmd{SessionID: g1, List: []GroupParticipant{
		{Agent: "主", Role: "发起者"},
		{Agent: "  "},
		{Agent: "审查", Role: "审 diff"},
		{Agent: "审查", Role: "重复忽略"},
		{Agent: "测试", Role: "回归"},
	}}); err != nil {
		t.Fatalf("save: %v", err)
	}
	list, err := c.GroupParticipantsLoad(GroupParticipantsLoadCmd{SessionID: g1})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []struct{ agent, role string }{{"主", "发起者"}, {"审查", "审 diff"}, {"测试", "回归"}}
	if len(list) != len(want) {
		t.Fatalf("名单长度 = %d：%+v", len(list), list)
	}
	for i, w := range want {
		if list[i].Agent != w.agent || list[i].Role != w.role || list[i].Seq != i+1 || list[i].SessionID != g1 {
			t.Fatalf("名单[%d] = %+v", i, list[i])
		}
	}
	// 隔离。
	if err := c.GroupParticipantsSave(GroupParticipantsSaveCmd{SessionID: g2, List: []GroupParticipant{{Agent: "别的"}}}); err != nil {
		t.Fatalf("save g2: %v", err)
	}
	if l1, _ := c.GroupParticipantsLoad(GroupParticipantsLoadCmd{SessionID: g1}); len(l1) != 3 {
		t.Fatalf("g1 被 g2 污染：%+v", l1)
	}
	// 整表替换：移除「审查」，重排 seq。
	if err := c.GroupParticipantsSave(GroupParticipantsSaveCmd{SessionID: g1, List: []GroupParticipant{
		{Agent: "测试", Role: "回归"}, {Agent: "主", Role: "兜底"},
	}}); err != nil {
		t.Fatalf("save 2: %v", err)
	}
	list, _ = c.GroupParticipantsLoad(GroupParticipantsLoadCmd{SessionID: g1})
	if len(list) != 2 || list[0].Agent != "测试" || list[0].Seq != 1 || list[1].Agent != "主" || list[1].Role != "兜底" {
		t.Fatalf("整表替换不符：%+v", list)
	}
	// 清空。
	if err := c.GroupParticipantsSave(GroupParticipantsSaveCmd{SessionID: g1}); err != nil {
		t.Fatalf("save empty: %v", err)
	}
	if l, _ := c.GroupParticipantsLoad(GroupParticipantsLoadCmd{SessionID: g1}); len(l) != 0 {
		t.Fatalf("清空后应为空：%+v", l)
	}
}

func TestGroupRoundTargets(t *testing.T) {
	c := newGroupFixture(t)
	const g1, g2 = "g1", "g2"
	if err := c.GroupRoundTargetsSave(GroupRoundTargetsSaveCmd{SessionID: g1, Round: 0, Agents: []string{"A"}}); err == nil {
		t.Fatal("round=0 应被拒绝")
	}
	for _, r := range []struct {
		round  int
		agents []string
	}{
		{1, []string{"主", "审查"}},
		{2, []string{"审查"}},
		{10, []string{"测试", "审查"}},
		{11, nil},
	} {
		if err := c.GroupRoundTargetsSave(GroupRoundTargetsSaveCmd{SessionID: g1, Round: r.round, Agents: r.agents}); err != nil {
			t.Fatalf("save %d: %v", r.round, err)
		}
	}
	// 幂等覆盖。
	if err := c.GroupRoundTargetsSave(GroupRoundTargetsSaveCmd{SessionID: g1, Round: 1, Agents: []string{"主"}}); err != nil {
		t.Fatalf("rewrite 1: %v", err)
	}
	all, err := c.GroupRoundTargetsLoad(GroupRoundTargetsLoadCmd{SessionID: g1})
	if err != nil || len(all) != 4 {
		t.Fatalf("全轮读取应为 4 条：%+v err=%v", all, err)
	}
	for i, wantRound := range []int{1, 2, 10, 11} {
		if all[i].Round != wantRound || all[i].SessionID != g1 {
			t.Fatalf("轮次升序不符：位置 %d = %+v", i, all[i])
		}
	}
	if len(all[0].Agents) != 1 || all[0].Agents[0] != "主" {
		t.Fatalf("第 1 轮应被覆盖：%+v", all[0].Agents)
	}
	if all[3].Agents == nil || len(all[3].Agents) != 0 {
		t.Fatalf("空投递对象应落空数组：%+v", all[3].Agents)
	}
	// 单轮读数 / 未命中。
	if one, err := c.GroupRoundTargetsLoad(GroupRoundTargetsLoadCmd{SessionID: g1, Round: 10}); err != nil || len(one) != 1 {
		t.Fatalf("单轮读取 10：%+v err=%v", one, err)
	}
	if miss, err := c.GroupRoundTargetsLoad(GroupRoundTargetsLoadCmd{SessionID: g1, Round: 3}); err != nil || len(miss) != 0 {
		t.Fatalf("未写入轮次应为空：%+v err=%v", miss, err)
	}
	// 隔离。
	if err := c.GroupRoundTargetsSave(GroupRoundTargetsSaveCmd{SessionID: g2, Round: 1, Agents: []string{"别的"}}); err != nil {
		t.Fatalf("save g2: %v", err)
	}
	if l, _ := c.GroupRoundTargetsLoad(GroupRoundTargetsLoadCmd{SessionID: g1}); len(l) != 4 {
		t.Fatalf("g1 被 g2 污染：%+v", l)
	}
}
