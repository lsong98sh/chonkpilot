package flow_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

// TestLoadTreeFromStoreRestoresParentChildWait 覆盖：父快照记录子 FlowID，
// 整棵树（父等待边 + 子 Wait 现场）可从 Store 递归恢复并继续。
func TestLoadTreeFromStoreRestoresParentChildWait(t *testing.T) {
	childDef := waitChildDef()
	parentDef := parentToolDef()
	store := flow.NewMemoryStore()
	newTool := func() *flow.ChildFlowHandler {
		return &flow.ChildFlowHandler{Def: childDef, Handlers: map[string]flow.Handler{}}
	}
	d := flow.NewDriver(context.Background())
	d.Store = store
	parentID, err := d.Start(parentDef, map[string]flow.Handler{"tool": newTool()}, time.Unix(1000, 0).UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var childID string
	for childID == "" && time.Now().Before(deadline) {
		kids := d.Children(parentID)
		if len(kids) == 1 {
			childID = kids[0]
		}
		time.Sleep(time.Millisecond)
	}
	if childID == "" {
		t.Fatal("child flow not started")
	}
	_ = d.State() // 确保各 Flow 处于稳定点
	d.Close()

	factory := func(snap flow.Snapshot) (*flow.Definition, map[string]flow.Handler, error) {
		switch snap.DefID {
		case parentDef.ID:
			return parentDef, map[string]flow.Handler{"tool": newTool()}, nil
		case childDef.ID:
			return childDef, map[string]flow.Handler{}, nil
		default:
			return nil, nil, fmt.Errorf("unknown def %s", snap.DefID)
		}
	}
	loaded, ok, err := flow.LoadTreeFromStore(context.Background(), parentID, factory, store)
	if err != nil || !ok {
		t.Fatalf("load tree = %v, %v", ok, err)
	}
	defer loaded.Close()
	kids := loaded.Children(parentID)
	if len(kids) != 1 || kids[0] != childID {
		t.Fatalf("restored children = %v, want %s", kids, childID)
	}
	if err := loaded.Deliver(childID, flow.Signal{Kind: flow.SigSteer, Key: "steer:1", Payload: "after-tree-restore"}); err != nil {
		t.Fatal(err)
	}
	res, err := loaded.Wait(parentID, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Final != flow.ActCompleted {
		t.Fatalf("parent result = %#v", res)
	}
	cr, ok := res.Output.(flow.ChildResult)
	if !ok || cr.Output != "after-tree-restore" {
		t.Fatalf("parent child result = %#v", res.Output)
	}
}
