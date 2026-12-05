package flow_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
	"github.com/lsong98sh/chonkpilot-agent/flow/flowtest"
)

func registrySpec() flow.DefinitionSpec {
	return flow.DefinitionSpec{
		ID: "registry-demo", Version: 1, Entry: "e", Complete: "c",
		Nodes: []flow.NodeSpec{
			{ID: "e", Kind: flow.KindEntry, Edges: []flow.EdgeSpec{{To: "a", Kind: flow.EdgeForward}}},
			{ID: "a", Kind: flow.KindAction, Action: "a", Edges: []flow.EdgeSpec{{To: "c", Kind: flow.EdgeForward, Cond: "always"}}},
			{ID: "c", Kind: flow.KindComplete},
		},
	}
}

func TestRegistrySpecRoundTripAndVersioning(t *testing.T) {
	r := flow.NewRegistry()
	if err := r.RegisterCond("always", func(*flow.Instance) bool { return true }); err != nil {
		t.Fatal(err)
	}
	spec := registrySpec()
	if err := r.RegisterSpec(spec); err != nil {
		t.Fatal(err)
	}
	def, err := r.Get(spec.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if def.ID != spec.ID || def.Version != 1 {
		t.Fatalf("def = %s@%d", def.ID, def.Version)
	}
	if _, ok := r.Spec(spec.ID, 1); !ok {
		t.Fatal("spec missing")
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var decoded flow.DefinitionSpec
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterSpec(decoded); err == nil {
		t.Fatal("duplicate version must be rejected")
	}

	a := &flowtest.Action{Name: "a", Fn: okFn("done")}
	e := newEngine(t, def, map[string]flow.Handler{"a": a})
	start(t, e, nil)
	mustFinal(t, e, flow.ActCompleted)
	if completeOutput(t, e) != "done" {
		t.Fatalf("output = %v", completeOutput(t, e))
	}

	spec2 := spec
	spec2.Version = 2
	if err := r.RegisterSpec(spec2); err != nil {
		t.Fatal(err)
	}
	if got := r.Versions(spec.ID); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("versions = %v", got)
	}
	if _, err := r.Latest(spec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get(spec.ID, 99); err == nil {
		t.Fatal("unknown version must fail")
	}
}

func TestRegistryRejectsUnknownCallbacks(t *testing.T) {
	r := flow.NewRegistry()
	spec := registrySpec()
	spec.Nodes[1].Edges[0].Cond = "missing"
	if err := r.RegisterSpec(spec); err == nil {
		t.Fatal("missing condition must be rejected")
	}
}

func TestRegistryResolveIsExecutable(t *testing.T) {
	r := flow.NewRegistry()
	if err := r.RegisterCond("always", func(*flow.Instance) bool { return true }); err != nil {
		t.Fatal(err)
	}
	spec := registrySpec()
	def, err := r.Resolve(spec)
	if err != nil {
		t.Fatal(err)
	}
	a := &flowtest.Action{Name: "a", Fn: okFn("resolved")}
	e, err := flow.New(def, map[string]flow.Handler{"a": a}, time.Unix(1000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	start(t, e, nil)
	mustFinal(t, e, flow.ActCompleted)
	if completeOutput(t, e) != "resolved" {
		t.Fatalf("output = %v", completeOutput(t, e))
	}
}
