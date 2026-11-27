package protocol

import (
	"strings"

	"github.com/gorilla/websocket"
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestTransportMatrix(t *testing.T) {
	t.Run("ws", func(t *testing.T) { testTransport(t, BackendWS) })
}

func testTransport(t *testing.T, backend Backend) {
	t.Helper()
	addr := "127.0.0.1:0"
	ep, err := Listen(Options{
		Backend: backend,
		Addr:    addr,
		Authenticator: func(_ net.Conn) (Principal, error) {
			return Principal{ID: "tester"}, nil
		},
	})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ep.Close()

	dialAddr := ep.Addr()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cli, err := Dial(ctx, Options{Backend: backend, Addr: dialAddr})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer cli.Close()

	type accepted struct {
		c   Conn
		err error
	}
	ch := make(chan accepted, 1)
	go func() {
		c, err := ep.Accept()
		ch <- accepted{c, err}
	}()
	a := <-ch
	if a.err != nil {
		t.Fatalf("accept: %v", a.err)
	}
	srv := a.c
	defer srv.Close()

	if got := srv.Principal().ID; got != "tester" {
		t.Fatalf("principal=%q", got)
	}
	if cli.Remote() == "" || srv.Remote() == "" {
		t.Fatalf("remote addr empty")
	}

	// 客户端 → 服务端事件
	if err := cli.Send(Frame{Kind: KindEvt, Name: "hello", Payload: json.RawMessage(`{"n":1}`)}); err != nil {
		t.Fatalf("send evt: %v", err)
	}
	f, err := srv.Recv()
	if err != nil {
		t.Fatalf("recv evt: %v", err)
	}
	if f.Kind != KindEvt || f.Name != "hello" || string(f.Payload) != `{"n":1}` {
		t.Fatalf("unexpected frame: %+v", f)
	}

	// 服务端 → 客户端事件
	if err := srv.Send(Frame{Kind: KindEvt, Name: "down", Payload: json.RawMessage(`{"ok":true}`)}); err != nil {
		t.Fatalf("send down: %v", err)
	}
	f, err = cli.Recv()
	if err != nil || f.Name != "down" {
		t.Fatalf("recv down: %+v %v", f, err)
	}

	// 客户端 Call → 服务端应答
	go func() {
		req, rerr := srv.Recv()
		if rerr != nil {
			return
		}
		_ = srv.Send(Frame{Kind: KindRes, ID: req.ID, OK: true, Result: map[string]any{"pong": true}})
	}()
	res, err := cli.Call(ctx, "plugin.sys.ping", map[string]any{"x": 1})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !res.OK || res.Value == nil {
		t.Fatalf("call result: %+v", res)
	}

	// 服务端 Call → 客户端应答
	go func() {
		req, rerr := cli.Recv()
		if rerr != nil {
			return
		}
		_ = cli.Send(Frame{Kind: KindRes, ID: req.ID, OK: true, Result: "ok"})
	}()
	res, err = srv.Call(ctx, "plugin/v1/thing", nil)
	if err != nil || !res.OK || res.Value != "ok" {
		t.Fatalf("reverse call: %+v %v", res, err)
	}
}

// TestConnWriteTimeout：对端不读时单帧写必须按 WriteTimeout 失败，而不是永久阻塞
// （2026-11-17；评审 finding 13）。
func TestConnWriteTimeout(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	defer func() { _ = b.Close() }()

	c := newConn(Options{WriteTimeout: 50 * time.Millisecond}, a, NilPrincipal)
	start := time.Now()
	err := c.Send(Frame{Kind: KindReq, ID: 1, Name: "plugin.tool.call"})
	if err == nil {
		t.Fatal("对端不读时写应超时失败")
	}
	if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("err = %v，期望 net.Error timeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("写超时收敛过慢: %s", elapsed)
	}
}

// TestWSRequiresToken：ws 监听的 Bearer token 校验（含浏览器的 ?token= 形态）。
func TestWSRequiresToken(t *testing.T) {
	ep, err := Listen(Options{Backend: BackendWS, Addr: "127.0.0.1:0", Token: "s3cret"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ep.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := Dial(ctx, Options{Backend: BackendWS, Addr: ep.Addr(), Token: "wrong"}); err == nil {
		t.Fatal("错误 token 应握手失败")
	}
	cli, err := Dial(ctx, Options{Backend: BackendWS, Addr: ep.Addr(), Token: "s3cret"})
	if err != nil {
		t.Fatalf("正确 token 应连接成功: %v", err)
	}
	defer cli.Close()
}

// TestWSMessageBoundaryIsFrame：对端一条 WS 消息不带换行时，适配器按消息边界补 '\n'，
// 上层 readFrame 的"行 = 帧"语义不变（浏览器/脚本可直接发 JSON 原文）。
func TestWSMessageBoundaryIsFrame(t *testing.T) {
	ep, err := Listen(Options{Backend: BackendWS, Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ep.Close()

	url := "ws://" + ep.Addr() + wsPath
	ws, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("raw dial: %v", err)
	}
	defer func() { _ = ws.Close() }()
	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"k":"evt","name":"raw"}`)); err != nil {
		t.Fatalf("raw write: %v", err)
	}

	type accepted struct {
		c   Conn
		err error
	}
	ch := make(chan accepted, 1)
	go func() {
		c, cerr := ep.Accept()
		ch <- accepted{c, cerr}
	}()
	a := <-ch
	if a.err != nil {
		t.Fatalf("accept: %v", a.err)
	}
	defer a.c.Close()
	f, err := a.c.Recv()
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	if f.Kind != KindEvt || f.Name != "raw" {
		t.Fatalf("frame=%+v", f)
	}
}

// TestWSLargeFrame：1 MiB payload 单帧往返（消息边界 + MaxFrameBytes 口径一致）。
func TestWSLargeFrame(t *testing.T) {
	ep, err := Listen(Options{Backend: BackendWS, Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ep.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cli, err := Dial(ctx, Options{Backend: BackendWS, Addr: ep.Addr()})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer cli.Close()
	srv, err := ep.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	defer srv.Close()

	body := strings.Repeat("x", 1<<20)
	if err := cli.Send(Frame{Kind: KindEvt, Name: "big", Payload: json.RawMessage(`"` + body + `"`)}); err != nil {
		t.Fatalf("send: %v", err)
	}
	f, err := srv.Recv()
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	if f.Name != "big" || len(f.Payload) < 1<<20 {
		t.Fatalf("payload len=%d", len(f.Payload))
	}
}
