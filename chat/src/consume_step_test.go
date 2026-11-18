package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// consumeStep 的 ctx 出口（2026-11-17）：router 端不关 channel 时不得永久挂起整轮。
func TestConsumeStepReturnsOnContextCancel(t *testing.T) {
	ch := make(chan StepEvent) // 永不关闭、永不写入（模拟 router 异常）
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, _, _, done := consumeStep(ctx, ch, nil)
	if !errors.Is(done.Err, context.Canceled) {
		t.Fatalf("done.Err = %v，期望 context.Canceled", done.Err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("ctx 取消后仍阻塞 %s", elapsed)
	}
}

func TestConsumeStepClosedWithoutDone(t *testing.T) {
	ch := make(chan StepEvent)
	close(ch)

	_, _, _, done := consumeStep(context.Background(), ch, nil)
	if done.Err == nil || !strings.Contains(done.Err.Error(), "without done") {
		t.Fatalf("done.Err = %v，期望 stream ended without done", done.Err)
	}
}

func TestConsumeStepNormalAggregation(t *testing.T) {
	ch := make(chan StepEvent, 3)
	ch <- StepEvent{Type: StepEventDelta, Text: "he"}
	ch <- StepEvent{Type: StepEventReasoning, Text: "think"}
	ch <- StepEvent{Type: StepEventDone, Finish: "stop", ToolCalls: []ToolCall{{ID: "c1", Name: "t"}}}
	close(ch)

	text, reasoning, calls, done := consumeStep(context.Background(), ch, nil)
	if text != "he" || reasoning != "think" {
		t.Fatalf("text/reasoning = %q/%q", text, reasoning)
	}
	if done.Err != nil || done.Finish != "stop" {
		t.Fatalf("done = %+v", done)
	}
	if len(calls) != 1 || calls[0].ID != "c1" {
		t.Fatalf("calls = %+v", calls)
	}
}
