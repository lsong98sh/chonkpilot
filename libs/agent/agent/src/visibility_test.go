package agent

import (
	"context"
	"testing"
	"time"
)

// TestTerminalEventImpliesPersistedSnapshot 锁定命令级可见性契约：
// 订阅者收到 turn_completed 时，
//   - Chat.Snapshot() 必须已是终态（服务端消费者在终态事件上直接读快照）；
//   - Store 中已持久化到同一 revision（"可见即已落盘"，resume 不会读到旧快照）。
//
// 该契约由 commitBatch 的"先落库、再发布快照、最后投递事件"顺序保证。
func TestTerminalEventImpliesPersistedSnapshot(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "hi"}}})

	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	if r, err := c.Send(Text("hello")); err != nil || !r.Accepted {
		t.Fatalf("send = %+v, %v", r, err)
	}

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-sub.C:
			if !ok {
				t.Fatal("subscription closed before terminal event")
			}
			if ev.Type != EventTurnCompleted {
				continue
			}
			snap := c.Snapshot()
			if len(snap.Turns) != 1 || snap.Turns[0].Status != TurnComplete {
				t.Fatalf("snapshot not terminal when %s delivered: %+v", ev.Type, snap.Turns)
			}
			loaded, err := store.LoadChat(context.Background(), scope, c.ID())
			if err != nil {
				t.Fatalf("LoadChat: %v", err)
			}
			if loaded.Snapshot == nil {
				t.Fatal("store has no snapshot")
			}
			if loaded.Snapshot.Revision != snap.Revision {
				t.Fatalf("store revision = %d, snapshot = %d (visible before persisted)",
					loaded.Snapshot.Revision, snap.Revision)
			}
			return
		case <-deadline:
			t.Fatal("turn_completed not delivered within 3s")
		}
	}
}
