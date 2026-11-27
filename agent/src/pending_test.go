package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// ── P2-A：快照 schema 版本 + pending writes 投影 ─────────────────────

// newPendingTestChat 构造一个不启动 loop 的 Chat（白盒注入状态用）。store 可用
// 于验证快照/投影的持久化与深拷贝隔离。
func newPendingTestChat(t *testing.T) (*Chat, *MemoryStore, Scope) {
	t.Helper()
	store := NewMemoryStore()
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	scope := Scope{Tenant: "t", Project: "p"}
	c := newChat(a, "chat_pending", scope, StorageExternal,
		ChatOptions{Scope: scope, Storage: StorageExternal}, store,
		[]Target{{Agent: "default", Role: "default"}})
	return c, store, scope
}

// seedPendingChatState 注入一组混合状态：waiting 工具 + running 任务 + pending ask
// （各应投影），外加 settled/cancelled 工具、done 任务、answered ask（都应消失）。
func seedPendingChatState(c *Chat) {
	c.turns = []TurnState{{
		TurnID:      "turn_1",
		Participant: "p1",
		Status:      TurnAwaitingTool,
		Step:        2,
		Inflight: []ToolCallState{
			{
				CallID: "call_wait", Phase: ToolWaiting, Interruptible: true,
				Wait:       WaitSpec{Kind: WaitTask, Ref: "task_1"},
				CancelMode: CancelCooperativeMode, Reason: "task_pending",
			},
			{CallID: "call_settled", Phase: ToolSettled, Outcome: ToolDone},
			{CallID: "call_cancelled", Phase: ToolSettled, Outcome: ToolCancelled},
		},
	}}
	c.active = 0
	c.tasks = map[string]TaskState{
		"task_1":    {ID: "task_1", CallID: "call_wait", TurnID: "turn_1", Status: TaskRunning},
		"task_done": {ID: "task_done", TurnID: "turn_1", Status: TaskDone},
	}
	c.asks = map[string]AskState{
		"ask_1": {
			ID: "ask_1", TurnID: "turn_1", CallID: "call_wait", Question: "continue?",
			Status: AskPending, Expires: time.Unix(4000, 0).UTC(),
		},
		"ask_answered": {
			ID: "ask_answered", TurnID: "turn_1", Question: "done?",
			Status: AskAnswered, Answer: "yes",
		},
	}
	c.publishSnapshot(3)
}

func TestSnapshotPendingProjection(t *testing.T) {
	c, _, _ := newPendingTestChat(t)
	seedPendingChatState(c)

	snap := c.Snapshot()
	if len(snap.Pending) != 3 {
		t.Fatalf("Pending = %+v, want 3 items", snap.Pending)
	}

	// 固定排序：Kind 再 ID。ask < task < tool_wait。
	wantIDs := []string{"pw_ask_ask_1", "pw_task_task_1", "pw_tool_call_wait"}
	wantKinds := []PendingKind{PendingAsk, PendingTask, PendingToolWait}
	wantRefs := []string{"ask_1", "task_1", "call_wait"}
	for i := range wantIDs {
		p := snap.Pending[i]
		if p.ID != wantIDs[i] || p.Kind != wantKinds[i] || p.Ref != wantRefs[i] {
			t.Fatalf("pending[%d] = %+v, want id=%q kind=%q ref=%q", i, p, wantIDs[i], wantKinds[i], wantRefs[i])
		}
		if p.ChatID != c.ID() {
			t.Fatalf("pending[%d].ChatID = %q, want %q", i, p.ChatID, c.ID())
		}
		if p.TurnID != "turn_1" {
			t.Fatalf("pending[%d].TurnID = %q, want turn_1", i, p.TurnID)
		}
	}
	if got := snap.Pending[2].Step; got != 2 {
		t.Fatalf("tool pending Step = %d, want turn step 2", got)
	}

	// tool_wait 载荷：call_id / phase / wait / reason。
	var toolPayload pendingToolPayload
	if err := json.Unmarshal(snap.Pending[2].Payload, &toolPayload); err != nil {
		t.Fatalf("tool payload unmarshal: %v (%s)", err, snap.Pending[2].Payload)
	}
	if toolPayload.CallID != "call_wait" || toolPayload.Phase != ToolWaiting ||
		toolPayload.Wait.Kind != WaitTask || toolPayload.Wait.Ref != "task_1" ||
		toolPayload.Reason != "task_pending" {
		t.Fatalf("tool payload = %+v", toolPayload)
	}

	// task 载荷是 task 的状态 JSON。
	var taskPayload TaskState
	if err := json.Unmarshal(snap.Pending[1].Payload, &taskPayload); err != nil {
		t.Fatalf("task payload unmarshal: %v (%s)", err, snap.Pending[1].Payload)
	}
	if taskPayload.ID != "task_1" || taskPayload.Status != TaskRunning || taskPayload.CallID != "call_wait" {
		t.Fatalf("task payload = %+v", taskPayload)
	}

	// ask 载荷是最小 JSON：id / question / expires / call_id。
	var askPayload pendingAskPayload
	if err := json.Unmarshal(snap.Pending[0].Payload, &askPayload); err != nil {
		t.Fatalf("ask payload unmarshal: %v (%s)", err, snap.Pending[0].Payload)
	}
	if askPayload.ID != "ask_1" || askPayload.Question != "continue?" || askPayload.CallID != "call_wait" {
		t.Fatalf("ask payload = %+v", askPayload)
	}
	if !askPayload.Expires.Equal(time.Unix(4000, 0).UTC()) {
		t.Fatalf("ask payload expires = %v", askPayload.Expires)
	}

	// 已 settle / cancelled 工具、done 任务、answered ask 不得出现。
	for _, p := range snap.Pending {
		switch p.Ref {
		case "call_settled", "call_cancelled", "task_done", "ask_answered":
			t.Fatalf("terminal state leaked into Pending: %+v", p)
		}
	}

	// 同状态下重复 buildSnapshot 的 Pending 必须逐字节一致（map 迭代顺序无关）。
	first, err := json.Marshal(snap.Pending)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		got, err := json.Marshal(c.buildSnapshot(3).Pending)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(first) {
			t.Fatalf("iteration %d Pending bytes differ:\n got %s\nwant %s", i, got, first)
		}
	}
}

func TestSnapshotPendingClears(t *testing.T) {
	c, _, _ := newPendingTestChat(t)
	seedPendingChatState(c)
	if got := len(c.Snapshot().Pending); got != 3 {
		t.Fatalf("seed Pending = %d, want 3", got)
	}

	// 推进到终态：工具 settled(done)、任务 done、ask answered。
	c.turns[0].Inflight[0].Phase = ToolSettled
	c.turns[0].Inflight[0].Outcome = ToolDone
	c.turns[0].Inflight[0].Wait = WaitSpec{}
	c.tasks["task_1"] = TaskState{ID: "task_1", CallID: "call_wait", TurnID: "turn_1", Status: TaskDone}
	c.asks["ask_1"] = AskState{ID: "ask_1", TurnID: "turn_1", CallID: "call_wait", Question: "continue?", Status: AskAnswered, Answer: "yes"}
	c.publishSnapshot(4)

	snap := c.Snapshot()
	if len(snap.Pending) != 0 {
		t.Fatalf("Pending after terminal states = %+v, want empty", snap.Pending)
	}
	// omitempty：JSON 里不应出现 pending 键。
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if containsJSONKey(b, "pending") {
		t.Fatalf("empty Pending should be omitted from JSON: %s", b)
	}

	// 恢复为 running/pending 后重新投影（投影纯派生，不保留历史）。
	c.turns[0].Inflight[0].Phase = ToolRunning
	c.turns[0].Inflight[0].Outcome = ""
	c.tasks["task_1"] = TaskState{ID: "task_1", CallID: "call_wait", TurnID: "turn_1", Status: TaskPending}
	c.asks["ask_1"] = AskState{ID: "ask_1", TurnID: "turn_1", Question: "continue?", Status: AskPending}
	again := c.buildSnapshot(5)
	if len(again.Pending) != 3 {
		t.Fatalf("re-derived Pending = %+v, want 3", again.Pending)
	}
}

func TestSnapshotPendingCloneIsolation(t *testing.T) {
	c, store, scope := newPendingTestChat(t)
	seedPendingChatState(c)

	orig := c.buildSnapshot(7)
	if len(orig.Pending) != 3 {
		t.Fatalf("Pending = %d, want 3", len(orig.Pending))
	}
	wantToolID := orig.Pending[2].ID
	wantToolPayload := string(orig.Pending[2].Payload)

	// 1) cloneSnapshot 深拷贝 Pending 与 Payload：改副本不影响原快照。
	cloned := cloneSnapshot(orig)
	cloned.Pending[0].ID = "mutated"
	cloned.Pending[2].Payload[0] = 'X'
	if orig.Pending[0].ID != "pw_ask_ask_1" || orig.Pending[2].ID != wantToolID {
		t.Fatalf("cloneSnapshot shared Pending slice: %+v", orig.Pending)
	}
	if string(orig.Pending[2].Payload) != wantToolPayload {
		t.Fatalf("cloneSnapshot shared Pending payload: %s", orig.Pending[2].Payload)
	}

	// 2) SaveSnapshot 后修改入参不影响 Store。
	if err := store.Tx(context.Background(), scope, c.ID(), func(tx Tx) error {
		return tx.SaveSnapshot(orig)
	}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	orig.Pending[2].Payload[0] = 'Y'
	orig.Pending[0].ID = "mutated-input"

	// 3) 改 LoadChat 返回的快照不影响 Store / 下一次加载。
	lc := msTestLoad(t, store, scope, c.ID())
	if lc.Snapshot == nil || len(lc.Snapshot.Pending) != 3 {
		t.Fatalf("loaded Pending = %+v", lc.Snapshot)
	}
	lc.Snapshot.Pending[0].ID = "mutated-load"
	lc.Snapshot.Pending[2].Payload[0] = 'Z'
	reloaded := msTestLoad(t, store, scope, c.ID())
	if reloaded.Snapshot.Pending[0].ID != "pw_ask_ask_1" {
		t.Fatalf("store Pending mutated through LoadChat: %+v", reloaded.Snapshot.Pending)
	}
	if got := string(reloaded.Snapshot.Pending[2].Payload); got != wantToolPayload {
		t.Fatalf("store Pending payload mutated through LoadChat: %s", got)
	}

	// 4) 修改 Chat.Snapshot() 返回的副本不影响下一次 Snapshot()。
	got := c.Snapshot()
	got.Pending[2].Payload[0] = 'Q'
	got.Pending[2].ID = "mutated-snapshot"
	next := c.Snapshot()
	if next.Pending[2].ID != wantToolID || string(next.Pending[2].Payload) != wantToolPayload {
		t.Fatalf("Chat.Snapshot aliases internal snapshot: %+v", next.Pending[2])
	}
}

func TestSnapshotSchemaVersion(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Tenant: "t"}
	st := NewMemoryStore()

	// 0 值归一为当前版本。
	if err := st.Tx(ctx, scope, "chat_v", func(tx Tx) error {
		return tx.SaveSnapshot(Snapshot{
			ChatID:   "chat_v",
			Revision: 1,
			Chat:     ChatState{ChatID: "chat_v", Status: ChatIdle},
		})
	}); err != nil {
		t.Fatalf("SaveSnapshot v0: %v", err)
	}
	lc := msTestLoad(t, st, scope, "chat_v")
	if lc.SchemaVersion != SnapshotSchemaVersion {
		t.Fatalf("LoadedChat.SchemaVersion = %d, want %d", lc.SchemaVersion, SnapshotSchemaVersion)
	}
	if lc.Snapshot == nil || lc.Snapshot.SchemaVersion != SnapshotSchemaVersion {
		t.Fatalf("Snapshot.SchemaVersion = %+v, want %d", lc.Snapshot, SnapshotSchemaVersion)
	}

	// 显式当前版本可写。
	if err := st.Tx(ctx, scope, "chat_v", func(tx Tx) error {
		return tx.SaveSnapshot(Snapshot{
			ChatID:        "chat_v",
			SchemaVersion: SnapshotSchemaVersion,
			Revision:      2,
			Chat:          ChatState{ChatID: "chat_v", Status: ChatBusy},
		})
	}); err != nil {
		t.Fatalf("SaveSnapshot current version: %v", err)
	}

	// 高版本拒绝，且事务不提交（revision/status/snapshot 均保持）。
	high := SnapshotSchemaVersion + 1
	if err := st.Tx(ctx, scope, "chat_v", func(tx Tx) error {
		if err := tx.SaveSnapshot(Snapshot{
			ChatID:        "chat_v",
			SchemaVersion: high,
			Revision:      9,
			Chat:          ChatState{ChatID: "chat_v", Status: ChatIdle},
		}); !errors.Is(err, ErrSchemaUnsupported) {
			t.Fatalf("SaveSnapshot v%d = %v, want ErrSchemaUnsupported", high, err)
		}
		return nil // 吞掉错误也不得提交（粘性 abort）
	}); !errors.Is(err, ErrSchemaUnsupported) {
		t.Fatalf("Tx high schema = %v, want ErrSchemaUnsupported", err)
	}
	lc = msTestLoad(t, st, scope, "chat_v")
	if lc.Revision != 2 || lc.Status != ChatBusy {
		t.Fatalf("after rejected snapshot revision=%d status=%q, want 2/busy", lc.Revision, lc.Status)
	}
	if lc.Snapshot == nil || lc.Snapshot.Revision != 2 || lc.Snapshot.Chat.Status != ChatBusy {
		t.Fatalf("snapshot overwritten by unsupported version: %+v", lc.Snapshot)
	}

	// 无快照的 chat 也带当前版本。
	st2 := NewMemoryStore()
	if err := st2.Tx(ctx, scope, "chat_no_snapshot", func(Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	lc2 := msTestLoad(t, st2, scope, "chat_no_snapshot")
	if lc2.SchemaVersion != SnapshotSchemaVersion || lc2.Snapshot != nil {
		t.Fatalf("no-snapshot LoadedChat = %+v", lc2)
	}

	// 新建 Chat 的初始快照写当前版本。
	c, _, _ := newPendingTestChat(t)
	if got := c.Snapshot().SchemaVersion; got != SnapshotSchemaVersion {
		t.Fatalf("new Chat snapshot SchemaVersion = %d, want %d", got, SnapshotSchemaVersion)
	}
}

func TestResumeRebuildsPendingProjection(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p"}
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())

	c := newChat(a, "chat_resume_pending", scope, StorageExternal,
		ChatOptions{Scope: scope, Storage: StorageExternal}, store,
		[]Target{{Agent: "default"}})
	c.status = ChatBusy
	c.turns = []TurnState{{
		TurnID:      "turn_1",
		Participant: "p1",
		Status:      TurnAwaitingTool,
		Step:        1,
		Inflight: []ToolCallState{{
			CallID: "call_wait", Phase: ToolWaiting, Interruptible: true,
			Wait:       WaitSpec{Kind: WaitTask, Ref: "task_1"},
			CancelMode: CancelCooperativeMode,
		}},
	}}
	c.active = 0

	// 像 emit 一样落库：事件 + 当前快照（带 pending 投影）。
	snap := c.buildSnapshot(1)
	if err := store.Tx(ctx, scope, c.ID(), func(tx Tx) error {
		if err := tx.AppendEvents(StoredEvent{Seq: 1, Type: EventChatCreated}); err != nil {
			return err
		}
		return tx.SaveSnapshot(snap)
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}

	// 持久化的快照本身带投影。
	lc := msTestLoad(t, store, scope, c.ID())
	if lc.Snapshot == nil || len(lc.Snapshot.Pending) != 1 {
		t.Fatalf("stored Pending = %+v, want 1", lc.Snapshot)
	}
	if p := lc.Snapshot.Pending[0]; p.ID != "pw_tool_call_wait" || p.Kind != PendingToolWait || p.Ref != "call_wait" {
		t.Fatalf("stored pending item = %+v", p)
	}

	// restore 后（对账前）重新 buildSnapshot 必须投影出同样的 pending。
	a2, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	restored := newChat(a2, c.ID(), scope, StorageExternal,
		ChatOptions{Scope: scope}, nil, []Target{{Agent: "default"}})
	restored.restore(lc.Snapshot)
	rebuilt := restored.buildSnapshot(lc.Revision)
	if len(rebuilt.Pending) != 1 {
		t.Fatalf("rebuilt Pending = %+v, want 1", rebuilt.Pending)
	}
	if p := rebuilt.Pending[0]; p.ID != "pw_tool_call_wait" || p.Kind != PendingToolWait || p.Ref != "call_wait" {
		t.Fatalf("rebuilt pending item = %+v", p)
	}

	// Resume 的对账把悬空调用 settle，Pending 随之消失。
	resumed, err := a.ResumeChat(ctx, c.ID(), WithScope(scope))
	if err != nil {
		t.Fatalf("ResumeChat: %v", err)
	}
	got := resumed.Snapshot()
	if len(got.Pending) != 0 {
		t.Fatalf("Pending after resume reconcile = %+v, want empty", got.Pending)
	}
	if len(got.Turns) != 1 || got.Turns[0].Status != TurnInterrupted {
		t.Fatalf("resumed turns = %+v", got.Turns)
	}
	if len(got.Turns[0].Inflight) != 1 || got.Turns[0].Inflight[0].Phase != ToolSettled {
		t.Fatalf("resumed inflight = %+v", got.Turns[0].Inflight)
	}
}

func containsJSONKey(b []byte, key string) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return false
	}
	_, ok := m[key]
	return ok
}
