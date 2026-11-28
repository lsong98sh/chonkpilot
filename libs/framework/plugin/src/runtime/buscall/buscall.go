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
	// 无 result/error 的 `{req_id, ok:true}` 也是**有效应答**（2026-11-21）：
	// 服务端成功的空返回（如前置钩子放行、注销确认）旧 promise 语义 = `Value{Result:nil}`。
	// 若这里丢弃，调用方会一直等到超时（实测：history 前置钩子放行被误判为
	// 「无应答（超时）」→ gateway 拒绝工具调用）。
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
//
// ctx 取消传播（2026-11-20）：客户端把有效截止时间（ctx deadline 与 timeout 的较早者）
// 写入载荷 `deadline_ms`（unix 毫秒）；服务端 handler / 总线派发可据此恢复取消语义
// （fire-and-forget 发布本身不再携带 ctx——promise 退场的代价由信封字段补回）。
// 客户端本地仍以 ctx/timeout 收敛（不等服务端自觉）。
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
	// deadline 注入：ctx deadline（若有）与本次 timeout 的较早者。
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if _, exists := payload["deadline_ms"]; !exists {
		payload["deadline_ms"] = deadline.UnixMilli()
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

	// 取消传播（Cancel 型 ctx）：放弃等待时向同主题发取消信封（deadline 型由
	// deadline_ms 字段承载）。服务端订阅方可据此中止处理（fire-and-forget 发布
	// 不携带 ctx——promise 退场的取消语义由信封补回）。
	//
	// watcher 必须在 Publish **之前**启动：Publish 是同步派发——若 handler 在
	// 处理期间阻塞（如桥转发的长调用），后启动的 watcher 的 Publish 仍可达
	// （总线 dispatch 无互斥，多路 Publish 并发派发），但若调用 goroutine 自身
	// 阻塞在 Publish 内（无 deadline 的极端情形），先启动才能保证取消信封发出。
	stopCancelNotify := make(chan struct{})
	defer close(stopCancelNotify)
	cancelSent := make(chan struct{}, 1)
	go func() {
		select {
		case <-ctx.Done():
			if ctx.Err() == context.Canceled {
				if raw, merr := json.Marshal(map[string]any{"req_id": reqID, "cancel": true}); merr == nil {
					_ = c.bus.Publish(topic, raw)
				}
			}
			select {
			case cancelSent <- struct{}{}:
			default:
			}
		case <-stopCancelNotify:
		}
	}()

	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if err := c.bus.Publish(topic, b); err != nil {
		return nil, err
	}
	// 防孤儿信封：请求发布失败（无订阅方应答）时 watcher 已触发则等它发完再返回，
	// 避免调用方退出后 cancel 信封落空（本客户端 Close 不影响信封——Publish 只依赖总线）。
	select {
	case <-cancelSent:
	case <-ctx.Done():
	default:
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
