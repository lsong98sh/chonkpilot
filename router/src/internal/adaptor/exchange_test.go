// 出网共用件白盒：`Exchange.PostJSON` 的响应体形态判定。
//
// 判定口径：SSE 仅由 `Content-Type: text/event-stream` 决定；其它类型一律按单发 JSON 整体交付，
// 不做体内容嗅探（未声明 SSE 的流式端点视为协议违规）。
package adaptor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPostJSONSSEWithoutContentType：未声明 `text/event-stream` → 不嗅探，整体单发交付。
func TestPostJSONSSEWithoutContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("data: {\"a\":1}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	ex := NewExchange(nil, 0, 0)
	var got []string
	err := ex.PostJSON(context.Background(), srv.URL, nil, map[string]any{"stream": true}, func(payload []byte) error {
		got = append(got, string(payload))
		return nil
	})
	if err != nil {
		t.Fatalf("PostJSON: %v", err)
	}
	if len(got) != 1 || got[0] != "data: {\"a\":1}\n\ndata: [DONE]" {
		t.Fatalf("未声明 SSE 应整体单发交付，载荷=%q", got)
	}
}

// TestPostJSONEventLinesWithoutContentType：`event:` 体同样不嗅探，整体单发。
func TestPostJSONEventLinesWithoutContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("event: ping\ndata: {\"b\":2}\n\n"))
	}))
	defer srv.Close()

	ex := NewExchange(nil, 0, 0)
	var got []string
	if err := ex.PostJSON(context.Background(), srv.URL, nil, map[string]any{}, func(payload []byte) error {
		got = append(got, string(payload))
		return nil
	}); err != nil {
		t.Fatalf("PostJSON: %v", err)
	}
	if len(got) != 1 || got[0] != "event: ping\ndata: {\"b\":2}" {
		t.Fatalf("未声明 SSE 应整体单发交付，载荷=%q", got)
	}
}

// TestPostJSONOneShotJSON：非 SSE（体以 `{` 开头）→ 整体单发回调一次（忽略 stream=true 的端点）。
func TestPostJSONOneShotJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(` {"ok":true} `))
	}))
	defer srv.Close()

	ex := NewExchange(nil, 0, 0)
	var got []string
	if err := ex.PostJSON(context.Background(), srv.URL, nil, map[string]any{}, func(payload []byte) error {
		got = append(got, string(payload))
		return nil
	}); err != nil {
		t.Fatalf("PostJSON: %v", err)
	}
	if len(got) != 1 || got[0] != `{"ok":true}` {
		t.Fatalf("单发载荷=%q want [\"{\\\"ok\\\":true}\"]（去首尾空白）", got)
	}
}
