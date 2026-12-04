package agent

import (
	"context"
	"testing"
	"time"
)

// TestMetricsCounters 验证 loop 指标随命令处理增长（可被宿主采集）。
func TestMetricsCounters(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	if m := a.Metrics(); m.CommandsTotal != 0 || m.HandleNanosTotal != 0 {
		t.Fatalf("fresh metrics = %+v", m)
	}

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Send(Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}
	waitFor(t, 2*time.Second, func() bool { return c.State().Turns == 1 && c.State().Idle })

	m := a.Metrics()
	if m.CommandsTotal < 2 { // send + turn_done
		t.Fatalf("CommandsTotal = %d, want >= 2", m.CommandsTotal)
	}
	if got := (Metrics{CommandsTotal: 4, HandleNanosTotal: 800}).AvgHandleNanos(); got != 200 {
		t.Fatalf("AvgHandleNanos = %d, want 200", got)
	}
	// 注意：部分 Windows/VM 环境的时钟粒度较粗（单命令可能恰好测到 0ns），
	// 这里不断言耗时非零；AvgHandleNanos 的算术单独测。
}

// TestTransitionChatRejectsIllegal 验证 Chat 层转移表被强制执行：
// 非法转移不改状态、计入指标（与 Turn 的 transitionTurn 对齐）。
func TestTransitionChatRejectsIllegal(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	// 不启动 loop：直接构造一个 Chat 做纯状态转移检查。
	c := newChat(a, "chat_status", Scope{}, StorageMemory, ChatOptions{}, a.mem,
		[]Target{{Agent: "default"}})
	c.status = ChatDeleted

	before := a.Metrics().IllegalTransitionTotal
	if c.transitionChat(ChatBusy) {
		t.Fatal("deleted -> busy accepted, want rejected")
	}
	if c.status != ChatDeleted {
		t.Fatalf("status = %q, want deleted (unchanged)", c.status)
	}
	if got := a.Metrics().IllegalTransitionTotal; got != before+1 {
		t.Fatalf("IllegalTransitionTotal = %d, want %d", got, before+1)
	}

	// 合法转移仍正常工作。
	c.status = ChatIdle
	if !c.transitionChat(ChatBusy) || c.status != ChatBusy {
		t.Fatalf("idle -> busy rejected: %q", c.status)
	}
}
