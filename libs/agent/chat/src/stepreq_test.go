package chat

import (
	"testing"
	"time"
)

func TestNewStepRequestDefaults(t *testing.T) {
	r := NewStepRequest()
	if r.Messages == nil || r.Tools == nil || r.Files == nil ||
		r.AutoCandidates == nil || r.ImageFallbacks == nil || r.Stop == nil ||
		r.Metadata == nil {
		t.Fatalf("默认切片必须非 nil: %+v", r)
	}
	if err := r.Validate(); err == nil {
		t.Fatal("空 Model/Messages 应校验失败")
	}
}

func TestPromptSectionOnlyWritesPrompt(t *testing.T) {
	r := NewStepRequest()
	r.Model = "m"
	r.Provider = "p"
	r.Messages = []Message{{Role: "user", Content: "hi"}}

	s := r.Prompt()
	s.SetSystemPrompt("sys")
	s.SetMessages([]Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}})
	s.SetTools([]ToolSpec{{Name: "file_read"}})
	s.SetFiles([]FileRef{{Name: "a.txt", URL: "file://a"}})

	if r.SystemPrompt != "sys" || len(r.Messages) != 2 || len(r.Tools) != 1 || len(r.Files) != 1 {
		t.Fatalf("prompt 未写入: %+v", r)
	}
	if r.Model != "m" || r.Provider != "p" {
		t.Fatalf("prompt section 越界写了 routing: %+v", r)
	}
}

func TestRoutingParamsTransportSections(t *testing.T) {
	r := NewStepRequest()
	m := "m2"
	rt := r.Routing()
	rt.SetProvider("p2")
	rt.SetModel(m)
	rt.SetProtocol("openai")
	rt.SetAutoCandidates([]string{"a"})
	rt.SetImageFallbacks([]ImageFallback{{Name: "b"}})

	temp := 0.2
	maxTok := 128
	ps := r.Params()
	ps.SetTemperature(&temp)
	ps.SetMaxTokens(&maxTok)
	ps.SetReasoning(&Reasoning{Effort: "high"})

	ts := r.Transport()
	ts.SetResponseTimeout(2 * time.Second)
	ts.SetStreamTimeout(3 * time.Second)

	if r.Provider != "p2" || r.Model != m || r.Protocol != "openai" {
		t.Fatalf("routing 未写入: %+v", r)
	}
	if r.Temperature == nil || *r.Temperature != 0.2 || r.MaxTokens == nil || *r.MaxTokens != 128 {
		t.Fatalf("params 未写入: %+v", r)
	}
	if r.ResponseTimeout != 2*time.Second || r.StreamTimeout != 3*time.Second {
		t.Fatalf("transport 未写入: %+v", r)
	}
}

func TestStepRequestValidate(t *testing.T) {
	r := NewStepRequest()
	r.Model = "m"
	if err := r.Validate(); err == nil {
		t.Fatal("空 Messages 应失败")
	}
	r.Messages = []Message{{Role: "user", Content: "hi"}}
	if err := r.Validate(); err != nil {
		t.Fatalf("合法请求失败: %v", err)
	}
	r.Tools = []ToolSpec{{Name: ""}}
	if err := r.Validate(); err == nil {
		t.Fatal("空 tool name 应失败")
	}
}
