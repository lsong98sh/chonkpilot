package flow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
	"github.com/lsong98sh/chonkpilot-agent/flow/flowtest"
)

func TestDriverAsyncChild(t *testing.T) {
	child := simpleChildDef()
	work := &flowtest.Action{Name: "work", Fn: okFn("driver-child")}
	tool := &flow.ChildFlowHandler{Def: child, Handlers: map[string]flow.Handler{"work": work}, Async: true}
	d := flow.NewDriver(context.Background())
	defer d.Close()
	parentID, err := d.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Wait(parentID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Final != flow.ActCompleted {
		t.Fatalf("parent result = %#v", res)
	}
	if len(d.Children(parentID)) != 1 {
		t.Fatalf("children = %v", d.Children(parentID))
	}
	childRes, err := d.Wait(d.Children(parentID)[0], 2*time.Second)
	if err != nil || childRes.Output != "driver-child" {
		t.Fatalf("child result = %#v, %v", childRes, err)
	}
}

func TestDriverInterjectChild(t *testing.T) {
	child := waitChildDef()
	tool := &flow.ChildFlowHandler{Def: child, Handlers: map[string]flow.Handler{}, Async: true}
	d := flow.NewDriver(context.Background())
	defer d.Close()
	parentID, err := d.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for len(d.Children(parentID)) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(d.Children(parentID)) != 1 {
		t.Fatal("child not started")
	}
	if err := d.Interject(parentID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "driver-steer"}); err != nil {
		t.Fatal(err)
	}
	res, err := d.Wait(parentID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Final != flow.ActCompleted {
		t.Fatalf("parent result = %#v", res)
	}
	childRes, err := d.Wait(d.Children(parentID)[0], 2*time.Second)
	if err != nil || childRes.Output != "driver-steer" {
		t.Fatalf("child result = %#v, %v", childRes, err)
	}
}

func TestDriverStoreAndLoadRoot(t *testing.T) {
	def := newDef("driver-store",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 0, nil, fe("c")),
		completeNode("c"),
	)
	store := flow.NewMemoryStore()
	d1 := flow.NewDriver(context.Background())
	d1.Store = store
	defer d1.Close()
	id, err := d1.Start(def, nil, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	d1.Close()
	cp, ok, err := store.LoadCheckpoint(id)
	if err != nil || !ok || cp.Revision == 0 {
		t.Fatalf("checkpoint = %#v %v %v", cp, ok, err)
	}

	d2 := flow.NewDriver(context.Background())
	d2.Store = store
	defer d2.Close()
	if err := d2.LoadRoot(id, def, nil); err != nil {
		t.Fatal(err)
	}
	if err := d2.Deliver(id, flow.Signal{Kind: flow.SigUser, Key: "w:1", Payload: "loaded"}); err != nil {
		t.Fatal(err)
	}
	res, err := d2.Wait(id, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "loaded" {
		t.Fatalf("result = %#v", res)
	}
}

func TestDriverStateTreeRestore(t *testing.T) {
	child := waitChildDef()
	tool := &flow.ChildFlowHandler{Def: child, Handlers: map[string]flow.Handler{}, Async: true}
	store := flow.NewMemoryStore()
	d1 := flow.NewDriver(context.Background())
	d1.Store = store
	d1.Tick = 0
	defer d1.Close()
	parentID, err := d1.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for len(d1.Children(parentID)) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	state := d1.State()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var decoded flow.DriverState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	factory := func(snap flow.Snapshot) (*flow.Definition, map[string]flow.Handler, error) {
		switch snap.DefID {
		case "parent-tool":
			return parentToolDef(), map[string]flow.Handler{"tool": tool}, nil
		case "child-wait":
			return waitChildDef(), map[string]flow.Handler{}, nil
		default:
			return nil, nil, fmt.Errorf("unknown %s", snap.DefID)
		}
	}
	d2, err := flow.LoadTree(context.Background(), decoded, factory, store)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	childID := d2.Children(parentID)[0]
	if err := d2.Deliver(childID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "tree-restore"}); err != nil {
		t.Fatal(err)
	}
	res, err := d2.Wait(parentID, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Final != flow.ActCompleted {
		t.Fatalf("parent result = %#v", res)
	}
}

func TestDriverLeaseHeldAndReleased(t *testing.T) {
	def := newDef("driver-lease",
		entryNode("e", fe("w")),
		waitNode("w", "w:1", 0, nil, fe("c")),
		completeNode("c"),
	)
	leases := flow.NewMemoryLeases(nil)
	store := flow.NewFencedMemoryStore(leases)
	d1 := flow.NewDriver(context.Background())
	d1.Store = store
	d1.Leases = leases
	d1.Owner = "owner1"
	d1.TTL = time.Hour
	id, err := d1.Start(def, nil, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := leases.Current(id); !ok {
		t.Fatal("lease not held")
	}

	d2 := flow.NewDriver(context.Background())
	d2.Store = store
	d2.Leases = leases
	d2.Owner = "owner2"
	if err := d2.LoadRoot(id, def, nil); err == nil {
		t.Fatal("second driver must not load a leased flow")
	}
	d2.Close()

	d1.Close()
	d3 := flow.NewDriver(context.Background())
	d3.Store = store
	d3.Leases = leases
	d3.Owner = "owner3"
	if err := d3.LoadRoot(id, def, nil); err != nil {
		t.Fatalf("load after release: %v", err)
	}
	d3.Close()
}
