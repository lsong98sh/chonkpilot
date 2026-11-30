// Package wschannel 是**前端 ↔ 宿主**的 WebSocket 消息通道（S3，2026-11-27）。
//
// 只搬信封，不问语义：
//   - 入站（前端 → 宿主）：`{"id":1,"type":"<topic>","payload":"<JSON 文本>"}`，
//     宿主处理后回 `{"id":1,"ok":true,"result":<任意>,"errors":[...]}`（同 POST /publish 回包）；
//   - 出站（宿主 → 前端）：`{"type":"<事件>","payload":"<JSON 文本>","src":"gui"}`（同 Eval 信封）。
//
// 与 `Plugin/协议` 的区别：那是进程间帧（req/res/evt/ctl）；本通道只服务 WebView 前端，
// 载荷就是现有 `/publish` 与 `emitRemote` 的形状，便于前端在同一处切换传输。
//
// 语义（总线口径一致）：不重放、不保证顺序；无客户端 → Broadcast 返回 false（调用方回落 Eval）。
//
// 2026-11-28（单通道并发化）：读循环只解析/入队，入站 handler 由连接内工作池异步执行——
// 慢 handler（插件 RPC / 冷启动查询等）不再阻塞同连接后续消息；回包按 id 对应，允许乱序。
package wschannel

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	path          = "/ws"
	pingInterval  = 25 * time.Second
	readIdle      = 60 * time.Second
	writeWait     = 10 * time.Second
	maxFrameBytes = 8 << 20

	// 单连接入站发布的工作池：读循环只解析/入队，handler 由工作协程异步执行。
	// 目的：慢 handler（插件 RPC / 冷启动查询等可达数秒）不再**阻塞同连接后续消息**——
	// 这正是「拖拽时文件操作要等状态探测/插件 badge」的根因。回包按 id 对应，允许乱序；
	// 单连接内不保证处理顺序（与包注释「不保证顺序」一致），有依赖的调用由前端 await 串行。
	publishWorkers = 4
	publishQueue   = 64
)

// Options 是通道构造参数。
type Options struct {
	Addr  string // 监听地址（`127.0.0.1:0` = 系统分配端口）
	Token string // 非空 = 握手校验（`Authorization: Bearer` 或 `?token=`）
	// OnPublish 处理一条入站发布（与 POST /publish 同语义）；返回值 = 回包 result，
	// errors 非空 = 失败；codes = 稳定错误码（与 errors 同序，可空）。
	OnPublish func(topic, payloadJSON string) (result any, errors []string, codes []string)
	Logf      func(format string, args ...any)
}

// Channel 是单个窗口的消息通道（并发安全）。
type Channel struct {
	opts Options
	srv  *http.Server
	ln   net.Listener

	mu      sync.Mutex
	conns   map[*wsClient]struct{}
	started bool
	closed  bool
}

// wsClient 是单连接包装：**写必须串行**（gorilla 不允许并发写；Broadcast 与 reply 来自不同
// goroutine，并发写会直接断开连接 —— 2026-11-27 冒烟实测）。pong/ping 走 WriteControl，可并发。
type wsClient struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *wsClient) write(b []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(writeWait))
	return c.ws.WriteMessage(websocket.TextMessage, b)
}

// New 构造（不监听）。
func New(o Options) *Channel {
	if o.Addr == "" {
		o.Addr = "127.0.0.1:0"
	}
	return &Channel{opts: o, conns: map[*wsClient]struct{}{}}
}

func (c *Channel) logf(format string, args ...any) {
	if c.opts.Logf != nil {
		c.opts.Logf(format, args...)
	}
}

// Start 监听 loopback（非阻塞）。
func (c *Channel) Start() error {
	ln, err := net.Listen("tcp", c.opts.Addr)
	if err != nil {
		return fmt.Errorf("wschannel: listen %s: %w", c.opts.Addr, err)
	}
	up := websocket.Upgrader{
		ReadBufferSize:  16 << 10,
		WriteBufferSize: 16 << 10,
		// 边界 = 令牌（本机 + 每窗口随机）；虚拟源 Origin 不可枚举。
		CheckOrigin: func(*http.Request) bool { return true },
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if !authorized(c.opts.Token, r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ws, uerr := up.Upgrade(w, r, nil)
		if uerr != nil {
			c.logf("wschannel: upgrade: %v", uerr)
			return
		}
		wc := &wsClient{ws: ws}
		c.add(wc)
		c.serve(wc)
	})
	c.srv = &http.Server{Handler: mux}
	c.ln = ln
	c.mu.Lock()
	c.started = true
	c.mu.Unlock()
	go func() {
		if serr := c.srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			c.logf("wschannel: serve: %v", serr)
		}
	}()
	return nil
}

// URL 返回前端可直连的地址（含令牌；空令牌 = 不带 query）。
func (c *Channel) URL() string {
	c.mu.Lock()
	ln := c.ln
	c.mu.Unlock()
	if ln == nil {
		return ""
	}
	u := "ws://" + ln.Addr().String() + path
	if c.opts.Token != "" {
		u += "?token=" + c.opts.Token
	}
	return u
}

// Broadcast 把宿主事件推给本窗口全部连接；无连接 → false（调用方回落 Eval）。
func (c *Channel) Broadcast(typ, payloadJSON, src string) bool {
	if strings.TrimSpace(typ) == "" {
		return false
	}
	env, err := json.Marshal(map[string]string{"type": typ, "payload": payloadJSON, "src": src})
	if err != nil {
		return false
	}
	c.mu.Lock()
	conns := make([]*wsClient, 0, len(c.conns))
	for wc := range c.conns {
		conns = append(conns, wc)
	}
	c.mu.Unlock()
	if len(conns) == 0 {
		return false
	}
	sent := false
	for _, wc := range conns {
		if wc.write(env) == nil {
			sent = true
		}
	}
	return sent
}

// Close 关闭监听与全部连接（幂等）。
func (c *Channel) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	conns := make([]*wsClient, 0, len(c.conns))
	for wc := range c.conns {
		conns = append(conns, wc)
	}
	c.conns = map[*wsClient]struct{}{}
	srv := c.srv
	c.mu.Unlock()
	for _, wc := range conns {
		_ = wc.ws.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	return nil
}

func (c *Channel) add(wc *wsClient) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = wc.ws.Close()
		return
	}
	c.conns[wc] = struct{}{}
	c.mu.Unlock()
}

func (c *Channel) remove(wc *wsClient) {
	c.mu.Lock()
	delete(c.conns, wc)
	c.mu.Unlock()
}

// serve 是单连接循环：读入站发布 → **入队** → 工作池异步 OnPublish → 回包；ping 保活。
//
// 读循环**不执行 handler**：慢 handler 只占工作协程，不阻塞后续入站消息。队列满时回
// `publish_busy`（fail-closed，不无限堆积）。回包按 id 对应，允许与请求顺序不同。
func (c *Channel) serve(wc *wsClient) {
	ws := wc.ws
	defer func() {
		c.remove(wc)
		_ = ws.Close()
	}()
	_ = ws.SetReadDeadline(time.Now().Add(readIdle))
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(readIdle)) })
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(pingInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait)); err != nil {
					return
				}
			}
		}
	}()

	// 工作池：与读循环分离；连接关闭时 close(jobs) → worker 泄漏不会发生（在飞 handler 结束后退出）。
	jobs := make(chan inFrame, publishQueue)
	defer close(jobs)
	for i := 0; i < publishWorkers; i++ {
		go func() {
			for j := range jobs {
				res, errs, codes := c.opts.OnPublish(j.typ, j.payload)
				c.reply(wc, j.id, res, errs, codes)
			}
		}()
	}

	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var in struct {
			ID      int64  `json:"id"`
			Type    string `json:"type"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(data, &in); err != nil {
			c.reply(wc, 0, nil, []string{"bad_frame: " + err.Error()}, nil)
			continue
		}
		if in.Type == "" {
			c.reply(wc, in.ID, nil, []string{"type required"}, nil)
			continue
		}
		if c.opts.OnPublish == nil {
			c.reply(wc, in.ID, nil, []string{"publish_unavailable"}, nil)
			continue
		}
		select {
		case jobs <- inFrame{id: in.ID, typ: in.Type, payload: in.Payload}:
		default:
			c.reply(wc, in.ID, nil, []string{"publish_busy"}, nil)
		}
	}
}

// inFrame 是一条待处理的入站发布（读循环 → 工作池）。
type inFrame struct {
	id      int64
	typ     string
	payload string
}

func (c *Channel) reply(wc *wsClient, id int64, result any, errs, codes []string) {
	out := map[string]any{"id": id, "ok": len(errs) == 0}
	if result != nil {
		out["result"] = result
	}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	if len(codes) > 0 {
		out["error_codes"] = codes
	}
	b, err := json.Marshal(out)
	if err != nil {
		return
	}
	_ = wc.write(b)
}

// authorized 校验令牌：`Authorization: Bearer`（本进程客户端）或 `?token=`（浏览器）。
func authorized(token string, r *http.Request) bool {
	if token == "" {
		return true
	}
	got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}
