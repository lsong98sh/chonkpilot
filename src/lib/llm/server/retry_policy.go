// 轮次级重试策略：只回答"这个错误能否按可重试错误收口"。
// 报文级重试（次数/退避）仍在 router，不在这里。
package server

// RetryPolicy 是轮次级可重试判定策略。
type RetryPolicy interface {
	Retryable(err error) bool
}

// defaultRetryPolicy 是现有 retryableErr 的薄封装（零行为变更）。
type defaultRetryPolicy struct{}

func (defaultRetryPolicy) Retryable(err error) bool { return retryableErr(err) }

// retryPolicy 取注入策略；nil → 默认。
func (s *Server) retryPolicy() RetryPolicy {
	if s != nil && s.retry != nil {
		return s.retry
	}
	return defaultRetryPolicy{}
}
