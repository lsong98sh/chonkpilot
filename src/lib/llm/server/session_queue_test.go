// session_queue_test.go —— session_send(queue=true)：忙时排队 / 正常收尾自动执行 /
// error 后仍执行 / 目标轮被取代后丢弃。
package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// waitCond 复用 askcenter_test.go 的轮询助手（timeout, what, cond）。

// TestSessionRunQueueWhileBusy：忙 → 返回 queued；本轮 complete 后自动起新轮执行排队指令。
func TestSessionRunQueueWhileBusy(t *testing.T) {
	llm, _ := newInboxLLM(t)
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	const sess, t1 = "s-queue", "t-queue-1"

	ev := newBusRecorder(t, s.bus)
	startTurn(t, s, sess, t1)
	s.bus.Publish("session-send", jb(map[string]any{
		"instance_id": "ins-test", "session": sess, "turn": t1, "type": "text-user", "content": "慢输出",
	}))
	waitCond(t, 3*time.Second, "首轮进入运行", func() bool { return s.sessionBusy("ins-test", sess) })

	h := sessionRunHandler(t, s)
	raw, _ := json.Marshal(map[string]any{
		"instance_id": "ins-test", "session": sess, "session_id": sess,
		"prompt": "继续", "queue": true, "wait_sec": 0,
	})
	got, err := h(context.Background(), nil, raw)
	if err != nil {
		t.Fatalf("session.run(queue): %v", err)
	}
	res, _ := got.(map[string]any)
	if str(res["state"]) != "queued" || str(res["queue_id"]) == "" || str(res["session_id"]) != sess {
		t.Fatalf("忙时应返回 queued：%+v", res)
	}

	// 首轮 complete → consumeNextTurn 消费排队项 → 新轮开始。
	ev.wait(t, "session-turn-start", func(m map[string]any) bool {
		return str(m["session"]) == sess && str(m["turn"]) != t1
	}, 15*time.Second)
	newTurn := ""
	for _, m := range ev.snapshot("session-turn-start") {
		if str(m["session"]) == sess && str(m["turn"]) != t1 {
			newTurn = str(m["turn"])
		}
	}
	if newTurn == "" {
		t.Fatal("未观测到新轮 turn id")
	}
	ev.wait(t, "session-complete", func(m map[string]any) bool {
		return str(m["turn"]) == newTurn
	}, 15*time.Second)

	msgs := newSessionStore(s.bus, "ins-test").LoadMessages(newTurn)
	found := false
	for _, m := range msgs {
		if m.Role == "user" && m.Content == "继续" {
			found = true
		}
	}
	if !found {
		t.Fatalf("新轮应携带排队指令：%+v", msgs)
	}
	waitCond(t, 5*time.Second, "排队项已消费", func() bool {
		n, ok := s.pendingInboxCount("ins-test", sess)
		return ok && n == 0
	})
}

// TestConsumeQueuedSendsAfterError：非正常终态（error）仍执行外部续推排队项。
func TestConsumeQueuedSendsAfterError(t *testing.T) {
	llm, _ := newInboxLLM(t)
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	const sess, t1 = "s-queue-err", "t-queue-err-1"

	store := newSessionStore(s.bus, "ins-test")
	if err := store.EnsureSession(sess); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if err := store.EnsureTurn(t1, sess); err != nil {
		t.Fatalf("EnsureTurn: %v", err)
	}
	tc := newTurnCtx(context.Background(), s, StartReq{
		InstanceID: "ins-test", Session: sess, Turn: t1, WorkDir: testWorkDir,
	})
	s.mu.Lock()
	s.registerTurnLocked(s.runKey("ins-test", t1), tc)
	s.mu.Unlock()

	if _, err := s.enqueueSessionSend("ins-test", sess, t1, "继续"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	ev := newBusRecorder(t, s.bus)
	s.complete(tc, "error", "stop", "")
	tc.Close()

	ev.wait(t, "session-turn-start", func(m map[string]any) bool {
		return str(m["session"]) == sess && str(m["turn"]) != t1
	}, 15*time.Second)
}

// TestQueuedSendStaleTurnDiscarded：目标轮已被新轮取代 → 丢弃，不自动执行。
func TestQueuedSendStaleTurnDiscarded(t *testing.T) {
	llm, _ := newInboxLLM(t)
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	const sess, t1, t2 = "s-queue-stale", "t-stale-1", "t-stale-2"

	store := newSessionStore(s.bus, "ins-test")
	if err := store.EnsureSession(sess); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	for _, turn := range []string{t1, t2} {
		if err := store.EnsureTurn(turn, sess); err != nil {
			t.Fatalf("EnsureTurn(%s): %v", turn, err)
		}
	}
	if _, err := s.enqueueSessionSend("ins-test", sess, t1, "继续"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	ev := newBusRecorder(t, s.bus)
	s.consumeQueuedSends("ins-test", sess)

	waitCond(t, 5*time.Second, "过期排队项被丢弃", func() bool {
		n, ok := s.pendingInboxCount("ins-test", sess)
		return ok && n == 0
	})
	if got := ev.snapshot("session-turn-start"); len(got) != 0 {
		t.Fatalf("过期项不应起轮：%+v", got)
	}
}

// TestDiscardQueuedSendsByTurn：取消轮 → 只丢弃该轮的外部续推项。
func TestDiscardQueuedSendsByTurn(t *testing.T) {
	llm, _ := newInboxLLM(t)
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	const sess = "s-queue-discard"

	if err := newSessionStore(s.bus, "ins-test").EnsureSession(sess); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if _, err := s.enqueueSessionSend("ins-test", sess, "t-x", "继续"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	s.discardQueuedSends("ins-test", sess, "t-x")
	items, err := s.inboxList("ins-test", sess, "discarded")
	if err != nil {
		t.Fatalf("inboxList: %v", err)
	}
	n := 0
	for _, it := range items {
		if it.Source == queuedSendSource && it.TurnID == "t-x" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("应有一条该轮的 discarded 排队项：%+v", items)
	}
}

// TestQueuedSendDiscardedOnUserCancel：用户显式取消（status=interrupted + cancelRequested）
// → 丢弃该轮的外部续推项，不自动续跑。
func TestQueuedSendDiscardedOnUserCancel(t *testing.T) {
	llm, _ := newInboxLLM(t)
	defer llm.Close()
	s := newTestServer(t, llm)
	registerTestInstance(t, s)
	const sess, t1 = "s-queue-cancel", "t-queue-cancel-1"

	store := newSessionStore(s.bus, "ins-test")
	if err := store.EnsureSession(sess); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if err := store.EnsureTurn(t1, sess); err != nil {
		t.Fatalf("EnsureTurn: %v", err)
	}
	tc := newTurnCtx(context.Background(), s, StartReq{
		InstanceID: "ins-test", Session: sess, Turn: t1, WorkDir: testWorkDir,
	})
	s.mu.Lock()
	s.registerTurnLocked(s.runKey("ins-test", t1), tc)
	s.mu.Unlock()

	if _, err := s.enqueueSessionSend("ins-test", sess, t1, "继续"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	ev := newBusRecorder(t, s.bus)
	tc.cancelRequested.Store(true)
	s.complete(tc, "interrupted", "interrupted", "")
	tc.Close()

	waitCond(t, 5*time.Second, "取消后排队项被丢弃", func() bool {
		n, ok := s.pendingInboxCount("ins-test", sess)
		return ok && n == 0
	})
	if got := ev.snapshot("session-turn-start"); len(got) != 0 {
		t.Fatalf("用户取消后不应自动续跑：%+v", got)
	}
}
