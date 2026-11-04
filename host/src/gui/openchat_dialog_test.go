package gui

import "testing"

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
