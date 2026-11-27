// Package runpub 是 internal/run 的公开薄包装：仓库外模块（主仓）无法 import
// agent/internal/run（Go internal 可见性规则），这里只提供类型别名与构造函数转发。
//
// 为什么不在 agent 根包提供：internal/run 已经 import 根包 agent（端口类型
// TurnRequest/TurnUpdate/Message...），根包再反向 import internal/run 会形成
// 导入环（Go 禁止）。因此公开入口放在独立子包；根包只保留 RunnerFactory 类型
// 与 Chat 接线（见 agent.Config.RunnerFactory）。
//
// 使用方式：宿主在 agent.Config.RunnerFactory 里按本轮 TurnRequest 构造实例：
//
//	a, _ := agent.Init(agent.Config{
//	    RunnerFactory: func(req agent.TurnRequest) agent.TurnRunner {
//	        return runpub.NewInternalRunner(runpub.InternalRunnerConfig{
//	            Step: myStep, Tools: myTools(req), MaxSteps: 16,
//	        })
//	    },
//	}, sink)
//
// 默认执行器仍是宿主注入的 Config.Runner（chatadapter 等旧宿主/回退实现）；
// 本包不改变默认路径，也不写 Store/事件（仍由 Chat 负责）。
package runpub

import (
	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/agent/internal/run"
)

// StepFunc 是单 step 的 LLM 调用：不负责工具派发、重试、等待或持久化。
type StepFunc = run.StepFunc

// StepRequest 是一次单 step 调用的输入（Messages/Tools 是当时上下文的快照副本）。
type StepRequest = run.StepRequest

// StepReply 是一次单 step 调用的结果；Finish 决定收口（"" 等价 FinishStop）。
type StepReply = run.StepReply

// StepDelta 是单 step 内的增量输出（文本/思维链）：由 StepFunc 通过
// StepRequest.OnDelta 上报，runner 转成 agent.MessageDelta 走瞬态通道。
type StepDelta = run.StepDelta

// ToolOutcome 是一次工具派发的同步结果（Content/IsError/Pending）。
//
// 注意它与 agent.ToolOutcome（settled 终态枚举 done/error/cancelled/...）不是同一
// 概念，只是沿用 internal/run 的导出名；Pending=true 表示转异步回执。
type ToolOutcome = run.ToolOutcome

// ToolExecutor 同步派发一次工具调用；Pending 必须立即返回（不得在 Dispatch 内等待）。
type ToolExecutor = run.ToolExecutor

// InternalRunnerConfig 是内部 runner 的依赖注入点：
// Step / Tools / MaxSteps / AutoContinue / AutoContinueMax / AutoContinueDelay。
// 它是 internal/run.Config 的别名，字段随其演进自动跟随。
type InternalRunnerConfig = run.Config

// NewInternalRunner 构造一个 agent.TurnRunner（内部 runner）。
//
// 每轮应新建实例（工具执行器通常绑定本轮闭包），不要把同一实例跨轮复用。
func NewInternalRunner(cfg InternalRunnerConfig) agent.TurnRunner { return run.New(cfg) }

// Factory 返回 agent.RunnerFactory：每轮按 TurnRequest 新建一个内部 runner。
//
// build 可依据本轮的 Actor/Targets 绑定 Step/Tools（例如按发言成员选择 LLM/工具集）；
// build 为 nil → 零配置（缺 Step 时首轮即失败，便于发现漏接线）。factory 返回的实例
// 不得跨轮共享（工具执行器通常绑定本轮闭包）。
//
// 接线示例：
//
//	a, _ := agent.Init(agent.Config{RunnerFactory: runpub.Factory(func(req agent.TurnRequest) runpub.InternalRunnerConfig {
//	    return runpub.InternalRunnerConfig{Step: myStep(req), Tools: myTools(req), MaxSteps: 16}
//	})}, sink)
func Factory(build func(agent.TurnRequest) InternalRunnerConfig) agent.RunnerFactory {
	return func(req agent.TurnRequest) agent.TurnRunner {
		cfg := InternalRunnerConfig{}
		if build != nil {
			cfg = build(req)
		}
		return run.New(cfg)
	}
}

// 收口信号：Chat.handleTurnDone 只按 error != nil 与 ctx 状态收口，这里导出便于
// 宿主/测试识别具体原因（Stop 与 ctx 取消都由 Chat 现有语义处理）。
var (
	ErrMaxSteps   = run.ErrMaxSteps
	ErrStopped    = run.ErrStopped
	ErrNoInput    = run.ErrNoInput
	ErrIncomplete = run.ErrIncomplete
)

// Finish 取值（StepReply.Finish），"" 等价 FinishStop。
const (
	FinishStop   = run.FinishStop
	FinishLength = run.FinishLength
	FinishError  = run.FinishError
)

// ContinuePrompt 是自动续写注入的 user 消息正文（与旧引擎一致）。
const ContinuePrompt = run.ContinuePrompt
