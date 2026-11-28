// ws.go：WebSocket 传输后端（S1，2026-11-27）。
//
// 只换载体，不改语义：一条 WS 文本消息 = 一帧（仍是行分隔 JSON 的同一 Frame），
// 因此 Call / 事件 / 慢消费者丢帧 / 身份校验与 uds|tcp 完全一致。
//
//   - 监听：`Addr` = `host:port`，路径固定 `/ws`；
//   - 连接：`Addr` = `ws://host:port/ws`（只给 `host:port` 时自动补 `ws://` 与前缀）；
//   - 身份：`Token` 非空时监听侧要求 `Authorization: Bearer <token>`（浏览器可用 `?token=`）；
//     通过后仍可叠加 `Authenticator`（拿到的 net.Conn 即 WS 适配器）；
//   - 保活：服务端每 `wsPingInterval` 发 ping，`wsReadIdle` 内无任何入站（含 pong）即断开。
//
// 说明：本后端不承担 broker 语义（连接之间不转发）；重连不补发、不保证顺序，与总线口径一致。
package protocol

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// BackendWS 是 WebSocket 后端。
const BackendWS Backend = "ws"

// 默认路径与保活参数（S1 固定值；需要调参时再加 Options 字段）。
const (
	wsPath         = "/ws"
	wsPingInterval = 25 * time.Second
	wsReadIdle     = 60 * time.Second
	wsWriteWait    = 10 * time.Second
)

// wsConn 把一条 WebSocket 连接适配成 net.Conn：
//   - Read 把「消息边界」翻译成换行：消息末尾无 '\n' 时补一个，使上层 readFrame 行为不变；
//   - Write 每次调用 = 一条文本消息（上层 write 已自带 '\n'）。
type wsConn struct {
	ws  *websocket.Conn
	max int // 单条消息上限（0 = 不限，仅测试用）

	rmu     sync.Mutex
	cur     io.Reader
	needNL  bool
	lastNL  bool
	wmu     sync.Mutex
	stopped chan struct{}
	once    sync.Once
}

func newWSConn(o Options, ws *websocket.Conn) *wsConn {
	c := &wsConn{ws: ws, max: o.MaxFrameBytes, stopped: make(chan struct{})}
	_ = ws.SetReadDeadline(time.Now().Add(wsReadIdle))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(wsReadIdle))
	})
	go c.keepalive()
	return c
}

// keepalive 定时发 ping；连接关闭即退出（写失败同样退出，读侧会因 deadline/EOF 收敛）。
func (c *wsConn) keepalive() {
	t := time.NewTicker(wsPingInterval)
	defer t.Stop()
	for {
		select {
		case <-c.stopped:
			return
		case <-t.C:
			_ = c.ws.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if err := c.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteWait)); err != nil {
				return
			}
			_ = c.ws.SetWriteDeadline(time.Time{})
		}
	}
}

func (c *wsConn) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for {
		if c.needNL {
			c.needNL = false
			if len(p) == 0 {
				return 0, nil
			}
			p[0] = '\n'
			return 1, nil
		}
		if c.cur == nil {
			_, r, err := c.ws.NextReader()
			if err != nil {
				return 0, err
			}
			c.cur = r
			c.lastNL = false
		}
		n, err := c.cur.Read(p)
		if n > 0 {
			c.lastNL = p[n-1] == '\n'
			return n, nil
		}
		if err == io.EOF {
			c.cur = nil
			c.needNL = !c.lastNL
			continue
		}
		if err != nil {
			c.cur = nil
			return 0, err
		}
	}
}

func (c *wsConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	// 对端不读时写不能永久阻塞（与 uds/tcp 的 WriteTimeout 口径一致）。
	_ = c.ws.SetWriteDeadline(time.Now().Add(wsWriteWait))
	if err := c.ws.WriteMessage(websocket.TextMessage, p); err != nil {
		return 0, err
	}
	_ = c.ws.SetWriteDeadline(time.Time{})
	return len(p), nil
}

func (c *wsConn) Close() error {
	c.once.Do(func() { close(c.stopped) })
	return c.ws.Close()
}

func (c *wsConn) LocalAddr() net.Addr  { return c.ws.LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr { return c.ws.RemoteAddr() }

func (c *wsConn) SetDeadline(t time.Time) error {
	if err := c.ws.SetReadDeadline(t); err != nil {
		return err
	}
	return c.ws.SetWriteDeadline(t)
}

func (c *wsConn) SetReadDeadline(t time.Time) error  { return c.ws.SetReadDeadline(t) }
func (c *wsConn) SetWriteDeadline(t time.Time) error { return c.ws.SetWriteDeadline(t) }

// ── 监听 / 连接 ────────────────────────────────────────────────────

// wsEndpoint 复用 endpoint 的连接登记与关闭语义，只把 Accept 来源换成 HTTP upgrade。
type wsEndpoint struct {
	*endpoint
	srv *http.Server
}

func listenWS(o Options) (Endpoint, error) {
	ln, err := net.Listen("tcp", o.Addr)
	if err != nil {
		return nil, fmt.Errorf("transport: listen ws %s: %w", o.Addr, err)
	}
	ep := &endpoint{opts: o, ln: ln, acceptQ: make(chan Conn, o.MaxConns), closed: make(chan struct{})}
	up := websocket.Upgrader{
		ReadBufferSize:  64 << 10,
		WriteBufferSize: 64 << 10,
		// 边界在 token 与订阅校验，不在 Origin；本机浏览器窗口的 Origin 不可枚举。
		CheckOrigin: func(*http.Request) bool { return true },
	}
	mux := http.NewServeMux()
	mux.HandleFunc(wsPath, func(w http.ResponseWriter, r *http.Request) {
		if !wsAuthorized(o.Token, r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if ep.count() >= o.MaxConns {
			http.Error(w, "too many connections", http.StatusTooManyRequests)
			return
		}
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			o.logf("transport: ws upgrade: %v", err)
			return
		}
		p := NilPrincipal
		if o.Authenticator != nil {
			pp, aerr := o.Authenticator(newWSConn(o, ws))
			if aerr != nil {
				o.logf("transport: ws auth: %v", aerr)
				_ = ws.Close()
				return
			}
			p = pp
		}
		c := newConn(o, newWSConn(o, ws), p)
		ep.mu.Lock()
		if ep.conns == nil {
			ep.conns = make(map[*conn]struct{})
		}
		ep.conns[c] = struct{}{}
		ep.mu.Unlock()
		c.onClose = func() {
			ep.mu.Lock()
			delete(ep.conns, c)
			ep.mu.Unlock()
		}
		c.start()
		select {
		case ep.acceptQ <- c:
		case <-ep.closed:
			_ = c.Close()
		}
	})
	srv := &http.Server{Handler: mux}
	go func() {
		if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			o.logf("transport: ws serve: %v", serr)
		}
	}()
	return &wsEndpoint{endpoint: ep, srv: srv}, nil
}

// wsAuthorized 校验 token：支持 `Authorization: Bearer`（本进程客户端）与 `?token=`（浏览器）。
// Token 为空 = 不校验（仅限显式选择，默认由装配方注入）。
func wsAuthorized(token string, r *http.Request) bool {
	if token == "" {
		return true
	}
	got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

func (e *wsEndpoint) Close() error {
	// 先关 endpoint：closed 通道关闭后，仍在 upgrade 回调里等 acceptQ 的 goroutine 立即退出，
	// 否则 Shutdown 会等满 3s 才放弃。
	err := e.endpoint.Close()
	if e.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = e.srv.Shutdown(ctx)
		cancel()
	}
	return err
}

func dialWS(ctx context.Context, o Options) (Conn, error) {
	url := o.Addr
	if !strings.HasPrefix(url, "ws://") && !strings.HasPrefix(url, "wss://") {
		url = "ws://" + url + wsPath
	}
	d := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   64 << 10,
		WriteBufferSize:  64 << 10,
	}
	h := http.Header{}
	if o.Token != "" {
		h.Set("Authorization", "Bearer "+o.Token)
	}
	ws, _, err := d.DialContext(ctx, url, h)
	if err != nil {
		return nil, err
	}
	c := newConn(o, newWSConn(o, ws), NilPrincipal)
	c.start()
	return c, nil
}