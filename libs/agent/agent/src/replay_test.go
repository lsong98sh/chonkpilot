// P5.4 conformance 基线：录制（Store 事件日志）→ 回放（state_changed 链）
// → 与最终快照投影对账；并覆盖群聊/模式转换/插话抢占/重试的确定性回放。
//
// 回放器不重跑 Runner，只把录下来的 state_changed 按 Seq 折叠：
//   - 每个 key（scope,id）的 From 必须等于上一条的 To（首条除外）；
//   - 折叠终值必须等于 Snapshot 的权威投影（turn/retry/tool/task/ask/member/chat）；
//   - 同一脚本化 Runner 重跑两次，归一化后的转移序列必须逐条相同。
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

// replayStep 是归一化后的 state_changed（跨次运行可比）。
type replayStep struct {
	Scope   string
	ID      string
	From    string
	To      string
	Reason  string
	Attempt int
}

// replayStateChanges 解析事件日志里的 state_changed 并校验链连续性。
func replayStateChanges(t *testing.T, evs []StoredEvent) []replayStep {
	t.Helper()
	cur := map[[2]string]string{}
	var out []replayStep
	for _, se := range evs {
		if se.Type != EventStateChanged {
			continue
		}
		var sc StateChanged
		if err := json.Unmarshal(se.Payload, &sc); err != nil {
			t.Fatalf("seq %d state_changed payload: %v (%s)", se.Seq, err, se.Payload)
		}
		key := [2]string{sc.Scope, sc.ID}
		if prev, ok := cur[key]; ok && sc.From != "" && prev != sc.From {
			t.Fatalf("replay break at seq %d %s/%s: from=%q, replayed=%q", se.Seq, sc.Scope, sc.ID, sc.From, prev)
		}
		cur[key] = sc.To
		out = append(out, replayStep{sc.Scope, sc.ID, sc.From, sc.To, sc.Reason, sc.Attempt})
	}
	return out
}

// replayFinals 返回折叠后的终值。
func replayFinals(trans []replayStep) map[[2]string]string {
	cur := map[[2]string]string{}
	for _, tr := range trans {
		cur[[2]string{tr.Scope, tr.ID}] = tr.To
	}
	return cur
}

// assertReplayProjection 把回放终值与 Snapshot 权威状态逐项对账。
func assertReplayProjection(t *testing.T, trans []replayStep, s Snapshot) {
	t.Helper()
	finals := replayFinals(trans)
	check := func(scope, id, want string) {
		if got, ok := finals[[2]string{scope, id}]; !ok {
			t.Fatalf("replay missing %s/%s (want %q)", scope, id, want)
		} else if got != want {
			t.Fatalf("replay %s/%s = %q, snapshot = %q", scope, id, got, want)
		}
	}
	check("chat", s.ChatID, string(s.Chat.Status))
	for _, turn := range s.Turns {
		check("turn", turn.TurnID, string(turn.Status))
		if turn.Retry != nil {
			check("retry", turn.TurnID, string(turn.Retry.Phase))
		}
		for _, tc := range turn.Inflight {
			check("tool", tc.CallID, string(tc.Phase))
		}
	}
	for _, task := range s.Tasks {
		check("task", task.ID, string(task.Status))
	}
	for _, ask := range s.Asks {
		check("ask", ask.ID, string(ask.Status))
	}
	for _, m := range s.Chat.Members {
		check("member", m.ID, string(m.Status))
	}
}

// normalizeTransitions 把运行相关的 ID（turn/step/retry 的 turnID、chatID）
// 归一化，便于跨次运行逐条比较；tool/task/ask/member 的脚本 ID 保持原样。
func normalizeTransitions(trans []replayStep, chatID string) []replayStep {
	out := make([]replayStep, len(trans))
	for i, tr := range trans {
		switch tr.Scope {
		case "turn", "step", "retry":
			tr.ID = "<turn>"
		case "chat":
			if tr.ID == chatID {
				tr.ID = "<chat>"
			}
		}
		out[i] = tr
	}
	return out
}

func replayLoad(t *testing.T, store *MemoryStore, scope Scope, chatID string) LoadedChat {
	t.Helper()
	lc, err := store.LoadChat(context.Background(), scope, chatID)
	if err != nil {
		t.Fatalf("load chat: %v", err)
	}
	return lc
}

// runReplayAskScenario 用 objectStateRunner 跑一轮含 step/tool/task/ask 的脚本。
func runReplayAskScenario(t *testing.T, tenant string) (Scope, string, *MemoryStore, LoadedChat) {
	t.Helper()
	scope := Scope{Tenant: tenant, Project: "replay"}
	_, c, store := confNewExternalChat(t, Config{Runner: &objectStateRunner{}, MailboxSize: 64}, scope)
	if _, err := c.Send(Text("ask me")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool {
		for _, ask := range c.Snapshot().Asks {
			if ask.ID == "ask1" && ask.Status == AskPending {
				return true
			}
		}
		return false
	})
	if _, err := c.AskAnswer("ask1", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })
	lc := replayLoad(t, store, scope, c.ID())
	return scope, c.ID(), store, lc
}

// ── 1. 状态机回放：录制日志 → 折叠 → 与快照对账 ─────────────────────

func TestConformanceReplayStateMachine(t *testing.T) {
	_, _, _, lc := runReplayAskScenario(t, "replay-sm")
	trans := replayStateChanges(t, lc.Events)
	assertReplayProjection(t, trans, *lc.Snapshot)

	// 必有关键转移存在（脚本覆盖 step/tool/task/ask/turn/chat）。
	want := map[[2]string]bool{
		{"step", lc.Snapshot.Turns[0].TurnID}: false,
		{"tool", "c1"}:                        false,
		{"task", "task1"}:                     false,
		{"ask", "ask1"}:                       false,
		{"turn", lc.Snapshot.Turns[0].TurnID}: false,
	}
	got := replayFinals(trans)
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("missing replayed transition %v (have %v)", k, got)
		}
		want[k] = true
	}
	// ask 必须从 pending 收敛到 answered（答复作为下一轮用户消息落历史）。
	if got := replayFinals(trans)[[2]string{"ask", "ask1"}]; got != string(AskAnswered) {
		t.Fatalf("ask replay = %q", got)
	}
}

// ── 2. 重试回放：scheduled → succeeded 链 + Turn retrying → running ──

func TestConformanceReplayRetry(t *testing.T) {
	scope := Scope{Tenant: "replay-retry", Project: "retry"}
	_, c, store := confNewExternalChat(t, Config{Runner: &retryScheduledRunner{attempt: 2}, MailboxSize: 64}, scope)
	if _, err := c.Send(Text("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })

	lc := replayLoad(t, store, scope, c.ID())
	trans := replayStateChanges(t, lc.Events)
	assertReplayProjection(t, trans, *lc.Snapshot)

	var chain []string
	for _, tr := range trans {
		if tr.Scope == "turn" || tr.Scope == "retry" {
			chain = append(chain, tr.Scope+":"+tr.From+"->"+tr.To)
		}
	}
	want := []string{
		"turn:pending->running", // 开轮本地构造后首次上报
		"turn:running->retrying",
		"retry:->scheduled",
		"turn:retrying->running",
		"retry:scheduled->succeeded",
		"turn:running->complete",
	}
	for _, w := range want {
		found := false
		for _, g := range chain {
			if g == w {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing replay step %q (got %v)", w, chain)
		}
	}
}

// ── 3. 群聊 + 模式转换回放：single→group→single + round_robin ────────

func TestConformanceReplayModeTransitionsAndGroup(t *testing.T) {
	scope := Scope{Tenant: "replay-mode", Project: "group"}
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	_, c, store := confNewExternalChat(t, Config{Runner: runner}, scope)

	// single → group：介绍/交接轮由系统消息完成。
	if _, err := c.AddParticipant(Target{Agent: "reviewer", Role: "reviewer"}, WithTranscript(TranscriptSummary)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool {
		s := c.Snapshot()
		return s.Chat.Mode == ChatModeGroup && len(s.Chat.Members) == 2
	})
	// 内核不再轮转：无 mention 时连续两轮都取首目标 p1；发言顺序归宿主 groupdecide。
	for i := 1; i <= 2; i++ {
		if _, err := c.Send(Text(fmt.Sprintf("turn-%d", i))); err != nil {
			t.Fatal(err)
		}
		waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == i })
	}
	if got := c.Snapshot().Turns[0].Participant; got != "p1" {
		t.Fatalf("group turn 1 participant = %q", got)
	}
	if got := c.Snapshot().Turns[1].Participant; got != "p1" {
		t.Fatalf("group turn 2 participant = %q", got)
	}

	// group → single：移除 p2，下一轮回到 p1。
	if _, err := c.RemoveParticipant("p2"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool {
		s := c.Snapshot()
		return s.Chat.Mode == ChatModeSingle && len(s.Chat.Members) == 1
	})
	if _, err := c.Send(Text("after remove")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 3 })
	if got := c.Snapshot().Turns[2].Participant; got != "p1" {
		t.Fatalf("single turn participant = %q", got)
	}

	lc := replayLoad(t, store, scope, c.ID())
	trans := replayStateChanges(t, lc.Events)
	assertReplayProjection(t, trans, *lc.Snapshot)

	// mode_changed 两个方向各一次，且 member/chat 状态可回放。
	var modes []map[string]any
	for _, se := range lc.Events {
		if se.Type != EventModeChanged {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(se.Payload, &m); err != nil {
			t.Fatalf("mode_changed payload: %v", err)
		}
		modes = append(modes, m)
	}
	if len(modes) != 2 {
		t.Fatalf("mode_changed events = %d, want 2 (%+v)", len(modes), modes)
	}
	if fmt.Sprint(modes[0]["from"]) != string(ChatModeSingle) || fmt.Sprint(modes[0]["to"]) != string(ChatModeGroup) {
		t.Fatalf("mode_changed[0] = %+v", modes[0])
	}
	if fmt.Sprint(modes[1]["from"]) != string(ChatModeGroup) || fmt.Sprint(modes[1]["to"]) != string(ChatModeSingle) {
		t.Fatalf("mode_changed[1] = %+v", modes[1])
	}
}

// ── 4. 插话抢占回放：事件序列固定 + 状态链连续 ───────────────────────

func TestConformanceReplayInsertPreemption(t *testing.T) {
	scope := Scope{Tenant: "replay-insert", Project: "insert"}
	_, c, store := confNewExternalChat(t, Config{Runner: &insertEchoRunner{started: make(chan struct{})}}, scope)
	if _, err := c.Send(Text("run task")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, confTimeout, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn != "" && s.Turns[0].Status == TurnAwaitingTask && s.Turns[0].Interruptibility == AllInterruptible
	})
	if r, err := c.Send(Text("interrupt", Insert(), StrictInsert())); err != nil || !r.Accepted {
		t.Fatalf("strict insert: %+v %v", r, err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })

	lc := replayLoad(t, store, scope, c.ID())
	trans := replayStateChanges(t, lc.Events)
	assertReplayProjection(t, trans, *lc.Snapshot)

	// 工具在录制里只经历 waiting → settled，不出现第二个 waiting/伪造终态。
	var toolPhases []string
	for _, tr := range trans {
		if tr.Scope == "tool" && tr.ID == "c1" {
			toolPhases = append(toolPhases, tr.From+"->"+tr.To)
		}
	}
	// 初始阶段 waiting 不是 pending 的合法后继（工具必须先 dispatch），
	// 因此录制里只有真正发生的 waiting→settled 转移；初始阶段由 Inflight 投影承载。
	want := []string{"waiting->settled"}
	if fmt.Sprint(toolPhases) != fmt.Sprint(want) {
		t.Fatalf("tool phases = %v, want %v", toolPhases, want)
	}
	if got := replayFinals(trans)[[2]string{"tool", "c1"}]; got != string(ToolSettled) {
		t.Fatalf("tool replay final = %q", got)
	}
	if lateTextIndex(lc.Snapshot.Messages, "interrupt") < 0 {
		t.Fatalf("insert message missing from recorded snapshot: %+v", lc.Snapshot.Messages)
	}
}

// ── 5. 确定性：同一脚本两次运行的归一化转移序列必须逐条相同 ──────────

func TestConformanceReplayDeterminism(t *testing.T) {
	_, _, _, first := runReplayAskScenario(t, "replay-det-1")
	_, _, _, second := runReplayAskScenario(t, "replay-det-2")

	a := normalizeTransitions(replayStateChanges(t, first.Events), first.ChatID)
	b := normalizeTransitions(replayStateChanges(t, second.Events), second.ChatID)
	if len(a) != len(b) {
		t.Fatalf("transition count differs: %d vs %d\nfirst=%v\nsecond=%v", len(a), len(b), a, b)
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("transition %d differs: %+v vs %+v", i, a[i], b[i])
		}
	}
}
