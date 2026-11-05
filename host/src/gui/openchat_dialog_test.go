package gui

import (
	"encoding/json"
	"testing"
)

// TestChatWindowURL（G-105）：对话窗口 URL 路由 —— dialog_id 缺省 = 既有 URL 逐字节不变；
// 带 dialog_id = 追加转义后的 `dialog-id` 查询串（前端直连该 dialog，免 session→dialog 反查）。
func TestChatWindowURL(t *testing.T) {
	// 缺省路径：与既有实现完全一致（向后兼容）。
	if got, want := chatWindowURL("s-1", ""), appOrigin+"/?session-id=s-1#chat"; got != want {
		t.Fatalf("无 dialog_id 的 URL 应与既有一致：got %q want %q", got, want)
	}
	// 直开路径：追加 dialog-id。
	if got, want := chatWindowURL("s-1", "dg-9"), appOrigin+"/?session-id=s-1&dialog-id=dg-9#chat"; got != want {
		t.Fatalf("带 dialog_id 的 URL 不符：got %q want %q", got, want)
	}
	// 特殊字符需转义（session 与 dialog 各自 QueryEscape）。
	if got, want := chatWindowURL("a b", "d/g&x"), appOrigin+"/?session-id=a+b&dialog-id=d%2Fg%26x#chat"; got != want {
		t.Fatalf("URL 转义不符：got %q want %q", got, want)
	}
	// Ask 中心「聊一聊」：draft 可选，非空时追加转义后的 `draft` 查询串（前端挂载后注入）。
	if got, want := chatWindowURL("s-1", "dg-9", "hello world\n"), appOrigin+"/?session-id=s-1&dialog-id=dg-9&draft=hello+world%0A#chat"; got != want {
		t.Fatalf("draft URL 不符：got %q want %q", got, want)
	}
}

// TestAskCenterURLAndPayload：Ask 中心窗口 URL / 标题 / ask 载荷归并（2026-11-05 全局窗口）。
func TestAskCenterURLAndPayload(t *testing.T) {
	if got, want := askWindowURL(), appOrigin+"/#ask"; got != want {
		t.Fatalf("Ask 中心 URL 不符：got %q want %q", got, want)
	}
	if got := askWindowTitle(); got != "待办" {
		t.Fatalf("Ask 中心标题不符：%q", got)
	}
	if got := askIDOf([]byte(`{"ask_id":"ask-1","question":"q"}`)); got != "ask-1" {
		t.Fatalf("askIDOf = %q", got)
	}
	if got := askIDOf([]byte(`not-json`)); got != "" {
		t.Fatalf("非法 ask 载荷应返回空 id：%q", got)
	}
	raw := []byte(`{"ask_id":"ask-1","question":"q","options":["A"]}`)
	e, ok := askEventPayload(askEntry{askID: "ask-1", raw: raw, workDir: `C:\ws`, receivedAt: 123})
	if !ok {
		t.Fatal("askEventPayload 应成功")
	}
	var m map[string]any
	if err := json.Unmarshal(e, &m); err != nil {
		t.Fatalf("askEventPayload 非法 JSON: %v", err)
	}
	if m["ask_id"] != "ask-1" || m["work_dir"] != `C:\ws` || m["received_at"] != float64(123) {
		t.Fatalf("askEventPayload 归并不符：%v", m)
	}
}

// TestParseOpenChatPayload（G-105）：载荷 `{session_id, dialog_id?}` —— dialog_id 可选，
// 缺省/空载荷 = 零值（既有反查路径）；非法 JSON 与既有 `_ =` 口径一致（零值，不报错）。
func TestParseOpenChatPayload(t *testing.T) {
	sid, did := parseOpenChatPayload(`{"session_id":"s-1","dialog_id":"dg-1"}`)
	if sid != "s-1" || did != "dg-1" {
		t.Fatalf("双字段载荷解析不符: %q %q", sid, did)
	}
	sid, did = parseOpenChatPayload(`{"session_id":"s-2"}`)
	if sid != "s-2" || did != "" {
		t.Fatalf("缺省 dialog_id 应为空串: %q %q", sid, did)
	}
	sid, did = parseOpenChatPayload(`{}`)
	if sid != "" || did != "" {
		t.Fatalf("空载荷应为零值: %q %q", sid, did)
	}
	sid, did = parseOpenChatPayload(`not-json`)
	if sid != "" || did != "" {
		t.Fatalf("非法载荷应为零值: %q %q", sid, did)
	}
}
