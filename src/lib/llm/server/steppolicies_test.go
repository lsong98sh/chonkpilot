// B4c-b：宿主装配 StepPolicies（StepRequest 各 section 归默认策略写）的行为等价与校验。
package server

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/runpub"
	"github.com/lsong98sh/chonkpilot-agent/chat"
	"github.com/lsong98sh/chonkpilot-agent/policies"
	"github.com/lsong98sh/chonkpilot-agent/router"
)

func floatp(v float64) *float64 { return &v }

// TestStepPoliciesMatchGolden：策略写入的 section 与 newTurnCtx 已解析快照（旧直算口径）逐项一致：
// tools / routing（provider/model/protocol/auto 候选/图像候选）/ params（temperature/maxTokens/
// effort 优先）/ transport（超时/重试）。
func TestStepPoliciesMatchGolden(t *testing.T) {
	temp := 0.3
	maxOut := 1024
	tc := &turnCtx{
		llmTemperature:    &temp,
		llmMaxOutputToken: &maxOut,
		llmModel:          "m1",
		llmName:           "p1",
		llmThink:          "low",
		llmEffort:         "high", // Effort 优先于 Think
		llmAutoCandidates: []string{"p2", "p3"},
		llmImageFallbacks: []ImageFallback{{Name: "v1", Model: "vm", Spec: router.Spec{Name: "v1"}}},
		llmSpec:           router.Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "dm"},
		responseTimeout:   3 * time.Second,
		streamTimeout:     4 * time.Second,
		retryCount:        2,
		retryBudget:       5 * time.Second,
	}
	specs := []chat.ToolSpec{{Name: "a"}, {Name: "b"}}

	req := chat.NewStepRequest()
	if err := tc.stepPolicies(specs).Apply("sess", req); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if got := req.Prompt().Tools(); len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Fatalf("tools = %+v", got)
	}
	r := req.Routing()
	if r.Provider() != "p1" || r.Model() != "m1" || r.Protocol() != ProtocolOpenAI {
		t.Fatalf("routing provider/model/protocol = %q/%q/%q", r.Provider(), r.Model(), r.Protocol())
	}
	if !reflect.DeepEqual(r.AutoCandidates(), []string{"p2", "p3"}) {
		t.Fatalf("auto candidates = %v", r.AutoCandidates())
	}
	if !reflect.DeepEqual(r.ImageFallbacks(), []chat.ImageFallback{{Name: "v1", Model: "vm"}}) {
		t.Fatalf("image fallbacks = %+v", r.ImageFallbacks())
	}
	p := req.Params()
	if p.Temperature() == nil || *p.Temperature() != 0.3 || p.MaxTokens() == nil || *p.MaxTokens() != 1024 {
		t.Fatalf("params temperature/maxTokens = %v/%v", p.Temperature(), p.MaxTokens())
	}
	if p.Reasoning() == nil || p.Reasoning().Effort != "high" {
		t.Fatalf("reasoning = %+v（Effort 优先）", p.Reasoning())
	}
	tr := req.Transport()
	if tr.ResponseTimeout() != 3*time.Second || tr.StreamTimeout() != 4*time.Second {
		t.Fatalf("timeouts = %v/%v", tr.ResponseTimeout(), tr.StreamTimeout())
	}
	if tr.MaxRetries() == nil || *tr.MaxRetries() != 2 || tr.RetryBudget() != 5*time.Second {
		t.Fatalf("retry = %v/%v", tr.MaxRetries(), tr.RetryBudget())
	}
}

// TestStepPoliciesModelFallbacks：Model 空 → 回落 provider DefaultModel（router.Call 同口径）；
// per-step actor 覆盖（请求已有非空 Model）不被策略覆盖。
func TestStepPoliciesModelFallbacks(t *testing.T) {
	tc := &turnCtx{
		llmSpec:         router.Spec{Name: "p1", Protocol: ProtocolOpenAI, DefaultModel: "dm"},
		responseTimeout: time.Second,
	}
	req := chat.NewStepRequest()
	if err := tc.stepPolicies(nil).Apply("s", req); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := req.Routing().Model(); got != "dm" {
		t.Fatalf("model = %q want dm（回落 DefaultModel）", got)
	}

	req2 := chat.NewStepRequest()
	req2.Model = "actor-pinned" // 运行器的 per-step 覆盖
	if err := tc.stepPolicies(nil).Apply("s", req2); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := req2.Routing().Model(); got != "actor-pinned" {
		t.Fatalf("model = %q want actor-pinned（策略不覆盖显式值）", got)
	}
}

// TestAgentStepPlanLegacyGolden：策略为空 → 旧直算路径（不 Validate、参数直传），与改前逐项一致。
func TestAgentStepPlanLegacyGolden(t *testing.T) {
	plan := agentStepPlan{
		InstanceID: "inst", SessionID: "sess",
		Specs:      []chat.ToolSpec{{Name: "a"}, {Name: "b"}},
		RetryCount: autoIntp(0), RetryBudget: -1,
	}
	got, err := plan.stepRequest(runpub.StepRequest{
		TurnID: "t1", Model: "m", Tools: []string{"b"},
		Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("stepRequest: %v", err)
	}
	if got.InstanceID != "inst" || got.SessionID != "sess" || got.TurnID != "t1" || got.Model != "m" {
		t.Fatalf("identity = %+v", got)
	}
	if len(got.Tools) != 1 || got.Tools[0].Name != "b" {
		t.Fatalf("tools = %+v", got.Tools)
	}
	if mr, rb := plan.retryOptions(got); mr != plan.RetryCount || rb != plan.RetryBudget {
		t.Fatalf("legacy retry = %v/%v", mr, rb)
	}
	// 旧路径不做 Validate：空 model / 空消息也不报错（与改前一致）。
	if _, err := plan.stepRequest(runpub.StepRequest{TurnID: "t2"}); err != nil {
		t.Fatalf("legacy path must not validate: %v", err)
	}
}

// TestAgentStepPlanPolicyValidates：策略路径结尾 Validate —— 缺 model / 缺消息明确失败。
func TestAgentStepPlanPolicyValidates(t *testing.T) {
	plan := agentStepPlan{
		InstanceID: "inst", SessionID: "sess",
		Specs: []chat.ToolSpec{{Name: "a"}},
		Policies: policies.StepPolicies{
			Tools:   policies.NewStaticTools([]chat.ToolSpec{{Name: "a"}}),
			Routing: policies.NewRouting(policies.RoutingConfig{Model: "m"}),
		},
	}
	if _, err := plan.stepRequest(runpub.StepRequest{TurnID: "t"}); err == nil ||
		!strings.Contains(err.Error(), "Messages") {
		t.Fatalf("缺消息应校验失败，err = %v", err)
	}
	if _, err := plan.stepRequest(runpub.StepRequest{
		TurnID: "t", Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
	}); err != nil {
		t.Fatalf("合法请求不应失败: %v", err)
	}
	// 策略未写 routing → Model 空 → 校验失败（不把半成品下发）。
	plan2 := plan
	plan2.Policies = policies.StepPolicies{Tools: policies.NewStaticTools(plan.Specs)}
	if _, err := plan2.stepRequest(runpub.StepRequest{
		TurnID: "t", Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
	}); err == nil || !strings.Contains(err.Error(), "Model") {
		t.Fatalf("缺 model 应校验失败，err = %v", err)
	}
	// Tools 策略缺省 → 回退到 plan.Specs（仍按 actor 工具集收窄）。
	plan3 := plan2
	plan3.Policies = policies.StepPolicies{Routing: policies.NewRouting(policies.RoutingConfig{Model: "m"})}
	req, err := plan3.stepRequest(runpub.StepRequest{
		TurnID: "t", Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}}, Tools: []string{"a"},
	})
	if err != nil {
		t.Fatalf("stepRequest: %v", err)
	}
	if len(req.Prompt().Tools()) != 1 || req.Prompt().Tools()[0].Name != "a" {
		t.Fatalf("tools fallback = %+v", req.Prompt().Tools())
	}
}

// recordingLLM 记录 StepOptions 并按 done(stop) 收口。
type recordingLLM struct {
	reqs []chat.StepRequest
	opts []chat.StepOptions
}

func (l *recordingLLM) Step(_ context.Context, req chat.StepRequest, opts chat.StepOptions) (<-chan chat.StepEvent, error) {
	l.reqs = append(l.reqs, req)
	l.opts = append(l.opts, opts)
	ch := make(chan chat.StepEvent, 1)
	ch <- chat.StepEvent{Type: chat.StepEventDone, Finish: "stop"}
	close(ch)
	return ch, nil
}

// TestAgentStepFuncUsesTransportSection：策略路径以 transport section 驱动 StepOptions
// （报文级重试不再由入参直传）。
func TestAgentStepFuncUsesTransportSection(t *testing.T) {
	inner := &recordingLLM{}
	plan := agentStepPlan{
		InstanceID: "i", SessionID: "s",
		Specs: []chat.ToolSpec{{Name: "a"}},
		Policies: policies.StepPolicies{
			Tools:     policies.NewStaticTools([]chat.ToolSpec{{Name: "a"}}),
			Routing:   policies.NewRouting(policies.RoutingConfig{Model: "m", Provider: "p"}),
			Params:    policies.NewParams(policies.ParamsConfig{Temperature: floatp(0.1)}),
			Transport: policies.NewTransport(policies.TransportConfig{MaxRetries: autoIntp(3), RetryBudget: -1}),
		},
		// 回退入参故意不同：策略路径必须忽略它们。
		RetryCount: autoIntp(9), RetryBudget: 99 * time.Second,
	}
	if _, err := newAgentStepFunc(inner, plan)(context.Background(), runpub.StepRequest{
		TurnID: "t", Messages: []agent.Message{{Role: agent.RoleUser, Text: "hi"}},
	}); err != nil {
		t.Fatalf("step: %v", err)
	}
	if len(inner.reqs) != 1 {
		t.Fatalf("llm calls = %d", len(inner.reqs))
	}
	got := inner.reqs[0]
	if got.Model != "m" || got.Routing().Provider() != "p" || got.Params().Temperature() == nil {
		t.Fatalf("request sections = %+v", got)
	}
	opts := inner.opts[0]
	if opts.MaxRetries == nil || *opts.MaxRetries != 3 || opts.RetryBudget != -1 {
		t.Fatalf("step options = %+v（应以 transport section 为准）", opts)
	}
}
