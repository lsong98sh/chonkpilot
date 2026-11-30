# chonkpilot-agent 运行时会话化改造（设计基线）

> 状态：设计稿（2026-11-25）。本文统合此前关于公开 API、分层、状态、并发、事件、持久化、群聊、工具策略与开源框架对照的讨论结论，作为后续实现的单一基线。
>
> 范围：`chonkpilot-agent` 仓与主仓 `chonkpilot/src/lib/llm/server` 的职责重划分。不涉及 UI 细节、插件平台改造与具体模型适配。

---

## 0. 术语

| 术语 | 含义 |
|---|---|
| **Agent** | 进程级运行时：持有 LLM 路由、工具、Store、事件分发器与 Chat 注册表。 |
| **Chat** | **唯一公开的会话聚合**：单聊 / 群聊模式、生命周期、状态快照、事件订阅。 |
| **Session** | **内部**持久化/执行单位：单聊 = 1 个根 session；群聊 = 1 个展示板 session + 每参与者 1 个 work session。 |
| **Turn** | **内部**事务：一次用户意图 → 最终回复，可含多个 Step 与多次工具往返。 |
| **Step** | **内部**执行单元：一次 LLM 调用（含其报文级重试）。 |
| **Actor** | 一轮的不可变执行身份快照：agent / LLM / thinking / role / tools 策略。 |
| **Command** | 改变状态的意图，入队后返回 Receipt；状态校验在队列内完成。 |
| **Inbox** | Chat 级用户可见队列：等待成为 Turn 的用户消息（含插话与排队）。 |
| **Event** | 公开观察流：每 Chat 单调 `Seq`，由 Agent 统一分发。 |
| **ExecutionRequest** | Inbox 条目携带的“发送时选择”，三态：Inherit / Auto / Pinned。 |

---

## 1. 目标与非目标

### 1.0 设计三原则（不可妥协）

1. **Loop-first，零逻辑等待。** 每个 Chat 一条 loop（状态机 / message loop / agent loop）；所有外部结果（工具回执、ask 回答、定时器）都是消息。任何“等结果再继续”的实现都不进入主干。
   - “零等待”指**不逻辑等待**，不是禁用阻塞系统调用；Go 的 netpoller 已把 socket 读写变成非阻塞（见 §9.7）。
2. **API 简单，但不失扩展。** 公开面只有 `Agent → Chat`；动作入队返回 Receipt，状态走快照，变化走事件。复杂度收在 Config / Options / Ports / Policy / Step 管线里；成员的增删、单聊↔群聊的转换必须符合人类直觉。
3. **状态显式、可控、可通知。** Chat / Session / Turn / Step / Tool / Task / Ask / Member / Retry 都有单一状态枚举与合法转移表；状态从事件日志推导，不接受隐藏字段；每次转移都发事件。状态与能力正交：可中断等待用 `waiting + Interruptible` 表达，Turn 的 `Interruptibility` 是派生值，不新增并列状态（见 §5.11.1）。

### 1.1 目标

1. **公开面小而稳**：`Agent` → `Chat` 两层；Session/Turn/Step 全部内部。
2. **用法简单**：`Init → CreateChat → Send`；高频场景有同步门面（`Ask / WaitTurn / RunOnce`）。
3. **功能完整**：单聊/群聊、异步工具、插话、停止、恢复、分支、归档、人机问询、任务树。
4. **定制化丰富**：Config / Options / Ports / Policy / Step 管线 / ChatMode 注册表。
5. **并发可预测**：每个 Chat 一条有序 mailbox；零阻塞等待；单一状态 owner。
6. **可恢复**：事件日志 + 物化快照 + pending writes；resume / fork / archive 有明确语义。
7. **零传输依赖**：Agent 不 import MQ、不 import data、不 import UI；宿主实现端口。
8. **存储可选**：`Storage: External | Memory`；External 用宿主注入的 `Store`（内核不内置文件/SQLite），Memory 用内置 MemoryStore 且完全不写库，用于临时/预览/测试/subagent。

### 1.2 非目标

- 不做通用图编排框架（Graph/Workflow 属于上层能力，不是内核）。
- 不自带 MCP 传输/进程管理（gateway 只定义端口，宿主注入）。
- 不把 UI 事件语义塞进内核（内核只产生领域事件）。
- 不做多租户认证/配额（宿主层）。

---

## 2. 现状诊断

### 2.1 三块拼图，而不是三层

```
数据嵌套：dialog → session → turn → message      （component 只做 CRUD）
执行器：  chat.Engine 只跑“一次 turn”            （chat 不是层级，是执行器）
调度器：  主仓 src/lib/llm/server                （起轮/队列/收口/下一轮）
```

- `chat` 有显式 `TurnState` + 转移表，但控制流是 `runFrame` 命令式循环；状态机是审计旁路，不是调度层。
- `turn` 在 agent 仓**没有实体**：开轮/关轮 API 已删，轮次行由宿主写。
- 名为 `session` 的包混了三种职责：上下文拼装、存储门面、纯决策（runner/inbox）。

### 2.2 真正的胶水在哪

主仓 `llm/server` 非测试代码约 23k 行，其中 turn/inbox/retry/群聊编排核心约 5.9k 行（`turn.go` 1809、`engine_turn.go` 798、`inbox.go` 890、`groupchat_sched.go` 884、`handler_session.go` 629、`retry.go` 449 等）。这些是“运行时内核”，却住在协议层。

### 2.3 状态散落

chat 内存 `TurnState`、turns 行、turn_events、inbox_items、snapshot、tasktree、宿主 `busy/turns/asks` 注册表、gateway 执行池——没有唯一 source of truth。

### 2.4 阻塞等待

`chat.Inbox.Wait`、`awaitPendingResult`、`waitInboxItem`、自动续写 `time.After` 都是等待；插话只能在 step 边界或 Pending 等待中处理，同步阻塞工具无法被插话打断。

---

## 3. 目标分层

```
公开：Agent → Chat →（只读 TurnState / Snapshot）
内部：Chat
        ├─ Session（消息/轮次/inbox 的持久单位，1..N）
        │    └─ Turn（事务，不可变 Actor）
        │         └─ Step（一次 LLM 调用）
        ├─ Mailbox（每 Chat 一条有序队列）
        ├─ Turn FSM（状态机）
        ├─ Event Emitter（每 Chat Seq）
        └─ Store（端口：事件日志 + 物化快照 + pending writes）
```

### 3.1 职责表

| 层 | 负责 | 不负责 |
|---|---|---|
| Agent | 进程生命周期、LLM 路由、工具端口、Store 注入、事件分发、Chat 注册表 | 单 Chat 的轮次推进 |
| Chat | 模式（单聊/群聊）、有序 mailbox、状态快照、可见性过滤、事件 Seq | 具体 LLM/工具调用 |
| Session | 消息/轮次/inbox 持久化、work view 隔离 | 调度/策略 |
| Turn | 不可变 Actor、轮次状态机、终态、attempt | 跨轮决策 |
| Step | 一次 LLM 调用、工具批次、流式输出 | 轮次生命周期 |
| Store | 事务、事件日志、快照、pending writes、schema | 业务判断 |

---

## 4. 公开 API

### 4.1 Agent

```go
func Init(cfg Config, sink EventSink) (*Agent, error)

func (a *Agent) CreateChat(targets []Target, opts ChatOptions) (*Chat, error)
func (a *Agent) ResumeChat(ctx context.Context, id string, opts ...ResumeOption) (*Chat, error) // 全面恢复
func (a *Agent) ForkChat(ctx context.Context, id string, at ForkPoint, opts ...ForkOption) (*Chat, error)
func (a *Agent) Shutdown(ctx context.Context) error
```

- `CreateChat / ResumeChat / ForkChat` 是**创建型操作**，允许同步完成建行/建库并返回有效 handle；之后所有运行时动作一律入队。
- **没有 Session close**。资源语义由 `Agent.Shutdown` 承担。

`ChatOptions`：

```go
type ChatOptions struct {
    Storage  StorageMode // External（默认，需注入 Store）/ Memory（内置，不写库）
    ChatOnly bool        // 无工具（工具策略，不与存储耦合）
    Mode     ChatMode    // 可选；缺省由成员数推导
    Parent   string
    Group    GroupOptions
}
```

- `Temp` 不再是独立布尔：临时会话 = `Storage: Memory`（见 §5.8），不再“写库后清理”。
- 单聊/群聊不再是创建时锁死的形态；`Mode` 是成员集合的派生视图（见 §5.9）。

### 4.2 Chat

```go
type Chat struct{ /* 身份 + 内部 session 集 */ }

func (c *Chat) ID() string
func (c *Chat) Mode() ChatMode

// 会话级意图：只入队，返回受理回执
func (c *Chat) Send(m Message) (Receipt, error)
func (c *Chat) Stop(opts ...StopOption) (Receipt, error)
func (c *Chat) ResumeTurn(turnID string) (Receipt, error) // 继续跑中断的轮
func (c *Chat) Retry(turnID string, opts ...RetryOption) (Receipt, error)

// 对象级意图：带稳定 ID
func (c *Chat) InboxRemove(id string) (Receipt, error)
func (c *Chat) InboxRecall(id string) (Receipt, error)
func (c *Chat) ToolDetach(turnID, callID string) (Receipt, error)
func (c *Chat) ToolCancel(turnID, callID string, opts ...CancelOption) (Receipt, error) // cooperative / abort
func (c *Chat) TaskCancel(taskID string) (Receipt, error)
func (c *Chat) AskAnswer(askID, text string) (Receipt, error)

// 插入语义（§5.11.1）：默认 InsertAtSafePoint；StrictInsert 要求立即，不满足则拒绝
// c.Send(Text("...", Insert())) / c.Send(Text("...", Insert(), StrictInsert()))
// ToolCancel：CancelOption = Cooperative(默认) / Abort；CancelMode=none 的工具拒绝并报 tool_not_interruptible

// 成员与模式（人类语义：单聊加人、群聊踢人）
func (c *Chat) AddParticipant(t Target, opts ...MemberOption) (Receipt, error)
func (c *Chat) RemoveParticipant(id string, opts ...MemberOption) (Receipt, error)
func (c *Chat) UpdateParticipant(id string, patch ParticipantPatch) (Receipt, error)
func (c *Chat) Members() []ParticipantState

// 生命周期
func (c *Chat) Archive() (Receipt, error)
func (c *Chat) Delete() (Receipt, error)
func (c *Chat) Fork(at ForkPoint) (Receipt, error)

// 状态：不可变快照
func (c *Chat) State() ChatState
func (c *Chat) TurnState(turnID string) TurnState
func (c *Chat) Inbox() []InboxItem
func (c *Chat) Tasks() TaskTreeSnapshot
func (c *Chat) Tool(callID string) ToolState
func (c *Chat) Snapshot() Snapshot
func (c *Chat) Subscribe(fn func(Event)) (unsubscribe func())
```

**方法只入队，不执行、不等待、不返回结果状态**。没有 `Do`，没有 `doAction(string, params)`。

### 4.3 同步门面（便捷层，不属于内核）

```go
// 一次性/脚本/测试
func (a *Agent) RunOnce(ctx context.Context, targets []Target, m Message, opts ...ChatOptions) (Reply, error)

// 已有 Chat
func (c *Chat) Ask(ctx context.Context, m Message) (Reply, error) // = Send + WaitTurn
func (c *Chat) WaitTurn(ctx context.Context, turnID string) (Reply, error)
func (c *Chat) WaitIdle(ctx context.Context) error
```

同步门面由公开事件实现，不改变内核的零 wait 语义。

### 4.4 Receipt 与错误

```go
type Receipt struct {
    CommandID string
    TurnID    string
    Seq       uint64
    Accepted  bool
    Code      string // queue_full / invalid / deleted
}
```

- 同步拒绝：队列满、命令非法、会话已删。
- 异步拒绝：事件 `command_rejected{command_id, code}`；状态校验发生在 loop 内。
- 错误码至少包含：`busy`、`not_insertable`、`tool_not_detachable`、`tool_not_interruptible`、`target_gone`、`stale_actor`、`store_conflict`、`session_closed`。

---

## 5. 核心语义

### 5.1 每 Chat 一条有序 mailbox

入队的内容：

- 命令：Send / Stop / ResumeTurn / Retry / Inbox* / Tool* / TaskCancel / AskAnswer / Archive / Delete / Fork / UpdateConfig；
- 外部结果：工具回执、ask 回答、异步任务终态、LLM step 完成/失败；
- 定时器：自动续写宽限、重试退避、ask 超时。

**不入队**：SSE token 增量（直接 emit `llm_delta`）；只读查询（走快照）。

规则：

- FIFO；每 Chat 串行；跨 Chat 并发。
- **入队即持久化**：Enqueue = 写 `inbox/spliced` 事件（Store），claim = 删除 splice；内存队列只是物化视图。崩溃后可由日志重建 pending（dsh 的 durable inbox 验证）。
- 有界队列 + 非阻塞投递；满 → 同步 `Receipt{Accepted:false, Code:"queue_full"}`。
- 状态变更在 loop 内校验，失败走 `command_rejected`。

### 5.2 零 wait / 伪异步

- 所有外部结果都是消息；不用 `Inbox.Wait` / `time.After` 阻塞。
- 工具等待 = 状态 `awaiting_tool`（工具体执行/回执）；外部任务等待 = `awaiting_task`（工具已返回 `poll_after`）；ask = `awaiting_user`；自动续写 = `awaiting_continue`。
- 取消 = 投递 Stop + cancel ctx；**不 join goroutine**，终态消息随后到达。
- 定时器由共享 timer 轮/堆投递消息，不占 per-session goroutine。
- 持久化是 loop 内同步事务（V1）；不在外部结果上等待。

### 5.3 Turn 与 Actor

- Turn = 一次用户意图 → 最终回复的完整事务；Step = 一次 LLM 调用。
- **Actor 在 Turn 创建时快照，轮内不可变**：agent / LLM / thinking / role / tools 策略。
- 配置解析优先级：**消息显式覆盖 > agent 定义 > ChatConfig > 进程默认**。
- LLM 配置变更对当前轮无效；下一次开轮生效；要立刻用新配置救当前轮 → `Retry(turnID, WithActor(...))` 开**新 attempt**（新 turn_id + `retry_of`）。
- 同一 turn 内不允许换角色/模型；需要换身份 → 开子轮（sub-turn / work session）。

### 5.4 Role 的归属

| role 含义 | 归属 |
|---|---|
| 协议角色 `system/user/assistant/tool` | **Message**（一轮内自然多角色） |
| 执行身份（agent/persona/LLM/tools/权限） | **Turn.Actor**（创建时定，轮内不变） |
| 群聊参与者角色（planner/reviewer） | **Participant**（Chat 内部，跨轮稳定） |
| Step 级 role | **不存在**；需要换身份就开子轮 |

### 5.5 Inbox 与 ExecutionRequest

```go
type InboxItem struct {
    ID         string
    Text       string
    Delivery   Delivery  // Auto / InsertOnly / QueueOnly
    Request    ExecutionRequest
    Mentions   []string  // 群聊
    CreatedAt  time.Time
}

type ExecutionRequest struct {
    Agent     Opt[AgentRef]        // 缺省 "default"
    LLM       Opt[LLMRef]          // Auto / Pinned
    Thinking  Opt[ThinkingConfig]
    Role      Opt[RoleRef]         // 群聊目标角色；单聊空
    Tools     Opt[ToolSelector]    // 只允许收窄
    // Scenario 不作为请求轴
}

type Opt[T any] struct {
    Mode  OptMode // Inherit / Auto / Pinned
    Value T
}
```

规则：

- **插话（InsertOnly）**：进入当前 Turn，继承当前 Turn 的 Actor；其中的 LLM/role 不生效。能否**立即**插入取决于 `Turn.Interruptibility`（§5.11.1）：`AllInterruptible` 立即插入；否则默认 `InsertAtSafePoint`（inbox `blocked`，下一个安全点自动插入），`StrictInsert()` 则同步拒绝 `not_insertable`。
- **排队（QueueOnly）**：开轮时解析；`Inherit` 用当时的 ChatConfig，`Pinned` 用条目快照，`Auto` 由 ModelPolicy 决定。
- **Auto 模型**：Turn.Actor 记 `ModelPolicy=auto`，每个 Step 记录实际模型。
- **权限只收窄**：`Pinned.Tools` 与当前允许集求交；不能凭旧快照扩权。
- 提示词选择属于内容，冻结在条目里；scenario 由 agent/chat 在组装时解析，不进入请求。
- 群聊条目不塞单聊 Actor；用 `Mentions` 指定 agent/role，由 GroupPolicy 解析。

### 5.6 生命周期

```
created → restoring → idle ⇄ busy
                 ↘ archived (resume → restoring)
任何 → deleted
idle 快照 → fork → 新 Chat(created → restoring)
```

- **Resume（Agent 级）**：全面恢复 messages + turns + inbox + tasktree + 挂起 ask + 工具调用 + 最后一份 TurnState。恢复后**不自动跑**：未完成轮标记 `interrupted`，发 `turn_interrupted`，然后 `session_restored` + `chat_idle`。
- **ResumeTurn（Chat 级）**：续跑被中断/截断的轮；与 Resume 区分。
- **Archive**：只隐藏/只读；要求 idle 且 inbox 为空；不丢待发消息。
- **Delete**：破坏性；idle 且 inbox 为空才能执行；清空 inbox 并在事件里上报被丢弃条目。
- **Fork**：以 turn/message 边界复制；默认只复制已提交历史，`WithPendingInbox()` 才带待发消息；新 Chat 独立 lineage。
- **Storage=Memory**：生命周期与持久 Chat 相同（idle/archive/delete/fork 都在内存内），但进程退出即消失；对已消失的 ephemeral Chat 调 `ResumeChat` 返回 `ErrEphemeralGone`。

**idle 定义**（边沿触发）：

```
mailbox 空 && inbox 空 && 无 running turn
&& 无 inflight 工具/异步任务/待答 ask
&& 无待触发定时器 && 无正在收流的 step
```

### 5.7 事件

```go
type Event struct {
    Seq         uint64 // 每 Chat 单调；含 delta
    Type        EventType
    ChatID      string
    TurnID      string
    Round       int    // 群聊
    Participant string // 群聊
    Step        int
    Time        time.Time
    Data        any    // 未知 Type 允许透传
}
```

事件三层：

1. **原始流**：`llm_delta` / `llm_reasoning_delta`。不入命令队列，不持久化。
2. **语义项**：`message_committed` / `tool_call_*`（含 `waiting` / `woke` / `interrupted`） / `ask_*` / `task_updated` / `inbox_changed` / `inbox_blocked` / `inbox_unblocked`。
3. **生命周期与命令**：`chat_busy/idle/restored/archived/deleted/forked`、`turn_started/completed/failed/interrupted`、`step_started/completed`、`command_accepted/rejected`、`error{scope,code,retryable}`。

规则：

- **Agent 是唯一 Seq 分配点**；Chat 不自行编号。
- 状态事件先落库、后 emit；delta 不落库。
- 多订阅者各自游标与只读副本；慢消费者只丢 delta，并补 `event_lagged{seq}`。
- 重连：`Snapshot()` 带 `seq`，客户端从 `+1` 订阅；服务端保留小 ring buffer 补洞。

### 5.8 持久化：Store 端口，不用 callback

```go
type Store interface {
    LoadChat(ctx, scope Scope, chatID string) (LoadedChat, error)
    Tx(ctx, scope Scope, chatID string, fn func(Tx) error) error
}

type Tx interface {
    AppendEvents(events []StoredEvent) error
    SaveSnapshot(s Snapshot) error
    UpsertTurn(t TurnRow) error
    CommitInbox(ids []string, msgs []Message) error
    RemoveInbox(id string) error
    ...
}
```

- **事件日志是 source of truth；快照是物化派生**；`temp:` 只活在当前 Turn 内存。
- **pending writes**：正在飞的 step / 工具 / ask 与已提交状态分开；`Snapshot()` 明确 `committed` 与 `pending`。
- **durability 三态**：`sync`（每事务提交，V1 默认）/ `async`（ordered writer，需 `command_durable{seq}`）/ `exit`（归档批量）。
- **schema 版本 + migration**：从第一天就有，拒绝 gob/字节级兼容补丁。
- **单一权威**：不许出现“Session 一份、RunState 一份、服务端 conversation 一份”。
- **进程内同步调用**：Store 实现不得经 MQ round-trip；Agent 与 data 同进程时直接调 Service。
- **callback 只观察，不落库**。Chat 自己的状态必须走 Store。

#### 存储模式（简化 API 的关键）

| 模式 | 写入 | 可恢复 | 用途 |
|---|---|---|---|
| `External`（默认） | 宿主注入的 `Store`（事件日志 + 快照 + pending 由宿主实现） | 由宿主实现决定（通常跨进程） | 正常会话 |
| `Memory` | 内置 `MemoryStore`（事件日志 + 快照同样齐全） | 仅进程内 resume/fork；退出即消失 | 临时会话、预览、测试、subagent |

- `Temp` 不再表示“写库后清理”，而是 `Storage: Memory` 的别名/语法糖。
- Memory Store 与 External Store 是**同一端口、同一语义**；内核只提供 Memory 实现，不内置文件/SQLite。
- Memory Chat 的 `Delete`/TTL 到期 = 直接丢弃；`Archive` 仅进程内可见。
- 一个 Agent 可同时持有 External Store（`Config.Store`）与内置 Memory Store；`ChatOptions.Storage` 决定。Memory 模式不产生任何 DB 写入。

### 5.9 群聊、成员与模式转换

**成员集合是唯一真相，Mode 是派生视图。**

```
Chat = board session（用户可见消息 / 展示板）
     + participants[]（每个成员一个 work view / 子 namespace）
     + GroupPolicy（纯决策：下一轮谁发言）
```

- 单聊 = `len(participants) == 1`；群聊 = `len >= 2`。
- **结构统一**：即使单聊也按“board + 1 个 participant”建模（单聊的 work view 可直接复用 board 存储，避免双写）；因此 **加人/踢人不是“换模式重建会话”，而是成员操作**。
- `Chat.Mode()` 返回 `EffectiveMode`（由成员数 + Group 策略推导）；`ChatOptions.Mode` 只作为创建时的初始意图/约束（例如显式 `group` 允许 1 人观察位）。

#### 成员操作（全部入队，原子生效于 round/turn 边界）

| 操作 | 语义 | 事件 |
|---|---|---|
| `AddParticipant(t, opts)` | 加入成员；按 `TranscriptPolicy` 交接历史（full / summary / from-now）；创建/绑定其 work view；必要时触发欢迎/介绍轮 | `participant_added` / `mode_changed` / `handoff_committed` |
| `RemoveParticipant(id, opts)` | 在安全点停止其当前 turn；归档其 work view；取消或转移其挂起任务；展示板发系统消息 | `participant_removed` / `mode_changed` / `task_reassigned` |
| `UpdateParticipant(id, patch)` | 改 role / LLM / 工具策略 / 显示名；**下一轮生效**（Actor 快照不回溯） | `participant_updated` |
| `Members()` | 只读快照：id / agent / role / status（invited/active/busy/leaving/removed） | — |

#### 人类语义细节

- **单聊加人 → 群聊**：不重建 Chat；已有成员保留上下文，新成员按 `TranscriptPolicy` 获得历史摘要/全文/从今往后；`mode_changed{single→group}`，并触发一次“介绍/交接”轮（由 GroupPolicy 决定发言顺序，或由系统消息完成）。
- **群聊踢人 → 单聊**：最后一个被移除者归档；剩 1 人时 `mode_changed{group→single}`；不自动删除 Chat。若剩 0 人 → Chat 进入 `empty` 状态，等待新成员或 archive。
- **成员变动通知**：展示板写系统消息（可见、可审计），同时发 `participant_*` 事件；模型可见的交接内容由 `TranscriptPolicy` 控制，避免把敏感历史无脑广播。
- **在飞工作**：移除成员时先请求安全点（当前 step/tool 完成或协作取消）；其 pending 工具/任务按 `ReassignPolicy`（cancel / transfer / detach）；未消费的 inbox 项保留或退回。
- **顺序**：成员操作与 Send 走同一条 mailbox；在 round 边界原子应用，避免“发言中途换人”。

#### Turn vs Round

- Turn 是某参与者的执行事务；Round 是群聊一大轮，包含多个 participant turn。
- `Chat.State().Round` / `Members()` / `ActiveTurn` 共同表达“当前谁在说、谁在等、谁空闲”。
- `GroupPolicy.Next(state)` 是纯决策；callbacks 只观察，不能决定发言者。`Mentions` 只作为输入提示，最终由 Policy/配置裁决。
- 展示板只收“上屏”的结论；work view 保留各自历史；事件统一 Chat 级 Seq。

### 5.10 工具：策略、元数据与可中断性

```go
// 工具声明面 = read_only + risk（只读即无外部副作用、可安全 abort）。
// WaitInterruptible 是运行时事实（宿主/默认填充），不属于 .tool.md 声明面。
type ToolMeta struct {
    ReadOnly          bool // 不改外部状态（幂等；可安全 abort）
    WaitInterruptible bool // 等待期可安全放弃/恢复；未声明工具默认 true
    Risk              Risk // low/medium/high/irreversible（审批/沙箱提示）
}

// ToolPolicy 是**宿主**策略容器（内核不实例化）：审批/沙箱/异步/超时。
type ToolPolicy struct {
    Allow, Deny     []string
    RequireApproval []string
    Async           map[string]AsyncMode
    Timeout         map[string]time.Duration
    Sandbox         SandboxRule
}
```

- 层级：进程默认 → agent 定义 → ChatConfig → Turn.Actor → 单次调用；**只收窄**。
- 拒绝发 `tool_call_denied{code, tool, reason}`；审批/警告/沙箱/异步共用一套策略。
- **取消模式只由 `read_only` + `risk` 决定**：`risk=irreversible` → cooperative（绝不 abort）；
  `read_only=true` → abort；其余 → cooperative。`wait_interruptible` 独立于取消模式，
  只决定等待期能否插话/放弃（默认 true，保持既有语义）。
- **长轮询工具反模式**：工具内部 `sleep`/轮询会让同步 `Dispatch` 阻塞，插话无法打断。
  正确做法：工具只做一次查询，返回 `{state:"running", poll_after}`；引擎进入 `awaiting_task`，
  由 `task_done` / `inbox insert` / 定时器三源唤醒。
- 同一 Step 的多个工具：有界并发 + 首错仲裁 + 按 call id 顺序合并为一个批次回执。
- 可中断等待的建模见 §5.11.1（`waiting` + `Interruptible` 字段，不新增并列状态）。

### 5.11 状态显式化（State Model）

每个对象只有**一个 Status 枚举 + 必要子状态**；状态从事件日志推导，不接受隐藏字段。

| 对象 | 状态 |
|---|---|
| Chat | `created / restoring / idle / busy / archived / deleting / deleted / empty`（empty = 群聊无成员） |
| Session | `active / parked / archived / deleted`（board 与 work view 同一状态机） |
| Turn | `pending / running / awaiting_tool / awaiting_task / awaiting_user / awaiting_continue / retrying / complete / incomplete / error / interrupted / superseded`（superseded = Retry 替换） |
| Step | `pending / running / streaming / tool_batch / retrying / complete / failed / cancelled` |
| ToolCall | `Phase: pending / dispatched / running / waiting / detached / settled`；`settled.Outcome: done / error / cancelled / interrupted`（见 §5.11.1） |
| Task | `pending / running / done / error / cancelled / detached` |
| Ask | `pending / answered / expired / cancelled` |
| Member | `invited / active / busy / leaving / removed` |
| InboxItem | `queued / blocked / claimed / inserted / consumed / discarded`（blocked = 等安全点插入） |
| Retry | `scheduled / running / exhausted / succeeded` |

#### 5.11.1 等待与可中断性（`task_status` 类）：状态保持正交

**不要引入 `interruptable_waiting` 作为 ToolCall 的并列状态。** 可中断性是 `waiting` 的一个维度，不是生命周期阶段；做成状态会与 `running / detached / settled` 组合爆炸，并产生大量非法中间态。插话能否抢占是 **Turn 的派生能力**，不是某个 ToolCall 的状态。

```go
type ToolPhase string
const (
    ToolPending    ToolPhase = "pending"    // 已决定调用，未派发
    ToolDispatched ToolPhase = "dispatched" // 已交给 Invoker，未开始执行
    ToolRunning    ToolPhase = "running"    // 工具体在执行
    ToolWaiting    ToolPhase = "waiting"    // 等待外部结果/任务/事件
    ToolDetached   ToolPhase = "detached"   // 已转异步，回执与终态分离
    ToolSettled    ToolPhase = "settled"    // 终态；由 Outcome 区分
)

type ToolOutcome string // done / error / cancelled / interrupted
type WaitKind    string // result / task / external
type CancelMode  string // cooperative / abort / none

type WaitSpec struct {
    Kind     WaitKind
    Ref      string    // call_id / task_id / event key
    Deadline time.Time // 零值 = 无超时
}

type ToolCallState struct {
    CallID        string
    Phase         ToolPhase
    Wait          WaitSpec    // 仅 waiting / detached 有效
    Interruptible bool        // 当前“等待”可否被插话安全抢占（仅 waiting 有意义）
    CancelMode    CancelMode  // 取消能力：协作 / 强杀 / 不可取消
    Outcome       ToolOutcome // 仅 settled 有效
    Reason        string      // insert / stop / timeout / task_lost / ...
}
```

`Interruptible` 只描述**当前等待**能否被插话安全抢占：`waiting` 取 `WaitInterruptible`，其余阶段恒为 `false`（插话不抢占执行中的工具体）。`detached` 不阻塞当前 Turn，不参与可中断性判定。`BodyInterruptible` 已移除（工具体抢占不纳入内核策略；长任务走任务树/子会话）。

**Turn 暴露派生能力**，不持久化为独立状态：

```go
type Interruptibility int
const (
    AllInterruptible  Interruptibility = iota // 所有阻塞等待都可安全抢占（detached 不计）
    Partial                                   // 可抢占与不可抢占并存
    NotInterruptible                          // 全部阻塞项都不可抢占
)

type TurnState struct {
    Status           TurnStatus
    Wait             WaitSpec
    Inflight         []ToolCallState
    Interruptibility Interruptibility // 每次从 Inflight 重算
}
```

| 在飞集合（不含 `detached`） | Interruptibility | 插话（InsertOnly）处理 |
|---|---|---|
| 空（或只剩 `detached`） | `AllInterruptible` | 立即插入 |
| 全部是 `waiting` 且 `Interruptible=true` | `AllInterruptible` | 立即插入，抢占等待，插入帧结束后恢复等待 |
| 全部处于 `dispatched` / `running`（插话不抢占执行中的工具体） | `NotInterruptible` | 默认 `InsertAtSafePoint`；严格模式同步拒绝 |
| 其余（部分可抢占） | `Partial` | 默认 `InsertAtSafePoint`；严格模式同步拒绝 |

插话是“**在等待上打一个楔子**”，不是“把工具执行砍掉”：

- `AllInterruptible`：先跑插入帧（user message + 对应 LLM step），再恢复原来的等待。
  事件 `tool_call_interrupted{reason:"insert", resumable:true}`；恢复时发 `tool_call_waiting{...}`。
- `Partial` / `NotInterruptible`：条目进入 inbox 的 `blocked` 子状态（**不是阻塞线程**），
  发 `inbox_blocked{reason:"side_effect_in_flight"}`；在下一个安全点（工具批次结束）自动插入并发
  `inbox_unblocked`。调用方要求立即插入时用 `StrictInsert()` → `command_rejected{code:"not_insertable", reason:"side_effect_in_flight"}`。
- `QueueOnly` 不参与抢占；`Stop` 走取消而非插入（见下）。

#### 5.11.2 `task_status` 的正确形状

```
tool_call_started{name:"task_status"}
→ 工具立即返回 {state:"running", poll_after:5s}   // 工具内不 sleep、不轮询
→ ToolCall: running → waiting{Kind:task, Ref:task_id, Interruptible:true}
→ Turn: awaiting_tool → awaiting_task
→ 三源唤醒：task_done / insert 抢占 / poll 定时器到期
```

- 插件当前 `timeout>0` 在工具内阻塞轮询的实现必须改掉（它与同步 `Dispatch` 冲突）：
  `task_status` 只做一次查询并返回 `poll_after`；等待由引擎状态机承担。
- 唤醒后重新查询一次；`task_done` 直接合成工具结果，`poll_after` 到期则再查一次并续期。
- resume 时 `waiting{Kind:task}` 重新武装 poll；任务已不存在 → 合成
  `settled{Outcome:error, Reason:"task_lost"}`，不留悬空 tool_call。

#### 5.11.3 转移表与事件

| From | Trigger | To | 说明 |
|---|---|---|---|
| `pending` | dispatch | `dispatched` | 入工具批次 |
| `dispatched` | result | `settled(done/error)` | 同步工具 |
| `dispatched` | wait | `waiting` | 工具返回 `poll_after` |
| `running` | wait | `waiting` | 长任务/长轮询 |
| `running` | result | `settled(done/error)` | |
| `waiting` | wake(result) | `running` | 同一工具继续处理 |
| `waiting` | wake(task_done) | `settled(done/error)` | 合成结果 |
| `waiting` | insert | `waiting` | `Interruptible=true`；插帧后恢复等待 |
| `waiting` | stop/cancel | `settled(cancelled/interrupted)` | 按 `CancelMode` |
| `waiting` | deadline | `settled(error:timeout)` | |
| `running` | detach | `detached` | 回执与终态分离 |
| `detached` | terminal | `settled(done/error/cancelled)` | |
| `settled` | 任何 | ✗ | 终态不可翻转 |

事件（细粒度事件与 `state_changed` 并行）：

- `tool_call_waiting{call_id, kind, ref, deadline, interruptible}`
- `tool_call_woke{call_id, reason: task_done|poll|manual}`
- `tool_call_interrupted{call_id, reason: insert|stop, resumable}`
- `tool_call_ended{call_id, outcome, reason}`
- `inbox_blocked{id, reason}` / `inbox_unblocked{id}`

`tool_call_interrupted` **默认不是终态事件**：`resumable=true` 只表示等待被短暂抢占；只有
`resumable=false`（Stop/放弃等待）才对应 `settled{Outcome:interrupted|cancelled}`。

终态语义：`interrupted` = 因插话/Stop 被系统放弃（不可恢复）；`cancelled` = 显式
`ToolCancel/TaskCancel`；两者都保留 `Reason`，不合并成“失败”。

**UI 标签是派生视图，不是状态转移目标**：

| 条件 | 展示 |
|---|---|
| `Phase==waiting && Interruptible` | 等待中（可插话） |
| `Phase==waiting && !Interruptible` | 等待中（不可插话） |
| `Phase==running` | 执行中 |
| `Phase==detached` | 已转异步 |
| `Phase==settled` | 由 `Outcome` 渲染（完成/失败/取消/中断） |

**Stop 与插话不同**：`StopGraceful` 在当前工具/步骤边界停；`StopImmediate` 对
`CancelMode=cooperative` 的工具取消等待并 `settled(cancelled)`，对 `abort` 发 ctx 取消但不保证停，
对 `none` 只能等其自然结束；Stop 不会伪造 `interrupted` 终态。

规则：

- 每个对象有**合法转移表**；非法转移显式失败（`illegal_transition`），不静默吸收。
- **终态不可翻转**：`settled` 只能由 `Outcome` 区分，不能再回到 `running/waiting`；迟到的重复结果丢弃并发 `error{scope:"tool",code:"late_result"}`。
- `Interruptibility` 是**派生值**，不落库；resume 后由 `Inflight` 重算，避免与工具快照不一致。
- 插话抢占只改变 `Wait`（可恢复），不改 `Outcome`；只有 Stop/放弃等待才产生 `cancelled`/`interrupted` 终态。
- 每次转移发 `state_changed{scope, id, from, to, reason, attempt}`；细粒度事件（`turn_*` / `tool_*` / `participant_*`）继续保留给专用消费者。
- `Snapshot()` 是全部对象的只读投影 + `Revision`（最后 Seq）+ `Idle`；`TurnState()` 含 step/tool/ask/retry 子状态。
- **状态只经命令改变**；没有“直接 set 字段”的 API。
- **Retry 是一等状态**：

```go
type RetryState struct {
    Attempt   int
    Max       int
    NextAt    time.Time
    LastError string
    Budget    time.Duration
    Phase     RetryPhase // scheduled / running / exhausted / succeeded
}
```

事件：`retry_scheduled{attempt,next_at}`、`retry_started`、`retry_exhausted`、`retry_succeeded`；UI 可直接渲染“第 2 次重试，3s 后”，不需要轮询。

- **禁止隐藏状态**：不许用 3 个布尔字段拼一个状态；不许把“正在重试”只记在日志文本里。pending writes / inflight / timers 都必须是快照里的显式字段。

---

## 6. 与开源框架对照

已下载并只读分析（`E:\BizWorks\oss-refs`）：

| 框架 | 版本 | 定位 |
|---|---|---|
| Google ADK Go | `google.golang.org/adk v1.10.0` | Agent 树 + Runner + Session 事件日志 |
| Google ADK Python | `google-adk 2.15.0` | 全家桶 + Workflow 图引擎 + eval |
| Eino | `cloudwego/eino v0.9.23` | 图编排 + ADK TurnLoop |
| LangGraph | `1.2.24` / checkpoint `4.3.2` | Pregel + checkpoint + interrupt |
| OpenAI Agents | `openai-agents 0.26.0` | 轻量 agent loop + RunState |
| DeepSeek Harness (dsh) | 本地仓 `E:\BizWorks\deepseek-harness` | 见 §6.5 |

### 6.1 能力矩阵

`✅ 有 / ◐ 部分 / ❌ 无`

| 能力 | ADK-Go | ADK-Py | Eino | LangGraph | OpenAI Agents | 本设计 |
|---|---|---|---|---|---|---|
| Chat 作为唯一公开聚合 | ❌ | ❌ | ❌ | ❌ | ❌ | **✅** |
| 每会话有序 mailbox | ❌ | ❌ | ◐ TurnLoop | ❌ | ❌ | **✅** |
| 写命令 Receipt / 拒绝事件 | ❌ | ❌ | ❌ | ❌ | ❌ | **✅** |
| 持久 per-session `Event.Seq` | ❌ | ❌ | ❌ | ◐ 内存 | ❌ | **✅** |
| Turn 不可变 Actor 快照 | ❌ | ❌ | ◐ | ◐ | ❌ | **✅** |
| Resume（全面恢复） | ◐ | ✅ | ✅ | ✅ | ◐ | **✅** |
| Fork / rewind | ❌ | ◐ | ❌ | ✅ | ❌ | **✅** |
| Archive / 软删除 | ❌ | ❌ | ❌ | ◐ | ❌ | **✅** |
| 群聊 / 发言策略 | ❌ | ❌ | ❌ | ❌ | ❌ | **✅** |
| HITL（ask/审批/长任务） | ✅ | ✅ | ◐ | ✅ | ◐ | **✅** |
| 事件分类完备度 | ◐ | ◐ | ◐ | ◐ | ◐ | **✅** |
| 无 MQ/传输依赖 | ✅ | ✅ | ✅ | ✅ | ✅ | **✅** |

### 6.2 被验证的选择（保留）

1. 端口注入（全部框架）。
2. 事件流驱动 UI（ADK Event / LangGraph stream modes / OpenAI stream events）。
3. 单次 turn 状态机（ADK Invocation / OpenAI NextStep / LG Pregel / Eino TurnLoop）。
4. 配置在轮边界解析（Eino PrepareAgent / OpenAI 每轮 get_all_tools / ADK-Py 处理器重建）。
5. append-only 日志 + 物化状态（ADK / LangGraph）。
6. 工具目录按 step 动态解析（ADK Toolset / OpenAI）。
7. 同一 step 工具并行、按顺序合并（ADK / OpenAI / Eino）。
8. HITL 用稳定 ID + 类型化应答（LangGraph interrupt id + response_schema；ADK long-running ids）。

### 6.3 本设计的独有项（必须自建）

1. Chat 聚合与生命周期（archive/delete/resume/fork 语义）。
2. 每 Chat 有序 mailbox + `command_rejected` 错误分类。
3. 持久 `Event.Seq` 与多订阅者隔离。
4. 不可变 Actor + 三态 `ExecutionRequest` + 权限收窄。
5. 群聊 board + work view + GroupPolicy。
6. 显式 Retry attempt（新 turn_id + retry_of）。
7. 真零阻塞（Eino TurnLoop 最接近，但不完整）。

### 6.4 五个框架给出的关键反例

- ADK：同 session 并发 run 靠存储层 stale 检查；共享 Agent 对象可被原地修改。
- Eino：整包 gob checkpoint、2000 行 TurnLoop、无 Seq/ack。
- LangGraph：run 内阻塞推进；StreamChannel 单消费者。
- OpenAI：Agent 浅 clone 共享列表；历史权威可能分裂在 Session / RunState / 服务端 conversation。
- 全部：没有 Chat 聚合与群聊。

### 6.5 DeepSeek Harness (dsh) 对照

**dsh = DeepSeek Harness**（`E:\BizWorks\deepseek-harness`）：DeepSeek 开源的 coding agent harness，TypeScript monorepo + Node，基于 Cordis「everything-is-a-plugin」，运行形态是 CLI / Web / Electron，SDK 走 JSON-RPC over stdio；不是库优先的 SDK。

#### 6.5.1 对象模型：Session 是公开实体，Agent 是唯一 live 句柄

- **Session = append-only 事件日志**，是唯一 source of truth；模型历史由 `deriveMessages()` 从日志推导。
- **Agent = live handle**，`Agent.id == SessionId`；一个 Session 同时最多一个 live Agent。
- **没有 Chat / Thread / Run**；Turn/Step 只是日志边界（`turn/start/end`、`step/start/end`），不是对象。
- **Inbox 是持久 pending 列表**（`next-turn` / `next-step`），每次变更写 `agent/inbox/spliced` 事件。
- UI 的 “Conversation” 是客户端组装层，不是服务端聚合。

**与我们的差异**：我们把 Chat 作为唯一公开聚合，Session/Turn/Step 全内部；dsh 反过来把 Session 公开、Agent 作为句柄，没有 Chat。我们的 Chat 更贴近产品/UI 语义，但要注意别把 Chat 做成 god object（见 6.5.6）。

#### 6.5.2 执行/并发：per-session 串行 driver，没有全局 loop

- 每个 Session 一个 `ReactLoopAgent`，driver 是 `kick()` 内的 `while (await this.turn())`；**turn/step 串行**。
- **没有全局事件循环/中央调度器/全局队列**；跨 Session 的并发由 Node 单线程 event loop 交错。
- **Mailbox 有，且持久化**：`followup() → next-turn`、`steer()/inject() → next-step`；claim 是一次“纯删除” splice。
- **零阻塞但无背压**：send 同步 append 即返回（无 Receipt）；inbox 无容量上限；真正的容量控制放在边缘（工具并发 10、子 agent 8、job 10）。
- **取消是协作式、turn 级**：`AbortController`；已启动工具 drain，未启动补 `ABORTED_BEFORE_DISPATCH`；没有 step 级 abort，也没有抢占。
- **定时器不在 loop 内**：Schedule / Jobs / userQuestions 在外围生成输入或独立任务，再投递到 inbox。

**结论**：dsh 独立选择了与我们 §9 相同的 **per-session actor**，而不是单一大 loop。差别在运行时：Node 单线程下“同步阻塞会卡住所有 Session”，Go 的 goroutine 没有这个问题。

#### 6.5.3 状态与持久化

- 日志是唯一真相；**projection 是物化读模型**（带 `asOfSeq`），不是可写快照。
- **write-behind + flush barrier**：`session/event` 同步通知，backend 批量写；只有 `flush` 才是 crash-safe。语义 checkpoint 在“模型请求前 / 顶层工具体前 / step 边界”强制 flush，失败 fail-closed。
- **单写者 lease**：每个 Session 一个写句柄，第二个写打开报 `SessionAlreadyOwnedError`。
- **resume**：重新拿写句柄、读历史、补齐被 crash 打断的 turn（`interruptedTurnClosers`），为缺失的工具结果合成 `TOOL_NOT_STARTED / TOOL_OUTCOME_UNKNOWN`。
- **fork**：复制含边界的精确前缀 + inherited marker，并为 open step 补缺失工具结果、以 `forked` 原因关闭 step/turn。
- **archive** 是 **admission seam**：先问 owner（running turn / jobs / subagents / timers），可 `stopActivity` 再归档；归档后 `pre-step` 被 gate 成 `blocked`。
- **delete 不存在**；**rewind 没有等价 API**（只能 fork 到某 seq）。
- 每 Session 单调 `seq = log.length`；但 **live `agent/*` 事件没有 seq**，assistant 流用 `revision + 稠密 index + committed seq`。

**可借鉴的硬实现**：resume 的“中断轮修复 + 工具结果对账”、fork 的“精确前缀 + open step 收口”、archive 的“先问 owner 再停”、live/durable 事件分离。

#### 6.5.4 工具与权限

- **step-owned `ResolvedToolSet`**：每个 step 用 `{agent, modelSelection}` 解析一次，step 结束 dispose；retry 复用。这相当于“step 级 actor 工具快照”。
- 执行管线固定：`pre-execute`（allow/deny/ask）→ guard → `execute`（可换 signal）→ `post-execute` → 工具 `finalizeContent` → `result`（只观察）。
- 并发：每个调用声明 `parallel` 或 `exclusive`（barrier）；有界滚动池；**结果按模型顺序提交**，即使 dispatch 重叠。
- 审批 **fail-closed**：只有 `allowed-once` 允许；policy 只有 `ask | never`；沙箱三模式 **per-call 解析**，不是开轮冻结。
- 子 agent 权限在创建时固化，**只能内窄不能外扩**。
- 长任务 = Jobs（状态机、有界输出环、kill/wait）；**没有抢占式中断正在执行的工具体**；`timeoutMs` 只是声明，必须挂 policy 包装器。

**对 `task_status` 问题的回答**：dsh 没有“插话抢占正在执行的工具体”的能力；它的做法是“job wait 带超时 + steer 消息 + 问题可跨 turn 存活”，把“等待”外置，而不是在工具里阻塞。差别在于：我们把等待外置后，进一步允许插话抢占**可中断的等待**（`waiting + Interruptible`，可恢复），而不是抢占工具体。这与 §5.10 / §5.11.1 的结论一致：**工具只做一次查询，等待交给引擎状态机**。

#### 6.5.5 多 agent 与群聊

- **subagent 树**：每个子 agent 有自己的 Session/driver；root 恒为 `lead`；`send_message` 是 steer 或启动/恢复目标；完成通知唤醒父 agent。
- **Team = subagent 树 + durable 任务板**（CAS revision、依赖 DAG、claim/complete）。
- **没有群聊、没有 GroupPolicy、没有发言者仲裁**；展示板等价物是 root Session 日志 + catalog/notice，不是独立 board session。
- 容量：`maxActiveSubagents` 满则 `ACTIVATION_LIMIT_REACHED`，**不排队**。

**差异**：我们的“一个 Chat = 展示板 + 每参与者 work session + GroupPolicy”在 dsh 中无对应；dsh 的隔离更彻底（每参与者独立 driver），但缺少统一 board 与发言策略。

#### 6.5.6 对照结论

| 维度 | dsh | 本设计 |
|---|---|---|
| 公开聚合 | Session（日志）+ Agent（句柄） | **Chat** |
| 唯一真相 | append-only 日志 + projection | 事件日志 + 物化快照 + pending writes |
| 每会话串行 | ✅ per-session driver | ✅ per-Chat mailbox/driver |
| 写命令 Receipt / 拒绝事件 | ❌（同步 throw） | **✅** |
| 持久 Event.Seq | ✅ per-session（live 事件除外） | **✅ 每 Chat，含 live 层** |
| 执行身份快照 | ◐ **step 级** ResolvedToolSet；agent 生命周期级 preset | **✅ turn 级 Actor** |
| Retry attempt | ❌ 同一 step 重试，无 retry_of | **✅ 新 turn + retry_of** |
| 群聊 / GroupPolicy | ❌（subagent 树 + 任务板） | **✅** |
| Delete | ❌ 明确不做 | **✅（需定义清楚）** |
| 权限粒度 | per-call sandbox + fail-closed approval | 开轮收窄 + per-call 校验 |
| 定时器 | loop 外，投递到 inbox | mailbox 输入 |
| 取消 | 协作、turn 级、无抢占 | 三态 Stop + 安全点 |
| 长任务等待 | job wait 超时 + steer 消息 | `waiting{task}` + `poll_after` + 插话抢占等待 |
| 运行形态 | CLI/Web/Electron，插件树 | 库 + 宿主适配 |

**被 dsh 验证的**：事件日志是唯一真相；per-session driver；持久 inbox；不可变读视图；per-session seq；archive/resume/fork；ask 可跨 turn 存活；协作式取消。

**我们独有的**：Chat 聚合、命令 Receipt/拒绝、Turn 级不可变 Actor、显式 Retry attempt、群聊 GroupPolicy、Delete。

**dsh 暴露的四个风险**：

1. **内存 mailbox 的崩溃语义**：若入队不落日志，crash 会丢已接受命令，resume 无法重建 pending。→ 修订：mailbox 入队即写 `inbox/spliced` 事件。
2. **缺 request envelope**：dsh 每次模型请求都可从日志纯函数重建（`request/header + context`）。只存 Actor 快照不够。→ 修订：Turn/Step 记录完整请求 envelope。
3. **缺中断轮修复与工具结果对账**：resume 必须补齐 `TOOL_NOT_STARTED / TOOL_OUTCOME_UNKNOWN`，否则重放会出现悬空 tool_call。
4. **Chat 聚合过重**：dsh 的 Agent/Session/Registry/Controller 分层更窄。→ 修订：Chat 只做 facade + 命令入口；状态投影、日志、工具调度各自独立对象。

#### 6.5.7 可直接搬的六条

1. **Mailbox 即日志**：enqueue = append `inbox/spliced`；claim = 删除 splice；通知 `inserted/claimed/discarded`。→ 落到 Chat mailbox / InboxItem。
2. **每个 attempt 记 request/header + context**：provider/model/effort/tools 变化时追加；重放/fork 可纯函数重建请求。→ 落到 Turn/Store。
3. **step-owned tool set + 有界池 + exclusive barrier + 按模型顺序提交**：启动前重新分类；abort 时已启动 drain、未启动补合成结果。→ 落到 ToolInvoker/Step。
4. **语义 checkpoint + fail-closed flush**：模型请求前、顶层工具体前、step 边界 flush；失败不执行。→ 落到 Store durability。
5. **Archive admission seam**：先问 owner（running turn/jobs/subagents/timers），再停再归档；归档后 gate 成 blocked。→ 落到 Chat.Archive。
6. **live/durable 事件分离**：durable settlement 先于 live end frame；live 帧可丢、可重连；durable 事件负责重放。→ 落到 Subscribe/Event。

补充两条（优先级略低）：

7. **问题可跨 turn 存活**：ask 超时释放 turn，问题保留为投影状态，回答以后台 steer 进入。→ 落到 AskAnswer。
8. **显式 ID + agent-scoped 注册**：端口调用始终带 ChatId/TurnId；作用域注册随 dispose 回卷。→ 落到 Agent/Actor。

---

## 7. 需要补充的清单（G1–G19）

| # | 缺口 | 说明 | 落到 |
|---|---|---|---|
| G1 | 事件日志 schema + 物化快照 + pending writes | 不是“写一张表”那么简单；决定恢复/fork/审计 | Store / Chat.Snapshot |
| G2 | 压缩与保留策略 | 事件会无限增长；需要“最近 N 轮 + 快照锚点 + prune” | Store / 归档 |
| G3 | schema 版本 + migration | 避免 gob 式字节补丁 | Store |
| G4 | Stop 三态 + 安全点 | graceful / immediate / after_turn；停止时落快照 | Chat / Turn FSM |
| G5 | 统一 interruption 协议 | ask / 审批 / 长任务 / 异步工具共用 id + response schema + long-running ids | Turn / Tool |
| G6 | 订阅者隔离与 lag | 每订阅者独立游标；慢消费者只丢 delta | Chat.Subscribe / Agent emitter |
| G7 | 工具策略与元数据 | read_only/risk（声明）+ wait_interruptible（运行时）；只收窄 | Actor / ToolPolicy（宿主） |
| G8 | 工具批次并发与合并 | 有界并发、首错仲裁、按 call id 合并 | Step / ToolInvoker |
| G9 | 回放/conformance 测试基线 | 脚本化 LLM/Tool/Store + 事件断言 | testkit |
| G10 | 附件/产物版本化 | 事件只记 artifact_delta，不塞正文 | Store / Snapshot |
| G11 | 持久 Seq + 重连补洞 | Snapshot(seq) + ring buffer + `event_lagged` | Agent emitter |
| G12 | 同步便捷层 | `Ask / WaitTurn / RunOnce`，用事件实现 | 公开 API 外层 |
| G13 | durable mailbox | 入队即写 `inbox/spliced` 事件；claim = 删除 splice；崩溃可重建 pending | Chat mailbox / Store |
| G14 | request envelope | 每个 attempt 记录 provider/model/effort/tools 的完整请求头，供重放/fork 纯函数重建 | Turn / Store |
| G15 | 中断轮修复 + 工具结果对账 | resume 补齐 `TOOL_NOT_STARTED / TOOL_OUTCOME_UNKNOWN`，避免悬空 tool_call | Resume / Store |
| G16 | archive admission seam | 先问 owner（running turn/jobs/subagents/timers），再停再归档；归档后 gate 成 blocked | Chat.Archive |
| G17 | Memory Store / Ephemeral | 内置 `MemoryStore` + 宿主注入 `Store`；不内置文件/SQLite；`Storage` 单一选项取代 `Temp` 布尔；Memory 模式零 DB 写入 | Store / ChatOptions |
| G18 | 成员增删与模式转换 | 单聊加人→群聊、群聊踢人→单聊；交接/通知/在飞任务处理；round 边界原子生效 | Chat / Participant FSM |
| G19 | 显式状态模型 + Retry 状态 | 每对象单一状态枚举 + 转移表 + `state_changed`；重试有 scheduled/running/exhausted | Chat/Turn/Tool/Task/Member |
| G20 | 等待外置与插话抢占 | `task_status` 立即返回 `poll_after`；`waiting` + `Interruptible` + `CancelMode`；`Turn.Interruptibility` 派生；`InsertAtSafePoint` / `StrictInsert` | Tool FSM / Turn / Inbox |

---

## 8. 可借鉴清单（B1–B18）

| # | 借鉴 | 来源 | 落到 |
|---|---|---|---|
| B1 | event log + 物化 state + `temp:` 不落库 | ADK | Store |
| B2 | `checkpoint + pending_writes` 双层 | LangGraph | Snapshot / Turn FSM |
| B3 | durability 三态 | LangGraph | ChatConfig / Store |
| B4 | buffered writer + read-your-writes | ADK-Py | Store（后续） |
| B5 | pending session write + rewind | OpenAI | Store / Resume |
| B6 | `NextStep*` 判别联合 + interruption | OpenAI | Turn FSM |
| B7 | interrupt id + response_schema + 静态断点 | LangGraph | Ask / ResumeTurn / Stop |
| B8 | long-running tool id 结束 turn | ADK | ToolDetach / 异步工具 |
| B9 | 从写日志推导任务状态 | LangGraph | Turn/Step 状态 |
| B10 | 命名化 Step 处理器管线 | ADK-Py | Step pipeline |
| B11 | branch / isolation namespace | ADK-Py / LangGraph | 群聊 work view / Fork |
| B12 | 脚本化模型 + 录制回放 | ADK / OpenAI / LangGraph | conformance |
| B13 | durable inbox splice（入队/claim 即事件） | dsh | Chat mailbox |
| B14 | request/header + request/context envelope | dsh | Turn / Store |
| B15 | 中断轮修复 + 缺失工具结果合成 | dsh | Resume |
| B16 | 语义 checkpoint + fail-closed flush | dsh | Store durability |
| B17 | archive admission seam（先问 owner） | dsh | Chat.Archive |
| B18 | live/durable 事件分离（durable settlement 先于 live end） | dsh | Subscribe / Event |

---

## 9. Loop 模型：per-session goroutine vs 单一大 loop（NIO）

### 9.1 三种候选

**A. 每 session（本设计为每 Chat）一个 goroutine（actor）**

```
Chat goroutine: for { select { case msg := <-mailbox: handle(msg); case <-timer: ... } }
```

- 优点：状态只被一个 goroutine 触碰，无需锁；阻塞（DB/插件同步调用）只影响本 Chat；panic 隔离；调试栈清晰；天然满足“每 Chat 串行”。
- 缺点：活跃 Chat 数 = goroutine 数（阻塞在 channel 的 goroutine 只占很小栈）；需要 idle 回收；全局资源（LLM/工具/DB）需额外信号量。

**B. 一个全局 loop + 多 session 队列（NIO/reactor）**

```
for { ready := poll(allSessions); for s in ready { s.handleOne(); } }
```

- 优点：单线程状态机、全局公平、内存占用按会话而非栈、定时器集中。
- 缺点：**任何阻塞调用都会卡住所有会话**；必须把 DB、插件桥、工具调用全部改成非阻塞/回调；Go 里手写 continuation 复杂度高；一个慢回调拖垮全局；panic 会杀死全部会话。

**C. 分片 loop（sharded reactor）**

```
N 个 shard goroutine，每个持有一组 Chat；Chat 是状态机，不是 goroutine。
```

- 兼顾：NIO 的低内存/全局公平 + 分片隔离；但复杂度最高，等于自建调度器。

### 9.2 为什么 Java NIO 的直觉在 Go 里不成立

- Java 选 NIO 是因为**线程昂贵**（MB 级栈、上下文切换贵），必须用少量线程多路复用。
- Go 的 goroutine 是用户态 M:N 调度，栈从 KB 起、阻塞在 channel 的成本极低；runtime 的 netpoller 本身就是 NIO。
- 在 Go 里再手写一个大 reactor，通常是**把 runtime 已经做好的事重做一遍**，还引入回调地狱。

### 9.3 决策矩阵

| 维度 | A: per-Chat goroutine | B: 单大 loop | C: 分片 loop |
|---|---|---|---|
| 状态并发安全 | 最好（单 owner） | 好（单线程） | 好（分片 owner） |
| 阻塞调用容忍 | **好**（只卡本 Chat） | **最差**（卡全部） | 中（卡一个分片） |
| 内存/万级会话 | 中（可 park 缓解） | 最好 | 好 |
| 实现复杂度 | **低** | 高（全异步化） | 最高 |
| 故障隔离 | **好**（panic 只死一个） | 差（全死） | 中 |
| 全局公平/顺序 | 无全局顺序（不需要） | 强 | 分片内强 |
| 调试/pprof | 好 | 中 | 中 |
| 与本设计契合 | **最高**（mailbox = channel） | 中 | 高 |

### 9.4 推荐

**默认采用 A：每 Chat 一个 actor goroutine。** 理由：

1. 我们的核心需求是“**每 Chat 串行 + 跨 Chat 并发**”，A 是最直接的实现。
2. Store 的 `Tx` 是同步调用；B 会让一次本地 SQLite 写卡住所有会话，这是不可接受的。
3. panic 隔离与可调试性对长跑服务更重要。
4. Go 的调度器已经承担了 NIO 的多路复用；不需要再自建。
5. **dsh 独立选择了同样的 per-session driver**：每 Session 一个 `kick()` 串行循环，没有全局调度器；容量控制放在边缘（工具 10 / 子 agent 8 / job 10），而不是中央。这与我们的取舍一致。

配套工程约束：

- **idle parking**：Chat 空闲超过阈值 → 落快照、停止 goroutine；新命令到来时懒启动。这样活跃会话数可控。
- **共享池/信号量**：LLM 并发、工具并发、DB writer 用全局 semaphore；不要让每个 Chat 无限制打满。
- **共享 timer**：用一个 timer 轮/堆，到点向对应 Chat 的 mailbox 投递消息；不要每 Chat 起 `time.After` 等待。
- **事件分发独立**：emitter 用单独 goroutine（或小池）消费事件队列；用户 callback 慢不能卡住 Chat loop。
- **有界 mailbox**：满 → 同步拒绝；避免 OOM。
- **优雅停机**：`Agent.Shutdown` 先停止接受新命令，再 drain/park，再关闭端口。

### 9.5 什么时候升级到 C（分片）

满足任一条件再考虑：

- 活跃 Chat 数达到 10 万级，且 idle parking 仍不够；
- 需要严格的跨 Chat 公平/配额（单 loop 或分片更容易做）；
- 单 Chat 的 CPU 工作量很小、主要成本在 IO 多路复用。

升级路径：`shards = GOMAXPROCS`，按 `hash(chatID) % shards` 分配；Chat 从“goroutine”退化为“状态机”，shard 循环处理 ready 队列。**不要在第一天就做**——A 的实现可以平滑演进到 C，因为 Chat 的状态与 mailbox 已经是隔离的。

### 9.6 一句话

**Go 里选 A（每 Chat 一个 goroutine + 共享资源池 + idle parking）；B（单大 loop）只在“所有 IO 已异步化且需要全局顺序”时才有意义，而我们的 Store 是同步事务，B 会把一个会话的磁盘写变成全体停顿。C 是规模化后的演进，不是起点。**

### 9.7 Go 的 socket / 运行时模型是否支持“零 wait”？

支持，而且这是 Go 的默认形态。

- Go 的 `net.Conn` 读写看起来是同步调用，但 runtime 的 **netpoller**（Linux epoll / macOS kqueue / Windows IOCP）会把 goroutine 挂起，OS 线程继续跑其他 goroutine；这就是 NIO 的多路复用，只是由 runtime 代劳。
- 因此“每个 Chat 一个 goroutine + 同步风格代码”在 IO 上不会退化成 thread-per-connection；万级会话不是问题。
- `no wait` 指**不逻辑等待外部结果**（turn/tool/ask 的完成），不是“禁止阻塞系统调用”。真正要避免的是：
  - 在 loop 里 `Wait()` 某个结果再继续；
  - 在 loop 里无限期 sleep/轮询；
  - 在 loop 里等另一个 goroutine/回调返回。
- 两类阻塞要显式处理：
  1. **网络**：由 netpoller 托管，配 context/deadline；不占死 OS 线程。
  2. **文件 / DB / 同步 C 调用**：可能占用一个 OS 线程。用**有界 worker pool**（Store writer、工具执行池）承接，loop 只收“结果消息”；不要直接在 loop 里做长事务。
- 如果坚持“单线程 reactor”，可以用 `netpoll`/`gnet` 自建，但对 agent 负载是负优化：一次同步 DB 就卡住整个 reactor。
- 结论：**Go 的 socket 模型天然支持 per-session loop；不需要手写 NIO，只需要保证“结果以消息回来”。**

---

## 10. 迁移路线

| 阶段 | 内容 | 验收 |
|---|---|---|
| P0 | 冻结契约：API、Event 类型、Store schema、Receipt/错误码、Resume/Fork 语义 | 文档评审通过 |
| P1 | 新增根 `agent` 包，门面先包现有 chat/session/runner，行为零变化 | 主仓可切换一个调用点 |
| P2 | Store：事件日志 + 快照 + pending writes + durable mailbox + schema 版本 | 恢复/回放测试通过 |
| P3 | 下沉编排：turn/inbox/retry/membership/state/group 进 `internal/run`；主仓 `llm/server` 变适配器 | e2e 契约不变 |
| P4 | 删除主仓编排与 chat 过渡 API；加导出面白名单 | 依赖守卫全绿 |
| P5 | 群聊 GroupPolicy、成员增删/模式转换、工具策略、等待外置与插话抢占、显式状态与 Retry 事件、conformance 基线 | 单聊/群聊/状态/插话抢占场景覆盖 |

> P4 落地状态（2026-11-26）：主仓编排删除（P4.1）与导出面白名单（P4.3）已完成。P4.2（删除 chat 过渡 API）
> **已决策为“保留一个版本窗口”**：本版本对 `chat.Engine` 执行面与 `chatadapter.Runner` 标 `Deprecated` 并给出
> 迁移说明（`chat/doc/design.md`、`chat/doc.go`），**下个版本删除**；详见 parity-matrix 的 P4.2 行与决策记录。

---

## 11. 不变量（红线）

1. **单一 Store 权威**：不允许 Session / RunState / 服务端 conversation 三处各存一份历史。
2. **每 Chat 单调 Seq**：只有 Agent emitter 分配；任何重编号都是 bug。
3. **Actor 不可变**：轮内不改 agent/LLM/thinking/tools；换身份开新轮。
4. **权限只收窄**：显式覆盖不能扩权。
5. **callback 只观察**：决策走 Policy；回调返回值不得改变执行。
6. **Agent 不依赖 MQ / data / UI**：MQ 只出现在宿主适配层；内部队列是进程内 channel。
7. **零阻塞等待外部结果**：工具/ask/LLM 的终态都是消息。
8. **先落库后发状态事件**：UI 不显示未持久化状态（delta 例外）。
9. **成员变更原子**：只在 round/turn 边界生效；不允许在发言中途换人/换身份。
10. **状态显式**：每个对象单一状态枚举，从事件日志推导；禁止隐藏状态或用多个布尔字段拼状态。
11. **等待必须外置**：长任务/长轮询工具不得在 `Dispatch` 内 sleep/轮询；一律 `poll_after` + `waiting` + 三源唤醒。
12. **可中断性是派生的**：`Turn.Interruptibility` 从 in-flight 工具重算，不单独持久化；插话只抢占等待（可恢复），取消才产生 `interrupted/cancelled` 终态；终态不可翻转。

---

## 12. 测试与可观测

- **脚本化 LLM/Tool/Store**：断言入队顺序、Receipt、Seq、attempt、拒绝码。
- **等待/插话抢占**：`task_status` 返回 `running + poll_after` → `tool_call_waiting{task}`；insert 到达后
  插入帧先完成，`task_done` 后恢复；断言事件序列
  `tool_call_waiting → tool_call_interrupted(resumable:true) → message_committed(insert) → tool_call_waiting → tool_call_ended`。
- **不可抢占路径**：副作用工具在飞时 `InsertOnly` → `not_insertable` 或 `inbox_blocked`（安全点自动 `inbox_unblocked`）；`StopImmediate` 按 `CancelMode` 得到 `cancelled` / 等待自然结束。
- **终态幂等**：重复 `task_done` / 迟到工具结果被丢弃，发 `late_result`，不触发第二次状态转移。
- **resume 对账**：`waiting{Kind:task}` 恢复后重新 arm poll；任务不存在 → `settled(error:task_lost)`，无悬空 tool_call。
- **conformance 回放**：录制事件序列，回放并比较状态转移。
- **确定性时钟**：自动续写/重试/超时用假时钟。
- **trace 关联**：`ChatID / TurnID / Event.Seq` 同时出现在日志、trace、Store。
- **指标**：mailbox 深度、队列拒绝数、命令延迟、turn 时长、工具并发、事件 lag、parked Chat 数。

---

## 附录 A：使用示例

```go
a, _ := ckagent.Init(cfg, func(ev ckagent.Event) { /* bridge to MQ/SSE */ })
c, _ := a.CreateChat([]ckagent.Target{{Agent: "default"}}, ckagent.ChatOptions{ChatOnly: true})
tmp, _ := a.CreateChat([]ckagent.Target{{Agent: "default"}}, ckagent.ChatOptions{Storage: ckagent.Memory}) // 不写库

c.Send(ckagent.Text("你好"))
c.Send(ckagent.Text("补充一句", ckagent.Insert())) // 可抢占等待则立即，否则安全点插入
c.Send(ckagent.Text("现在就要插入", ckagent.Insert(), ckagent.StrictInsert())) // 不可中断则拒绝
c.Send(ckagent.Text("换个模型", ckagent.WithLLM("gpt-4.1"))) // Pinned
c.Stop(ckagent.WithMode(ckagent.StopGraceful))
c.Retry(turnID, ckagent.WithActor(ckagent.Actor{LLM: "gpt-4.1"}))
c.ToolDetach(turnID, callID)
c.ToolCancel(turnID, callID, ckagent.CancelCooperative)
c.AskAnswer(askID, "是")

c.AddParticipant(ckagent.Target{Agent: "reviewer"}, ckagent.WithTranscript(ckagent.TranscriptSummary))
c.RemoveParticipant("reviewer") // 剩 1 人 → EffectiveMode=single

st := c.State()
snap := c.Snapshot() // committed + pending + seq
```

## 附录 B：Store schema 草案

```text
chat_meta(chat_id, storage_mode, mode, status, created_at, updated_at, archived_at, deleted_at)
sessions(chat_id, session_id, parent_id, kind, agent, role, seq)
participants(chat_id, participant_id, agent, role, status, joined_at, left_at, seq)
turns(turn_id, session_id, attempt, retry_of, status, actor_json, seq, started_at, ended_at)
events(chat_id, seq, turn_id, type, payload_json, created_at)   -- 唯一 source of truth
snapshots(chat_id, session_id, seq, state_json, created_at)      -- 物化派生
inbox(chat_id, item_id, session_id, delivery, status, blocked_reason, request_json, text, created_at, consumed_at)
pending_writes(chat_id, turn_id, step, kind, payload_json)        -- 未提交副作用 / tool_wait / ask
retry_state(chat_id, scope, target_id, attempt, phase, next_at, last_error, budget)
artifacts(chat_id, name, version, uri, created_at)
```

## 附录 C：核心事件类型

```text
chat_created / chat_restored / chat_archived / chat_deleted / chat_forked
chat_busy / chat_idle
turn_started / turn_completed / turn_failed / turn_interrupted
step_started / step_completed
llm_delta / llm_reasoning_delta / llm_retry
tool_call_started / tool_call_progress / tool_call_waiting / tool_call_woke
tool_call_ended / tool_call_denied / tool_call_interrupted{reason,resumable}
ask_created / ask_resolved
task_updated / task_tree_reset
inbox_changed / inbox_blocked / inbox_unblocked / message_committed
participant_added / participant_removed / participant_updated / mode_changed / handoff_committed / task_reassigned
state_changed{scope,id,from,to,reason,attempt}
retry_scheduled / retry_started / retry_exhausted / retry_succeeded
command_accepted / command_rejected
config_adjusted / actor_changed
error
event_lagged
```

## 附录 D：缺口到里程碑

| 缺口 | 里程碑 |
|---|---|
| G1/G2/G3/G10 | P2（Store） |
| G17 | P1（Memory Store + External 端口） |
| G5/G7/G8 | P3（Turn/Tool） |
| G4/G6/G11 | P3（Chat/Event） |
| G18/G19 | P3（成员/显式状态） |
| G20 | P5（等待外置/插话抢占） |
| G9/G12 | P5（测试/便捷层） |
---

## 附录 E：剩余风险登记（2026-11-29 交付后）

> 本表是**长期风险台账**（不是待办清单）：每条都写明触发条件、当前兜底、收敛方向。状态随实施更新。

| # | 风险 | 触发条件 / 影响 | 当前兜底 | 收敛方向 | 状态 |
|---|---|---|---|---|---|
| R1 | 审批缓存重启失效（已收敛：宿主默认持久） | 宿主未注入 `Options.ApprovalStore` → 进程内 map；重启后已同意项丢失 → 再次询问 | fail-closed（安全上无问题，仅体验成本） | 宿主注入持久 store（`data/runtimecache.ApprovalCache`，usr 库 + 过期索引）；**已实施** | ✅ 已收敛（2026-11-29） |
| R2 | 计费记录未落库（已收敛：宿主默认持久） | 宿主未注入 `Options.CostStore` → 进程内环形 4096 条；进程退出即丢 | 仅广播/内存保留，不影响轮次 | 宿主注入批量落库 store（`data/runtimecache.CostStore`，有界保留 + 天级清理）；**已实施** | ✅ 已收敛（2026-11-29） |
| R3 | `pre_hook_scope` 语义需显式声明 | 新插件若需跨 server 打点却按缺省 `self` 声明 → 看似生效实则漏打点 | 缺省 `self` 防误伤；history 已显式 `global` | 插件 manifest 评审项（28-plugins 已标注）；契约测试可加“声明了 subject 未声明 scope”的提示 | 已记录 |
| R4 | `TestAgentRuntimePilotAsk` 负载敏感 | 整包 `go test ./...` 与其它模块并发时偶发失败（单测 10 次 + 整包重跑均绿） | CI 单包执行 | 排查该用例等待超时/CPU 竞争；如需可给 `waitEvent` 增加显式超时日志 | 已记录 |
| R5 | `S-DOCS-01` 依赖外部产物 | `dist/mcps/markitdown/markitdown-mcp.exe` 未构建 → 恒 SKIP | 与旧套件同口径 SKIP | 发布流水线增加转换器构建步骤 | 已记录 |
| R6 | 计费/审批的 UI 展示缺口 | 主题与 msgkeys 已就绪，前端尚无金额/审批审计视图 | 数据面可查询（`CostStore` 记录、审批缓存仅内部） | 后续功能点：设置页用量统计、审批审计面板 | 已记录 |
| R7 | e2e 期间不得并发触碰被测 exe | 单实例转发会把 `--help`/额外启动当作激活 → 打开真实默认工作区，污染项目清单 | 本轮已确认（S-WS-DRAG-01 假失败根因） | 测试流程约定 + harness 预检改为读 PE 字符串/`build -Debug` 元数据，不发真实进程 | 已记录 |
| R8 | 布局层英文缺失（已收敛） | 布局页签/栏条目/编辑器校验提示曾只渲染中文（`viewLabel` 未消费 `labelKey`；机制层 setHint 中文直写） | — | `viewLabel` 优先 `labelKey` + 布局机制提示/校验全部走 `layoutFree.hint.*`（zh/en 各一套）；`bar.*` 由 `labelI18n` 渲染期取值 | ✅ 已收敛（2026-11-30） |
| R9 | 忙碌暂存通知判定依赖本地 isLoading（已收敛） | 前端本地流式态可能滞后于服务端运行态 → 忙碌期通知提前弹出（E2E S-CHAT-TOP-01 抖动） | — | 忙碌判定 = 本地 isLoading **或** `sessionStatus.running[sid]`（服务端快照）；收敛 flush 要求**显式同会话**终态，且 `llm-complete` 处理器必须把载荷传给 `clearTaskProgress(d)`（漏传 = flush 拿不到会话 → 暂存通知永不弹出；2026-11-30 实修 + 源码守卫） | ✅ 已收敛（2026-11-30） |
| R10 | setup 外调用 `useI18n()`（已收敛） | 启动路径在 `await` 之后调 `useI18n()` → vue-i18n 抛 `MUST_BE_CALL_SETUP_TOP`（SyntaxError，未处理拒绝）；`maybeShowUnfinishedSubChats` 因此从未真正弹过启动提醒 | — | 叶子/非 setup 模块统一用全局实例 `i18n.global.t`（`useSubChats.js`，2026-11-30）；e2e 重启阶段出现该拒绝即为回归信号（run10 R-MQ-SCOPE-01 噪声来源） | ✅ 已收敛（2026-11-30） |
| R11 | e2e 冷启动「插件工具面未就绪」（已收敛于 harness 闸门） | 全新构建后首次执行：Defender 扫描新插件 exe，13 个插件逐个拉起可达 1–2 分钟；期间 `tools-list` 缺项 → 群聊调度 / 智能体候选工具 / MCP hot_tools 三例假失败（run11；预热后同三例全绿） | — | e2e `_start_gui` 增「基线工具就绪」闸门（file_read/file_write/task_run/mcp_find，180s，超时告警不转 SKIP）；S-GROUP-02 钉 3 轮预算、M6 改同快照判定 | ✅ 已收敛（2026-11-30） |
| R12 | 群聊参与者不收敛 → 上下文膨胀直至触顶 | 参与者始终不产出「【已收敛】」（如 mock 纯回显）→ 每轮 3× 回显放大，20 轮预算（D49）耗尽前即触发 `message content 超长（262144）`；群聊终态推迟到终审，耗时可超测试等待窗 | 到上限仍会终审收口（finished + 提示「可能未完成」）；`group_chat.max_rounds` 可配置（20–40） | 子会话启用压缩 / 每轮输入与工作会话历史设预算（截断或摘要）；长任务化并给进度 | 已记录 |
