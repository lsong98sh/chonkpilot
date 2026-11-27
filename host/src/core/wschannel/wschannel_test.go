package wschannel

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// dial 建一条真实 WS 连接（测试用；不引入 package 内客户端依赖）。
func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	return ws
}

func TestPublishAndBroadcast(t *testing.T) {
	ch := New(Options{
		Token: "t0k",
		OnPublish: func(topic, payload string) (any, []string) {
			if topic == "bad" {
				return nil, []string{"rejected"}
			}
			return map[string]any{"echo": payload}, nil
		},
	})
	if err := ch.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer ch.Close()
	if !strings.Contains(ch.URL(), "?token=t0k") {
		t.Fatalf("URL 缺令牌: %s", ch.URL())
	}

	ws := dial(t, ch.URL())
	defer func() { _ = ws.Close() }()

	// 入站发布 → 同 id 回包
	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"id":7,"type":"config-save","payload":"{\"a\":1}"}`)); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, data, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	var rep struct {
		ID     int64          `json:"id"`
		OK     bool           `json:"ok"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(data, &rep); err != nil || rep.ID != 7 || !rep.OK || rep.Result["echo"] != `{"a":1}` {
		t.Fatalf("reply=%s err=%v", data, err)
	}

	// 失败回包
	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"id":8,"type":"bad"}`)); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	_, data, _ = ws.ReadMessage()
	var bad struct {
		OK     bool     `json:"ok"`
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal(data, &bad); err != nil || bad.OK || len(bad.Errors) == 0 {
		t.Fatalf("bad reply=%s", data)
	}

	// 出站广播
	if !ch.Broadcast("llm-started", `{"turn":"t1"}`, "gui") {
		t.Fatal("有连接时 Broadcast 应返回 true")
	}
	_, data, err = ws.ReadMessage()
	if err != nil {
		t.Fatalf("read broadcast: %v", err)
	}
	var env struct {
		Type    string `json:"type"`
		Payload string `json:"payload"`
		Src     string `json:"src"`
	}
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "llm-started" || env.Payload != `{"turn":"t1"}` || env.Src != "gui" {
		t.Fatalf("broadcast=%s err=%v", data, err)
	}
}

func TestTokenAndNoClient(t *testing.T) {
	ch := New(Options{Token: "right", OnPublish: func(string, string) (any, []string) { return nil, nil }})
	if err := ch.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer ch.Close()

	// 无连接 → Broadcast false（调用方回落 Eval）
	if ch.Broadcast("x", "{}", "gui") {
		t.Fatal("无连接时 Broadcast 应返回 false")
	}
	// 错误令牌 → 握手失败
	bad := strings.Replace(ch.URL(), "token=right", "token=wrong", 1)
	if ws, _, err := websocket.DefaultDialer.Dial(bad, nil); err == nil {
		_ = ws.Close()
		t.Fatal("错误令牌应握手失败")
	}
	// 正确令牌 → 可连
	ws := dial(t, ch.URL())
	_ = ws.Close()
}

func TestCloseIsIdempotent(t *testing.T) {
	ch := New(Options{OnPublish: func(string, string) (any, []string) { return nil, nil }})
	if err := ch.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	ws := dial(t, ch.URL())
	if err := ch.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := ch.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	// 关闭后连接应收敛（读失败）
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := ws.ReadMessage(); err == nil {
		t.Fatal("Close 后连接应断开")
	}
}