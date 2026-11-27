package agent

// P2-E conformance / 并发 / 长事件流压测（只依赖 MemoryStore + core）。
//
// 本文件只做验收断言，不改生产语义：
//   - 事件日志不变量（Seq 从 1 连续递增、与 revision/snapshot 对齐）；
//   - 重启 + Resume 的等价性（未完成轮、queued inbox、tasks/asks、Pending 投影）；
//   - Fork / 多 Chat 隔离；
//   - 有界 mailbox 的背压与拒绝语义；
//   - 长事件流的 Seq / ring replay；
//   - 快照深拷贝（API + Store）与并发读写（race）。

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── 共享助手 ─────────────────────────────────────────────────────────

// confWait 与 waitFor 同语义，但返回布尔值：可在非 test goroutine 中使用。
func confWait(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return cond()
}

const confTimeout = 2 * time.Second

// confEchoRunner 每次返回 "ack:<最后一条 user 消息>"，用于按正文识别 chat。
type confEchoRunner struct {
	mu    sync.Mutex
	calls int
}

func (r *confEchoRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	text := "ack"
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == RoleUser {
			text = "ack:" + req.Messages[i].Text
			break
		}
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: text}}}, nil
}

func (r *confEchoRunner) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// confCanonical 把快照归一化为可比较字节串：tasks/asks 按 ID 排序（map 派生顺序
// 不保证稳定），其余字段保持原顺序。
func confCanonical(s Snapshot) string {
	cp := s
	cp.Tasks = append([]TaskState(nil), s.Tasks...)
	sort.Slice(cp.Tasks, func(i, j int) bool { return cp.Tasks[i].ID < cp.Tasks[j].ID })
	cp.Asks = append([]AskState(nil), s.Asks...)
	sort.Slice(cp.Asks, func(i, j int) bool { return cp.Asks[i].ID < cp.Asks[j].ID })
	b, err := json.Marshal(cp)
	if err != nil {
		return "marshal-error: " + err.Error()
	}
	return string(b)
}

// confPendingRefs 按权威状态（Turns/Tasks/Asks）重新派生 Pending 投影 ID。
func confPendingRefs(s Snapshot) []string {
	var out []string
	for _, t := range s.Turns {
		for _, tc := range t.Inflight {
			if tc.Phase == ToolSettled || tc.Outcome == ToolCancelled {
				continue
			}
			out = append(out, "pw_tool_"+tc.CallID)
		}
	}
	for _, task := range s.Tasks {
		if task.Status == TaskPending || task.Status == TaskRunning {
			out = append(out, "pw_task_"+task.ID)
		}
	}
	for _, ask := range s.Asks {
		if ask.Status == AskPending {
			out = append(out, "pw_ask_"+ask.ID)
		}
	}
	sort.Strings(out)
	return out
}

func confActualPending(s Snapshot) []string {
	out := make([]string, len(s.Pending))
	for i, p := range s.Pending {
		out[i] = p.ID
	}
	sort.Strings(out)
	return out
}

func confSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// confNewExternalChat 装配 Store=MemoryStore + StorageExternal 的 Chat（可跨 Agent resume）。
func confNewExternalChat(t *testing.T, cfg Config, scope Scope) (*Agent, *Chat, *MemoryStore) {
	t.Helper()
	store := NewMemoryStore()
	if cfg.Store == nil {
		cfg.Store = store
	}
	a, err := Init(cfg, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), confTimeout)
		defer cancel()
		_ = a.Shutdown(ctx)
	})
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Scope: scope, Storage: StorageExternal})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}
	return a, c, store
}

func confTurn(msgs []Message, role Role, text string) int {
	n := 0
	for _, m := range msgs {
		if m.Role == role && m.Text == text {
			n++
		}
	}
	return n
}

// ── 1. 事件日志不变量 ────────────────────────────────────────────────

func TestConformanceEventLogInvariants(t *testing.T) {
	scope := Scope{Tenant: "conf", Project: "event-log"}
	_, c, store := confNewExternalChat(t, Config{}, scope)

	const rounds = 5
	for i := 1; i <= rounds; i++ {
		r, err := c.Send(Text(fmt.Sprintf("round-%d", i)))
		if err != nil || !r.Accepted {
			t.Fatalf("send %d: %+v %v", i, r, err)
		}
		waitFor(t, confTimeout, func() bool {
			s := c.State()
			return s.Turns == i && s.Idle
		})
	}

	lc, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatalf("LoadChat: %v", err)
	}
	if lc.Snapshot == nil {
		t.Fatal("no persisted snapshot")
	}
	if len(lc.Events) == 0 {
		t.Fatal("event log is empty")
	}
	if lc.Events[0].Seq != 1 {
		t.Fatalf("first event seq = %d, want 1", lc.Events[0].Seq)
	}
	seen := make(map[EventType]bool, 8)
	for i, ev := range lc.Events {
		if want := uint64(i + 1); ev.Seq != want {
			t.Fatalf("event[%d] seq = %d, want %d (no gaps / duplicates)", i, ev.Seq, want)
		}
		seen[ev.Type] = true
	}
	last := lc.Events[len(lc.Events)-1].Seq
	if last != lc.Revision || last != lc.Snapshot.Revision {
		t.Fatalf("last seq=%d LoadedChat.Revision=%d Snapshot.Revision=%d, want all equal",
			last, lc.Revision, lc.Snapshot.Revision)
	}
	for _, want := range []EventType{
		EventChatCreated, EventMessage, EventTurnStarted, EventTurnCompleted, EventChatIdle,
	} {
		if !seen[want] {
			t.Fatalf("missing event type %s (types=%v)", want, seen)
		}
	}
	if lc.Status != ChatIdle || lc.Snapshot.Chat.Status != ChatIdle {
		t.Fatalf("final chat status = %q / %q, want idle", lc.Status, lc.Snapshot.Chat.Status)
	}

	// 同一快照重复 build 不改 Store（纯派生、无副作用）。
	revBefore := lc.Revision
	eventsBefore := len(lc.Events)
	snapBefore := confCanonical(*lc.Snapshot)
	_ = c.buildSnapshot(revBefore)
	second := c.buildSnapshot(revBefore)
	if got := confCanonical(second); got != snapBefore {
		t.Fatalf("buildSnapshot is not deterministic:\n got %s\nwant %s", got, snapBefore)
	}
	reloaded, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Revision != revBefore || len(reloaded.Events) != eventsBefore {
		t.Fatalf("rebuild mutated store: revision %d->%d events %d->%d",
			revBefore, reloaded.Revision, eventsBefore, len(reloaded.Events))
	}
}

// ── 2. 重启 + Resume 等价性 ───────────────────────────────────────────

// confMixedRunner 覆盖「正常轮 + 工具等待 + 提交结果 + 再等待」：
//
//	第 1/2 轮立即完成；第 3 轮先 waiting+task+ask，收到首个工具回执后再进入
//	第二个 waiting（call_2）与任务 task_2，然后阻塞到 ctx 取消（模拟宿主未回执的崩溃窗口）。
type confMixedRunner struct {
	mu     sync.Mutex
	calls  int
	start  chan struct{}
	startO sync.Once
	second chan struct{}
	secO   sync.Once
}

func newConfMixedRunner() *confMixedRunner {
	return &confMixedRunner{start: make(chan struct{}), second: make(chan struct{})}
}

func (r *confMixedRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()

	switch {
	case n <= 2:
		return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: fmt.Sprintf("reply-%d", n)}}}, nil
	case n > 3:
		text := "resumed"
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == RoleUser {
				text = "reply:" + req.Messages[i].Text
				break
			}
		}
		return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: text}}}, nil
	}

	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "conf_call_1", Phase: ToolWaiting, Interruptible: true,
		CancelMode: CancelCooperativeMode, Wait: WaitSpec{Kind: WaitResult, Ref: "conf_call_1"},
	}})
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateTask, Wait: WaitSpec{Kind: WaitResult, Ref: "conf_call_1"},
		Status: TurnAwaitingTask, TaskID: "conf_task_1", TaskCallID: "conf_call_1",
		TaskStatus: TaskRunning, Reason: "task_wait",
	})
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateAsk, AskID: "conf_ask_1", AskCallID: "conf_call_ask",
		AskQuestion: "proceed?", AskExpires: time.Now().Add(time.Hour),
	})
	r.startO.Do(func() { close(r.start) })

	select {
	case <-req.Input:
	case <-ctx.Done():
		return TurnResult{}, ctx.Err()
	}

	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "conf_call_1", Phase: ToolSettled, Outcome: ToolDone, Reason: "tool_done",
	}})
	req.OnUpdate(TurnUpdate{Kind: TurnUpdateTool, Tool: ToolCallState{
		CallID: "conf_call_2", Phase: ToolWaiting, Interruptible: true,
		CancelMode: CancelCooperativeMode, Wait: WaitSpec{Kind: WaitResult, Ref: "conf_call_2"},
	}})
	req.OnUpdate(TurnUpdate{
		Kind: TurnUpdateTask, Wait: WaitSpec{Kind: WaitResult, Ref: "conf_call_2"},
		TaskID: "conf_task_2", TaskCallID: "conf_call_2", TaskStatus: TaskRunning,
	})
	r.secO.Do(func() { close(r.second) })

	<-ctx.Done()
	return TurnResult{}, ctx.Err()
}

func (r *confMixedRunner) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestConformanceRestartResumeEquivalence(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "conf", Project: "restart"}
	runner := newConfMixedRunner()
	a, c, store := confNewExternalChat(t, Config{Runner: runner}, scope)
	chatID := c.ID()

	// 2 轮正常。
	for i := 1; i <= 2; i++ {
		if r, err := c.Send(Text(fmt.Sprintf("normal-%d", i))); err != nil || !r.Accepted {
			t.Fatalf("send normal-%d: %+v %v", i, r, err)
		}
		waitFor(t, confTimeout, func() bool { return c.State().Turns == i && c.State().Idle })
	}

	// 第 3 轮：进入 waiting + task + ask，然后提交首个工具回执。
	if r, err := c.Send(Text("wait")); err != nil || !r.Accepted {
		t.Fatalf("send wait: %+v %v", r, err)
	}
	select {
	case <-runner.start:
	case <-time.After(confTimeout):
		t.Fatal("mixed runner did not start")
	}
	waitFor(t, confTimeout, func() bool {
		s := c.Snapshot()
		var task1, ask1 bool
		for _, task := range s.Tasks {
			if task.ID == "conf_task_1" && task.Status == TaskRunning {
				task1 = true
			}
		}
		for _, ask := range s.Asks {
			if ask.ID == "conf_ask_1" && ask.Status == AskPending {
				ask1 = true
			}
		}
		return task1 && ask1 && s.Chat.ActiveTurn != ""
	})
	turnID := c.Snapshot().Chat.ActiveTurn
	if r, err := c.SubmitToolResult(turnID, "conf_call_1", `{"ok":true,"state":"done"}`, false); err != nil || !r.Accepted {
		t.Fatalf("submit tool result: %+v %v", r, err)
	}
	select {
	case <-runner.second:
	case <-time.After(confTimeout):
		t.Fatal("mixed runner did not reach second wait")
	}
	waitFor(t, confTimeout, func() bool {
		s := c.Snapshot()
		var call2, task2 bool
		for _, tc := range s.Inflight {
			if tc.CallID == "conf_call_2" && tc.Phase == ToolWaiting {
				call2 = true
			}
		}
		for _, task := range s.Tasks {
			if task.ID == "conf_task_2" && task.Status == TaskRunning {
				task2 = true
			}
		}
		return call2 && task2
	})

	// 1 条 queued inbox：等到进入 pending 队列。
	queued := Message{
		ID: "conf_queued_1", Role: RoleUser, Text: "queued-later",
		Delivery: DeliveryQueueOnly, CreatedAt: time.Now(),
	}
	if r, err := c.Send(queued); err != nil || !r.Accepted {
		t.Fatalf("send queued: %+v %v", r, err)
	}
	waitFor(t, confTimeout, func() bool {
		for _, it := range c.InboxList(InboxQueued) {
			if it.ID == queued.ID {
				return true
			}
		}
		return false
	})

	// 记录持久化快照（Chat 与 Store 应一致）。
	var pre LoadedChat
	waitFor(t, confTimeout, func() bool {
		lc, err := store.LoadChat(ctx, scope, chatID)
		if err != nil {
			return false
		}
		if confCanonical(*lc.Snapshot) != confCanonical(c.Snapshot()) {
			return false
		}
		pre = lc
		return true
	})
	preSnap := *pre.Snapshot
	if len(preSnap.Turns) != 3 || preSnap.Turns[2].Status != TurnAwaitingUser {
		t.Fatalf("pre-shutdown turns = %+v, want 3 with last awaiting_user", preSnap.Turns)
	}
	if len(preSnap.Tasks) != 2 || len(preSnap.Asks) != 1 {
		t.Fatalf("pre-shutdown tasks/asks = %+v / %+v, want 2 / 1", preSnap.Tasks, preSnap.Asks)
	}
	if len(preSnap.Inbox) != 1 || preSnap.Inbox[0].ID != queued.ID || preSnap.Inbox[0].Status != InboxQueued {
		t.Fatalf("pre-shutdown inbox = %+v", preSnap.Inbox)
	}
	wantRefs := []string{"pw_ask_conf_ask_1", "pw_task_conf_task_2", "pw_tool_conf_call_2"}
	if got := confActualPending(preSnap); !confSlicesEqual(got, wantRefs) {
		t.Fatalf("pre-shutdown pending = %v, want %v", got, wantRefs)
	}
	if got := confPendingRefs(preSnap); !confSlicesEqual(got, wantRefs) {
		t.Fatalf("pre-shutdown derived pending = %v, want %v", got, wantRefs)
	}

	preMessages := append([]Message(nil), preSnap.Messages...)
	preRevision := pre.Revision
	if err := a.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	// 同一 Store 新 Agent + ResumeChat：不得自动跑。
	resumeRunner := newConfMixedRunner()
	a2, err := Init(Config{Store: store, Runner: resumeRunner}, nil)
	if err != nil {
		t.Fatalf("init resumed agent: %v", err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), confTimeout)
		defer cancel()
		_ = a2.Shutdown(sctx)
	})
	c2, err := a2.ResumeChat(ctx, chatID, WithScope(scope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	if n := resumeRunner.Calls(); n != 0 {
		t.Fatalf("resume auto-ran %d turns", n)
	}

	got := c2.Snapshot()
	if len(got.Turns) != 3 || got.Turns[2].Status != TurnInterrupted {
		t.Fatalf("resumed turns = %+v, want last interrupted", got.Turns)
	}
	if got.Turns[0].Status != TurnComplete || got.Turns[1].Status != TurnComplete {
		t.Fatalf("resumed earlier turns = %+v, want complete", got.Turns)
	}
	tasks := append([]TaskState(nil), got.Tasks...)
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	if len(tasks) != 2 || tasks[0].ID != "conf_task_1" || tasks[0].Status != TaskDone {
		t.Fatalf("resumed tasks = %+v, want task_1 done", tasks)
	}
	if tasks[1].Status != TaskError || tasks[1].Error != "turn_interrupted" {
		t.Fatalf("resumed running task = %+v, want error/turn_interrupted", tasks[1])
	}
	if len(got.Asks) != 1 || got.Asks[0].Status != AskCancelled {
		t.Fatalf("resumed asks = %+v, want cancelled", got.Asks)
	}
	if len(got.Inbox) != 1 || got.Inbox[0].ID != queued.ID || got.Inbox[0].Status != InboxQueued {
		t.Fatalf("resumed inbox = %+v, want retained queued item", got.Inbox)
	}
	if got.Chat.Status != ChatIdle || got.Chat.ActiveTurn != "" {
		t.Fatalf("resumed chat state = %+v, want idle without active turn", got.Chat)
	}
	if got.Idle || got.Chat.Idle {
		t.Fatalf("resumed chat with queued inbox must not be idle: %+v", got.Chat)
	}
	// 消息：恢复对账为两个悬空/缺回执调用各补一条 tool 回执。
	if len(got.Messages) != len(preMessages)+2 {
		t.Fatalf("resumed messages = %d, want %d (pre + 2 reconcile receipts): %+v",
			len(got.Messages), len(preMessages)+2, got.Messages)
	}
	for i := range preMessages {
		if got.Messages[i].Role != preMessages[i].Role || got.Messages[i].Text != preMessages[i].Text {
			t.Fatalf("resumed message[%d] changed: %+v vs %+v", i, got.Messages[i], preMessages[i])
		}
	}
	tail := got.Messages[len(got.Messages)-2:]
	if tail[0].Role != RoleTool || tail[0].ToolCallID != "conf_call_1" {
		t.Fatalf("first reconcile receipt = %+v, want tool for conf_call_1", tail[0])
	}
	if tail[1].Role != RoleTool || tail[1].ToolCallID != "conf_call_2" {
		t.Fatalf("second reconcile receipt = %+v, want tool for conf_call_2", tail[1])
	}
	if !strings.Contains(tail[1].Text, reconcileToolOutcomeUnknown) {
		t.Fatalf("dangling receipt content = %q, want %s", tail[1].Text, reconcileToolOutcomeUnknown)
	}

	// Pending：恢复对账后全部落终态；投影必须与权威状态一致。
	if len(got.Pending) != 0 {
		t.Fatalf("pending after resume = %+v, want empty", got.Pending)
	}
	if refs, actual := confPendingRefs(got), confActualPending(got); !confSlicesEqual(refs, actual) {
		t.Fatalf("pending projection mismatch: derived %v actual %v", refs, actual)
	}
	lc2, err := store.LoadChat(ctx, scope, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if lc2.Revision != got.Revision || lc2.Snapshot.Revision != got.Revision {
		t.Fatalf("resumed revision mismatch: chat=%d loaded=%d snap=%d",
			got.Revision, lc2.Revision, lc2.Snapshot.Revision)
	}
	if lc2.Revision <= preRevision {
		t.Fatalf("resume did not append events: %d -> %d", preRevision, lc2.Revision)
	}
	if lc2.Events[0].Seq != 1 {
		t.Fatalf("resumed event log first seq = %d", lc2.Events[0].Seq)
	}
	for i, ev := range lc2.Events {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("resumed event[%d] seq = %d, want %d", i, ev.Seq, i+1)
		}
	}

	// 再 Send 能继续：新轮先跑，随后把恢复保留的 queued inbox 合成下一轮。
	if r, err := c2.Send(Text("continue-after-resume")); err != nil || !r.Accepted {
		t.Fatalf("send after resume: %+v %v", r, err)
	}
	waitFor(t, 2*confTimeout, func() bool {
		s := c2.State()
		return s.Turns == 5 && s.Idle && s.Inbox == 0
	})
	if n := resumeRunner.Calls(); n != 2 {
		t.Fatalf("runner calls after resume = %d, want 2 (continue + queued)", n)
	}
	final := c2.Snapshot()
	if confTurn(final.Messages, RoleUser, "continue-after-resume") != 1 {
		t.Fatalf("continue message not committed exactly once")
	}
	if confTurn(final.Messages, RoleUser, "queued-later") != 1 {
		t.Fatalf("queued message not committed exactly once")
	}
	if final.Turns[2].Status != TurnInterrupted {
		t.Fatalf("interrupted turn flipped after new turns: %+v", final.Turns[2])
	}
}

// ── 3. Fork 独立性 ───────────────────────────────────────────────────

func TestConformanceForkIndependence(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "conf", Project: "fork"}
	runner := &confEchoRunner{}
	_, c, store := confNewExternalChat(t, Config{Runner: runner}, scope)
	origID := c.ID()

	for i := 1; i <= 2; i++ {
		if r, err := c.Send(Text(fmt.Sprintf("orig-%d", i))); err != nil || !r.Accepted {
			t.Fatalf("send orig-%d: %+v %v", i, r, err)
		}
		waitFor(t, confTimeout, func() bool { return c.State().Turns == i && c.State().Idle })
	}
	origBefore := c.Snapshot()
	origRevs := origBefore.Revision
	if len(origBefore.Messages) != 4 {
		t.Fatalf("orig messages = %d, want 4", len(origBefore.Messages))
	}

	at := ForkPoint{TurnID: origBefore.Turns[0].TurnID, MessageIndex: 2}
	forked, err := c.a.ForkChat(ctx, origID, at)
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if forked.ID() == origID {
		t.Fatal("fork reuses original chat id")
	}
	fs := forked.Snapshot()
	if len(fs.Messages) != 2 || len(fs.Turns) != 1 {
		t.Fatalf("fork start state = messages %d turns %d, want 2 / 1", len(fs.Messages), len(fs.Turns))
	}

	if r, err := forked.Send(Text("fork-1")); err != nil || !r.Accepted {
		t.Fatalf("fork send: %+v %v", r, err)
	}
	waitFor(t, confTimeout, func() bool { return forked.State().Turns == 2 && forked.State().Idle })

	// 原 Chat 不被 fork 的轮次影响。
	origAfter := c.Snapshot()
	if origAfter.Revision != origRevs {
		t.Fatalf("fork mutated original revision: %d -> %d", origRevs, origAfter.Revision)
	}
	if confCanonical(origAfter) != confCanonical(origBefore) {
		t.Fatalf("fork mutated original snapshot")
	}
	if confTurn(origAfter.Messages, RoleUser, "fork-1") != 0 {
		t.Fatalf("fork message leaked into original: %+v", origAfter.Messages)
	}

	forkAfter := forked.Snapshot()
	if len(forkAfter.Messages) != 4 || len(forkAfter.Turns) != 2 {
		t.Fatalf("fork after turn = messages %d turns %d, want 4 / 2", len(forkAfter.Messages), len(forkAfter.Turns))
	}
	if confTurn(forkAfter.Messages, RoleUser, "orig-2") != 0 {
		t.Fatalf("original second turn leaked into fork at message-index 2")
	}

	// 同 Store 下两个 chatID 的 LoadChat 互不污染。
	lcOrig, err := store.LoadChat(ctx, scope, origID)
	if err != nil {
		t.Fatal(err)
	}
	lcFork, err := store.LoadChat(ctx, scope, forked.ID())
	if err != nil {
		t.Fatal(err)
	}
	if lcOrig.ChatID != origID || lcFork.ChatID != forked.ID() {
		t.Fatalf("loaded chat ids = %q / %q", lcOrig.ChatID, lcFork.ChatID)
	}
	if lcOrig.Revision != origRevs {
		t.Fatalf("loaded original revision = %d, want %d", lcOrig.Revision, origRevs)
	}
	if lcFork.Revision == 0 || lcFork.Revision == lcOrig.Revision {
		t.Fatalf("fork revision = %d, original = %d; want independent logs", lcFork.Revision, lcOrig.Revision)
	}
	if lcFork.Events[0].Seq != 1 || lcFork.Events[0].Type != EventChatForked {
		t.Fatalf("fork first event = %+v, want chat_forked seq 1", lcFork.Events[0])
	}
	for _, m := range lcOrig.Snapshot.Messages {
		if strings.Contains(m.Text, "fork-1") {
			t.Fatalf("original store polluted by fork: %+v", m)
		}
	}
	for _, m := range lcFork.Snapshot.Messages {
		if strings.Contains(m.Text, "orig-2") {
			t.Fatalf("fork store polluted by original second turn: %+v", m)
		}
	}
}

// ── 4. 多 Chat 并发隔离 ──────────────────────────────────────────────

func TestConformanceMultiChatIsolation(t *testing.T) {
	const chats = 10
	const turns = 3
	store := NewMemoryStore()
	runner := &confEchoRunner{}
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), confTimeout)
		defer cancel()
		_ = a.Shutdown(ctx)
	})

	type chatRef struct {
		chat  *Chat
		scope Scope
	}
	refs := make([]chatRef, chats)
	for i := 0; i < chats; i++ {
		scope := Scope{Tenant: fmt.Sprintf("tenant-%d", i), Project: "multi"}
		c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Scope: scope, Storage: StorageExternal})
		if err != nil {
			t.Fatalf("create chat %d: %v", i, err)
		}
		refs[i] = chatRef{chat: c, scope: scope}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, chats)
	for i := 0; i < chats; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 1; j <= turns; j++ {
				text := fmt.Sprintf("chat-%d-turn-%d", i, j)
				if r, err := refs[i].chat.Send(Text(text)); err != nil || !r.Accepted {
					errCh <- fmt.Errorf("chat %d send %d: %+v %v", i, j, r, err)
					return
				}
				if !confWait(confTimeout, func() bool {
					s := refs[i].chat.State()
					return s.Turns == j && s.Idle
				}) {
					errCh <- fmt.Errorf("chat %d turn %d did not finish", i, j)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if got := store.ChatCount(); got != chats {
		t.Fatalf("ChatCount = %d, want %d", got, chats)
	}
	for i, ref := range refs {
		marker := fmt.Sprintf("chat-%d-", i)
		snap := ref.chat.Snapshot()
		if len(snap.Messages) != turns*2 {
			t.Fatalf("chat %d messages = %d, want %d", i, len(snap.Messages), turns*2)
		}
		for _, m := range snap.Messages {
			if !strings.Contains(m.Text, marker) {
				t.Fatalf("chat %d sees foreign message %+v", i, m)
			}
		}
		lc, err := store.LoadChat(context.Background(), ref.scope, ref.chat.ID())
		if err != nil {
			t.Fatalf("chat %d LoadChat: %v", i, err)
		}
		if lc.ChatID != ref.chat.ID() || len(lc.Snapshot.Messages) != turns*2 {
			t.Fatalf("chat %d loaded = %q messages %d", i, lc.ChatID, len(lc.Snapshot.Messages))
		}
		if lc.Events[0].Seq != 1 {
			t.Fatalf("chat %d event log starts at %d, want 1", i, lc.Events[0].Seq)
		}
		for k, ev := range lc.Events {
			if ev.Seq != uint64(k+1) {
				t.Fatalf("chat %d event[%d] seq = %d, want %d", i, k, ev.Seq, k+1)
			}
		}
		for _, m := range lc.Snapshot.Messages {
			if !strings.Contains(m.Text, marker) {
				t.Fatalf("chat %d store sees foreign message %+v", i, m)
			}
		}
		// 同一 chatID 在其它 scope 下不可见（scope 隔离）。
		if err := func() error {
			_, err := store.LoadChat(context.Background(), refs[(i+1)%chats].scope, ref.chat.ID())
			return err
		}(); err != ErrStoreNotFound {
			t.Fatalf("chat %d visible from foreign scope: %v", i, err)
		}
	}
}

// ── 5. Mailbox 背压 ──────────────────────────────────────────────────

// confBlockRunner 第一次调用阻塞到 release（模拟在飞轮次），之后立即完成。
type confBlockRunner struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
}

func (r *confBlockRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()
	if n == 1 {
		r.once.Do(func() { close(r.started) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		}
	}
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func TestConformanceMailboxBackpressure(t *testing.T) {
	runner := &confBlockRunner{started: make(chan struct{}), release: make(chan struct{})}
	a, err := Init(Config{Runner: runner, MailboxSize: 1}, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), confTimeout)
		defer cancel()
		_ = a.Shutdown(ctx)
	})
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}

	if r, err := c.Send(Text("first")); err != nil || !r.Accepted {
		t.Fatalf("first send: %+v %v", r, err)
	}
	select {
	case <-runner.started:
	case <-time.After(confTimeout):
		t.Fatal("blocking runner did not start")
	}

	// 8 个生产者并发灌入；一旦观察到 queue_full 即停止。
	var (
		mu       sync.Mutex
		accepted []string
		rejected []string
		fullSeen bool
		wg       sync.WaitGroup
	)
	const workers = 8
	stopAt := time.Now().Add(confTimeout)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for n := 0; n < 500; n++ {
				mu.Lock()
				done := fullSeen || time.Now().After(stopAt)
				mu.Unlock()
				if done {
					return
				}
				id := fmt.Sprintf("burst-%d-%d", w, n)
				r, err := c.Send(Message{
					ID: id, Role: RoleUser, Text: "text-" + id,
					Delivery: DeliveryQueueOnly, CreatedAt: time.Now(),
				})
				if err != nil {
					t.Errorf("send %s: %v", id, err)
					return
				}
				mu.Lock()
				if r.Accepted {
					accepted = append(accepted, id)
				} else {
					if r.Code != CodeQueueFull {
						mu.Unlock()
						t.Errorf("rejected with code %q, want %q", r.Code, CodeQueueFull)
						return
					}
					rejected = append(rejected, id)
					fullSeen = true
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	mu.Lock()
	gotSeen := fullSeen
	gotAccepted := append([]string(nil), accepted...)
	gotRejected := append([]string(nil), rejected...)
	mu.Unlock()
	if !gotSeen {
		t.Fatalf("mailbox never reported queue_full (accepted %d messages)", len(gotAccepted))
	}
	if len(gotRejected) == 0 {
		t.Fatal("no rejected command recorded")
	}

	// 释放 runner 后 drain：不 panic、不挂起、最终一致。
	close(runner.release)
	waitFor(t, 2*confTimeout, func() bool {
		s := c.State()
		return s.Idle && s.Inbox == 0 && s.ActiveTurn == ""
	})
	final := c.Snapshot()
	for _, turn := range final.Turns {
		if turn.Status != TurnComplete {
			t.Fatalf("turn after drain = %+v, want complete", turn)
		}
	}
	if len(final.Inbox) != 0 {
		t.Fatalf("inbox after drain = %+v, want empty", final.Inbox)
	}
	// 被拒命令不得落 inbox / 消息历史。
	rejectedSet := make(map[string]bool, len(gotRejected))
	for _, id := range gotRejected {
		rejectedSet[id] = true
	}
	for _, m := range final.Messages {
		if rejectedSet[m.ID] {
			t.Fatalf("rejected command %q committed to messages", m.ID)
		}
		if strings.HasPrefix(m.Text, "text-burst-") && rejectedSet[strings.TrimPrefix(m.Text, "text-")] {
			t.Fatalf("rejected command text %q committed to messages", m.Text)
		}
	}
	for _, it := range final.Inbox {
		if rejectedSet[it.ID] {
			t.Fatalf("rejected command %q landed in inbox", it.ID)
		}
	}
	// 被接受的命令确实落地（没有因背压丢消息）。
	acceptedSet := make(map[string]bool, len(gotAccepted))
	for _, id := range gotAccepted {
		acceptedSet[id] = true
	}
	committed := 0
	for _, m := range final.Messages {
		if acceptedSet[m.ID] {
			committed++
		}
	}
	if committed != len(gotAccepted) {
		t.Fatalf("accepted commands committed = %d, want %d", committed, len(gotAccepted))
	}
}

// ── 6. 长事件流 ──────────────────────────────────────────────────────

func TestConformanceLongEventStream(t *testing.T) {
	scope := Scope{Tenant: "conf", Project: "long-stream"}
	_, c, store := confNewExternalChat(t, Config{}, scope)

	const rounds = 100
	start := time.Now()
	for i := 1; i <= rounds; i++ {
		if r, err := c.Send(Text(fmt.Sprintf("long-%d", i))); err != nil || !r.Accepted {
			t.Fatalf("send %d: %+v %v", i, r, err)
		}
		waitFor(t, confTimeout, func() bool {
			s := c.State()
			return s.Turns == i && s.Idle
		})
	}
	elapsed := time.Since(start)
	t.Logf("%d noop turns in %s (%d events expected)", rounds, elapsed, rounds*5)
	if elapsed > 20*time.Second {
		t.Fatalf("long event stream took %s, want a few seconds", elapsed)
	}

	lc, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatalf("LoadChat: %v", err)
	}
	if len(lc.Events) < 3*rounds {
		t.Fatalf("stored events = %d, want >= %d", len(lc.Events), 3*rounds)
	}
	for i, ev := range lc.Events {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("event[%d] seq = %d, want %d", i, ev.Seq, i+1)
		}
	}
	lastSeq := lc.Events[len(lc.Events)-1].Seq
	if lc.Revision != lastSeq || lc.Snapshot.Revision != lastSeq {
		t.Fatalf("revision mismatch: loaded %d snapshot %d last seq %d", lc.Revision, lc.Snapshot.Revision, lastSeq)
	}
	if lc.Snapshot.Chat.Turns != rounds {
		t.Fatalf("snapshot turns = %d, want %d", lc.Snapshot.Chat.Turns, rounds)
	}

	// ring replay：从 1 订阅只回放保留窗口；实际交付的 Seq 必须严格单调、无重复。
	sub := c.SubscribeFrom(1)
	defer sub.Close()
	evs := drainEvents(sub)
	if len(evs) == 0 {
		t.Fatal("ring replay delivered no events")
	}
	var prev uint64
	for i, ev := range evs {
		if i > 0 && ev.Seq <= prev {
			t.Fatalf("ring replay out of order/duplicate at %d: %d after %d", i, ev.Seq, prev)
		}
		if ev.Seq > lastSeq {
			t.Fatalf("ring replay delivered future seq %d > %d", ev.Seq, lastSeq)
		}
		prev = ev.Seq
	}
	if prev != lastSeq {
		t.Fatalf("ring replay ended at seq %d, want latest %d", prev, lastSeq)
	}
}

// ── 7. 快照深拷贝 + 并发读写 ─────────────────────────────────────────

// confSeedDeepCopyChat 构造一个未启动 loop 的 Chat，并注入覆盖全部可变字段的状态。
func confSeedDeepCopyChat(t *testing.T) (*Chat, *MemoryStore, Scope) {
	t.Helper()
	store := NewMemoryStore()
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	scope := Scope{Tenant: "conf", Project: "deep-copy"}
	c := newChat(a, "chat_conf_deep", scope, StorageExternal,
		ChatOptions{Scope: scope, Storage: StorageExternal}, store,
		[]Target{{Agent: "default", Role: "default"}})
	base := time.Unix(1700000000, 0).UTC()

	c.messages = []Message{
		{
			ID: "m1", Role: RoleUser, Text: "hello", CreatedAt: base,
			ToolCalls: []ToolCall{{ID: "tc1", Name: "echo", Arguments: json.RawMessage(`{"a":1}`)}},
			Mentions:  []string{"p1"},
			Request: ExecutionRequest{
				Tools: Opt[ToolSelector]{Mode: OptPinned, Value: ToolSelector{Allow: []string{"read"}, Deny: []string{"write"}}},
			},
		},
		{ID: "m2", Role: RoleAssistant, Text: "calling", CreatedAt: base},
		{ID: "m3", Role: RoleTool, ToolCallID: "tc1", Text: "out", CreatedAt: base},
	}
	c.turns = []TurnState{{
		TurnID:      "turn_conf",
		Participant: "p1",
		Status:      TurnAwaitingTool,
		Step:        1,
		Steps:       []StepState{{Index: 1, Status: StepToolBatch, Model: "model-x"}},
		Inflight: []ToolCallState{{
			CallID: "call_wait", Phase: ToolWaiting, Interruptible: true,
			Wait: WaitSpec{Kind: WaitTask, Ref: "task_1"}, CancelMode: CancelCooperativeMode, Reason: "waiting",
		}},
		Retry:     &RetryState{Attempt: 1, Max: 3, Phase: RetryScheduled, LastError: "boom"},
		Actor:     Actor{Agent: "default", Tools: ToolSelector{Allow: []string{"read"}, Deny: []string{"write"}}},
		StartedAt: base,
	}}
	c.active = 0
	c.status = ChatBusy
	c.tasks = map[string]TaskState{
		"task_1": {ID: "task_1", CallID: "call_wait", TurnID: "turn_conf", Status: TaskRunning, UpdatedAt: base},
	}
	c.asks = map[string]AskState{
		"ask_1": {
			ID: "ask_1", TurnID: "turn_conf", CallID: "call_wait", Question: "ok?",
			Status: AskPending, AutoAnswer: "yes", Expires: base.Add(time.Hour), CreatedAt: base,
		},
	}
	c.inbox = []InboxItem{{
		ID: "ib_1", ChatID: c.id, Delivery: DeliveryInsertOnly, Status: InboxQueued,
		CreatedAt: base,
		Message: Message{
			ID: "ib_1", Role: RoleUser, Text: "pending", CreatedAt: base,
			ToolCalls: []ToolCall{{ID: "tc2", Name: "echo", Arguments: json.RawMessage(`{"b":2}`)}},
			Mentions:  []string{"p2"},
		},
		Mentions: []string{"p2"},
	}}
	c.publishSnapshot(3)
	return c, store, scope
}

// confMutateSnapshot 修改全部可变的嵌套字段（用于验证深拷贝隔离）。
func confMutateSnapshot(s *Snapshot) {
	if len(s.Messages) > 0 {
		s.Messages[0].Text = "mutated"
		if len(s.Messages[0].ToolCalls) > 0 && len(s.Messages[0].ToolCalls[0].Arguments) > 0 {
			s.Messages[0].ToolCalls[0].Arguments[0] = 'X'
		}
		if len(s.Messages[0].Mentions) > 0 {
			s.Messages[0].Mentions[0] = "mutated"
		}
		if len(s.Messages[0].Request.Tools.Value.Allow) > 0 {
			s.Messages[0].Request.Tools.Value.Allow[0] = "mutated"
		}
	}
	if len(s.Turns) > 0 {
		s.Turns[0].Status = TurnComplete
		if len(s.Turns[0].Steps) > 0 {
			s.Turns[0].Steps[0].Status = StepComplete
		}
		if len(s.Turns[0].Inflight) > 0 {
			s.Turns[0].Inflight[0].CallID = "mutated"
		}
		if s.Turns[0].Retry != nil {
			s.Turns[0].Retry.Attempt = 9
		}
		if len(s.Turns[0].Actor.Tools.Allow) > 0 {
			s.Turns[0].Actor.Tools.Allow[0] = "mutated"
		}
	}
	if len(s.Inflight) > 0 {
		s.Inflight[0].Phase = ToolSettled
	}
	if len(s.Tasks) > 0 {
		s.Tasks[0].Status = TaskError
	}
	if len(s.Asks) > 0 {
		s.Asks[0].Status = AskAnswered
	}
	if len(s.Inbox) > 0 {
		s.Inbox[0].Message.Text = "mutated"
		if len(s.Inbox[0].Message.ToolCalls) > 0 && len(s.Inbox[0].Message.ToolCalls[0].Arguments) > 0 {
			s.Inbox[0].Message.ToolCalls[0].Arguments[0] = 'Y'
		}
		if len(s.Inbox[0].Mentions) > 0 {
			s.Inbox[0].Mentions[0] = "mutated"
		}
	}
	if len(s.Pending) > 0 {
		s.Pending[0].ID = "mutated"
		if len(s.Pending[0].Payload) > 0 {
			s.Pending[0].Payload[0] = 'Z'
		}
	}
	if len(s.Chat.Members) > 0 {
		s.Chat.Members[0].Status = MemberRemoved
	}
}

func TestConformanceSnapshotDeepCopy(t *testing.T) {
	ctx := context.Background()
	c, store, scope := confSeedDeepCopyChat(t)
	want := confCanonical(c.Snapshot())

	// 1) Chat.Snapshot() 的副本与内部状态隔离。
	snap := c.Snapshot()
	confMutateSnapshot(&snap)
	if got := confCanonical(c.Snapshot()); got != want {
		t.Fatalf("Chat.Snapshot aliases internal state:\n got %s\nwant %s", got, want)
	}
	if got := confCanonical(c.buildSnapshot(3)); got != want {
		t.Fatalf("mutating Snapshot() changed internal build:\n got %s\nwant %s", got, want)
	}

	// 2) SaveSnapshot 的入参不得与 Store 共享内存（用公开 Snapshot() 副本作入参，
	//    不把内部 buildSnapshot 的借用关系混入本用例）。
	input := c.Snapshot()
	if err := store.Tx(ctx, scope, c.ID(), func(tx Tx) error { return tx.SaveSnapshot(input) }); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	storeWant := confCanonical(*msTestLoad(t, store, scope, c.ID()).Snapshot)
	confMutateSnapshot(&input)
	reloaded := msTestLoad(t, store, scope, c.ID())
	if got := confCanonical(*reloaded.Snapshot); got != storeWant {
		t.Fatalf("SaveSnapshot input aliases store:\n got %s\nwant %s", got, storeWant)
	}

	// 3) LoadChat 返回的快照不得穿透 Store。
	lc := msTestLoad(t, store, scope, c.ID())
	confMutateSnapshot(lc.Snapshot)
	again := msTestLoad(t, store, scope, c.ID())
	if got := confCanonical(*again.Snapshot); got != storeWant {
		t.Fatalf("LoadChat snapshot aliases store:\n got %s\nwant %s", got, storeWant)
	}

	// 4) 8 readers + 1 writer 并发 100ms（race 检测）：writer 修改自己拿到的副本，
	//    reader 读取快照与 Store 副本；任何共享底层数组都会触发 race 或 panic。
	stop := make(chan struct{})
	errCh := make(chan error, 16)
	var wg sync.WaitGroup
	read := func() {
		s := c.Snapshot()
		_ = s.Messages[0].Text
		_ = s.Turns[0].Status
		_ = s.Tasks[0].Status
		_ = s.Asks[0].Status
		_ = s.Pending[0].ID
		lc, err := store.LoadChat(ctx, scope, c.ID())
		if err != nil {
			errCh <- err
			return
		}
		_ = lc.Snapshot.Messages[0].Text
		_ = lc.Snapshot.Tasks[0].Status
		_ = lc.Snapshot.Asks[0].Status
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					errCh <- fmt.Errorf("reader panic: %v", p)
				}
			}()
			for {
				select {
				case <-stop:
					return
				default:
					read()
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if p := recover(); p != nil {
				errCh <- fmt.Errorf("writer panic: %v", p)
			}
		}()
		for {
			select {
			case <-stop:
				return
			default:
				s := c.Snapshot()
				confMutateSnapshot(&s)
				lc, err := store.LoadChat(ctx, scope, c.ID())
				if err != nil {
					errCh <- err
					return
				}
				confMutateSnapshot(lc.Snapshot)
			}
		}
	}()
	time.Sleep(100 * time.Millisecond)
	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent access: %v", err)
	}

	// 并发读写后内部状态与 Store 仍未变化。
	if got := confCanonical(c.Snapshot()); got != want {
		t.Fatalf("concurrent mutation changed internal snapshot:\n got %s\nwant %s", got, want)
	}
	if got := confCanonical(*msTestLoad(t, store, scope, c.ID()).Snapshot); got != storeWant {
		t.Fatalf("concurrent mutation changed store snapshot:\n got %s\nwant %s", got, storeWant)
	}
}
