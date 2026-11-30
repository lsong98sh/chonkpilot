package agent

import (
	"context"
	"sync"
	"testing"
)

type capturePolicyRunner struct {
	mu  sync.Mutex
	got Policies
}

func (r *capturePolicyRunner) RunTurn(context.Context, TurnRequest) (TurnResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return TurnResult{Messages: []Message{{Role: RoleAssistant, Text: "ok"}}}, nil
}

func (r *capturePolicyRunner) capture(req TurnRequest) {
	r.mu.Lock()
	r.got = req.Policies
	r.mu.Unlock()
}

func (r *capturePolicyRunner) policies() Policies {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got
}

type captureRunner struct {
	r *capturePolicyRunner
}

func (c captureRunner) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	c.r.capture(req)
	return c.r.RunTurn(ctx, req)
}

type testCancelPolicy struct{}

func (testCancelPolicy) CancelMode(ToolMeta) CancelMode { return CancelCooperativeMode }

func TestPoliciesPropagateToRunner(t *testing.T) {
	cap := &capturePolicyRunner{}
	a, err := Init(Config{
		Runner:   captureRunner{r: cap},
		Policies: Policies{Cancel: testCancelPolicy{}},
	}, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer a.Shutdown(context.Background())

	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if _, err := c.Send(Text("hi")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitFor(t, confTimeout, func() bool { return c.State().Idle && c.State().Turns == 1 })

	if got := cap.policies(); got.Cancel == nil {
		t.Fatal("Config.Policies 未传播到 TurnRequest.Policies")
	}
}
