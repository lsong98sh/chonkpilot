package policies

import (
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-agent/chat"
)

func TestDefaultToolResolver(t *testing.T) {
	cc := &chat.ChatContext{ChatID: "c", Sessions: map[string]*chat.SessionContext{
		"s1": {SessionID: "s1", Agent: chat.AgentProfile{Name: "dev", Tools: []string{"file"}}},
	}}
	r := NewToolResolver(cc, func(p chat.AgentProfile) []chat.ToolSpec {
		return []chat.ToolSpec{{Name: "file_read", Server: p.Name}}
	})
	req := chat.NewStepRequest()
	if err := r.ApplyTools("s1", req); err != nil {
		t.Fatal(err)
	}
	if len(req.Tools) != 1 || req.Tools[0].Name != "file_read" || req.Tools[0].Server != "dev" {
		t.Fatalf("tools=%+v", req.Tools)
	}
	if err := r.ApplyTools("missing", req); err == nil {
		t.Fatal("未知 session 应报错")
	}
}

func TestDefaultRoutingParamsTransport(t *testing.T) {
	req := chat.NewStepRequest()
	req.SystemPrompt = "sys"
	req.Messages = []chat.Message{{Role: "user", Content: "hi"}}

	r := NewRouting(RoutingConfig{Provider: "p", Model: "m", Protocol: "openai",
		AutoCandidates: []string{"a"}, ImageFallbacks: []chat.ImageFallback{{Name: "b"}}})
	if err := r.ApplyRouting("s", req); err != nil {
		t.Fatal(err)
	}
	temp := 0.1
	mt := 64
	p := NewParams(ParamsConfig{Temperature: &temp, MaxTokens: &mt, Effort: "high"})
	if err := p.ApplyParams("s", req); err != nil {
		t.Fatal(err)
	}
	tr := NewTransport(TransportConfig{ResponseTimeout: time.Second, StreamTimeout: 2 * time.Second})
	if err := tr.ApplyTransport(req); err != nil {
		t.Fatal(err)
	}

	if req.Provider != "p" || req.Model != "m" || len(req.AutoCandidates) != 1 {
		t.Fatalf("routing=%+v", req)
	}
	if req.Temperature == nil || *req.Temperature != 0.1 || req.MaxTokens == nil || *req.MaxTokens != 64 || req.Reasoning.Effort != "high" {
		t.Fatalf("params=%+v", req)
	}
	if req.ResponseTimeout != time.Second || req.StreamTimeout != 2*time.Second {
		t.Fatalf("transport=%+v", req)
	}
	if req.SystemPrompt != "sys" || len(req.Messages) != 1 {
		t.Fatalf("prompt 被越界修改: %+v", req)
	}
}

type fakeTools struct{ called bool }

func (f *fakeTools) ApplyTools(_ string, req *chat.StepRequest) error {
	f.called = true
	req.Prompt().SetTools([]chat.ToolSpec{{Name: "t"}})
	return nil
}

type fakeRouting struct{ called bool }

func (f *fakeRouting) ApplyRouting(_ string, req *chat.StepRequest) error {
	f.called = true
	req.Routing().SetModel("m3")
	return nil
}

type fakeParams struct{ called bool }

func (f *fakeParams) ApplyParams(_ string, req *chat.StepRequest) error {
	f.called = true
	req.Params().SetMaxTokens(func() *int { v := 7; return &v }())
	return nil
}

type fakeTransport struct{ called bool }

func (f *fakeTransport) ApplyTransport(req *chat.StepRequest) error {
	f.called = true
	req.Transport().SetStreamTimeout(time.Millisecond)
	return nil
}

func TestStepPoliciesApplyAll(t *testing.T) {
	ft, fr, fp, ftr := &fakeTools{}, &fakeRouting{}, &fakeParams{}, &fakeTransport{}
	req := chat.NewStepRequest()
	if err := (StepPolicies{Tools: ft, Routing: fr, Params: fp, Transport: ftr}).Apply("s", req); err != nil {
		t.Fatal(err)
	}
	if !ft.called || !fr.called || !fp.called || !ftr.called {
		t.Fatalf("未全部应用: %+v %+v %+v %+v", ft, fr, fp, ftr)
	}
	if len(req.Tools) != 1 || req.Model != "m3" || req.MaxTokens == nil || req.StreamTimeout != time.Millisecond {
		t.Fatalf("sections 未写入: %+v", req)
	}
}

// TestStepPoliciesEmpty：零值 = 无策略（宿主回退直算路径）。
func TestStepPoliciesEmpty(t *testing.T) {
	if !(StepPolicies{}).Empty() {
		t.Fatal("零值应为 Empty")
	}
	if (StepPolicies{Tools: NewStaticTools(nil)}).Empty() {
		t.Fatal("配置了 Tools 不应为 Empty")
	}
}

// TestStaticTools：宿主已解析目录原样写入 prompt；空目录写空切片（非 nil）。
func TestStaticTools(t *testing.T) {
	specs := []chat.ToolSpec{{Name: "a"}, {Name: "b"}}
	req := chat.NewStepRequest()
	if err := NewStaticTools(specs).ApplyTools("s", req); err != nil {
		t.Fatal(err)
	}
	if len(req.Tools) != 2 || req.Tools[0].Name != "a" {
		t.Fatalf("tools = %+v", req.Tools)
	}
	req2 := chat.NewStepRequest()
	if err := NewStaticTools(nil).ApplyTools("s", req2); err != nil {
		t.Fatal(err)
	}
	if req2.Tools == nil || len(req2.Tools) != 0 {
		t.Fatalf("空目录应写空切片: %+v", req2.Tools)
	}
}

// TestFilterTools：names 空 = 全量副本；否则保序收窄、未知名忽略、不改原目录。
func TestFilterTools(t *testing.T) {
	all := []chat.ToolSpec{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	if got := FilterTools(all, nil); len(got) != 3 || &got[0] == &all[0] {
		t.Fatalf("全量副本 = %+v", got)
	}
	got := FilterTools(all, []string{"c", "a", "missing"})
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Fatalf("收窄 = %+v（保持目录顺序）", got)
	}
	if len(all) != 3 || all[0].Name != "a" {
		t.Fatalf("原目录被修改: %+v", all)
	}
}

// TestDefaultRoutingKeepsExplicitModel：策略只补默认 Model，不覆盖请求已有值。
func TestDefaultRoutingKeepsExplicitModel(t *testing.T) {
	req := chat.NewStepRequest()
	req.Routing().SetModel("pinned")
	if err := NewRouting(RoutingConfig{Model: "cfg"}).ApplyRouting("s", req); err != nil {
		t.Fatal(err)
	}
	if req.Model != "pinned" {
		t.Fatalf("model = %q want pinned", req.Model)
	}
	req2 := chat.NewStepRequest()
	if err := NewRouting(RoutingConfig{Model: "cfg"}).ApplyRouting("s", req2); err != nil {
		t.Fatal(err)
	}
	if req2.Model != "cfg" {
		t.Fatalf("model = %q want cfg", req2.Model)
	}
}
