// Package buscall 是「同主题 req_id 回执」的请求-应答客户端（总线 promise 化退场后的
// 唯一请求-应答机制，2026-11-19；镜像 framework host/core/buscall——plugin 模块不依赖
// host 模块，插件侧自带同一实现，行为口径一致）。
//
// 信封：请求载荷带 `req_id`；应答 `{req_id, ok, result|error}` 发布回**同一主题**。
// 每 Client 一条长驻 ">" 订阅按 req_id 路由（不再每次调用临时 On/Off）。
package buscall

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// DefaultTimeout 是单次调用的缺省超时。
const DefaultTimeout = 3 * time.Second

type envelope struct {
	ReqID  string          `json:"req_id"`
	OK     *bool           `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

type reply struct {
	result any
	err    error
}

// Client 是同主题 req_id 回执的调用端。
type Client struct {
	bus  bus.Bus
	sub  bus.Sub
	mu   sync.Mutex
	wait map[string]chan reply
}

// New 构造调用端（bus nil → 恒 ErrNoBus）。
func New(b bus.Bus) *Client {
	c := &Client{bus: b, wait: make(map[string]chan reply)}
	if b == nil {
		return c
	}
	sub, err := b.On(">", 100, func(_ context.Context, _ string, v *bus.Value) error {
		c.dispatch(v)
		return nil
	})
	if err != nil {
		c.bus = nil
		return c
	}
	c.sub = sub
	return c
}

func (c *Client) dispatch(v *bus.Value) {
	if v == nil || len(v.Payload) == 0 {
		return
	}
	var env envelope
	if json.Unmarshal(v.Payload, &env) != nil || env.ReqID == "" || env.OK == nil {
		return
	}
	if env.Result == nil && env.Error == "" {
		return
	}
	c.mu.Lock()
	ch, ok := c.wait[env.ReqID]
	c.mu.Unlock()
	if !ok {
		return
	}
	var r reply
	if *env.OK {
		if len(env.Result) > 0 && string(env.Result) != "null" {
			var res any
			if json.Unmarshal(env.Result, &res) == nil {
				r.result = res
			}
		}
	} else {
		msg := env.Error
		if msg == "" {
			msg = "buscall: 应答失败（无 error 字段）"
		}
		r.err = &errorString{msg}
	}
	select {
	case ch <- r:
	default:
	}
}

type errorString struct{ s string }

func (e *errorString) Error() string { return e.s }

// Call 发请求并等应答（payload 注入 req_id 后 Publish；应答按 req_id 路由回来）。
func (c *Client) Call(ctx context.Context, topic string, payload map[string]any) (any, error) {
	return c.CallWithTimeout(ctx, DefaultTimeout, topic, payload)
}

// CallWithTimeout 同 Call，覆盖超时（<=0 = DefaultTimeout）。
func (c *Client) CallWithTimeout(ctx context.Context, timeout time.Duration, topic string, payload map[string]any) (any, error) {
	if c == nil || c.bus == nil {
		return nil, ErrNoBus
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if payload == nil {
		payload = map[string]any{}
	}
	reqID, _ := payload["req_id"].(string)
	if reqID == "" {
		reqID = nextReqID()
		payload["req_id"] = reqID
	}
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.wait == nil {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.wait[reqID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.wait, reqID)
		c.mu.Unlock()
	}()

	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if err := c.bus.Publish(topic, b); err != nil {
		return nil, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.result, r.err
	case <-timer.C:
		return nil, &TimeoutError{Topic: topic}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close 关闭客户端（幂等）。
func (c *Client) Close() {
	if c == nil || c.sub == nil {
		return
	}
	_ = c.sub.Unsubscribe()
	c.sub = nil
	c.mu.Lock()
	if c.wait != nil {
		c.wait = make(map[string]chan reply)
	}
	c.mu.Unlock()
}

var (
	// ErrNoBus 总线未装配 / 订阅失败。
	ErrNoBus = &errorString{"buscall: 总线不可用"}
	// ErrClosed 客户端已关闭。
	ErrClosed = &errorString{"buscall: 客户端已关闭"}
)

// TimeoutError 应答超时。
type TimeoutError struct{ Topic string }

func (e *TimeoutError) Error() string { return "buscall: " + e.Topic + " 无应答（超时）" }

// nextReqID 生成请求 id（进程内自增；同进程唯一即可）。
var reqSeq int64

func nextReqID() string {
	return time.Now().UTC().Format("20060102T150405") + "-" + itoa(atomic.AddInt64(&reqSeq, 1))
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
