// 序列化字节哨兵（TURNRUN-1 批次 2 验收）：golden 取自搬出前 `chonkpilot-chat` 同值 Marshal 输出，
// 逐字节比对 → 迁仓不得改变任何 JSON tag / 字段顺序 / omitempty 行为。
package llmtypes

import (
	"encoding/json"
	"testing"
	"time"
)

func TestJSONGolden(t *testing.T) {
	ctx := CallContext{
		InstanceID: "i1", SessionID: "s1", TurnID: "t1", ToolCallID: "call-1",
		Purpose: "read", WorkDir: `E:\ws`, DataDir: `E:\data`, TopSession: "s1", Parent: "p1",
	}
	tc := ToolCall{
		ID: "call-1", Name: "file_read", Arguments: `{"path":"a.txt"}`, Context: ctx,
	}
	cases := []struct {
		name string
		v    any
		want string
	}{
		{"Message", Message{
			ID: "m1", SessionID: "s1", TurnID: "t1", Role: "assistant", Kind: "text-assistant",
			Content: "hi", Reasoning: "think", ToolCallID: "call-1", ToolCalls: []ToolCall{tc},
			Meta: map[string]any{"k": "v", "n": float64(1)},
		}, `{"id":"m1","session_id":"s1","turn_id":"t1","role":"assistant","kind":"text-assistant","content":"hi","reasoning":"think","tool_call_id":"call-1","tool_calls":[{"id":"call-1","name":"file_read","arguments":"{\"path\":\"a.txt\"}","context":{"instance_id":"i1","session_id":"s1","turn_id":"t1","tool_call_id":"call-1","purpose":"read","work_dir":"E:\\ws","data_dir":"E:\\data","top_session":"s1","parent":"p1"}}],"_meta":{"k":"v","n":1}}`},
		{"ToolCall", tc, `{"id":"call-1","name":"file_read","arguments":"{\"path\":\"a.txt\"}","context":{"instance_id":"i1","session_id":"s1","turn_id":"t1","tool_call_id":"call-1","purpose":"read","work_dir":"E:\\ws","data_dir":"E:\\data","top_session":"s1","parent":"p1"}}`},
		{"ToolSpec", ToolSpec{
			Name: "file_read", Description: "read", InputSchema: json.RawMessage(`{"type":"object"}`),
			Server: "file", Meta: map[string]any{"x": true},
		}, `{"name":"file_read","description":"read","input_schema":{"type":"object"},"server":"file","_meta":{"x":true}}`},
		{"ToolResult", ToolResult{
			CallID: "call-1", Content: "ok", IsError: true, Meta: map[string]any{"m": "1"},
			Duration: 3 * time.Second,
		}, `{"tool_call_id":"call-1","content":"ok","is_error":true,"_meta":{"m":"1"}}`},
		{"CallContext", ctx, `{"instance_id":"i1","session_id":"s1","turn_id":"t1","tool_call_id":"call-1","purpose":"read","work_dir":"E:\\ws","data_dir":"E:\\data","top_session":"s1","parent":"p1"}`},
		{"Usage", Usage{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30}, `{"PromptTokens":10,"CompletionTokens":20,"TotalTokens":30}`},
	}
	for _, c := range cases {
		got, err := json.Marshal(c.v)
		if err != nil {
			t.Fatalf("%s: Marshal 失败: %v", c.name, err)
		}
		if string(got) != c.want {
			t.Fatalf("%s 序列化字节不一致:\n got=%s\nwant=%s", c.name, got, c.want)
		}
	}
}
