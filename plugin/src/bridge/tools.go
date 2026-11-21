package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	transport "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// toolCallSeq 生成跨进程工具调用的 call_id（取消帧定位用；进程内单调递增即可）。
var toolCallSeq atomic.Int64

// toolCallTimeout 是外部工具处理一次调用的上限（工具契约允许 tool_result 等待较长时间；
// 与 server-tools 自身的 10 分钟执行 ctx 对齐，留余量）。契约显式 timeout=0/-1（无上限）
// 时**不施加**该上限（载荷带 no_timeout，见 bindToolSubject）。var 便于测试覆写。
var toolCallTimeout = 11 * time.Minute

// toolOwner 是某个 handler_subject 的插件归属。
type toolOwner struct {
	sess *Session
	sub  mq.Sub
}

// bindToolSubject 把某个 bus 主题绑定到插件：总线请求 → `plugin.tool.call` → 插件结果写回。
func (s *Server) bindToolSubject(sess *Session, subject string) error {
	if s.opts.Bus == nil {
		return errf(CodeInternal, "未装配消息总线")
	}
	s.toolMu.Lock()
	if old, ok := s.tools[subject]; ok && old.sess != sess {
		s.toolMu.Unlock()
		return errf(CodePluginUnauthorized, "主题 %s 已被其他插件占用", subject)
	}
	if s.tools == nil {
		s.tools = make(map[string]*toolOwner)
	}
	if s.inflight == nil {
		s.inflight = make(map[string]context.CancelFunc)
	}
	if _, exists := s.tools[subject]; exists {
		s.toolMu.Unlock()
		return nil
	}
	s.toolMu.Unlock()

	sub, err := s.opts.Bus.On(subject, 0, func(ctx context.Context, _ string, v *mq.Value) error {
		// 载荷原样转发给插件；补 call_id（取消帧按此 id 定位处理器）——
		// 追加字段对旧插件向后兼容（未知键忽略）。
		var body map[string]any
		_ = json.Unmarshal(v.Payload, &body)
		if body == nil {
			body = map[string]any{}
		}
		// 回环防护（信封自激，2026-11-20）：自动回执层把失败应答信封
		// {req_id, ok:false, error} 派发回同主题 —— 不再当新请求转发给插件
		// （否则取消路径的自激会让 conn.Call 二次入队 → 永久挂起）。
		// 判定口径同 replyRequestID / persist.isLoopbackReply：顶层 ok + result/error。
		if _, hasOK := body["ok"]; hasOK {
			if _, hasRes := body["result"]; hasRes {
				return nil
			}
			if _, hasErr := body["error"]; hasErr {
				return nil
			}
		}
		// 取消信封（buscall 客户端放弃等待时发 {req_id, cancel:true}）：本 handler 正在
		// 处理该请求 → 立即取消（调用方已放弃，插件侧应收到 plugin.tool.cancel 收口）。
		if cancelFlag, _ := body["cancel"].(bool); cancelFlag {
			if rid, _ := body["req_id"].(string); rid != "" {
				s.cancelToolCallByReqID(rid)
			}
			return nil
		}
		callID := fmt.Sprintf("tc-%d", toolCallSeq.Add(1))
		body["call_id"] = callID
		noTimeout, _ := body["no_timeout"].(bool)
		// 调用 ctx（总线 promise 退场，2026-11-20）：发布侧 ctx 不再传播 → 从载荷
		// `deadline_ms`（buscall 客户端注入）恢复截止；无该字段（事件类/旧调用方）→
		// 用 handler ctx（Publish 侧恒 Background）。
		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		if dl, ok := body["deadline_ms"].(float64); ok && dl > 0 {
			if at := time.UnixMilli(int64(dl)); at.After(time.Now()) {
				if dctx, dcancel := context.WithDeadline(callCtx, at); true {
					callCtx, cancel = dctx, dcancel
				}
			}
		}
		if !noTimeout {
			// no_timeout 之外仍受 toolCallTimeout 兜底（与调用 deadline 取较早者）。
			if d, has := callCtx.Deadline(); has && time.Until(d) > toolCallTimeout {
				if tctx, tcancel := context.WithTimeout(callCtx, toolCallTimeout); true {
					callCtx, cancel = tctx, tcancel
				}
			} else if !has {
				if tctx, tcancel := context.WithTimeout(callCtx, toolCallTimeout); true {
					callCtx, cancel = tctx, tcancel
				}
			}
		}
		delete(body, "deadline_ms") // 不向插件下发内部字段
		// 在途请求登记（取消信封按 req_id 定位取消本 callCtx）。
		if rid, _ := body["req_id"].(string); rid != "" {
			s.registerInflightToolCall(rid, cancel)
			defer s.unregisterInflightToolCall(rid)
		}
		res, cerr := sess.conn.Call(callCtx, "plugin.tool.call", map[string]any{
			"subject": subject,
			"payload": body,
		})
		// 取消/超时：通知插件侧中断处理器（tool_result 轮询等长操作即时收敛）。
		if cerr != nil && callCtx.Err() != nil {
			raw, _ := json.Marshal(map[string]any{"call_id": callID})
			_ = sess.conn.Send(transport.Frame{
				Kind: transport.KindCtl, Name: "plugin.tool.cancel", Payload: raw,
			})
		}
		if cerr != nil {
			v.Errors = append(v.Errors, cerr)
			return nil
		}
		if !res.OK {
			msg := "tool call failed"
			if len(res.Errors) > 0 {
				msg = res.Errors[0]
			}
			v.Errors = append(v.Errors, &Error{Code: CodeInternal, Msg: msg})
			return nil
		}
		var out struct {
			Result any `json:"result"`
		}
		raw, _ := json.Marshal(res.Value)
		_ = json.Unmarshal(raw, &out)
		if out.Result == nil {
			// 插件成功但**无结果**（如前置钩子放行）：仍须回执，否则总线自动回执层
			// （要求 v.Result != nil）不发信封 → 调用方 buscall 只能等到超时
			// （2026-11-21 实测：history 前置钩子放行被误判为「无应答」→ 工具被拒）。
			// 用 nil map（接口非 nil）表达「空结果」：信封 result:null，语义 = 旧 promise
			// 的 Value{Result:nil} + 无错误。
			v.Result = map[string]any(nil)
			return nil
		}
		v.Result = out.Result
		return nil
	})
	if err != nil {
		return err
	}
	s.toolMu.Lock()
	s.tools[subject] = &toolOwner{sess: sess, sub: sub}
	s.toolMu.Unlock()
	// 动态主题登记（2026-11-21）：插件自定 `handler_subject`（如 history-tool-call）不属于
	// 61 契约内的内置主题，但 gateway 在注册表 sealed 后仍要向它 Publish；订阅本身不会把
	// 主题写进注册表（AddSubscription 只记 pattern）。故在 bind 成功时按插件身份登记该主题
	// （幂等：内置主题/已登记主题的错误忽略）。
	if tr, ok := s.opts.Bus.(interface{ TopicRegistry() *topics.Registry }); ok {
		if reg := tr.TopicRegistry(); reg != nil {
			_ = reg.Register(topics.Spec{Topic: subject, Scope: topics.ScopeInstance},
				"plugin:"+sess.PluginID())
		}
	}
	return nil
}

// unbindToolSession 在插件断开时清理其全部工具绑定。
func (s *Server) unbindToolSession(sess *Session) {
	s.toolMu.Lock()
	var subs []mq.Sub
	for subject, owner := range s.tools {
		if owner.sess == sess {
			subs = append(subs, owner.sub)
			delete(s.tools, subject)
		}
	}
	s.toolMu.Unlock()
	for _, sub := range subs {
		_ = sub.Unsubscribe()
	}
}

func handleToolBind(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		Subject string `json:"subject"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.Subject == "" {
		return nil, errf(CodeArgsInvalid, "plugin.tool.bind 需要 subject")
	}
	if err := s.srv.bindToolSubject(s, in.Subject); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "subject": in.Subject}, nil
}

func handleToolUnbind(_ context.Context, s *Session, args json.RawMessage) (any, error) {
	if s.PluginID() == "" {
		return nil, errf(CodePluginUnregistered, "请先发送 plugin.hello")
	}
	var in struct {
		Subject string `json:"subject"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	s.srv.toolMu.Lock()
	owner := s.srv.tools[in.Subject]
	if owner != nil && owner.sess == s {
		delete(s.srv.tools, in.Subject)
	}
	s.srv.toolMu.Unlock()
	if owner != nil && owner.sess == s {
		_ = owner.sub.Unsubscribe()
	}
	return map[string]any{"ok": true}, nil
}

// ── 在途调用的取消信封（buscall Cancel 型取消传播，2026-11-20）──────────────

// registerInflightToolCall 登记 req_id → 取消函数（bindToolSubject handler 在途期间）。
func (s *Server) registerInflightToolCall(reqID string, cancel context.CancelFunc) {
	s.toolMu.Lock()
	if s.inflight == nil {
		s.inflight = make(map[string]context.CancelFunc)
	}
	s.inflight[reqID] = cancel
	s.toolMu.Unlock()
}

// unregisterInflightToolCall 移除登记（收尾时调用；幂等）。
func (s *Server) unregisterInflightToolCall(reqID string) {
	s.toolMu.Lock()
	delete(s.inflight, reqID)
	s.toolMu.Unlock()
}

// cancelToolCallByReqID 按取消信封取消在途调用（调用方已放弃等待）。
func (s *Server) cancelToolCallByReqID(reqID string) {
	s.toolMu.Lock()
	cancel, ok := s.inflight[reqID]
	s.toolMu.Unlock()
	if ok {
		cancel()
	}
}
