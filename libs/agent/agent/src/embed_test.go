// 宿主嵌入支持：ChatOptions.History 注入既有上下文（不开轮、不发 message_committed），
// 以及截断/无续写额度的终态映射（TurnIncomplete，而非 TurnError）。
package agent

import (
	"context"
	"testing"
	"time"
)

func TestChatHistorySeed(t *testing.T) {
	scope := Scope{Tenant: "embed", Project: "history"}
	store := NewMemoryStore()
	runner := NewRecordingRunner(TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "new reply"}}})
	a, err := Init(Config{Store: store, Runner: runner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	history := []Message{
		{ID: "h1", Role: RoleUser, Text: "old question", CreatedAt: time.Unix(1, 0)},
		{ID: "h2", Role: RoleAssistant, Text: "old reply", CreatedAt: time.Unix(2, 0)},
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{
		Scope: scope, Storage: StorageExternal, History: history,
	})
	if err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	snap := c.Snapshot()
	if len(snap.Messages) != 2 || snap.Messages[0].Text != "old question" || snap.Messages[1].Text != "old reply" {
		t.Fatalf("seeded snapshot = %+v", snap.Messages)
	}
	if len(snap.Turns) != 0 || !snap.Idle {
		t.Fatalf("history must not start a turn: turns=%d idle=%v", len(snap.Turns), snap.Idle)
	}

	if _, err := c.Send(Text("new question")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return c.State().Idle && c.State().Turns == 1 })

	calls := runner.Calls()
	if len(calls) != 1 {
		t.Fatalf("runner calls = %d", len(calls))
	}
	if len(calls[0].Messages) != 3 ||
		calls[0].Messages[0].Text != "old question" ||
		calls[0].Messages[1].Text != "old reply" ||
		calls[0].Messages[2].Text != "new question" {
		t.Fatalf("request messages = %+v", calls[0].Messages)
	}

	// 注入历史不得产生 message_committed（它不是本轮新消息）。
	var committed []string
	for {
		select {
		case ev := <-sub.C:
			if ev.Type == EventMessage {
				if m, ok := ev.Data.(Message); ok {
					committed = append(committed, m.Text)
				}
			}
			continue
		default:
		}
		break
	}
	for _, text := range committed {
		if text == "old question" || text == "old reply" {
			t.Fatalf("history re-committed: %v", committed)
		}
	}

	// 快照持久化包含注入历史（resume/投影一致）。
	lc, err := store.LoadChat(context.Background(), scope, c.ID())
	if err != nil {
		t.Fatal(err)
	}
	if lc.Snapshot == nil || len(lc.Snapshot.Messages) != 4 {
		t.Fatalf("persisted snapshot messages = %+v", lc.Snapshot)
	}
	if lc.Snapshot.Messages[0].Text != "old question" {
		t.Fatalf("persisted history head = %+v", lc.Snapshot.Messages[0])
	}
}
