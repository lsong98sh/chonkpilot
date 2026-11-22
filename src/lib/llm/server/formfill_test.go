// form.fill（表单智能填写，AIFORM-1）单测：
//   - 结构门禁：未知 key / 敏感字段 / 编辑态不可改 / 枚举 / 数组行；
//   - 工具循环：patch_formdata 回执 → 最终 message；missing 确定性计算；
//   - 唯一进程内工具 + 只读白名单；写/执行工具拒绝；
//   - 路径/URL 守卫。
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func formFieldsForTest() []formFillField {
	return []formFillField{
		{Key: "name", Label: "名称", Type: "string", Required: true},
		{Key: "transport", Label: "传输方式", Type: "enum", Required: true, Options: []string{"stdio", "http", "sse"}},
		{Key: "url", Label: "URL", Type: "string", Required: true},
		{Key: "apiKey", Label: "API Key", Type: "string", Sensitive: true},
	}
}

func TestFormGateRejectsUnknownSensitiveAndBadEnum(t *testing.T) {
	fields := formFieldsForTest()
	patch := map[string]any{
		"name":      "github",
		"apiKey":    "sk-should-not-pass",
		"unknown":   1,
		"transport": "ftp",
	}
	valid, errs := formGateValidate(fields, patch, "create")
	if len(valid) != 0 {
		t.Fatalf("门禁失败应清空 patch，实得 %+v", valid)
	}
	joined := strings.Join(errs, "；")
	for _, want := range []string{"apiKey", "unknown", "transport"} {
		if !strings.Contains(joined, want) {
			t.Errorf("错误应包含 %q，实得 %v", want, errs)
		}
	}
}

func TestFormGateAcceptsValidPatch(t *testing.T) {
	fields := formFieldsForTest()
	patch := map[string]any{"name": "github", "transport": "stdio"}
	valid, errs := formGateValidate(fields, patch, "create")
	if len(errs) != 0 {
		t.Fatalf("不应有错误: %v", errs)
	}
	if valid["name"] != "github" || valid["transport"] != "stdio" {
		t.Fatalf("合法字段应保留，实得 %+v", valid)
	}
}

func TestFormGateArrayRowRequired(t *testing.T) {
	fields := []formFillField{{
		Key:  "rows",
		Type: "array",
		Schema: json.RawMessage(`{
			"type":"array",
			"items":{"type":"object","required":["sku"],"properties":{"sku":{"type":"string"},"qty":{"type":"integer"}}}
		}`),
	}}
	valid, errs := formGateValidate(fields, map[string]any{
		"rows": []any{map[string]any{"qty": 2}},
	}, "create")
	if len(valid) != 0 || len(errs) == 0 {
		t.Fatalf("数组行缺必填应拒绝: valid=%+v errs=%v", valid, errs)
	}
}

func TestMissingOf(t *testing.T) {
	fields := formFieldsForTest()
	missing := missingOf(fields, map[string]any{"name": "github", "transport": "stdio", "url": "https://x"}, nil, "create")
	if len(missing) != 0 {
		t.Fatalf("必填已齐，missing 应为空: %v", missing)
	}
	missing = missingOf(fields, map[string]any{"name": "github"}, nil, "create")
	if strings.Join(missing, ",") != "transport,url" {
		t.Fatalf("missing 应为 transport,url，实得 %v", missing)
	}
}

func TestFormFillPathGuard(t *testing.T) {
	dir := t.TempDir()
	if err := guardFormFillPath(filepath.Join(dir, "README.md"), []string{dir}); err != nil {
		t.Fatalf("项目内文件应允许: %v", err)
	}
	if err := guardFormFillPath(filepath.Join(dir, ".env"), []string{dir}); err == nil {
		t.Fatal(".env 应拒绝")
	}
	if err := guardFormFillPath(filepath.Join(dir, ".env.local"), []string{dir}); err == nil {
		t.Fatal(".env.local 应拒绝")
	}
	if err := guardFormFillPath(filepath.Join(dir, "..", "outside.txt"), []string{dir}); err == nil {
		t.Fatal("项目外路径应拒绝")
	}
	if err := guardFormFillPath(filepath.Join(dir, "chonkpilot.db"), []string{dir}); err == nil {
		t.Fatal(".db 应拒绝")
	}
}

func TestFormFillFileFindRejectsContentScan(t *testing.T) {
	if err := guardFormFillFileFindArgs(map[string]any{
		"targets": []any{map[string]any{"root": "/tmp", "output": "dir"}},
	}); err != nil {
		t.Fatalf("列目录应允许: %v", err)
	}
	if err := guardFormFillFileFindArgs(map[string]any{
		"targets": []any{map[string]any{"root": "/tmp", "grep": "API_KEY"}},
	}); err == nil {
		t.Fatal("grep 内容检索应拒绝（避免扫到 .env 等敏感文件）")
	}
}

func TestFormFillURLGuard(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1/x",
		"http://localhost/x",
		"http://10.0.0.1/x",
		"file:///etc/passwd",
		"https://user:pass@example.com/x",
	} {
		if err := guardFormFillURL(raw); err == nil {
			t.Errorf("应拒绝 %s", raw)
		}
	}
	if err := guardFormFillURL("https://example.com/docs"); err != nil {
		t.Fatalf("公开 https 文档应允许: %v", err)
	}
}

// formFillStub 按请求次数返回不同 SSE：第 1 次工具调用 patch_formdata，第 2 次文本收尾。
func formFillStub(t *testing.T, toolArgs string) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&calls, 1)
		if current == 1 {
			llmSSE(w, []string{
				sseChunk(map[string]any{"content": ""}, ""),
				sseChunk(map[string]any{"tool_calls": []any{map[string]any{
					"index": 0, "id": "tc-form-1", "type": "function",
					"function": map[string]any{"name": "patch_formdata", "arguments": toolArgs},
				}}}, "tool_calls"),
			})
			return
		}
		llmSSE(w, []string{
			sseChunk(map[string]any{"content": "已收集名称与传输方式，请补充 URL。"}, ""),
			sseChunk(map[string]any{}, "stop"),
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestFormFillToolLoop(t *testing.T) {
	args := `{"patch":{"name":"github","transport":"stdio"},"message":"已填好启动方式。"}`
	llmSrv, calls := formFillStub(t, args)
	s := suggestServer(t, &suggestRec{}, llmSrv)

	res := formFillCall(t, s, map[string]any{
		"instance_id": "ins-test",
		"form_key":    "config.mcp",
		"mode":        "create",
		"form_fields": formFieldsForTest(),
		"values":      map[string]any{},
		"messages":    []any{map[string]any{"role": "user", "content": "连一个 GitHub MCP"}},
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("预期成功: %+v", res)
	}
	patch, _ := res["patch"].(map[string]any)
	if patch["name"] != "github" || patch["transport"] != "stdio" {
		t.Fatalf("patch 不符: %+v", patch)
	}
	missing := formFillMissingStrings(res)
	if len(missing) != 1 || missing[0] != "url" {
		t.Fatalf("missing 应为 [url]，实得 %#v", missing)
	}
	if atomic.LoadInt32(calls) < 2 {
		t.Fatalf("应有至少 2 次 LLM step，实得 %d", *calls)
	}
}

func formFillMissingStrings(res map[string]any) []string {
	switch value := res["missing"].(type) {
	case []string:
		return value
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func TestFormFillRejectsWriteTool(t *testing.T) {
	args := `{"targets":[{"path":"C:/x.txt"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 模型幻觉调用 file_write：服务端必须拒绝且不调 gateway。
		llmSSE(w, []string{
			sseChunk(map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": "tc-write", "type": "function",
				"function": map[string]any{"name": "file_write", "arguments": args},
			}}}, "tool_calls"),
		})
	}))
	t.Cleanup(srv.Close)
	s := suggestServer(t, &suggestRec{}, srv)
	res := formFillCall(t, s, map[string]any{
		"instance_id": "ins-test",
		"form_key":    "config.mcp",
		"form_fields": formFieldsForTest(),
		"messages":    []any{map[string]any{"role": "user", "content": "写文件"}},
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("写工具被拒不应使整个请求失败: %+v", res)
	}
	if patch, _ := res["patch"].(map[string]any); len(patch) != 0 {
		t.Fatalf("不应产生 patch: %+v", patch)
	}
}

func formFillCall(t *testing.T, s *Server, payload map[string]any) map[string]any {
	t.Helper()
	v := emitWait(t, s.bus, SubjectFormFill, jb(payload))
	if v.Err() != nil {
		t.Fatalf("form.fill 总线错误: %v", v.Err())
	}
	res, _ := v.Result.(map[string]any)
	if res == nil {
		t.Fatalf("form.fill 无结果信封（v.Result=%#v）", v.Result)
	}
	return res
}

func TestFormFillPromptReadable(t *testing.T) {
	s := &Server{}
	prompt := s.formFillPrompt("")
	if !strings.Contains(prompt, "patch_formdata") || !strings.Contains(prompt, "只读工具") {
		t.Fatalf("默认提示词缺少关键约束: %s", prompt)
	}
}
