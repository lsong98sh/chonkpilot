# chonkpilot-router 设计文档

> 版本：v0.1（2026-10-22）
> 基线：`chonkpilot-router v0.1.0`
> 消费方：`chonkpilot-llm`（`src/lib/llm/server`）
> 状态：设计定稿，**尚未实施**
> 本文是唯一事实源；`ROADMAP.md` 仅保留指向本文的入口。

## 0. 文档约定

### 0.1 约束

1. **消费侧功能零丧失**：改造前后，`chonkpilot-llm` 的现有行为逐条保留（见 §2）。
2. **接口允许改 / 拆 / 合**，但必须按 §5 的步骤推进，并在**该步骤**显式标注消费方影响。
3. **不引入第三方依赖**：本仓只 import 标准库（`deps_test` 守卫）。
4. 默认值即现状：所有新增字段/开关的零值必须等价于当前行为。

### 0.2 标记

- **消费方改动：无** —— 该步骤合并后消费侧无需动。
- **消费方改动：可选** —— 不启用新能力就不需要动。
- **消费方改动：必须** —— 该步骤必须与消费侧同一批次提交/发布，否则功能受损。
- **消费方改动：确认项** —— 不需要改代码，但发布前必须核对（例如外部网关是否依赖某个 wire 字段）。

---

## 1. 测试文件命名约定

### 1.1 规则

1. 每个 `foo.go` 对应同目录、同包的 `foo_test.go`；测试函数名以被测关注点开头（`TestFoo...`）。
2. 跨文件 / 包级契约测试允许独立命名，但必须在文件头注释写明覆盖范围，并登记在 §1.2 的例外白名单。
3. 新增源文件必须同时新增同名测试；纯别名/常量文件由对应的 `types_test.go` 覆盖。
4. 只放测试素材的目录沿用 Go 惯例：`testdata/`（不是 `*_test.go`）。
5. 测试辅助代码（被多个包复用）放 `internal/.../testutil`，命名仍遵循 `foo.go` ↔ `foo_test.go`。

### 1.2 现状与目标

| 现状 | 对应源码 | 处置 | 优先级 |
|---|---|---|---|
| `router_test.go` | `router.go`（含 Call 级透明重试用例） | 保留；透明重试用例可拆到 `retry_test.go` | P2 |
| `retry_config_test.go` | [`retry.go`](file:///e:/BizWorks/chonkpilot-router/retry.go) | **改名 `retry_test.go`**（内容不动） | P1 |
| `error_test.go` | `error.go` | 一致，保留 | — |
| `reconcile_test.go` | `reconcile.go` | 一致，保留 | — |
| `alias_test.go` | `types.go` / `caps.go` / `error.go` 的别名与常量 | **改名 `types_test.go`**（别名是 `types.go` 的职责） | P1 |
| `deps_test.go` | 无（模块边界） | **例外白名单**：保留名，文件头注明「模块级边界测试」 | — |
| `internal/adaptor/*_test.go` | 同名 `.go` | 一致，保留 | — |
| `internal/adaptor/fixture_test.go` | `fixture.go` → 迁 `testutil/fixture.go` | 随迁为 `testutil/fixture_test.go` | P2 |
| `internal/adaptor/openai/openai_test.go` | `openai.go` + `request.go` + `stream.go` | 现状混合；建议拆 `request_test.go` / `stream_test.go` | P2 |
| `internal/adaptor/openai/responses_test.go` | `responses.go` + `responses_request.go` + `responses_stream.go` | 建议拆 `responses_request_test.go` / `responses_stream_test.go` | P2 |
| `internal/adaptor/anthropic/anthropic_test.go` | `anthropic.go` + `request.go` + `stream.go` | 建议拆 `request_test.go` / `stream_test.go` | P2 |
| 缺失 | 根 `usage.go`、`internal/adaptor/adaptor.go`、`internal/canon/*.go` | 补 `usage_test.go` / `adaptor_test.go`（canon 由根包别名测试覆盖） | P2 |

> 说明：P1 只做**文件重命名**，不移动、不改断言；P2 拆分属于测试整理，可与功能里程碑解耦。

### 1.3 新增文件的命名（后续里程碑）

| 新增源文件 | 对应测试 |
|---|---|
| `adapter.go`（公开 Adapter 接口） | `adapter_test.go` |
| `route.go`（RouteRequest / 选择入口） | `route_test.go` |
| `selector.go`（内置规则选择器） | `selector_test.go` |
| `health.go`（冷却 / 熔断） | `health_test.go` |
| `sticky.go`（会话粘性） | `sticky_test.go` |
| `internal/adaptor/testutil/fixture.go` | `internal/adaptor/testutil/fixture_test.go` |

### 1.4 消费方测试命名（可选，如果同一规则适用于 `chonkpilot-llm`）

| 消费方现状 | 对应源码 | 建议 |
|---|---|---|
| `llm_routing_test.go` | [`routercall.go`](file:///E:/BizWorks/chonkpilot/src/lib/llm/server/routercall.go) | 改名 `routercall_test.go` |
| `routerconv_test.go` | `routerconv.go` | 一致 |
| `llm_echo_test.go` | 无单一源码（echo 契约） | 例外白名单 |
| `turn_test.go` / `turn_cover_test.go` | `turn.go` | `turn_cover_test.go` 作为例外（覆盖率补充） |

> 消费方测试改动属于「消费方改动：可选」，不影响功能，可在任意里程碑单独做。

---

## 2. 现状与消费契约

### 2.1 调用链

```
chonkpilot-chat engine
  → chatLLMClient.Step            chatshadow.go:31
  → Server.chat                   routercall.go:126
    → rt.Register(spec)           routercall.go:131
    → rt.Call(ctx, req)           routercall.go:134
    → forwardRouterEvents         routercall.go:148
  → chat.StepEvent

旁路：
  turnCtx.OnRetry（可视重试）       turn.go:1841
  probeLLMConnection（探活）        llm_testconn.go:98
  llmOnceSpec（子系统单轮）          server.go:650
  promptOptimiseSpec（提示词优化）   prompt.go:107
```

关键事实：

- 消费侧**每次调用都先 `Register` 再 `Call`**（配置刚改、对账未到也能用）。
- 一轮工具循环只绑定一个 `Spec`（[turn.go:446](file:///E:/BizWorks/chonkpilot/src/lib/llm/server/turn.go#L446)），多步 `Step` 复用。
- 消费侧自己保留「未知 provider 名 → 回落 exe flags」的语义（`providerFromConfig`），不依赖 router 的 invalid。

### 2.2 冻结清单（消费方正在使用的公开符号）

| 类别 | 符号 | 消费点 |
|---|---|---|
| 构造 | `New(Config{})` | server.go:324 |
| 注册 | `Register` / `Unregister` / `Reconcile` | routercall.go:131 / llm_testconn.go:119 / routercall.go:116 |
| 调用 | `Call(ctx, Request)` | routercall.go:134 |
| 能力 | `Capabilities(name)` | llm_testconn_test.go:171（仅测试） |
| 数据 | `Spec{Name,Protocol,BaseURL,APIKey,DefaultModel}` | routercall.go:42-90 |
| 数据 | `Request{Provider,Messages,Tools,Options}` | routercall.go:200-211 |
| 数据 | `CallOptions{Model,Temperature,MaxTokens,TopP,Reasoning,ResponseTimeout,StreamTimeout,MaxRetries,Budget,Observer}` | routercall.go:256-276 |
| 数据 | `Message{Role,Kind,Content,ToolCalls,ToolCallID,Reasoning}` | routerconv.go:27-39 |
| 数据 | `Part` / `ImagePart` / `ToolDef` / `ToolCall` | routercall.go:224-252 |
| 事件 | `EvTextDelta/EvReasoningDelta/EvToolCall/EvDone/EvError` + 字段 | routercall.go:162-189 |
| 错误 | `Error{Kind,Message,Retryable,RetryAfter}` + `ErrorKind` 7 值 | routercall.go:281-307 |
| 重试 | `RetryObserver` / `RetryContext{Attempt}` | turn.go:1841、chatshadow.go:94 |
| 常量 | `Role*` / `PartText` / `PartImage` / `Protocol*` | routerconv.go / llm.go |

**未被消费、可自由处置**：`Report` 字段、`EvUsage`/`Usage`、`EvToolCallDelta`/`ToolCallDelta`、`CallOptions.Meta`、`RetryWait`、`ToolCall.Index`。

### 2.3 被测试固化的行为契约

| 契约 | 取证 |
|---|---|
| `retryCount` 显式 0 = 不重试；N = 重试 N 次 | turn_test.go:1132、turn_cover_test.go:250 |
| 可视重试次数 = `retryCount` | turn_cover_test.go:180 |
| `Retry-After` 优先 | turn_cover_test.go:163 |
| echo 固定文案 + 零 HTTP | llm_echo_test.go:35-59 |
| echo 取文跳过 `Kind=notify/continue/resume` | llm_echo_test.go:63-92 |
| 空 `Provider` → echo 兜底；未注册 → invalid | router_test.go + llm_routing_test.go:249 |
| tool_call 聚成一条终态 Done | llm_routing_test.go、chatshadow_replay_test.go:61 |
| 取消静默 | llm_routing_test.go |
| 别名往返 | routerconv_test.go:79-134 |
| 引擎等价（影子重放） | chatshadow_replay_test.go:177-220 |

### 2.4 联调缺口

`src/lib/llm/go.mod:16` 固定 `router v0.1.0`，无 `replace`，仓库无 `go.work`。开发期必须补（见 M0-8）。

---

## 3. 目标架构

### 3.1 对外 / 对内

```
router/                       # 唯一公开面
  api: Router, Config, Spec, Request, Event, Error, Caps
       Adapter（公开扩展点）, Selector, RouteRequest, Observer
  impl: Call 循环 / 重试 / 对账（留根包，避免 import 环）
internal/canon/               # 纯数据：类型、常量、错误分类函数（无 RetryPolicy 行为）
internal/adaptor/             # 共享件 + 内置协议实现
internal/adaptor/testutil/    # 测试素材加载器
internal/state/               # （M3）健康 / 粘性，注入 clock，显式启用
```

### 3.2 公开 Adapter 是零成本的

根包类型是 `internal/canon` 的别名（同一类型），因此下面两个签名完全相同：

```go
// internal/adaptor
Stream(ctx context.Context, spec canon.Spec, req canon.Request, out chan<- canon.Event) error
// router（公开）
Stream(ctx context.Context, spec Spec, req Request, out chan<- Event) error
```

根包新增以下接口即可，内置适配器无需改动：

```go
type Adapter interface {
    Protocol() string
    Caps() Caps
    Stream(ctx context.Context, spec Spec, req Request, out chan<- Event) error
}
func (r *Router) RegisterAdapter(a Adapter) error
```

### 3.3 状态边界

- 默认**无状态**：`Health` / `Sticky` 为 nil 时，选择只依赖静态元数据与本次请求。
- 显式注入时，状态只存**路由统计**（失败计数、冷却至、最近延迟、粘性映射），有界、注入 clock，**不存任何会话内容**。
- `doc.go` 的边界表述改为「无会话内容状态；路由统计仅在显式注入时存在且有界」。

---

## 4. 数据与接口设计

### 4.1 Spec（ADDITIVE）

```go
type Spec struct {
    Name, Protocol, BaseURL, APIKey, DefaultModel string
    Tags          []string // 选择标签，如 {"tier":"cheap","region":"cn"}
    Priority      int      // 越大越优先；0 = 不参与优先级排序
    Weight        int      // 同优先级加权；0 = 1
    ContextWindow int      // 0 = 未知（不参与上下文过滤）
    PriceIn       float64  // 每 1K 输入 token；0 = 未知
    PriceOut      float64  // 每 1K 输出 token；0 = 未知
}
```

> 引入切片后 `Spec` 不再可比较 → `Reconcile` 必须改用 `equalSpec`（M0-4 先做）。

### 4.2 Request / Route（ADDITIVE）

```go
type Request struct {
    Provider string        // 非空 = 显式模式（现状）
    Route    *RouteRequest // 非空且 Provider 为空 = auto 模式
    Messages []Message
    Tools    []ToolDef
    Options  CallOptions
}

type RouteRequest struct {
    Task         string            // "chat" | "tool_loop" | "summarize" | "code" …
    StickyKey    string            // 会话/轮次键：工具循环内硬锁同一 provider
    Tags         map[string]string // 必须全部匹配
    Require      Caps              // true = 必须具备
    MinContext   int               // 估算 token 下限
    MaxCostTier  int               // 0 = 不限
    MaxFallbacks int               // 跨 provider 兜底上限
}
```

### 4.3 Selector / Candidate（ADDITIVE）

```go
type Selector interface {
    Select(ctx context.Context, req RouteRequest, cands []Candidate) (Candidate, []string, error)
}

type Candidate struct {
    Spec Spec
    Caps Caps
    Stat Stat // 最近延迟 / 连续失败 / 冷却至
}
```

内置规则选择器（`selector.go`）：硬过滤 → 评分 → top1 → 输出 reasons。

### 4.4 Config（ADDITIVE）

```go
type Config struct {
    HTTPClient *http.Client
    Adapters   []Adapter     // 追加/覆盖内置
    Selector   Selector      // nil = 内置规则选择器
    Health     *HealthConfig // nil = 不做健康统计
    Sticky     *StickyConfig // nil = 不做粘性
    Observer   RouteObserver // 非阻塞，panic 隔离
}
```

### 4.5 不变量

1. `Provider != ""` 永远走显式路径，行为与 v0.1.0 逐字节一致。
2. `Emitted > 0` 永不重发、永不切换 provider。
3. retry（同 provider）与 fallback（跨 provider）计数独立。
4. 工具循环内 `StickyKey` 命中即硬锁，不因健康问题漂移。
5. auth / protocol / invalid 默认不 fallback。
6. `Capabilities(name) Caps` 保留原签名；新增 `CapabilitiesOf(name) (Caps, bool)`。

---

## 5. 改造步骤（含消费方影响）

### 5.0 总览

| 步骤 | 内容 | 消费方改动 | 强制 |
|---|---|---|---|
| M0-1 | 公开 `Adapter` + `RegisterAdapter` | 无 | — |
| M0-2 | `fixture.go` → `testutil/` | 无 | — |
| M0-3 | `RetryPolicy`/`DefaultPolicy` 回根包 | 无 | — |
| M0-4 | `Reconcile` 用 `equalSpec` | 无 | — |
| M0-5 | `Register` 拒绝保留名 `echo` | **核对项（可能需改）** | 是（发布前核对） |
| M0-6 | 测试文件重命名（`retry_config`→`retry`、`alias`→`types`） | 无 | — |
| M0-7 | 文档修正 + `deps_test` 改为 stdlib-only | 无 | — |
| M0-8 | 消费侧补 `replace`（仅本地） | **必须（仅本地）** | 是（联调期） |
| M0.5-1 | 加 `Synthetic` + echo 回退 + OpenAI wire 删 `kind` | 无（兼容）+ **确认项** | 是（确认无外部依赖） |
| M0.5-2 | 消费侧填 `Synthetic` | **必须** | 是 |
| M0.5-3 | 删除 `Message.Kind` | **必须**（测试/转换层） | 是（v0.3.0） |
| M1 | `Spec` 元数据 + `RouteObserver` + `CapabilitiesOf` | 无 | — |
| M2 | fallback 链（`Route.MaxFallbacks`） | 无（功能休眠） | — |
| M3 | 健康/冷却/权重（`Config.Health`） | 可选（启用才注入） | 否 |
| M4 | auto 规则调度 + 粘性 | **必须（启用 auto 时）** | 是 |
| M5 | 自定义 `Selector` | 可选（使用才实现） | 否 |
| M6 | 预算闸门 | 可选（使用才传） | 否 |

---

### M0-1 公开 `Adapter` + `RegisterAdapter`

**改动**
- 新增 `adapter.go`：公开 `Adapter` 接口。
- `Router.adapters` 元素类型改为公开接口；新增 `RegisterAdapter`（内部 `registerAdapter` 保留或合并）。
- `New` 仍装配内置适配器。

**消费方改动：无**
ADDITIVE。带 `type X = canon.X` 别名，方法集完全一致，内置实现零改动。消费侧不需要重新编译适配器。

**验收**
- `adapter_test.go`：外部包实现一个最小 Adapter → 注册 → `Call` 走该实现。
- `router_test.go` 全绿；`go list -deps ./internal/adaptor/...` 仍不含根包。

**回滚**
删除 `RegisterAdapter` 与公开接口，恢复 `adaptor.Adapter`（无状态残留）。

---

### M0-2 `fixture.go` → `internal/adaptor/testutil/`

**改动**
- `fixture.go` + `fixture_test.go` 迁到 `internal/adaptor/testutil/`。
- `openai_test.go` / `anthropic_test.go` 的 `adaptor.LoadDir("../testdata")` 改为 `testutil.LoadDir("../testdata")`。
- `testdata/` 位置不变。

**消费方改动：无**（internal 测试设施）

**验收**
- `go test ./...` 全绿；`testdata` 相对路径仍可解析。

**回滚**
文件移回并改 import。

---

### M0-3 `RetryPolicy` / `DefaultPolicy` 回根包

**改动**
- `internal/canon/types.go` 的 `RetryPolicy` / `DefaultPolicy` 移到根包 `retry_policy.go`（或 `retry.go`）。
- 根包 `types.go` 移除对应别名；`RetryContext` 仍在 canon（纯数据）。
- `canon` 不再 import `context`。

**消费方改动：无**
消费侧只实现 `RetryObserver`，未使用 `RetryPolicy`。

**验收**
- `retry_config_test.go`（改名后 `retry_test.go`）全绿；`DefaultPolicyWeightedBudget` 断言不变。

**回滚**
移回 canon。

---

### M0-4 `Reconcile` 用 `equalSpec`

**改动**
- 新增 `equalSpec(a, b Spec) bool`（先逐字段比较；后续 `Spec` 加切片时同步扩展）。
- `reconcile.go:64` 的 `cur == desired[name]` 改为 `equalSpec`。

**消费方改动：无**
`Reconcile` 语义不变（Report 的 Added/Updated/Unchanged 分类不变）。

**验收**
- `reconcile_test.go` 全绿；新增 `TestReconcileEqualSpecIgnoresOrder`（为 M1 的切片字段铺路）。

**回滚**
改回 `==`（仅在 `Spec` 仍可比较时可行）。

---

### M0-5 `Register` 拒绝保留名 `echo`

**改动**
- `Register` / `Reconcile` 对 `Name == builtinFallback.Name` 返回 `*Error{invalid}`；`Reconcile` 计入 `Failed`。
- 保留内置兜底逻辑不变（`Provider == ""` 或 `"echo"` 仍回落）。

**消费方改动：确认项（可能需改）**

> **必须核对**：消费侧 usr 配置里是否存在名为 `echo` 的 `llms` 记录（历史数据 / 手工导入）。
> - `specFromRecord`（[routercall.go:78](file:///E:/BizWorks/chonkpilot/src/lib/llm/server/routercall.go#L78)）目前会把它折算成 Spec 并放进 `Reconcile` 集合。
> - 改造后 `Reconcile` 会把它计入 `Failed` 并返回 error → `reconcileLLMProviders` 打日志；`chat()` 里 `Register` 会返回 invalid → 该轮失败。
> - **建议消费方在同一批次加一行守卫**：`if name == "echo" { return Spec{}, false }`，或确认存量数据中不存在该记录（D-30 已规定 echo 不进入配置面）。

**验收**
- 新增 `TestRegisterRejectsReservedName`。
- 消费侧 `TestEcho*` 全绿（echo 兜底仍生效）。

**回滚**
移除保留名校验（恢复静默覆盖）。

---

### M0-6 测试文件重命名

**改动**（只改名，不改内容）
- `retry_config_test.go` → `retry_test.go`
- `alias_test.go` → `types_test.go`
- `deps_test.go` 文件头补「模块级边界测试（例外白名单）」
- 可选：`router_test.go` 中的 `TestCallTransparentRetry*` 拆到 `retry_test.go`

**消费方改动：无**

**验收**
- `go test ./... -count=1` 全绿；`git diff --stat` 只显示重命名。

**回滚**
改回原名。

---

### M0-7 文档修正 + `deps_test` 改为 stdlib-only

**改动**
- README 示例 `router.EvText` → `router.EvTextDelta`。
- 移除指向不存在的 `docs/spec/...` / `src/lib/router/...` 的注释，改为本文链接。
- `deps_test.go`：从「封禁旧 module 路径」改为「所有依赖必须是标准库或本模块 `internal/*`」。

**消费方改动：无**

**验收**
- `TestDepsPureLib` 实际能拦住第三方依赖（临时加一个 `net/http` 之外的依赖做反证）。

**回滚**
恢复旧断言。

---

### M0-8 消费侧补 `replace`（本地联调）

**改动**
- 在 `src/lib/llm/go.mod` 增加：
  ```
  replace github.com/lsong98sh/chonkpilot-router => ../../chonkpilot-router
  ```
- 或建仓库级 `go.work`，用 `GOWORK` 指向，不入库。

**消费方改动：必须（仅本地，不入库）**

> 这是本设计能闭环验证的前提：否则本地修改 router 不会进入 llm 构建，「双仓回归」无效。

**验收**
- `cd src/lib/llm && go test ./server/...` 能编译到本地 router（用 `go list -m -f '{{.Dir}}' github.com/lsong98sh/chonkpilot-router` 确认路径）。

**回滚**
删除 `replace`。

---

### M0.5-1 router：加 `Synthetic`、echo 回退、删 wire `kind`

**改动**
- `canon.Message` 增加 `Synthetic bool`。
- `echo.lastUserText` 改读 `Synthetic`；为空时按旧 `Kind` 回退（`notify/continue/resume`）。
- `openai.chatMessage` 删除 `Kind` 字段（`kind` 不再出现在任何协议请求体）。
- `router_test.go` 的 echo 用例改为 `Synthetic: true`，并保留一条 Kind 回退用例。

**消费方改动：无（兼容）+ 确认项**

> **确认项**：发布前确认外部网关/代理不依赖请求体里的 `kind` 字段。
> 本仓内 `test/llmproxy/llmproxy.py` 未读取 `kind`；若用户侧有自建代理依赖，需要先通知。
> 旧版 llm 仍只填 `Kind`，echo 走回退，功能不受影响。

**验收**
- `TestCallBuiltinEchoFallback`、`llm_echo_test.go` 全绿。
- 抓包/单测断言 OpenAI 请求体不含 `kind`。

**回滚**
恢复 `chatMessage.Kind`；`Synthetic` 保留但 echo 可继续用回退（无破坏）。

---

### M0.5-2 消费侧填 `Synthetic`

**改动**
- `routerconv.go` 的 `ToRouterMessage`：
  ```go
  Synthetic: m.Kind != "" && m.Kind != "text",
  ```
- 其余不动（`Kind` 继续填，供旧版 router 使用）。

**消费方改动：必须**

> 影响的文件：`src/lib/llm/server/routerconv.go`（1 行）。
> 不做也能工作（router 走 Kind 回退），但 M0.5-3 会删 `Kind`，所以**必须在 M0.5-2 同批完成**。

**验收**
- 消费侧 `TestEchoIgnoresSystemInjectedMessages` 全绿。
- 新 llm + 旧 router：echo 仍正确（Kind 回退）。

**回滚**
删除该行。

---

### M0.5-3 删除 `Message.Kind`（v0.3.0）

**改动**
- `canon.Message` 删除 `Kind`。
- `echo` 删除回退逻辑。
- 根包 `types.go` 无 Kind 相关别名（本就无）。

**消费方改动：必须**

> 影响的文件：
> - `routerconv.go`：`ToRouterMessage` 删除 `Kind:` 赋值；`FromRouterMessage` 不再回填 Kind（生产未使用，仅测试）。
> - `routerconv_test.go:80`：`{Kind:"notify"}` 改为 `{Synthetic:true}`；往返断言去掉 Kind。
> - 其余（assemble / engine / compress / data）**零改动**：它们用的是 `data.Kind` / `chat.Message.Kind`，不经过 router。

**验收**
- 双仓全绿；消费侧 echo / turn 边界 / 压缩用例全绿。

**回滚**
恢复 `Kind` 字段与 echo 回退（消费侧同步回滚）。

---

### M1 元数据与可观测

**改动**
- `Spec` 增加 §4.1 元数据（零值 = 未知/不参与）。
- 新增 `RouteObserver`（决策与兜底上报，非阻塞、panic 隔离）。
- 新增 `CapabilitiesOf(name) (Caps, bool)`；`Capabilities(name) Caps` 保留。
- 新增 `Router.Route(ctx, req) (Spec, []string, error)` 预览 API（只选不发）。

**消费方改动：无**
- `Spec` 新字段零值 = 现状；`specFromRecord` 不用改。
- `Capabilities` 旧签名保留，`llm_testconn_test.go:171` 不用改。

**验收**
- auto 关闭时，请求体与 v0.1.0 逐字节一致（用现有 mock 端点抓包对比）。
- `Route()` 可返回决策原因，且不产生副作用。

**回滚**
删除新字段/方法（无行为残留）。

---

### M2 fallback 链

**改动**
- `Route.MaxFallbacks` 生效：终态错误 + `Emitted==0` → 下一个候选。
- `auth/protocol/invalid` 默认不 fallback。
- 与 retry 计数独立。

**消费方改动：无（功能休眠）**
只有 `Request.Route != nil` 才可能 fallback；显式模式零变化。要使用需等 M4 接通。

**验收**
- 主 provider 连接失败 → 次 provider 成功，事件不重复。
- `Emitted>0` 时绝不切换。

**回滚**
`MaxFallbacks` 恒 0（默认值）。

---

### M3 健康与负载

**改动**
- `Config.Health`（连续失败阈值、冷却时长、半开探测）。
- `Config.Sticky`（TTL、容量）。
- 权重/优先级选择；状态在 `internal/state`。

**消费方改动：可选**
启用需在 `server.New` 注入：
```go
rt: router.New(router.Config{
    Health: &router.HealthConfig{...},
    Sticky: &router.StickyConfig{...},
})
```
不注入 = 现状（纯无状态）。

**验收**
- 连续 3 次 5xx → 冷却；冷却期候选被跳过；半开后恢复。
- 并发 Register/Call/选择无数据竞争（`-race`）。

**回滚**
`Health`/`Sticky` 置 nil。

---

### M4 auto 规则调度 + 粘性

**改动**
- 内置 `selector.go`：硬过滤（Caps/上下文/tags/健康）→ 评分（质量先验 + 延迟 − 成本 − 失败 + 粘性）→ top1 + reasons。
- `StickyKey` 命中即硬锁；工具循环内不漂移。
- `Provider == "" && Route != nil` 进入 auto；否则维持 echo 兜底。

**消费方改动：必须（启用 auto 时）**

> 启用 auto 的消费侧清单：
> 1. **配置解析**：`providerFromLLMs` 读取 `tags/priority/weight/contextWindow/priceIn/priceOut`，写入 `llmProviderCfg` 与 `router.Spec`。
> 2. **auto 识别**：`providerFromConfig` 需要区分「auto」与「未配置」。建议新增键 `llm.auto`，不要复用 `defaultLLM`。
> 3. **请求构造**：`chat()` / `buildRouterRequest` 在 auto 模式下置 `Provider=""`、填 `Route{Task, StickyKey, Tags, Require, MinContext, MaxFallbacks}`。
> 4. **粘性键**：`newChatLLMClient(s, spec, opts)`（[chatshadow.go:27](file:///E:/BizWorks/chonkpilot/src/lib/llm/server/chatshadow.go#L27)）目前拿不到 turn id → 需要把 `turn` 放进 `ChatOptions`（或改 `Step` 签名），否则 `StickyKey` 无法生效。
> 5. **前端**：LLM 设置页增加 Auto 开关与兜底链排序；Provider 列表显示 `tags`/`contextWindow`。
> 6. **测试**：新增 auto 用例（同轮 tool loop 只命中一个 provider；冷却后切换；fallback 不在已输出后发生）。
>
> 不启用 auto → 以上全部可跳过，行为与现状一致。

**验收**
- auto 模式：同一轮 tool loop 的多次 `Step` 命中同一 provider。
- 决策 reasons 可回放；`Emitted>0` 不切换。
- 显式模式双仓回归全绿。

**回滚**
配置层关闭 `llm.auto`；router 侧 `Route` 为 nil 即回落现状。

---

### M5 自定义 `Selector`

**改动**
- `Config.Selector` 生效；内置选择器作为默认实现。
- 文档给出实现示例（不能引入第三方依赖）。

**消费方改动：可选**
实现 `router.Selector` 并注入 `Config.Selector`。语义/学习型路由由 llm 侧实现，router 不引依赖。

**验收**
- 注入自定义 Selector 后，不改 router 即可改变选路。
- Selector panic 被隔离（不影响调用）。

**回滚**
`Selector` 置 nil。

---

### M6 预算闸门（可选）

**改动**
- `Route.Budget`（token/金额）与 `Spec.PriceIn/PriceOut` 配合，仅做闸门判定。
- 不做计价、不做账单聚合。

**消费方改动：可选**
传入预算与价格；超预算返回明确错误。

**验收**
- 超预算 → 明确错误，不静默降级。

**回滚**
不传 `Budget`。

---

### 消费方必须改动汇总

| 步骤 | 文件 | 动作 | 强制性 |
|---|---|---|---|
| M0-5 | `routercall.go` `specFromRecord` | 跳过保留名 `echo`（或确认存量无此记录） | 发布前核对 |
| M0-8 | `go.mod` | 加 `replace`（仅本地） | 联调期必须 |
| M0.5-2 | `routerconv.go` | `ToRouterMessage` 填 `Synthetic` | 必须 |
| M0.5-3 | `routerconv.go` / `routerconv_test.go` | 删除 Kind 赋值 / 调整断言 | 必须（v0.3.0） |
| M4 | 配置解析 / `chat()` / `chatshadow.go` / 前端 / 测试 | 见 §M4 清单 | 启用 auto 时必须 |
| M3 / M5 / M6 | — | 注入配置 / 实现接口 / 传预算 | 可选 |

> 纪律：标「必须」的消费方改动与对应 router 版本**同一批次发布**；router 发版说明中逐条列出。

---

## 6. 回归门禁与发布

### 6.1 每步必跑

```powershell
# router
cd E:\BizWorks\chonkpilot-router
go vet ./...; go test ./... -count=1 -race

# 消费侧（需先完成 M0-8）
cd E:\BizWorks\chonkpilot\src\lib\llm
go test ./server/ -run 'TestTurnRetry|TestEcho|TestChat|TestShadowReplay|TestRouterConv|TestEngineTurn' -count=1
go test ./... -count=1
```

### 6.2 重点回归用例

- `turn_test.go` / `turn_cover_test.go`：retryCount、可视重试、Retry-After。
- `llm_echo_test.go`：echo 文案、零 HTTP、系统注入过滤。
- `llm_routing_test.go` / `routerconv_test.go`：事件/错误折算、别名往返。
- `chatshadow_replay_test.go`：影子重放等价。
- `engine_turn_test.go`：工具循环、断链恢复。
- `chatshadow_test.go`：`llm-retry` / `llm-receive` / `llm-complete` 事件形状。

### 6.3 发布

1. M0 = `v0.2.0`（向后兼容）；M0.5 随 `v0.2.x`；M0.5-3（删 Kind）= `v0.3.0`。
2. 消费侧 `go.mod` 同步升级；`replace` 不入库。
3. Release note 必列：新增字段、默认值、行为差异、消费方必须改动、回滚方式。

---

## 7. 开源对照与取舍

| 能力 | LiteLLM | vLLM Semantic Router | RouteLLM | 本仓现状 | 里程碑 |
|---|---|---|---|---|---|
| 多 provider 统一协议 | ✅ | ✅ | — | ✅ | — |
| 同 provider 重试 | ✅ | ✅ | — | ✅ | — |
| 跨 provider fallback | ✅ | ✅ | — | ❌ | M2 |
| 负载均衡 | ✅ | ✅ | — | ❌ | M3 |
| 健康/冷却/熔断 | ✅ | ✅ | — | ❌ | M3 |
| 成本/预算 | ✅ | ✅（token 预算池） | ✅（成本阈值） | ❌（不做计价） | M6 |
| 延迟/成本感知 | 部分 | ✅ | ✅ | ❌ | M4 |
| 语义/复杂度路由 | — | ✅ | ✅ | ❌ | M5（外置） |
| Session-aware / 粘性 | — | ✅（SAAR） | — | ❌ | M4 |
| 工具循环硬锁 | — | ✅（SAAR） | — | ❌ | M4 |
| 配置热更新 | ✅ | ✅ | — | ✅ | — |
| 决策可观测 | ✅ | ✅ | 部分 | 部分 | M1 |
| 插件式 provider | ✅ | ✅ | — | ❌ | M0 |

**采纳的三条硬约束（SAAR）**：工具循环内硬锁、非可移植 provider 状态不跨 provider、按前缀缓存代价决定是否切换。

**明确不做**：计价/账单、guardrails、缓存、mid-stream 切换、工具循环内跨 provider 漂移、语义路由的内置模型依赖。

---

## 8. 待拍板

已定稿：

1. 路由状态：允许但默认关闭（显式注入、有界、只存统计）。
2. auto 触发：`Request.Route`，不用 `Provider="auto"`。
3. `Message.Kind`：方案 A（`Synthetic` + 兼容回退 + 删 wire `kind`），三步迁移。

待定：

4. `Spec` 元数据来源：usr `llms` 新字段（需前端）还是内置 model catalog（需维护）。
5. 是否继续坚守纯标准库（决定语义路由只能外置）。
6. 预算/成本做到哪一层（仅闸门 vs 聚合统计）。

---

## 9. 参考

- LiteLLM（retry / fallback / load balancing / budgets）：<https://www.litellm.ai/about>、<https://docs.litellm.ai/docs/>
- RouteLLM（偏好分类器，成本降 85% 保持 95% 质量）：<https://arxiv.org/html/2406.18665v1>
- vLLM Semantic Router（信号-决策架构）：<https://vllm.ai/blog/signal-decision>
- vLLM SAAR（session-aware、工具循环硬锁、前缀缓存感知）：<https://vllm-project.github.io/2026/06/02/session-aware-agentic-routing.html>
- Token-Budget-Aware Pool Routing：<https://vllm-sr.ai/zh-hans/>
- LLM routing tools 2026 综述：<https://dev.to/moussa62/5-best-llm-routing-tools-in-2026-architectures-latency-and-trade-offs-2hgl>
