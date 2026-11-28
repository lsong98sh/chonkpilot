# chonkpilot-chat 架构设计与改造方案

> 状态：设计稿（只描述方案，不含代码改动）
> 定位：LLM chat 会话内核。一次 turn 的多步推理、工具循环、插话帧栈、异步回执、自动续写与状态机。
> 唯一消费者：`E:\BizWorks\chonkpilot\src\lib\llm\server`（下称“消费方”）。

> **P4.2 已执行（2026-11-26 用户批准立即删除）**：执行内核 `Engine`（本文件所述 RunTurn/帧栈/续写）
> **已删除** —— 生产唯一执行器为 `agent.Chat` + `agent/internal/run`，主仓经
> `llm/server.runAgentLoop` → `agentTurn` 接入（P3.2/P4.1 完成）。本次删除：
> `engine.go`/`turnstate.go`/`lifecycle.go`（`Engine`/`New`/`NewForTurn`/`RunTurn*`/`RunSubTurn`/
> `Deps`/`TurnParams`/`Runtime`/`RuntimeConfig`/`TurnState`/`TurnEvent`/`Apply`/`Replay`/Hook/Lifecycle）、
> `chatadapter.Runner` 整包、`agent/parity` 双跑基线、主仓 `agentshadow_*` 测试、
> 引擎专用端口（ContextProvider/TurnStore/Inbox/Clock/EventSink/Lifecycle）。
> 保留（本包现在只提供契约）：`Message`/`ToolCall`/`ToolSpec`/`ToolResult`/`StepEvent`/`Usage`/
> `InboxItem`、`StepRequest`/`StepOptions`/`TurnResult`/`ToolCallRecord`/`ErrMaxSteps`、
> `LLMClient`/`ToolInvoker`/`ToolCatalog`。
> 迁移目标：`agent.New` + `agent.Chat`（Send/Kick/SubmitToolResult、Snapshot/Subscribe）；
> 覆盖改由 agent conformance/状态测试 + 全量 GUI e2e 承担（见 parity-matrix P4.2）。

---

## 1. 目标与非目标

### 1.1 目标

1. `*_test.go` 与源文件一一对应，看文件名即知被测对象。
2. `engine.go` 按职责拆分，单文件可独立阅读与测试。
3. 在不破坏消费方的前提下，补齐内核应有的扩展点（每步请求参数、可恢复状态、可选能力端口、可选钩子）。
4. 所有会让消费方改代码的变更集中到**一次**发布，避免长期“两边改”。
5. 明确边界：只在 `chat` 包内增强，不把上下文拼装、落库、工具执行、MQ、群聊调度等宿主能力吸进内核。

### 1.2 非目标（越界项，明确不做）

- 不 import MQ / data / facade / router / gateway / llm-server（保持 `go list -deps` 仅 stdlib + `chonkpilot-llm-types` 纯数据契约）。
- 不读库、不拼 system prompt、不做上下文压缩。
- 不实现工具执行策略（同步/异步/ask/任务树）——仍由 `ToolInvoker` 实现方决定。
- 不实现群聊调度、子会话管理、DSL 编排、UI 事件主题映射。
- 不把协议解析、报文级重试、模型供应商差异吸进内核（仍归 `LLMClient` 实现方）。
- 不改 `Message` / `InboxItem` 的 JSON tag，不删字段，不改 `EventType` / `InboxType` 的字符串取值。
- 不把导出类型搬到子包（会击穿消费方 `type ChatMsg = chat.Message` 的 48 个文件、341 处引用）。

---

## 2. 消费方事实（一切取舍的前提）

| 事实 | 依据 | 设计含义 |
|---|---|---|
| 生产已是 `chat` 引擎唯一执行路径 | `src/lib/llm/server/engine_turn.go:82-108` | 内核 API 是稳定契约，不再按“迁移中”对待 |
| 只有 `lib/llm` 直接依赖，其余 5 个 module 为 indirect | `src/lib/llm/go.mod:14`、`server/desktop/gui/appwire/test-llm` 的 go.mod | 影响面集中在 `lib/llm/server` |
| **无 replace、无 vendor、无 go.work**，固定 `v0.1.0` | `src/lib/llm/go.mod`、全库检索 | 本地改源码不生效；必须发版 + `go get`，或本地 `go.work` |
| 生产 `EventLogLevel=none`，`AppendEvent` 恒 no-op | `engine_turn.go:175`、`:383` | `TurnState` / `TurnEvent` / `Replay` 改动对生产零风险 |
| `Message` 通过别名扩散到 48 个文件、341 处 | `server/llm.go:31-32` | 字段只能加；新增字段必须 `omitempty` |
| `Message` / `InboxItem` 的 JSON 键被逐键断言 | `chatadapter_test.go:118-140` | JSON wire 契约冻结 |
| `InboxItem` 13 个字段全部被 adapter 映射 | `chatadapter.go:113-146` | 不做字段瘦身 |
| `ToolInvoker.Cancel/Detach`、`ToolCatalog.Servers` 引擎不调用，但消费方实现/测试使用 | `chatshadow_tool.go:142-161`、`chatshadow_replay.go:236-242` | 不删除；拆成可选子接口 |
| `StepRequest.Model` 消费方只读，引擎从不写 | `chatshadow.go:31-44` | 接线为增强项，零破坏 |
| `RunSubTurn` / `State` / `Apply` / `Replay` / `Usage` / `ToolProgress` / `EventLLMReceive` 消费方零引用 | 只读盘点 | 可重构，但按“不丧失功能”保留 |
| 唯一 Hook 实现 `engineTurnAnswer` 实现 6 个方法 | `engine_turn.go:439-480` | 钩子改为可选方法集是可协调的一次性改动 |

---

## 3. 改造后的目录与文件职责

```
chonkpilot-chat/
├── doc.go                    # 包文档：边界 + 最小示例
├── ports.go                  # 必需端口
├── ports_optional.go         # 可选能力端口（新增）
├── types_message.go          # Message / ToolCall / CallContext / ToolResult / ToolSpec / ServerInfo / InboxItem
├── types_event.go            # StepEvent / Event / RetryInfo / ToolProgress / TurnEvent
├── types_run.go              # StepRequest / StepResult / TurnResult / ToolCallRecord / Usage / TurnInfo
├── config.go                 # RuntimeConfig / DefaultRuntimeConfig / TurnEventLogLevel / Parse*
├── engine.go                 # New / Deps / Runtime / RunTurn / RunTurnWith / RunSubTurn / State / Snapshot
├── run.go                    # 主循环 runFrame / deliverToolResult
├── frames.go                 # 插话帧栈 / inbox 消费 / resumeNote
├── pending.go                # 异步回执等待 / heldResults / 占位消息
├── continue.go               # 自动续写 / 宽限期
├── emit.go                   # emit / record / consumeStep / finish / fail / 系统时钟
├── turnstate.go              # TurnState / TurnStatus / FrameState / Apply / 事件载荷
├── lifecycle.go              # Hooks（可选方法集）+ 分发器
├── replay.go                 # Replay / Restore
├── trace.go                  # Recorder / Trace / Diff / Verify
├── *_test.go                 # 与同名源文件一一对应（见 §4）
├── fixtures_test.go          # 例外：共享测试桩（无对应源文件）
├── deps_test.go              # 例外：包级依赖边界守卫（无对应源文件）
└── chatest/                  # 公开黑盒夹具（消费方零引用，可自由整理）
```

### 3.1 拆分边界（纯移动，不改行为）

| 新文件 | 从 `engine.go` 迁出的符号 |
|---|---|
| `run.go` | `runFrame`、`pollInsert` 闭包、`deliverToolResult` |
| `frames.go` | `consumeInsert`、`pollInbox`、`pollInboxRaw`、`pollForResult`、`takeHeldInsert`、`currentFrameID`、`setResumeNote`、`takeResumeNote` |
| `pending.go` | `pendingOutcome`、`awaitPendingResult`、`takeHeldResult`、`appendPendingPlaceholder`、`canAwaitPending` |
| `continue.go` | `awaitAutoContinue`、`appendContinueMessage` |
| `emit.go` | `emit`、`emitComplete`、`record`、`recordQuiet`、`consumeStep`、`appendToolCall`、`finish`、`fail`、`finishOf`、`systemClock` |
| `config.go` | `RuntimeConfig`、默认值常量、`TurnEventLogLevel`、`ParseTurnEventLogLevel`、`Records` |
| `types_message.go` | `Message`、`ToolCall`、`CallContext`、`ToolResult`、`ToolSpec`、`ServerInfo`、`InboxItem`、`InboxType*`、`InsertResumeNote` |
| `types_event.go` | `StepEventType`、`StepEvent`、`EventType`、`Event`、`RetryInfo`、`ToolProgress`、`TurnEvent` |
| `types_run.go` | `StepRequest`、`StepResult`、`TurnResult`、`ToolCallRecord`、`Usage`、`TurnInfo` |

`engine.go` 只保留：`Deps`、`Runtime`、`New`、`RunTurn`、`RunTurnWith`、`RunSubTurn`、`State`、`runOpts`、`frameRun`、`run`、`result`。

### 3.2 单一事实源（界内增强）

`Runtime` 当前在字段里另存 `resumeNotes` / `heldResults` / `heldInserts`，而 `TurnState` 里又有一套从未写入的 `Stash` / `ResumeNote`。改造为：

- `TurnState` 成为唯一事实源，新增/启用：
  - `HeldResults []ToolResult`
  - `HeldInserts []InboxItem`
  - `ResumeNotes map[string]string`（或复用 `FrameState.ResumeNote`）
- `Runtime` 只保留 `deps` + `state` + `seq`（`seq` 也可并入 `state.Seq`）。
- 新增 `Snapshot() TurnState` 与 `Resume(Deps, TurnState) (*Runtime, error)`，为跨进程恢复留入口。
- 删除从不消费的 `Inflight.OpID/Async` 与 `Stash`，或明确保留为兼容字段并加注释。消费方不使用 `TurnState`，此改动零风险。

### 3.3 状态转移表与轮内中间态（2026-11-22）

`Apply` 的状态**只**由 `turnTransitions`（From / Event / Kind）决定；未声明的组合显式报
`illegal transition`（不静默吸收）。终态只吸收声明过的迟到事件（`tool_result` /
`inbox_insert` / `inbox_consume` / `llm_delta` / `llm_done` / `continue`）与同状态 `turn_end`。

| 状态 | 落库 | 出口 |
|---|---|---|
| `pending` | 否（chat 初始态；DB 行恒 `running`） | `turn_start → running`；`turn_end → 终态` |
| `running` | 是 | step / tool / inbox / `continue_wait` / `turn_end` |
| `awaiting_tool` | **否**（轮内） | `tool_dispatch` / `tool_result` / `inbox_insert` / `turn_end` |
| `awaiting_continue` | **否**（轮内，自动续写宽限期） | `continue` / `step_start` / `inbox_insert` / `turn_end`；迟到 `tool_result` 吸收 |
| 四终态 | 是 | 只吸收上列声明事件 |

`awaiting_user` **不由内核产生**：`ask_user` 是异步交接（调用即返回占位 tool 结果），等用户
回答时它已不在 Pending/Inflight，且轮次可能已收尾。人机等待改由宿主的 `tool_names`
（含合成的 `ask_user`）与 Ask 中心快照派生展示，不引入独立状态。

---

## 4. 测试文件命名规范

### 4.1 规则

1. 默认：测试文件名 = 源文件名词干 + `_test.go`。例如 `continue.go` ↔ `continue_test.go`。
2. 一个测试文件只测同名源文件；跨文件的端到端用例放在其入口所属文件（通常是 `engine_test.go` 或 `run_test.go`）。
3. 每个测试文件首行写被测对象：

```go
// 被测对象：continue.go —— awaitAutoContinue / appendContinueMessage
```

4. **仅允许两个例外**（必须在文件头注明理由）：
   - `fixtures_test.go`：包内共享测试桩。`package chat` 的白盒测试不能 import `chatest`（`chatest → chat` 会形成导入环），因此共享桩必须留在包内。
   - `deps_test.go`：包级依赖边界守卫，没有对应源文件。
5. 禁止 `xxx_ci_test.go` 这类不改变执行时机的后缀；需要区分时用 build tag。

### 4.2 现有测试迁移映射

| 目标测试文件 | 对应源文件 | 迁入内容 |
|---|---|---|
| `engine_test.go` | `engine.go` | `TestRunSubTurn`、`TestEngineShadowReplay`；新增 `New` 默认值/校验用例（批次 B） |
| `run_test.go` | `run.go` | `TestEngineSingleStep`、`TestEngineToolLoop`、`TestEngineMaxSteps`、`TestEngineHookDropTool`、`TestEngineLLMError` |
| `frames_test.go` | `frames.go` | 原 `inbox_test.go` 全部：`TestEngineInsertFrame`、`TestEngineInsertDepthLimit`、`TestEngineInsertEmptyAndNonInsertIgnored`、`TestEngineNilInboxUnchanged` |
| `pending_test.go` | `pending.go` | 原 `pending_test.go` 全部 + `TestEnginePendingTool` |
| `continue_test.go` | `continue.go` | 原 `continue_test.go` 全部 + 原 `interrupt_event_test.go` |
| `emit_test.go` | `emit.go` | `TestEngineEventLogNone`、`TestEngineStreamWithoutDone`、`TestEngineClockUsed`、`TestEngineRetryEvent` |
| `config_test.go` | `config.go` | 原 `turnstate_test.go` 的 `TestTurnEventLogLevels`、`TestParseTurnEventLogLevel` |
| `turnstate_test.go` | `turnstate.go` | 其余状态机用例 |
| `replay_test.go` | `replay.go` | 不变；新增 `Restore` 等效用例 |
| `trace_test.go` | `trace.go` | 不变；新增 Sink 序列用例 |
| `lifecycle_test.go` | `lifecycle.go` | 不变；新增可选方法集用例 |
| `ports_test.go` | `ports.go` | 原 `ports_test.go` + `ports_ci_test.go` 合并；`any` 违规改为 `t.Fatalf` |
| `deps_test.go` | 无（例外） | 原 `deps_test.go` + `deps_ci_test.go` 合并；修正过期的禁前缀，统一 `go list -deps ./...` |
| `fixtures_test.go` | 无（例外） | `fakeLLM`、`fakeTools`、`fakeCatalog`、`fakeSink`、`fakeContext`、`fakeTurnStore`、`fakeInbox`、`fixedClock`、`newEngine` 等共享桩 |

> `chatest/chatest_test.go` 保持不变，仅作为黑盒集成测试。

---

## 5. 分批改造步骤

> 分批原则：A 批源码兼容（消费方零改动）；B 批一次性 breaking（消费方一个补丁）；C 批为功能决策（消费方行为变化），单独评估。

### 批次 A：源码兼容，消费方零改动

| 步骤 | 动作 | 涉及文件 | 消费方影响 | 验收 |
|---|---|---|---|---|
| A1 | 拆 `engine.go` 为 `run/frames/pending/continue/emit` | `engine.go` 等 | 无（纯移动） | `go build ./...` |
| A2 | 拆类型文件为 `types_message/types_event/types_run` | `types.go`、`lifecycle.go` | 无 | `go build ./...` |
| A3 | `RuntimeConfig` 与日志级别移到 `config.go` | `engine.go`、`turnstate.go` | 无 | `go test ./...` |
| A4 | 测试文件按 §4.2 重命名/合并；新增 `fixtures_test.go` | 全部 `*_test.go` | 无 | `go test ./...` |
| A5 | `TurnState` 单一事实源；新增 `Snapshot` | `turnstate.go`、`engine.go` | 无（消费方不读状态、不写事件） | 状态机/重放测试全绿 |
| A6 | 新增 `ports_optional.go`：`ToolCanceler`、`ToolDetacher`、`ServerCatalog`、`ProgressSink`；`ToolInvoker`/`ToolCatalog` 联合类型保持不变 | `ports.go`、`ports_optional.go` | 无（消费方多实现的方法仍合法） | 消费方 `lib/llm` 编译通过 |
| A7 | 新增 `NoopHooks`；保留 `Hook` 接口与 `Register` | `lifecycle.go` | 无 | `lifecycle_test.go` |
| A8 | 接线模型与每步参数：`Deps.Model`、`StepRequest.Model`、`StepRequest.Params` | `engine.go`、`types_run.go` | 无（零值等于现状；消费方 adapter 已读 `Model`） | 新增 `run_test.go` 用例 |
| A9 | 新增哨兵错误 `ErrCanceled`、`ErrConflict`、`ErrInvalidDeps` | `engine.go` | 无 | 错误分支测试 |
| A10 | `Trace` 增加 `Events []Event`；保留 `Verify` 旧语义，新增 `VerifyFull` | `trace.go` | 无（新增字段/函数） | `trace_test.go` |
| A11 | 修 `RunSubTurn` 的 `SessionID/TurnInfo` 取值 | `engine.go` | 无（生产零调用） | `TestRunSubTurn` 断言请求身份 |
| A12 | 修守卫测试与 README（`chat.RealClock{}`） | `deps_test.go`、`ports_test.go`、`README.md` | 无 | `go test ./...` |

**A 批不改变任何对外签名**，可在 `v0.1.x` 内以小版本发布，消费方无需 `go get` 也能继续用旧版。

### 批次 B：一次性 breaking，消费方同一分支改一次

> **消费方提示（总）**：本批会改动导出构造与配置结构。消费方必须与 `chat` 同分支修改，随后打 `v0.2.0` 并在 `lib/llm` 执行 `go get github.com/lsong98sh/chonkpilot-chat@v0.2.0`，再对其余 5 个 module 执行 `go mod tidy`。

| 步骤 | 动作 | 消费方改动点（必须在本步骤提示） | 验收 |
|---|---|---|---|
| B1 | `New(Deps) (*Runtime, error)`；必填端口统一校验；新增 `ErrInvalidDeps` | `engine_turn.go:82`、`chatshadow_replay.go:63`、`chatshadow_test.go:130/221`、`chatshadow_tool_test.go:197` | 消费方 `lib/llm` 编译 |
| B2 | `RuntimeConfig` 分组：`Step/Retry/Pending/Continue/EventLog`，新增 `DefaultRuntimeConfig()` | `engine_turn.go:173-187`（`engineRuntimeConfig`）、`chatshadow_replay.go:73-79`、`chatshadow_test.go` | 消费方 `lib/llm` 测试 |
| B3 | 钩子改为可选方法集 `Hooks{BeforeTurn, AfterTurn, BeforeStep, AfterStep, BeforeTool, AfterTool}`；`Register(Hooks, priority, policy)` | `engine_turn.go:439-480`（`engineTurnAnswer` 改为闭包集）、`:80-81` | `chatshadow` / turn 测试 |
| B4 | `ParseTurnEventLogLevel` 返回 `(level, error)` | 消费方未使用该函数；无改动 | `config_test.go` |
| B5 | 配置新增 `MaxInsertDepth`、`InsertResumeNote`、`ToolTimeoutText`、`SkippedToolText` 等可配置项（默认值等于现状） | 无（零值默认） | 现有行为测试不变 |
| B6 | 单飞保护：同一 `Runtime` 并发 `RunTurn` 返回 `ErrConflict` | 无（消费方每轮新建实例且串行） | 新增并发测试 |

**B 批消费方补丁清单（建议作为同一 PR 的 checklist）**

- [ ] `src/lib/llm/server/engine_turn.go`：`chat.New` 错误处理、`engineRuntimeConfig` 改为分组结构、`engineTurnAnswer` 改为 `chat.Hooks`。
- [ ] `src/lib/llm/server/chatshadow_replay.go`：`chat.New` 错误处理、`chat.RuntimeConfig` 分组。
- [ ] `src/lib/llm/server/chatshadow_test.go`、`chatshadow_tool_test.go`：`chat.New` 错误处理。
- [ ] `src/lib/llm/go.mod`：`require` 升到 `v0.2.0`；`go.sum` 更新。
- [ ] 其余 5 个 module：`go mod tidy`，确认仅版本号变化。

### 批次 C：功能决策（会改变生产行为，逐项单独发布）

| 步骤 | 内容 | 消费方影响 | 提示 |
|---|---|---|---|
| C1 | 生产启用事件日志：`AppendEvent` 落地、`EventLogLevel` 改为可配置、引擎补齐 `llm_delta/llm_done` 记录 | **行为变化**：开始写 `turn_events` 表 | 必须先确认表/清理策略；消费方改 `engine_turn.go:175/383` |
| C2 | 跨进程恢复：`Snapshot/Resume` 接生产恢复轮 | **行为变化**：恢复不再重放上下文 | 需消费方改恢复入口；先做灰度开关 |
| C3 | ~~`awaiting_user` 真正可达~~（2026-11-22 取消） | — | 不落地：ask_user 为异步交接，等回答时不在在飞集合；改由宿主 `tool_names` / Ask 快照派生展示 |
| C4 | 同 step 多 Pending 并发等待 | **行为变化**：派发/等待顺序变化 | 需要消费方确认工具幂等与顺序假设 |
| C5 | `Trace` 的 Sink 序列纳入默认 `Verify` | 影子测试期望可能变化 | 建议先只提供 `VerifyFull`，稳定后再改默认 |

---

## 6. 界内增强清单（允许）

以下增强不改变组件边界，可在 A/B 批内完成：

1. **每步请求参数**：`StepRequest.Params`（temperature / maxTokens / toolChoice / extra），由 `BeforeStep` 或 `RunOptions` 注入。
2. **每次运行覆盖**：`RunTurnWith(ctx, turnID, RunOptions)`，支持一次性覆盖 `MaxSteps/Model/Params`，避免为改一个参数重建实例。
3. **可恢复状态**：`Snapshot/Resume` + 单一事实源。
4. **可选能力端口**：`ToolCanceler`、`ToolDetacher`、`ServerCatalog`、`ProgressSink`。
5. **可选钩子**：`Hooks` 方法集 + `NoopHooks`，不再强制 6 个空实现。
6. **配置治理**：`DefaultRuntimeConfig()`、`Validate()`、未知枚举报错，不再静默兜底。
7. **错误契约**：`ErrMaxSteps`、`ErrCanceled`、`ErrConflict`、`ErrInvalidDeps`，调用方可 `errors.Is`。
8. **事件构造器**：为 `Event` 各类型提供构造函数，降低字段误用；不改变现有 JSON 形状。
9. **可观测性**：`Trace.Events`、`VerifyFull`；`Recorder` 记录 Sink 输出。
10. **测试卫生**：守卫测试违规即失败；测试与源文件同名；共享桩集中。
11. **文档**：`doc.go` 补快速上手；字段-事件类型矩阵；版本兼容策略。

---

## 7. 版本与联调机制

### 7.1 本地联调（不污染 go.mod）

在 `E:\BizWorks` 新建 `go.work`（不提交）：

```go
go 1.26.0

use (
    ./chonkpilot-chat
    ./chonkpilot/src/lib/llm
    ./chonkpilot/src/server
    ./chonkpilot/src/desktop
    ./chonkpilot/src/lib/gui
    ./chonkpilot/src/lib/appwire
    ./chonkpilot/src/test/chonkpilot-llm/unittest
)
```

工作区模式下，改 `chonkpilot-chat` 立即对消费方生效。

### 7.2 发布

- A 批：`v0.1.x`，消费方可不升级。
- B 批：`v0.2.0`，消费方一次性 `go get` + 补丁。
- 之后冻结 API：只允许新增字段、可选接口、新函数；结构性改名需 `v0.3.0` 并提前一个版本废弃。

### 7.3 回滚

- A 批纯内部，`git revert` 即可。
- B 批消费方回滚 = 恢复 `go.mod` 到 `v0.1.0` + revert 补丁；`v0.2.0` tag 保持不可变。
- 禁止在消费方长期保留 `replace` 指向本地路径（与 `docs/spec/10-architecture/10-分层与依赖.md` 的版本依赖口径冲突）。

---

## 8. 验收标准

### 8.1 本仓

```bash
go build ./...
go vet ./...
go test ./...
```

- 每个 `*_test.go` 都有同名源文件，或属于 §4.1 的两个例外。
- `deps_test.go` 的禁前缀与真实模块路径一致（`github.com/lsong98sh/chonkpilot-*`）。
- `ports_test.go` 对 `any` 违规 `t.Fatalf`，不得 `t.Skipf`。

### 8.2 消费方（批次 A 后、批次 B 后各跑一次）

```bash
cd E:\BizWorks\chonkpilot\src\lib\llm
go build ./...
go test ./...

cd E:\BizWorks\chonkpilot\src\server
go build ./...
```

- `chatshadow_test.go` 的 JSON 键断言保持通过（证明 wire 未变）。
- 影子重放等价（`Verify`）保持通过。
- 生产行为零变化：`EventLogLevel=none`、`AppendEvent` 仍 no-op、`session_interrupted` 载荷字段不变。

---

## 9. 风险与对策

| 风险 | 对策 |
|---|---|
| 拆分文件时误改行为 | 批次 A 只允许“移动 + 重命名”，不夹带逻辑改动；每步单独提交 |
| 消费方忘记升级版本 | B 批在 PR checklist 中固定“chat tag + 6 个 module go.mod”两项；CI 校验 `go.mod` 版本 |
| 事件日志启用后写放大 | C1 单独发布，先 `minimal`/`outline`，观察 `turn_events` 体量 |
| 状态单一事实源改动引入回归 | 先补 `Snapshot → Replay → Resume` 等价测试，再改 `Runtime` 字段 |
| 钩子改造导致漏调 `After*` | 保留 `After*` 必达测试；`Hooks` 为空时仍走统一分发路径 |

---

## 10. 实施顺序摘要

1. A1–A4：拆文件 + 测试改名（零风险，先做）。
2. A5–A12：状态单一事实源、可选端口/钩子、请求参数、哨兵错误、守卫修复。
3. 在消费方跑一遍全量测试，确认 A 批无感。
4. B1–B6：一次性 breaking；同步提交消费方补丁；打 `v0.2.0`。
5. C1–C5：按需逐项评估，每项单独发版。
