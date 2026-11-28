package agent

import (
	"errors"
	"slices"
	"testing"
)

// ── 转移表：全矩阵 ───────────────────────────────────────────────────

func TestStateChatTransitions(t *testing.T) {
	t.Parallel()

	statuses := []ChatStatus{
		ChatCreated, ChatRestoring, ChatIdle, ChatBusy,
		ChatEmpty, ChatArchived, ChatDeleting, ChatDeleted,
	}
	// 独立于实现重述 §5.6 生命周期表。
	legal := map[ChatStatus][]ChatStatus{
		ChatCreated:   {ChatRestoring, ChatDeleted},
		ChatRestoring: {ChatIdle, ChatEmpty, ChatDeleted},
		ChatIdle:      {ChatBusy, ChatArchived, ChatDeleted, ChatEmpty},
		ChatBusy:      {ChatIdle, ChatArchived, ChatDeleted, ChatEmpty},
		ChatEmpty:     {ChatIdle, ChatBusy, ChatArchived, ChatDeleted},
		ChatArchived:  {ChatRestoring, ChatDeleted},
		ChatDeleting:  {ChatDeleted},
		ChatDeleted:   {},
	}

	probes := append(append([]ChatStatus{}, statuses...), ChatStatus("bogus"), ChatStatus(""))
	for _, from := range probes {
		for _, to := range probes {
			want := from != to && slices.Contains(legal[from], to)
			if got := from.CanTransition(to); got != want {
				t.Errorf("%q.CanTransition(%q) = %v, want %v", from, to, got, want)
			}
		}
	}

	// 终态不可翻转。
	for _, to := range statuses {
		if ChatDeleted.CanTransition(to) {
			t.Errorf("deleted must be terminal, but deleted -> %q is allowed", to)
		}
	}
}

func TestStateTurnTransitions(t *testing.T) {
	t.Parallel()

	statuses := []TurnStatus{
		TurnPending, TurnRunning, TurnAwaitingTool, TurnAwaitingTask,
		TurnAwaitingUser, TurnAwaitingContinue, TurnRetrying,
		TurnComplete, TurnIncomplete, TurnError, TurnInterrupted, TurnSuperseded,
	}
	awaiting := []TurnStatus{
		TurnRunning, TurnRetrying, TurnComplete, TurnIncomplete,
		TurnError, TurnInterrupted, TurnSuperseded,
	}
	legal := map[TurnStatus][]TurnStatus{
		TurnPending: {TurnRunning, TurnError, TurnInterrupted},
		TurnRunning: {
			TurnAwaitingTool, TurnAwaitingTask, TurnAwaitingUser, TurnAwaitingContinue,
			TurnRetrying, TurnComplete, TurnIncomplete, TurnError, TurnInterrupted, TurnSuperseded,
		},
		TurnAwaitingTool:     {TurnRunning, TurnAwaitingTask, TurnAwaitingUser, TurnRetrying, TurnComplete, TurnIncomplete, TurnError, TurnInterrupted, TurnSuperseded},
		TurnAwaitingTask:     append(slices.Clone(awaiting), TurnAwaitingUser),
		TurnAwaitingUser:     awaiting,
		TurnAwaitingContinue: awaiting,
		TurnRetrying:         {TurnRunning, TurnError, TurnInterrupted},
		TurnComplete:         {},
		TurnIncomplete:       {},
		TurnError:            {},
		TurnInterrupted:      {},
		TurnSuperseded:       {},
	}

	probes := append(append([]TurnStatus{}, statuses...), TurnStatus("bogus"), TurnStatus(""))
	for _, from := range probes {
		for _, to := range probes {
			want := from != to && slices.Contains(legal[from], to)
			if got := from.CanTransition(to); got != want {
				t.Errorf("%q.CanTransition(%q) = %v, want %v", from, to, got, want)
			}
		}
	}

	// 显式覆盖文档中的两条易漏边。
	if !TurnAwaitingTool.CanTransition(TurnAwaitingTask) {
		t.Error("awaiting_tool -> awaiting_task must be legal")
	}
	if !TurnAwaitingTask.CanTransition(TurnRunning) {
		t.Error("awaiting_task -> running must be legal")
	}
	if TurnPending.CanTransition(TurnPending) {
		t.Error("pending -> pending must be illegal")
	}

	// 终态不可翻转。
	for _, terminal := range []TurnStatus{
		TurnComplete, TurnIncomplete, TurnError, TurnInterrupted, TurnSuperseded,
	} {
		for _, to := range probes {
			if terminal.CanTransition(to) {
				t.Errorf("%q must be terminal, but %q -> %q is allowed", terminal, terminal, to)
			}
		}
	}
}

func TestStateStepTransitions(t *testing.T) {
	t.Parallel()

	statuses := []StepStatus{
		StepPending, StepRunning, StepStreaming, StepToolBatch,
		StepRetrying, StepComplete, StepFailed, StepCancelled,
	}
	legal := map[StepStatus][]StepStatus{
		StepPending:   {StepRunning, StepCancelled},
		StepRunning:   {StepStreaming, StepToolBatch, StepRetrying, StepComplete, StepFailed, StepCancelled},
		StepStreaming: {StepToolBatch, StepRetrying, StepComplete, StepFailed, StepCancelled},
		StepToolBatch: {StepRetrying, StepComplete, StepFailed, StepCancelled},
		StepRetrying:  {StepRunning, StepFailed, StepCancelled},
		StepComplete:  {},
		StepFailed:    {},
		StepCancelled: {},
	}

	probes := append(append([]StepStatus{}, statuses...), StepStatus("bogus"), StepStatus(""))
	for _, from := range probes {
		for _, to := range probes {
			want := from != to && slices.Contains(legal[from], to)
			if got := from.CanTransition(to); got != want {
				t.Errorf("%q.CanTransition(%q) = %v, want %v", from, to, got, want)
			}
		}
	}

	for _, terminal := range []StepStatus{StepComplete, StepFailed, StepCancelled} {
		for _, to := range probes {
			if terminal.CanTransition(to) {
				t.Errorf("%q must be terminal, but %q -> %q is allowed", terminal, terminal, to)
			}
		}
	}
}

func TestStateToolPhaseTransitions(t *testing.T) {
	t.Parallel()

	phases := []ToolPhase{
		ToolPending, ToolDispatched, ToolRunning, ToolWaiting, ToolDetached, ToolSettled,
	}
	legal := map[ToolPhase][]ToolPhase{
		ToolPending:    {ToolDispatched, ToolSettled},
		ToolDispatched: {ToolRunning, ToolWaiting, ToolSettled, ToolDetached},
		ToolRunning:    {ToolWaiting, ToolSettled, ToolDetached},
		ToolWaiting:    {ToolRunning, ToolSettled, ToolDetached},
		ToolDetached:   {ToolSettled},
		ToolSettled:    {},
	}

	probes := append(append([]ToolPhase{}, phases...), ToolPhase("bogus"), ToolPhase(""))
	for _, from := range probes {
		for _, to := range probes {
			want := from != to && slices.Contains(legal[from], to)
			if got := CanTransitionTool(from, to); got != want {
				t.Errorf("CanTransitionTool(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}

	// settled 是终态。
	for _, to := range probes {
		if CanTransitionTool(ToolSettled, to) {
			t.Errorf("settled must be terminal, but settled -> %q is allowed", to)
		}
	}
}

// ── ToolCallState.Transition ─────────────────────────────────────────

// TestStateToolTransitionMatrix 穷举 Phase × Phase × Outcome。
func TestStateToolTransitionMatrix(t *testing.T) {
	t.Parallel()

	phases := []ToolPhase{
		ToolPending, ToolDispatched, ToolRunning, ToolWaiting, ToolDetached, ToolSettled,
	}
	legalEdges := map[ToolPhase][]ToolPhase{
		ToolPending:    {ToolDispatched, ToolSettled},
		ToolDispatched: {ToolRunning, ToolWaiting, ToolSettled, ToolDetached},
		ToolRunning:    {ToolWaiting, ToolSettled, ToolDetached},
		ToolWaiting:    {ToolRunning, ToolSettled, ToolDetached},
		ToolDetached:   {ToolSettled},
		ToolSettled:    {},
	}
	// pending 只能以 cancelled/interrupted 落终态；已派发阶段接受全部终态。
	allOutcomes := []ToolOutcome{ToolDone, ToolError, ToolCancelled, ToolInterrupted}
	settleOutcomes := map[ToolPhase][]ToolOutcome{
		ToolPending:    {ToolCancelled, ToolInterrupted},
		ToolDispatched: allOutcomes,
		ToolRunning:    allOutcomes,
		ToolWaiting:    allOutcomes,
		ToolDetached:   allOutcomes,
		ToolSettled:    {},
	}

	phaseProbes := append(append([]ToolPhase{}, phases...), ToolPhase("bogus"), ToolPhase(""))
	outcomeProbes := append(append([]ToolOutcome{}, allOutcomes...), ToolOutcome("bogus"), ToolOutcome(""))

	for _, from := range phaseProbes {
		for _, to := range phaseProbes {
			for _, outcome := range outcomeProbes {
				name := string(from) + "->" + string(to) + "/outcome=" + string(outcome)
				t.Run(name, func(t *testing.T) {
					wantOK := from != to && slices.Contains(legalEdges[from], to)
					if wantOK {
						if to == ToolSettled {
							wantOK = slices.Contains(settleOutcomes[from], outcome)
						} else {
							wantOK = outcome == ""
						}
					}

					before := ToolCallState{
						CallID:        "call-1",
						Phase:         from,
						Wait:          WaitSpec{Kind: WaitTask, Ref: "task-1"},
						Interruptible: true,
						Outcome:       "",
						Reason:        "before",
					}
					if from == ToolSettled {
						before.Outcome = ToolDone
					}
					s := before
					err := s.Transition(to, outcome, "why")

					if wantOK {
						if err != nil {
							t.Fatalf("Transition(%q, %q, why) returned error: %v", to, outcome, err)
						}
						if s.Phase != to {
							t.Errorf("Phase = %q, want %q", s.Phase, to)
						}
						if s.Reason != "why" {
							t.Errorf("Reason = %q, want %q", s.Reason, "why")
						}
						if to == ToolSettled {
							if s.Outcome != outcome {
								t.Errorf("Outcome = %q, want %q", s.Outcome, outcome)
							}
						} else if s.Outcome != "" {
							t.Errorf("Outcome = %q, want empty for non-settled target", s.Outcome)
						}
						if to == ToolWaiting {
							if !s.Interruptible {
								t.Error("Interruptible was unexpectedly cleared when entering waiting")
							}
						} else if s.Interruptible {
							t.Error("Interruptible must be false outside waiting")
						}
						return
					}

					if err == nil {
						t.Fatalf("Transition(%q, %q, why) must fail, but succeeded (phase %q)",
							to, outcome, s.Phase)
					}
					if !errors.Is(err, ErrIllegalTransition) {
						t.Errorf("error = %v, want wrapping ErrIllegalTransition", err)
					}
					// 失败时状态不变。
					if s.Phase != before.Phase || s.Outcome != before.Outcome || s.Reason != before.Reason {
						t.Errorf("state mutated on failure: got {%q, %q, %q}, want {%q, %q, %q}",
							s.Phase, s.Outcome, s.Reason, before.Phase, before.Outcome, before.Reason)
					}
					if s.Wait != before.Wait || s.Interruptible != before.Interruptible {
						t.Errorf("Wait/Interruptible mutated on failure: got {%+v, %v}, want {%+v, %v}",
							s.Wait, s.Interruptible, before.Wait, before.Interruptible)
					}
				})
			}
		}
	}
}

func TestStateToolTransitionOutcomeRequired(t *testing.T) {
	t.Parallel()

	froms := []ToolPhase{ToolPending, ToolDispatched, ToolRunning, ToolWaiting, ToolDetached}
	for _, from := range froms {
		s := ToolCallState{CallID: "c", Phase: from}
		err := s.Transition(ToolSettled, "", "x")
		if err == nil {
			t.Errorf("%q -> settled with empty outcome must fail", from)
			continue
		}
		if !errors.Is(err, ErrIllegalTransition) {
			t.Errorf("%q -> settled empty outcome error = %v, want ErrIllegalTransition", from, err)
		}
		if s.Phase != from || s.Outcome != "" {
			t.Errorf("state mutated on failure: phase=%q outcome=%q", s.Phase, s.Outcome)
		}
	}

	// 未知 Outcome 值同样拒绝。
	s := ToolCallState{CallID: "c", Phase: ToolRunning}
	if err := s.Transition(ToolSettled, ToolOutcome("late_result"), ""); !errors.Is(err, ErrIllegalTransition) {
		t.Errorf("unknown outcome error = %v, want ErrIllegalTransition", err)
	}

	// 非 settled 目标不接受 Outcome。
	s = ToolCallState{CallID: "c", Phase: ToolPending}
	if err := s.Transition(ToolDispatched, ToolDone, ""); !errors.Is(err, ErrIllegalTransition) {
		t.Errorf("outcome on dispatched transition error = %v, want ErrIllegalTransition", err)
	}
}

func TestStateToolTransitionClearsDerivedFields(t *testing.T) {
	t.Parallel()

	newWaiting := func() ToolCallState {
		return ToolCallState{
			CallID:        "call-1",
			Phase:         ToolWaiting,
			Wait:          WaitSpec{Kind: WaitTask, Ref: "task-1"},
			Interruptible: true,
			CancelMode:    CancelCooperativeMode,
		}
	}

	// waiting -> running：清空 Wait 与 Interruptible。
	s := newWaiting()
	if err := s.Transition(ToolRunning, "", "wake"); err != nil {
		t.Fatalf("waiting -> running: %v", err)
	}
	if s.Wait != (WaitSpec{}) {
		t.Errorf("Wait = %+v, want zero after leaving waiting", s.Wait)
	}
	if s.Interruptible {
		t.Error("Interruptible must be false after leaving waiting")
	}

	// waiting -> settled：同样清空。
	s = newWaiting()
	if err := s.Transition(ToolSettled, ToolCancelled, "stop"); err != nil {
		t.Fatalf("waiting -> settled: %v", err)
	}
	if s.Wait != (WaitSpec{}) || s.Interruptible {
		t.Errorf("Wait/Interruptible not cleared: %+v/%v", s.Wait, s.Interruptible)
	}
	if s.Outcome != ToolCancelled || s.Reason != "stop" {
		t.Errorf("Outcome/Reason = %q/%q, want cancelled/stop", s.Outcome, s.Reason)
	}

	// waiting -> detached：保留 Wait（快照需要），但 Interruptible 仅在 waiting 有意义。
	s = newWaiting()
	if err := s.Transition(ToolDetached, "", "async"); err != nil {
		t.Fatalf("waiting -> detached: %v", err)
	}
	if s.Wait.Kind != WaitTask || s.Wait.Ref != "task-1" {
		t.Errorf("Wait = %+v, want preserved on detach", s.Wait)
	}
	if s.Interruptible {
		t.Error("Interruptible must be false for detached")
	}
}

// ── RefreshInterruptible / Preemptible / DeriveInterruptibility ─────

func TestStateRefreshInterruptible(t *testing.T) {
	t.Parallel()

	phases := []ToolPhase{
		ToolPending, ToolDispatched, ToolRunning, ToolWaiting, ToolDetached, ToolSettled,
	}
	for _, phase := range phases {
		for _, waitInterruptible := range []bool{false, true} {
			for _, stale := range []bool{false, true} {
				s := ToolCallState{CallID: "c", Phase: phase, Interruptible: stale}
				s.RefreshInterruptible(ToolMeta{BodyInterruptible: true, WaitInterruptible: waitInterruptible})

				want := phase == ToolWaiting && waitInterruptible
				if s.Interruptible != want {
					t.Errorf("phase=%q WaitInterruptible=%v stale=%v => Interruptible=%v, want %v",
						phase, waitInterruptible, stale, s.Interruptible, want)
				}
			}
		}
	}
}

func TestStatePreemptible(t *testing.T) {
	t.Parallel()

	phases := []ToolPhase{
		ToolPending, ToolDispatched, ToolRunning, ToolWaiting, ToolDetached, ToolSettled,
	}
	for _, phase := range phases {
		for _, interruptible := range []bool{false, true} {
			s := ToolCallState{Phase: phase, Interruptible: interruptible}
			want := phase == ToolWaiting && interruptible
			if got := s.Preemptible(); got != want {
				t.Errorf("phase=%q Interruptible=%v => Preemptible=%v, want %v",
					phase, interruptible, got, want)
			}
		}
	}
}

func TestStateDeriveInterruptibility(t *testing.T) {
	t.Parallel()

	waiting := func(interruptible bool) ToolCallState {
		return ToolCallState{Phase: ToolWaiting, Interruptible: interruptible}
	}
	running := ToolCallState{Phase: ToolRunning}
	dispatched := ToolCallState{Phase: ToolDispatched}
	pending := ToolCallState{Phase: ToolPending}
	detached := ToolCallState{Phase: ToolDetached, Wait: WaitSpec{Kind: WaitTask}}
	settled := ToolCallState{Phase: ToolSettled, Outcome: ToolDone}

	cases := []struct {
		name     string
		inflight []ToolCallState
		want     Interruptibility
	}{
		{"nil", nil, AllInterruptible},
		{"empty", []ToolCallState{}, AllInterruptible},
		{"only detached", []ToolCallState{detached}, AllInterruptible},
		{"only settled", []ToolCallState{settled}, AllInterruptible},
		{"detached+settled", []ToolCallState{detached, settled}, AllInterruptible},
		{"waiting interruptible", []ToolCallState{waiting(true)}, AllInterruptible},
		{"all waiting interruptible", []ToolCallState{waiting(true), waiting(true)}, AllInterruptible},
		{"waiting interruptible + detached", []ToolCallState{waiting(true), detached}, AllInterruptible},
		{"waiting interruptible + settled", []ToolCallState{waiting(true), settled}, AllInterruptible},
		{"dispatched only", []ToolCallState{dispatched}, NotInterruptible},
		{"running only", []ToolCallState{running}, NotInterruptible},
		{"pending only", []ToolCallState{pending}, NotInterruptible},
		{"waiting non-interruptible only", []ToolCallState{waiting(false)}, NotInterruptible},
		{"dispatched+running", []ToolCallState{dispatched, running}, NotInterruptible},
		{"running + detached", []ToolCallState{running, detached}, NotInterruptible},
		{"waiting interruptible + running", []ToolCallState{waiting(true), running}, Partial},
		{"waiting interruptible + dispatched", []ToolCallState{waiting(true), dispatched}, Partial},
		{"waiting interruptible + waiting non-interruptible", []ToolCallState{waiting(true), waiting(false)}, Partial},
		{"waiting interruptible + pending", []ToolCallState{waiting(true), pending}, Partial},
		{"waiting interruptible + running + detached", []ToolCallState{waiting(true), running, detached}, Partial},
		{"waiting interruptible + running + settled", []ToolCallState{waiting(true), running, settled}, Partial},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeriveInterruptibility(tc.inflight); got != tc.want {
				t.Errorf("DeriveInterruptibility(%d entries) = %d, want %d", len(tc.inflight), got, tc.want)
			}
		})
	}
}

func TestStateTurnRefreshInterruptibility(t *testing.T) {
	t.Parallel()

	turn := TurnState{
		TurnID: "turn-1",
		Status: TurnRunning,
		Inflight: []ToolCallState{
			{Phase: ToolWaiting, Interruptible: true},
			{Phase: ToolRunning},
		},
	}
	turn.RefreshInterruptibility()
	if turn.Interruptibility != Partial {
		t.Errorf("Interruptibility = %d, want Partial", turn.Interruptibility)
	}

	turn.Inflight = nil
	turn.RefreshInterruptibility()
	if turn.Interruptibility != AllInterruptible {
		t.Errorf("Interruptibility = %d, want AllInterruptible for empty inflight", turn.Interruptibility)
	}
}

// ── TurnState.Transition ─────────────────────────────────────────────

func TestStateTurnTransition(t *testing.T) {
	t.Parallel()

	legal := []struct {
		name string
		from TurnStatus
		to   TurnStatus
	}{
		{"pending->running", TurnPending, TurnRunning},
		{"pending->error", TurnPending, TurnError},
		{"pending->interrupted", TurnPending, TurnInterrupted},
		{"running->awaiting_tool", TurnRunning, TurnAwaitingTool},
		{"running->awaiting_task", TurnRunning, TurnAwaitingTask},
		{"running->awaiting_continue", TurnRunning, TurnAwaitingContinue},
		{"running->retrying", TurnRunning, TurnRetrying},
		{"running->complete", TurnRunning, TurnComplete},
		{"running->superseded", TurnRunning, TurnSuperseded},
		{"awaiting_tool->awaiting_task", TurnAwaitingTool, TurnAwaitingTask},
		{"awaiting_task->running", TurnAwaitingTask, TurnRunning},
		{"awaiting_user->retrying", TurnAwaitingUser, TurnRetrying},
		{"awaiting_continue->incomplete", TurnAwaitingContinue, TurnIncomplete},
		{"retrying->running", TurnRetrying, TurnRunning},
		{"retrying->error", TurnRetrying, TurnError},
	}
	for _, tc := range legal {
		t.Run(tc.name, func(t *testing.T) {
			turn := TurnState{TurnID: "turn-1", Status: tc.from}
			if err := turn.Transition(tc.to, "reason"); err != nil {
				t.Fatalf("%q -> %q returned error: %v", tc.from, tc.to, err)
			}
			if turn.Status != tc.to {
				t.Errorf("Status = %q, want %q", turn.Status, tc.to)
			}
		})
	}

	illegal := []struct {
		name string
		from TurnStatus
		to   TurnStatus
	}{
		{"pending->complete", TurnPending, TurnComplete},
		{"pending->awaiting_tool", TurnPending, TurnAwaitingTool},
		{"running->pending", TurnRunning, TurnPending},
		{"retrying->complete", TurnRetrying, TurnComplete},
		{"retrying->awaiting_tool", TurnRetrying, TurnAwaitingTool},
		{"complete->running", TurnComplete, TurnRunning},
		{"incomplete->running", TurnIncomplete, TurnRunning},
		{"error->running", TurnError, TurnRunning},
		{"interrupted->running", TurnInterrupted, TurnRunning},
		{"superseded->running", TurnSuperseded, TurnRunning},
		{"self", TurnRunning, TurnRunning},
		{"unknown target", TurnRunning, TurnStatus("bogus")},
		{"unknown source", TurnStatus("bogus"), TurnRunning},
	}
	for _, tc := range illegal {
		t.Run(tc.name, func(t *testing.T) {
			turn := TurnState{TurnID: "turn-1", Status: tc.from}
			err := turn.Transition(tc.to, "nope")
			if err == nil {
				t.Fatalf("%q -> %q must fail", tc.from, tc.to)
			}
			if !errors.Is(err, ErrIllegalTransition) {
				t.Errorf("error = %v, want wrapping ErrIllegalTransition", err)
			}
			if turn.Status != tc.from {
				t.Errorf("Status mutated on failure: %q, want %q", turn.Status, tc.from)
			}
		})
	}

	t.Run("timestamps and error field", func(t *testing.T) {
		turn := TurnState{TurnID: "turn-1", Status: TurnPending}
		if err := turn.Transition(TurnRunning, ""); err != nil {
			t.Fatal(err)
		}
		if turn.StartedAt.IsZero() {
			t.Error("StartedAt must be set on first running")
		}
		started := turn.StartedAt
		if err := turn.Transition(TurnAwaitingTool, ""); err != nil {
			t.Fatal(err)
		}
		if err := turn.Transition(TurnRunning, ""); err != nil {
			t.Fatal(err)
		}
		if !turn.StartedAt.Equal(started) {
			t.Error("StartedAt must not be overwritten on later running entries")
		}
		if err := turn.Transition(TurnError, "boom"); err != nil {
			t.Fatal(err)
		}
		if turn.Error != "boom" {
			t.Errorf("Error = %q, want %q", turn.Error, "boom")
		}
		if turn.EndedAt.IsZero() {
			t.Error("EndedAt must be set on terminal status")
		}
	})

	t.Run("refresh interruptibility after transition", func(t *testing.T) {
		turn := TurnState{
			TurnID:   "turn-1",
			Status:   TurnPending,
			Inflight: []ToolCallState{{Phase: ToolRunning}},
		}
		if err := turn.Transition(TurnRunning, ""); err != nil {
			t.Fatal(err)
		}
		if turn.Interruptibility != NotInterruptible {
			t.Errorf("Interruptibility = %d, want NotInterruptible", turn.Interruptibility)
		}
	})
}

// ── ChatState.Transition ─────────────────────────────────────────────

func TestStateChatTransition(t *testing.T) {
	t.Parallel()

	legal := []struct {
		name     string
		from     ChatStatus
		to       ChatStatus
		wantIdle bool
	}{
		{"created->restoring", ChatCreated, ChatRestoring, false},
		{"created->deleted", ChatCreated, ChatDeleted, false},
		{"restoring->idle", ChatRestoring, ChatIdle, true},
		{"restoring->empty", ChatRestoring, ChatEmpty, false},
		{"idle->busy", ChatIdle, ChatBusy, false},
		{"idle->archived", ChatIdle, ChatArchived, false},
		{"busy->idle", ChatBusy, ChatIdle, true},
		{"busy->empty", ChatBusy, ChatEmpty, false},
		{"empty->idle", ChatEmpty, ChatIdle, true},
		{"empty->busy", ChatEmpty, ChatBusy, false},
		{"archived->restoring", ChatArchived, ChatRestoring, false},
		{"deleting->deleted", ChatDeleting, ChatDeleted, false},
	}
	for _, tc := range legal {
		t.Run(tc.name, func(t *testing.T) {
			chat := ChatState{ChatID: "chat-1", Status: tc.from, Idle: true}
			if err := chat.Transition(tc.to, "reason"); err != nil {
				t.Fatalf("%q -> %q returned error: %v", tc.from, tc.to, err)
			}
			if chat.Status != tc.to {
				t.Errorf("Status = %q, want %q", chat.Status, tc.to)
			}
			if chat.Idle != tc.wantIdle {
				t.Errorf("Idle = %v, want %v", chat.Idle, tc.wantIdle)
			}
		})
	}

	illegal := []struct {
		name string
		from ChatStatus
		to   ChatStatus
	}{
		{"created->idle", ChatCreated, ChatIdle},
		{"created->busy", ChatCreated, ChatBusy},
		{"restoring->busy", ChatRestoring, ChatBusy},
		{"idle->created", ChatIdle, ChatCreated},
		{"idle->idle", ChatIdle, ChatIdle},
		{"busy->restoring", ChatBusy, ChatRestoring},
		{"empty->restoring", ChatEmpty, ChatRestoring},
		{"archived->idle", ChatArchived, ChatIdle},
		{"deleting->idle", ChatDeleting, ChatIdle},
		{"deleted->restoring", ChatDeleted, ChatRestoring},
		{"deleted->deleted", ChatDeleted, ChatDeleted},
		{"unknown target", ChatIdle, ChatStatus("bogus")},
		{"unknown source", ChatStatus("bogus"), ChatIdle},
	}
	for _, tc := range illegal {
		t.Run(tc.name, func(t *testing.T) {
			chat := ChatState{ChatID: "chat-1", Status: tc.from, Idle: false}
			err := chat.Transition(tc.to, "nope")
			if err == nil {
				t.Fatalf("%q -> %q must fail", tc.from, tc.to)
			}
			if !errors.Is(err, ErrIllegalTransition) {
				t.Errorf("error = %v, want wrapping ErrIllegalTransition", err)
			}
			if chat.Status != tc.from || chat.Idle {
				t.Errorf("state mutated on failure: status=%q idle=%v", chat.Status, chat.Idle)
			}
		})
	}
}

// ── nil 安全 ─────────────────────────────────────────────────────────

func TestStateNilSafety(t *testing.T) {
	t.Parallel()

	var tool *ToolCallState
	if err := tool.Transition(ToolRunning, "", ""); !errors.Is(err, ErrIllegalTransition) {
		t.Errorf("nil ToolCallState.Transition error = %v, want ErrIllegalTransition", err)
	}
	tool.RefreshInterruptible(ToolMeta{WaitInterruptible: true}) // 不得 panic
	if tool.Preemptible() {
		t.Error("nil ToolCallState must not be preemptible")
	}

	var turn *TurnState
	if err := turn.Transition(TurnRunning, ""); !errors.Is(err, ErrIllegalTransition) {
		t.Errorf("nil TurnState.Transition error = %v, want ErrIllegalTransition", err)
	}
	turn.RefreshInterruptibility() // 不得 panic

	var chat *ChatState
	if err := chat.Transition(ChatIdle, ""); !errors.Is(err, ErrIllegalTransition) {
		t.Errorf("nil ChatState.Transition error = %v, want ErrIllegalTransition", err)
	}
}
