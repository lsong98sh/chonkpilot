package flow_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
	"github.com/lsong98sh/chonkpilot-agent/flow/flowtest"
)

func simpleChildDef() *flow.Definition {
	return newDef("child-simple",
		entryNode("e", fe("work")),
		actNode("work", "work", fe("c")),
		completeNode("c"),
	)
}

func waitChildDef() *flow.Definition {
	return newDef("child-wait",
		entryNode("e", fe("w")),
		waitNode("w", "steer:1", 0, nil, fe("c")),
		completeNode("c"),
	)
}

func parentToolDef() *flow.Definition {
	return newDef("parent-tool",
		entryNode("e", fe("tool")),
		actNode("tool", "tool", fe("c")),
		completeNode("c"),
	)
}

// TestHostAsyncChild 覆盖：父工具转异步子流程；父继续/Complete 等待 InFlight，
// 子流程完成经 ChildResult 上行，父 drain 后完成。
func TestHostAsyncChild(t *testing.T) {
	child := simpleChildDef()
	work := &flowtest.Action{Name: "work", Fn: okFn("child-done")}
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{"work": work},
		Async:    true,
	}
	h := flow.NewHost()
	parentID, err := h.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(50); err != nil {
		t.Fatal(err)
	}

	res, ok := h.Result(parentID)
	if !ok || res.Final != flow.ActCompleted {
		t.Fatalf("parent result = %#v, %v", res, ok)
	}
	p := h.Flow(parentID)
	if len(p.Children) != 1 {
		t.Fatalf("children = %#v", p.Children)
	}
	var key string
	for k := range p.Children {
		key = k
	}
	childRes, ok := p.Engine.Inst.Vars[key].(flow.ChildResult)
	if !ok || childRes.Output != "child-done" {
		t.Fatalf("child result in parent vars = %#v", p.Engine.Inst.Vars[key])
	}
	if got, ok := h.Result(p.Children[key]); !ok || got.Output != "child-done" {
		t.Fatalf("child result = %#v, %v", got, ok)
	}
	if len(p.Engine.Inst.InFlight) != 0 {
		t.Fatalf("in-flight not drained: %#v", p.Engine.Inst.InFlight)
	}
	if len(h.Late) != 0 {
		t.Fatalf("late results = %#v", h.Late)
	}
}

// TestHostWaitChild 覆盖：父 Park 等子完成；子结果信号唤醒父 Wait，父只拿
// 子流程最终结果，不参与子流程内部决策。
func TestHostWaitChild(t *testing.T) {
	child := simpleChildDef()
	work := &flowtest.Action{Name: "work", Fn: okFn("wait-child-done")}
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{"work": work},
	}
	h := flow.NewHost()
	parentID, err := h.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(50); err != nil {
		t.Fatal(err)
	}

	res, ok := h.Result(parentID)
	if !ok || res.Final != flow.ActCompleted {
		t.Fatalf("parent result = %#v, %v", res, ok)
	}
	cr, ok := res.Output.(flow.ChildResult)
	if !ok || cr.Output != "wait-child-done" || cr.Final != flow.ActCompleted {
		t.Fatalf("parent output = %#v", res.Output)
	}
}

// TestHostInterjectRoutesToChild 覆盖：插话信号按 key 路由到活动子流程，
// 子流程自己消费并返回最终结果；父只等 ChildResult。
func TestHostInterjectRoutesToChild(t *testing.T) {
	child := waitChildDef()
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{},
		Async:    true,
	}
	h := flow.NewHost()
	parentID, err := h.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(10); err != nil {
		t.Fatal(err)
	}
	if h.Done(parentID) {
		t.Fatal("parent must wait for child")
	}
	var childID string
	for _, id := range h.Flow(parentID).Children {
		childID = id
	}
	if childID == "" || h.Done(childID) {
		t.Fatalf("child state: id=%q done=%v", childID, h.Done(childID))
	}

	if err := h.Interject(parentID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "steered"}); err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(50); err != nil {
		t.Fatal(err)
	}
	if !h.Done(parentID) {
		t.Fatal("parent not completed after child result")
	}
	cr, ok := h.Result(childID)
	if !ok || cr.Output != "steered" {
		t.Fatalf("child result = %#v, %v", cr, ok)
	}
	p := h.Flow(parentID)
	var key string
	for k := range p.Children {
		key = k
	}
	if got, ok := p.Engine.Inst.Vars[key].(flow.ChildResult); !ok || got.Output != "steered" {
		t.Fatalf("parent child-result vars = %#v", p.Engine.Inst.Vars[key])
	}
}

// TestHostChildDecidesContinue 覆盖：插话进入子流程后，子流程自己决定
// “继续等待”；父流程不解释信号，也不提前完成。
func TestHostChildDecidesContinue(t *testing.T) {
	child := newDef("child-decide",
		entryNode("e", fe("worker")),
		actNode("worker", "worker", fe("c")),
		completeNode("c"),
	)
	worker := &flowtest.Action{Name: "worker", Fn: func(ctx *flow.ExecCtx) (flow.Outcome, error) {
		if !ctx.HasWake {
			return flowtest.Park("steer:1", time.Time{}, nil), nil
		}
		if ctx.Wake == "keep" {
			return flowtest.Park("steer:1", time.Time{}, nil), nil
		}
		return flowtest.OK(ctx.Wake), nil
	}}
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{"worker": worker},
	}
	h := flow.NewHost()
	parentID, err := h.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(20); err != nil {
		t.Fatal(err)
	}
	var childID string
	for _, id := range h.Flow(parentID).Children {
		childID = id
	}
	if childID == "" || h.Done(childID) {
		t.Fatalf("child not waiting: %q %v", childID, h.Done(childID))
	}

	if err := h.Interject(parentID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "keep"}); err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(20); err != nil {
		t.Fatal(err)
	}
	if h.Done(childID) || h.Done(parentID) {
		t.Fatal("child must decide to continue, parent must keep waiting")
	}

	if err := h.Interject(parentID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(50); err != nil {
		t.Fatal(err)
	}
	if !h.Done(parentID) {
		t.Fatal("parent not completed after child finished")
	}
	cr, ok := h.Result(childID)
	if !ok || cr.Output != "done" {
		t.Fatalf("child result = %#v, %v", cr, ok)
	}
}

// TestHostStateRestore 覆盖：父子 Flow 树（含活动子 checkpoint）可 JSON 往返，
// 恢复后仍能把插话路由到子 Flow 并完成父等待。
func TestHostStateRestore(t *testing.T) {
	child := waitChildDef()
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{},
		Async:    true,
	}
	parentDef := parentToolDef()
	h := flow.NewHost()
	parentID, err := h.Start(parentDef, map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(20); err != nil {
		t.Fatal(err)
	}
	st := h.State()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var decoded flow.HostState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	restored, err := flow.RestoreHost(decoded, func(snap flow.Snapshot) (*flow.Definition, map[string]flow.Handler, error) {
		switch snap.DefID {
		case parentDef.ID:
			return parentDef, map[string]flow.Handler{"tool": tool}, nil
		case child.ID:
			return child, map[string]flow.Handler{}, nil
		default:
			return nil, nil, fmt.Errorf("unknown def %s", snap.DefID)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	var rootID, childID string
	for _, n := range restored.State().Nodes {
		if n.Parent == "" {
			rootID = n.ID
		} else {
			childID = n.ID
		}
	}
	if rootID == "" || childID == "" || rootID != parentID {
		t.Fatalf("restored nodes root=%q child=%q want parent=%q", rootID, childID, parentID)
	}
	if err := restored.Interject(rootID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "after-restore"}); err != nil {
		t.Fatal(err)
	}
	if err := restored.RunAll(50); err != nil {
		t.Fatal(err)
	}
	if !restored.Done(rootID) {
		t.Fatal("restored parent not completed")
	}
	cr, ok := restored.Result(childID)
	if !ok || cr.Output != "after-restore" {
		t.Fatalf("restored child result = %#v, %v", cr, ok)
	}
}

// TestHostStateRejectsCorruptTree 覆盖：损坏的父子树（断链/多根/FlowID
// 不一致）必须在恢复时拒绝。
func TestHostStateRejectsCorruptTree(t *testing.T) {
	def := parentToolDef()
	tool := &flow.ChildFlowHandler{
		Def:      simpleChildDef(),
		Handlers: map[string]flow.Handler{"work": &flowtest.Action{Name: "work", Fn: okFn("x")}},
		Async:    true,
	}
	h := flow.NewHost()
	if _, err := h.Start(def, map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(20); err != nil {
		t.Fatal(err)
	}
	st := h.State()
	factory := func(snap flow.Snapshot) (*flow.Definition, map[string]flow.Handler, error) {
		if snap.DefID == def.ID {
			return def, map[string]flow.Handler{"tool": tool}, nil
		}
		return simpleChildDef(), map[string]flow.Handler{"work": &flowtest.Action{Name: "work", Fn: okFn("x")}}, nil
	}
	bad := st
	bad.Nodes = append([]flow.HostNodeState(nil), st.Nodes...)
	bad.Nodes[1].Parent = "missing"
	if _, err := flow.RestoreHost(bad, factory); err == nil {
		t.Fatal("broken parent link must be rejected")
	}
	bad = st
	bad.Nodes = append([]flow.HostNodeState(nil), st.Nodes...)
	bad.Nodes[0].Snapshot.FlowID = "wrong"
	if _, err := flow.RestoreHost(bad, factory); err == nil {
		t.Fatal("snapshot flow id mismatch must be rejected")
	}
}

// TestChildResultJSONRoundTrip 覆盖：ChildResult 直接 JSON 往返保留字段。
func TestChildResultJSONRoundTrip(t *testing.T) {
	in := flow.ChildResult{FlowID: "c#1", Final: flow.ActCompleted, Output: "ok", Error: ""}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out flow.ChildResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.FlowID != in.FlowID || out.Final != in.Final || out.Output != in.Output {
		t.Fatalf("roundtrip = %#v", out)
	}
}

// TestChildFlowCancelHandlerCancelsChild 覆盖：父 Action 取消时，CancelHandler
// 能拿到 Host 并级联取消子 Flow。
func TestChildFlowCancelHandlerCancelsChild(t *testing.T) {
	child := waitChildDef()
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{},
	}
	h := flow.NewHost()
	parentID, err := h.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RunAll(10); err != nil {
		t.Fatal(err)
	}
	var childID string
	for _, id := range h.Flow(parentID).Children {
		childID = id
	}
	if childID == "" {
		t.Fatal("child not started")
	}
	parentEngine := h.Flow(parentID).Engine
	var toolAct *flow.Activation
	for _, act := range parentEngine.Inst.Acts {
		if act.Node == "tool" {
			toolAct = act
		}
	}
	if toolAct == nil {
		t.Fatal("tool activation not found")
	}
	parentEngine.CancelActivation(toolAct.ID)
	if !h.Flow(childID).Engine.Inst.Done {
		t.Fatal("child flow not cancelled")
	}
}

// TestHostChildNotRunInline 覆盖：父 handler 只启动子 Flow，不在父 loop 内
// 执行子步骤；子 Step 必须由 Host 单独驱动。
func TestHostChildNotRunInline(t *testing.T) {
	child := simpleChildDef()
	work := &flowtest.Action{Name: "work", Fn: okFn("x")}
	tool := &flow.ChildFlowHandler{
		Def:      child,
		Handlers: map[string]flow.Handler{"work": work},
	}
	h := flow.NewHost()
	parentID, err := h.Start(parentToolDef(), map[string]flow.Handler{"tool": tool}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// 推进父 Flow 到工具节点；父启动子并 Park，子不应被父 inline 执行。
	parentEngine := h.Flow(parentID).Engine
	for i := 0; i < 5 && len(h.Flow(parentID).Children) == 0; i++ {
		if !parentEngine.Step() {
			break
		}
	}
	var childID string
	for _, id := range h.Flow(parentID).Children {
		childID = id
	}
	if childID == "" {
		t.Fatal("child not started")
	}
	childNode := h.Flow(childID)
	if childNode.Engine.Inst.Done || work.Calls != 0 {
		t.Fatalf("child ran inline: done=%v calls=%d", childNode.Engine.Inst.Done, work.Calls)
	}
}
