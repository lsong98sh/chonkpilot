package server

import (
	"reflect"
	"testing"
)

type fakeRoutingPolicy struct {
	cands  []string
	vision []string
}

func (f fakeRoutingPolicy) Candidates(map[string]any, string) []string       { return f.cands }
func (f fakeRoutingPolicy) VisionCandidates(map[string]any, string) []string { return f.vision }

func TestRoutingPolicyDefaultMatchesLegacy(t *testing.T) {
	cfg := autoTestConfig("def",
		map[string]any{"name": "def", "capability": autoTestCaps(4.5, 0)},
		map[string]any{"name": "a", "capability": autoTestCaps(4.0, 0)},
		map[string]any{"name": "b", "capability": autoTestCaps(5.0, 0)},
	)
	if got, want := (defaultRoutingPolicy{}).Candidates(cfg, "def"), autoCandidates(cfg, "def"); !reflect.DeepEqual(got, want) {
		t.Fatalf("默认路由候选=%v want %v", got, want)
	}
	if got, want := (defaultRoutingPolicy{}).VisionCandidates(cfg, "def"), autoVisionCandidates(cfg, "def"); !reflect.DeepEqual(got, want) {
		t.Fatalf("默认识图候选=%v want %v", got, want)
	}
}

func TestRoutingPolicyReplaceable(t *testing.T) {
	s := &Server{routing: fakeRoutingPolicy{cands: []string{"x"}, vision: []string{"y"}}}
	p := s.routingPolicy()
	if got := p.Candidates(nil, ""); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("替换后的 Candidates=%v want [x]", got)
	}
	if got := p.VisionCandidates(nil, ""); !reflect.DeepEqual(got, []string{"y"}) {
		t.Fatalf("替换后的 VisionCandidates=%v want [y]", got)
	}
	if _, ok := (&Server{}).routingPolicy().(defaultRoutingPolicy); !ok {
		t.Fatal("未注入时必须回落 defaultRoutingPolicy")
	}
}
