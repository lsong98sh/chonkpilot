package flow_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
	"github.com/lsong98sh/chonkpilot-agent/flow/flowtest"
)

// ── helpers ──────────────────────────────────────────────────────────

func fe(to string) flow.Edge { return flow.Edge{To: to, Kind: flow.EdgeForward} }
func ee(to string) flow.Edge { return flow.Edge{To: to, Kind: flow.EdgeError} }
func ce(to string, c func(*flow.Instance) bool) flow.Edge {
	return flow.Edge{To: to, Kind: flow.EdgeForward, Cond: c}
}
func condVar(name string) func(*flow.Instance) bool {
	return func(i *flow.Instance) bool { return i.Vars[name] == true }
}
func waitKey(k string) func(*flow.Instance, *flow.Activation) string {
	return func(*flow.Instance, *flow.Activation) string { return k }
}
func timeoutVal(v any) func(*flow.Instance, *flow.Activation) any {
	return func(*flow.Instance, *flow.Activation) any { return v }
}

func nopNode(id string, edges ...flow.Edge) *flow.Node {
	return &flow.Node{ID: id, Edges: edges}
}
func entryNode(id string, edges ...flow.Edge) *flow.Node {
	n := nopNode(id, edges...)
	n.Kind = flow.KindEntry
	return n
}
func completeNode(id string) *flow.Node {
	n := nopNode(id)
	n.Kind = flow.KindComplete
	return n
}
func actNode(id, handler string, edges ...flow.Edge) *flow.Node {
	n := nopNode(id, edges...)
	n.Kind = flow.KindAction
	n.Action = handler
	return n
}
func waitNode(id, key string, timeout time.Duration, def any, edges ...flow.Edge) *flow.Node {
	n := nopNode(id, edges...)
	n.Kind = flow.KindWait
	n.Key = waitKey(key)
	n.Timeout = timeout
	if def != nil {
		n.TimeoutResult = timeoutVal(def)
	}
	return n
}
func forkNode(id string, mode flow.ForkMode, join string, edges ...flow.Edge) *flow.Node {
	n := nopNode(id, edges...)
	n.Kind = flow.KindFork
	n.ForkMode = mode
	n.Join = join
	return n
}
func joinNode(id string, mode flow.JoinMode, edges ...flow.Edge) *flow.Node {
	n := nopNode(id, edges...)
	n.Kind = flow.KindJoin
	n.JoinMode = mode
	return n
}

func newDef(id string, nodes ...*flow.Node) *flow.Definition {
	m := make(map[string]*flow.Node, len(nodes))
	for _, n := range nodes {
		m[n.ID] = n
	}
	return &flow.Definition{ID: id, Version: 1, Entry: "e", Complete: "c", Nodes: m}
}

func newEngine(t *testing.T, def *flow.Definition, hs map[string]flow.Handler) *flow.Engine {
	t.Helper()
	e, err := flow.New(def, hs, time.Unix(1000, 0).UTC())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

func start(t *testing.T, e *flow.Engine, input any) {
	t.Helper()
	if err := e.Start(input); err != nil {
		t.Fatalf("Start: %v", err)
	}
	e.Run()
}

func mustAct(t *testing.T, e *flow.Engine, node string) *flow.Activation {
	t.Helper()
	for _, a := range e.Inst.Acts {
		if a.Node == node {
			return a
		}
	}
	t.Fatalf("activation %q not found", node)
	return nil
}

func mustFinal(t *testing.T, e *flow.Engine, want flow.ActStatus) {
	t.Helper()
	if !e.Inst.Done || e.Inst.Final != want {
		t.Fatalf("final = %v done=%v, want %v", e.Inst.Final, e.Inst.Done, want)
	}
}

func completeOutput(t *testing.T, e *flow.Engine) any {
	t.Helper()
	return mustAct(t, e, "c").Output
}

func joinMap(t *testing.T, v any) map[int64]any {
	t.Helper()
	switch x := v.(type) {
	case map[int64]any:
		return x
	case flow.JoinOutput:
		return map[int64]any(x)
	default:
		t.Fatalf("not a join output: %T %#v", v, v)
		return nil
	}
}

func assertNoActive(t *testing.T, e *flow.Engine) {
	t.Helper()
	for _, a := range e.Inst.Acts {
		switch a.Status {
		case flow.ActPending, flow.ActRunning, flow.ActWaiting:
			t.Fatalf("orphan activation node=%s status=%s", a.Node, a.Status)
		}
	}
}

func okFn(v any) func(*flow.ExecCtx) (flow.Outcome, error) {
	return func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.OK(v), nil }
}

// ── S01 一问一答 ─────────────────────────────────────────────────────

func TestBasicTurn(t *testing.T) {
	def := newDef("basic",
		entryNode("e", fe("a")),
		actNode("a", "llm", fe("c")),
		completeNode("c"),
	)
	llm := &flowtest.Action{Name: "llm", Fn: okFn("answer")}
	e := newEngine(t, def, map[string]flow.Handler{"llm": llm})
	start(t, e, "hi")

	mustFinal(t, e, flow.ActCompleted)
	if llm.Calls != 1 {
		t.Fatalf("llm calls = %d", llm.Calls)
	}
	if got := completeOutput(t, e); got != "answer" {
		t.Fatalf("complete output = %v", got)
	}
	assertNoActive(t, e)
}

// ── S02 工具循环 + 条件分支（exclusive fork, no join）────────────────

func TestToolLoopConditionalFork(t *testing.T) {
	def := newDef("loop",
		entryNode("e", fe("assemble")),
		actNode("assemble", "assemble", fe("llm")),
		actNode("llm", "llm", fe("fork")),
		forkNode("fork", flow.ForkExclusive, "",
			ce("tool", condVar("wantTool")),
			fe("c"),
		),
		actNode("tool", "tool", fe("assemble")),
		completeNode("c"),
	)
	assemble := &flowtest.Action{Name: "assemble", Fn: okFn("ctx")}
	llmTurns := 0
	llm := &flowtest.Action{Name: "llm", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		llmTurns++
		ctx.Inst.Vars["wantTool"] = llmTurns == 1
		return flowtest.OK("llm"), nil
	}}
	tool := &flowtest.Action{Name: "tool", Fn: okFn("tool-result")}
	e := newEngine(t, def, map[string]flow.Handler{
		"assemble": assemble, "llm": llm, "tool": tool,
	})
	start(t, e, "q")

	mustFinal(t, e, flow.ActCompleted)
	if llm.Calls != 2 || tool.Calls != 1 || assemble.Calls != 2 {
		t.Fatalf("calls llm=%d tool=%d assemble=%d", llm.Calls, tool.Calls, assemble.Calls)
	}
	assertNoActive(t, e)
}

// ── S07/2g Wait(signal) 作为输入边 ───────────────────────────────────

func TestWaitSignalAsInput(t *testing.T) {
	def := newDef("wait-input",
		entryNode("e", fe("w")),
		waitNode("w", "user:1", 0, nil, fe("echo")),
		actNode("echo", "echo", fe("c")),
		completeNode("c"),
	)
	echo := &flowtest.Action{Name: "echo", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.OK(ctx.Act.Input), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"echo": echo})

	if err := e.Start("run"); err != nil {
		t.Fatal(err)
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "user:1", Payload: "hello"}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if echo.Calls != 1 || completeOutput(t, e) != "hello" {
		t.Fatalf("echo calls=%d output=%v", echo.Calls, completeOutput(t, e))
	}
	assertNoActive(t, e)
}

// ── S21 ask 超时默认答案 + 自动恢复 ─────────────────────────────────

func TestAskTimeoutDefault(t *testing.T) {
	def := newDef("ask-timeout",
		entryNode("e", fe("ask")),
		waitNode("ask", "ask:1", 10*time.Second, "default-answer", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)

	if e.Inst.Done {
		t.Fatal("flow completed before timeout")
	}
	e.Advance(10 * time.Second)
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if got := completeOutput(t, e); got != "default-answer" {
		t.Fatalf("output = %v", got)
	}
}

// TestWaitSignalWinsOverStaleTimer 覆盖：信号先到（等待已唤醒）后，旧的 wait
// 定时器必须作废；不能再用超时默认值覆盖信号结果。
func TestWaitSignalWinsOverStaleTimer(t *testing.T) {
	def := newDef("stale-timer",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 10*time.Second, "timeout-default", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	if e.Inst.Done {
		t.Fatal("wait must not complete immediately")
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "answer"}); err != nil {
		t.Fatal(err)
	}
	if !e.Step() {
		t.Fatal("signal step made no progress")
	}
	e.Advance(20 * time.Second)
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if got := completeOutput(t, e); got != "answer" {
		t.Fatalf("output = %v, want answer (stale timeout overwrote signal)", got)
	}
}

// TestWaitSignalBeforeDeadlineWins 覆盖：信号在 deadline 前已到达，即使进程在
// deadline 之后才调度，也必须由信号完成，不能被超时默认值覆盖。
func TestWaitSignalBeforeDeadlineWins(t *testing.T) {
	def := newDef("signal-before-deadline",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 10*time.Second, "timeout-default", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "answer"}); err != nil {
		t.Fatal(err)
	}
	e.Advance(20 * time.Second)
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if got := completeOutput(t, e); got != "answer" {
		t.Fatalf("output = %v, want answer", got)
	}
}

// TestWaitLateSignalDoesNotReviveWait 覆盖：deadline 之后才到达的信号不是该 Wait
// 的结果，超时应按策略完成；迟到信号留在 mailbox 等待策略层处理。
func TestWaitLateSignalDoesNotReviveWait(t *testing.T) {
	def := newDef("late-signal",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 10*time.Second, "timeout-default", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	e.Advance(20 * time.Second)
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "late"}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if got := completeOutput(t, e); got != "timeout-default" {
		t.Fatalf("output = %v, want timeout-default", got)
	}
}

// TestUnknownEffectRetryHonorsMaxAttempts 覆盖：unknown effect 的幂等重试
// 同样受 MaxAttempts 约束，不能无限重试。
func TestUnknownEffectRetryHonorsMaxAttempts(t *testing.T) {
	def := newDef("unknown-retry",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	def.Nodes["tool"].Idempotent = true
	def.Nodes["tool"].Retry = flow.Retry{MaxAttempts: 2, Backoff: time.Second}
	calls := 0
	tool := &flowtest.Action{Name: "tool", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		calls++
		return flowtest.Fail("boom", true, flow.EffectUnknown)
	}}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)
	for i := 0; i < 5; i++ {
		e.Advance(time.Second)
		e.Run()
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (MaxAttempts)", calls)
	}
	mustFinal(t, e, flow.ActUnknown)
}

// ── S20/S24 ask/审批：回答、拒绝、恢复 ─────────────────────────────

func TestAskAnswer(t *testing.T) {
	def := newDef("ask",
		entryNode("e", fe("ask")),
		waitNode("ask", "ask:1", 10*time.Second, "default", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	if err := e.Deliver(flow.Signal{Kind: flow.SigAsk, Key: "ask:1", Payload: "yes"}); err != nil {
		t.Fatal(err)
	}
	e.Run()
	mustFinal(t, e, flow.ActCompleted)
	if got := completeOutput(t, e); got != "yes" {
		t.Fatalf("output = %v", got)
	}
}

func TestApprovalApproveAndReject(t *testing.T) {
	deft := newDef("approval",
		entryNode("e", fe("approval")),
		waitNode("approval", "approval:1", 0, nil, fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		if ctx.Act.Input != true {
			return flowtest.Fail("denied", false, flow.EffectNone)
		}
		return flowtest.OK("ran"), nil
	}}

	t.Run("approve", func(t *testing.T) {
		e := newEngine(t, deft, map[string]flow.Handler{"tool": tool})
		start(t, e, nil)
		if err := e.Deliver(flow.Signal{Kind: flow.SigApproval, Key: "approval:1", Payload: true}); err != nil {
			t.Fatal(err)
		}
		e.Run()
		mustFinal(t, e, flow.ActCompleted)
		if tool.Calls != 1 || completeOutput(t, e) != "ran" {
			t.Fatalf("calls=%d output=%v", tool.Calls, completeOutput(t, e))
		}
	})

	t.Run("reject", func(t *testing.T) {
		tool2 := &flowtest.Action{Name: "tool", Fn: tool.Fn}
		e := newEngine(t, deft, map[string]flow.Handler{"tool": tool2})
		start(t, e, nil)
		if err := e.Deliver(flow.Signal{Kind: flow.SigApproval, Key: "approval:1", Payload: false}); err != nil {
			t.Fatal(err)
		}
		e.Run()
		mustFinal(t, e, flow.ActFailed)
		if tool2.Calls != 1 {
			t.Fatalf("calls=%d", tool2.Calls)
		}
		assertNoActive(t, e)
	})
}

// ── S66 工具被打断后正常返回 ────────────────────────────────────────

func TestToolInterruptReturnsNormally(t *testing.T) {
	def := newDef("tool-cancel",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{
		Name: "tool",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("tool:1", time.Time{}, "cp"), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("interrupted-but-normal"), true
		},
	}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)

	act := mustAct(t, e, "tool")
	if act.Status != flow.ActWaiting {
		t.Fatalf("tool status = %s", act.Status)
	}
	e.CancelActivation(act.ID)
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if tool.Cancels != 1 || completeOutput(t, e) != "interrupted-but-normal" {
		t.Fatalf("cancels=%d output=%v", tool.Cancels, completeOutput(t, e))
	}
	assertNoActive(t, e)
}

// ── S68 Park ≠ Complete ─────────────────────────────────────────────

func TestParkNotComplete(t *testing.T) {
	def := newDef("park",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		if ctx.HasWake {
			return flowtest.OK(ctx.Wake), nil
		}
		return flowtest.Park("async:1", time.Time{}, "cp"), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)

	if e.Inst.Done {
		t.Fatal("parked flow must not complete")
	}
	if _, ok := e.Inst.Acts[2]; ok {
		// 只应有 entry + tool 两个激活；没有下游 c。
		if act := e.Inst.Acts[2]; act.Node == "c" {
			t.Fatalf("parked flow advanced to complete")
		}
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigTask, Key: "async:1", Payload: "later"}); err != nil {
		t.Fatal(err)
	}
	e.Run()
	mustFinal(t, e, flow.ActCompleted)
	if tool.Calls != 2 || completeOutput(t, e) != "later" {
		t.Fatalf("calls=%d output=%v", tool.Calls, completeOutput(t, e))
	}
}

// ── S30/S31 恢复：等待中快照 + 已投递信号快照 ──────────────────────

func TestRecoveryFromSnapshot(t *testing.T) {
	def := newDef("recover",
		entryNode("e", fe("ask")),
		waitNode("ask", "ask:1", 0, nil, fe("c")),
		completeNode("c"),
	)
	now := time.Unix(1000, 0).UTC()

	t.Run("snapshot-before-answer", func(t *testing.T) {
		e, err := flow.New(def, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		start(t, e, nil)
		raw, err := flow.EncodeSnapshot(e.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		snap, err := flow.DecodeSnapshot(raw)
		if err != nil {
			t.Fatal(err)
		}
		e2, err := flow.Restore(def, nil, now, snap)
		if err != nil {
			t.Fatal(err)
		}
		if err := e2.Deliver(flow.Signal{Kind: flow.SigAsk, Key: "ask:1", Payload: "after"}); err != nil {
			t.Fatal(err)
		}
		e2.Run()
		mustFinal(t, e2, flow.ActCompleted)
		if got := completeOutput(t, e2); got != "after" {
			t.Fatalf("output = %v", got)
		}
	})

	t.Run("snapshot-with-pending-mailbox", func(t *testing.T) {
		e, err := flow.New(def, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		start(t, e, nil)
		if err := e.Deliver(flow.Signal{Kind: flow.SigAsk, Key: "ask:1", Payload: "queued"}); err != nil {
			t.Fatal(err)
		}
		raw, err := flow.EncodeSnapshot(e.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		snap, err := flow.DecodeSnapshot(raw)
		if err != nil {
			t.Fatal(err)
		}
		e2, err := flow.Restore(def, nil, now, snap)
		if err != nil {
			t.Fatal(err)
		}
		e2.Run()
		mustFinal(t, e2, flow.ActCompleted)
		if got := completeOutput(t, e2); got != "queued" {
			t.Fatalf("output = %v", got)
		}
	})
}

// ── S56/S57 自动重试成功 / 耗尽走 on_error ─────────────────────────

func TestRetrySuccess(t *testing.T) {
	def := newDef("retry",
		entryNode("e", fe("a")),
		actNode("a", "flaky", fe("c")),
		completeNode("c"),
	)
	flaky := &flowtest.Action{Name: "flaky", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Fail("transient", true, flow.EffectNone)
	}}
	// 第一次失败、第二次成功。
	flaky.Fn = func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		if flaky.Calls == 1 {
			return flowtest.Fail("transient", true, flow.EffectNone)
		}
		return flowtest.OK("ok"), nil
	}
	node := def.Nodes["a"]
	node.Retry = flow.Retry{MaxAttempts: 3, Backoff: time.Second}

	e := newEngine(t, def, map[string]flow.Handler{"flaky": flaky})
	start(t, e, nil)
	if e.Inst.Done {
		t.Fatal("flow should wait for retry timer")
	}
	e.Advance(time.Second)
	e.Run()
	mustFinal(t, e, flow.ActCompleted)
	if flaky.Calls != 2 || mustAct(t, e, "a").Attempt != 1 {
		t.Fatalf("calls=%d attempt=%d", flaky.Calls, mustAct(t, e, "a").Attempt)
	}
}

func TestRetryExhaustionToErrorEdge(t *testing.T) {
	def := newDef("retry-fail",
		entryNode("e", fe("a")),
		&flow.Node{ID: "a", Kind: flow.KindAction, Action: "flaky",
			Retry: flow.Retry{MaxAttempts: 2, Backoff: time.Second},
			Edges: []flow.Edge{fe("c"), ee("fb")}},
		actNode("fb", "fallback", fe("c")),
		completeNode("c"),
	)
	flaky := &flowtest.Action{Name: "flaky", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Fail("always", true, flow.EffectNone)
	}}
	fb := &flowtest.Action{Name: "fallback", Fn: okFn("fallback")}
	e := newEngine(t, def, map[string]flow.Handler{"flaky": flaky, "fallback": fb})
	start(t, e, nil)
	if e.Inst.Done {
		t.Fatal("flow should wait for retry timer")
	}
	e.Advance(time.Second)
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if flaky.Calls != 2 || fb.Calls != 1 || completeOutput(t, e) != "fallback" {
		t.Fatalf("flaky=%d fb=%d output=%v", flaky.Calls, fb.Calls, completeOutput(t, e))
	}
}

// ── S59 未知 effect：不自动重试、恢复不重放 ────────────────────────

func TestUnknownEffectNotRetried(t *testing.T) {
	def := newDef("unknown",
		entryNode("e", fe("a")),
		&flow.Node{ID: "a", Kind: flow.KindAction, Action: "crash",
			Retry: flow.Retry{MaxAttempts: 5, Backoff: time.Second},
			Edges: []flow.Edge{fe("c")}},
		completeNode("c"),
	)
	crash := &flowtest.Action{Name: "crash", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Fail("crashed", true, flow.EffectUnknown)
	}}
	e := newEngine(t, def, map[string]flow.Handler{"crash": crash})
	start(t, e, nil)

	mustFinal(t, e, flow.ActUnknown)
	if crash.Calls != 1 {
		t.Fatalf("calls=%d, want 1", crash.Calls)
	}
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, map[string]flow.Handler{"crash": crash}, time.Unix(1000, 0).UTC(), snap)
	if err != nil {
		t.Fatal(err)
	}
	e2.Run()
	if crash.Calls != 1 {
		t.Fatalf("recovery re-executed unknown action: calls=%d", crash.Calls)
	}
}

// ── S05/S73 并行 Fork + Join(all) ─────────────────────────────────

func TestParallelForkJoin(t *testing.T) {
	def := newDef("parallel",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("t1"), fe("t2")),
		actNode("t1", "t1", fe("j")),
		actNode("t2", "t2", fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	t1 := &flowtest.Action{Name: "t1", Fn: okFn("r1")}
	t2 := &flowtest.Action{Name: "t2", Fn: okFn("r2")}
	e := newEngine(t, def, map[string]flow.Handler{"t1": t1, "t2": t2})
	start(t, e, nil)

	mustFinal(t, e, flow.ActCompleted)
	if t1.Calls != 1 || t2.Calls != 1 {
		t.Fatalf("calls t1=%d t2=%d", t1.Calls, t2.Calls)
	}
	out := joinMap(t, completeOutput(t, e))
	if len(out) != 2 {
		t.Fatalf("join output = %#v", completeOutput(t, e))
	}
	assertNoActive(t, e)
}

// TestNestedForkJoinSameNodes 覆盖：同一 Fork/Join 节点被并发实例化（嵌套/递归），
// 每个实例必须按 Join 激活身份归并，不能串到另一个实例的 Join。
func TestNestedForkJoinSameNodes(t *testing.T) {
	def := newDef("nested",
		entryNode("e", fe("f0")),
		forkNode("f0", flow.ForkParallel, "j0", fe("f"), fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("a1"), fe("a2")),
		actNode("a1", "a1", fe("j")),
		actNode("a2", "a2", fe("j")),
		joinNode("j", flow.JoinAll, fe("j0")),
		joinNode("j0", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	a1 := &flowtest.Action{Name: "a1", Fn: okFn("v1")}
	a2 := &flowtest.Action{Name: "a2", Fn: okFn("v2")}
	e := newEngine(t, def, map[string]flow.Handler{"a1": a1, "a2": a2})
	start(t, e, nil)

	mustFinal(t, e, flow.ActCompleted)
	if a1.Calls != 2 || a2.Calls != 2 {
		t.Fatalf("calls a1=%d a2=%d, want 2 each", a1.Calls, a2.Calls)
	}
	outer := joinMap(t, completeOutput(t, e))
	if len(outer) != 2 {
		t.Fatalf("outer join = %#v", completeOutput(t, e))
	}
	for branch, v := range outer {
		inner := joinMap(t, v)
		if len(inner) != 2 {
			t.Fatalf("inner join at branch %d = %#v", branch, v)
		}
	}
	assertNoActive(t, e)
}

// TestNoJoinForkHandsOffBranch 覆盖：分支内的 Fork 没有自己的 Join 时，把外层
// 分支槽位交给子 token；否则外层 Join 会等一个永远不会到达的 Fork 激活。
func TestNoJoinForkHandsOffBranch(t *testing.T) {
	def := newDef("handoff",
		entryNode("e", fe("f0")),
		forkNode("f0", flow.ForkParallel, "j0", fe("f1"), fe("b")),
		forkNode("f1", flow.ForkParallel, "", fe("a1"), fe("a2")),
		actNode("a1", "a1", fe("j0")),
		actNode("a2", "a2", fe("j0")),
		actNode("b", "b", fe("j0")),
		joinNode("j0", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	a1 := &flowtest.Action{Name: "a1", Fn: okFn("v1")}
	a2 := &flowtest.Action{Name: "a2", Fn: okFn("v2")}
	b := &flowtest.Action{Name: "b", Fn: okFn("vb")}
	e := newEngine(t, def, map[string]flow.Handler{"a1": a1, "a2": a2, "b": b})
	start(t, e, nil)

	mustFinal(t, e, flow.ActCompleted)
	if a1.Calls != 1 || a2.Calls != 1 || b.Calls != 1 {
		t.Fatalf("calls a1=%d a2=%d b=%d", a1.Calls, a2.Calls, b.Calls)
	}
	out := joinMap(t, completeOutput(t, e))
	if len(out) != 3 {
		t.Fatalf("join output = %#v", completeOutput(t, e))
	}
	assertNoActive(t, e)
}

// TestJoinReachedWithoutForkFailsClosed 覆盖：普通边直接进入 Join 节点，
// 没有 Fork 创建期望集合 → fail-closed，不允许永久等待。
func TestJoinReachedWithoutForkFailsClosed(t *testing.T) {
	def := newDef("join-direct",
		entryNode("e", fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)

	mustFinal(t, e, flow.ActFailed)
}

// ── S65/S74 Join(any) 取消 loser + steering race ──────────────────

func TestJoinAnyCancelsLoser(t *testing.T) {
	def := newDef("any",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("w1"), fe("w2")),
		waitNode("w1", "a", 0, nil, fe("j")),
		waitNode("w2", "b", 0, nil, fe("j")),
		joinNode("j", flow.JoinAny, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "a", Payload: "first"}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if act := mustAct(t, e, "w2"); act.Status != flow.ActCancelled {
		t.Fatalf("loser status = %s", act.Status)
	}
	assertNoActive(t, e)
}

func TestSteeringRaceCancelsLLM(t *testing.T) {
	def := newDef("steer",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("llm"), fe("steer")),
		actNode("llm", "llm", fe("j")),
		waitNode("steer", "steer:1", 0, nil, fe("j")),
		joinNode("j", flow.JoinAny, fe("c")),
		completeNode("c"),
	)
	llm := &flowtest.Action{
		Name: "llm",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("llm:1", time.Time{}, "cp"), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("interrupted"), true
		},
	}
	e := newEngine(t, def, map[string]flow.Handler{"llm": llm})
	start(t, e, nil)
	if err := e.Deliver(flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "new-direction"}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if llm.Cancels != 1 {
		t.Fatalf("llm cancels = %d", llm.Cancels)
	}
	assertNoActive(t, e)
}

// ── S25/S26 作用域取消：工具正常返回 + Wait 取消，Join 不悬挂 ─────

func TestCancelScopeToolNormalReturn(t *testing.T) {
	def := newDef("cancel-scope",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("tool"), fe("w")),
		actNode("tool", "tool", fe("j")),
		waitNode("w", "w", 0, nil, fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{
		Name: "tool",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("tool:1", time.Time{}, "cp"), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("tool-cancelled"), true
		},
	}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)

	// 找到 Fork 创建的子作用域。
	var scope int64
	for id, sc := range e.Inst.Scopes {
		if sc.Parent == 1 {
			scope = id
		}
	}
	if scope == 0 {
		t.Fatal("fork scope not found")
	}
	e.CancelScope(scope)
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if tool.Cancels != 1 || completeOutput(t, e) == nil {
		t.Fatalf("cancels=%d output=%v", tool.Cancels, completeOutput(t, e))
	}
	assertNoActive(t, e)
}

// TestCancelScopeNoNewActivations 覆盖：取消作用域后，即使 CancelHandler 正常
// 返回，也不得再沿该分支派生新激活；只向 Join 报终态，避免取消后继续执行。
func TestCancelScopeNoNewActivations(t *testing.T) {
	def := newDef("cancel-no-follow",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("tool"), fe("w")),
		actNode("tool", "tool", fe("post")),
		actNode("post", "post", fe("j")),
		waitNode("w", "w", 0, nil, fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{
		Name: "tool",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("tool:1", time.Time{}, nil), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("interrupted"), true
		},
	}
	post := &flowtest.Action{Name: "post", Fn: okFn("must-not-run")}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool, "post": post})
	start(t, e, nil)
	var scope int64
	for id, sc := range e.Inst.Scopes {
		if sc.Parent == 1 {
			scope = id
		}
	}
	if scope == 0 {
		t.Fatal("fork scope not found")
	}
	e.CancelScope(scope)
	e.Run()

	if post.Calls != 0 {
		t.Fatalf("post action ran after scope cancel: %d", post.Calls)
	}
	mustFinal(t, e, flow.ActCompleted)
	assertNoActive(t, e)
}

// ── Fork(inclusive)：阈值压缩/记忆按条件选择 ────────────────────────

func TestInclusiveForkConditions(t *testing.T) {
	def := newDef("inclusive",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkInclusive, "j",
			ce("cmp", condVar("compress")),
			ce("mem", condVar("memory")),
			fe("noop"),
		),
		actNode("cmp", "cmp", fe("j")),
		actNode("mem", "mem", fe("j")),
		actNode("noop", "noop", fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	cmp := &flowtest.Action{Name: "cmp", Fn: okFn("compressed")}
	mem := &flowtest.Action{Name: "mem", Fn: okFn("memory")}
	noop := &flowtest.Action{Name: "noop", Fn: okFn("noop")}
	e := newEngine(t, def, map[string]flow.Handler{"cmp": cmp, "mem": mem, "noop": noop})
	if err := e.Start(nil); err != nil {
		t.Fatal(err)
	}
	e.Inst.Vars["compress"] = true
	e.Inst.Vars["memory"] = false
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if cmp.Calls != 1 || noop.Calls != 1 || mem.Calls != 0 {
		t.Fatalf("calls cmp=%d mem=%d noop=%d", cmp.Calls, mem.Calls, noop.Calls)
	}
	assertNoActive(t, e)
}

// ── 用户回调 panic 隔离：内核不得把宿主带崩 ────────────────────────

func TestHandlerPanicIsolated(t *testing.T) {
	def := newDef("handler-panic",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		panic("boom")
	}}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)
	mustFinal(t, e, flow.ActUnknown)
	if act := mustAct(t, e, "tool"); act.Status != flow.ActUnknown {
		t.Fatalf("activation status = %s", act.Status)
	}
}

func TestHookAndPolicyPanicFailClosed(t *testing.T) {
	def := newDef("hook-panic",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: okFn("ok")}
	t.Run("hook", func(t *testing.T) {
		e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
		e.Hooks = []flow.Hook{{
			ID: "bad", Point: flow.HookBeforeAction,
			Fn: func(*flow.HookCtx) flow.HookDecision { panic("hook boom") },
		}}
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
	})
	t.Run("policy", func(t *testing.T) {
		e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
		e.Policies = map[string]flow.Policy{"tool": {
			Authorize: func(*flow.ExecCtx) (bool, string) { panic("policy boom") },
		}}
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
	})
}

func TestTimeoutAndFanoutPanicIsolated(t *testing.T) {
	t.Run("timeout-result", func(t *testing.T) {
		def := newDef("timeout-panic",
			entryNode("e", fe("w")),
			waitNode("w", "w", 10*time.Second, nil, fe("c")),
			completeNode("c"),
		)
		def.Nodes["w"].TimeoutResult = func(*flow.Instance, *flow.Activation) any { panic("timeout boom") }
		e := newEngine(t, def, nil)
		start(t, e, nil)
		e.Advance(10 * time.Second)
		e.Run()
		mustFinal(t, e, flow.ActFailed)
	})
	t.Run("fanout", func(t *testing.T) {
		fork := forkNode("f", flow.ForkParallel, "", fe("tool"))
		fork.Fanout = func(*flow.Instance, *flow.Activation) []flow.Edge { panic("fanout boom") }
		def := newDef("fanout-panic",
			entryNode("e", fe("f")),
			fork,
			actNode("tool", "tool", fe("c")),
			completeNode("c"),
		)
		tool := &flowtest.Action{Name: "tool", Fn: okFn("ok")}
		e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
	})
}

// TestFailFlowSettlesSiblings 覆盖：失败终止时不允许遗留非终态激活/在途工具。
func TestFailFlowSettlesSiblings(t *testing.T) {
	def := newDef("fail-settle",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "", fe("bad"), fe("w")),
		actNode("bad", "bad", fe("c")),
		actNode("w", "w", fe("c")),
		completeNode("c"),
	)
	bad := &flowtest.Action{Name: "bad", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Fail("boom", false, flow.EffectNone)
	}}
	w := &flowtest.Action{
		Name: "w",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("never", time.Time{}, nil), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("cancelled"), true
		},
	}
	e := newEngine(t, def, map[string]flow.Handler{"bad": bad, "w": w})
	start(t, e, nil)

	mustFinal(t, e, flow.ActFailed)
	assertNoActive(t, e)
	if w.Cancels != 1 {
		t.Fatalf("teardown cancel = %d, want 1", w.Cancels)
	}
	if len(e.Inst.InFlight) != 0 || len(e.Inst.Timers) != 0 {
		t.Fatalf("terminal flow leaked in-flight/timers: %v %v", e.Inst.InFlight, e.Inst.Timers)
	}
}

// TestSnapshotIsolationAndCorruptReject 覆盖：快照与运行时无别名；损坏/旧版快照
// 恢复必须 fail-closed。
func TestSnapshotIsolationAndCorruptReject(t *testing.T) {
	def := newDef("snapshot-guard",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: okFn("ok")}
	hs := map[string]flow.Handler{"a": a}
	e := newEngine(t, def, hs)
	start(t, e, nil)

	snap := e.Snapshot()
	snap.Seen["x"] = true
	snap.InFlight["x"] = flow.AsyncCall{}
	snap.Vars["x"] = "mutated"
	if e.Inst.Seen["x"] {
		t.Fatal("snapshot aliases Seen")
	}
	if _, ok := e.Inst.InFlight["x"]; ok {
		t.Fatal("snapshot aliases InFlight")
	}
	if e.Inst.Vars["x"] != nil {
		t.Fatal("snapshot aliases Vars")
	}

	snap = e.Snapshot()
	snap.SchemaVersion = 0
	if _, err := flow.Restore(def, hs, time.Unix(1000, 0).UTC(), snap); err == nil {
		t.Fatal("restore must reject wrong schema version")
	}
	snap = e.Snapshot()
	snap.Acts[0].Node = "nope"
	if _, err := flow.Restore(def, hs, time.Unix(1000, 0).UTC(), snap); err == nil {
		t.Fatal("restore must reject unknown node")
	}
	snap = e.Snapshot()
	snap.NextAct = 1
	if _, err := flow.Restore(def, hs, time.Unix(1000, 0).UTC(), snap); err == nil {
		t.Fatal("restore must reject invalid NextAct")
	}
}

// TestRestoreNoJoinHandoff 覆盖：no-join Fork 交接槽位后的快照可恢复。
func TestRestoreNoJoinHandoff(t *testing.T) {
	def := newDef("handoff-restore",
		entryNode("e", fe("f0")),
		forkNode("f0", flow.ForkParallel, "j0", fe("f1"), fe("b")),
		forkNode("f1", flow.ForkParallel, "", fe("a1"), fe("a2")),
		actNode("a1", "a1", fe("j0")),
		actNode("a2", "a2", fe("j0")),
		actNode("b", "b", fe("j0")),
		joinNode("j0", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	hs := map[string]flow.Handler{
		"a1": &flowtest.Action{Name: "a1", Fn: okFn("v1")},
		"a2": &flowtest.Action{Name: "a2", Fn: okFn("v2")},
		"b":  &flowtest.Action{Name: "b", Fn: okFn("vb")},
	}
	e := newEngine(t, def, hs)
	start(t, e, nil)
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, raw2) {
		t.Fatal("snapshot encoding is not deterministic")
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, hs, time.Unix(1000, 0).UTC(), snap)
	if err != nil {
		t.Fatalf("restore handed-off snapshot: %v", err)
	}
	mustFinal(t, e2, flow.ActCompleted)
}

// TestMaxStepsStopsRunawayLoop 覆盖：无等待的业务死循环必须被步预算截断。
func TestMaxStepsStopsRunawayLoop(t *testing.T) {
	def := newDef("runaway",
		entryNode("e", fe("a")),
		actNode("a", "a", ce("a", func(i *flow.Instance) bool { return i.Vars["loop"] == true }), fe("c")),
		completeNode("c"),
	)
	calls := 0
	a := &flowtest.Action{Name: "a", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		calls++
		ctx.Inst.Vars["loop"] = true
		return flowtest.OK(nil), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	e.MaxSteps = 10
	start(t, e, nil)

	mustFinal(t, e, flow.ActFailed)
	if calls == 0 || calls > 10 {
		t.Fatalf("calls = %d, want bounded by MaxSteps", calls)
	}
}

// TestInvalidSignalsAndOutcomesFailClosed 覆盖：空 key 信号、多个 Outcome、
// 无 key/无超时的挂起都必须在入口/动作边界被拒绝。
func TestInvalidSignalsAndOutcomesFailClosed(t *testing.T) {
	t.Run("empty-signal-key", func(t *testing.T) {
		def := newDef("empty-signal",
			entryNode("e", fe("w")),
			waitNode("w", "w", 0, nil, fe("c")),
			completeNode("c"),
		)
		e := newEngine(t, def, nil)
		start(t, e, nil)
		if err := e.Deliver(flow.Signal{Kind: flow.SigUser}); err == nil {
			t.Fatal("signal without key must be rejected")
		}
	})
	t.Run("multiple-outcomes", func(t *testing.T) {
		def := newDef("multi-outcome",
			entryNode("e", fe("a")),
			actNode("a", "a", fe("c")),
			completeNode("c"),
		)
		a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
			return flow.Outcome{
				Result: &flow.Result{Output: "x"},
				Park:   &flow.Park{Key: "k"},
			}, nil
		}}
		e := newEngine(t, def, map[string]flow.Handler{"a": a})
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
	})
	t.Run("park-without-key", func(t *testing.T) {
		def := newDef("park-no-key",
			entryNode("e", fe("a")),
			actNode("a", "a", fe("c")),
			completeNode("c"),
		)
		a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
			return flowtest.Park("", time.Time{}, nil), nil
		}}
		e := newEngine(t, def, map[string]flow.Handler{"a": a})
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
	})
}

// TestParkSleepEmptyKey 覆盖：Park{Key:"", Deadline/Timeout} 是合法的 sleep，
// 定时器不能因为 key 为空被当成“等待已解决”而丢弃。
func TestParkSleepEmptyKey(t *testing.T) {
	def := newDef("sleep",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	def.Nodes["a"].Timeout = 10 * time.Second
	def.Nodes["a"].TimeoutResult = func(*flow.Instance, *flow.Activation) any { return "slept" }
	a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Park("", time.Time{}, nil), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	if e.Inst.Done {
		t.Fatal("sleep completed immediately")
	}
	e.Advance(10 * time.Second)
	e.Run()
	mustFinal(t, e, flow.ActCompleted)
	if got := completeOutput(t, e); got != "slept" {
		t.Fatalf("output = %v, want slept", got)
	}
}

// TestForkIgnoresErrorEdges 覆盖：Fork 的 on_error 边不是成功分支，不能被展开。
func TestForkIgnoresErrorEdges(t *testing.T) {
	def := newDef("fork-error-edge",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("a"), ee("fallback")),
		actNode("a", "a", fe("j")),
		actNode("fallback", "fallback", fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: okFn("ok")}
	fallback := &flowtest.Action{Name: "fallback", Fn: okFn("fallback")}
	e := newEngine(t, def, map[string]flow.Handler{"a": a, "fallback": fallback})
	start(t, e, nil)

	mustFinal(t, e, flow.ActCompleted)
	if fallback.Calls != 0 {
		t.Fatalf("on_error branch executed as success: %d", fallback.Calls)
	}
	out := joinMap(t, completeOutput(t, e))
	if len(out) != 1 {
		t.Fatalf("join output = %#v", completeOutput(t, e))
	}
}

// TestCancelWithPanicCondDoesNotEscape 覆盖：外部取消路径触发的 Cond panic
// 也必须 fail-closed，不能逃逸到宿主。
func TestCancelWithPanicCondDoesNotEscape(t *testing.T) {
	def := newDef("cancel-cond-panic",
		entryNode("e", fe("a")),
		actNode("a", "a", ce("c", func(*flow.Instance) bool { panic("cond boom") })),
		completeNode("c"),
	)
	a := &flowtest.Action{
		Name: "a",
		Fn:   func(*flow.ExecCtx) (flow.Outcome, error) { return flowtest.Park("a:1", time.Time{}, nil), nil },
		CancelFn: func(*flow.ExecCtx) (flow.Outcome, bool) {
			return flowtest.OK("cancelled-ok"), true
		},
	}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	act := mustAct(t, e, "a")
	e.CancelActivation(act.ID)
	e.Run()

	mustFinal(t, e, flow.ActFailed)
}

// TestCheckpointMidStepRejected 覆盖：Step/Handler/OnEvent 内取 checkpoint
// 必须报错；running 快照恢复必须 fail-closed，不能恢复出永不执行的僵尸。
func TestCheckpointMidStepRejected(t *testing.T) {
	def := newDef("mid-step",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	var eng *flow.Engine
	checkpointErr := error(nil)
	a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		_, checkpointErr = eng.Checkpoint()
		return flowtest.OK("ok"), nil
	}}
	hs := map[string]flow.Handler{"a": a}
	eng = newEngine(t, def, hs)
	start(t, eng, nil)
	if checkpointErr == nil {
		t.Fatal("checkpoint inside step must fail")
	}

	var mid flow.Snapshot
	eng2 := newEngine(t, def, hs)
	eng2.OnEvent = func(ev flow.Event) {
		if ev.Type == "node_enter" && ev.Node == "a" {
			mid = eng2.Snapshot()
		}
	}
	start(t, eng2, nil)
	if mid.FlowID == "" {
		t.Fatal("mid-step snapshot not captured")
	}
	if _, err := flow.Restore(def, hs, time.Unix(1000, 0).UTC(), mid); err == nil {
		t.Fatal("restore must reject running activation snapshot")
	}
}

// TestRestoreRejectsScopeCycle 覆盖：损坏快照里的 Scope 环必须在恢复时拒绝，
// 不能留到 cancelScope 里栈溢出（进程级 fatal）。
func TestRestoreRejectsScopeCycle(t *testing.T) {
	def := newDef("scope-cycle",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("w1"), fe("w2")),
		waitNode("w1", "a", 0, nil, fe("j")),
		waitNode("w2", "b", 0, nil, fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	snap := e.Snapshot()
	var child *flow.Scope
	for i := range snap.Scopes {
		if snap.Scopes[i].ID != 1 {
			child = &snap.Scopes[i]
		}
	}
	if child == nil {
		t.Fatal("fork scope not found")
	}
	snap.NextScope = 4
	snap.Scopes = append(snap.Scopes, flow.Scope{ID: 3, Parent: child.ID, Children: []int64{child.ID}})
	child.Children = []int64{3}
	if _, err := flow.Restore(def, nil, time.Unix(1000, 0).UTC(), snap); err == nil {
		t.Fatal("restore must reject scope cycle")
	}
}

// TestCancelLastActivationSettlesFlow 覆盖：取消唯一 token 后 Flow 必须
// settle 成 cancelled，不能留下 Done=false 的僵尸。
func TestCancelLastActivationSettlesFlow(t *testing.T) {
	def := newDef("cancel-zombie",
		entryNode("e", fe("w")),
		waitNode("w", "never", 0, nil, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	act := mustAct(t, e, "w")
	e.CancelActivation(act.ID)

	mustFinal(t, e, flow.ActCancelled)
	if cp, err := e.Checkpoint(); err != nil {
		t.Fatalf("checkpoint after settle: %v", err)
	} else if _, err := flow.Restore(def, nil, time.Unix(1000, 0).UTC(), cp); err != nil {
		t.Fatalf("restore settled snapshot: %v", err)
	}
}

// TestRestoreUsesSnapshotClock 覆盖：恢复必须使用快照内的逻辑时钟，
// 调用方传墙钟不能把已有 wait/retry 定时器一次性全部触发。
func TestRestoreUsesSnapshotClock(t *testing.T) {
	def := newDef("snapshot-clock",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 10*time.Second, "default", fe("c")),
		completeNode("c"),
	)
	now := time.Unix(1000, 0).UTC()
	e := newEngine(t, def, nil)
	e.Now = now
	start(t, e, nil)
	snap := e.Snapshot()
	e2, err := flow.Restore(def, nil, time.Unix(100000, 0).UTC(), snap)
	if err != nil {
		t.Fatal(err)
	}
	if !e2.Now.Equal(now) {
		t.Fatalf("restored now = %v, want %v", e2.Now, now)
	}
	e2.Run()
	if e2.Inst.Done {
		t.Fatal("restore must not time out immediately with snapshot clock")
	}
	e2.Advance(10 * time.Second)
	e2.Run()
	mustFinal(t, e2, flow.ActCompleted)
	if got := completeOutput(t, e2); got != "default" {
		t.Fatalf("output = %v", got)
	}
}

// TestWaitAndAsyncKeyConflictFailsClosed 覆盖：同一 key 同时用于 InFlight 与
// Wait 会互相吞信号；必须在登记时 fail-closed，不能静默死锁。
func TestWaitAndAsyncKeyConflictFailsClosed(t *testing.T) {
	def := newDef("key-conflict",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("w")),
		waitNode("w", "k", 0, nil, fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flow.Outcome{Async: &flow.Async{Key: "k", Output: "accepted"}}, nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)

	mustFinal(t, e, flow.ActFailed)
}

// TestCancelFromOnEventAbortsStep 覆盖：事件监听器里取消 Flow 后，当前
// Step 必须立即停手，不能继续调用 Handler 或把 Final 改写回 completed。
func TestCancelFromOnEventAbortsStep(t *testing.T) {
	t.Run("action-node-enter", func(t *testing.T) {
		def := newDef("event-cancel-action",
			entryNode("e", fe("a")),
			actNode("a", "a", fe("c")),
			completeNode("c"),
		)
		calls := 0
		a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
			calls++
			return flowtest.OK("ok"), nil
		}}
		e := newEngine(t, def, map[string]flow.Handler{"a": a})
		e.OnEvent = func(ev flow.Event) {
			if ev.Type == "node_enter" && ev.Node == "a" {
				e.CancelFlow()
			}
		}
		start(t, e, nil)
		mustFinal(t, e, flow.ActCancelled)
		if calls != 0 {
			t.Fatalf("handler ran after cancel: %d", calls)
		}
	})
	t.Run("complete-node-enter", func(t *testing.T) {
		def := newDef("event-cancel-complete",
			entryNode("e", fe("a")),
			actNode("a", "a", fe("c")),
			completeNode("c"),
		)
		a := &flowtest.Action{Name: "a", Fn: okFn("ok")}
		e := newEngine(t, def, map[string]flow.Handler{"a": a})
		e.OnEvent = func(ev flow.Event) {
			if ev.Type == "node_enter" && ev.Node == "c" {
				e.CancelFlow()
			}
		}
		start(t, e, nil)
		mustFinal(t, e, flow.ActCancelled)
		for _, ev := range e.Inst.Events {
			if ev.Type == "flow_completed" {
				t.Fatal("cancelled step must not emit flow_completed")
			}
		}
	})
}

// TestHandlerContextCancel 覆盖：Handler 通过 ExecCtx.Context 观察取消，
// 内核把取消后的返回按 unknown effect 处理，不把结果当成功。
func TestHandlerContextCancel(t *testing.T) {
	def := newDef("ctx-cancel",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	started := make(chan struct{})
	a := &flowtest.Action{Name: "a", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		close(started)
		<-ctx.Context.Done()
		return flowtest.OK("after-cancel"), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	if err := e.Start(nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		e.Run()
		close(done)
	}()
	<-started
	e.CancelContext()
	<-done

	mustFinal(t, e, flow.ActUnknown)
}

// TestHandlerExecTimeout 覆盖：Policy.ExecTimeout 通过 context 截止时间让
// Handler 自行退出；超时后按 unknown effect 处理。
func TestHandlerExecTimeout(t *testing.T) {
	def := newDef("exec-timeout",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		<-ctx.Context.Done()
		return flowtest.OK("timeout-return"), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	timeout := 2 * time.Millisecond
	e.Policies = map[string]flow.Policy{"a": {ExecTimeout: &timeout}}
	start(t, e, nil)

	mustFinal(t, e, flow.ActUnknown)
}

// TestLateSignalAfterDone 覆盖：终态后的结果进入 Late，不静默丢弃。
func TestLateSignalAfterDone(t *testing.T) {
	def := newDef("late-after-done",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: okFn("ok")}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	mustFinal(t, e, flow.ActCompleted)
	if err := e.Deliver(flow.Signal{Kind: flow.SigTool, Key: "tool:1", Dedupe: "d1", Payload: "late"}); err != nil {
		t.Fatal(err)
	}
	if got := e.LateSignals(); len(got) != 1 || got[0].Payload != "late" {
		t.Fatalf("late = %#v", got)
	}
	if len(e.Inst.Mailbox) != 0 {
		t.Fatalf("mailbox = %#v", e.Inst.Mailbox)
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigTool, Key: "tool:1", Dedupe: "d1", Payload: "dup"}); err != nil {
		t.Fatal(err)
	}
	if got := e.DrainLate(); len(got) != 1 {
		t.Fatalf("drain = %#v", got)
	}
}

// asyncCancelAction 演示外部异步任务真正收到取消。
type asyncCancelAction struct {
	cancelled []string
}

func (a *asyncCancelAction) Execute(*flow.ExecCtx) (flow.Outcome, error) {
	return flow.Outcome{Async: &flow.Async{Key: "async:1", Output: "handle-1"}}, nil
}

func (a *asyncCancelAction) CancelAsync(_ context.Context, _ *flow.Host, key string, handle any) {
	a.cancelled = append(a.cancelled, key+":"+handle.(string))
}

func TestAsyncCancellerCalled(t *testing.T) {
	def := newDef("async-cancel-handler",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	a := &asyncCancelAction{}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	if !e.HasInFlight("async:1") {
		t.Fatal("async not in flight")
	}
	e.CancelFlow()
	if len(a.cancelled) != 1 || a.cancelled[0] != "async:1:handle-1" {
		t.Fatalf("cancelled = %#v", a.cancelled)
	}
}

// TestCompactTerminalHistory 覆盖：终态 Flow 压缩历史激活后仍可恢复/输出。
func TestCompactTerminalHistory(t *testing.T) {
	def := newDef("compact",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: okFn("done")}
	hs := map[string]flow.Handler{"a": a}
	e := newEngine(t, def, hs)
	start(t, e, nil)
	before := len(e.Inst.Acts)
	e.Compact()
	if len(e.Inst.Acts) != 1 {
		t.Fatalf("acts after compact = %d (before %d)", len(e.Inst.Acts), before)
	}
	if completeOutput(t, e) != "done" {
		t.Fatalf("output = %v", completeOutput(t, e))
	}
	cp, err := e.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, hs, time.Unix(1000, 0).UTC(), cp)
	if err != nil {
		t.Fatalf("restore compacted: %v", err)
	}
	mustFinal(t, e2, flow.ActCompleted)
	if completeOutput(t, e2) != "done" {
		t.Fatalf("restored output = %v", completeOutput(t, e2))
	}
}

// TestSnapshotNestedPayloadIsolation 覆盖：Vars/Output 里的嵌套 map 不与
// 已提交快照共享指针。
func TestSnapshotNestedPayloadIsolation(t *testing.T) {
	def := newDef("nested-alias",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	nested := map[string]any{"x": 1}
	a := &flowtest.Action{Name: "a", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.OK(nested), nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	e.Inst.Vars["nested"] = map[string]any{"y": 2}
	snap := e.Snapshot()
	snap.Vars["nested"].(map[string]any)["y"] = 99
	if got := e.Inst.Vars["nested"].(map[string]any)["y"]; got != 2 {
		t.Fatalf("snapshot aliases Vars nested map: %v", got)
	}
	// 找到 action 输出并修改快照副本。
	for i := range snap.Acts {
		if snap.Acts[i].Node == "a" {
			snap.Acts[i].Output.(map[string]any)["x"] = 99
		}
	}
	if got := e.Inst.Acts[2].Output.(map[string]any)["x"]; got != 1 {
		t.Fatalf("snapshot aliases Activation.Output: %v", got)
	}
}

// TestSnapshotTypedPayloads 覆盖：内核载荷经 JSON 快照往返后保留具体类型。
func TestSnapshotTypedPayloads(t *testing.T) {
	snap := flow.Snapshot{
		SchemaVersion: flow.SnapshotSchemaVersion,
		FlowID:        "typed#1",
		DefID:         "typed",
		Version:       1,
		Acts: []flow.Activation{{
			ID: 1, Node: "a", Status: flow.ActCompleted,
			Output: flow.JoinOutput{7: "seven"},
			JoinArrived: map[int64]any{
				1: flow.FailResult{Error: "boom"},
				2: flow.CancelledResult{},
			},
		}},
		Vars: map[string]any{
			"child": flow.ChildResult{FlowID: "c#1", Final: flow.ActCompleted, Output: "ok"},
			"tool":  flow.ToolFlowResult{Status: flow.ToolFlowCancelled, Command: flow.ToolCancel, Error: "cancelled"},
			"ctl":   flow.ToolControl{Command: flow.ToolInterrupt, Reason: "insert"},
		},
	}
	raw, err := flow.EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	got, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Acts[0].JoinArrived[1].(flow.FailResult); !ok {
		t.Fatalf("fail result type = %T", got.Acts[0].JoinArrived[1])
	}
	if _, ok := got.Acts[0].JoinArrived[2].(flow.CancelledResult); !ok {
		t.Fatalf("cancel result type = %T", got.Acts[0].JoinArrived[2])
	}
	if cr, ok := got.Vars["child"].(flow.ChildResult); !ok || cr.Output != "ok" {
		t.Fatalf("child result = %#v", got.Vars["child"])
	}
	if tr, ok := got.Vars["tool"].(flow.ToolFlowResult); !ok || tr.Status != flow.ToolFlowCancelled || tr.Command != flow.ToolCancel {
		t.Fatalf("tool result = %#v (%T)", got.Vars["tool"], got.Vars["tool"])
	}
	if ctl, ok := got.Vars["ctl"].(flow.ToolControl); !ok || ctl.Command != flow.ToolInterrupt {
		t.Fatalf("tool control = %#v (%T)", got.Vars["ctl"], got.Vars["ctl"])
	}
	jo, ok := got.Acts[0].Output.(flow.JoinOutput)
	if !ok || jo[7] != "seven" {
		t.Fatalf("join output = %#v (%T)", got.Acts[0].Output, got.Acts[0].Output)
	}
}

// TestRestoreWaitingJoin 覆盖：Join 等待中 checkpoint 经 JSON 往返后，
// JoinArrived 空 map 被 omitempty 省略，恢复后分支到达不能 nil map panic。
func TestRestoreWaitingJoin(t *testing.T) {
	def := newDef("waiting-join",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("w1"), fe("w2")),
		waitNode("w1", "a", 0, nil, fe("j")),
		waitNode("w2", "b", 0, nil, fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, nil, time.Unix(1000, 0).UTC(), snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := e2.Deliver(flow.Signal{Kind: flow.SigUser, Key: "a", Payload: "ra"}); err != nil {
		t.Fatal(err)
	}
	e2.Run()
	if err := e2.Deliver(flow.Signal{Kind: flow.SigUser, Key: "b", Payload: "rb"}); err != nil {
		t.Fatal(err)
	}
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	out := joinMap(t, completeOutput(t, e2))
	if len(out) != 2 {
		t.Fatalf("join output = %#v", completeOutput(t, e2))
	}
}

// ── 定义校验：Entry/Complete/可达性 ────────────────────────────────

func TestDefinitionValidation(t *testing.T) {
	bad := newDef("bad",
		entryNode("e", fe("missing")),
		completeNode("c"),
	)
	if _, err := flow.New(bad, nil, time.Unix(0, 0).UTC()); err == nil {
		t.Fatal("expected validation error")
	}
}

// ── 会话级取消：Flow 进入 cancelled，无 orphan ─────────────────────

func TestCancelFlow(t *testing.T) {
	def := newDef("cancel-flow",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("w1"), fe("w2")),
		waitNode("w1", "a", 0, nil, fe("j")),
		waitNode("w2", "b", 0, nil, fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	e.CancelFlow()

	mustFinal(t, e, flow.ActCancelled)
	assertNoActive(t, e)
}

// ── 恢复：timer 按绝对 deadline 重建，不重置 ──────────────────────

func TestRecoveryKeepsTimerDeadline(t *testing.T) {
	def := newDef("recover-timer",
		entryNode("e", fe("ask")),
		waitNode("ask", "ask:1", 10*time.Second, "default", fe("c")),
		completeNode("c"),
	)
	now := time.Unix(1000, 0).UTC()
	e, err := flow.New(def, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	e.Advance(4 * time.Second)

	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, nil, e.Now, snap)
	if err != nil {
		t.Fatal(err)
	}
	e2.Advance(6 * time.Second)
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	if got := completeOutput(t, e2); got != "default" {
		t.Fatalf("output = %v", got)
	}
}

// ── 恢复：工具 park 后重启，信号到达继续同一激活 ──────────────────

func TestRecoveryToolPark(t *testing.T) {
	def := newDef("recover-park",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		if ctx.HasWake {
			return flowtest.OK(ctx.Wake), nil
		}
		return flowtest.Park("async:1", time.Time{}, "cp"), nil
	}}
	now := time.Unix(1000, 0).UTC()
	e, err := flow.New(def, map[string]flow.Handler{"tool": tool}, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, map[string]flow.Handler{"tool": tool}, now, snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := e2.Deliver(flow.Signal{Kind: flow.SigTask, Key: "async:1", Payload: "resumed"}); err != nil {
		t.Fatal(err)
	}
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	if tool.Calls != 2 || completeOutput(t, e2) != "resumed" {
		t.Fatalf("calls=%d output=%v", tool.Calls, completeOutput(t, e2))
	}
}

// ── 恢复：审批等待中重启，批准后只执行一次 ────────────────────────

func TestRecoveryApprovalPending(t *testing.T) {
	def := newDef("recover-approval",
		entryNode("e", fe("approval")),
		waitNode("approval", "approval:1", 0, nil, fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: okFn("ran")}
	now := time.Unix(1000, 0).UTC()
	e, err := flow.New(def, map[string]flow.Handler{"tool": tool}, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, map[string]flow.Handler{"tool": tool}, now, snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := e2.Deliver(flow.Signal{Kind: flow.SigApproval, Key: "approval:1", Payload: true}); err != nil {
		t.Fatal(err)
	}
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	if tool.Calls != 1 || completeOutput(t, e2) != "ran" {
		t.Fatalf("calls=%d output=%v", tool.Calls, completeOutput(t, e2))
	}
}

// ── 未匹配信号保留在 mailbox，不丢 ────────────────────────────────

func TestUnmatchedSignalRetained(t *testing.T) {
	def := newDef("mailbox",
		entryNode("e", fe("w")),
		waitNode("w", "w", 0, nil, fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, nil)
	start(t, e, nil)
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "other", Payload: "keep"}); err != nil {
		t.Fatal(err)
	}
	e.Run()
	if len(e.Inst.Mailbox) != 1 {
		t.Fatalf("unmatched signal dropped: %+v", e.Inst.Mailbox)
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigUser, Key: "w", Payload: "ok"}); err != nil {
		t.Fatal(err)
	}
	e.Run()
	mustFinal(t, e, flow.ActCompleted)
	if len(e.Inst.Mailbox) != 0 || len(e.Inst.Late) != 1 {
		t.Fatalf("terminal mailbox/late = %+v / %+v", e.Inst.Mailbox, e.Inst.Late)
	}
}

// ── 重试跨重启：attempt/nextRetry 保留 ────────────────────────────

func TestRetryAcrossRecovery(t *testing.T) {
	def := newDef("retry-recover",
		entryNode("e", fe("a")),
		&flow.Node{ID: "a", Kind: flow.KindAction, Action: "flaky",
			Retry: flow.Retry{MaxAttempts: 3, Backoff: time.Second},
			Edges: []flow.Edge{fe("c")}},
		completeNode("c"),
	)
	flaky := &flowtest.Action{Name: "flaky", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		if ctx.Act.Attempt == 0 {
			return flowtest.Fail("transient", true, flow.EffectNone)
		}
		return flowtest.OK("ok"), nil
	}}
	now := time.Unix(1000, 0).UTC()
	e, err := flow.New(def, map[string]flow.Handler{"flaky": flaky}, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, map[string]flow.Handler{"flaky": flaky}, now, snap)
	if err != nil {
		t.Fatal(err)
	}
	e2.Advance(time.Second)
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	if flaky.Calls != 2 || mustAct(t, e2, "a").Attempt != 1 {
		t.Fatalf("calls=%d attempt=%d", flaky.Calls, mustAct(t, e2, "a").Attempt)
	}
}

// ── 定义版本不匹配：拒绝恢复 ──────────────────────────────────────

func TestRestoreVersionMismatch(t *testing.T) {
	def := newDef("version",
		entryNode("e", fe("a")),
		actNode("a", "a", fe("c")),
		completeNode("c"),
	)
	a := &flowtest.Action{Name: "a", Fn: okFn(nil)}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	snap := e.Snapshot()
	def2 := *def
	def2.Version = 2
	if _, err := flow.Restore(&def2, map[string]flow.Handler{"a": a}, e.Now, snap); err == nil {
		t.Fatal("expected version mismatch error")
	}
}

// ── 分支失败到达 Join：以 FailResult 数据化，由 Process 决策 ─────

func TestJoinAllBranchFailureIsData(t *testing.T) {
	def := newDef("join-fail",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("ok"), fe("bad")),
		actNode("ok", "ok", fe("j")),
		actNode("bad", "bad", fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	okA := &flowtest.Action{Name: "ok", Fn: okFn("fine")}
	badA := &flowtest.Action{Name: "bad", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Fail("tool-error", false, flow.EffectNone)
	}}
	e := newEngine(t, def, map[string]flow.Handler{"ok": okA, "bad": badA})
	start(t, e, nil)

	mustFinal(t, e, flow.ActCompleted)
	out := joinMap(t, completeOutput(t, e))
	found := false
	for _, v := range out {
		if _, ok := v.(flow.FailResult); ok {
			found = true
		}
	}
	if !found {
		t.Fatalf("join output missing FailResult: %#v", out)
	}
}

// ── S62/S65 工具 = 子流程：父 Action 输入→子 Flow→父输出；内部含审批 ──

func TestToolSubflowWithApproval(t *testing.T) {
	childDef := newDef("tool-subflow",
		entryNode("e", fe("approval")),
		waitNode("approval", "approval:1", 0, nil, fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	childTool := &flowtest.Action{Name: "tool", Fn: okFn("child-result")}
	sub := &flowtest.Subflow{
		Def:      childDef,
		Handlers: map[string]flow.Handler{"tool": childTool},
		Now:      time.Unix(1000, 0).UTC(),
	}

	parentDef := newDef("parent",
		entryNode("e", fe("tool")),
		actNode("tool", "subflow", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, parentDef, map[string]flow.Handler{"subflow": sub})
	start(t, e, "llm-tool-call")

	if e.Inst.Done {
		t.Fatal("parent must wait for child subflow")
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigApproval, Key: "approval:1", Payload: true}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if childTool.Calls != 1 || completeOutput(t, e) != "child-result" {
		t.Fatalf("child calls=%d parent output=%v", childTool.Calls, completeOutput(t, e))
	}
	assertNoActive(t, e)
}

// ── 缺口 1：动态 fan-out（parallel-for）──────────────────────────────

func TestDynamicFanout(t *testing.T) {
	fork := forkNode("f", flow.ForkParallel, "j", fe("tool"))
	fork.Fanout = func(*flow.Instance, *flow.Activation) []flow.Edge {
		return []flow.Edge{fe("tool"), fe("tool"), fe("tool")}
	}
	def := newDef("fanout",
		entryNode("e", fe("f")),
		fork,
		actNode("tool", "tool", fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: okFn("x")}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)

	mustFinal(t, e, flow.ActCompleted)
	if tool.Calls != 3 {
		t.Fatalf("tool calls = %d, want 3", tool.Calls)
	}
	out := joinMap(t, completeOutput(t, e))
	if len(out) != 3 {
		t.Fatalf("join output = %#v", out)
	}
	assertNoActive(t, e)
}

// ── 异步工具：执行中容器 + Complete 前 wait for complete ─────────────

func TestAsyncToolDrainedAtComplete(t *testing.T) {
	def := newDef("async-drain",
		entryNode("e", fe("start")),
		actNode("start", "start", fe("other")),
		actNode("other", "other", fe("c")),
		completeNode("c"),
	)
	startA := &flowtest.Action{Name: "start", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flow.Outcome{Async: &flow.Async{Key: "async:1", Output: "accepted"}}, nil
	}}
	other := &flowtest.Action{Name: "other", Fn: okFn("other-done")}
	e := newEngine(t, def, map[string]flow.Handler{"start": startA, "other": other})
	start(t, e, nil)

	// 异步工具已接受，Flow 继续执行其他动作，但在 Complete 前等待容器清空。
	if e.Inst.Done {
		t.Fatal("flow must wait for in-flight tool")
	}
	if other.Calls != 1 {
		t.Fatalf("other tool calls = %d, want 1 (flow continued)", other.Calls)
	}
	if _, ok := e.Inst.InFlight["async:1"]; !ok {
		t.Fatal("in-flight marker missing")
	}
	if completeOutput(t, e) != nil {
		t.Fatalf("complete must not run before drain: %v", completeOutput(t, e))
	}
	enters := 0
	for _, ev := range e.Inst.Events {
		if ev.Type == "node_enter" && ev.Node == "c" {
			enters++
		}
	}
	if enters != 0 {
		t.Fatalf("complete node_enter before drain = %d, want 0", enters)
	}

	if err := e.Deliver(flow.Signal{Kind: flow.SigTool, Key: "async:1", Payload: "late"}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if completeOutput(t, e) != "other-done" {
		t.Fatalf("complete output = %#v", completeOutput(t, e))
	}
	if e.Inst.Vars["async:1"] != "late" {
		t.Fatalf("async result not recorded: %#v", e.Inst.Vars)
	}
	if _, ok := e.Inst.InFlight["async:1"]; ok {
		t.Fatal("in-flight marker not cleared")
	}
	assertNoActive(t, e)
}

// TestCancelScopeClearsInFlight 覆盖：取消作用域必须同时清理该作用域启动的
// 异步工具；否则 Complete 会永远等一个不会再被取消/回灌的句柄。
func TestCancelScopeClearsInFlight(t *testing.T) {
	def := newDef("cancel-inflight",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "j", fe("tool"), fe("w")),
		actNode("tool", "tool", fe("j")),
		waitNode("w", "never", 0, nil, fe("j")),
		joinNode("j", flow.JoinAll, fe("c")),
		completeNode("c"),
	)
	tool := &flowtest.Action{Name: "tool", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flow.Outcome{Async: &flow.Async{Key: "async:1", Output: "accepted"}}, nil
	}}
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)
	call, ok := e.Inst.InFlight["async:1"]
	if !ok || call.Handle != "accepted" {
		t.Fatalf("in-flight call = %#v, %v", call, ok)
	}
	var scope int64
	for id, sc := range e.Inst.Scopes {
		if sc.Parent == 1 {
			scope = id
		}
	}
	if scope == 0 {
		t.Fatal("fork scope not found")
	}
	e.CancelScope(scope)
	e.Run()

	if _, ok := e.Inst.InFlight["async:1"]; ok {
		t.Fatal("in-flight tool not cleared by scope cancel")
	}
	mustFinal(t, e, flow.ActCompleted)
	assertNoActive(t, e)
}

// TestAsyncMultipleDrain 覆盖：Complete 只在最后一条异步结果清空容器后执行。
func TestAsyncMultipleDrain(t *testing.T) {
	def := newDef("async-multi",
		entryNode("e", fe("a1")),
		actNode("a1", "a1", fe("a2")),
		actNode("a2", "a2", fe("c")),
		completeNode("c"),
	)
	mk := func(name, key string) *flowtest.Action {
		return &flowtest.Action{Name: name, Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
			return flow.Outcome{Async: &flow.Async{Key: key, Output: name}}, nil
		}}
	}
	e := newEngine(t, def, map[string]flow.Handler{"a1": mk("a1", "k1"), "a2": mk("a2", "k2")})
	start(t, e, nil)
	if e.Inst.Done {
		t.Fatal("flow must wait for all in-flight tools")
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigTool, Key: "k1", Payload: "r1"}); err != nil {
		t.Fatal(err)
	}
	e.Run()
	if e.Inst.Done {
		t.Fatal("flow completed before k2 drained")
	}
	if err := e.Deliver(flow.Signal{Kind: flow.SigTool, Key: "k2", Payload: "r2"}); err != nil {
		t.Fatal(err)
	}
	e.Run()

	mustFinal(t, e, flow.ActCompleted)
	if e.Inst.Vars["k1"] != "r1" || e.Inst.Vars["k2"] != "r2" {
		t.Fatalf("results = %#v", e.Inst.Vars)
	}
	assertNoActive(t, e)
}

// TestAsyncInFlightRecovery 覆盖：快照时仍有执行中工具，恢复后容器仍在，
// 结果信号到达即可完成（不重放已完成的工具动作）。
func TestAsyncInFlightRecovery(t *testing.T) {
	def := newDef("async-recover",
		entryNode("e", fe("start")),
		actNode("start", "start", fe("c")),
		completeNode("c"),
	)
	startA := &flowtest.Action{Name: "start", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flow.Outcome{Async: &flow.Async{Key: "async:1", Output: "accepted"}}, nil
	}}
	hs := map[string]flow.Handler{"start": startA}
	now := time.Unix(1000, 0).UTC()
	e, err := flow.New(def, hs, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	if _, ok := e.Inst.InFlight["async:1"]; !ok {
		t.Fatal("in-flight marker missing before snapshot")
	}
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := flow.Restore(def, hs, now, snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e2.Inst.InFlight["async:1"]; e2.Inst.Done || !ok {
		t.Fatalf("restored state: done=%v inflight=%v", e2.Inst.Done, e2.Inst.InFlight)
	}
	if err := e2.Deliver(flow.Signal{Kind: flow.SigTool, Key: "async:1", Payload: "late"}); err != nil {
		t.Fatal(err)
	}
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	if e2.Inst.Vars["async:1"] != "late" {
		t.Fatalf("async result = %#v", e2.Inst.Vars)
	}
	assertNoActive(t, e2)
}

// TestAsyncDrainReconciledOnRestore 覆盖：崩溃发生在"信号已消费、Complete 尚未
// 执行"之间（容器已空、Complete 仍 waiting）；恢复后必须自行对账完成，不能卡死。
func TestAsyncDrainReconciledOnRestore(t *testing.T) {
	def := newDef("async-reconcile",
		entryNode("e", fe("start")),
		actNode("start", "start", fe("c")),
		completeNode("c"),
	)
	startA := &flowtest.Action{Name: "start", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flow.Outcome{Async: &flow.Async{Key: "async:1", Output: "accepted"}}, nil
	}}
	hs := map[string]flow.Handler{"start": startA}
	now := time.Unix(1000, 0).UTC()
	e, err := flow.New(def, hs, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	snap := e.Snapshot()
	snap.InFlight = map[string]flow.AsyncCall{} // 模拟信号已处理、Complete 尚未执行
	e2, err := flow.Restore(def, hs, now, snap)
	if err != nil {
		t.Fatal(err)
	}
	e2.Run()
	mustFinal(t, e2, flow.ActCompleted)
	assertNoActive(t, e2)
}

// TestAsyncDuplicateKeyFailsClosed 覆盖：同一执行中容器键重复登记 → fail-closed，
// 不允许两个工具结果争抢同一个唤醒键。
func TestAsyncDuplicateKeyFailsClosed(t *testing.T) {
	def := newDef("async-dup",
		entryNode("e", fe("a1")),
		actNode("a1", "a1", fe("a2")),
		actNode("a2", "a2", fe("c")),
		completeNode("c"),
	)
	mk := func(name string) *flowtest.Action {
		return &flowtest.Action{Name: name, Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
			return flow.Outcome{Async: &flow.Async{Key: "async:1", Output: name}}, nil
		}}
	}
	e := newEngine(t, def, map[string]flow.Handler{"a1": mk("a1"), "a2": mk("a2")})
	start(t, e, nil)

	mustFinal(t, e, flow.ActFailed)
}

// ── 缺口 2：Complete 单次 + orphan 强制 ───────────────────────────

func TestCompleteOrphanFails(t *testing.T) {
	tool := &flowtest.Action{Name: "tool", Fn: func(*flow.ExecCtx) (flow.Outcome, error) {
		return flowtest.Park("tool:1", time.Time{}, nil), nil
	}}
	def := newDef("orphan",
		entryNode("e", fe("f")),
		forkNode("f", flow.ForkParallel, "", fe("tool"), fe("c")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	e := newEngine(t, def, map[string]flow.Handler{"tool": tool})
	start(t, e, nil)

	mustFinal(t, e, flow.ActFailed)
	for _, ev := range e.Inst.Events {
		if ev.Type == "flow_completed" {
			t.Fatal("orphan flow must not report completed")
		}
	}
}

// ── 缺口 4：Hook / PolicyPack / Listener ──────────────────────────

func TestHooksAndPolicy(t *testing.T) {
	basic := func() *flow.Definition {
		return newDef("hook",
			entryNode("e", fe("a")),
			actNode("a", "llm", fe("c")),
			completeNode("c"),
		)
	}

	t.Run("hook-veto", func(t *testing.T) {
		llm := &flowtest.Action{Name: "llm", Fn: okFn("x")}
		e := newEngine(t, basic(), map[string]flow.Handler{"llm": llm})
		e.Hooks = []flow.Hook{{ID: "deny", Point: flow.HookBeforeAction, Fn: func(*flow.HookCtx) flow.HookDecision {
			return flow.HookDecision{Veto: true, Reason: "blocked"}
		}}}
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
		if llm.Calls != 0 {
			t.Fatalf("handler ran despite veto: %d", llm.Calls)
		}
	})

	t.Run("policy-authorize", func(t *testing.T) {
		llm := &flowtest.Action{Name: "llm", Fn: okFn("x")}
		e := newEngine(t, basic(), map[string]flow.Handler{"llm": llm})
		e.Policies = map[string]flow.Policy{"llm": {Authorize: func(*flow.ExecCtx) (bool, string) {
			return false, "cost-limit"
		}}}
		start(t, e, nil)
		mustFinal(t, e, flow.ActFailed)
		if llm.Calls != 0 {
			t.Fatalf("handler ran despite policy deny: %d", llm.Calls)
		}
	})

	t.Run("policy-retry", func(t *testing.T) {
		def := newDef("policy-retry",
			entryNode("e", fe("a")),
			actNode("a", "flaky", fe("c")),
			completeNode("c"),
		)
		flaky := &flowtest.Action{Name: "flaky", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
			if ctx.Act.Attempt == 0 {
				return flowtest.Fail("transient", true, flow.EffectNone)
			}
			return flowtest.OK("ok"), nil
		}}
		e := newEngine(t, def, map[string]flow.Handler{"flaky": flaky})
		e.Policies = map[string]flow.Policy{"flaky": {Retry: &flow.Retry{MaxAttempts: 2, Backoff: time.Second}}}
		start(t, e, nil)
		e.Advance(time.Second)
		e.Run()
		mustFinal(t, e, flow.ActCompleted)
		if flaky.Calls != 2 {
			t.Fatalf("calls=%d", flaky.Calls)
		}
	})

	t.Run("listener-isolated", func(t *testing.T) {
		llm := &flowtest.Action{Name: "llm", Fn: okFn("x")}
		e := newEngine(t, basic(), map[string]flow.Handler{"llm": llm})
		n := 0
		e.OnEvent = func(flow.Event) {
			n++
			panic("listener bug")
		}
		start(t, e, nil)
		mustFinal(t, e, flow.ActCompleted)
		if n == 0 {
			t.Fatal("listener not called")
		}
	})
}

// ── 缺口 3：子流程 continuation 持久化 ────────────────────────────

func TestSubflowRecovery(t *testing.T) {
	childDef := newDef("child",
		entryNode("e", fe("approval")),
		waitNode("approval", "approval:1", 0, nil, fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
	childTool := &flowtest.Action{Name: "tool", Fn: okFn("child-result")}
	now := time.Unix(1000, 0).UTC()

	sub1 := &flowtest.Subflow{Def: childDef, Handlers: map[string]flow.Handler{"tool": childTool}, Now: now}
	parentDef := newDef("parent-recover",
		entryNode("e", fe("tool")),
		actNode("tool", "subflow", fe("c")),
		completeNode("c"),
	)
	e, err := flow.New(parentDef, map[string]flow.Handler{"subflow": sub1}, now)
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, "call")
	raw, err := flow.EncodeSnapshot(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := flow.DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	sub2 := &flowtest.Subflow{Def: childDef, Handlers: map[string]flow.Handler{"tool": childTool}, Now: now}
	e2, err := flow.Restore(parentDef, map[string]flow.Handler{"subflow": sub2}, now, snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := e2.Deliver(flow.Signal{Kind: flow.SigApproval, Key: "approval:1", Payload: true}); err != nil {
		t.Fatal(err)
	}
	e2.Run()

	mustFinal(t, e2, flow.ActCompleted)
	if childTool.Calls != 1 || completeOutput(t, e2) != "child-result" {
		t.Fatalf("calls=%d output=%v", childTool.Calls, completeOutput(t, e2))
	}
}

// ── 缺口 5：Session 层（队列/编辑/撤回/steer）────────────────────
