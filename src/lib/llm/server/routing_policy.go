// 模型路由策略：只做"候选计算"，不负责失败切换（router 仍按 AutoCandidates 顺序切）。
//
// 默认实现 = 现有 auto 同档算法（autoCandidates / autoVisionCandidates），
// 行为逐项不变；宿主可替换为成本/延迟/缓存感知等策略。
package server

// RoutingPolicy 是模型路由的候选计算策略。
type RoutingPolicy interface {
	// Candidates 返回本轮同档候选 provider 名（有序，不含首选）。
	Candidates(cfg map[string]any, base string) []string
	// VisionCandidates 返回图像感知的首选替换候选（有序，最优在前）。
	VisionCandidates(cfg map[string]any, base string) []string
}

// defaultRoutingPolicy 是现有 auto 算法的薄封装（零行为变更）。
type defaultRoutingPolicy struct{}

func (defaultRoutingPolicy) Candidates(cfg map[string]any, base string) []string {
	return autoCandidates(cfg, base)
}

func (defaultRoutingPolicy) VisionCandidates(cfg map[string]any, base string) []string {
	return autoVisionCandidates(cfg, base)
}

// routingPolicy 取注入策略；nil → 默认（现有算法）。
func (s *Server) routingPolicy() RoutingPolicy {
	if s != nil && s.routing != nil {
		return s.routing
	}
	return defaultRoutingPolicy{}
}
