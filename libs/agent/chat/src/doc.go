// Package chat 保留 LLM 对话的**数据/端口契约**（供宿主适配层与跨进程 JSON 使用）。
//
// P4.2（2026-11-26，用户批准立即执行）：执行内核 Engine/Runtime/TurnState/Lifecycle
// （原 engine.go / turnstate.go / lifecycle.go）已删除 —— 生产唯一执行器是
// `github.com/lsong98sh/chonkpilot-agent/agent`（Chat + internal/run），主仓经
// `llm/server.runAgentLoop` → `agentTurn` 接入。迁移对照见 parity-matrix P4.2。
//
// 现保留：
//   - 数据/事件类型：Message、ToolCall、ToolSpec、ToolResult、StepEvent（+StepEventType）、
//     ToolProgress、ServerInfo、Usage、InboxItem（JSON 契约）；
//   - 执行契约：StepRequest、StepOptions、TurnResult、ToolCallRecord、ErrMaxSteps；
//   - 端口：LLMClient、ToolInvoker、ToolCatalog（生产适配层实现/消费）；
//   - `chatest` 仅保留上述端口的最小 fake（LLM/Tools/Catalog）。
//
// 已删除：ContextProvider / TurnStore / Inbox / Clock / EventSink / Lifecycle 端口，
// 以及 Engine/New/NewForTurn/RunTurn*/RunSubTurn/Deps/TurnParams/RuntimeConfig/Runtime/
// TurnState/TurnEvent/Apply/Replay。对应能力改由 `agent.Chat` 提供
// （ContextBuilder / Store / Inbox / Clock / 事件订阅 / Snapshot）。
//
// 边界（硬约束，L3 断言见 deps_test.go）：
//   - 只依赖标准库 + 纯数据契约仓 `chonkpilot-llm-types`；
//     **不 import** mq / msgkeys / router / gateway / data / facade / llm-server；
//   - 不读库、不拼上下文、不落库、不执行工具、不调度群聊：这些都在宿主/新运行时。
package chat