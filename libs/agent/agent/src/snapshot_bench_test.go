package agent

import (
	"context"
	"testing"
)

// benchmarkChat 构造一个带指定历史规模的 Chat（不启动 loop）。
func benchmarkChat(b *testing.B, messages, turns, steps int) *Chat {
	b.Helper()
	a, err := Init(Config{}, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	c := newChat(a, "chat_bench", Scope{}, StorageMemory, ChatOptions{}, a.mem,
		[]Target{{Agent: "default"}})
	c.messages = make([]Message, messages)
	for i := range c.messages {
		c.messages[i] = Message{ID: "m", Role: RoleUser, Text: "history message"}
	}
	c.turns = make([]TurnState, turns)
	for i := range c.turns {
		st := make([]StepState, steps)
		for j := range st {
			st[j] = StepState{Index: j, Status: StepComplete}
		}
		c.turns[i] = TurnState{TurnID: "t", Status: TurnComplete, Steps: st}
	}
	return c
}

// BenchmarkBuildSnapshotCached 是命令批次内的发布路径：复用未变更 turn 的缓存，
// 消息切片只做 header 共享。
func BenchmarkBuildSnapshotCached(b *testing.B) {
	c := benchmarkChat(b, 5000, 200, 10)
	c.batch = &eventBatch{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = c.buildSnapshotForPublish(uint64(i + 1))
	}
}

// BenchmarkBuildSnapshotFullRebuild 是基线：每命令 clone 全部 turns（旧实现）。
func BenchmarkBuildSnapshotFullRebuild(b *testing.B) {
	c := benchmarkChat(b, 5000, 200, 10)
	c.batch = &eventBatch{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = c.buildSnapshot(uint64(i + 1))
	}
}
