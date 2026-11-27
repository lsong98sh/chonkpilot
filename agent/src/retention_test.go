package agent

// G2（M-P2.2）事件保留 / 压缩验收：
//   - 显式 PruneEvents(uptoSeq) 只裁事件，revision/快照不变、Seq 不回退；
//   - MemoryStore 的自动保留（WithEventRetention）只留最近 N 条，且不裁新事件；
//   - prune 后 resume/fork 仍只依赖快照锚点（事件日志可为空）；
//   - uptoSeq 超过 revision 的行为固定为"截到 revision"（不报错）。

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// retainSeedEvents 写入 n 条事件；每条事件与快照同事务（镜像生产路径 Chat.emit：
// AppendEvents 后立即 SaveSnapshot）。revision/seq 从 1 连续。
func retainSeedEvents(t *testing.T, st *MemoryStore, scope Scope, chatID string, n int) {
	t.Helper()
	ctx := context.Background()
	for i := 1; i <= n; i++ {
		want := uint64(i)
		if err := st.Tx(ctx, scope, chatID, func(tx Tx) error {
			if got := tx.Revision(); got != want-1 {
				t.Fatalf("seed revision = %d, want %d", got, want-1)
			}
			if err := tx.AppendEvents(StoredEvent{Seq: want, Type: EventMessage}); err != nil {
				return err
			}
			return tx.SaveSnapshot(Snapshot{
				ChatID: chatID, Revision: want,
				Chat: ChatState{ChatID: chatID, Status: ChatIdle},
			})
		}); err != nil {
			t.Fatalf("seed event %d: %v", i, err)
		}
	}
}

// retainWantSeq 断言事件 Seq 严格升序、连续，且覆盖 [from, to]（from<=to）。
// from=0 表示允许空日志。
func retainWantSeq(t *testing.T, events []StoredEvent, from, to uint64) {
	t.Helper()
	if from == 0 && to == 0 {
		if len(events) != 0 {
			t.Fatalf("events = %d, want 0: %+v", len(events), events)
		}
		return
	}
	want := int(to-from) + 1
	if len(events) != want {
		t.Fatalf("events = %d, want %d (seq %d..%d)", len(events), want, from, to)
	}
	for i, ev := range events {
		if got := uint64(i) + from; ev.Seq != got {
			t.Fatalf("event[%d].Seq = %d, want %d", i, ev.Seq, got)
		}
	}
	if events[0].Seq != from || events[len(events)-1].Seq != to {
		t.Fatalf("events window = %d..%d, want %d..%d",
			events[0].Seq, events[len(events)-1].Seq, from, to)
	}
}

func TestMemoryStorePruneEventsKeepsRevisionAndSnapshot(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "g2", Project: "prune"}
	st := NewMemoryStore()
	retainSeedEvents(t, st, scope, "chat-1", 10)

	removed, err := st.PruneEvents(ctx, scope, "chat-1", 5)
	if err != nil {
		t.Fatalf("PruneEvents(5): %v", err)
	}
	if removed != 5 {
		t.Fatalf("PruneEvents(5) removed = %d, want 5", removed)
	}

	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 10 {
		t.Fatalf("Revision after prune = %d, want 10 (never rewinds)", lc.Revision)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 10 {
		t.Fatalf("snapshot anchor lost/changed by prune: %+v", lc.Snapshot)
	}
	if lc.Snapshot.Chat.Status != ChatIdle || lc.Status != ChatIdle {
		t.Fatalf("status changed by prune: %q / %q", lc.Status, lc.Snapshot.Chat.Status)
	}
	retainWantSeq(t, lc.Events, 6, 10)

	// 幂等：重复 prune 同一 uptoSeq 不再删除。
	removed, err = st.PruneEvents(ctx, scope, "chat-1", 5)
	if err != nil {
		t.Fatalf("second PruneEvents(5): %v", err)
	}
	if removed != 0 {
		t.Fatalf("second PruneEvents(5) removed = %d, want 0", removed)
	}
	// upto=0 也是 no-op。
	if removed, err = st.PruneEvents(ctx, scope, "chat-1", 0); err != nil || removed != 0 {
		t.Fatalf("PruneEvents(0) = %d, %v; want 0, nil", removed, err)
	}

	// 新事件仍从 revision+1 开始，不被重编号；已有窗口保留。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if got := tx.Revision(); got != 10 {
			t.Fatalf("Tx.Revision after prune = %d, want 10", got)
		}
		if err := tx.AppendEvents(
			StoredEvent{Seq: 11, Type: EventChatIdle},
			StoredEvent{Seq: 12, Type: EventChatIdle},
		); err != nil {
			return err
		}
		return tx.SaveSnapshot(Snapshot{
			ChatID: "chat-1", Revision: 12,
			Chat: ChatState{ChatID: "chat-1", Status: ChatIdle},
		})
	}); err != nil {
		t.Fatalf("append after prune: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 12 {
		t.Fatalf("Revision after append = %d, want 12", lc.Revision)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 12 {
		t.Fatalf("snapshot after append = %+v", lc.Snapshot)
	}
	retainWantSeq(t, lc.Events, 6, 12)
}

func TestMemoryStoreEventRetentionOption(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "g2", Project: "retention"}

	st := NewMemoryStore(WithEventRetention(3))
	retainSeedEvents(t, st, scope, "chat-1", 10)
	lc := msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 10 {
		t.Fatalf("Revision = %d, want 10", lc.Revision)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 10 {
		t.Fatalf("snapshot = %+v, want revision 10", lc.Snapshot)
	}
	retainWantSeq(t, lc.Events, 8, 10)

	// 继续追加：保留窗口滑动，本事务新事件一定留下。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		if err := tx.AppendEvents(StoredEvent{Seq: 11, Type: EventMessage}); err != nil {
			return err
		}
		return tx.SaveSnapshot(Snapshot{
			ChatID: "chat-1", Revision: 11,
			Chat: ChatState{ChatID: "chat-1", Status: ChatIdle},
		})
	}); err != nil {
		t.Fatalf("append with retention: %v", err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if lc.Revision != 11 {
		t.Fatalf("Revision after append = %d, want 11", lc.Revision)
	}
	retainWantSeq(t, lc.Events, 9, 11)

	// 无选项 / n<=0 = 无限保留（历史行为不变）。
	for _, name := range []string{"default", "zero"} {
		var st2 *MemoryStore
		if name == "default" {
			st2 = NewMemoryStore()
		} else {
			st2 = NewMemoryStore(WithEventRetention(0))
		}
		retainSeedEvents(t, st2, scope, "chat-1", 10)
		got := msTestLoad(t, st2, scope, "chat-1")
		retainWantSeq(t, got.Events, 1, 10)
	}

	// 自动保留不越过快照锚点：prune 到 revision（清空）后仍能继续。
	if removed, err := st.PruneEvents(ctx, scope, "chat-1", lc.Revision); err != nil || removed != 3 {
		t.Fatalf("PruneEvents(revision) = %d, %v; want 3, nil", removed, err)
	}
	lc = msTestLoad(t, st, scope, "chat-1")
	if len(lc.Events) != 0 || lc.Revision != 11 || lc.Snapshot == nil || lc.Snapshot.Revision != 11 {
		t.Fatalf("after prune-to-revision: events=%d rev=%d snap=%+v", len(lc.Events), lc.Revision, lc.Snapshot)
	}
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(StoredEvent{Seq: 12, Type: EventMessage})
	}); err != nil {
		t.Fatalf("append after prune-to-revision: %v", err)
	}
	retainWantSeq(t, msTestLoad(t, st, scope, "chat-1").Events, 12, 12)
}

// TestPruneEventsThenResumeAndFork：自动保留 + 显式 prune 到底后，Shutdown 再
// ResumeChat / ForkChat 仍从快照恢复（事件日志可为空），新事件从 revision+1 起。
func TestPruneEventsThenResumeAndFork(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "g2", Project: "resume-fork"}
	st := NewMemoryStore(WithEventRetention(4))

	a, err := Init(Config{Store: st, Runner: &confEchoRunner{}}, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Scope: scope, Storage: StorageExternal})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}
	chatID := c.ID()
	for i := 1; i <= 2; i++ {
		if r, err := c.Send(Text(fmt.Sprintf("turn-%d", i))); err != nil || !r.Accepted {
			t.Fatalf("send %d: %+v %v", i, r, err)
		}
		waitFor(t, confTimeout, func() bool {
			s := c.State()
			return s.Turns == i && s.Idle
		})
	}

	pre := msTestLoad(t, st, scope, chatID)
	if pre.Snapshot == nil || pre.Revision == 0 {
		t.Fatalf("missing snapshot/revision: %+v", pre)
	}
	if len(pre.Events) != 4 {
		t.Fatalf("retained events = %d, want 4 (auto retention)", len(pre.Events))
	}
	preRevision := pre.Revision
	preSnap := confCanonical(*pre.Snapshot)

	// 显式 prune 到底：只留快照锚点。
	removed, err := st.PruneEvents(ctx, scope, chatID, preRevision)
	if err != nil {
		t.Fatalf("PruneEvents: %v", err)
	}
	if removed != len(pre.Events) {
		t.Fatalf("removed = %d, want %d", removed, len(pre.Events))
	}
	pruned := msTestLoad(t, st, scope, chatID)
	if len(pruned.Events) != 0 {
		t.Fatalf("events after prune-to-revision = %d, want 0", len(pruned.Events))
	}
	if pruned.Revision != preRevision || pruned.Snapshot == nil || pruned.Snapshot.Revision != preRevision {
		t.Fatalf("prune changed revision/anchors: rev=%d snap=%+v", pruned.Revision, pruned.Snapshot)
	}
	if got := confCanonical(*pruned.Snapshot); got != preSnap {
		t.Fatalf("prune changed snapshot:\n got %s\nwant %s", got, preSnap)
	}

	if err := a.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	// 同一 Store 新 Agent：resume 只依赖快照。
	a2, err := Init(Config{Store: st, Runner: &confEchoRunner{}}, nil)
	if err != nil {
		t.Fatalf("init resumed agent: %v", err)
	}
	defer func() {
		_ = a2.Shutdown(ctx)
	}()
	c2, err := a2.ResumeChat(ctx, chatID, WithScope(scope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	restored := c2.Snapshot()
	if len(restored.Messages) != 4 || len(restored.Turns) != 2 {
		t.Fatalf("restored messages/turns = %d/%d, want 4/2", len(restored.Messages), len(restored.Turns))
	}
	for _, turn := range restored.Turns {
		if turn.Status != TurnComplete {
			t.Fatalf("restored turn = %+v, want complete", turn)
		}
	}
	if restored.Revision < preRevision {
		t.Fatalf("resume rewound revision: %d -> %d", preRevision, restored.Revision)
	}

	// Fork 也只依赖快照。
	forked, err := a2.ForkChat(ctx, chatID, ForkPoint{TurnID: restored.Turns[0].TurnID, MessageIndex: 2})
	if err != nil {
		t.Fatalf("ForkChat: %v", err)
	}
	fs := forked.Snapshot()
	if len(fs.Messages) != 2 || len(fs.Turns) != 1 {
		t.Fatalf("fork messages/turns = %d/%d, want 2/1", len(fs.Messages), len(fs.Turns))
	}
	lcFork := msTestLoad(t, st, scope, forked.ID())
	if len(lcFork.Events) == 0 || lcFork.Events[0].Seq != 1 || lcFork.Events[0].Type != EventChatForked {
		t.Fatalf("fork event log = %+v, want chat_forked seq 1", lcFork.Events)
	}

	// 原 chat 继续：新事件从 revision+1 起，窗口保持在 N 条。
	if r, err := c2.Send(Text("after-prune")); err != nil || !r.Accepted {
		t.Fatalf("send after prune: %+v %v", r, err)
	}
	waitFor(t, confTimeout, func() bool {
		s := c2.State()
		return s.Turns == 3 && s.Idle
	})
	post := msTestLoad(t, st, scope, chatID)
	if post.Revision <= restored.Revision {
		t.Fatalf("new events did not advance revision: %d -> %d", restored.Revision, post.Revision)
	}
	if len(post.Events) == 0 || len(post.Events) > 4 {
		t.Fatalf("retained events = %d, want 1..4", len(post.Events))
	}
	if last := post.Events[len(post.Events)-1].Seq; last != post.Revision {
		t.Fatalf("last retained seq = %d, want revision %d", last, post.Revision)
	}
	if got := c2.Snapshot().Messages; len(got) != 6 {
		t.Fatalf("messages after post-prune turn = %d, want 6", len(got))
	}
}

// TestPruneUptoBeyondRevision 固定越界语义：截到 revision（不报错），事件可为空。
func TestPruneUptoBeyondRevision(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "g2", Project: "beyond"}
	st := NewMemoryStore()
	retainSeedEvents(t, st, scope, "chat-1", 10)

	removed, err := st.PruneEvents(ctx, scope, "chat-1", 99)
	if err != nil {
		t.Fatalf("PruneEvents(99): %v", err)
	}
	if removed != 10 {
		t.Fatalf("removed = %d, want 10 (clamped to revision)", removed)
	}
	lc := msTestLoad(t, st, scope, "chat-1")
	if len(lc.Events) != 0 {
		t.Fatalf("events = %d, want 0", len(lc.Events))
	}
	if lc.Revision != 10 || lc.Snapshot == nil || lc.Snapshot.Revision != 10 {
		t.Fatalf("revision/snapshot changed: rev=%d snap=%+v", lc.Revision, lc.Snapshot)
	}

	// 空日志 + 快照锚点仍可续写（seq = revision+1）。
	if err := st.Tx(ctx, scope, "chat-1", func(tx Tx) error {
		return tx.AppendEvents(StoredEvent{Seq: 11, Type: EventMessage})
	}); err != nil {
		t.Fatalf("append after prune-to-empty: %v", err)
	}
	retainWantSeq(t, msTestLoad(t, st, scope, "chat-1").Events, 11, 11)

	// chat 不存在 → ErrStoreNotFound（与 LoadChat 一致）。
	if removed, err := st.PruneEvents(ctx, scope, "chat-missing", 5); !errors.Is(err, ErrStoreNotFound) || removed != 0 {
		t.Fatalf("PruneEvents(missing) = %d, %v; want 0, ErrStoreNotFound", removed, err)
	}
}
