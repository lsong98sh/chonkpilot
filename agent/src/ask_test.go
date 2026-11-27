package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// askRunner 是询问场景的脚本化 Runner：首次调用上报一次 TurnUpdateAsk，
// 然后阻塞读取 req.Input；收到工具回执后结束本轮。后续轮次（答案是后续
// 用户消息，会自然起下一轮）直接返回，不再重复上报同一个 Ask。
// expires 零值 = 不超时；autoAnswer 非空时随 Ask 上报（超时自动答复）。
type askRunner struct {
	started    chan struct{}
	once       sync.Once
	askID      string
	callID     string
	question   string
	expires    time.Time
	autoAnswer string

	mu     sync.Mutex
	runs   int
	inputs []TurnInput
	reqs   []TurnRequest
}

func (r *askRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.once.Do(func() { close(r.started) })
	r.mu.Lock()
	r.runs++
	n := r.runs
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	if n == 1 {
		req.OnUpdate(TurnUpdate{
			Kind:          TurnUpdateAsk,
			AskID:         r.askID,
			AskCallID:     r.callID,
			AskQuestion:   r.question,
			AskExpires:    r.expires,
			AskAutoAnswer: r.autoAnswer,
		})
		in, ok := <-req.Input
		if !ok {
			return TurnResult{}, context.Canceled
		}
		r.mu.Lock()
		r.inputs = append(r.inputs, in)
		r.mu.Unlock()
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "resumed"}}}, nil
}

func (r *askRunner) got() []TurnInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]TurnInput(nil), r.inputs...)
}

func (r *askRunner) requests() []TurnRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]TurnRequest(nil), r.reqs...)
}

func (r *askRunner) runCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs
}

func newAskTestChat(t *testing.T, runner TurnRunner, sink EventSink) (*Agent, *Chat) {
	t.Helper()
	a, err := Init(Config{Runner: runner}, sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	return a, c
}

func startAskRunnerTurn(t *testing.T, c *Chat, runner *askRunner) {
	t.Helper()
	if _, err := c.Send(Text("start")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
}

// TestAskRunnerReportAnswerResumesTurn：Runner 上报 ask -> TurnAwaitingUser + pending Ask；
// AskAnswer 以**占位** tool_result 让等待调用收口，真实答案作为后续用户消息起下一轮
// （生产语义：答案不回填 tool-result，避免历史里出现两份）。
func TestAskRunnerReportAnswerResumesTurn(t *testing.T) {
	expires := time.Now().Add(time.Minute)
	runner := &askRunner{
		started: make(chan struct{}), askID: "ask_1", callID: "call_1",
		question: "continue?", expires: expires,
	}
	_, c := newAskTestChat(t, runner, nil)
	startAskRunnerTurn(t, c, runner)

	waitFor(t, time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn != "" && s.Turns[0].Status == TurnAwaitingUser
	})

	snap := c.Snapshot()
	if len(snap.Asks) != 1 || snap.Chat.Asks != 1 {
		t.Fatalf("asks = %+v chat.asks = %d", snap.Asks, snap.Chat.Asks)
	}
	ask := snap.Asks[0]
	if ask.ID != "ask_1" || ask.TurnID != snap.Turns[0].TurnID || ask.CallID != "call_1" ||
		ask.Question != "continue?" || ask.Status != AskPending || ask.CreatedAt.IsZero() {
		t.Fatalf("ask = %+v", ask)
	}
	if !ask.Expires.Equal(expires) {
		t.Fatalf("expires = %s, want %s", ask.Expires, expires)
	}
	if snap.Turns[0].Wait != (WaitSpec{Kind: WaitExternal, Ref: "ask_1"}) {
		t.Fatalf("turn wait = %+v", snap.Turns[0].Wait)
	}
	if got := c.AskList(AskPending); len(got) != 1 {
		t.Fatalf("pending list = %+v", got)
	}

	r, err := c.AskAnswer("ask_1", "yes")
	if err != nil || !r.Accepted {
		t.Fatalf("answer = %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 2 && c.State().Idle })

	got := runner.got()
	if len(got) != 1 {
		t.Fatalf("runner inputs = %+v", got)
	}
	in := got[0]
	if in.Kind != TurnInputToolResult || in.Result == nil || in.Result.CallID != "call_1" || in.Result.IsError {
		t.Fatalf("ask answer input = %+v", in)
	}
	if in.Result.Content != askAnsweredHistoryResult {
		t.Fatalf("answer tool result = %q, want placeholder", in.Result.Content)
	}

	snap = c.Snapshot()
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn = %s", snap.Turns[0].Status)
	}
	if len(snap.Asks) != 1 || snap.Asks[0].Status != AskAnswered || snap.Asks[0].Answer != "yes" {
		t.Fatalf("ask after answer = %+v", snap.Asks)
	}
	if snap.Chat.Asks != 0 {
		t.Fatalf("pending ask count = %d, want 0", snap.Chat.Asks)
	}
	// 真实答案只出现在后续用户消息里（第二轮请求的历史）。
	var tail []Message
	for _, m := range snap.Messages {
		if m.Role == RoleUser && m.Text == "yes" {
			tail = append(tail, m)
		}
	}
	if len(tail) != 1 {
		t.Fatalf("answer user message = %+v", snap.Messages)
	}
	if len(snap.Turns) != 2 || snap.Turns[1].Status != TurnComplete {
		t.Fatalf("turns after answer = %+v", snap.Turns)
	}
}

// TestAskTimeoutExpiresAndResumesTurn：无自动答复时到期未答 -> expired，失败回执让
// turn 收口；保持旧语义（JSON state 回执、无自动用户消息、不起第二轮）。
func TestAskTimeoutExpiresAndResumesTurn(t *testing.T) {
	runner := &askRunner{
		started: make(chan struct{}), askID: "ask_t", callID: "call_t",
		question: "still there?", expires: time.Now().Add(30 * time.Millisecond),
	}
	_, c := newAskTestChat(t, runner, nil)
	startAskRunnerTurn(t, c, runner)

	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Chat.ActiveTurn == "" && len(s.Asks) == 1 && s.Asks[0].Status == AskExpired
	})
	snap := c.Snapshot()
	if got := snap.Turns[0].Status; got != TurnComplete {
		t.Fatalf("turn = %s", got)
	}
	if snap.Asks[0].AutoAnswer != "" || snap.Asks[0].Answer != "" {
		t.Fatalf("ask = %+v, want no auto answer", snap.Asks[0])
	}
	// 无自动答复 -> 不投递自动用户消息，也不额外起轮（历史只有最初的 "start"）。
	if len(snap.Turns) != 1 {
		t.Fatalf("turns = %+v, want 1", snap.Turns)
	}
	var userMsgs []Message
	for _, m := range snap.Messages {
		if m.Role == RoleUser {
			userMsgs = append(userMsgs, m)
		}
	}
	// assistant 的 "resumed" 是首轮结果；用户侧只能有最初的 "start"。
	if len(userMsgs) != 1 || userMsgs[0].Text != "start" {
		t.Fatalf("user messages = %+v, want only the initial message", userMsgs)
	}
	got := runner.got()
	if len(got) != 1 || got[0].Result == nil || got[0].Result.CallID != "call_t" || !got[0].Result.IsError {
		t.Fatalf("timeout input = %+v", got)
	}
	var content map[string]any
	if err := json.Unmarshal([]byte(got[0].Result.Content), &content); err != nil || content["state"] != "expired" {
		t.Fatalf("timeout content = %q err=%v", got[0].Result.Content, err)
	}
	if runner.runCount() != 1 {
		t.Fatalf("runner runs = %d, want 1", runner.runCount())
	}
}

// TestAskTimeoutAutoAnswerStartsNextTurn：Runner 带 AskAutoAnswer 上报 -> 到期后
// 等待调用收到历史占位文案（IsError），Ask 落 expired 且 Answer=自动答复，自动答复
// 作为后续用户消息起下一轮（对齐旧 server expireAsk）。
func TestAskTimeoutAutoAnswerStartsNextTurn(t *testing.T) {
	const answer = "按推荐继续"
	runner := &askRunner{
		started: make(chan struct{}), askID: "ask_auto", callID: "call_auto",
		question: "which one?", expires: time.Now().Add(50 * time.Millisecond),
		autoAnswer: answer,
	}
	_, c := newAskTestChat(t, runner, nil)
	startAskRunnerTurn(t, c, runner)

	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Idle && len(s.Turns) == 2 && len(s.Asks) == 1 && s.Asks[0].Status == AskExpired
	})

	got := runner.got()
	if len(got) != 1 || got[0].Result == nil || got[0].Result.CallID != "call_auto" || !got[0].Result.IsError {
		t.Fatalf("timeout input = %+v", got)
	}
	if got[0].Result.Content != askTimeoutHistoryResult {
		t.Fatalf("timeout content = %q, want %q", got[0].Result.Content, askTimeoutHistoryResult)
	}

	snap := c.Snapshot()
	ask := snap.Asks[0]
	if ask.Status != AskExpired || ask.Answer != answer || ask.AutoAnswer != answer {
		t.Fatalf("ask = %+v", ask)
	}
	if snap.Turns[0].Status != TurnComplete || snap.Turns[1].Status != TurnComplete {
		t.Fatalf("turns = %+v", snap.Turns)
	}
	// 自动答复只出现一次，且只在后续用户消息里（tool-result 是占位文案）。
	var autoMsgs int
	for _, m := range snap.Messages {
		if m.Role == RoleUser && m.Text == answer {
			autoMsgs++
		}
	}
	if autoMsgs != 1 {
		t.Fatalf("auto answer user messages = %d, want 1: %+v", autoMsgs, snap.Messages)
	}
	reqs := runner.requests()
	if len(reqs) != 2 {
		t.Fatalf("runner requests = %d, want 2", len(reqs))
	}
	last := reqs[1].Messages[len(reqs[1].Messages)-1]
	if last.Role != RoleUser || last.Text != answer {
		t.Fatalf("next turn request tail = %+v", last)
	}
}

// TestOpenAskAutoAnswerTimeout：宿主级 OpenAsk（无绑定调用）带 WithAskAutoAnswer，
// 到期后自动起一轮，请求历史里带该自动答复。
func TestOpenAskAutoAnswerTimeout(t *testing.T) {
	const answer = "默认答案"
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}})
	_, c := newAskTestChat(t, runner, nil)

	r, err := c.OpenAsk("ask_default", "", "keep going?", time.Now().Add(50*time.Millisecond),
		WithAskAutoAnswer(answer))
	if err != nil || !r.Accepted {
		t.Fatalf("open = %+v %v", r, err)
	}

	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Idle && len(s.Turns) == 1 && len(s.Asks) == 1 && s.Asks[0].Status == AskExpired
	})

	calls := runner.Calls()
	if len(calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(calls))
	}
	last := calls[0].Messages[len(calls[0].Messages)-1]
	if last.Role != RoleUser || last.Text != answer {
		t.Fatalf("auto answer turn request tail = %+v", last)
	}
	got := c.AskList("")
	if len(got) != 1 || got[0].Status != AskExpired || got[0].Answer != answer || got[0].AutoAnswer != answer {
		t.Fatalf("ask = %+v", got)
	}
}

// TestAskAnswerAfterTimeoutIgnored：超时已 expired 后再 AskAnswer 被拒绝，
// 不产生第二条答案消息，也不额外起轮。
func TestAskAnswerAfterTimeoutIgnored(t *testing.T) {
	const answer = "按推荐继续"
	var mu sync.Mutex
	var events []Event
	runner := &askRunner{
		started: make(chan struct{}), askID: "ask_late", callID: "call_late",
		question: "go on?", expires: time.Now().Add(50 * time.Millisecond),
		autoAnswer: answer,
	}
	a, c := newAskTestChat(t, runner, func(ev Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	startAskRunnerTurn(t, c, runner)
	waitFor(t, 2*time.Second, func() bool {
		s := c.Snapshot()
		return s.Idle && len(s.Turns) == 2 && len(s.Asks) == 1 && s.Asks[0].Status == AskExpired
	})

	if r, err := c.AskAnswer("ask_late", "late answer"); err != nil || !r.Accepted {
		t.Fatalf("late answer enqueue = %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool {
		if err := a.FlushEvents(context.Background()); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range events {
			if ev.Type != EventCommandRejected {
				continue
			}
			if p, ok := ev.Data.(CommandRejected); ok && p.Code == CodeInvalid {
				return true
			}
		}
		return false
	})

	// 不再起轮 / 不再投消息：runs 仍是 2（首轮 + 自动答复轮）。
	time.Sleep(50 * time.Millisecond)
	if n := runner.runCount(); n != 2 {
		t.Fatalf("runner runs = %d, want 2", n)
	}
	snap := c.Snapshot()
	if len(snap.Turns) != 2 {
		t.Fatalf("turns = %+v, want 2", snap.Turns)
	}
	var autoMsgs, lateMsgs int
	for _, m := range snap.Messages {
		if m.Role != RoleUser {
			continue
		}
		switch m.Text {
		case answer:
			autoMsgs++
		case "late answer":
			lateMsgs++
		}
	}
	if autoMsgs != 1 || lateMsgs != 0 {
		t.Fatalf("messages = %+v (auto=%d late=%d)", snap.Messages, autoMsgs, lateMsgs)
	}
	got := c.AskList("")
	if len(got) != 1 || got[0].Status != AskExpired || got[0].Answer != answer {
		t.Fatalf("ask = %+v", got)
	}
}

// TestAskCancelResumesTurn：显式取消 -> cancelled，失败回执让 turn 继续。
func TestAskCancelResumesTurn(t *testing.T) {
	runner := &askRunner{
		started: make(chan struct{}), askID: "ask_c", callID: "call_c",
		question: "sure?", expires: time.Now().Add(time.Minute),
	}
	_, c := newAskTestChat(t, runner, nil)
	startAskRunnerTurn(t, c, runner)

	waitFor(t, time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })
	r, err := c.AskCancel("ask_c")
	if err != nil || !r.Accepted {
		t.Fatalf("cancel = %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Idle })

	snap := c.Snapshot()
	if snap.Turns[0].Status != TurnComplete {
		t.Fatalf("turn = %s", snap.Turns[0].Status)
	}
	if len(snap.Asks) != 1 || snap.Asks[0].Status != AskCancelled {
		t.Fatalf("ask = %+v", snap.Asks)
	}
	got := runner.got()
	if len(got) != 1 || got[0].Result == nil || got[0].Result.CallID != "call_c" || !got[0].Result.IsError {
		t.Fatalf("cancel input = %+v", got)
	}
	if content := got[0].Result.Content; content != `{"ok":false,"state":"cancelled"}` {
		t.Fatalf("cancel content = %q", content)
	}
}

// TestOpenAskIdempotentAndDuplicateAnswerRejected：宿主级 OpenAsk（无活跃 turn）幂等；
// 已 answered 后重复回答被异步拒绝，终态不变。
func TestOpenAskIdempotentAndDuplicateAnswerRejected(t *testing.T) {
	var mu sync.Mutex
	var events []Event
	a, c := newAskTestChat(t, nil, func(ev Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	if r, err := c.OpenAsk("ask_h", "", "host question", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open = %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })

	if r, err := c.OpenAsk("ask_h", "", "host question", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("duplicate open = %+v %v", r, err)
	}
	time.Sleep(20 * time.Millisecond)
	if got := c.AskList(""); len(got) != 1 {
		t.Fatalf("duplicate ask created: %+v", got)
	}

	if r, err := c.AskAnswer("ask_h", "because"); err != nil || !r.Accepted {
		t.Fatalf("answer = %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskAnswered)) == 1 })

	if r, err := c.AskAnswer("ask_h", "again"); err != nil || !r.Accepted {
		t.Fatalf("duplicate answer enqueue = %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool {
		if err := a.FlushEvents(context.Background()); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range events {
			if ev.Type != EventCommandRejected {
				continue
			}
			if p, ok := ev.Data.(CommandRejected); ok && p.Code == CodeInvalid {
				return true
			}
		}
		return false
	})

	got := c.AskList("")
	if len(got) != 1 || got[0].Status != AskAnswered || got[0].Answer != "because" {
		t.Fatalf("ask after duplicate answer = %+v", got)
	}
}

// TestAskAnswerAfterTurnEndsStartsNextTurn：ask 跨轮存活（turn 已结束、无绑定等待调用）
// 时，回答作为用户消息直接起下一轮，不丢答案。
func TestAskAnswerAfterTurnEndsStartsNextTurn(t *testing.T) {
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ack"}}})
	_, c := newAskTestChat(t, runner, nil)

	if r, err := c.OpenAsk("ask_after", "", "still there?", time.Time{}); err != nil || !r.Accepted {
		t.Fatalf("open = %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c.AskList(AskPending)) == 1 })

	if r, err := c.AskAnswer("ask_after", "yes, continue"); err != nil || !r.Accepted {
		t.Fatalf("answer = %+v %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	calls := runner.Calls()
	if len(calls) != 1 {
		t.Fatalf("runner calls = %d", len(calls))
	}
	last := calls[0].Messages[len(calls[0].Messages)-1]
	if last.Role != RoleUser || last.Text != "yes, continue" {
		t.Fatalf("next turn request tail = %+v", last)
	}
	if got := c.AskList(""); len(got) != 1 || got[0].Status != AskAnswered {
		t.Fatalf("ask = %+v", got)
	}
}

// TestResumeCancelsPendingAskOfInterruptedTurn：恢复时被中断 turn 的 pending Ask
// 必须变 cancelled（turn 不会自动续跑），过期窗口已过的 Ask 直接 expired。
func TestResumeCancelsPendingAskOfInterruptedTurn(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t"}
	snap := Snapshot{
		ChatID: "chat_ask", Revision: 1,
		Chat: ChatState{
			ChatID: "chat_ask", Status: ChatBusy, Mode: ChatModeSingle,
			ActiveTurn: "turn_ask", Turns: 1,
			Members: []ParticipantState{{ID: "p1", Agent: "default", Status: MemberActive}},
		},
		Messages: []Message{{Role: RoleUser, Text: "hi"}},
		Turns:    []TurnState{{TurnID: "turn_ask", Status: TurnAwaitingUser}},
		Asks: []AskState{
			{ID: "ask_bound", TurnID: "turn_ask", CallID: "call_1", Question: "q?", Status: AskPending, Expires: time.Now().Add(time.Hour)},
			{ID: "ask_stale", Question: "old", Status: AskPending, Expires: time.Now().Add(-time.Minute)},
		},
	}
	if err := store.Tx(context.Background(), scope, "chat_ask", func(tx Tx) error {
		return tx.SaveSnapshot(snap)
	}); err != nil {
		t.Fatal(err)
	}

	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.ResumeChat(context.Background(), "chat_ask", WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	got := c.Snapshot()
	if len(got.Asks) != 2 {
		t.Fatalf("asks = %+v", got.Asks)
	}
	status := map[string]AskStatus{}
	for _, ask := range got.Asks {
		status[ask.ID] = ask.Status
	}
	if status["ask_bound"] != AskCancelled {
		t.Fatalf("bound ask = %s, want cancelled", status["ask_bound"])
	}
	if status["ask_stale"] != AskExpired {
		t.Fatalf("stale ask = %s, want expired", status["ask_stale"])
	}
	if got.Turns[0].Status != TurnInterrupted {
		t.Fatalf("turn = %s, want interrupted", got.Turns[0].Status)
	}
}
