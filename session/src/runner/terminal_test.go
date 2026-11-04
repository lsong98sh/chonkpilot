package runner

import "testing"

func TestDecideTerminalSilent(t *testing.T) {
	cases := []struct {
		name string
		in   TerminalInput
	}{
		{"failed+canceled", TerminalInput{Failed: true, Canceled: true}},
		{"canceled", TerminalInput{Canceled: true, Finish: "stop", Text: "hi"}},
		{"finish=canceled", TerminalInput{Finish: "canceled", Text: "hi"}},
	}
	for _, c := range cases {
		if got := DecideTerminal(c.in); got.Action != TerminalSilent {
			t.Fatalf("%s: want silent, got %+v", c.name, got)
		}
	}
}

func TestDecideTerminalError(t *testing.T) {
	loop := DecideTerminal(TerminalInput{Failed: true, MaxSteps: true, Retryable: true})
	if loop.Action != TerminalError || loop.Code != "TOOL_LOOP_LIMIT" || loop.Retryable ||
		!loop.WithRetryableField || loop.Message != "工具调用次数超限" {
		t.Fatalf("loop limit: %+v", loop)
	}
	req := DecideTerminal(TerminalInput{Failed: true, Retryable: true})
	if req.Action != TerminalError || req.Code != "LLM_REQUEST_FAILED" || !req.Retryable || !req.WithRetryableField {
		t.Fatalf("request failed: %+v", req)
	}
	reqNo := DecideTerminal(TerminalInput{Failed: true})
	if reqNo.Retryable || !reqNo.WithRetryableField {
		t.Fatalf("request failed(no retry): %+v", reqNo)
	}
	empty := DecideTerminal(TerminalInput{Finish: "", Text: "  "})
	if empty.Action != TerminalError || empty.Code != "EMPTY_REPLY" || empty.Retryable || !empty.WithRetryableField {
		t.Fatalf("empty reply: %+v", empty)
	}
}

func TestDecideTerminalIncomplete(t *testing.T) {
	// 自动续写开启 → 引擎自发中断事件，宿主不补发。
	on := DecideTerminal(TerminalInput{Finish: "length", Text: "abc", AutoContinue: true})
	if on.Action != TerminalIncomplete || on.Status != "incomplete" || on.Finish != "length" || on.NotifyInterrupted {
		t.Fatalf("auto on: %+v", on)
	}
	// 自动续写关闭且已有文本 → 宿主补发中断提示。
	off := DecideTerminal(TerminalInput{Finish: "length", Text: "abc"})
	if off.Action != TerminalIncomplete || !off.NotifyInterrupted {
		t.Fatalf("auto off: %+v", off)
	}
	// 无文本 → 不补发（与迁移前一致）。
	empty := DecideTerminal(TerminalInput{Finish: "length"})
	if empty.Action != TerminalIncomplete || empty.NotifyInterrupted {
		t.Fatalf("auto off empty: %+v", empty)
	}
}

func TestDecideTerminalComplete(t *testing.T) {
	got := DecideTerminal(TerminalInput{Finish: "", Text: "done"})
	if got.Action != TerminalComplete || got.Status != "complete" || got.Finish != "stop" || got.WithRetryableField {
		t.Fatalf("complete: %+v", got)
	}
	if got := DecideTerminal(TerminalInput{Finish: "tool_calls", Text: "done"}); got.Finish != "tool_calls" {
		t.Fatalf("passthrough finish: %+v", got)
	}
}
