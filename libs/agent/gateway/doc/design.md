# chonkpilot-mcp-gateway 公开面 / Hook 定型设计

> 状态：设计稿（未实施）
> 范围：`github.com/lsong98sh/chonkpilot-mcp-gateway`
> 唯一消费方：`E:\BizWorks\chonkpilot\src`（assembly / llm-server / gwadapter / 两个 exe）
> 目标：公开契约与实现物理隔离；Hook 一次定型；测试文件与源码一一对应；改造步骤显式标注消费方改动。

---

## 1. 设计原则

1. **公开面最小化**：只有被消费方实际使用（或明确作为长期扩展点）的符号才导出。
2. **物理隔离**：公开类型只在 `gateway/api`、`gateway/protocol`；实现全部在 `gateway/internal/*`；`internal` 不得被根包反向依赖。
3. **一次定型**：观察面用单方法 `EventHandler` + `Event.Kind()`；干预面用单方法 `Hook` + `HookPhase`；新增能力只加常量/结构体，不改接口签名。
4. **只增不改**：公开结构体全部带 JSON tag，字段只增不删、不复用语义；废弃字段走版本化移除。
5. **消费方可对账**：`ServerEntry` 保持可 `reflect.DeepEqual`（禁止 func / mutex / channel 字段）。
6. **测试命名 1:1**：`foo.go` ↔ `foo_test.go`，不允许 `_l6l8`、`_async`、`_extra` 等后缀；由架构测试自动校验。

---

## 2. 消费方事实（设计依据）

### 2.1 真实调用面

| 消费方 | 位置 | 使用方式 |
|---|---|---|
| 装配器 | `src/lib/assembly/assemble.go` | `New(Params)`、`Start/Stop` |
| LLM Server | `src/lib/llm/server/ports.go` | `Start/Stop`、`CancelExec`、`DetachExec`、三个 Setter |
| MQ 适配 | `src/lib/gwadapter/mqadapter/mqadapter.go` | `Transport/Op/Unsubscribe/Hooks` |
| LLM 客户端 | `src/lib/llm/server/gwclient.go` | MQ 方法面（`mcp-tools-call` 等） |
| 独立 exe | `src/others/mcp-gateway/main.go`、`src/server/main.go` | `ParseServersList`、`New/Start/Stop` |
| 黑盒集成测试 | `src/test/chonkpilot-mcp-gateway/unittest/` | 公开方法面 + `CancelExec/DetachExec` |

### 2.2 当前公开面造成的重复

| 重复内容 | 网关侧 | 消费方 |
|---|---|---|
| 方法名 → 主题 | `methodSubject`（未导出） | `gwSubject`、`emitGateway`、集成测试 `subj`（三份） |
| `Context` → payload | `callContextMeta` / `runPreHooks` / `turnContextPayload` | `gwClient.call()` 手工映射 |
| `ServerEntry` → 注册载荷 | `regServerSpec` + `registerServer` 手工拷贝 | `userMCPServerSpec` |
| 结果归一 | `resultJSON`（死代码） | `gwClient.resultJSON` |

### 2.3 未被任何消费方使用的导出符号

`Provider`、`CallCanceller`、`CancelReport`、`NotifyHandlers`、`ProgressEvent`、`ExecTask`、`CallError`、`ErrorKind`、`MethodError`、`Handle`、`Methods`、`ListReq`、`ServerReq`、`RegisterReq`、`Params.ProgressHandler/ElicitHandler`。

`CallReq` 仅被消费方测试用于解码消息；`WritableRoots` 仅被 unittest 使用 —— 二者迁入 `api` / `protocol`，不删除。

### 2.4 sandbox / winproc

全仓检索确认：**没有任何消费方 import `.../sandbox` 或 `.../winproc`**，可直接迁入 `internal/`。

---

## 3. 目标目录

```
chonkpilot-mcp-gateway/
├── docs/
│   └── design.md
├── gateway/                        # package gateway —— 唯一入口（薄门面）
│   ├── gateway.go                  #   New / Start / Stop / CancelExec / DetachExec / AddHook / ApplyPolicy
│   ├── alias.go                    #   type Params = api.Params 等（全部用类型别名）
│   └── doc.go
├── gateway/api/                    # 公开契约（叶子包，不 import 内部）
│   ├── params.go                   #   Params、RuntimeConfig
│   ├── entry.go                    #   ServerEntry、SandboxRule、ParseServersList、WritableRoots、Spec()
│   ├── context.go                  #   Context + JSON/Payload/Decode + ctx 存取器
│   ├── port.go                     #   Op、Transport/Dispatcher/Subscriber/Unsubscribe
│   ├── event.go                    #   Event / EventKind / EventHandler + 事件结构
│   ├── hook.go                     #   Hook / HookPhase / HookInput / HookSpec / HookMode
│   ├── answer.go                   #   TimeoutDecider、ElicitationHandler
│   ├── sink.go                     #   TaskSink、ExecState、ExecPhase*
│   ├── policy.go                   #   AsyncMode、ToolAsyncOverride、PolicySet
│   └── errors.go                   #   错误码、ErrorKind
├── gateway/protocol/               # 公开线协议（只依赖 api）
│   ├── methods.go                  #   Method* 常量、AllMethods()、OpOf()
│   ├── dto.go                      #   ToolCallRequest / ToolsListResult / RegisterRequest / ServerView ...
│   └── codec.go                    #   结果编解码辅助
├── gateway/internal/
│   ├── engine/                     #   网关内核
│   │   ├── engine.go               #     Gateway 结构、New/Start/Stop/Handle/subscribe
│   │   ├── dispatch.go             #     方法名 → handler 单一映射表
│   │   ├── handlers_tools.go       #     tools/list|call|wait
│   │   ├── invoke.go               #     doCall：路由/异步模式/超时/待裁决
│   │   ├── handlers_register.go    #     tools|prompts|resources|servers 的 register/unregister
│   │   ├── handlers_servers.go     #     servers/list|get、gateway/check|reload
│   │   ├── handlers_primitives.go  #     prompts/resources 聚合
│   │   ├── execpool.go             #     ExecTask / execPool
│   │   ├── sink.go                 #     执行态上报与层状态查询
│   │   ├── registry.go             #     工具路由表
│   │   ├── registry_assets.go      #     目录资产（prompt/skill/resource）
│   │   ├── registered.go           #     注册工具提供方
│   │   ├── policy.go               #     工具级异步/沙箱覆盖施加
│   │   ├── hooks.go                #     Hook 链执行 + RemoteHook（原 pre_hook_subject）
│   │   ├── report.go               #     事件/回报发送
│   │   ├── connect.go              #     下游接入、崩溃监督、重连
│   │   ├── results.go              #     结果构造辅助
│   │   ├── breaker.go              #     熔断器
│   │   └── schema.go               #     input schema 归一
│   ├── provider/                   #   下游连接
│   │   ├── provider.go             #     proxyProvider：Name/ListTools/Call/Invalidate/Close/Terminate
│   │   ├── conn.go                 #     sdkConn + prompts/resources
│   │   ├── build.go                #     buildConn/buildSlot/spawn/env/endpoint 等待/沙箱打标
│   │   ├── pool.go                 #     connSlot/procSlot/slotFor/空闲回收
│   │   ├── cancel.go               #     CancelCall/级联取消
│   │   └── notify.go               #     progress / elicitation 路由
│   ├── sandbox/                    #   原 sandbox/
│   └── winproc/                    #   原 winproc/
├── gateway/internal/archtest/      # 架构约束测试
│   ├── archtest.go                 #   扫描/断言辅助（非测试逻辑）
│   └── archtest_test.go            #   依赖纯度、自建 server、测试文件命名
└── testdata/                       # servers.list、payload fixture
```

### 3.1 依赖方向（禁止成环）

```
api  ←  protocol  ←  gateway
 ↑                      ↑
 └──── internal/*  ─────┘
```

- `api` 不 import 本仓任何包；
- `protocol` 只 import `api`；
- `internal/*` 只 import `api` / `protocol` / `internal/*`；
- `gateway` 只 import `api` / `protocol` / `internal/*`；
- **`internal/*` 永不 import `gateway`**（否则成环）。

### 3.2 为什么需要 `api` 叶子包

公开类型若定义在 `gateway`，而 `internal/engine` 又要使用这些类型，则 `gateway → internal/engine → gateway` 成环。把公开类型下沉到叶子包 `api`，根包只做类型别名转发，可做到：

- 消费方 `gateway.Params` 与 `api.Params` 是**同一类型**（`type X = api.X`），无转换、无行为变化；
- `internal/*` 直接 import `api`，不触碰根包；
- 未来公开类型只增不改，别名表保持稳定。

---

## 4. 公开契约（`gateway/api`）

### 4.1 入口与生命周期

```go
func New(api.Params) (*Gateway, error)

func (g *Gateway) Start(ctx context.Context) error
func (g *Gateway) Stop(ctx context.Context) error
func (g *Gateway) CancelExec(instanceID, idOrCall string) (bool, error)
func (g *Gateway) DetachExec(instanceID, idOrCall string) (string, error)
func (g *Gateway) AddHook(spec api.HookSpec) error
func (g *Gateway) ApplyPolicy(p api.PolicySet) // 取代 SetAsyncOverrides + SetSandboxOverrides
```

### 4.2 Params

```go
type Params struct {
    Transport   Transport // 必填
    Servers     []ServerEntry

    AsyncMode   AsyncMode // 具名类型，取代裸 string
    CallTimeout time.Duration
    MaxTasks    int
    CBThreshold int
    CBCooldown  time.Duration
    Logf        func(format string, args ...any)

    Hooks       []HookSpec      // 干预面（有序）
    Events      []EventHandler  // 观察面（多订阅、非阻塞）
    Sink        TaskSink        // 原 ExecSink
    Timeout     TimeoutDecider   // 可选；未注入 = 维持现有控制面裁决
    Elicitation ElicitationHandler // 可选；未注入 = 不声明 elicitation 能力
    Downstreams DownstreamFactory  // 可选；未注入 = 走 stdio/http/sse
}
```

相对现状：删除 `Hooks` 三回调结构、`ProgressHandler/ElicitHandler`、`PoolSize`、`KillPolicy`、`ServerEntry.Sandbox`；`ExecSink` 保留为 `TaskSink` 的别名以免消费方立刻改名。

### 4.3 唯一公开入口原则

- 消费方只需要 `import ".../gateway"`；`api` 由根包别名透出。
- 需要线协议常量/DTO 的适配器额外 `import ".../gateway/protocol"`。
- 其余包（`internal/*`）对消费方不可见。

---

## 5. 线协议（`gateway/protocol`）

### 5.1 方法名与 Op（唯一来源）

```go
const (
    MethodToolsList    = "tools/list"
    MethodToolsCall    = "tools/call"
    MethodToolsWait    = "tools/wait"
    MethodToolsRegister = "tools/register"
    MethodToolsUnregister = "tools/unregister"
    MethodPromptsList  = "prompts/list"
    MethodPromptsGet   = "prompts/get"
    // ... 全部方法
)

func AllMethods() []string
func OpOf(method string) api.Op // "mcp-" + strings.ReplaceAll(method, "/", "-")
```

- 网关内 `methodList` 与 `dispatch` 的表统一由 `protocol.AllMethods()` 驱动（单一来源，避免双表漂移）。
- 消费方删除自行实现的 `gwSubject` / `subj` / `emitGateway` 主题拼接。

### 5.2 DTO

```go
type ToolCallRequest struct {
    api.Context
    Name      string         `json:"name"`
    Arguments map[string]any `json:"arguments,omitempty"`
}

type ToolDescriptor struct {
    Name        string         `json:"name"`
    Scope       string         `json:"scope,omitempty"`
    Node        string         `json:"node,omitempty"`
    Description string         `json:"description,omitempty"`
    InputSchema any            `json:"inputSchema,omitempty"`
    Meta        map[string]any `json:"_meta,omitempty"`
}

type ToolsListResult struct {
    Tools      []ToolDescriptor `json:"tools"`
    TTLMs      int              `json:"ttlMs,omitempty"`
    ResultType string           `json:"resultType,omitempty"`
}

type RegisterRequest struct {
    Name   string           `json:"name"`
    Kind   string           `json:"kind,omitempty"`
    Server *api.ServerEntry `json:"mcp_server,omitempty"`
}

type ServerView struct {
    Name        string `json:"name"`
    Type        string `json:"type"`
    Category    string `json:"category,omitempty"`
    Description string `json:"description,omitempty"`
    Status      string `json:"status"`
    Tools       []ToolBrief `json:"tools"`
}
```

消费方收益：

| 现状 | 改为 |
|---|---|
| `gwSubject` / `subj` | `protocol.OpOf` |
| `userMCPServerSpec` | `protocol.RegisterRequest{Server: &entry}` |
| `gwClient.call()` 手工 Context 映射 | `api.Context` 直接序列化 |
| `gwClient.resultJSON` | `protocol.DecodeResult` |

---

## 6. Hook 全生命周期（一次定型）

### 6.1 三个面

| 面 | 接口 | 语义 | 失败处理 |
|---|---|---|---|
| 观察 | `EventHandler` | 生命周期事件，fire-and-forget，多订阅 | panic 恢复、只记日志 |
| 干预 | `Hook` | 调用前后，有序链，可改参/拒绝/短路 | `enforce` 阻断；`permissive` 放行并记录 |
| 应答 | `TimeoutDecider` / `ElicitationHandler` | 需要返回值 | 按各自超时/错误策略 |

### 6.2 观察面

```go
type EventKind string

const (
    EventServerConnecting EventKind = "server.connecting"
    EventServerConnected  EventKind = "server.connected"
    EventServerFailed     EventKind = "server.failed"
    EventServerExited     EventKind = "server.exited"
    EventServerRestarting EventKind = "server.restarting"
    EventServerRemoved    EventKind = "server.removed"

    EventCatalogChanged   EventKind = "catalog.changed" // tool/prompt/skill/resource 注册/注销

    EventTaskStarted      EventKind = "task.started"
    EventTaskDetached     EventKind = "task.detached"
    EventTaskAwaiting     EventKind = "task.awaiting"
    EventTaskFinished     EventKind = "task.finished"   // done/error/cancelled
    EventCallProgress     EventKind = "call.progress"
)

type Event interface{ Kind() EventKind }

type ServerEvent struct {
    Kind        EventKind
    InstanceID  string
    Name        string
    ProviderKey string
    Status      string
    Reason      string
    Tools       int
}

type CatalogEvent struct {
    Kind       EventKind
    ItemKind   string // tool / prompt / skill / resource
    Action     string // registered / unregistered
    Name       string
    Scope      string
    Node       string
    InstanceID string
}

type TaskEvent struct {
    Kind       EventKind
    Task       TaskInfo
    State      string
    Result     *mcp.CallToolResult
    Err        string
    Elapsed    time.Duration
    TimeoutSec float64
    Options    []string
}

type ProgressEvent struct {
    CallID, SlotID, Server, Tool, InstanceID, Message string
    Progress, Total                                  float64
    At                                               time.Time
}

type EventHandler interface {
    OnEvent(ctx context.Context, ev Event)
}

type EventHandlerFunc func(context.Context, Event)
```

**定型依据**：新增阶段只加 `EventKind` 常量并复用 `TaskEvent`/`ServerEvent`；消费方 `switch ev.Kind()` 忽略未知值即可，接口永不改。

**投递约定**：同步、按发射顺序；处理方必须非阻塞；内核做 panic 恢复。MQ 适配器内部自行 fire-and-forget。

### 6.3 干预面

```go
type HookPhase string

const (
    PhaseToolBefore             HookPhase = "tool.before_invoke"
    PhaseToolAfter              HookPhase = "tool.after_invoke"
    PhaseToolList               HookPhase = "tool.list"
    PhasePromptBefore           HookPhase = "prompt.before_fetch"
    PhasePromptAfter            HookPhase = "prompt.after_fetch"
    PhasePromptList             HookPhase = "prompt.list"
    PhaseResourceBefore         HookPhase = "resource.before_fetch"
    PhaseResourceAfter          HookPhase = "resource.after_fetch"
    PhaseResourceList           HookPhase = "resource.list"
    PhaseServerBeforeRegister   HookPhase = "server.before_register"
    PhaseServerBeforeUnregister HookPhase = "server.before_unregister"
)

type HookMode string // "enforce" | "permissive" | "disabled"

type HookSpec struct {
    Name     string
    Phases   []HookPhase // 空 = 全部阶段（不推荐）
    Priority int         // 小者先
    Timeout  time.Duration
    Mode     HookMode
    Handler  Hook
}

type HookInput struct {
    Phase  HookPhase
    Call   CallContext    // instance/session/turn/tool_call_id/work_dir/data_dir/purpose
    Tool   *ToolView      // 工具阶段
    Prim   *PrimitiveView // prompt/resource 阶段
    List   *CatalogView   // 列表阶段（Items 可过滤/裁剪）
    Server *ServerView    // server 阶段（Entry 副本，可改）
    Result *ResultView    // after 阶段（可改）
    Continue bool         // 默认 true；false = 拒绝/短路
    Reason   string
}

type Hook interface {
    Handle(ctx context.Context, in *HookInput) error
}
```

执行规则（写入契约）：

1. 按 `Priority` 升序；同优先级按注册顺序。
2. `Before` 在路由确定后、任务入池前执行；拒绝不产生任务、不占池位。
3. `After` 在任务 goroutine 内执行，可修改结果。
4. `Timeout` 到点视为该项失败；`enforce` → 拒绝，`permissive` → 记录并继续。
5. `panic` 一律恢复并转为该项失败，不传染其他 Hook。
6. 远程钩子（现 `pre_hook_subject`）收敛为内置 `RemoteHook`，与本地 Hook 同一套语义。
7. 现 `SetBeforeToolCall` 以 `HookFunc` 适配器过渡，S5 删除。

### 6.4 应答面

```go
type TimeoutDecider interface {
    Decide(ctx context.Context, req TimeoutRequest) (Decision, error)
}

type TimeoutRequest struct {
    Task    TaskInfo
    Timeout time.Duration
    Options []Decision
}

type Decision string // "wait" | "detach" | "cancel"

type ElicitationHandler interface {
    Elicit(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error)
}
```

- 未注入 `TimeoutDecider` → 保持现状：发 `EventTaskAwaiting`，由 `ToolsWait/CancelExec/DetachExec` 裁决。
- 未注入 `ElicitationHandler` → 不声明 elicitation 能力（与现状一致）。

### 6.5 执行面与下游扩展

```go
type TaskSink interface { // 原 ExecSink，方法不变
    OnExecState(ExecState)
    ExecStateOf(gwTaskID string) (string, bool)
    CancelExec(instanceID, gwTaskID string) (bool, error)
    DetachExec(instanceID, idOrCall string) (string, error)
}

type ExecSink = TaskSink // 兼容别名

type Downstream interface {
    ListTools(ctx context.Context) ([]*mcp.Tool, error)
    Call(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error)
    Close() error
}

type DownstreamFactory func(entry ServerEntry) (Downstream, error)
```

`DownstreamFactory` 补齐当前缺失的扩展点：宿主可注入自定义传输/进程内实现/测试替身；未注入时走现有 `stdio/http/sse`。

---

## 7. 数据模型收口

| 现状 | 定型 |
|---|---|
| `Context` 在 5 处手工映射 | `api.Context` 自带序列化；网关与消费方共用 |
| `ServerEntry` / `regServerSpec` / `userMCPServerSpec` 三份 | 只保留 `ServerEntry`；注册用 `protocol.RegisterRequest` |
| `scopeGlobal=""` + 三套字符串键 | 内部统一 `struct{scope,kind,name}` 复合键；对外仍是 JSON 字段 |
| 状态/模式裸字符串 | `AsyncMode`、`TaskState`、`ServerStatus`、`TransportKind` 具名类型 |
| `map[string]any` 结果无约束 | `protocol` DTO；保留 map 兜底解码 |
| `resultJSON` / `allToolsFor` / `GetTool` / `PoolSize` / `KillPolicy` | 删除 |

**不变量**：`ServerEntry` 不得新增 func/mutex/channel 字段（消费方 `reflect.DeepEqual` 对账）；`Session *mcp.ClientSession` 保持 `json:"-"`，由 `Spec()` 生成可序列化副本。

---

## 8. 源文件拆分对照

| 现文件 | 目标文件 |
|---|---|
| `gateway/mcpgateway.go` | `api/params.go`、`engine/engine.go`、`engine/dispatch.go`、`engine/handlers_tools.go`、`engine/invoke.go`、`engine/handlers_register.go`、`engine/handlers_servers.go`、`engine/results.go`、`engine/report.go`、`engine/connect.go` |
| `gateway/port.go` | `api/port.go` |
| `gateway/subjects.go` | `api/context.go`、`api/errors.go`、`protocol/methods.go` |
| `gateway/serverslist.go` | `api/entry.go` |
| `gateway/tooloverride.go` | `api/policy.go` + `engine/policy.go` |
| `gateway/tasks.go` | `api/sink.go` + `engine/execpool.go` + `engine/sink.go` |
| `gateway/registry.go` | `engine/registry.go` + `engine/registry_assets.go` |
| `gateway/primitives.go` | `engine/handlers_primitives.go` |
| `gateway/provider.go` | `provider/provider.go`、`provider/conn.go`、`provider/build.go`、`provider/pool.go`、`provider/cancel.go`、`provider/notify.go`、`api/context.go`（ctx 存取器） |
| `gateway/registered_provider.go` | `engine/registered.go` |
| `gateway/breaker.go` | `engine/breaker.go` |
| `gateway/toolschema.go` | `engine/schema.go` |
| `gateway/contextmeta.go` | 删除（并入 `api/context.go` 编解码） |
| `sandbox/*` | `internal/sandbox/*` |
| `winproc/*` | `internal/winproc/*` |

---

## 9. 测试文件命名规范

### 9.1 规则

1. **严格 1:1**：同一目录下 `*_test.go` 的文件基名必须等于某个生产 `.go` 文件基名。
   - 正确：`execpool.go` ↔ `execpool_test.go`
   - 禁止：`async_test.go`、`pool_l6l8_test.go`、`helpers_test.go`、`integration_test.go`
2. 一个源文件需要多组测试时，**拆源文件**，不新增带后缀的测试文件。
3. 一个测试覆盖两个源文件时，归属主源文件，其余行为放回各自源的测试。
4. 共享测试替身放在**它所替代的源文件**的测试里：
   - `testTransport` → `engine/engine_test.go`（`engine.go` 定义 Gateway/Transport 使用）
   - stdio 测试 server → `provider/provider_test.go`
   - 不设 `testkit_test.go` 之类的公共测试文件。
5. 黑盒测试仍在同目录：`package gateway_test` 放在 `gateway/gateway_test.go`。
6. fixture 放 `testdata/`，不进入测试文件命名规则。
7. 由 `internal/archtest/archtest_test.go` 自动校验规则 1（遍历各包目录，发现不匹配即失败）。

### 9.2 现有测试文件迁移对照

| 现文件 | 目标文件 | 说明 |
|---|---|---|
| `async_test.go` | `engine/invoke_test.go` + `engine/execpool_test.go` + `provider/provider_test.go` | 异步模式/等待 / 池与取消 / stdio 替身 |
| `breaker_test.go` | `engine/breaker_test.go` | 同名迁移 |
| `deps_test.go` | `internal/archtest/archtest_test.go` | 与 `archtest.go` 对应 |
| `execsink_test.go` | `engine/sink_test.go` | 同名迁移 |
| `isolate_tasks_test.go` | `engine/execpool_test.go` | 合并 |
| `meta_assets_test.go` | `engine/registry_assets_test.go` | 同名迁移 |
| `pool_l6l8_test.go` | `provider/pool_test.go` + `provider/cancel_test.go` + `provider/notify_test.go` | 按 L6/L7/L8 拆分 |
| `pool_test.go` | `provider/pool_test.go` | 合并 |
| `prehook_test.go` | `engine/hooks_test.go` | 对应新 `hooks.go` |
| `provider_test.go` | `provider/provider_test.go` | 同名迁移 |
| `purity_test.go` | `internal/archtest/archtest_test.go` | 与 `deps_test.go` 合并 |
| `purpose_test.go` | `api/context_test.go` + `engine/invoke_test.go` | 编解码 / 行为 |
| `registered_no_timeout_test.go` | `engine/registered_test.go` | 同名迁移 |
| `sandbox_dirs_test.go` | `api/entry_test.go` + `provider/build_test.go` | WritableRoots / spawn 打标 |
| `sandboxreconnect_test.go` | `engine/policy_test.go` | 同名迁移 |
| `tooloverride_test.go` | `api/policy_test.go` + `engine/policy_test.go` | 类型 / 施加 |
| `transport_test.go` | `engine/engine_test.go` | `testTransport` 归 `engine.go` 测试 |
| `sandbox/sandbox_windows_test.go` | `internal/sandbox/sandbox_windows_test.go` | 同名迁移 |

> 现有 `purity_test.go` 依赖 `os.ReadDir(".")`、`go list -deps .`；迁移到 `archtest` 后必须以模块根为基准，改用 `go list -deps ./gateway/...` 并扫描 `gateway/` 全树。

---

## 10. 改造步骤（含消费方影响）

> 标记说明：`消费方影响：无` = 只改本仓；`⚠ 必须同批` = 必须在同一次提交/同一 PR 中修改消费方，否则编译失败；`◐ 可选同批` = 不改也能编译，建议同批消除重复。

### S1 — 抽出 `gateway/api` 叶子包（公开类型原样迁移）

**动作**

- 新建 `gateway/api`，把公开类型原样迁入：`Params`、`ServerEntry`、`SandboxRule`、`Context`、`Op`、`Transport/Dispatcher/Subscriber/Unsubscribe`、`ExecSink/ExecState/ExecPhase*`、`ToolAsyncOverride`、`Hooks`（暂保留）、错误类型。
- 根包 `gateway` 增加 `alias.go`（全部用 `type X = api.X`），实现代码暂不动。
- 公开类型快照测试加入 `internal/archtest`（软链接/反射列举）。

**消费方影响：无。** 导入路径、类型标识、字段均不变（别名保持类型同一性）。

**验收**

- `go build ./... && go vet ./... && go test ./...`
- `go doc -all ./gateway` 与改造前逐符号一致。
- 消费方不修改任何文件即可编译通过。

### S2 — 抽出 `gateway/protocol`（方法名 / Op / DTO）

**动作**

- 新增 `protocol/methods.go`：`Method*` 常量、`AllMethods()`、`OpOf()`。
- 引擎 `methodSubject` 改为委托 `protocol.OpOf`；`methodList` 改为 `protocol.AllMethods()`。
- 新增 `protocol/dto.go` + `codec.go`：`ToolCallRequest`、`ToolDescriptor`、`ToolsListResult`、`RegisterRequest`、`ServerView`。
- `api.Context` 增加序列化/反序列化方法（替代 `contextmeta.go` 与 `turnContextPayload`）。

**消费方影响：◐ 可选同批（不强制，不产生编译破坏）。** 建议同批修改：

| 文件 | 改动 |
|---|---|
| `src/lib/llm/server/gwclient.go` | 删 `gwSubject`、`emitGateway` 的主题拼接，改用 `protocol.OpOf`；删 `resultJSON` |
| `src/lib/llm/server/gateway_servers.go` | 删 `userMCPServerSpec`，改用 `protocol.RegisterRequest` |
| `src/test/chonkpilot-mcp-gateway/unittest/gateway_test.go` | 删 `subj`，改用 `protocol.OpOf` |

**验收**

- 网关 `go test ./...` 通过；`internal/archtest` 断言“方法清单与 dispatch 表一一对应”。
- 消费方若同批修改，相关单测通过；未修改也不影响编译。

### S3 — 实现下沉 `internal/`（含 sandbox / winproc）

**动作**

- `sandbox/` → `gateway/internal/sandbox/`；`winproc/` → `gateway/internal/winproc/`。
- `registry/tasks/dispatch/handlers/...` → `gateway/internal/engine/`；`provider.go` → `gateway/internal/provider/`。
- 根包 `gateway` 变为薄门面：`gateway.go` 只做构造/委托，`alias.go` 只做别名。
- 按第 8、9 节拆分源文件与测试文件；新增 `internal/archtest/archtest.go` + `archtest_test.go`。

**消费方影响：无。** 公开符号与导入路径保持不变；`go.mod` 依赖不变。

**验收**

- `go build ./... && go vet ./... && go test ./...`
- `go list -deps ./gateway` 只输出本模块包与外部的 `go-sdk`/`x/sys`。
- `internal/archtest` 的测试文件命名校验通过（全仓 `*_test.go` 均与源同名）。
- 公开 API 快照与 S1 一致。

### S4 — Hook 全生命周期定型

**动作**

- 新增 `api/event.go`、`hook.go`、`answer.go`；`TaskSink` 落地（`ExecSink` 保留别名）。
- 引擎新增 `hooks.go`：Hook 链执行、优先级、超时、panic 隔离、`RemoteHook`。
- 现三类出站回调改为发射 `Event`：`TaskEvent` / `ServerEvent` / `CatalogEvent` / `ProgressEvent`。
- `SetBeforeToolCall` 改为 `AddHook(HookSpec{Phase: PhaseToolBefore, ...})`；旧方法保留为过渡适配器。
- `Params.ProgressHandler/ElicitHandler` 删除，分别由 `Events` / `Elicitation` 承接。
- 可选：接入 `DownstreamFactory`（无消费方改动，仅新增扩展点）。

**消费方影响：⚠ 必须同批（否则编译失败）。**

| 文件 | 必须改动 |
|---|---|
| `src/lib/gwadapter/mqadapter/mqadapter.go` | `Hooks()` → `Hook() api.EventHandler`；按 `ev.Kind()` 映射主题 |
| `src/lib/assembly/assemble.go` | `Params{Events: []api.EventHandler{adapter.Hook()}, Sink: opts.ExecSink}` |
| `src/lib/llm/server/server.go` | `SetFilters` 内 `SetBeforeToolCall` → 构造 `api.HookSpec` 注册 |
| `src/lib/llm/server/ports.go` | `gwRuntime` 删除 `SetBeforeToolCall`，增加 `AddHook(api.HookSpec) error` |
| `src/test/chonkpilot-mcp-gateway/unittest/gateway_test.go` | 事件断言从 map 改为 `EventHandler` 接收 `TaskEvent/ServerEvent` |

**验收**

- 两个仓同时 `go build ./... && go test ./...`。
- 契约测试：Hook 顺序、拒绝（enforce/permissive）、超时、panic 隔离、事件顺序。
- 断网/无 Hooks 注入时行为与现状一致。

### S5 — 收口清理（删除废弃与死配置）

**动作**

- 删除 `ServerEntry.Sandbox` 及其迁移分支（`mergeLegacySandboxMCP`）。
- 删除 `PoolSize`、`KillPolicy`、`resultJSON`、`allToolsFor`、`GetTool/GetToolFor`。
- 删除过渡适配器 `SetBeforeToolCall`、旧 `Hooks` 结构、`Params.ProgressHandler/ElicitHandler`。
- 收回未使用的导出符号（`Provider`、`CallCanceller`、`CancelReport`、`NotifyHandlers`、`ProgressEvent`、`ExecTask`、`CallError`、`MethodError`、`Handle`、`Methods`）。
- 更新 `README.md` 的目录、契约与测试说明。

**消费方影响：⚠ 必须同批（否则编译失败）。**

| 文件 | 必须改动 |
|---|---|
| `src/lib/llm/server/gateway_servers.go` | 删除 `mcpEntry.Sandbox`、`ServerEntry{Sandbox: ...}`、注册载荷中的 `"sandbox"` 键 |
| `src/lib/llm/server/server.go` | 删除对 `mergeLegacySandboxMCP` 行为的依赖说明/调用（如有） |
| `src/lib/llm/server/ports.go` | 若 `ExecSink` 改名 → 同批切换（或继续使用别名） |

**验收**

- 两仓 `go build ./... && go vet ./... && go test ./...`。
- `grep` 确认已删符号无残留。
- `archtest` 全部通过：依赖纯度、无自建 MCP server、测试命名 1:1。

---

## 11. 消费方改动汇总（按文件）

| 消费方文件 | S2 | S4 | S5 |
|---|---|---|---|
| `lib/gwadapter/mqadapter/mqadapter.go` | ◐ OpOf | ⚠ EventHandler | — |
| `lib/assembly/assemble.go` | — | ⚠ Params/Events/Sink | — |
| `lib/llm/server/gwclient.go` | ◐ OpOf/Context/DTO | — | — |
| `lib/llm/server/gateway_servers.go` | ◐ RegisterRequest | — | ⚠ 删除 Sandbox |
| `lib/llm/server/server.go` | — | ⚠ SetFilters → Hook | ⚠ 迁移逻辑 |
| `lib/llm/server/ports.go` | — | ⚠ gwRuntime 方法面 | ◐ ExecSink 改名 |
| `test/chonkpilot-mcp-gateway/unittest/*` | ◐ subj | ⚠ 事件断言 | — |
| `others/mcp-gateway/main.go`、`server/main.go` | — | — | — |

---

## 12. 风险与不变量

| 项 | 约束 |
|---|---|
| 类型同一性 | 根包必须用 `type X = api.X`（别名），不能用 `type X api.X`（新类型），否则消费方赋值/断言会断 |
| 包循环 | `api` 是叶子；`protocol` 只依赖 `api`；`internal` 不 import `gateway` |
| ServerEntry 对账 | 不加 func/mutex/channel；`Session` 保持 `json:"-"` |
| Hook 隔离 | 每项 panic 恢复 + 单项超时；事件回调必须非阻塞 |
| 事件顺序 | 同一发射点按注册顺序同步投递；跨 goroutine 顺序不保证（文档写明） |
| 测试命名 | CI 由 `archtest` 自动校验；新增源文件必须同 PR 增删同名测试 |
| API 快照 | `archtest` 保存公开符号清单；S1/S3 后逐项比对 |
| 回滚 | S1–S3 可单仓回滚；S4/S5 必须两仓成对回滚（保持同一提交对） |

---

## 13. 参考

- LiteLLM Custom Callbacks / Call Hooks：`pre_call` 可修改或拒绝请求，success/failure 分离。
- IBM ContextForge ADR-016：6 个 pre/post hook 点、进程内与外部 MCP 插件同接口、优先级/条件/模式/超时。
- Kong 插件阶段模型：access / header_filter / body_filter / log。
- Docker MCP Gateway：每次工具调用前后 interceptor。

结论：采用“阶段化 Hook + 有序链 + 模式/超时 + 强类型事件”，而不是继续向 `Hooks` 结构体添加回调字段。
