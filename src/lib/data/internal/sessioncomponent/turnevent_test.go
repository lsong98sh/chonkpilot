// turnevent_test.go —— 轮次事件的 L1（P4-2 批次 D）：
// 主键口径 / 写入幂等 / 同 seq 冲突报错 / 单事务批删（只删给定 turn）/ 空集合不动作。
package sessioncomponent

import (
	"encoding/json"
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

func newTurnEventFixture(t *testing.T) (*Component, *store.Memory) {
	t.Helper()
	st := store.NewMemory()
	c, err := New(Options{Store: st, Clock: fixedClock{t: mustTime()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, st
}

// eventKeys 读目录库 turn_events 的全部主键。
func eventKeys(t *testing.T, st *store.Memory) []string {
	t.Helper()
	cat, release, err := st.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	defer release()
	var keys []string
	if err := cat.Table(turnEventTable).ForEach(func(k string, _ store.Record) error {
		keys = append(keys, k)
		return nil
	}); err != nil {
		t.Fatalf("遍历 turn_events: %v", err)
	}
	return keys
}

func TestTurnEventAppend(t *testing.T) {
	c, st := newTurnEventFixture(t)
	payload := json.RawMessage(`{"k":"v"}`)
	if err := c.TurnEventAppend(TurnEventAppendCmd{
		SessionID: "s", TurnID: "t1", Seq: 7, Type: "delta", Payload: payload,
	}); err != nil {
		t.Fatalf("TurnEventAppend: %v", err)
	}
	keys := eventKeys(t, st)
	if len(keys) != 1 || keys[0] != "t1/000000000007" {
		t.Fatalf("主键口径不符：%v", keys)
	}
	cat, release, _ := st.Catalog()
	var rec store.Record
	_, _ = cat.Table(turnEventTable).Get(keys[0], &rec)
	release()
	if sval(rec["type"]) != "delta" || sval(rec["turn_id"]) != "t1" || sval(rec["session_id"]) != "s" {
		t.Fatalf("行字段不符：%v", rec)
	}
	if m, ok := rec["payload"].(map[string]any); !ok || m["k"] != "v" {
		t.Fatalf("payload 应按原始 JSON 落库：%v", rec["payload"])
	}
	// 幂等（同 type）。
	if err := c.TurnEventAppend(TurnEventAppendCmd{TurnID: "t1", Seq: 7, Type: "delta"}); err != nil {
		t.Fatalf("同 type 重放应幂等: %v", err)
	}
	// 冲突（不同 type）。
	if err := c.TurnEventAppend(TurnEventAppendCmd{TurnID: "t1", Seq: 7, Type: "other"}); err == nil {
		t.Fatal("同 seq 不同 type 应报错")
	}
	// 参数校验。
	if err := c.TurnEventAppend(TurnEventAppendCmd{TurnID: "t/1", Seq: 1, Type: "x"}); err == nil {
		t.Fatal("turn_id 含 / 应报错")
	}
	if err := c.TurnEventAppend(TurnEventAppendCmd{TurnID: "t2", Seq: 0, Type: "x"}); err == nil {
		t.Fatal("seq=0 应报错")
	}
}

func TestTurnEventCleanup(t *testing.T) {
	c, st := newTurnEventFixture(t)
	for _, ev := range []struct {
		turn string
		seq  uint64
	}{{"t1", 1}, {"t1", 2}, {"t2", 1}} {
		if err := c.TurnEventAppend(TurnEventAppendCmd{TurnID: ev.turn, Seq: ev.seq, Type: "x"}); err != nil {
			t.Fatalf("append %v: %v", ev, err)
		}
	}
	// 空集合 → 不动作。
	if n, err := c.TurnEventCleanup(TurnEventCleanupCmd{}); err != nil || n != 0 {
		t.Fatalf("空集合应返回 0：%d err=%v", n, err)
	}
	n, err := c.TurnEventCleanup(TurnEventCleanupCmd{OldTurnIDs: map[string]bool{"t1": true}})
	if err != nil || n != 2 {
		t.Fatalf("应删 t1 的两条事件：%d err=%v", n, err)
	}
	keys := eventKeys(t, st)
	if len(keys) != 1 || keys[0] != "t2/000000000001" {
		t.Fatalf("应只保留 t2 的事件：%v", keys)
	}
}
