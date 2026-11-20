// Package bus 是进程内消息总线（2026-11-19 总线 promise 退场后形态：纯 pub/sub +
// 同主题 req_id 回执信封）。
//
// 2026-10-24（PLUGIN-SPLIT-1）：自 `src/lib/core/mq` 迁入插件框架，作为插件侧
// 唯一总线实现（宿主用自己的别名转发，两侧仅经插件桥通信）。
//
// 主题前缀（2026-09-03 增补）：命名空间前缀（如 "chonk."）只在总线初始化时以
// Options.Prefix 注入一次。业务 publish/subscribe 一律使用**相对主题**
// （如 "session-start"、"tool-call-reply"），总线内部自动补前缀用于注册/匹配；
// handler 收到的 subject 统一为去前缀后的相对形式。
// 兼容保护：若传入主题已带该前缀（如遗留全主题 chonk.srv.notify.data-*）则原样
// 透传、不重复加前缀，少量遗留全主题调用方可继续工作。
//
// 请求-应答（2026-11-19 重定）：**总线不再有 promise 面**（Emit/Future/Value.Result
// 写回已从客户端 API 退场）——统一为 61 契约既有口径：
//
//	客户端：host/core/buscall（请求注入 req_id → Publish；长驻 '>' 订阅按 req_id 路由收回执）
//	服务端：handler 写回 v.Result / 返回 error（过渡兼容形态）→ Publish 派发完成后
//	        自动按 {req_id, ok, result|error} 应答回同主题（见 internal.go 自动回执）；
//	        最终形态 = handler 直接按信封应答（persist.replyID 已是）
//
// On(subject, order, handler)：order 升序执行（同 order 按注册序）；handler 返回
// error / panic → 收集进 v.Errors（自动回执层把它转为失败应答）。
package bus

import (
	"context"
	"encoding/json"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
	"github.com/lsong98sh/chonkpilot-util/mqmatch"
)

// Handler v1 订阅回调（仅收 payload；等价 On(subject, 0, 包装)）。
type Handler func(subject string, payload []byte)

// VHandler v2 订阅回调：按 order 执行；返回 error 或 panic 会被收集进 v.Errors
// （有 req_id 请求时转为失败回执）。
type VHandler func(ctx context.Context, subject string, v *Value) error

// Sub 是订阅句柄。
type Sub interface {
	Unsubscribe() error
}

// Value 一次派发的共享值：Payload 为原始载荷；handler 可写回 Result、追加 Errors
// （服务端过渡兼容形态——Publish 的自动信封回执消费；最终形态 handler 显式应答后移除）。
type Value struct {
	Subject string
	Payload []byte // 原始载荷（JSON 文本；map/struct 载荷由发布侧序列化）
	Result  any    // 订阅者写回的结果（请求-应答兼容层输入）
	Errors  []error
}

// JSON 把 Payload 反序列化到 out（无载荷/解析失败时返回 error）。
func (v *Value) JSON(out any) error {
	if len(v.Payload) == 0 {
		return json.Unmarshal([]byte("null"), out)
	}
	return json.Unmarshal(v.Payload, out)
}

// Err 返回第一个收集到的错误（无则 nil）——自动回执层输入（客户端不再消费）。
func (v *Value) Err() error {
	if len(v.Errors) == 0 {
		return nil
	}
	return v.Errors[0]
}

// Options 构造参数。
type Options struct {
	// Prefix 是总线命名空间前缀（如 "chonk."），在初始化时注入一次。
	// 业务 publish/subscribe 一律写相对主题（如 "session-start"），总线内部自动
	// 补前缀用于订阅注册与匹配；下发给 handler 的 subject 为去前缀后的相对形式。
	// 兼容保护：传入主题已带该前缀（如 chonk.srv.notify.data-*）则原样透传、不重复加。
	// 空 = 不加前缀（主题原样注册/派发，handler 收到原主题）。
	Prefix string

	// Registry 是可选的主题注册表（阶段 3a）：
	//   - 非 nil 时，On / Subscribe 会把相对主题 pattern 登记进注册表（订阅本身不校验存在性）；
	//   - 非 nil 且已 Seal 时，Publish 遇到未注册主题会返回错误（不派发）。
	// nil = 不启用注册表，行为与旧版完全一致。
	Registry *topics.Registry
}

// Bus 消息总线门面（纯 pub/sub）：
//   - Publish 发布（fire-and-forget；请求载荷带 req_id 时自动信封回执，见 internal.go）
//   - On 订阅（支持 `*` 单段 / `>` 多段通配，order 升序执行）
//   - subject 语义：业务侧一律相对主题；前缀（Options.Prefix）注入于总线内。
//     handler 收到的 subject 统一为去前缀后的相对形式（见 package 注释）。
type Bus interface {
	// Prefix 返回本总线命名空间前缀（未注入 = 空串）。
	Prefix() string
	// Publish 发布一条消息：按 order 同步执行全部匹配订阅者。
	Publish(subject string, payload []byte) error
	// Subscribe 订阅（等价 On(subject, 0, 包装)，不参与结果写回）。
	Subscribe(subject string, h Handler) (Sub, error)
	// On 订阅主题（支持 `*` 单段 / `>` 多段通配），order 升序执行（同 order 按注册序）。
	On(subject string, order int, h VHandler) (Sub, error)
	// Close 关闭总线（清空订阅）。
	Close() error
}

// New 构造进程内内存总线。
func New(opts Options) (Bus, error) {
	return newBusWithOptions(opts)
}

// 主题段匹配：subjectTokens 对 patternTokens 匹配。
// `>` 匹配任意剩余多段；`*` 匹配恰好一段。
func matchTokens(pattern, subject []string) bool {
	return mqmatch.MatchTokens(pattern, subject)
}
