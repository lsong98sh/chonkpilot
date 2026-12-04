package agent

import "sync/atomic"

// metrics.go 提供 loop 运行期的轻量指标（原子计数，不引入第三方依赖）。
//
// 目的：把"队列满、持久化失败、非法转移、未知命令、单命令耗时"这些原本只
// 出现在日志里的信号变成可采集数字。指标按 Agent 聚合；会话级队列深度用
// Chat.QueueDepth() 按需读取。

// metricCounters 是 Agent 内嵌的计数器集合（只增不减）。
type metricCounters struct {
	commands         atomic.Uint64 // 已处理命令数
	queueFull        atomic.Uint64 // 入队因邮箱满被拒
	persistFail      atomic.Uint64 // 首次持久化失败（会话降级次数）
	illegalTrans     atomic.Uint64 // 非法状态转移（被拒）
	unknownCommand   atomic.Uint64 // 未登记 kind
	handleNanosTotal atomic.Uint64 // handle+commit 累计耗时
}

// Metrics 是指标快照（可直接序列化给宿主/监控）。
type Metrics struct {
	CommandsTotal          uint64 `json:"commands_total"`
	QueueFullTotal         uint64 `json:"queue_full_total"`
	PersistFailTotal       uint64 `json:"persist_fail_total"`
	IllegalTransitionTotal uint64 `json:"illegal_transition_total"`
	UnknownCommandTotal    uint64 `json:"unknown_command_total"`
	HandleNanosTotal       uint64 `json:"handle_nanos_total"`
}

// AvgHandleNanos 返回单条命令的平均 handle 耗时（无样本时为 0）。
// 注意：部分 Windows/虚拟机环境的时钟粒度较粗，单条命令可能恰好计到 0ns；
// 该指标用于趋势观察，不用于精确计时。
func (m Metrics) AvgHandleNanos() uint64 {
	if m.CommandsTotal == 0 {
		return 0
	}
	return m.HandleNanosTotal / m.CommandsTotal
}

// Metrics 返回当前指标快照。
func (a *Agent) Metrics() Metrics {
	return Metrics{
		CommandsTotal:          a.stats.commands.Load(),
		QueueFullTotal:         a.stats.queueFull.Load(),
		PersistFailTotal:       a.stats.persistFail.Load(),
		IllegalTransitionTotal: a.stats.illegalTrans.Load(),
		UnknownCommandTotal:    a.stats.unknownCommand.Load(),
		HandleNanosTotal:       a.stats.handleNanosTotal.Load(),
	}
}

// QueueDepth 返回该会话邮箱的近似积压深度（持锁读，用于指标/诊断）。
func (c *Chat) QueueDepth() int { return c.mb.depth() }
