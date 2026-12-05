package flow_test

import (
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

func TestRuntimeLoadResumes(t *testing.T) {
	def := newDef("runtime-load",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 0, nil, fe("c")),
		completeNode("c"),
	)
	store := flow.NewMemoryStore()
	rt1, err := flow.NewRuntime(flow.NewHost(), store, nil, "owner1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	id, err := rt1.Start(def, nil, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt1.Run(id); err != nil {
		t.Fatal(err)
	}
	cp, ok, err := store.LoadCheckpoint(id)
	if err != nil || !ok || cp.Revision == 0 {
		t.Fatalf("checkpoint = %#v %v %v", cp, ok, err)
	}

	rt2, err := flow.NewRuntime(flow.NewHost(), store, nil, "owner2", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt2.Load(id, def, nil); err != nil {
		t.Fatal(err)
	}
	if err := rt2.Deliver(id, "cmd-1", flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "resumed"}); err != nil {
		t.Fatal(err)
	}
	if err := rt2.Run(id); err != nil {
		t.Fatal(err)
	}
	res, ok := rt2.Result(id)
	if !ok || res.Output != "resumed" {
		t.Fatalf("result = %#v %v", res, ok)
	}
	cp2, ok, err := store.LoadCheckpoint(id)
	if err != nil || !ok || cp2.Revision <= cp.Revision {
		t.Fatalf("checkpoint after load = %#v %v %v", cp2, ok, err)
	}
}

func TestRuntimeCommitAndCommandDedupe(t *testing.T) {
	def := newDef("runtime-wait",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 0, nil, fe("c")),
		completeNode("c"),
	)
	store := flow.NewMemoryStore()
	rt, err := flow.NewRuntime(flow.NewHost(), store, nil, "owner", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	id, err := rt.Start(def, nil, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Run(id); err != nil {
		t.Fatal(err)
	}
	cp, ok, err := store.LoadCheckpoint(id)
	if err != nil || !ok || cp.Revision != 2 || cp.EventCursor == 0 {
		t.Fatalf("checkpoint = %#v, %v, %v", cp, ok, err)
	}
	if err := rt.Deliver(id, "cmd-1", flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Deliver(id, "cmd-1", flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "duplicate"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Run(id); err != nil {
		t.Fatal(err)
	}
	res, ok := rt.Result(id)
	if !ok || res.Final != flow.ActCompleted || res.Output != "ok" {
		t.Fatalf("result = %#v, %v", res, ok)
	}
	events, err := store.LoadEvents(id, 0, 0)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %d, %v", len(events), err)
	}
}
