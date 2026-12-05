// 事件通道名唯一事实源（与 Go 侧 internal/messages/messages.go 保持一致）
// 约定：两侧必须使用相同字面量值。新增事件时两端同步添加。
//
// 架构：单通道消息中心
//   - Go 所有消息经 pkg/eventbus 发出，Source != "web" 时统一广播到唯一通道 channelMsg；
//     前端 mq.js 只订阅 channelMsg，按 envelope.type 分发给各消费者（envelope.payload 即原 payload）。
//   - 前端消息经 fetch POST /publish 进入 bus（Source="web"），不回显前端（src 防环）。
//
// 拆分（TOPO-1 §2.22.3）：**平台自用键**（唯一通道名 / 窗口 chrome / 对话框关闭 / 通用页签右键菜单）
// 的唯一源 = `framework/host/web/src/events/event-names.js`（`FrameworkEventNames`）；本文件只保留
// **业务键**，再合成对外唯一的 `EventNames` —— 字面量值逐字不变，全仓引用零改动。
// 漂移由 `test/frameworkShardParity.test.js` 断言。
import { FrameworkEventNames } from '@ckfw/events/event-names.js'

export const EventNames = {
  ...FrameworkEventNames,

  // ── Executor 事件（executor → IDE → 前端）──
  llmText: 'llm-text', // LLM 推理思考增量（原 message-chunk type=reasoning）
  llmToolCall: 'llm-tool-call', // LLM 工具调用（原 tool-call）
  toolResult: 'tool-result', // 工具结果
  toolProgress: 'tool-progress', // 任务进度
  toolNotify: 'tool-notify', // 任务通知（运行中任务数）
  llmError: 'llm-error', // LLM 调用错误
  llmRetry: 'llm-retry', // LLM 重试
  llmInterrupted: 'llm-interrupted', // LLM 语义级中断（RETRY-2：服务器错误，是否继续）
  dataSessionActiveSet: 'data-session-active-set', // 当前活动会话（切会话/关窗 → 取消自动续写）
  error: 'error', // 轮次错误
  complete: 'complete', // 轮次完成
  toolPair: 'tool-pair', // 工具调用完整信息（后端 → 前端：开始/转异步/终态全量广播；气泡终态已由 tasks.* 驱动，保留兼容）
  toolTimeout: 'mcp-tools-timeout', // 后端 → 前端：调用超时待裁决（{instance_id, tool_call_id, task_id, tool, reason:'timeout', timeout_s, options:[detach,cancel]|[wait,cancel]}）
  mcpToolsProgress: 'mcp-tools-progress', // 后端 → 前端：工具完成进度（{instance_id, tool_call_id, progress, total?}；total 缺省 = 不显示百分比；GATEWAY-2 L8）
  sessionNew: 'session-new', // 会话创建（主/子统一主题；子会话 payload 带 parent_session_id）
  // 任务编排事件（server 编排广播，21-llm-server；task 结构字段：task_id/tool/kind/state/…）
  taskStarted: 'tasks.started', // server 任务节点建立（编排广播）
  taskUpdated: 'tasks.updated', // server 任务状态/输出更新（编排广播，节流 ≤250ms）
  taskEnded: 'tasks.done', // server 任务终态（done/error/cancelled，编排广播）
  taskStop: 'task-stop', // 前端 → 后端：用户取消任务（服务端恒按子树级联）。任务树 ▍ 发 {task_id}；工具行「停止」发 {tool_call_id}（裁决态气泡无 server 节点 id，服务端反查归一；2026-09-18 统一走本入口）
  taskClose: 'task-close', // 前端内部：关闭节点（→ data-tasktree-delete 级联**逻辑删除**；节点仍只读展示「已关闭」，42 §2 (126)）
  taskStopChoice: 'task-stop-choice', // 前端内部：llm 型节点 ▍ 停止（§〇.7 直接级联 → task-stop）

  // ── LLM 域事件（域化改造，阶段二/三；与 Go 侧 internal/messages 保持一致）──
  llmStart: 'llm-start', // 前端 → 后端：启动一轮 LLM（每 start 生成新 turn-id；前端 send/队列出队时发，替代 SendChatMessage RPC）
  llmStarted: 'llm-started', // 后端 → 前端：受理 ack（含 turn_id；notify=true = 后端通知轮次）——前端据此维护 currentTurnId + busy
  llmReceive: 'llm-receive', // 后端 → 前端：LLM 流增量（桥 mqTypeMap：session-receive → llm-receive；payload.type 二次分子主题 text/reason/tool-call）
  llmComplete: 'llm-complete', // 后端 → 前端：一轮终结（队列出队的唯一 ack；payload 含 turn_id/status）
  turnStart: 'turn-start', // 后端 → 前端：服务端分配 turn id（桥 mqTypeMap：session-turn-start → turn-start）
  llmUsage: 'llm-usage', // 后端 → 前端：每个 LLM step 的用量（send=估算 / done=真实 usage；桥 mqTypeMap：session-usage → llm-usage）
  llmCancel: 'llm-cancel', // 前端 → 后端：取消当前轮（{session, turn}，21-llm-server；替代 CancelChat RPC）
  // 恢复（resume ≠ continue，2026-12-01）：异常中断（断网/强制退出）的主会话恢复。
  llmResumeStatus: 'llm-resume-status', // 前端 → 后端：恢复可用性查询 {instance_id?, session, dialog_id?, work_dir?, data_dir?}
  llmResume: 'llm-resume', // 前端 → 后端：恢复受理（异步预演 + 同 turn 续跑）{session, turn?, dialog_id?, work_dir?, data_dir?}
  sessionResumeProgress: 'session-resume-progress', // 后端 → 前端：恢复进度 {session, turn, resume_phase, processed?, total?, error?}
  // INBOX（中途插话 / 等下一轮，2026-10-17；2026-11-01 语义调整）：所有发送先落 prjusr inbox，
  // `insert=true` = 用户显式插话（可插入相位批量插入），缺省 = 排队下一轮（61 §4.3）
  llmInboxAdd: 'llm-inbox-add', // 前端 → 后端：统一发送入口 {instance_id, session, llm, content, think?, effort?, scenario_id?, insert?}
  llmInboxList: 'llm-inbox-list', // 前端 → 后端：读回 pending 项（inbox 一览 / 重启拉回）
  llmInboxDiscard: 'llm-inbox-discard', // 前端 → 后端：删除 / 撤回一条 inbox 项
  llmInboxPromote: 'llm-inbox-promote', // 前端 → 后端：登记插话意向（next_turn → insert；id / ids[]）
  llmInboxRevert: 'llm-inbox-revert', // 前端 → 后端：取消插话意向（insert → next_turn）
  inboxChanged: 'session-inbox-changed', // 后端 → 前端：inbox 变更广播（{instance_id, session, action, ids}）→ 两端刷新
  askUser: 'ask-user', // 后端 → 前端：LLM ask_user 提问（{ask_id, question, options?, custom?, session, turn, expires_at}；替代 tool-pair{user_ask}）
  askReply: 'ask-user-reply', // 用户回答 ask_user（前端 → 后端；{ask_id, answer, custom}；替代 ask-reply，附录 A）

  // ── 应用事件（IDE → 前端）──
  sessionRefresh: 'session-refresh',
  configRefresh: 'config-refresh',
  // usr 配置**下行广播**（服务方在 `data-user-config-save` / `-delete` 成功后发出；
  // **不带 instance_id** → 全局：每个窗口的桥各自转发 → **所有窗口都收到**）。
  // 用途 = 多窗口下 theme/locale 即时同步（61 §3.1 · 24 §6.5 · WIN-021）。
  userConfigChanged: 'data-user-config-changed',
  // 会话标题变更**下行广播**（服务方在 `data-session-title` **写库成功后**发出；
  // **不带 instance_id** → 全局：每个窗口的桥各自转发 → **所有窗口都收到**）。
  // 用途 = 主窗侧改会话标题 → 已开**对话窗口**标题跟随（61 §3.2 · G-48 ⑦ / #12）。
  sessionTitleChanged: 'data-session-title-changed',
  // 会话归档/置顶变更**下行广播**（服务方在 `data-session-meta-set` / `workspace-action`
  // 写库成功后发出；不带 instance_id → 全局，所有窗口的 store 据此收敛）。
  sessionMetaChanged: 'data-session-meta-changed',
  // 项目清单变更**下行广播**（Manager 在 update/add/remove 后发出；全局）：
  // 载荷 = { projects: [全量项目视图], order: [work_dir 顺序] }。
  projectChanged: 'gui.project.changed',
  // 工作区动作（唯一后端入口）：UI 菜单 / LLM 工具共用；kind=session|project。
  workspaceAction: 'workspace-action',
  // 工作区动作执行失败**定向**回源窗口（v-mq 触发不 await，不能静默失败）。
  workspaceActionFailed: 'workspace-action-failed',
  // 工作区 UI 本地动作（前端内部；需确认/行内编辑/外部命令等 UI 流程）：
  // 由菜单发，组件订阅后执行；状态变更类再转 workspace-action。
  workspaceUiAction: 'workspace-ui-action',
  generateToken: 'generate-token',
  generateDone: 'generate-done',
  generateError: 'generate-error',
  optimizeToken: 'optimize-token',
  optimizeDone: 'optimize-done',
  optimizeError: 'optimize-error',
  // 摘要生成（v2 专用链路，61-消息一览 §4）：请求 zprompt-summarize / 结果事件 zprompt-summarized。
  summarize: 'zprompt-summarize',
  summarized: 'zprompt-summarized',
  // 文件域（filesys 直连，61-消息一览 §2）：变更统一 filesys.changed
  // （有 children = 目录批次免二次 list；无 children = 单文件 operation）。
  // 请求发 filesys.list/content/create/remove…；watch/unwatch 声明即展开/收起。
  fileChanged: 'filesys.changed', // 单文件变化/目录批次广播
  fileDirContents: 'filesys.changed', // 别名（批次与单文件同主题，订阅方按 children 有无分流）
  fileWatcherError: 'filesys.watch-error', // 轮询/监视故障广播（{work_dir, path?, error}）
  fileSearch: 'file-search', // 搜索结果选中 → 文件树定位打开（Toolbar emit / FileTree on）
  fileExpand: 'filesys.watch', // 展开目录 = 声明 watch（本地订阅处理 UI 状态 + filesys.list 读子项）
  fileCollapse: 'filesys.unwatch', // 收起目录 = 取消 watch

  // ── 前端内部事件（前端 → 前端，不经过 Go；mq.emit / mq.on / v-mq 统一使用）──
  // 会话 / 消息
  sessionChanged: 'session-changed',
  subsessionChanged: 'subsession-changed',
  sessionCancelLlm: 'session-cancel-llm',
  messageSend: 'message-send',
  messageQueue: 'message-queue', // 入队（LLM 忙碌时）：InputBox → MessageList 队列，仅前端处理，不发送
  messageCancel: 'message-cancel',
  chatQueueRestore: 'chat-queue-restore', // 写回 textarea（MessageList canceled 简化 / 撤回 → InputBox 前置）
  chatQueueAction: 'chat-queue-action', // inbox 项操作（InputBox popover → MessageList：{id, action:'insert'|'revert'|'delete'|'recall'}）
  // 消息列表项（列表组件多实例，payload 带 id 按实例过滤）
  msgToggleCollapse: 'msg-toggle-collapse',
  msgCopyText: 'msg-copy-text',
  msgCopyTool: 'msg-copy-tool',
  msgLoadMore: 'msg-load-more',
  msgShowFull: 'msg-show-full',
  msgScrollTop: 'msg-scroll-top',
  msgScrollBottom: 'msg-scroll-bottom',
  chatSelectLlm: 'chat-select-llm',
  chatToggleThink: 'chat-toggle-think',
  chatToggleEffort: 'chat-toggle-effort',
  chatSend: 'chat-send',
  chatContinue: 'chat-continue', // 主 chat「继续」按钮（turn 未完成时发送"继续"）
  chatScreenshot: 'chat-screenshot', // 截图按钮：隐藏窗口全屏截图 → 附件
  chatInsertAttachment: 'chat-insert-attachment', // 外部（截图/拖入）注入附件到输入区
  toolRetry: 'tool-retry', // 工具重试（interrupted 的 tool_pair → 直接重跑该工具）
  toolBackground: 'tool-background', // 前端内部：工具卡片「转后台」按钮 → 触发 mq.emit('task-background', {tool_call_id})
  askUserSelectOption: 'ask-user-select-option',
  askUserSubmit: 'ask-user-submit',
  askUserSkip: 'ask-user-skip', // 跳过当前提问（不回答，放到队列尾部稍后重问）
  askUserCancel: 'ask-user-cancel', // 取消当前提问（以「用户选择了其他，可能需要进一步的信息才能确定」文案作为回答提交）
  askUserChat: 'ask-user-chat', // 「聊一聊」出口（仅主窗口；AskUser S1-1/S1-2：切会话 + defer 回填 + 问题引用入输入框）
  // 场景
  scenarioSelect: 'scenario-select',
  scenarioOpen: 'scenario-open',
  scenarioReload: 'scenario-reload',
  scenarioSetDefault: 'scenario-set-default', // 设为"默认选中场景"（defaultScenario，payload: { id }）
  // 场景向导（agents-wizard；后端契约见 docs/agents-wizard/05-插件与消息设计.md）
  agentWizard: 'agent-wizard', // 后端 → 前端：project_spec.md 缺失 → 打开向导（payload {reason, work_dir, spec_path}）
  agentWizardProbe: 'agent-wizard-probe', // 前端 → 后端：只读探测工作目录（payload {}，reply result.probe）
  agentWizardCompose: 'agent-wizard-compose', // 前端 → 后端：按项目合成各 agent 提示词（payload {mode, description, probe, choices, team}，reply result.{ok, agents, error}）
  agentWizardGenerate: 'agent-wizard-generate', // 前端 → 后端：写场景 + 记忆 + project_spec.md（reply {ok, scenario_id, spec_path, memory_saved, errors}）
  agentWizardSkip: 'agent-wizard-skip', // 前端 → 后端：「关闭/稍后」本会话不再自动弹（payload {}）
  // 配置
  configOpen: 'config-open',
  projectConfigOpen: 'project-config-open',
  configSave: 'config-save',
  configDialogClose: 'config-dialog-close',
  configAddLlm: 'config-add-llm',
  configEditLlm: 'config-edit-llm',
  configDeleteLlm: 'config-delete-llm',
  configSetDefaultLlm: 'config-set-default-llm',
  configAddMcp: 'config-add-mcp',
  configAddMcpBuiltin: 'config-add-mcp-builtin', // 从系统内置项添加（MCP 配置页）
  configToggleMcp: 'config-toggle-mcp', // 启用/禁用 MCP（payload {index}）
  configEditMcp: 'config-edit-mcp',
  configDeleteMcp: 'config-delete-mcp',
  configPickFile: 'config-pick-file',
  configPickExecutable: 'config-pick-executable', // 路径配置页选择可执行文件（payload {field}）
  configResetKey: 'config-reset-key', // 继承控件「重置继承」（payload {level, field}）
  configDetectToolchains: 'config-detect-toolchains', // 路径配置页重新探测工具链
  // 工具 / 笔记
  noteAdd: 'note-add',
  noteEdit: 'note-edit',
  noteDelete: 'note-delete',
  // 全局知识库（入口 kbOpen 在状态栏；其余为维护界面内部事件）
  kbOpen: 'kb-open',
  kbView: 'kb-view',
  kbAdd: 'kb-add',
  kbEdit: 'kb-edit',
  kbDelete: 'kb-delete',
  kbRowDelete: 'kb-row-delete',
  kbSave: 'kb-save',
  kbCancel: 'kb-cancel',
  kbRebuild: 'kb-rebuild',
  kbLevelSelect: 'kb-level-select', // 扩展页级别切换（payload {kind:'app'|'user'|'project'|'prjusr'}）；扩展页订阅 → 下发 KnowledgeTree
  // 原语文件面板（*.type.md preview：源码/编辑）
  primSave: 'prim-save',
  primRestore: 'prim-restore',
  // 文件 / 编辑
  fileOpen: 'file-open',
  chatInsertText: 'chat-insert-text',
  previewSelectionToChat: 'preview-selection-to-chat', // 预览区选中文本浮层「添加到对话」（前端内部）
  // 预览区 tab（对话框 → preview tab 列表页的统一打开通道）
  previewTabOpen: 'preview-tab-open', // payload: { kind: 'settings'|'scenario'|'dbviewer'|'knowledge', title? }
  // 预览 tab 栏右键菜单（触发 = TabBar 菜单项 v-mq，CodeView 经 :ctx-topics 注入；
  // 订阅 = CodeView；payload {key} = 右键所在页签，缺省回落当前激活页签）
  previewTabCloseAll: 'preview-tab-close-all', // 关闭全部（关闭预览区所有已开页签：file-open 文件页签 + 功能页页签；payload 忽略）
  previewTabCloseThis: 'preview-tab-close-this', // 关闭当前
  previewTabCloseRight: 'preview-tab-close-right', // 关闭右侧
  previewTabCloseOthers: 'preview-tab-close-others', // 关闭其它
  // 代码查看 / 文件树 / 数据查看器
  codeShowSource: 'code-show-source',
  codeShowPreview: 'code-show-preview',
  codeVersionDiff: 'code-version-diff',
  hexLoadMore: 'hex-load-more',
  versionRestore: 'version-restore',
  fileCtxAction: 'file-ctx-action',
  dbBucketSelect: 'db-bucket-select',
  dbRowSelect: 'db-row-select',
  // 场景 / 会话管理
  agentCopy: 'agent-copy',
  agentOptimize: 'agent-optimize',
  agentToggleCategory: 'agent-toggle-category',
  scenarioAdd: 'scenario-add',
  scenarioEditRow: 'scenario-edit-row',
  scenarioDeleteRow: 'scenario-delete-row',
  scenarioSave: 'scenario-save',
  scenarioCancel: 'scenario-cancel',
  scenarioAddSubAgent: 'scenario-add-sub-agent',
  scenarioSelectMain: 'scenario-select-main',
  scenarioSelectAgent: 'scenario-select-agent',
  scenarioDeleteAgent: 'scenario-delete-agent',
  sessionCreate: 'session-create',
  sessionSelect: 'session-select',
  sessionRename: 'session-rename',
  sessionDelete: 'session-delete',
  // 工程分析 / LLM/MCP 编辑
  analyzeAddFrontend: 'analyze-add-frontend',
  analyzeAddBackend: 'analyze-add-backend',
  analyzeAddArch: 'analyze-add-arch',
  analyzeAddExtra: 'analyze-add-extra',
  analyzeGenerate: 'analyze-generate',
  analyzeBack: 'analyze-back',
  analyzeShowCode: 'analyze-show-code',
  analyzeShowPreview: 'analyze-show-preview',
  editLlmSave: 'edit-llm-save',
  editLlmCancel: 'edit-llm-cancel',
  editMcpSave: 'edit-mcp-save',
  editMcpCancel: 'edit-mcp-cancel',
  discoveryConfirm: 'discovery-confirm',
  discoveryCancel: 'discovery-cancel',
  sessionTreeNodeToggle: 'session-tree-node-toggle',
  // 任务活动视图（TaskView）
  taskDetailOpen: 'task-detail-open', // 任务行点击 → 右侧 SessionChat 切到任务详情视图（payload: { task_id }）
  // 设置区：安全 / 笔记 / 索引
  securityAdd: 'security-add',
  securitySelectDir: 'security-select-dir',
  securityDelete: 'security-delete',
  noteRowDelete: 'note-row-delete',
  noteOptimize: 'note-optimize',
  noteCancel: 'note-cancel',
  noteSave: 'note-save',
  codeIndexClear: 'code-index-clear',
  codeIndexReindex: 'code-index-reindex',
  codeIndexResetFailed: 'code-index-reset-failed',
  // 上下文压缩页（ContextConfig）：保存/快速阈值/优化/恢复优化
  contextSave: 'context-save',
  contextQuickThreshold: 'context-quick-threshold',
  contextOptimizePrompt: 'context-optimize-prompt',
  contextRestorePrompt: 'context-restore-prompt',
  // 状态栏 / 工具栏
  dbViewerOpen: 'db-viewer-open',
  // 纯 DOM 行为：弹层/菜单容器点击仅停止冒泡（无业务动作，仅使交互可观测）
  containerClick: 'container-click',
  // ── Dialog 对话框操作 ──
  // `dialogClose`（定向关闭；payload 支持 {dialogId?}）随 DialogShell 迁入 framework 分片。

  // ── TabBar 页签操作（TabBar 组件内部）──
  tabSelect: 'tab-select',
  tabClose: 'tab-close',
  tabPin: 'tab-pin',
  tabMoreToggle: 'tab-more-toggle',
  // tabCtxThis / tabCtxRight / tabCtxOthers / tabCtxAll（页签右键菜单）随 TabBar 迁入 framework 分片。

  // ── Chat 操作 ──
  chatCopySessionId: 'chat-copy-session-id',

  // ── 扩展页树（同一 KnowledgeTree 组件，5 子 tab 复用）──
  kbCtxAction: 'kb-ctx-action', // 右键菜单动作（payload {key, scope?}）；scope = 发起实例（子 tab key），缺省 = 广播受理

  // 工具栏 / 布局
  workdirOpen: 'workdir-open',
  workdirOpened: 'workdir-opened',
  workdirClosed: 'workdir-closed',
  recentDirsToggle: 'recent-dirs-toggle',
  recentDirSelect: 'recent-dir-select',
  recentDirRemove: 'recent-dir-remove', // 「最近项目」下拉项 × → 仅删除该条记录（不删对应项目资产）
  themeToggle: 'theme-toggle',
  themeSelect: 'theme-select',
  langToggle: 'lang-toggle',
  langSelect: 'lang-select',
  // windowToggle / guiWindowStatus / guiWindowResize / windowMaximizedChanged
  // （窗口 chrome：顶栏移动 / 边缘 resize / 最大化同步）随窗口组件迁入 framework 分片。
  guiWindowOpenChat: 'gui.window.open-chat', // 打开/激活纯对话窗口（多窗口；幂等）：payload {session_id, dialog_id?}（G-105：带 dialog_id 直开该 dialog）
  guiWindowOpenAsk: 'gui.window.open-ask', // Ask 中心（独立待办窗口；2026-11-05 全局）：打开/激活唯一窗口 + 并入进程级缓存：payload {ask}
  guiAskList: 'gui.ask.list', // Ask 中心：读取**进程级**未办结待办缓存（全局跨项目）：payload {} → {ok, asks}
  guiAskRemove: 'gui.ask.remove', // Ask 中心：作答/取消后摘除宿主缓存（幂等）：payload {ask_id}
  askCenterSubscribe: 'ask-center-subscribe', // Ask 中心（2026-11-05）：向后端登记订阅并回快照（scope 缺省 user，跨 workdir）：payload {} → {ok, asks}
  askCenterUnsubscribe: 'ask-center-unsubscribe', // Ask 中心：窗口卸载/关闭时退订（幂等）：payload {}
  guiChatInsertText: 'gui.chat.insert-text', // Ask 中心「聊一聊」：把文本注入源会话窗口输入框（不发送）：payload {session_id, dialog_id?, work_dir?, text}
  askCenterAdd: 'ask-center-add', // 宿主/server → Ask 中心：新增/更新待办 {ask, work_dir, received_at, seq?}
  askCenterRemove: 'ask-center-remove', // 宿主/server → Ask 中心：待办已办结/摘除 {ask_id, reason?}
  askResolve: 'ask-resolve', // Ask 中心「聊一聊」后点「完成」：解除提问 + 更新 tool-result，不通知 LLM（AskUser S4）：payload {ask_id} → {ok}
  guiWindowList: 'gui.window.list', // 查已开**对话窗口**（仅 chat；主窗口不入注册表）：payload {}
  guiWindowClosed: 'gui.window.closed', // 宿主 → 前端：对话窗口关闭广播 {window_id, session_id}（解除入口占用）
  guiWindowSetTitle: 'gui.window.set-title', // **仅独立对话窗口**：标题随会话摘要变化更新：payload {title}
  guiDevToolsOpen: 'gui.devtools.open', // 状态栏调试图标 → 宿主程序化打开 DevTools（61 §1）
  sessionsOpen: 'sessions-open',
  analyzeOpen: 'analyze-open',
  chatToggle: 'chat-toggle',
  filetreeToggle: 'filetree-toggle',
  tasksToggle: 'tasks-toggle',
  // filetree 区「项目 / 会话 / 记忆 / 扩展」四模式切换（P3，2026-10-01）
  filetreeModeToggle: 'filetree-mode-toggle', // 无 payload：project ↔ extensions 切换（休眠态）
  filetreeModeSelect: 'filetree-mode-select', // payload {mode:'project'|'sessions'|'memory'|'extensions'[, ext]}
  //   扩展页（mode='extensions'）下 ext = 子 tab（'resource'|'skill'|'tool'|'prompt'|'agent'）；仅扩展页受理 ext。
  filetreeModeRefresh: 'filetree-mode-refresh', // 扩展页 / 记忆列表手动刷新

  // ── 布局控制 / 观察面（v10，2026-11-30；schema：frontend-local → scope=instance）──
  // 不跨项目进程：同项目其它窗口可经这些主题激活页签 / 显隐区域 / 开合抽屉 / 打开菜单 / 执行命令。
  layoutTabActivate: 'layout-tab-activate',
  layoutTabOpen: 'layout-tab-open',
  layoutTabClose: 'layout-tab-close',
  layoutAreaVisible: 'layout-area-visible',
  layoutDrawer: 'layout-drawer',
  layoutMenuOpen: 'layout-menu-open',
  layoutCommand: 'layout-command',
  layoutState: 'layout-state', // 布局运行态变化（观侧面；framework `stateNotify` 发出）
}
