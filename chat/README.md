# chonkpilot-chat

ChonkPilot 的 **会话回合内核**：以端口（port）方式驱动一次 turn 的多步推理与工具循环，不绑定消息总线、数据库或具体 LLM。

## 定位

- **纯库**：只依赖 Go 标准库 + 共享纯数据契约仓 `chonkpilot-llm-types`
- **端口化**（MOD-1）：`ContextProvider` / `TurnStore` / `EventSink` / `ToolInvoker` / `ToolCatalog` / `LLMClient` / `Clock` / `Inbox` 全由宿主实现
- **零外部耦合**：不依赖 ChonkPilot 主仓、MQ、数据库；`deps_test.go` 守住该边界

## 目录

| 路径 | 说明 |
|---|---|
| `engine.go` | `New(Deps) *Engine`（无状态单例）；`RunTurnParamsWith(ctx, TurnParams, Deps)`（推荐：端口按轮传）/ `RunTurnParams` / `RunTurn(ctx, turnID)`（过渡）/ `RunSubTurn` |
| `turnstate.go` | 轮次状态机 |
| `lifecycle.go` | `Lifecycle` 钩子（turn / step 前后、工具执行前后） |
| `ports.go` | 端口契约 |
| `types.go` | `Message` / `ToolCall` / `StepEvent` / `TurnEvent` / `Event` 等 |
| `replay.go` | 事件回放 |
| `trace.go` | `Recorder`：影子记录 `StepRequest`（只记录，不接管执行） |
| `chatest/` | 测试夹具：脚本化 LLM、内存 Store / Sink / Inbox、可控 Clock |

## 用法

```go
rt := chat.New(chat.Deps{
    Context:    ctxProvider,   // ports.go
    Store:      turnStore,
    Sink:       eventSink,
    Tools:      toolInvoker,
    Catalog:    toolCatalog,
    LLM:        llmClient,
    Clock:      chat.RealClock{},
    Logger:     slog.Default(),
})

res, err := rt.RunTurnParams(ctx, chat.TurnParams{
    InstanceID: "i1", SessionID: "s1", TurnID: "turn-1",
})
```

> 一次 turn = 多步：每步向 `LLMClient` 要 `StepEvent`，按需调 `ToolInvoker`，把进展写给 `EventSink`。
> 中途输入经 `Inbox` 注入；`AutoContinue*` 配置控制中断后自动续写。

## 测试

```bash
go test ./...
```

`chatest/` 可直接作为宿主侧测试夹具复用。

## 与主仓的关系

ChonkPilot 主仓通过 `go.mod` 的 `replace` 引用本模块做本地联调；发布后改为 `require` + 语义化版本。
