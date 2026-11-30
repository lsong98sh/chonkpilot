# 30 · WebSocket 统一总线与工具面收敛设计方案

> 状态：✅ **已落地（2026-11-27）**：S0（hot 可控）、S1（WS 传输后端）、S2（插件桥 ws）、
> S3（前端 WS 消息面，已真实 GUI 验证）、S4（**切默认 + 删 UDS/TCP**）、S5（**history 迁 MCP**）、
> G5（传输去重）全部完成。
> 关联：[11-MQ与消息](11-MQ与消息.md)（总语义）· [61-消息一览](../60-reference/61-消息一览.md)（消息唯一准则）·
> [18-工具异步超时与取消](18-工具异步超时与取消.md)（Pending 语义）· [25-MCP与场景分层模型](25-MCP与场景分层模型.md) ·
> [2H-轮次运行器与职责边界](../20-modules/2H-轮次运行器与职责边界.md) · [28-plugins](../20-modules/28-plugins.md) ·
> [插件桥接端口设计方案](../../bridge-plugin/插件桥接端口设计方案.md)（被本文取代的传输形态）

---

## 0. 决策摘要

| # | 决策 | 说明 |
|---|------|------|
| D1 | **传输只有 WebSocket** | 取消 UDS / TCP 两个 bridge 后端，取消"插件自建监听 + 宿主回连"的双向拨号拓扑；连接统一指向分发中心 |
| D2 | **总线不做持久化 / 重放 / 排序** | 至多一次、断线不补、不保证顺序；正确性由**落库事实 + 轮起对账**保证，不由总线保证 |
| D3 | **工具执行不引入 MQ 模式** | 工具仍走 MCP（现状）；本次不动 `dispatchToolCall → dispatchToolWorker → SubmitToolResult` 链路 |
| D4 | **工具注册唯一入口 = MCP** | 插件工具经 MCP server 注册；gateway `tools/register` 直连注册已无业务使用者（history 于 S5 迁走） |
| D5 | **注册 ≠ hot** | 渐进式发现（`mcp_find` / `mcp_match` / `mcp_load`）是默认发现路径；hot 只是**下发面过滤**，由 UI 定制 |
| D6 | **无 Hub 级 pending 表** | 等待语义只在两处：runner 的 `awaitToolResult`（工具回执）、发起方本地的 correlation map（需要应答时）。Hub 只投递 |
| D7 | **类型化 topic** | 契约单源 = `61-messages.schema.json`；生成 Go/TS 类型与 skill 文档，发布端用结构体（编译期纠错） |

**非目标**：MQ 工具执行、总线持久化/重放/顺序、跨机分发、HTTP 能力门面、把 `llmbridge` 改成 WS。

---

## 1. 现状核对（2026-11-27，**实施前基线**；S4/S5 后见 §6）

| 面 | 现状 | 证据 |
|---|---|---|
| 传输 | 行分隔 JSON 四帧 `req/res/evt/ctl`；后端 `uds`（默认）/ `tcp`；**无 WebSocket 实现** | `chonkpilot-framework/host/src/core/transport/transport.go`、`plugin/src/protocol/frame.go`（两份近重复实现，差 `WriteTimeout`） |
| 拓扑 | **桥（宿主侧，代码在 `plugin/src/bridge`）监听**，插件 SDK **dial 桥**；插件另行起 Streamable HTTP MCP server 承担工具面。无"插件监听 + 宿主回连" | `plugin/src/bridge/server.go:204`、`plugin/src/sdk/plugin.go:184`、`host/src/core/pluginclient/frame.go:33`（另一条宿主→插件会话通道） |
| 身份 | `Authenticator(net.Conn) → Principal`；UDS 用文件权限（目录 0700 / socket 0600）兜底 | 同上 |
| 消息面 | 244 个 topic，每条带 `direction/kind/visibility` + typed `payload`/`result`；另有 `udsMethods` 10 条（`plugin/v1/*` 方法面） | `docs/spec/60-reference/61-messages.schema.json` |
| codegen | 只生成**常量**（`msgkeys_gen.go` / `builtin_gen.go`），无结构体、无前端类型、无 skill 文档 | `plugin/src/runtime/topics/builtin_gen.go`、`host/src/core/msgkeys/msgkeys_gen.go` |
| 注册表 | `Spec{Topic, Scope, Schema}` + `Seal()` + `AllowPublish()`；**只校验"已注册"，不校验 payload** | `plugin/src/runtime/topics/registry.go:62,281` |
| 工具注册（主路径） | 插件内起 Streamable HTTP MCP server → `plugin.mcp.register` → gateway `servers/register` | `plugin/src/sdk/plugin.go:589-660`、`plugin/src/mgr/api.go:280` |
| 工具注册（旁路） | **history 直连 gateway** `tools/register`，`hot:true`、`handler_subject`、`pre_hook_subject` | `chonkpilot-plugins/history/src/lib/callgate.go:88-112` |
| 工具执行 | 全部 Pending：`dispatchToolCall` 落 running + 建任务节点（键 = `tool_call_id`）→ `dispatchToolWorker` → 结果经 `SubmitToolResult` 回 runner | `src/lib/llm/server/turn.go:1400,1528`、`agent_loop.go:46` |
| 等待屏障 | runner `awaitToolResult` 阻塞 + `held[callID]` 兜乱序；Chat 拒重复/已 settle 回执 | `chonkpilot-agent/agent/src/internal/run/runner.go:711,751`、`agent/src/chat.go:2282` |
| 断链恢复 | 结果先落库；轮起 `synthesizeDanglingToolResults`；`pendingAsync` 缓存轮前回执 | `src/lib/llm/server/turn_exec.go:54`、`agent_loop.go:70,168` |
| 发现 | `mcp_find` 检索 gateway `tools/list`；**默认已包含非 hot**（`plugins.mcp.include-non-hot` 缺省 `true`，可关） | `chonkpilot-plugins/mcp/src/config.go:90`、`main.go:655` |
| hot | 三处来源：manifest `mcp.hot_tools`（插件 server，UI 只读）、四级 MCP 配置 `hot_tools`（用户 MCP，`EditMCPDialog` 可勾选）、usr `tool_hot`（**逐工具覆盖，本次新增**）；`manager` 空列表不再回落 `["*"]` | `plugin/src/mgr/api.go hotToolsFor`、`src/lib/llm/server/server.go toolIsHot`、`src/frontend/src/views/config/EditMCPDialog.vue` |
| 前端 | 走 WebView 消息面（非 WS） | `host/src/gui/*`、`host/web/src/utils/mq.js` |

**结论**：D1/D3/D4/D6 与现有实现并不冲突——工具执行链路本来就"全异步 + call_id 屏障 + 落库兜底"，
WS 化只需替换载体；真正的缺口是 **history 旁路注册**（G4）与 **S2/S3 接线**（G5/G6 的载体部分已开工）。

---

## 2. 目标模型

### 2.1 拓扑与身份

```
              ┌──────────── Hub（分发中心，单队列）────────────┐
 插件A ──WS──▶│  入站队列 → 按 instance/session 串行 → fan-out  │◀──WS── 前端/窗口
 插件B ──WS──▶│  订阅 = topic pattern + scope 校验             │
 脚本  ──WS──▶└───────────────────────────────────────────────┘
```

- 连接 = **端点**（发布/订阅），不承担 broker 语义；**连接之间不点对点转发**。
- 身份在握手期确定（`Authorization: Bearer <token>` 或 `Sec-WebSocket-Protocol`；浏览器无自定义头 → 允许 `?token=`），
  消息体不承担身份；鉴权失败即断开，不入队。
- 订阅/发布校验 = 注册表已有 `Scope` + `AllowPublish`；`instance/session` 归属校验沿用现有实例视图。
- UDS 的文件权限边界消失 → **必须补偿**：单实例 token 文件（`%LOCALAPPDATA%\chonkpilot\bus.token`，0600）+ 每连接 topic 白名单。

### 2.2 三类消息，统一 `call_id`

| 类型 | 形态 | 等待方 |
|---|---|---|
| 事件 `evt` | topic + payload，fire-and-forget | 无（打开视图、预览、进度、任务树广播） |
| 命令 `cmd` | topic + payload，接收方执行后不回话 | 无 |
| 调用 `call` | topic + `call_id` + payload | **发起方本地** correlation map + timeout；应答方发 `<topic>/result{call_id}` |

`call` 与工具回执同构：`call_id` 即关联键，超时即放弃，**不重放、不让 Hub 记 pending**。
这与 runner 的 `held[callID]` 是同一模式的两处实例（谁等谁记）。

### 2.3 队列与容量

- Hub 入站 = 单队列（可分区到 session），**不阻塞发布方**；慢消费者丢事件并记审计。
- **工具回执例外**：`tool.result` 不允许静默丢。落库已先发生 → 宿主内存保留一份，
  发现 `call_id` 已终态而 runner 仍在等待时**本地补投一次**（重复会被 `toolResultLateReason` 拒，幂等安全）。
  这是把现有 `落库 → 投递` 之间补一次对账，不是新机制。

---

## 3. 工具面：MCP-only（本次不改执行链）

1. **注册**：插件自持 MCP server（现状），hot 列表可空；`registerMCP` 的空列表语义改为"无 hot"（§5 G2）。
2. **发现**：默认路径 `mcp_find → mcp_match → mcp_load`；检索必须覆盖非 hot（§5 G3），
   否则"注册但不 hot"等于不可见。
3. **下发**：`toolsForLLM` 仍按 hot 过滤；hot 由 UI 定制（§5 G1），与注册解耦。
4. **执行**：不变——`dispatchToolCall` 落 running + 建节点（`tool_call_id` 即挂载键）→ worker → `SubmitToolResult`。
5. **断链**：结果落库 + 轮起对账，总线不补。

---

## 4. 类型化 topic

- 单源：`61-messages.schema.json`（已含每 topic 的 `payload`/`result` 与 `direction/kind/visibility`）。
- 生成：`genmsg` 扩展出 ① Go 结构体 ② TS 类型 ③ skill md 片段（给 LLM 的"可用消息/能力"索引）。
- 校验：发布端只接受生成结构体（**编译期**）；JSON-Schema 校验放 CI 与 dev；生产热路径只校验注册 + scope（现状）。
- `udsMethods` 10 条并入 topic 表（它们本质是 `plugin/v1/*` 的请求应答面），此后**一张表** = 消息面。

---

## 5. 差距清单（本次/后续要补的）

| # | 差距 | 影响 | 处置 |
|---|---|---|---|
| G1 | 插件工具的 hot 不可逐工具定制（UI 只有用户 MCP 的 `hot_tools` 勾选；插件 server 由 manifest 固定） | "注册后按需 hot"不可落地 | ✅ 已实施：usr 键 `tool_hot`（per 暴露名布尔）+ 工具配置页「常驻下发」列（可不同于 `_meta.hot`） |
| G2 | manager 空 hot 列表 → `["*"]` | 一注册即全热，下发面失控 | ✅ 已实施：空 → 无 hot（内置插件 manifest 均显式声明，无回归） |
| G3 | ~~`mcp_find` 默认不含非 hot~~ **核对为已支持** | 无 | `include-non-hot` 缺省 `true`（`mcp/src/config.go:90`），可关；无需改动 |
| G4 | history 直连 gateway `tools/register`（`hot:true` + `pre_hook_subject`） | 双注册路径；一注册即热 | ✅ 已实施：history 改自带 MCP server（`hot_tools: []`）；gateway 增 **server 级** `mcp_server.pre_hook_subject`（`ServerEntry.PreHookSubject` + registry 引用计数） |
| G5 | 传输两份重复实现 | 改一处漏一处 | ✅ 已收敛：`host/core/transport` = `plugin/protocol` 的类型别名（480 行 → 80 行） |
| G6 | 无 WS 实现 | D1 无法落地 | ✅ 已实施：两模块加 `BackendWS`（gorilla/websocket，帧语义不变） |
| G7 | `llmbridge`（`llm.sock`）是 HTTP 面 | 若强改 WS 需自建 loopback TCP，暴露面更大 | **保持在总线之外**（保留 UDS 或 loopback+token） |

---

## 6. 分阶段（每阶段可独立回滚）

### S0 · hot 可控（G1–G2）✅ 2026-11-27
- usr 键 `tool_hot`：`{"<暴露名>": true|false}`；覆盖在 `toolsForLLM` 组装时施加
  （`toolIsHot`：usr 覆盖 > `_meta.hot`），不触发重注册、不需要重拉 tools/list。
- 刷新路径 = `data-user-config-refresh` → `reloadToolOverrides`（与 `tool_async` 同链路、同一次读取）。
- manager 空 hot → 无 hot；UI：工具配置页新增「常驻下发」列（与契约一致不写库，恢复默认清两键）。
- 发现路径不变：`mcp_find` 缺省已含非 hot，注册 ≠ 下发。
- 验收（已过）：`toolIsHot` / `applyToolHot` 单测；`hotToolsFor` 单测；前端源码守卫 `toolHotConfig.test.js`；
  前端全量 918 项 + 新增 6 项通过；`vite build` 通过。
- 回滚：删 usr 键 → 全部回落 `_meta.hot`；manager 侧回滚即恢复 `["*"]` 旧语义。

### S1 · WS 传输后端（G5/G6）✅ 2026-11-27
- `plugin/src/protocol` 与 `host/src/core/transport` 各增 `BackendWS`：
  `Addr` = `host:port`（监听）/ `ws://host:port/ws`（连接）；`Options.Token` 走 `Authorization`；
  帧 = 一条文本消息（沿用现有 `Frame` JSON，不加新语义）。
- 不改任何业务调用点（`Listen`/`Dial` 的 backend 选择仍由调用方决定）。
- 验收（已过）：`TestTransportMatrix` 增 `ws` 分支（Call/事件/双向调用/Principal）；
  `TestWSRequiresToken` / `TestWSMessageBoundaryIsFrame` / `TestWSLargeFrame`；两模块 `go test -race` 全绿。
- 附带影响：`github.com/gorilla/websocket v1.5.3` 进入 framework 两模块依赖图 → 所有引用
  `chonkpilot-plugin-framework` 的模块补 `go.sum`（build 验证覆盖 main/gui/desktop/data/mcp-server/session/mcp）。
- 回滚：调用方不选 `ws` 即回到今日行为。

### S2 · 插件接入 WS（G5 部分）✅ 2026-11-27
- **拓扑不变**（桥监听、插件 dial），只换载体：`bridge.Start`/`sdk.New` 按地址前缀选后端
  （`ws://` / `wss://` → `BackendWS`；`tcp://` → TCP；其余 → UDS；**S4 后只剩 WS，此行为历史记录**），桥的 `Addr()` 对 ws 返回
  `ws://host:port/ws`（可直接作为 `CHONKPILOT_PLUGIN_ADDR`）。
- 开关（S2 阶段曾用 `CHONK_PLUGIN_TRANSPORT=ws`，**S4 已删除**）：宿主生成 32 hex 令牌并
  `os.Setenv("CHONKPILOT_PLUGIN_WS_TOKEN")`（子进程随 `os.Environ()` 继承），监听 `127.0.0.1:0`，
  Start 成功后把实际地址写回 `CHONK_PLUGIN_LISTEN`（插件管理器 spawn 时读取）。
- 验收（已过）：`TestPluginBridgeFlow` 在 `uds`/`ws` 两个后端上跑完整流程（未 hello 拒绝 / hello 身份 /
  register+订阅 / 能力调用 / 事件过滤 / 实例保护 / 未知方法 / MQ 默认映射）；SDK 侧
  `TestHelloOverWebSocket` + `TestWebSocketBadTokenRejected`；framework 四包 `go test -race` 全绿；
  插件侧 session/mcp 全量 `-race` 绿。
- 已由 S4 收口：缺省即 ws、UDS/TCP 分支删除（G5 同步闭环）。

### S3 · 前端接入 WS ✅ 2026-11-27
- 宿主：`host/core/wschannel`（loopback + 每窗口随机 token，路径 `/ws`）；窗口工厂建通道并
  `br.SetEventSink(channel.Broadcast)`；首屏注入 `window.__ck.ws`。入站与 `POST /publish` 共用
  `appHandler.dispatchPublish`（窗口面消息 / 桥发布同一逻辑）；出站优先 WS，无客户端回落 Eval。
- 前端：`@ckfw/utils/mq.js` 读 `window.__ck.ws` → `initWSTransport`：
  出站 `{id,type,payload}` → 同 id 回包（与 HTTP 信封同形）；入站 `{type,payload,src}` 复用
  `emitRemote`（同一分发路径）；断线未决请求立即失败、**不重发**、后续请求回落 HTTP。
- 验收（已过，真实 GUI）：
  - `window.__ck.ws` = `ws://127.0.0.1:…/ws?token=…`；`window.__mqTransport()` = **ws**；
  - 独立 WebSocket 探针握手 **open**（监听 + token 生效）；
  - `mq.emit('gui.recent.list')` 经 WS 往返 → `{ok:true, result:…}`，往返后仍为 ws；
  - 宿主事件：`mq.on('window-maximized-changed')` 收到 `{instance_id, maximized}`（出站走 sink）；
  - 另外验证插件桥 ws（当时经 `CHONK_PLUGIN_TRANSPORT=ws` 开关，S4 起为唯一路径）→
    宿主日志 `plugin bridge started addr=ws://…`，新构建的 session 插件 `plugin.mcp.register status=ok`、
    `plugin-session connected: 9 tools`。
- 冒烟抓到的真实缺陷（已修）：`Broadcast`（派发 goroutine）与 `reply`（读 goroutine）并发写同一
  `*websocket.Conn` → gorilla 断开连接（表现为 `transport=ws-down`）。修法 = 每连接写锁 `wsClient`。
- 未做（部署前提）：`dist/plugins/*` 是旧构建（早于 SDK ws 支持），在 ws 模式下会 exit 1；
  发版必须 **宿主与插件同批重建**（`build-plugins.ps1` + `build-desktop.ps1`）。

### S4 · 删除 UDS/TCP ✅ 2026-11-27
- `protocol`（`plugin/src`）与 `host/core/transport` 只保留 `BackendWS`；`Listen`/`Dial` 拒绝其它后端。
- `plugin/src/bridge`：`DefaultAddr = "127.0.0.1:0"`，`Start` 只起 WS；`Addr()` = `ws://host:port/ws`；
  `CHONK_PLUGIN_LISTEN` 可覆盖（`ws://host:port/ws` / 裸 `host:port`，`normalizeListenAddr` 收敛路径）。
- `plugin/src/sdk`：Options 恒为 WS，token 取 `CHONKPILOT_PLUGIN_WS_TOKEN`；`mgr.pluginAddr()` 只读
  `CHONK_PLUGIN_LISTEN`（无 UDS 回落）。
- 宿主：`plugin bridge` 恒 WS；token 优先沿用注入值（e2e/嵌入方共享），否则生成；Start 后**无条件**
  写回 `CHONK_PLUGIN_LISTEN` 并清理 `CHONK_PLUGIN_UDS`。
- `toolmeta.dial`（core-mcp-server 进程内域/元工具）：WS + token。
- e2e：`systest/wsclient.py`（RFC6455 子集 Python 客户端）；`plugin_client.py` 只接受 `ws://`；
  `harness.py` 每实例生成 token + `ws://127.0.0.1:<free>/ws`；`run_plugin_gui.py` 改 ws。
- 验收（已过）：framework `plugin/src` / `host/src` 全量 `go test` 绿；`gui` / `mcp-server` build+vet 绿；
  L2 六个转换用例（`cron_session` / `moved_domain` / `pluginbridge` / `pluginsdk_bind` / `plugin_data` /
  `sessionquery_l2`）绿；`grep "BackendUDS\|BackendTCP\|plugin.sock\|CHONK_PLUGIN_UDS"` 业务代码零命中
  （仅保留 `_ = os.Unsetenv("CHONK_PLUGIN_UDS")` 的兼容清理）。
- 已知边界：`llmbridge`（`llm.sock`）仍为 UDS HTTP 面（G7，非目标）。

### S5 · history 迁 MCP（G4）✅ 2026-11-27
- gateway：`regServerSpec` / `ServerEntry` 增 `PreHookSubject`；registry 维护 server 级钩子引用计数
  （`serverHooks` + `serverHookN`，随 provider 注册/移除配对），`Gateway.hasPreHooks/preHookSubjects`
  合并 kind=tool（regProv）与 server 级两处声明；`runPreHooks`/`doCall` 语义不变（同步、可拒绝、
  `PreHookTimeout` 缺省 10min；无钩子零开销）。
- framework：manifest 增 `mcp.pre_hook_subject`；SDK `plugin.mcp.register` 携带；
  manager → 宿主改为 **`MCPRegistration` 结构体**（避免长参数列表里 token/namespace/category/origin/
  pre_hook_subject 五个同型字符串错配）；宿主 `RegisterPluginServer` 转 `mcp_server.pre_hook_subject`。
- history 插件：4 枚 `history_*` 经自带 MCP server 注册（`mcp.mode=http`，`namespace "-"`，
  `hot_tools: []`）；`history.ToolSpecs()` 为 schema 单一来源；`History.CallTool` 承载实例定位与门控
  （未知实例 / 非 git / 未启用 → 明确错误）；删除 `registerAll/unregisterAll/onToolCall` 与
  bridgebus `history-tool-call` / `mcp-tools-*` 路由。
- 行为差异（有意）：工具面**静态注册**（不再随 `history.enabled`/git 动态摘除），不可用时由调用返回
  错误文本；`hot_tools: []` 保证默认不下发（发现走 `mcp_find`/`mcp_load`，UI 可用 `tool_hot` 覆盖）。
  —— **已被 S6 取代**：工具面随门控动态注册/注销。
- 验收（已过）：
  - gateway `TestPreHookServerLevel`（registry 计数/移除归零）+ `TestPreHookServerSpecParsedToGateway`
    （真实 `servers/register` → 进程内 Streamable HTTP MCP server → 工具执行前钩子被调用一次 →
    `servers/unregister` 归零）；
  - framework `TestMCPRegisterCarriesPreHookSubject`（manifest → plugin.mcp.register → 宿主回调）；
  - history lib `TestCallToolGating` + 工具面快照；插件 manifest 契约测试；L2 `chonkpilot-plugin-history`
    全绿（前置钩子打点 / 轮末补点 / 非 git 与未启用报错 / 无用户分支提交）；
  - 真实 GUI：`plugin-history connected: 4 tools`、`plugin.mcp.register status=ok`、
    `plugin.tool.bind status=ok`（钩子主题绑定）。

### S6 · history 工具面动态暴露 + 前置钩子作用域 ✅ 2026-11-29
S5 的「工具面静态注册 + 默认声明全局前置钩子」有两个后果：history 关闭时 4 枚工具仍占工具面；
且 gateway 只要发现**任一**前置钩子，就把**所有**工具调用改为 pending 异步（表现为所有任务被
「转后台执行」；e2e 092901 批 11 个失败即此）。S6 收敛为「按需登记 + 显式作用域」：

- SDK（`framework/plugin/src/sdk`）：`Options.MCPDeferred` 让 `Run` **不**自动 `plugin.mcp.register`；
  新增 `StartMCP(ctx)`（等 `plugin.register` 完成后登记，幂等）与 `StopMCP(ctx)`（注销 + 关 server，幂等）。
  manifest `mcp` 增 `pre_hook_scope`（`self` 缺省 / `global`），随注册上报。
- 宿主/gateway：`MCPRegistration` / `regServerSpec` / `ServerEntry` 增 `PreHookScope`；registry 维护
  `globalHooks` 计数与 `GlobalPreHookSubjects()`；`preHookSubjectsFor` = 全局钩子 + 本 server 自身作用域
  钩子（global 已覆盖则不重复）。语义：`self` = 只对本 server 自己的工具生效；`global` = 覆盖所有 server。
- history 插件：`MCPDeferred: true`；可见性门（`enabled && workdir is git`，多实例「任一满足」）变化时
  回调插件，由**单 worker 串行收敛**到最新期望值（避免 Start/Stop 乱序），调用 `StartMCP`/`StopMCP`；
  manifest 声明 `pre_hook_scope: "global"`（逻辑删改前要对**其它 server 的文件工具**打点）。
- 结果：默认（history 未启用）→ 工具面只有 4 个基础工具、无任何前置钩子、工具调用走同步；
  启用且 git → 热注册 4 工具 + 全局打点；非 git / 关闭 / 实例退出 → 注销回原状。
- 验收：framework `TestMCPDeferredDynamicRegister`、`TestMCPRegisterCarriesPreHookScope`；
  gateway `TestPreHookGlobalScopeCoversOtherServers` + 原 self 作用域用例；history
  `TestToolsVisibilityByGateAndGit`；全量 e2e 116 点（真实 LLM 四角色群聊在内）。

---

## 7. 风险与对策

| 风险 | 对策 |
|---|---|
| 本机任意进程连 WS 即可开窗/读内容 | 握手 token（0600 文件）+ 每连接 topic 白名单；默认只监听 loopback |
| 浏览器不能设自定义头 | 允许 `?token=`（仅 loopback 且 token 一次性短时效），或 `Sec-WebSocket-Protocol` 携带 |
| 回执丢失导致 turn 挂起 | 结果先落库 + 宿主内存副本 + 终态对账补投（§2.3） |
| 慢消费者丢帧 | 事件可丢（审计日志）；回执与控制帧不丢（有界重试） |
| 单连接多实例混用 | 订阅带 scope；`instance/session` 归属校验沿用实例视图，不靠连接身份推断 |

---

## 8. 与既有文档的关系

- [11-MQ与消息](11-MQ与消息.md) 的"事件 + 请求-响应、无独立 RPC"语义**不变**；本文只替换传输载体与拓扑。
- [插件桥接端口设计方案](../../bridge-plugin/插件桥接端口设计方案.md) 的 UDS/TCP 部分在 S4 后失效，保留为历史设计记录。
- [18-工具异步超时与取消](18-工具异步超时与取消.md) 的 Pending/取消语义**不变**；本文不改 agent 运行时。