// 由 genmsg 生成，勿手改。DO NOT EDIT.
//
// 契约唯一源：docs/spec/60-reference/61-messages.schema.json
//（= docs/spec/60-reference/61-消息一览.md，消息面唯一准则）。
// 重新生成：go run src/tools/genmsg

/** 相对主题名（61 topic，逐条镜像）。 */
export const MsgTopics = {
  guiInitData: 'gui.init-data',
  agentWizard: 'agent-wizard',
  guiUiSave: 'gui.ui.save',
  guiWindowStatus: 'gui.window.status',
  guiWindowOpenChat: 'gui.window.open-chat',
  guiWindowOpenAsk: 'gui.window.open-ask',
  guiAskList: 'gui.ask.list',
  guiAskRemove: 'gui.ask.remove',
  askCenterSubscribe: 'ask-center-subscribe',
  askCenterUnsubscribe: 'ask-center-unsubscribe',
  guiChatInsertText: 'gui.chat.insert-text',
  askCenterAdd: 'ask-center-add',
  askCenterRemove: 'ask-center-remove',
  guiWindowList: 'gui.window.list',
  guiWindowClosed: 'gui.window.closed',
  guiWindowSetTitle: 'gui.window.set-title',
  guiSelectDir: 'gui.select-dir',
  guiSelectedDir: 'gui.selected-dir',
  guiShowDialog: 'gui.show-dialog',
  guiDirOpen: 'gui.dir.open',
  guiProjectAdd: 'gui.project.add',
  guiProjectRemove: 'gui.project.remove',
  guiProjectList: 'gui.project.list',
  guiProjectUpdate: 'gui.project.update',
  workspaceAction: 'workspace-action',
  guiProjectChanged: 'gui.project.changed',
  workspaceActionFailed: 'workspace-action-failed',
  guiScopeSubscribe: 'gui.scope.subscribe',
  guiScopeUnsubscribe: 'gui.scope.unsubscribe',
  guiRecentList: 'gui.recent.list',
  guiRecentRemove: 'gui.recent.remove',
  guiConsoleOpen: 'gui.console.open',
  guiVcsInfo: 'gui.vcs.info',
  guiReveal: 'gui.reveal',
  guiOpenWith: 'gui.open-with',
  guiSearch: 'gui.search',
  guiCapture: 'gui.capture',
  guiCaptured: 'gui.captured',
  guiUpload: 'gui.upload',
  guiDevtoolsOpen: 'gui.devtools.open',
  guiWindowResize: 'gui.window.resize',
  guiPickExecutable: 'gui.pick-executable',
  guiFileSave: 'gui.file.save',
  guiToolchainDetect: 'gui.toolchain.detect',
  guiSystemBuiltins: 'gui.system.builtins',
  guiPromptOptimise: 'gui.prompt-optimise',
  guiZpromptSummarize: 'gui.zprompt-summarize',
  guiPromptVars: 'gui.prompt-vars',
  optimizeToken: 'optimize-token',
  optimizeDone: 'optimize-done',
  optimizeError: 'optimize-error',
  zpromptSummarized: 'zprompt-summarized',
  windowMaximizedChanged: 'window-maximized-changed',
  llmTestConnection: 'llm.test-connection',
  configSuggest: 'config.suggest',
  formFill: 'form.fill',
  memoryFlush: 'memory.flush',
  filesysList: 'filesys.list',
  filesysContent: 'filesys.content',
  filesysCreate: 'filesys.create',
  filesysMkdir: 'filesys.mkdir',
  filesysRemove: 'filesys.remove',
  filesysRename: 'filesys.rename',
  filesysCopy: 'filesys.copy',
  filesysWatch: 'filesys.watch',
  filesysUnwatch: 'filesys.unwatch',
  filesysChanged: 'filesys.changed',
  filesysWatchError: 'filesys.watch-error',
  dataUserConfigList: 'data-user-config-list',
  dataUserConfigLoad: 'data-user-config-load',
  dataUserConfigSave: 'data-user-config-save',
  dataUserConfigDelete: 'data-user-config-delete',
  dataUserConfigChanged: 'data-user-config-changed',
  dataUserConfigRefresh: 'data-user-config-refresh',
  dataPrjConfigList: 'data-prj-config-list',
  dataPrjConfigLoad: 'data-prj-config-load',
  dataPrjConfigSave: 'data-prj-config-save',
  dataPrjConfigDelete: 'data-prj-config-delete',
  dataPrjConfigRefresh: 'data-prj-config-refresh',
  dataPrjSecurityList: 'data-prj-security-list',
  dataPrjSecurityLoad: 'data-prj-security-load',
  dataPrjSecuritySave: 'data-prj-security-save',
  dataPrjSecurityDelete: 'data-prj-security-delete',
  dataPrjSecurityRefresh: 'data-prj-security-refresh',
  dataPromptList: 'data-prompt-list',
  dataPromptLoad: 'data-prompt-load',
  dataPromptSave: 'data-prompt-save',
  dataPromptDelete: 'data-prompt-delete',
  dataPromptRefresh: 'data-prompt-refresh',
  dataScenarioList: 'data-scenario-list',
  dataScenarioLoad: 'data-scenario-load',
  dataScenarioSave: 'data-scenario-save',
  dataScenarioDelete: 'data-scenario-delete',
  dataScenarioRefresh: 'data-scenario-refresh',
  dataMcpList: 'data-mcp-list',
  dataMcpLoad: 'data-mcp-load',
  dataMcpSave: 'data-mcp-save',
  dataMcpDelete: 'data-mcp-delete',
  dataMcpRefresh: 'data-mcp-refresh',
  dataMemoryList: 'data-memory-list',
  dataMemoryRead: 'data-memory-read',
  dataMemorySave: 'data-memory-save',
  dataMemoryDelete: 'data-memory-delete',
  dataMemoryRefresh: 'data-memory-refresh',
  dataMemoryExtractLoad: 'data-memory-extract-load',
  dataMemoryExtractSave: 'data-memory-extract-save',
  dataMemoryExtractDelete: 'data-memory-extract-delete',
  configRefresh: 'config-refresh',
  dataSessionList: 'data-session-list',
  dataSessionMetaSet: 'data-session-meta-set',
  dataSessionMetaChanged: 'data-session-meta-changed',
  dataSessionGet: 'data-session-get',
  dataSessionHistory: 'data-session-history',
  dataSessionContent: 'data-session-content',
  dataSessionLatest: 'data-session-latest',
  dataSessionTitle: 'data-session-title',
  dataSessionTitleChanged: 'data-session-title-changed',
  dataSessionFork: 'data-session-fork',
  dataSessionDelete: 'data-session-delete',
  dataSessionActiveSet: 'data-session-active-set',
  dataSessionActiveGet: 'data-session-active-get',
  dataSessionEnsureSession: 'data-session-ensure-session',
  dataSessionEnsureTurn: 'data-session-ensure-turn',
  dataSessionAppendMessage: 'data-session-append-message',
  dataSessionSetSummary: 'data-session-set-summary',
  dataSessionCompleteTurn: 'data-session-complete-turn',
  dataSessionCleanupStale: 'data-session-cleanup-stale',
  dataInboxAppend: 'data-inbox-append',
  dataInboxList: 'data-inbox-list',
  dataInboxUpdate: 'data-inbox-update',
  dataInboxCommit: 'data-inbox-commit',
  dataAskPending: 'data-ask-pending',
  dataTurnEventAppend: 'data-turn-event-append',
  dataTurnEventCleanup: 'data-turn-event-cleanup',
  dataSessionLoadMessages: 'data-session-load-messages',
  dataSessionContext: 'data-session-context',
  dataSessionGroupParticipantsLoad: 'data-session-group-participants-load',
  dataSessionGroupParticipantsSave: 'data-session-group-participants-save',
  dataSessionGroupRoundTargetsLoad: 'data-session-group-round-targets-load',
  dataSessionGroupRoundTargetsSave: 'data-session-group-round-targets-save',
  dataSnapshotGet: 'data-snapshot-get',
  dataSnapshotSet: 'data-snapshot-set',
  dataKnowledgeRoot: 'data-knowledge-root',
  dataKnowledgeList: 'data-knowledge-list',
  dataKnowledgeRead: 'data-knowledge-read',
  dataKnowledgeSave: 'data-knowledge-save',
  dataKnowledgeCreate: 'data-knowledge-create',
  dataKnowledgeDelete: 'data-knowledge-delete',
  dataKnowledgeRename: 'data-knowledge-rename',
  dataKnowledgeMkdir: 'data-knowledge-mkdir',
  dataKnowledgeRmdir: 'data-knowledge-rmdir',
  dataKnowledgeRenameDir: 'data-knowledge-rename-dir',
  dataKnowledgeImport: 'data-knowledge-import',
  dataTasktreeList: 'data-tasktree-list',
  dataTasktreeTasks: 'data-tasktree-tasks',
  dataTasktreeDelete: 'data-tasktree-delete',
  dataTasktreeUpsert: 'data-tasktree-upsert',
  taskDeleted: 'task-deleted',
  instanceClaim: 'instance-claim',
  instanceRegister: 'instance-register',
  instanceHeartbeat: 'instance-heartbeat',
  instanceExit: 'instance-exit',
  instanceBringToTop: 'instance-bring-to-top',
  instanceGotoTop: 'instance-goto-top',
  workdirOpened: 'workdir-opened',
  workdirClosed: 'workdir-closed',
  llmStart: 'llm-start',
  llmSend: 'llm-send',
  llmInboxAdd: 'llm-inbox-add',
  llmInboxList: 'llm-inbox-list',
  llmInboxDiscard: 'llm-inbox-discard',
  llmInboxPromote: 'llm-inbox-promote',
  llmInboxRevert: 'llm-inbox-revert',
  llmCancel: 'llm-cancel',
  llmResumeStatus: 'llm-resume-status',
  llmResume: 'llm-resume',
  askUserReply: 'ask-user-reply',
  askResolve: 'ask-resolve',
  toolRetry: 'tool-retry',
  taskStop: 'task-stop',
  taskBackground: 'task-background',
  promptOptimise: 'prompt-optimise',
  taskVerify: 'task-verify',
  agentWizardProbe: 'agent-wizard-probe',
  agentWizardCompose: 'agent-wizard-compose',
  agentWizardGenerate: 'agent-wizard-generate',
  agentWizardSkip: 'agent-wizard-skip',
  llmSimple: 'llm-simple',
  sessionReceive: 'session-receive',
  sessionComplete: 'session-complete',
  sessionUsage: 'session-usage',
  sessionRetry: 'session-retry',
  sessionResumeProgress: 'session-resume-progress',
  sessionInterrupted: 'session-interrupted',
  sessionAsk: 'session-ask',
  sessionCost: 'session-cost',
  sessionTurnStart: 'session-turn-start',
  sessionInboxChanged: 'session-inbox-changed',
  sessionNew: 'session-new',
  subchatOpened: 'subchat-opened',
  sessionRunningList: 'session-running-list',
  subchatList: 'subchat-list',
  subchatFinish: 'subchat-finish',
  subchatContinue: 'subchat-continue',
  subchatState: 'subchat-state',
  subchatParticipantState: 'subchat-participant-state',
  taskStarted: 'task-started',
  taskUpdated: 'task-updated',
  taskDone: 'task-done',
  serverStarting: 'server-starting',
  promptOptimised: 'prompt-optimised',
  toolNotify: 'tool-notify',
  mcpToolsList: 'mcp-tools-list',
  mcpToolsCall: 'mcp-tools-call',
  mcpToolsRegister: 'mcp-tools-register',
  mcpToolsUnregister: 'mcp-tools-unregister',
  mcpPromptsList: 'mcp-prompts-list',
  mcpPromptsGet: 'mcp-prompts-get',
  mcpPromptsRegister: 'mcp-prompts-register',
  mcpPromptsUnregister: 'mcp-prompts-unregister',
  mcpResourcesList: 'mcp-resources-list',
  mcpResourcesRead: 'mcp-resources-read',
  mcpResourcesRegister: 'mcp-resources-register',
  mcpResourcesUnregister: 'mcp-resources-unregister',
  mcpServersList: 'mcp-servers-list',
  mcpServersGet: 'mcp-servers-get',
  mcpServersRegister: 'mcp-servers-register',
  mcpServersUnregister: 'mcp-servers-unregister',
  mcpGatewayCheck: 'mcp-gateway-check',
  mcpGatewayReload: 'mcp-gateway-reload',
  mcpTasksReport: 'mcp-tasks-report',
  mcpToolsTimeout: 'mcp-tools-timeout',
  mcpToolsProgress: 'mcp-tools-progress',
  mcpGatewayChanged: 'mcp-gateway-changed',
  historyPreToolHook: 'history-pre-tool-hook',
  pluginList: 'plugin-list',
  pluginRefresh: 'plugin-refresh',
  pluginSetEnabled: 'plugin-set-enabled',
  pluginConfigGet: 'plugin-config-get',
  pluginConfigSet: 'plugin-config-set',
  pluginCommand: 'plugin-command',
  pluginCall: 'plugin-call',
  pluginRegistered: 'plugin-registered',
  pluginUnregistered: 'plugin-unregistered',
  pluginStatus: 'plugin-status',
  pluginConfigChanged: 'plugin-config-changed',
  pluginEvent: 'plugin-event',
  vftsDictGet: 'vfts.dict.get',
  vftsDictSet: 'vfts.dict.set',
  vftsReindex: 'vfts.reindex',
  vftsSessionQuery: 'vfts.session.query',
  vftsSessionReindex: 'vfts.session.reindex',
  projectConfigOpen: 'project-config-open',
  previewTabOpen: 'preview-tab-open',
  layoutTabActivate: 'layout-tab-activate',
  layoutTabOpen: 'layout-tab-open',
  layoutTabClose: 'layout-tab-close',
  layoutAreaVisible: 'layout-area-visible',
  layoutDrawer: 'layout-drawer',
  layoutMenuOpen: 'layout-menu-open',
  layoutCommand: 'layout-command',
  layoutState: 'layout-state',
}

/** 客户端 topic（schema clientTopic；前端 type ↔ 总线相对主题 的键）。 */
export const MsgClientTopics = {
  toolsList: 'tools-list',
  promptsList: 'prompts-list',
  resourcesList: 'resources-list',
}

/** 通用字段键（全部字段名并集，跨主题共用）。 */
export const FieldKeys = {
  accepted: 'accepted',
  action: 'action',
  activated: 'activated',
  agent: 'agent',
  agents: 'agents',
  answer: 'answer',
  answered: 'answered',
  apiKey: 'apiKey',
  archived: 'archived',
  args: 'args',
  args_digest: 'args_digest',
  arguments: 'arguments',
  ask: 'ask',
  ask_id: 'ask_id',
  ask_window_id: 'ask_window_id',
  asks: 'asks',
  asset_kind: 'asset_kind',
  async: 'async',
  async_threshold: 'async_threshold',
  at: 'at',
  auto_continue_delay_ms: 'auto_continue_delay_ms',
  b64: 'b64',
  bar_key: 'bar_key',
  baseUrl: 'baseUrl',
  base_dicts: 'base_dicts',
  before_turn_id: 'before_turn_id',
  blocking: 'blocking',
  brief: 'brief',
  brief_tokens: 'brief_tokens',
  cached_rows: 'cached_rows',
  cached_tokens: 'cached_tokens',
  cancelled: 'cancelled',
  cascade: 'cascade',
  category: 'category',
  children: 'children',
  choices: 'choices',
  client_type: 'client_type',
  closed: 'closed',
  code: 'code',
  command: 'command',
  complete: 'complete',
  completion_tokens: 'completion_tokens',
  config: 'config',
  config_saved: 'config_saved',
  content: 'content',
  contents: 'contents',
  context: 'context',
  continue: 'continue',
  convergence: 'convergence',
  cost: 'cost',
  count: 'count',
  created_at: 'created_at',
  current: 'current',
  cursor: 'cursor',
  custom: 'custom',
  data: 'data',
  data_dir: 'data_dir',
  default_dir: 'default_dir',
  deleted: 'deleted',
  deleted_at: 'deleted_at',
  description: 'description',
  dest_dir: 'dest_dir',
  detail: 'detail',
  dialog_id: 'dialog_id',
  dict_dir: 'dict_dir',
  diffs: 'diffs',
  dir: 'dir',
  dirs: 'dirs',
  doc: 'doc',
  done_at: 'done_at',
  drawer_id: 'drawer_id',
  effort: 'effort',
  enabled: 'enabled',
  error: 'error',
  errors: 'errors',
  est_prompt_tokens: 'est_prompt_tokens',
  exclude_turn: 'exclude_turn',
  exclude_turn_ids: 'exclude_turn_ids',
  exec_json: 'exec_json',
  expandedKeys: 'expandedKeys',
  expires_at: 'expires_at',
  fields: 'fields',
  files: 'files',
  filetree: 'filetree',
  filetreeWidth: 'filetreeWidth',
  filter: 'filter',
  finish_reason: 'finish_reason',
  finished_at: 'finished_at',
  form_fields: 'form_fields',
  form_key: 'form_key',
  full_tokens: 'full_tokens',
  git: 'git',
  gitInstalled: 'gitInstalled',
  git_initialized: 'git_initialized',
  goal: 'goal',
  groups: 'groups',
  handler_subject: 'handler_subject',
  hit: 'hit',
  hot: 'hot',
  id: 'id',
  idempotency_key: 'idempotency_key',
  ids: 'ids',
  inbox_id: 'inbox_id',
  include_archived: 'include_archived',
  include_closed: 'include_closed',
  include_snapshot: 'include_snapshot',
  index: 'index',
  init_git: 'init_git',
  insert: 'insert',
  instance_id: 'instance_id',
  instance_key: 'instance_key',
  isError: 'isError',
  is_dir: 'is_dir',
  item_id: 'item_id',
  items: 'items',
  key: 'key',
  keys: 'keys',
  kind: 'kind',
  label: 'label',
  latency_ms: 'latency_ms',
  layout: 'layout',
  layout_id: 'layout_id',
  leaf_id: 'leaf_id',
  level: 'level',
  lifecycle: 'lifecycle',
  limit: 'limit',
  limits: 'limits',
  list: 'list',
  llm: 'llm',
  locale: 'locale',
  logDir: 'logDir',
  match: 'match',
  max_context_token: 'max_context_token',
  max_output_token: 'max_output_token',
  maximized: 'maximized',
  mcpServers: 'mcpServers',
  mcp_server: 'mcp_server',
  memory: 'memory',
  memory_saved: 'memory_saved',
  message: 'message',
  message_id: 'message_id',
  messages: 'messages',
  method: 'method',
  mimetype: 'mimetype',
  minimized: 'minimized',
  missing: 'missing',
  mode: 'mode',
  model: 'model',
  model_echo: 'model_echo',
  msg: 'msg',
  multi: 'multi',
  name: 'name',
  namespace: 'namespace',
  new_name: 'new_name',
  node_id: 'node_id',
  nodes: 'nodes',
  notes: 'notes',
  notice: 'notice',
  ok: 'ok',
  old_level: 'old_level',
  old_name: 'old_name',
  only_in_authoritative: 'only_in_authoritative',
  only_in_layer: 'only_in_layer',
  op: 'op',
  open: 'open',
  openedFile: 'openedFile',
  openedFiles: 'openedFiles',
  opened_files: 'opened_files',
  operation: 'operation',
  options: 'options',
  order: 'order',
  origin: 'origin',
  overwrite: 'overwrite',
  owner: 'owner',
  owner_instance: 'owner_instance',
  params: 'params',
  parent: 'parent',
  parent_id: 'parent_id',
  parent_instance: 'parent_instance',
  parent_node_id: 'parent_node_id',
  parent_session_id: 'parent_session_id',
  parents: 'parents',
  patch: 'patch',
  path: 'path',
  paths: 'paths',
  payload: 'payload',
  pending_only: 'pending_only',
  phase: 'phase',
  pinned: 'pinned',
  playbook: 'playbook',
  plugin: 'plugin',
  plugins: 'plugins',
  pre_hook_subject: 'pre_hook_subject',
  probe: 'probe',
  processed: 'processed',
  progress: 'progress',
  project: 'project',
  project_spec: 'project_spec',
  projects: 'projects',
  prompt: 'prompt',
  prompt_tokens: 'prompt_tokens',
  prompts: 'prompts',
  protocol: 'protocol',
  provider: 'provider',
  purpose: 'purpose',
  query: 'query',
  question: 'question',
  queued: 'queued',
  reason: 'reason',
  reasoning_tokens: 'reasoning_tokens',
  received_at: 'received_at',
  recommended: 'recommended',
  recursive: 'recursive',
  refreshed: 'refreshed',
  registered: 'registered',
  reloaded: 'reloaded',
  remove: 'remove',
  removed: 'removed',
  removed_tools: 'removed_tools',
  repaired: 'repaired',
  resource: 'resource',
  resources: 'resources',
  result: 'result',
  resultType: 'resultType',
  result_digest: 'result_digest',
  result_summary: 'result_summary',
  results: 'results',
  resumable: 'resumable',
  resume_phase: 'resume_phase',
  retention_days: 'retention_days',
  retry_attempt: 'retry_attempt',
  retry_count: 'retry_count',
  retry_wait_ms: 'retry_wait_ms',
  retryable: 'retryable',
  root: 'root',
  round: 'round',
  rows: 'rows',
  rules: 'rules',
  running: 'running',
  scenario_id: 'scenario_id',
  scene_name: 'scene_name',
  schema: 'schema',
  scope: 'scope',
  selectedKey: 'selectedKey',
  seq: 'seq',
  server: 'server',
  servers: 'servers',
  session: 'session',
  session_id: 'session_id',
  session_title: 'session_title',
  shadow: 'shadow',
  shell: 'shell',
  show_archived: 'show_archived',
  snapshot: 'snapshot',
  source: 'source',
  spec_path: 'spec_path',
  start: 'start',
  started: 'started',
  started_at: 'started_at',
  state: 'state',
  status: 'status',
  step: 'step',
  structuredContent: 'structuredContent',
  summary: 'summary',
  svn: 'svn',
  system: 'system',
  tab: 'tab',
  tab_id: 'tab_id',
  tab_key: 'tab_key',
  target_bytes: 'target_bytes',
  target_leaf_id: 'target_leaf_id',
  target_messages: 'target_messages',
  task_id: 'task_id',
  team: 'team',
  text: 'text',
  think: 'think',
  timeout: 'timeout',
  timeout_s: 'timeout_s',
  title: 'title',
  tool: 'tool',
  tool_call_id: 'tool_call_id',
  tool_call_status: 'tool_call_status',
  tool_count: 'tool_count',
  tools: 'tools',
  top_session: 'top_session',
  top_session_id: 'top_session_id',
  topic: 'topic',
  total: 'total',
  total_tokens: 'total_tokens',
  touch_files: 'touch_files',
  transport: 'transport',
  treeData: 'treeData',
  truncated: 'truncated',
  ts: 'ts',
  ttlMs: 'ttlMs',
  turn: 'turn',
  turn_id: 'turn_id',
  turn_tokens: 'turn_tokens',
  type: 'type',
  ui: 'ui',
  unregistered: 'unregistered',
  uri: 'uri',
  url: 'url',
  usage: 'usage',
  useCase: 'useCase',
  user: 'user',
  user_dict: 'user_dict',
  user_dict_path: 'user_dict_path',
  values: 'values',
  view_key: 'view_key',
  visible: 'visible',
  widget_id: 'widget_id',
  window: 'window',
  window_id: 'window_id',
  windows: 'windows',
  wizard_required: 'wizard_required',
  word_count: 'word_count',
  workDir: 'workDir',
  work_dir: 'work_dir',
}

/** 字段语义字典（语义键 → 规范名；同语义唯一名，见 schema fieldDictionary）。 */
export const FieldDict = {
  accepted: 'accepted',
  action: 'action',
  activated: 'activated',
  agent: 'agent',
  agents: 'agents',
  answer: 'answer',
  answered: 'answered',
  answers: 'answers',
  archived: 'archived',
  args: 'args',
  args_digest: 'args_digest',
  arguments: 'arguments',
  ask: 'ask',
  ask_id: 'ask_id',
  ask_window_id: 'ask_window_id',
  asks: 'asks',
  asset_kind: 'asset_kind',
  async: 'async',
  async_threshold: 'async_threshold',
  at: 'at',
  auto_continue_delay_ms: 'auto_continue_delay_ms',
  b64: 'b64',
  bar_key: 'bar_key',
  base_dicts: 'base_dicts',
  before_turn_id: 'before_turn_id',
  blocking: 'blocking',
  brief: 'brief',
  brief_tokens: 'brief_tokens',
  'builtin-mcp-servers': 'mcpServers',
  cached_rows: 'cached_rows',
  cached_tokens: 'cached_tokens',
  cancelled: 'cancelled',
  cascade: 'cascade',
  category: 'category',
  children: 'children',
  choices: 'choices',
  chunks: 'chunks',
  client_type: 'client_type',
  closed: 'closed',
  code: 'code',
  codegraph: 'codegraph',
  command: 'command',
  complete: 'complete',
  completion_tokens: 'completion_tokens',
  config: 'config',
  config_saved: 'config_saved',
  content: 'content',
  contents: 'contents',
  context: 'context',
  continue: 'continue',
  convergence: 'convergence',
  cost: 'cost',
  count: 'count',
  created_at: 'created_at',
  current: 'current',
  cursor: 'cursor',
  custom: 'custom',
  data: 'data',
  data_dir: 'data_dir',
  default_dir: 'default_dir',
  deleted: 'deleted',
  deleted_at: 'deleted_at',
  description: 'description',
  dest_dir: 'dest_dir',
  detail: 'detail',
  dialog_id: 'dialog_id',
  dict_dir: 'dict_dir',
  diffs: 'diffs',
  dir: 'dir',
  dirs: 'dirs',
  doc: 'doc',
  doc_ids: 'doc_ids',
  done_at: 'done_at',
  drawer_id: 'drawer_id',
  effort: 'effort',
  enabled: 'enabled',
  entries: 'entries',
  error: 'error',
  errors: 'errors',
  est_prompt_tokens: 'est_prompt_tokens',
  exclude_turn: 'exclude_turn',
  exclude_turn_ids: 'exclude_turn_ids',
  exec_json: 'exec_json',
  expires_at: 'expires_at',
  explicit: 'explicit',
  failed: 'failed',
  fields: 'fields',
  file_id: 'file_id',
  files: 'files',
  filetree: 'filetree',
  filter: 'filter',
  finish_reason: 'finish_reason',
  finished_at: 'finished_at',
  form_fields: 'form_fields',
  form_key: 'form_key',
  full_tokens: 'full_tokens',
  git: 'git',
  git_initialized: 'git_initialized',
  goal: 'goal',
  groups: 'groups',
  handler_subject: 'handler_subject',
  hit: 'hit',
  hot: 'hot',
  id: 'id',
  idempotency_key: 'idempotency_key',
  ids: 'ids',
  inbox_id: 'inbox_id',
  include_archived: 'include_archived',
  include_closed: 'include_closed',
  include_snapshot: 'include_snapshot',
  index: 'index',
  indexed_at: 'indexed_at',
  'init-expanded-keys': 'expandedKeys',
  'init-filetree-width': 'filetreeWidth',
  'init-opened-file': 'openedFile',
  'init-selected-key': 'selectedKey',
  'init-tree-data': 'treeData',
  init_git: 'init_git',
  insert: 'insert',
  instance_id: 'instance_id',
  instance_key: 'instance_key',
  is_dir: 'is_dir',
  item_id: 'item_id',
  items: 'items',
  key: 'key',
  keys: 'keys',
  kind: 'kind',
  label: 'label',
  last_status: 'last_status',
  last_turn: 'last_turn',
  latency_ms: 'latency_ms',
  layout: 'layout',
  layout_id: 'layout_id',
  leaf_id: 'leaf_id',
  level: 'level',
  lifecycle: 'lifecycle',
  limit: 'limit',
  limits: 'limits',
  list: 'list',
  llm: 'llm',
  'llm-api-key': 'apiKey',
  'llm-base-url': 'baseUrl',
  locale: 'locale',
  'log-dir': 'logDir',
  match: 'match',
  max_context_token: 'max_context_token',
  max_output_token: 'max_output_token',
  maximized: 'maximized',
  'mcp-is-error': 'isError',
  'mcp-result-type': 'resultType',
  'mcp-structured-content': 'structuredContent',
  'mcp-ttl-ms': 'ttlMs',
  mcp_server: 'mcp_server',
  md5: 'md5',
  memory: 'memory',
  memory_saved: 'memory_saved',
  mentions: 'mentions',
  message: 'message',
  message_id: 'message_id',
  messages: 'messages',
  method: 'method',
  mimetype: 'mimetype',
  minimized: 'minimized',
  missing: 'missing',
  mode: 'mode',
  model: 'model',
  model_echo: 'model_echo',
  msg: 'msg',
  mtime: 'mtime',
  multi: 'multi',
  name: 'name',
  namespace: 'namespace',
  new_name: 'new_name',
  node_id: 'node_id',
  nodes: 'nodes',
  notes: 'notes',
  notice: 'notice',
  offset: 'offset',
  ok: 'ok',
  old_level: 'old_level',
  old_name: 'old_name',
  only_in_authoritative: 'only_in_authoritative',
  only_in_layer: 'only_in_layer',
  op: 'op',
  open: 'open',
  'opened-files': 'opened_files',
  operation: 'operation',
  options: 'options',
  order: 'order',
  origin: 'origin',
  overwrite: 'overwrite',
  owner: 'owner',
  owner_instance: 'owner_instance',
  params: 'params',
  parent: 'parent',
  parent_id: 'parent_id',
  parent_instance: 'parent_instance',
  parent_node_id: 'parent_node_id',
  parent_session_id: 'parent_session_id',
  parent_session_title: 'parent_session_title',
  parents: 'parents',
  password: 'password',
  patch: 'patch',
  path: 'path',
  paths: 'paths',
  payload: 'payload',
  pending_only: 'pending_only',
  phase: 'phase',
  pinned: 'pinned',
  playbook: 'playbook',
  plugin: 'plugin',
  plugins: 'plugins',
  pre_hook_scope: 'pre_hook_scope',
  pre_hook_subject: 'pre_hook_subject',
  prefix: 'prefix',
  probe: 'probe',
  processed: 'processed',
  progress: 'progress',
  project: 'project',
  project_spec: 'project_spec',
  projects: 'projects',
  prompt: 'prompt',
  'prompt-use-case': 'useCase',
  prompt_tokens: 'prompt_tokens',
  prompts: 'prompts',
  protocol: 'protocol',
  provider: 'provider',
  purpose: 'purpose',
  query: 'query',
  question: 'question',
  questions: 'questions',
  queued: 'queued',
  reason: 'reason',
  reasoning_tokens: 'reasoning_tokens',
  received_at: 'received_at',
  recommended: 'recommended',
  recursive: 'recursive',
  refreshed: 'refreshed',
  registered: 'registered',
  reloaded: 'reloaded',
  remove: 'remove',
  removed: 'removed',
  removed_tools: 'removed_tools',
  repaired: 'repaired',
  resource: 'resource',
  resources: 'resources',
  result: 'result',
  result_digest: 'result_digest',
  result_summary: 'result_summary',
  results: 'results',
  resumable: 'resumable',
  resume_phase: 'resume_phase',
  retention_days: 'retention_days',
  retry_attempt: 'retry_attempt',
  retry_count: 'retry_count',
  retry_wait_ms: 'retry_wait_ms',
  retryable: 'retryable',
  root: 'root',
  round: 'round',
  rows: 'rows',
  rules: 'rules',
  running: 'running',
  saved: 'saved',
  scenario_id: 'scenario_id',
  scene_name: 'scene_name',
  schema: 'schema',
  scope: 'scope',
  sender_agent: 'sender_agent',
  seq: 'seq',
  server: 'server',
  servers: 'servers',
  session: 'session',
  session_id: 'session_id',
  session_title: 'session_title',
  shadow: 'shadow',
  shell: 'shell',
  show_archived: 'show_archived',
  size: 'size',
  snapshot: 'snapshot',
  snapshot_turn: 'snapshot_turn',
  source: 'source',
  spec_path: 'spec_path',
  start: 'start',
  started: 'started',
  started_at: 'started_at',
  state: 'state',
  status: 'status',
  step: 'step',
  summary: 'summary',
  svn: 'svn',
  system: 'system',
  tab: 'tab',
  tab_id: 'tab_id',
  tab_key: 'tab_key',
  target_bytes: 'target_bytes',
  target_leaf_id: 'target_leaf_id',
  target_messages: 'target_messages',
  task_id: 'task_id',
  team: 'team',
  text: 'text',
  think: 'think',
  timeout: 'timeout',
  timeout_s: 'timeout_s',
  title: 'title',
  tool: 'tool',
  'tool-call-id': 'tool_call_id',
  tool_call_status: 'tool_call_status',
  tool_count: 'tool_count',
  tools: 'tools',
  top_session: 'top_session',
  top_session_id: 'top_session_id',
  topic: 'topic',
  total: 'total',
  total_tokens: 'total_tokens',
  touch_files: 'touch_files',
  transport: 'transport',
  truncated: 'truncated',
  ts: 'ts',
  turn: 'turn',
  turn_id: 'turn_id',
  turn_tokens: 'turn_tokens',
  type: 'type',
  ui: 'ui',
  unregistered: 'unregistered',
  uri: 'uri',
  url: 'url',
  usage: 'usage',
  user: 'user',
  user_activity_at: 'user_activity_at',
  user_dict: 'user_dict',
  user_dict_path: 'user_dict_path',
  username: 'username',
  values: 'values',
  'vcs-git-installed': 'gitInstalled',
  vfts: 'vfts',
  view_key: 'view_key',
  visible: 'visible',
  waiting: 'waiting',
  widget_id: 'widget_id',
  window: 'window',
  window_id: 'window_id',
  windows: 'windows',
  wizard_required: 'wizard_required',
  word_count: 'word_count',
  'work-dir': 'work_dir',
}

/** gui.init-data 字段键（payload/result/event 合并去重）。 */
export const GuiInitDataKeys = {
  expandedKeys: 'expandedKeys',
  filetreeWidth: 'filetreeWidth',
  layout: 'layout',
  logDir: 'logDir',
  openedFile: 'openedFile',
  openedFiles: 'openedFiles',
  selectedKey: 'selectedKey',
  treeData: 'treeData',
  ui: 'ui',
  wizard_required: 'wizard_required',
  workDir: 'workDir',
}

/** agent-wizard 字段键（payload/result/event 合并去重）。 */
export const AgentWizardKeys = {
  reason: 'reason',
  spec_path: 'spec_path',
  work_dir: 'work_dir',
}

/** gui.ui.save 字段键（payload/result/event 合并去重）。 */
export const GuiUiSaveKeys = {
  filetree: 'filetree',
  layout: 'layout',
  ok: 'ok',
  opened_files: 'opened_files',
  ui: 'ui',
  window: 'window',
}

/** gui.window.status 字段键（payload/result/event 合并去重）。 */
export const GuiWindowStatusKeys = {
  command: 'command',
  maximized: 'maximized',
  minimized: 'minimized',
}

/** gui.window.open-chat 字段键（payload/result/event 合并去重）。 */
export const GuiWindowOpenChatKeys = {
  activated: 'activated',
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
  window_id: 'window_id',
}

/** gui.window.open-ask 字段键（payload/result/event 合并去重）。 */
export const GuiWindowOpenAskKeys = {
  activated: 'activated',
  ask: 'ask',
  ok: 'ok',
  window_id: 'window_id',
}

/** gui.ask.list 字段键（payload/result/event 合并去重）。 */
export const GuiAskListKeys = {
  asks: 'asks',
  ok: 'ok',
}

/** gui.ask.remove 字段键（payload/result/event 合并去重）。 */
export const GuiAskRemoveKeys = {
  ask_id: 'ask_id',
  ok: 'ok',
}

/** ask-center-subscribe 字段键（payload/result/event 合并去重）。 */
export const AskCenterSubscribeKeys = {
  asks: 'asks',
  instance_id: 'instance_id',
  ok: 'ok',
  scope: 'scope',
  work_dir: 'work_dir',
}

/** ask-center-unsubscribe 字段键（payload/result/event 合并去重）。 */
export const AskCenterUnsubscribeKeys = {
  instance_id: 'instance_id',
  ok: 'ok',
}

/** gui.chat.insert-text 字段键（payload/result/event 合并去重）。 */
export const GuiChatInsertTextKeys = {
  activated: 'activated',
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
  text: 'text',
  window_id: 'window_id',
  work_dir: 'work_dir',
}

/** ask-center-add 字段键（payload/result/event 合并去重）。 */
export const AskCenterAddKeys = {
  ask: 'ask',
  received_at: 'received_at',
  seq: 'seq',
  work_dir: 'work_dir',
}

/** ask-center-remove 字段键（payload/result/event 合并去重）。 */
export const AskCenterRemoveKeys = {
  ask_id: 'ask_id',
  reason: 'reason',
}

/** gui.window.list 字段键（payload/result/event 合并去重）。 */
export const GuiWindowListKeys = {
  ask_window_id: 'ask_window_id',
  windows: 'windows',
}

/** gui.window.closed 字段键（payload/result/event 合并去重）。 */
export const GuiWindowClosedKeys = {
  kind: 'kind',
  session_id: 'session_id',
  window_id: 'window_id',
}

/** gui.window.set-title 字段键（payload/result/event 合并去重）。 */
export const GuiWindowSetTitleKeys = {
  ok: 'ok',
  title: 'title',
}

/** gui.select-dir 字段键（payload/result/event 合并去重）。 */
export const GuiSelectDirKeys = {
  ok: 'ok',
  widget_id: 'widget_id',
}

/** gui.selected-dir 字段键（payload/result/event 合并去重）。 */
export const GuiSelectedDirKeys = {
  path: 'path',
  status: 'status',
  widget_id: 'widget_id',
}

/** gui.show-dialog 字段键（payload/result/event 合并去重）。 */
export const GuiShowDialogKeys = {
  kind: 'kind',
  options: 'options',
  widget_id: 'widget_id',
}

/** gui.dir.open 字段键（payload/result/event 合并去重）。 */
export const GuiDirOpenKeys = {
  ok: 'ok',
  path: 'path',
}

/** gui.project.add 字段键（payload/result/event 合并去重）。 */
export const GuiProjectAddKeys = {
  data_dir: 'data_dir',
  ok: 'ok',
  project: 'project',
  work_dir: 'work_dir',
}

/** gui.project.remove 字段键（payload/result/event 合并去重）。 */
export const GuiProjectRemoveKeys = {
  ok: 'ok',
  removed: 'removed',
  work_dir: 'work_dir',
}

/** gui.project.list 字段键（payload/result/event 合并去重）。 */
export const GuiProjectListKeys = {
  ok: 'ok',
  projects: 'projects',
}

/** gui.project.update 字段键（payload/result/event 合并去重）。 */
export const GuiProjectUpdateKeys = {
  label: 'label',
  ok: 'ok',
  order: 'order',
  pinned: 'pinned',
  show_archived: 'show_archived',
  work_dir: 'work_dir',
}

/** workspace-action 字段键（payload/result/event 合并去重）。 */
export const WorkspaceActionKeys = {
  archived: 'archived',
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  kind: 'kind',
  label: 'label',
  ok: 'ok',
  order: 'order',
  pinned: 'pinned',
  remove: 'remove',
  session_id: 'session_id',
  show_archived: 'show_archived',
  work_dir: 'work_dir',
}

/** gui.project.changed 字段键（payload/result/event 合并去重）。 */
export const GuiProjectChangedKeys = {
  order: 'order',
  projects: 'projects',
}

/** workspace-action-failed 字段键（payload/result/event 合并去重）。 */
export const WorkspaceActionFailedKeys = {
  code: 'code',
  instance_id: 'instance_id',
  message: 'message',
}

/** gui.scope.subscribe 字段键（payload/result/event 合并去重）。 */
export const GuiScopeSubscribeKeys = {
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
  task_id: 'task_id',
  tool_call_id: 'tool_call_id',
  turn_id: 'turn_id',
  work_dir: 'work_dir',
}

/** gui.scope.unsubscribe 字段键（payload/result/event 合并去重）。 */
export const GuiScopeUnsubscribeKeys = {
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
  task_id: 'task_id',
  tool_call_id: 'tool_call_id',
  turn_id: 'turn_id',
  work_dir: 'work_dir',
}

/** gui.recent.list 字段键（payload/result/event 合并去重）。 */
export const GuiRecentListKeys = {
  default_dir: 'default_dir',
  dirs: 'dirs',
}

/** gui.recent.remove 字段键（payload/result/event 合并去重）。 */
export const GuiRecentRemoveKeys = {
  ok: 'ok',
  path: 'path',
}

/** gui.console.open 字段键（payload/result/event 合并去重）。 */
export const GuiConsoleOpenKeys = {
  ok: 'ok',
  path: 'path',
  shell: 'shell',
}

/** gui.vcs.info 字段键（payload/result/event 合并去重）。 */
export const GuiVcsInfoKeys = {
  git: 'git',
  gitInstalled: 'gitInstalled',
  path: 'path',
  svn: 'svn',
}

/** gui.reveal 字段键（payload/result/event 合并去重）。 */
export const GuiRevealKeys = {
  ok: 'ok',
  path: 'path',
}

/** gui.open-with 字段键（payload/result/event 合并去重）。 */
export const GuiOpenWithKeys = {
  mode: 'mode',
  ok: 'ok',
  path: 'path',
}

/** gui.search 字段键（payload/result/event 合并去重）。 */
export const GuiSearchKeys = {
  query: 'query',
  results: 'results',
}

/** gui.capture 字段键（payload/result/event 合并去重）。 */
export const GuiCaptureKeys = {
  ok: 'ok',
  widget_id: 'widget_id',
}

/** gui.captured 字段键（payload/result/event 合并去重）。 */
export const GuiCapturedKeys = {
  b64: 'b64',
  status: 'status',
  widget_id: 'widget_id',
}

/** gui.upload 字段键（payload/result/event 合并去重）。 */
export const GuiUploadKeys = {
  data: 'data',
  dir: 'dir',
  kind: 'kind',
  name: 'name',
}

/** gui.window.resize 字段键（payload/result/event 合并去重）。 */
export const GuiWindowResizeKeys = {
  hit: 'hit',
}

/** gui.pick-executable 字段键（payload/result/event 合并去重）。 */
export const GuiPickExecutableKeys = {
  path: 'path',
}

/** gui.file.save 字段键（payload/result/event 合并去重）。 */
export const GuiFileSaveKeys = {
  content: 'content',
  mode: 'mode',
  name: 'name',
  path: 'path',
}

/** gui.toolchain.detect 字段键（payload/result/event 合并去重）。 */
export const GuiToolchainDetectKeys = {
  tools: 'tools',
}

/** gui.system.builtins 字段键（payload/result/event 合并去重）。 */
export const GuiSystemBuiltinsKeys = {
  mcpServers: 'mcpServers',
}

/** gui.prompt-optimise 字段键（payload/result/event 合并去重）。 */
export const GuiPromptOptimiseKeys = {
  ok: 'ok',
  prompt: 'prompt',
  started: 'started',
  title: 'title',
  useCase: 'useCase',
}

/** gui.zprompt-summarize 字段键（payload/result/event 合并去重）。 */
export const GuiZpromptSummarizeKeys = {
  content: 'content',
  kind: 'kind',
  ok: 'ok',
  started: 'started',
  title: 'title',
}

/** gui.prompt-vars 字段键（payload/result/event 合并去重）。 */
export const GuiPromptVarsKeys = {
  groups: 'groups',
}

/** optimize-token 字段键（payload/result/event 合并去重）。 */
export const OptimizeTokenKeys = {
  content: 'content',
}

/** optimize-done 字段键（payload/result/event 合并去重）。 */
export const OptimizeDoneKeys = {
  prompt: 'prompt',
}

/** optimize-error 字段键（payload/result/event 合并去重）。 */
export const OptimizeErrorKeys = {
  code: 'code',
  message: 'message',
  name: 'name',
  status: 'status',
}

/** zprompt-summarized 字段键（payload/result/event 合并去重）。 */
export const ZpromptSummarizedKeys = {
  content: 'content',
  error: 'error',
}

/** window-maximized-changed 字段键（payload/result/event 合并去重）。 */
export const WindowMaximizedChangedKeys = {
  instance_id: 'instance_id',
  maximized: 'maximized',
}

/** llm.test-connection 字段键（payload/result/event 合并去重）。 */
export const LlmTestConnectionKeys = {
  apiKey: 'apiKey',
  baseUrl: 'baseUrl',
  error: 'error',
  instance_id: 'instance_id',
  latency_ms: 'latency_ms',
  model: 'model',
  model_echo: 'model_echo',
  ok: 'ok',
  protocol: 'protocol',
}

/** config.suggest 字段键（payload/result/event 合并去重）。 */
export const ConfigSuggestKeys = {
  current: 'current',
  error: 'error',
  fields: 'fields',
  instance_id: 'instance_id',
  kind: 'kind',
  notes: 'notes',
  ok: 'ok',
  text: 'text',
}

/** form.fill 字段键（payload/result/event 合并去重）。 */
export const FormFillKeys = {
  complete: 'complete',
  context: 'context',
  error: 'error',
  errors: 'errors',
  form_fields: 'form_fields',
  form_key: 'form_key',
  instance_id: 'instance_id',
  limits: 'limits',
  locale: 'locale',
  message: 'message',
  messages: 'messages',
  missing: 'missing',
  mode: 'mode',
  ok: 'ok',
  patch: 'patch',
  rules: 'rules',
  title: 'title',
  values: 'values',
}

/** memory.flush 字段键（payload/result/event 合并去重）。 */
export const MemoryFlushKeys = {
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  ok: 'ok',
  queued: 'queued',
  reason: 'reason',
  session: 'session',
}

/** filesys.list 字段键（payload/result/event 合并去重）。 */
export const FilesysListKeys = {
  children: 'children',
  is_dir: 'is_dir',
  limit: 'limit',
  path: 'path',
  start: 'start',
  work_dir: 'work_dir',
}

/** filesys.content 字段键（payload/result/event 合并去重）。 */
export const FilesysContentKeys = {
  content: 'content',
  kind: 'kind',
  path: 'path',
  truncated: 'truncated',
  work_dir: 'work_dir',
}

/** filesys.create 字段键（payload/result/event 合并去重）。 */
export const FilesysCreateKeys = {
  content: 'content',
  dir: 'dir',
  name: 'name',
  ok: 'ok',
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.mkdir 字段键（payload/result/event 合并去重）。 */
export const FilesysMkdirKeys = {
  dir: 'dir',
  name: 'name',
  ok: 'ok',
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.remove 字段键（payload/result/event 合并去重）。 */
export const FilesysRemoveKeys = {
  ok: 'ok',
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.rename 字段键（payload/result/event 合并去重）。 */
export const FilesysRenameKeys = {
  new_name: 'new_name',
  ok: 'ok',
  overwrite: 'overwrite',
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.copy 字段键（payload/result/event 合并去重）。 */
export const FilesysCopyKeys = {
  dest_dir: 'dest_dir',
  new_name: 'new_name',
  ok: 'ok',
  overwrite: 'overwrite',
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.watch 字段键（payload/result/event 合并去重）。 */
export const FilesysWatchKeys = {
  path: 'path',
  recursive: 'recursive',
  work_dir: 'work_dir',
}

/** filesys.unwatch 字段键（payload/result/event 合并去重）。 */
export const FilesysUnwatchKeys = {
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.changed 字段键（payload/result/event 合并去重）。 */
export const FilesysChangedKeys = {
  children: 'children',
  instance_id: 'instance_id',
  operation: 'operation',
  path: 'path',
  work_dir: 'work_dir',
}

/** filesys.watch-error 字段键（payload/result/event 合并去重）。 */
export const FilesysWatchErrorKeys = {
  error: 'error',
  instance_id: 'instance_id',
  path: 'path',
  work_dir: 'work_dir',
}

/** data-user-config-list 字段键（payload/result/event 合并去重）。 */
export const DataUserConfigListKeys = {
  list: 'list',
}

/** data-user-config-load 字段键（payload/result/event 合并去重）。 */
export const DataUserConfigLoadKeys = {
  data: 'data',
}

/** data-user-config-save 字段键（payload/result/event 合并去重）。 */
export const DataUserConfigSaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-user-config-delete 字段键（payload/result/event 合并去重）。 */
export const DataUserConfigDeleteKeys = {
  id: 'id',
  key: 'key',
  ok: 'ok',
}

/** data-user-config-changed 字段键（payload/result/event 合并去重）。 */
export const DataUserConfigChangedKeys = {
  data: 'data',
}

/** data-user-config-refresh 字段键（payload/result/event 合并去重）。 */
export const DataUserConfigRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-prj-config-list 字段键（payload/result/event 合并去重）。 */
export const DataPrjConfigListKeys = {
  list: 'list',
}

/** data-prj-config-load 字段键（payload/result/event 合并去重）。 */
export const DataPrjConfigLoadKeys = {
  data: 'data',
  id: 'id',
}

/** data-prj-config-save 字段键（payload/result/event 合并去重）。 */
export const DataPrjConfigSaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-prj-config-delete 字段键（payload/result/event 合并去重）。 */
export const DataPrjConfigDeleteKeys = {
  id: 'id',
  ok: 'ok',
}

/** data-prj-config-refresh 字段键（payload/result/event 合并去重）。 */
export const DataPrjConfigRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-prj-security-list 字段键（payload/result/event 合并去重）。 */
export const DataPrjSecurityListKeys = {
  list: 'list',
}

/** data-prj-security-load 字段键（payload/result/event 合并去重）。 */
export const DataPrjSecurityLoadKeys = {
  data: 'data',
  id: 'id',
}

/** data-prj-security-save 字段键（payload/result/event 合并去重）。 */
export const DataPrjSecuritySaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-prj-security-delete 字段键（payload/result/event 合并去重）。 */
export const DataPrjSecurityDeleteKeys = {
  id: 'id',
  ok: 'ok',
}

/** data-prj-security-refresh 字段键（payload/result/event 合并去重）。 */
export const DataPrjSecurityRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-prompt-list 字段键（payload/result/event 合并去重）。 */
export const DataPromptListKeys = {
  list: 'list',
}

/** data-prompt-load 字段键（payload/result/event 合并去重）。 */
export const DataPromptLoadKeys = {
  data: 'data',
  id: 'id',
}

/** data-prompt-save 字段键（payload/result/event 合并去重）。 */
export const DataPromptSaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-prompt-delete 字段键（payload/result/event 合并去重）。 */
export const DataPromptDeleteKeys = {
  id: 'id',
  ok: 'ok',
}

/** data-prompt-refresh 字段键（payload/result/event 合并去重）。 */
export const DataPromptRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-scenario-list 字段键（payload/result/event 合并去重）。 */
export const DataScenarioListKeys = {
  list: 'list',
  ok: 'ok',
}

/** data-scenario-load 字段键（payload/result/event 合并去重）。 */
export const DataScenarioLoadKeys = {
  data: 'data',
  id: 'id',
  level: 'level',
  ok: 'ok',
}

/** data-scenario-save 字段键（payload/result/event 合并去重）。 */
export const DataScenarioSaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-scenario-delete 字段键（payload/result/event 合并去重）。 */
export const DataScenarioDeleteKeys = {
  id: 'id',
  level: 'level',
  ok: 'ok',
}

/** data-scenario-refresh 字段键（payload/result/event 合并去重）。 */
export const DataScenarioRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-mcp-list 字段键（payload/result/event 合并去重）。 */
export const DataMcpListKeys = {
  list: 'list',
}

/** data-mcp-load 字段键（payload/result/event 合并去重）。 */
export const DataMcpLoadKeys = {
  data: 'data',
  id: 'id',
  level: 'level',
  name: 'name',
}

/** data-mcp-save 字段键（payload/result/event 合并去重）。 */
export const DataMcpSaveKeys = {
  data: 'data',
  name: 'name',
  ok: 'ok',
  old_level: 'old_level',
  old_name: 'old_name',
}

/** data-mcp-delete 字段键（payload/result/event 合并去重）。 */
export const DataMcpDeleteKeys = {
  id: 'id',
  level: 'level',
  name: 'name',
  ok: 'ok',
}

/** data-mcp-refresh 字段键（payload/result/event 合并去重）。 */
export const DataMcpRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-memory-list 字段键（payload/result/event 合并去重）。 */
export const DataMemoryListKeys = {
  list: 'list',
}

/** data-memory-read 字段键（payload/result/event 合并去重）。 */
export const DataMemoryReadKeys = {
  category: 'category',
  data: 'data',
}

/** data-memory-save 字段键（payload/result/event 合并去重）。 */
export const DataMemorySaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-memory-delete 字段键（payload/result/event 合并去重）。 */
export const DataMemoryDeleteKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-memory-refresh 字段键（payload/result/event 合并去重）。 */
export const DataMemoryRefreshKeys = {
  data_dir: 'data_dir',
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
  work_dir: 'work_dir',
}

/** data-memory-extract-load 字段键（payload/result/event 合并去重）。 */
export const DataMemoryExtractLoadKeys = {
  category: 'category',
  list: 'list',
  session_id: 'session_id',
}

/** data-memory-extract-save 字段键（payload/result/event 合并去重）。 */
export const DataMemoryExtractSaveKeys = {
  data: 'data',
  id: 'id',
  ok: 'ok',
}

/** data-memory-extract-delete 字段键（payload/result/event 合并去重）。 */
export const DataMemoryExtractDeleteKeys = {
  data: 'data',
  ok: 'ok',
}

/** config-refresh 字段键（payload/result/event 合并去重）。 */
export const ConfigRefreshKeys = {
  id: 'id',
  instance_id: 'instance_id',
  list: 'list',
  op: 'op',
}

/** data-session-list 字段键（payload/result/event 合并去重）。 */
export const DataSessionListKeys = {
  filter: 'filter',
  include_archived: 'include_archived',
  list: 'list',
}

/** data-session-meta-set 字段键（payload/result/event 合并去重）。 */
export const DataSessionMetaSetKeys = {
  archived: 'archived',
  dialog_id: 'dialog_id',
  ok: 'ok',
  pinned: 'pinned',
  session_id: 'session_id',
}

/** data-session-meta-changed 字段键（payload/result/event 合并去重）。 */
export const DataSessionMetaChangedKeys = {
  archived: 'archived',
  dialog_id: 'dialog_id',
  pinned: 'pinned',
  session_id: 'session_id',
}

/** data-session-get 字段键（payload/result/event 合并去重）。 */
export const DataSessionGetKeys = {
  data: 'data',
  dialog_id: 'dialog_id',
  id: 'id',
}

/** data-session-history 字段键（payload/result/event 合并去重）。 */
export const DataSessionHistoryKeys = {
  before_turn_id: 'before_turn_id',
  dialog_id: 'dialog_id',
  messages: 'messages',
  session_id: 'session_id',
  target_bytes: 'target_bytes',
  target_messages: 'target_messages',
}

/** data-session-content 字段键（payload/result/event 合并去重）。 */
export const DataSessionContentKeys = {
  contents: 'contents',
  dialog_id: 'dialog_id',
  id: 'id',
  keys: 'keys',
  session_id: 'session_id',
}

/** data-session-latest 字段键（payload/result/event 合并去重）。 */
export const DataSessionLatestKeys = {
  dialog_id: 'dialog_id',
  session_id: 'session_id',
}

/** data-session-title 字段键（payload/result/event 合并去重）。 */
export const DataSessionTitleKeys = {
  dialog_id: 'dialog_id',
  id: 'id',
  ok: 'ok',
  title: 'title',
}

/** data-session-title-changed 字段键（payload/result/event 合并去重）。 */
export const DataSessionTitleChangedKeys = {
  dialog_id: 'dialog_id',
  session_id: 'session_id',
  title: 'title',
}

/** data-session-fork 字段键（payload/result/event 合并去重）。 */
export const DataSessionForkKeys = {
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  mode: 'mode',
  ok: 'ok',
  session_id: 'session_id',
  title: 'title',
}

/** data-session-delete 字段键（payload/result/event 合并去重）。 */
export const DataSessionDeleteKeys = {
  dialog_id: 'dialog_id',
  id: 'id',
  ok: 'ok',
}

/** data-session-active-set 字段键（payload/result/event 合并去重）。 */
export const DataSessionActiveSetKeys = {
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
}

/** data-session-active-get 字段键（payload/result/event 合并去重）。 */
export const DataSessionActiveGetKeys = {
  session_id: 'session_id',
}

/** data-session-ensure-session 字段键（payload/result/event 合并去重）。 */
export const DataSessionEnsureSessionKeys = {
  agent: 'agent',
  convergence: 'convergence',
  dialog_id: 'dialog_id',
  goal: 'goal',
  kind: 'kind',
  lifecycle: 'lifecycle',
  llm: 'llm',
  ok: 'ok',
  origin: 'origin',
  parent_session_id: 'parent_session_id',
  playbook: 'playbook',
  purpose: 'purpose',
  scenario_id: 'scenario_id',
  session_id: 'session_id',
  title: 'title',
}

/** data-session-ensure-turn 字段键（payload/result/event 合并去重）。 */
export const DataSessionEnsureTurnKeys = {
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
  turn_id: 'turn_id',
}

/** data-session-append-message 字段键（payload/result/event 合并去重）。 */
export const DataSessionAppendMessageKeys = {
  dialog_id: 'dialog_id',
  id: 'id',
  key: 'key',
  msg: 'msg',
  ok: 'ok',
  turn_id: 'turn_id',
}

/** data-session-set-summary 字段键（payload/result/event 合并去重）。 */
export const DataSessionSetSummaryKeys = {
  dialog_id: 'dialog_id',
  ok: 'ok',
  summary: 'summary',
  turn_id: 'turn_id',
}

/** data-session-complete-turn 字段键（payload/result/event 合并去重）。 */
export const DataSessionCompleteTurnKeys = {
  brief_tokens: 'brief_tokens',
  dialog_id: 'dialog_id',
  finish_reason: 'finish_reason',
  full_tokens: 'full_tokens',
  ok: 'ok',
  status: 'status',
  turn_id: 'turn_id',
}

/** data-session-cleanup-stale 字段键（payload/result/event 合并去重）。 */
export const DataSessionCleanupStaleKeys = {
  count: 'count',
  dialog_id: 'dialog_id',
  exclude_turn_ids: 'exclude_turn_ids',
  ok: 'ok',
  turn_id: 'turn_id',
}

/** data-inbox-append 字段键（payload/result/event 合并去重）。 */
export const DataInboxAppendKeys = {
  content: 'content',
  dialog_id: 'dialog_id',
  effort: 'effort',
  id: 'id',
  idempotency_key: 'idempotency_key',
  instance_id: 'instance_id',
  llm: 'llm',
  ok: 'ok',
  scenario_id: 'scenario_id',
  session: 'session',
  source: 'source',
  think: 'think',
  turn_id: 'turn_id',
  type: 'type',
}

/** data-inbox-list 字段键（payload/result/event 合并去重）。 */
export const DataInboxListKeys = {
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  items: 'items',
  ok: 'ok',
  session: 'session',
  status: 'status',
}

/** data-inbox-update 字段键（payload/result/event 合并去重）。 */
export const DataInboxUpdateKeys = {
  content: 'content',
  dialog_id: 'dialog_id',
  id: 'id',
  instance_id: 'instance_id',
  ok: 'ok',
  status: 'status',
  turn_id: 'turn_id',
  type: 'type',
}

/** data-inbox-commit 字段键（payload/result/event 合并去重）。 */
export const DataInboxCommitKeys = {
  brief: 'brief',
  dialog_id: 'dialog_id',
  id: 'id',
  inbox_id: 'inbox_id',
  instance_id: 'instance_id',
  msg: 'msg',
  ok: 'ok',
  session_id: 'session_id',
  tool_call_status: 'tool_call_status',
  turn_id: 'turn_id',
}

/** data-ask-pending 字段键（payload/result/event 合并去重）。 */
export const DataAskPendingKeys = {
  ask_id: 'ask_id',
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  items: 'items',
  ok: 'ok',
  pending_only: 'pending_only',
}

/** data-turn-event-append 字段键（payload/result/event 合并去重）。 */
export const DataTurnEventAppendKeys = {
  at: 'at',
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  ok: 'ok',
  payload: 'payload',
  seq: 'seq',
  session_id: 'session_id',
  turn_id: 'turn_id',
  type: 'type',
}

/** data-turn-event-cleanup 字段键（payload/result/event 合并去重）。 */
export const DataTurnEventCleanupKeys = {
  deleted: 'deleted',
  instance_id: 'instance_id',
  ok: 'ok',
  retention_days: 'retention_days',
}

/** data-session-load-messages 字段键（payload/result/event 合并去重）。 */
export const DataSessionLoadMessagesKeys = {
  dialog_id: 'dialog_id',
  messages: 'messages',
  turn_id: 'turn_id',
}

/** data-session-context 字段键（payload/result/event 合并去重）。 */
export const DataSessionContextKeys = {
  dialog_id: 'dialog_id',
  exclude_turn: 'exclude_turn',
  include_snapshot: 'include_snapshot',
  messages: 'messages',
  session_id: 'session_id',
  turn_tokens: 'turn_tokens',
}

/** data-session-group-participants-load 字段键（payload/result/event 合并去重）。 */
export const DataSessionGroupParticipantsLoadKeys = {
  list: 'list',
  session_id: 'session_id',
}

/** data-session-group-participants-save 字段键（payload/result/event 合并去重）。 */
export const DataSessionGroupParticipantsSaveKeys = {
  list: 'list',
  ok: 'ok',
  session_id: 'session_id',
}

/** data-session-group-round-targets-load 字段键（payload/result/event 合并去重）。 */
export const DataSessionGroupRoundTargetsLoadKeys = {
  list: 'list',
  round: 'round',
  session_id: 'session_id',
}

/** data-session-group-round-targets-save 字段键（payload/result/event 合并去重）。 */
export const DataSessionGroupRoundTargetsSaveKeys = {
  agents: 'agents',
  ok: 'ok',
  round: 'round',
  session_id: 'session_id',
}

/** data-snapshot-get 字段键（payload/result/event 合并去重）。 */
export const DataSnapshotGetKeys = {
  dialog_id: 'dialog_id',
  session_id: 'session_id',
  snapshot: 'snapshot',
}

/** data-snapshot-set 字段键（payload/result/event 合并去重）。 */
export const DataSnapshotSetKeys = {
  dialog_id: 'dialog_id',
  ok: 'ok',
  session_id: 'session_id',
  snapshot: 'snapshot',
}

/** data-knowledge-root 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeRootKeys = {
  kind: 'kind',
  root: 'root',
}

/** data-knowledge-list 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeListKeys = {
  dir: 'dir',
  dirs: 'dirs',
  files: 'files',
}

/** data-knowledge-read 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeReadKeys = {
  doc: 'doc',
  path: 'path',
  source: 'source',
}

/** data-knowledge-save 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeSaveKeys = {
  doc: 'doc',
  ok: 'ok',
  path: 'path',
}

/** data-knowledge-create 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeCreateKeys = {
  dir: 'dir',
  name: 'name',
  ok: 'ok',
  path: 'path',
  type: 'type',
}

/** data-knowledge-delete 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeDeleteKeys = {
  ok: 'ok',
  path: 'path',
}

/** data-knowledge-rename 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeRenameKeys = {
  new_name: 'new_name',
  ok: 'ok',
  path: 'path',
}

/** data-knowledge-mkdir 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeMkdirKeys = {
  name: 'name',
  ok: 'ok',
  parent: 'parent',
  path: 'path',
}

/** data-knowledge-rmdir 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeRmdirKeys = {
  ok: 'ok',
  path: 'path',
}

/** data-knowledge-rename-dir 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeRenameDirKeys = {
  new_name: 'new_name',
  ok: 'ok',
  path: 'path',
}

/** data-knowledge-import 字段键（payload/result/event 合并去重）。 */
export const DataKnowledgeImportKeys = {
  dir: 'dir',
  errors: 'errors',
  files: 'files',
  ok: 'ok',
  paths: 'paths',
}

/** data-tasktree-list 字段键（payload/result/event 合并去重）。 */
export const DataTasktreeListKeys = {
  dialog_id: 'dialog_id',
  include_closed: 'include_closed',
  mode: 'mode',
  nodes: 'nodes',
  top_session: 'top_session',
}

/** data-tasktree-tasks 字段键（payload/result/event 合并去重）。 */
export const DataTasktreeTasksKeys = {
  dialog_id: 'dialog_id',
  include_closed: 'include_closed',
  list: 'list',
  session_id: 'session_id',
  top_session: 'top_session',
}

/** data-tasktree-delete 字段键（payload/result/event 合并去重）。 */
export const DataTasktreeDeleteKeys = {
  dialog_id: 'dialog_id',
  node_id: 'node_id',
  ok: 'ok',
}

/** data-tasktree-upsert 字段键（payload/result/event 合并去重）。 */
export const DataTasktreeUpsertKeys = {
  args_digest: 'args_digest',
  closed: 'closed',
  content: 'content',
  created_at: 'created_at',
  deleted_at: 'deleted_at',
  dialog_id: 'dialog_id',
  done_at: 'done_at',
  exec_json: 'exec_json',
  finished_at: 'finished_at',
  instance_id: 'instance_id',
  kind: 'kind',
  ok: 'ok',
  parent_node_id: 'parent_node_id',
  result_digest: 'result_digest',
  session_id: 'session_id',
  shadow: 'shadow',
  started_at: 'started_at',
  state: 'state',
  status: 'status',
  task_id: 'task_id',
  title: 'title',
  tool_call_id: 'tool_call_id',
  top_session: 'top_session',
  work_dir: 'work_dir',
}

/** task-deleted 字段键（payload/result/event 合并去重）。 */
export const TaskDeletedKeys = {
  instance_id: 'instance_id',
  node_id: 'node_id',
}

/** instance-claim 字段键（payload/result/event 合并去重）。 */
export const InstanceClaimKeys = {
  data_dir: 'data_dir',
  instance_id: 'instance_id',
  user: 'user',
  work_dir: 'work_dir',
}

/** instance-register 字段键（payload/result/event 合并去重）。 */
export const InstanceRegisterKeys = {
  client_type: 'client_type',
  data_dir: 'data_dir',
  instance_id: 'instance_id',
  parent_instance: 'parent_instance',
  session_id: 'session_id',
  user: 'user',
  work_dir: 'work_dir',
}

/** instance-heartbeat 字段键（payload/result/event 合并去重）。 */
export const InstanceHeartbeatKeys = {
  instance_id: 'instance_id',
}

/** instance-exit 字段键（payload/result/event 合并去重）。 */
export const InstanceExitKeys = {
  instance_id: 'instance_id',
}

/** instance-bring-to-top 字段键（payload/result/event 合并去重）。 */
export const InstanceBringToTopKeys = {
  data_dir: 'data_dir',
}

/** workdir-opened 字段键（payload/result/event 合并去重）。 */
export const WorkdirOpenedKeys = {
  data_dir: 'data_dir',
  instance_id: 'instance_id',
  work_dir: 'work_dir',
}

/** workdir-closed 字段键（payload/result/event 合并去重）。 */
export const WorkdirClosedKeys = {
  data_dir: 'data_dir',
  instance_id: 'instance_id',
  work_dir: 'work_dir',
}

/** llm-start 字段键（payload/result/event 合并去重）。 */
export const LlmStartKeys = {
  accepted: 'accepted',
  continue: 'continue',
  effort: 'effort',
  llm: 'llm',
  scenario_id: 'scenario_id',
  session: 'session',
  think: 'think',
  turn: 'turn',
}

/** llm-send 字段键（payload/result/event 合并去重）。 */
export const LlmSendKeys = {
  content: 'content',
  session: 'session',
  tool_call_id: 'tool_call_id',
  turn: 'turn',
  type: 'type',
}

/** llm-inbox-add 字段键（payload/result/event 合并去重）。 */
export const LlmInboxAddKeys = {
  content: 'content',
  effort: 'effort',
  id: 'id',
  idempotency_key: 'idempotency_key',
  insert: 'insert',
  instance_id: 'instance_id',
  llm: 'llm',
  ok: 'ok',
  scenario_id: 'scenario_id',
  session: 'session',
  source: 'source',
  think: 'think',
  turn: 'turn',
  type: 'type',
}

/** llm-inbox-list 字段键（payload/result/event 合并去重）。 */
export const LlmInboxListKeys = {
  instance_id: 'instance_id',
  items: 'items',
  ok: 'ok',
  session: 'session',
  status: 'status',
}

/** llm-inbox-discard 字段键（payload/result/event 合并去重）。 */
export const LlmInboxDiscardKeys = {
  id: 'id',
  instance_id: 'instance_id',
  ok: 'ok',
}

/** llm-inbox-promote 字段键（payload/result/event 合并去重）。 */
export const LlmInboxPromoteKeys = {
  id: 'id',
  ids: 'ids',
  instance_id: 'instance_id',
  ok: 'ok',
  type: 'type',
}

/** llm-inbox-revert 字段键（payload/result/event 合并去重）。 */
export const LlmInboxRevertKeys = {
  id: 'id',
  instance_id: 'instance_id',
  ok: 'ok',
  type: 'type',
}

/** llm-cancel 字段键（payload/result/event 合并去重）。 */
export const LlmCancelKeys = {
  cancelled: 'cancelled',
  session: 'session',
  turn: 'turn',
}

/** llm-resume-status 字段键（payload/result/event 合并去重）。 */
export const LlmResumeStatusKeys = {
  data_dir: 'data_dir',
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  ok: 'ok',
  reason: 'reason',
  repaired: 'repaired',
  resumable: 'resumable',
  running: 'running',
  session: 'session',
  tool_count: 'tool_count',
  turn: 'turn',
  work_dir: 'work_dir',
}

/** llm-resume 字段键（payload/result/event 合并去重）。 */
export const LlmResumeKeys = {
  accepted: 'accepted',
  data_dir: 'data_dir',
  dialog_id: 'dialog_id',
  error: 'error',
  instance_id: 'instance_id',
  session: 'session',
  turn: 'turn',
  work_dir: 'work_dir',
}

/** ask-user-reply 字段键（payload/result/event 合并去重）。 */
export const AskUserReplyKeys = {
  answer: 'answer',
  ask_id: 'ask_id',
  custom: 'custom',
  dialog_id: 'dialog_id',
  owner_instance: 'owner_instance',
}

/** ask-resolve 字段键（payload/result/event 合并去重）。 */
export const AskResolveKeys = {
  ask_id: 'ask_id',
  ok: 'ok',
  reason: 'reason',
}

/** tool-retry 字段键（payload/result/event 合并去重）。 */
export const ToolRetryKeys = {
  instance_id: 'instance_id',
  ok: 'ok',
  session: 'session',
  task_id: 'task_id',
  tool_call_id: 'tool_call_id',
  turn: 'turn',
}

/** task-stop 字段键（payload/result/event 合并去重）。 */
export const TaskStopKeys = {
  cancelled: 'cancelled',
  cascade: 'cascade',
  task_id: 'task_id',
  tool_call_id: 'tool_call_id',
}

/** task-background 字段键（payload/result/event 合并去重）。 */
export const TaskBackgroundKeys = {
  task_id: 'task_id',
  tool_call_id: 'tool_call_id',
}

/** prompt-optimise 字段键（payload/result/event 合并去重）。 */
export const PromptOptimiseKeys = {
  ok: 'ok',
  prompt: 'prompt',
  title: 'title',
  useCase: 'useCase',
}

/** task-verify 字段键（payload/result/event 合并去重）。 */
export const TaskVerifyKeys = {
  cached_rows: 'cached_rows',
  diffs: 'diffs',
  error: 'error',
  include_closed: 'include_closed',
  instance_id: 'instance_id',
  match: 'match',
  only_in_authoritative: 'only_in_authoritative',
  only_in_layer: 'only_in_layer',
  rows: 'rows',
  top_session: 'top_session',
}

/** agent-wizard-probe 字段键（payload/result/event 合并去重）。 */
export const AgentWizardProbeKeys = {
  error: 'error',
  instance_id: 'instance_id',
  ok: 'ok',
  probe: 'probe',
}

/** agent-wizard-compose 字段键（payload/result/event 合并去重）。 */
export const AgentWizardComposeKeys = {
  agents: 'agents',
  choices: 'choices',
  description: 'description',
  error: 'error',
  instance_id: 'instance_id',
  mode: 'mode',
  ok: 'ok',
  probe: 'probe',
  team: 'team',
}

/** agent-wizard-generate 字段键（payload/result/event 合并去重）。 */
export const AgentWizardGenerateKeys = {
  agents: 'agents',
  config: 'config',
  config_saved: 'config_saved',
  description: 'description',
  error: 'error',
  errors: 'errors',
  git_initialized: 'git_initialized',
  init_git: 'init_git',
  instance_id: 'instance_id',
  memory: 'memory',
  memory_saved: 'memory_saved',
  ok: 'ok',
  project_spec: 'project_spec',
  scenario_id: 'scenario_id',
  scene_name: 'scene_name',
  spec_path: 'spec_path',
}

/** agent-wizard-skip 字段键（payload/result/event 合并去重）。 */
export const AgentWizardSkipKeys = {
  instance_id: 'instance_id',
  ok: 'ok',
}

/** llm-simple 字段键（payload/result/event 合并去重）。 */
export const LlmSimpleKeys = {
  instance_id: 'instance_id',
  llm: 'llm',
  prompt: 'prompt',
  system: 'system',
  text: 'text',
}

/** session-receive 字段键（payload/result/event 合并去重）。 */
export const SessionReceiveKeys = {
  data_dir: 'data_dir',
  instance_id: 'instance_id',
  payload: 'payload',
  session: 'session',
  turn: 'turn',
  type: 'type',
  work_dir: 'work_dir',
}

/** session-complete 字段键（payload/result/event 合并去重）。 */
export const SessionCompleteKeys = {
  code: 'code',
  data_dir: 'data_dir',
  dialog_id: 'dialog_id',
  finish_reason: 'finish_reason',
  instance_id: 'instance_id',
  message: 'message',
  parents: 'parents',
  retry_attempt: 'retry_attempt',
  retry_count: 'retry_count',
  retry_wait_ms: 'retry_wait_ms',
  retryable: 'retryable',
  session: 'session',
  status: 'status',
  text: 'text',
  turn: 'turn',
  work_dir: 'work_dir',
}

/** session-usage 字段键（payload/result/event 合并去重）。 */
export const SessionUsageKeys = {
  cached_tokens: 'cached_tokens',
  completion_tokens: 'completion_tokens',
  est_prompt_tokens: 'est_prompt_tokens',
  instance_id: 'instance_id',
  llm: 'llm',
  max_context_token: 'max_context_token',
  max_output_token: 'max_output_token',
  model: 'model',
  parents: 'parents',
  phase: 'phase',
  prompt_tokens: 'prompt_tokens',
  reasoning_tokens: 'reasoning_tokens',
  session: 'session',
  step: 'step',
  total_tokens: 'total_tokens',
  ts: 'ts',
  turn: 'turn',
}

/** session-retry 字段键（payload/result/event 合并去重）。 */
export const SessionRetryKeys = {
  instance_id: 'instance_id',
  retry_attempt: 'retry_attempt',
  retry_count: 'retry_count',
  retry_wait_ms: 'retry_wait_ms',
  retryable: 'retryable',
  session: 'session',
  turn: 'turn',
}

/** session-resume-progress 字段键（payload/result/event 合并去重）。 */
export const SessionResumeProgressKeys = {
  error: 'error',
  instance_id: 'instance_id',
  processed: 'processed',
  resume_phase: 'resume_phase',
  session: 'session',
  total: 'total',
  turn: 'turn',
}

/** session-interrupted 字段键（payload/result/event 合并去重）。 */
export const SessionInterruptedKeys = {
  auto_continue_delay_ms: 'auto_continue_delay_ms',
  code: 'code',
  instance_id: 'instance_id',
  message: 'message',
  retryable: 'retryable',
  session: 'session',
  turn: 'turn',
}

/** session-ask 字段键（payload/result/event 合并去重）。 */
export const SessionAskKeys = {
  answer: 'answer',
  answered: 'answered',
  ask_id: 'ask_id',
  context: 'context',
  custom: 'custom',
  dialog_id: 'dialog_id',
  expires_at: 'expires_at',
  instance_id: 'instance_id',
  multi: 'multi',
  options: 'options',
  owner_instance: 'owner_instance',
  question: 'question',
  recommended: 'recommended',
  session: 'session',
  session_title: 'session_title',
  turn: 'turn',
}

/** session-cost 字段键（payload/result/event 合并去重）。 */
export const SessionCostKeys = {
  cost: 'cost',
  instance_id: 'instance_id',
  model: 'model',
  parents: 'parents',
  provider: 'provider',
  session: 'session',
  step: 'step',
  ts: 'ts',
  turn: 'turn',
  usage: 'usage',
}

/** session-turn-start 字段键（payload/result/event 合并去重）。 */
export const SessionTurnStartKeys = {
  instance_id: 'instance_id',
  parents: 'parents',
  session: 'session',
  turn: 'turn',
}

/** session-inbox-changed 字段键（payload/result/event 合并去重）。 */
export const SessionInboxChangedKeys = {
  action: 'action',
  ids: 'ids',
  instance_id: 'instance_id',
  session: 'session',
}

/** session-new 字段键（payload/result/event 合并去重）。 */
export const SessionNewKeys = {
  dialog_id: 'dialog_id',
  instance_id: 'instance_id',
  parent_session_id: 'parent_session_id',
  session_id: 'session_id',
}

/** subchat-opened 字段键（payload/result/event 合并去重）。 */
export const SubchatOpenedKeys = {
  instance_id: 'instance_id',
  parent_session_id: 'parent_session_id',
  purpose: 'purpose',
  session_id: 'session_id',
  title: 'title',
}

/** session-running-list 字段键（payload/result/event 合并去重）。 */
export const SessionRunningListKeys = {
  list: 'list',
}

/** subchat-list 字段键（payload/result/event 合并去重）。 */
export const SubchatListKeys = {
  list: 'list',
  parent_id: 'parent_id',
}

/** subchat-finish 字段键（payload/result/event 合并去重）。 */
export const SubchatFinishKeys = {
  ok: 'ok',
  session_id: 'session_id',
}

/** subchat-continue 字段键（payload/result/event 合并去重）。 */
export const SubchatContinueKeys = {
  ok: 'ok',
  session_id: 'session_id',
}

/** subchat-state 字段键（payload/result/event 合并去重）。 */
export const SubchatStateKeys = {
  instance_id: 'instance_id',
  lifecycle: 'lifecycle',
  parent_session_id: 'parent_session_id',
  session_id: 'session_id',
}

/** subchat-participant-state 字段键（payload/result/event 合并去重）。 */
export const SubchatParticipantStateKeys = {
  agent: 'agent',
  instance_id: 'instance_id',
  parent_session_id: 'parent_session_id',
  session_id: 'session_id',
  state: 'state',
}

/** task-started 字段键（payload/result/event 合并去重）。 */
export const TaskStartedKeys = {
  args: 'args',
  kind: 'kind',
  session: 'session',
  state: 'state',
  task_id: 'task_id',
  tool: 'tool',
  turn: 'turn',
  work_dir: 'work_dir',
}

/** task-updated 字段键（payload/result/event 合并去重）。 */
export const TaskUpdatedKeys = {
  args: 'args',
  kind: 'kind',
  session: 'session',
  state: 'state',
  task_id: 'task_id',
  tool: 'tool',
  turn: 'turn',
  work_dir: 'work_dir',
}

/** task-done 字段键（payload/result/event 合并去重）。 */
export const TaskDoneKeys = {
  args: 'args',
  kind: 'kind',
  session: 'session',
  state: 'state',
  task_id: 'task_id',
  tool: 'tool',
  turn: 'turn',
  work_dir: 'work_dir',
}

/** server-starting 字段键（payload/result/event 合并去重）。 */
export const ServerStartingKeys = {
  started_at: 'started_at',
}

/** prompt-optimised 字段键（payload/result/event 合并去重）。 */
export const PromptOptimisedKeys = {
  content: 'content',
  error: 'error',
  instance_id: 'instance_id',
  type: 'type',
}

/** tool-notify 字段键（payload/result/event 合并去重）。 */
export const ToolNotifyKeys = {
  instance_id: 'instance_id',
  kind: 'kind',
  message: 'message',
  message_id: 'message_id',
  notice: 'notice',
  plugin: 'plugin',
  reason: 'reason',
  session_id: 'session_id',
  task_id: 'task_id',
  turn_id: 'turn_id',
}

/** mcp-tools-list 字段键（payload/result/event 合并去重）。 */
export const McpToolsListKeys = {
  cursor: 'cursor',
  resultType: 'resultType',
  tools: 'tools',
  ttlMs: 'ttlMs',
}

/** mcp-tools-call 字段键（payload/result/event 合并去重）。 */
export const McpToolsCallKeys = {
  arguments: 'arguments',
  content: 'content',
  isError: 'isError',
  name: 'name',
  resultType: 'resultType',
  structuredContent: 'structuredContent',
}

/** mcp-tools-register 字段键（payload/result/event 合并去重）。 */
export const McpToolsRegisterKeys = {
  async: 'async',
  async_threshold: 'async_threshold',
  category: 'category',
  description: 'description',
  handler_subject: 'handler_subject',
  hot: 'hot',
  kind: 'kind',
  name: 'name',
  owner: 'owner',
  pre_hook_subject: 'pre_hook_subject',
  registered: 'registered',
  schema: 'schema',
  scope: 'scope',
  timeout: 'timeout',
}

/** mcp-tools-unregister 字段键（payload/result/event 合并去重）。 */
export const McpToolsUnregisterKeys = {
  kind: 'kind',
  name: 'name',
  scope: 'scope',
  unregistered: 'unregistered',
}

/** mcp-prompts-list 字段键（payload/result/event 合并去重）。 */
export const McpPromptsListKeys = {
  prompts: 'prompts',
}

/** mcp-prompts-get 字段键（payload/result/event 合并去重）。 */
export const McpPromptsGetKeys = {
  arguments: 'arguments',
  content: 'content',
  description: 'description',
  name: 'name',
  type: 'type',
}

/** mcp-prompts-register 字段键（payload/result/event 合并去重）。 */
export const McpPromptsRegisterKeys = {
  arguments: 'arguments',
  asset_kind: 'asset_kind',
  content: 'content',
  description: 'description',
  kind: 'kind',
  name: 'name',
  path: 'path',
  registered: 'registered',
  scope: 'scope',
}

/** mcp-prompts-unregister 字段键（payload/result/event 合并去重）。 */
export const McpPromptsUnregisterKeys = {
  asset_kind: 'asset_kind',
  kind: 'kind',
  name: 'name',
  scope: 'scope',
  unregistered: 'unregistered',
}

/** mcp-resources-list 字段键（payload/result/event 合并去重）。 */
export const McpResourcesListKeys = {
  resources: 'resources',
}

/** mcp-resources-read 字段键（payload/result/event 合并去重）。 */
export const McpResourcesReadKeys = {
  resource: 'resource',
  uri: 'uri',
}

/** mcp-resources-register 字段键（payload/result/event 合并去重）。 */
export const McpResourcesRegisterKeys = {
  content: 'content',
  description: 'description',
  kind: 'kind',
  mimetype: 'mimetype',
  name: 'name',
  path: 'path',
  registered: 'registered',
  scope: 'scope',
  uri: 'uri',
}

/** mcp-resources-unregister 字段键（payload/result/event 合并去重）。 */
export const McpResourcesUnregisterKeys = {
  kind: 'kind',
  name: 'name',
  scope: 'scope',
  unregistered: 'unregistered',
}

/** mcp-servers-list 字段键（payload/result/event 合并去重）。 */
export const McpServersListKeys = {
  server: 'server',
  servers: 'servers',
}

/** mcp-servers-get 字段键（payload/result/event 合并去重）。 */
export const McpServersGetKeys = {
  server: 'server',
}

/** mcp-servers-register 字段键（payload/result/event 合并去重）。 */
export const McpServersRegisterKeys = {
  mcp_server: 'mcp_server',
  name: 'name',
  namespace: 'namespace',
  origin: 'origin',
  registered: 'registered',
  scope: 'scope',
  transport: 'transport',
  url: 'url',
}

/** mcp-servers-unregister 字段键（payload/result/event 合并去重）。 */
export const McpServersUnregisterKeys = {
  name: 'name',
  scope: 'scope',
  unregistered: 'unregistered',
}

/** mcp-gateway-check 字段键（payload/result/event 合并去重）。 */
export const McpGatewayCheckKeys = {
  ok: 'ok',
  servers: 'servers',
  tools: 'tools',
}

/** mcp-gateway-reload 字段键（payload/result/event 合并去重）。 */
export const McpGatewayReloadKeys = {
  refreshed: 'refreshed',
  reloaded: 'reloaded',
  removed_tools: 'removed_tools',
}

/** mcp-tasks-report 字段键（payload/result/event 合并去重）。 */
export const McpTasksReportKeys = {
  content: 'content',
  instance_id: 'instance_id',
  isError: 'isError',
  parent: 'parent',
  resultType: 'resultType',
  result_summary: 'result_summary',
  session: 'session',
  state: 'state',
  structuredContent: 'structuredContent',
  task_id: 'task_id',
  tool: 'tool',
  tool_call_id: 'tool_call_id',
  top_session: 'top_session',
  turn: 'turn',
}

/** mcp-tools-timeout 字段键（payload/result/event 合并去重）。 */
export const McpToolsTimeoutKeys = {
  blocking: 'blocking',
  instance_id: 'instance_id',
  mode: 'mode',
  options: 'options',
  reason: 'reason',
  task_id: 'task_id',
  timeout_s: 'timeout_s',
  tool: 'tool',
  tool_call_id: 'tool_call_id',
}

/** mcp-tools-progress 字段键（payload/result/event 合并去重）。 */
export const McpToolsProgressKeys = {
  instance_id: 'instance_id',
  progress: 'progress',
  tool_call_id: 'tool_call_id',
  total: 'total',
}

/** mcp-gateway-changed 字段键（payload/result/event 合并去重）。 */
export const McpGatewayChangedKeys = {
  instance_id: 'instance_id',
  kind: 'kind',
  name: 'name',
  status: 'status',
}

/** history-pre-tool-hook 字段键（payload/result/event 合并去重）。 */
export const HistoryPreToolHookKeys = {
  context: 'context',
  tool: 'tool',
  touch_files: 'touch_files',
}

/** plugin-list 字段键（payload/result/event 合并去重）。 */
export const PluginListKeys = {
  plugins: 'plugins',
}

/** plugin-refresh 字段键（payload/result/event 合并去重）。 */
export const PluginRefreshKeys = {
  plugins: 'plugins',
}

/** plugin-set-enabled 字段键（payload/result/event 合并去重）。 */
export const PluginSetEnabledKeys = {
  enabled: 'enabled',
  id: 'id',
  ok: 'ok',
}

/** plugin-config-get 字段键（payload/result/event 合并去重）。 */
export const PluginConfigGetKeys = {
  fields: 'fields',
  id: 'id',
  values: 'values',
}

/** plugin-config-set 字段键（payload/result/event 合并去重）。 */
export const PluginConfigSetKeys = {
  id: 'id',
  ok: 'ok',
  values: 'values',
}

/** plugin-command 字段键（payload/result/event 合并去重）。 */
export const PluginCommandKeys = {
  id: 'id',
  name: 'name',
  ok: 'ok',
  params: 'params',
  result: 'result',
}

/** plugin-call 字段键（payload/result/event 合并去重）。 */
export const PluginCallKeys = {
  id: 'id',
  method: 'method',
  params: 'params',
}

/** plugin-registered 字段键（payload/result/event 合并去重）。 */
export const PluginRegisteredKeys = {
  plugin: 'plugin',
}

/** plugin-unregistered 字段键（payload/result/event 合并去重）。 */
export const PluginUnregisteredKeys = {
  id: 'id',
}

/** plugin-status 字段键（payload/result/event 合并去重）。 */
export const PluginStatusKeys = {
  detail: 'detail',
  id: 'id',
  status: 'status',
}

/** plugin-config-changed 字段键（payload/result/event 合并去重）。 */
export const PluginConfigChangedKeys = {
  id: 'id',
  keys: 'keys',
}

/** plugin-event 字段键（payload/result/event 合并去重）。 */
export const PluginEventKeys = {
  id: 'id',
  instance_id: 'instance_id',
  payload: 'payload',
  topic: 'topic',
}

/** vfts.dict.get 字段键（payload/result/event 合并去重）。 */
export const VftsDictGetKeys = {
  base_dicts: 'base_dicts',
  dict_dir: 'dict_dir',
  error: 'error',
  instance_id: 'instance_id',
  ok: 'ok',
  user_dict: 'user_dict',
  user_dict_path: 'user_dict_path',
  word_count: 'word_count',
}

/** vfts.dict.set 字段键（payload/result/event 合并去重）。 */
export const VftsDictSetKeys = {
  error: 'error',
  instance_id: 'instance_id',
  ok: 'ok',
  user_dict: 'user_dict',
  word_count: 'word_count',
}

/** vfts.reindex 字段键（payload/result/event 合并去重）。 */
export const VftsReindexKeys = {
  instance_id: 'instance_id',
  ok: 'ok',
  started: 'started',
}

/** vfts.session.query 字段键（payload/result/event 合并去重）。 */
export const VftsSessionQueryKeys = {
  error: 'error',
  instance_id: 'instance_id',
  limit: 'limit',
  ok: 'ok',
  query: 'query',
  reason: 'reason',
  results: 'results',
  session_id: 'session_id',
}

/** vfts.session.reindex 字段键（payload/result/event 合并去重）。 */
export const VftsSessionReindexKeys = {
  instance_id: 'instance_id',
  ok: 'ok',
  started: 'started',
}

/** project-config-open 字段键（payload/result/event 合并去重）。 */
export const ProjectConfigOpenKeys = {
  tab: 'tab',
}

/** preview-tab-open 字段键（payload/result/event 合并去重）。 */
export const PreviewTabOpenKeys = {
  dialog_id: 'dialog_id',
  kind: 'kind',
  llm: 'llm',
  session_id: 'session_id',
  tab: 'tab',
  title: 'title',
  top_session_id: 'top_session_id',
}

/** layout-tab-activate 字段键（payload/result/event 合并去重）。 */
export const LayoutTabActivateKeys = {
  index: 'index',
  instance_key: 'instance_key',
  layout_id: 'layout_id',
  leaf_id: 'leaf_id',
  ok: 'ok',
  tab_id: 'tab_id',
  tab_key: 'tab_key',
  view_key: 'view_key',
}

/** layout-tab-open 字段键（payload/result/event 合并去重）。 */
export const LayoutTabOpenKeys = {
  instance_key: 'instance_key',
  label: 'label',
  layout_id: 'layout_id',
  ok: 'ok',
  target_leaf_id: 'target_leaf_id',
  view_key: 'view_key',
}

/** layout-tab-close 字段键（payload/result/event 合并去重）。 */
export const LayoutTabCloseKeys = {
  leaf_id: 'leaf_id',
  mode: 'mode',
  ok: 'ok',
  tab_id: 'tab_id',
  tab_key: 'tab_key',
}

/** layout-area-visible 字段键（payload/result/event 合并去重）。 */
export const LayoutAreaVisibleKeys = {
  node_id: 'node_id',
  ok: 'ok',
  view_key: 'view_key',
  visible: 'visible',
}

/** layout-drawer 字段键（payload/result/event 合并去重）。 */
export const LayoutDrawerKeys = {
  action: 'action',
  drawer_id: 'drawer_id',
  ok: 'ok',
}

/** layout-menu-open 字段键（payload/result/event 合并去重）。 */
export const LayoutMenuOpenKeys = {
  bar_key: 'bar_key',
  item_id: 'item_id',
  ok: 'ok',
}

/** layout-command 字段键（payload/result/event 合并去重）。 */
export const LayoutCommandKeys = {
  drawer_id: 'drawer_id',
  instance_key: 'instance_key',
  layout_id: 'layout_id',
  node_id: 'node_id',
  ok: 'ok',
  payload: 'payload',
  target_leaf_id: 'target_leaf_id',
  topic: 'topic',
  type: 'type',
  view_key: 'view_key',
}

/** layout-state 字段键（payload/result/event 合并去重）。 */
export const LayoutStateKeys = {
  drawer_id: 'drawer_id',
  instance_key: 'instance_key',
  kind: 'kind',
  layout_id: 'layout_id',
  leaf_id: 'leaf_id',
  node_id: 'node_id',
  open: 'open',
  tab_id: 'tab_id',
  tab_key: 'tab_key',
  view_key: 'view_key',
  visible: 'visible',
}
