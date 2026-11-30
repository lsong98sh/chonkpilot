// Package buscall 是「同主题 req_id 回执」的请求-应答客户端（总线 promise 化退场后的
// 唯一请求-应答机制，2026-11-19）。
//
// 背景：总线 Emit().Wait()（订阅者写回 Value.Result 的 promise 语义）已整体删除——
// 请求-应答统一为 61 契约既有口径：**请求载荷带 `req_id`，应答 `{req_id, ok, result|error}`
// 发布回同一主题**（persist.replyID / gateway / llm-server 方法面全部已是这个信封）。
// 本包把 dataclient.go / bridge/data.go / plugins.EmitData 三份重复实现收敛为一个
// 长驻订阅版本：**每 Client 一条主题订阅**（不再每次调用临时 On/Off——订阅表不抖动），
// req_id 路由到等待者；跨进程 / hub 转发下客户端只看到 pub/sub 两个原语。
//
// 信封判定与 persist.isLoopbackReply 同口径：顶层 `ok`（bool 指针区分「无键」与「false」）
// 且带 `result` / `error` 之一的才是应答；业务载荷恰好含顶层 ok 的请求不会被误判。
//
// 用法：
//
//	c := buscall.New(bus)            // 构造（每客户端一次）
//	res, err := c.Call(ctx, "data-user-config-load", map[string]any{"id": "llms"})
//	// res = 应答的 result 载荷（map）；失败/超时 → error
//
// 超时：默认 DefaultTimeout（3s，对齐 dataTimeout/dataReqTimeout）；调用方可
// WithTimeout 覆盖（长等待能力如 agent.delegate 自定）。Close 幂等（退订）。
package buscall

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/idgen"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// DefaultTimeout 是单次调用的缺省超时（应答方同进程微秒级；跨进程 / 冷启动留裕量）。
const DefaultTimeout = 3 * time.Second

// envelope 是同主题应答信封（与 persist.replyID / gateway 方法面回执同形状）。
type envelope struct {
	ReqID      string          `json:"req_id"`
	OK         *bool           `json:"ok"`
	Result     json.RawMessage `json:"result"`
	Error      string          `json:"error"`
	ErrorCodes []string        `json:"error_codes,omitempty"`
}

// reply 是一次调用的内部结果。
type reply struct {
	result any
	err    error
}

// Client 是同主题 req_id 回执的调用端（每客户端一条订阅，按 req_id 路由）。
type Client struct {
	bus  mq.Bus
	sub  mq.Sub
	mu   sync.Mutex
	wait map[string]chan reply
}

// New 构造调用端（订阅表由调用方持有总线生命周期；bus nil → 恒返回 ErrNoBus）。
func New(bus mq.Bus) *Client {
	c := &Client{bus: bus, wait: make(map[string]chan reply)}
	if bus == nil {
		return c
	}
	// order=100：应答订阅在业务订阅者之后（请求载荷无顶层 ok → 应答分支不处理）。
	// 通配 ">" 覆盖所有主题：一条订阅服务全部调用目标。
	sub, err := bus.On(">", 100, func(_ context.Context, _ string, v *mq.Value) error {
		c.dispatch(v)
		return nil
	})
	if err != nil {
		c.bus = nil // 订阅失败：降级为不可用（Call 恒 ErrNoBus）
		return c
	}
	c.sub = sub
	return c
}

// dispatch 按信封路由应答到等待者（无 req_id / 非应答形状 → 忽略）。
func (c *Client) dispatch(v *mq.Value) {
	if v == nil || len(v.Payload) == 0 {
		return
	}
	var env envelope
	if json.Unmarshal(v.Payload, &env) != nil || env.ReqID == "" || env.OK == nil {
		return // 请求载荷（无 req_id 匹配或无顶层 ok）→ 不是应答
	}
	// 信封判定：`ok` 存在即为应答（2026-11-21 起无 result/error 的 `{req_id, ok:true}`
	// 也算有效应答——服务端成功空返回旧 promise 语义 = Result:nil；若丢弃，调用方会等到超时，
	// 实测 history 前置钩子放行被误判为「无应答（超时）」→ gateway 拒绝工具调用）。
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
		// 保留稳定错误码（与 errors 同序；首个非空 = 主错误码）：
		// bridge / filesys 等层据此回 `error_codes`，前端 fileRequest 走 `err.code`。
		if code := firstCode(env.ErrorCodes); code != "" {
			r.err = &ReplyError{Msg: msg, Codes: env.ErrorCodes}
		} else {
			r.err = errors.New(msg)
		}
	}
	select {
	case ch <- r:
	default:
	}
}

// Call 发一条请求并等应答：payload 注入 req_id 后 Publish 到 topic；应答按 req_id 路由。
// 返回应答 result 载荷（any；通常 map[string]any）；失败/超时/总线不可用 → error。
//
// 注意：payload 会被修改（注入 req_id）。
func (c *Client) Call(ctx context.Context, topic string, payload map[string]any) (any, error) {
	return c.CallWithTimeout(ctx, DefaultTimeout, topic, payload)
}

// CallWithTimeout 同 Call，按本次调用覆盖超时（<=0 = DefaultTimeout）。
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
		reqID = idgen.NewUUID()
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
	// fire-and-forget 发布：应答经长驻 ">" 订阅按 req_id 路由回来。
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

// Close 关闭客户端（退订长驻订阅；幂等）。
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

// 错误集合。
var (
	// ErrNoBus 总线未装配 / 订阅失败。
	ErrNoBus = errors.New("buscall: 总线不可用")
	// ErrClosed 客户端已关闭。
	ErrClosed = errors.New("buscall: 客户端已关闭")
)

// ReplyError 是带稳定错误码的失败应答（总线信封 `{error, error_codes}`）。
// Code() 返回首个非空码（与 errors 主错误对应），供上层 bridge 回 `error_codes`、
// 前端 fileRequest 走 `err.code`（如 exists → 覆盖确认）。
type ReplyError struct {
	Msg   string
	Codes []string
}

func (e *ReplyError) Error() string { return e.Msg }

// Code 实现 codedError 接口（桥/信封据此提取稳定错误码）。
func (e *ReplyError) Code() string { return firstCode(e.Codes) }

func firstCode(codes []string) string {
	for _, c := range codes {
		if c != "" {
			return c
		}
	}
	return ""
}

// TimeoutError 应答超时。
type TimeoutError struct {
	Topic string
}

func (e *TimeoutError) Error() string { return "buscall: " + e.Topic + " 无应答（超时）" }
