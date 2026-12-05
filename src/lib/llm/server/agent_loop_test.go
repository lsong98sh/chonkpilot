// 一轮 turn 的生产接线：tc.loop 由 agentTurn（agent 消息 loop）执行；这里验证文本/截断/工具/插话终态。
package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAgentRuntimePilotTextTurn(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})

	rec := runEngineTurnCase(t, s, "s-ar-text", "t-ar-text",
		func(session, turn string, _ *eventLog) { sendTextTurn(s, session, turn, "hello") })
	if len(rec.msgs) != 2 {
		t.Fatalf("落库消息 = %v，want user+assistant", rec.msgs)
	}
	if !strings.Contains(rec.msgs[0], `role=user`) || !strings.Contains(rec.msgs[1], `role=assistant`) {
		t.Fatalf("消息顺序 = %v", rec.msgs)
	}
	if !strings.Contains(rec.complete, "status=complete") || !strings.Contains(rec.complete, "finish=stop") {
		t.Fatalf("终态 = %s", rec.complete)
	}
	if rec.recv != "hello" {
		t.Fatalf("llm-receive 文本 = %q, want hello", rec.recv)
	}
}

func TestAgentRuntimePilotLengthIncomplete(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})
	registerTestInstance(t, s)
	if res := dataCall(t, s, "data-user-config-save", map[string]any{
		"instance_id": "ins-test", "data": map[string]any{"autoContinue": false},
	}); res["ok"] != true {
		t.Fatalf("save user-config failed: %+v", res)
	}

	rec := runEngineTurnCase(t, s, "s-ar-len", "t-ar-len",
		func(session, turn string, _ *eventLog) { sendTextTurn(s, session, turn, "length") })
	if len(rec.msgs) != 2 {
		t.Fatalf("落库消息 = %v，want user+assistant(partial)", rec.msgs)
	}
	if !strings.Contains(rec.complete, "status=incomplete") || !strings.Contains(rec.complete, "finish=length") {
		t.Fatalf("终态 = %s，want incomplete/length", rec.complete)
	}
	if rec.recv != "part" {
		t.Fatalf("llm-receive = %q, want part", rec.recv)
	}
	// 截断提示（生产在 AutoContinue 关闭时补 llm-interrupted{code:LLM_INCOMPLETE}）。
	found := false
	for _, ev := range rec.events {
		if ev["code"] == "LLM_INCOMPLETE" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("缺少 LLM_INCOMPLETE 中断事件：%+v", rec.events)
	}
}

func TestAgentRuntimePilotSyncTool(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})
	rec := runEngineTurnCase(t, s, "s-ar-sync", "t-ar-sync",
		func(session, turn string, _ *eventLog) { sendTextTurn(s, session, turn, "sync tool please") })
	if len(rec.toolRows) != 1 || rec.toolRows[0] != "tc-sync|completed" {
		t.Fatalf("同步工具 tool 行 = %v", rec.toolRows)
	}
	if !strings.Contains(strings.Join(rec.msgs, "\n"), `content="file content"`) {
		t.Fatalf("同步结果未回喂：%v", rec.msgs)
	}
	if !strings.Contains(rec.complete, "status=complete") {
		t.Fatalf("终态 = %s", rec.complete)
	}
}

func TestAgentRuntimePilotAsyncTool(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})
	rec := runEngineTurnCase(t, s, "s-ar-async", "t-ar-async",
		func(session, turn string, _ *eventLog) { sendTextTurn(s, session, turn, "async tool please") })
	if len(rec.toolRows) != 1 || rec.toolRows[0] != "tc-1|completed" {
		t.Fatalf("异步工具 tool 行 = %v", rec.toolRows)
	}
	if !strings.Contains(strings.Join(rec.msgs, "\n"), `content="async file content"`) {
		t.Fatalf("异步结果未回填：%v", rec.msgs)
	}
	if !strings.Contains(rec.complete, "status=complete") {
		t.Fatalf("终态 = %s", rec.complete)
	}
}

func TestAgentRuntimePilotAsk(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})

	const session, turn = "s-ar-ask", "t-ar-ask"
	drive := func(session, turn string, log *eventLog) {
		sendTextTurn(s, session, turn, "ask please")
		ask := waitEvent(t, log, "ask-user", func(ev map[string]any) bool {
			return str(ev["ask_id"]) != ""
		})
		waitAskPlaceholder(t, turn)
		s.bus.Publish("session-ask-reply", jb(map[string]any{
			"ask_id": ask["ask_id"], "answer": "y",
		}))
	}
	rec := runEngineTurnCase(t, s, session, turn, drive)
	if len(rec.toolRows) != 1 || rec.toolRows[0] != "tc-ask|completed" {
		t.Fatalf("ask tool 行 = %v", rec.toolRows)
	}
	if len(rec.tasks) != 2 || rec.tasks[0] != "done|ask_user|done" || rec.tasks[1] != "started|ask_user|ask_user" {
		t.Fatalf("ask 任务树 = %v", rec.tasks)
	}
	delivered := waitAskAnswerDelivered(t, s, session, turn, "答：y")
	if !strings.Contains(delivered, "确认继续？") {
		t.Fatalf("答复未带原问题：%q", delivered)
	}
	waitTurnIdle(t, s, session)
}

func TestAgentRuntimePilotInsert(t *testing.T) {
	llm := insertLLMStub(t)
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})
	drive := func(session, turn string, log *eventLog) {
		sendTextTurn(s, session, turn, "请用慢工具")
		waitInsertable(t, s, session)
		res := inboxAddInsertMQ(t, s, session, "【ET】插话A")
		if str(res["type"]) != "insert" {
			t.Fatalf("工具等待期应分类为 insert：%+v", res)
		}
		// 插入帧立即请求 LLM 并回答插话。
		waitEvent(t, log, "insert answer", func(ev map[string]any) bool {
			if str(ev["type"]) != NotifyTypeText {
				return false
			}
			p, _ := ev["payload"].(map[string]any)
			return strings.Contains(str(p["text"]), "插话回答")
		})
		reportTask(t, s, "tk-tc-main", "manual result", session, turn)
	}
	rec := runEngineTurnCase(t, s, "s-ar-ins", "t-ar-ins", drive)
	if len(rec.toolRows) != 1 || rec.toolRows[0] != "tc-main|completed" {
		t.Fatalf("工具行 = %v", rec.toolRows)
	}
	joined := strings.Join(rec.msgs, "\n")
	if !strings.Contains(joined, `content="【ET】插话A"`) || !strings.Contains(joined, `content="插话回答"`) {
		t.Fatalf("插话/插入帧回答未落库：%v", rec.msgs)
	}
	if !strings.Contains(rec.complete, `text="完成"`) {
		t.Fatalf("终态文本 = %s", rec.complete)
	}
}

// 同轮次继续（llm-start{continue:true} + text-user）：新运行时以既有轮上下文为 History、
// 首条输入以 Kind=continue 落库，同一 turn 复用且 LLM 上下文不重复。
func TestAgentRuntimePilotContinue(t *testing.T) {
	llm, requests := recordLLMServer("ok-reply")
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, func(o *Options) {
	})
	const session, turn = "s-ar-cont", "t-ar-cont"
	startTurn(t, s, session, turn)
	sendTextTurn(s, session, turn, "first question")
	if c := lastComplete(collectTurn(t, s.bus, turn, 10*time.Second)); c == nil || str(c["status"]) != "complete" {
		t.Fatalf("first turn not complete: %+v", c)
	}
	waitTurnIdle(t, s, session)

	w := watchTurn(t, s.bus, turn)
	v := emitWait(t, s.bus, "session-start", jb(map[string]any{
		"req_id": "r-cont", "instance_id": "ins-test", "session": session, "turn": turn,
		"continue": true,
	}))
	res, _ := v.Result.(map[string]any)
	if ok, _ := res["accepted"].(bool); !ok || str(res["turn"]) != turn {
		t.Fatalf("continue start rejected: %+v", res)
	}
	s.bus.Publish("session-send", jb(map[string]any{
		"instance_id": "ins-test", "session": session, "turn": turn,
		"type": "text-user", "content": "继续",
	}))
	if c := lastComplete(w.waitComplete(10 * time.Second)); c == nil || str(c["status"]) != "complete" {
		t.Fatalf("continue turn not complete: %+v", c)
	}
	waitTurnIdle(t, s, session)

	recs := sessionTurnRecords(t, s, session)
	if len(recs) != 1 || str(recs[0]["turn_id"]) != turn {
		t.Fatalf("turns = %+v, want 仅复用 %q", recs, turn)
	}
	var kinds []string
	for _, m := range newSessionStore(s.bus, "ins-test").LoadMessages(turn) {
		if m.Role == "user" {
			kinds = append(kinds, m.Kind)
		}
	}
	if len(kinds) != 2 || kinds[0] != "text" || kinds[1] != assembleContinueKind {
		t.Fatalf("user kinds = %v, want [text %s]", kinds, assembleContinueKind)
	}
	reqs := requests()
	if len(reqs) < 2 {
		t.Fatalf("llm requests = %d, want >=2", len(reqs))
	}
	lastReq := reqs[len(reqs)-1]
	count := func(sub string) int {
		n := 0
		for _, m := range lastReq {
			if strings.Contains(m.Content, sub) {
				n++
			}
		}
		return n
	}
	for _, sub := range []string{"first question", "ok-reply", "继续"} {
		if n := count(sub); n != 1 {
			t.Fatalf("continue 请求中 %q 出现 %d 次，want 1: %+v", sub, n, lastReq)
		}
	}
}

// subchat 首轮（Kick：无新输入、以库内交接内容起轮）在新运行时下不重复落库、仍产出 assistant。
func TestAgentRuntimePilotKick(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServer(t, llm)
	startTurn(t, s, "s-ar-kick", "t-ar-kick")
	rec := newBusRecorder(t, s.bus)

	const handoff = "kick handoff content"
	res := emitDomainTool(t, s, "subchat_open", map[string]any{
		"agent": "ag-1", "scenario_id": "scn-1", "llm": "llm-1", "prompt": handoff,
	}, "t-ar-kick", "s-ar-kick", "tc-ar-kick", "kick purpose")
	var out map[string]any
	if err := json.Unmarshal([]byte(domainResultText(t, res)), &out); err != nil || out["ok"] != true {
		t.Fatalf("subchat_open failed: %q", domainResultText(t, res))
	}
	sid, _ := out["session_id"].(string)
	if sid == "" {
		t.Fatalf("subchat_open 未返回 session_id: %+v", out)
	}
	rec.wait(t, "session-complete", func(m map[string]any) bool { return str(m["session"]) == sid }, 10*time.Second)

	turnID := newSessionStore(s.bus, "ins-test").LatestTurnID(sid)
	msgs := newSessionStore(s.bus, "ins-test").LoadMessages(turnID)
	var userCount int
	var hasAssistant bool
	for _, m := range msgs {
		if m.Role == "user" {
			userCount++
			if m.Content != handoff {
				t.Fatalf("kick 首条 user = %q, want %q", m.Content, handoff)
			}
		}
		if m.Role == "assistant" && m.Content != "" {
			hasAssistant = true
		}
	}
	if userCount != 1 || !hasAssistant {
		t.Fatalf("kick 轮消息不符（user=%d assistant=%v）：%+v", userCount, hasAssistant, msgs)
	}
}

func TestAgentRuntimePilotFlowText(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, nil)
	rec := runEngineTurnCase(t, s, "s-fr-text", "t-fr-text",
		func(session, turn string, _ *eventLog) { sendTextTurn(s, session, turn, "hello") })
	if len(rec.msgs) != 2 || !strings.Contains(rec.complete, "status=complete") {
		t.Fatalf("msgs=%v complete=%s", rec.msgs, rec.complete)
	}
}

func TestAgentRuntimePilotFlowAsk(t *testing.T) {
	llm := mockLLMServer()
	defer llm.Close()
	s := newTestServerWithOptions(t, llm, nil)
	const session, turn = "s-fr-ask", "t-fr-ask"
	drive := func(session, turn string, log *eventLog) {
		sendTextTurn(s, session, turn, "ask please")
		ask := waitEvent(t, log, "ask-user", func(ev map[string]any) bool { return str(ev["ask_id"]) != "" })
		waitAskPlaceholder(t, turn)
		s.bus.Publish("session-ask-reply", jb(map[string]any{"ask_id": ask["ask_id"], "answer": "y"}))
	}
	rec := runEngineTurnCase(t, s, session, turn, drive)
	defer time.Sleep(200 * time.Millisecond)
	if len(rec.toolRows) != 1 || rec.toolRows[0] != "tc-ask|completed" {
		t.Fatalf("ask tool 行 = %v", rec.toolRows)
	}
	if !strings.Contains(rec.complete, "status=complete") {
		t.Fatalf("终态 = %s", rec.complete)
	}
}
