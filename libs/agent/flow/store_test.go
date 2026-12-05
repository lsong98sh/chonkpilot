package flow_test

import (
	"errors"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

func TestMemoryStoreCheckpointCASAndEvents(t *testing.T) {
	s := flow.NewMemoryStore()
	cp := flow.Checkpoint{FlowID: "f1", Snapshot: flow.Snapshot{FlowID: "f1"}}
	saved, err := s.SaveCheckpoint(cp, 0)
	if err != nil || saved.Revision != 1 {
		t.Fatalf("save = %#v, %v", saved, err)
	}
	if _, err := s.SaveCheckpoint(cp, 0); !errors.Is(err, flow.ErrRevisionConflict) {
		t.Fatalf("stale save err = %v", err)
	}
	saved, err = s.SaveCheckpoint(cp, 1)
	if err != nil || saved.Revision != 2 {
		t.Fatalf("cas save = %#v, %v", saved, err)
	}
	if got, ok, err := s.LoadCheckpoint("f1"); err != nil || !ok || got.Revision != 2 {
		t.Fatalf("load = %#v, %v, %v", got, ok, err)
	}

	cursor, err := s.AppendEvents("f1", []flow.Event{{Type: "a"}, {Type: "b"}}, 0)
	if err != nil || cursor != 2 {
		t.Fatalf("append = %d, %v", cursor, err)
	}
	if _, err := s.AppendEvents("f1", []flow.Event{{Type: "c"}}, 1); !errors.Is(err, flow.ErrRevisionConflict) {
		t.Fatalf("stale append err = %v", err)
	}
	events, err := s.LoadEvents("f1", 1, 10)
	if err != nil || len(events) != 1 || events[0].Event.Type != "b" {
		t.Fatalf("events = %#v, %v", events, err)
	}
}

func TestMemoryStoreCommandDedupe(t *testing.T) {
	s := flow.NewMemoryStore()
	if seen, err := s.SeenCommand("f1", "cmd1"); err != nil || seen {
		t.Fatalf("initial = %v, %v", seen, err)
	}
	if err := s.MarkCommand("f1", "cmd1"); err != nil {
		t.Fatal(err)
	}
	if seen, err := s.SeenCommand("f1", "cmd1"); err != nil || !seen {
		t.Fatalf("after mark = %v, %v", seen, err)
	}
	if err := s.MarkCommand("f1", ""); err == nil {
		t.Fatal("empty command id must fail")
	}
}

func TestMemoryLeasesLifecycleAndFencing(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	leases := flow.NewMemoryLeases(func() time.Time { return now })
	l1, err := leases.Acquire("f1", "owner1", 10*time.Second)
	if err != nil || l1.Epoch == 0 {
		t.Fatalf("acquire = %#v, %v", l1, err)
	}
	if _, err := leases.Acquire("f1", "owner2", time.Second); !errors.Is(err, flow.ErrLeaseHeld) {
		t.Fatalf("held err = %v", err)
	}
	if _, err := leases.Renew("f1", "owner1", l1.Epoch, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	store := flow.NewFencedMemoryStore(leases)
	cp := flow.Checkpoint{FlowID: "f1", Snapshot: flow.Snapshot{FlowID: "f1"}}
	if _, err := store.SaveFenced(cp, 0, l1.Epoch); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	if _, err := store.SaveFenced(cp, 1, l1.Epoch); !errors.Is(err, flow.ErrLeaseLost) {
		t.Fatalf("expired fencing err = %v", err)
	}
	l2, err := leases.Acquire("f1", "owner2", 10*time.Second)
	if err != nil || l2.Epoch <= l1.Epoch {
		t.Fatalf("steal = %#v, %v", l2, err)
	}
	if _, err := store.SaveFenced(cp, 1, l2.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := leases.Release("f1", "owner1", l1.Epoch); !errors.Is(err, flow.ErrLeaseLost) {
		t.Fatalf("release old err = %v", err)
	}
	if err := leases.Release("f1", "owner2", l2.Epoch); err != nil {
		t.Fatal(err)
	}
}
