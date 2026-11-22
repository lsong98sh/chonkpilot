import { dataClient } from '../utils/dataClient'
import mq from '@ckfw/utils/mq.js'
import { selectDir } from '../utils/guiAsync'
import { resolvePublishError } from '../utils/publishError.js'
import { i18n } from '../plugins/i18n'
import { EventNames } from '../events/event-names'
import {
  FieldKeys, MsgTopics,
  DataPrjConfigListKeys, DataPrjConfigLoadKeys,
  DataUserConfigLoadKeys, DataUserConfigListKeys,
  DataPromptLoadKeys, DataMcpListKeys, DataPrjSecurityListKeys,
  GuiSystemBuiltinsKeys, GuiToolchainDetectKeys, GuiPickExecutableKeys, GuiPromptVarsKeys,
} from '../events/msgkeys.js'

// 配置 CRUD 走 data-<domain> 消息面（20-gui）：
//   - user-config → data-user-config-{load,save}
//   - prj-config  → data-prj-config-{list,save}
//   - prj-security→ data-prj-security-{list,save}
//   - prompt      → data-prompt-{load,save}
// 返回结构保持旧 /call 契约（{config}/{entries}/{value}），组件消费字段不变。
// 目录/最近项目等桌面能力走 gui.* 本地面（61-消息一览 §1）。

// gui.* 消息辅助：publish + await 收集回复（与 data-* 同模式）。
// E-25：统一 30s 超时（对齐 fileRequest/guiReq 口径），后端卡死时不永久挂起。
function guiReq(action, body = {}) {
  const topic = 'gui.' + action
  return mq.emit(topic, body, { timeout: 30000 }).then((env) => {
    const backend = env && env.backend
    if (!backend) throw new Error(topic + ': backend unreachable')
    const p = backend.result && typeof backend.result === 'object' ? backend.result : {}
    const emsg = resolvePublishError(backend) || (backend.errors && backend.errors[0]) || (p && p.error) || ''
    if (!backend.ok || emsg || p.ok === false) {
      const e = new Error(emsg || (topic + ' failed'))
      e.action = action
      throw e
    }
    return p
  })
}

// prj-config（项目配置 key-value 表）
export async function getAllConfig() {
  const reply = await dataClient.list('prj-config')
  const list = reply[DataPrjConfigListKeys.list]
  const cfg = list !== undefined ? list : reply
  return { config: cfg || {} }
}

export function setConfig(key, value) {
  return dataClient.save('prj-config', { key, value })
}

// 批量写多个 prj-config 键：一次请求 = 1 条 `data-prj-config-save`（报文 `data.entries` =
// `{key: value}`）→ 后端一次写入并**只广播 1 条** `data-prj-config-refresh`（载荷带 `ids`
// 全组键；61-消息一览 §3.1）。单键 `setConfig` 保留（既有调用方不受影响）。
export function setConfigs(entries) {
  return dataClient.save('prj-config', { entries })
}

// 读取单个 prj-config key（load 按 key 返回 {data:{value}}；缺失返回空串）
export async function getConfigValue(key) {
  try {
    const reply = await dataClient.load('prj-config', key)
    const data = reply && reply[DataPrjConfigLoadKeys.data] !== undefined ? reply[DataPrjConfigLoadKeys.data] : reply
    if (data && typeof data === 'object' && data.value !== undefined) return data.value
    return data === undefined ? '' : data
  } catch (_) {
    return ''
  }
}

// 删除单个 prj-config key（= 重置继承/恢复上级）
export function deleteConfig(key) {
  return dataClient.remove('prj-config', key)
}

export function getRecentDirs() {
  return guiReq('recent.list', {})
}

// 从「最近项目」记录中移除一条（gui.recent.remove，61-消息一览 §1）：**仅删该条记录**，
// 不删除 / 不移动对应项目目录及其 .chonkpilot 数据资产；记录不存在 → 幂等成功。
export function removeRecentDir(path) {
  return guiReq('recent.remove', { path })
}

export function saveRecentDir() {
  // Recent manager auto-records on startup; no-op needed
  return Promise.resolve()
}

export function openDir(path) {
  return guiReq('dir.open', { path })
}

// 探测工作目录 VCS（gui.vcs.info）→ {git, svn, gitInstalled}
// git = work-dir 为 git 仓库；gitInstalled = 系统可执行 git（文件历史双门槛）
export function getVCSInfo() {
  return guiReq('vcs.info', {})
}

// 目录选择（两段式，🆕 2026-10-09）：gui.select-dir{widget_id} → gui.selected-dir 事件。
// widget_id = 发起控件标识（防二次点击 + 结果关联）。返回 {path}（取消 = {path:''}）；失败 reject。
export function openDirDialog(widgetId = 'dir') {
  return selectDir(widgetId)
}

// user-config（用户配置整体对象，usr config 表）
export async function getUserConfig() {
  const reply = await dataClient.load('user-config')
  // data-user-config-load 结果 = {data}（61 §3.1）；旧 /call 的 {config} 形态不存在（无兼容兜底）。
  const data = reply[DataUserConfigLoadKeys.data] !== undefined ? reply[DataUserConfigLoadKeys.data] : reply
  return { config: data || {} }
}

export function saveUserConfig(data) {
  return dataClient.save('user-config', data)
}

// 删除用户级单个标量 key（继承控件「重置继承」→ 回落系统/上级）
export function resetUserKey(key) {
  return dataClient.remove('user-config', key)
}

// usr 主库视图（批 3 · ⑯ 导出/备份数据源）：走 data-user-config-list ——
// list 返回 **usr 主库视图**（不含 prj/prjusr 项目层覆盖，见 61-消息一览 §3.1 语义要点；
// load 才是合并后有效值），导出/备份要的就是「这份 usr 配置本体」。
// 注（I-127）：元素另带 `explicit`（用户显式写入的键清单）→ 导出「保真」只写显式键
// （见 `utils/configIO.js` explicitConfigKeys），不把视图内补的系统默认固化成用户配置。
export async function getUserConfigMain() {
  const reply = await dataClient.list('user-config')
  const list = reply[DataUserConfigListKeys.list] !== undefined ? reply[DataUserConfigListKeys.list] : reply
  const first = Array.isArray(list) ? list[0] : list
  return first && typeof first === 'object' ? { ...first } : {}
}

// 清空整份 usr 全局配置（恢复出厂）：data-user-config-delete 不带 key（persist 无 key 分支
// = 清标量 + 自由键 + llms/mcps 集合 + legacy 整块；未知键分支不受影响）。
export function clearUserConfig() {
  return dataClient.remove('user-config')
}

// 配置快照落盘（gui.file.save，61-消息一览 §1）：payload {name, content, mode?}
//   mode 缺省 → 系统「另存为」对话框（GUI）→ {path}（取消 = ""）；mode='backup' → 直接落
//   **prjusr 数据根** backup/（`~/.chonkpilot/data/<prj-id>/backup/<name>`；个人数据不进项目目录，
//   24 §3.2 MW-8；未注入 prjusr 根时回落 `<workDir>/.chonkpilot/backup/`）——导入 / 恢复出厂前
//   自动备份。宿主不可用（browser 形态）→ 抛错，调用方降级为浏览器下载。
export function saveConfigFile(name, content, mode) {
  const body = { name, content }
  if (mode) body.mode = mode
  return guiReq('file.save', body)
}

// mcp（MCP server 四级文件化配置，2026-10-01）：`<级别>/capability/mcps/<名>.json`
//   - list：四级合并**生效**视图（同名最具体级优先、整条覆盖；每项带 level）。
//   - save：按 server.level 落对应级文件（改名/移级 → 传 old_name/old_level 先删旧文件）。
//   - delete：按名删（level 空 = 删最具体级副本，与列表所示一致）。
// 变更广播 data-mcp-refresh 由后端在 save/delete 后发出（前端 onDataRefresh('mcp', …) 刷新）。
export async function listMcpServers() {
  const reply = await dataClient.list('mcp')
  const list = reply[DataMcpListKeys.list] !== undefined ? reply[DataMcpListKeys.list] : reply
  return Array.isArray(list) ? list : []
}

export function saveMcpServer(server, oldName, oldLevel) {
  const data = { ...server }
  if (oldName) data[FieldKeys.old_name] = oldName
  if (oldLevel) data[FieldKeys.old_level] = oldLevel
  return dataClient.save('mcp', data)
}

export function deleteMcpServer(name) {
  return dataClient.remove('mcp', name)
}

// 探测工具链（gui.toolchain.detect）→ {tools:[{id,name,path,version}]}（系统级候选，不落库）
export async function detectToolchains() {
  const res = await guiReq('toolchain.detect', {})
  return Array.isArray(res[GuiToolchainDetectKeys.tools]) ? res[GuiToolchainDetectKeys.tools] : []
}

// 系统级只读内置项（gui.system.builtins；OEM/发布资源）→ {mcpServers}
// 系统级 MCP 定义（exe 同目录 config.json 的 mcpServers 段）：仅展示，禁止编辑/删除；
// 与四级文件化 MCP 配置无关（那是 data-mcp-* 面）。
export async function getSystemBuiltins() {
  const res = await guiReq('system.builtins', {})
  return {
    mcpServers: Array.isArray(res[GuiSystemBuiltinsKeys.mcpServers]) ? res[GuiSystemBuiltinsKeys.mcpServers] : [],
  }
}

// 选择可执行文件（gui.pick-executable）→ {path}（取消返回空串）
export async function pickExecutable() {
  const res = await guiReq('pick-executable', {})
  return res[GuiPickExecutableKeys.path] || ''
}

// 提示词变量目录（gui.prompt-vars，OP-12）→ {groups:[{id,label,items:[{key,desc,dslOnly}]}]}
// 单源 = 后端常量（src/lib/gui/bridge/promptvars.go）；只读、无副作用。供统一「变量插入」组件渲染。
export async function getPromptVariables() {
  const res = await guiReq('prompt-vars', {})
  return Array.isArray(res[GuiPromptVarsKeys.groups]) ? res[GuiPromptVarsKeys.groups] : []
}

// prj-security（项目可写白名单条目）
// 契约（对齐 persist，见 14-安全域 §2.3）：**一条目录 = 一个 persist key**
// （prj config 表 `security-<key>`），value = JSON 字符串 `{"dir"}`（只写白名单；2026-11-03 C1 起
// 不再有 `writable` 字段，旧值 `{dir,writable}` 读取时忽略该键）；
// list 返回平铺 map（key 已剥 `security-` 前缀）→ 此处还原为条目数组（条目保序依赖 map 键序）。
// key = 前端生成的不透明稳定 id：改目录只更新 value，key 不变（无孤儿键）。

// genSecurityKey 生成条目稳定键（base36 时间戳 + 随机后缀；同毫秒并发亦不撞，且键序 ≈ 创建序）。
function genSecurityKey() {
  return 'dir-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 8)
}

// parseSecurityEntry 把 map 的 (key, value) 还原为条目：value = `{"dir"}` JSON（兼容旧
// `{dir,writable}`，`writable` 忽略）；旧形态 value 为标量且 key 即目录（历史写法，兼容读回）。
function parseSecurityEntry(key, value) {
  let obj = null
  if (typeof value === 'string') {
    try {
      const p = JSON.parse(value)
      if (p && typeof p === 'object') obj = p
    } catch (_) { /* 非 JSON → 旧形态 */ }
  } else if (value && typeof value === 'object') {
    obj = value
  }
  if (obj) {
    return { _key: key, dir: typeof obj.dir === 'string' ? obj.dir : '' }
  }
  return { _key: key, dir: key }
}

export async function getProjectSecurity() {
  const reply = await dataClient.list('prj-security')
  const list = reply[DataPrjSecurityListKeys.list] !== undefined ? reply[DataPrjSecurityListKeys.list] : reply
  if (Array.isArray(list)) return { entries: list } // 兼容数组载荷
  const entries = []
  if (list && typeof list === 'object') {
    for (const [key, value] of Object.entries(list)) entries.push(parseSecurityEntry(key, value))
  }
  return { entries }
}

// saveProjectSecurity 逐条 upsert（`{data:{key, value}}`）+ 删除已移除条目（removedKeys）；
// 条目 _key 缺失时现场生成（新行首次落库）。返回后调用方可清空 removedKeys。
export async function saveProjectSecurity(entries, removedKeys = []) {
  const tasks = []
  for (const it of entries || []) {
    if (!it._key) it._key = genSecurityKey()
    const value = JSON.stringify({ dir: it.dir || '' })
    tasks.push(dataClient.save('prj-security', { key: it._key, value }))
  }
  for (const k of removedKeys) {
    if (k) tasks.push(dataClient.remove('prj-security', k))
  }
  await Promise.all(tasks)
}

// prompt（提示词，prj config 表；load 以 key 为 id，save 带 {key, value}）
export async function getPrompt(key) {
  const reply = await dataClient.load('prompt', key)
  const data = reply[DataPromptLoadKeys.data] !== undefined ? reply[DataPromptLoadKeys.data] : reply
  return { value: data && typeof data === 'object' && data.value !== undefined ? data.value : data }
}

export function setPrompt(key, value) {
  return dataClient.save('prompt', { key, value })
}

/**
 * AI 智能填充（AICFG-1）— 经点分相对主题 `config.suggest`（MsgTopics.configSuggest）触发：
 * 自然语言描述 → 后端 LLM 产出**结构化字段建议**（一次性应答，非流式）。
 *   - kind ∈ 'llm' | 'mcp' | 'tool'（目标表单种类；决定白名单与指令）；
 *   - text = 用户自然语言；current = 当前表单值（可选，供增量补全）；
 *   - 返回 { fields, notes }（fields 只含该 kind 白名单字段，**apiKey 绝不代填**）；
 *   - 失败 reject（Error.message = 后端 error.message；Error.kind = error.kind 供调用方分流）。
 * 只回填前端**待保存态**（调用方负责），落库仍走既有【保存】——本函数不写任何配置。
 * 后端一次性生成最多 60s（llmOnceSpec），前端超时给足裕量（>60s），避免误判超时。
 */
export function suggestConfig(kind, text, current) {
  const body = { kind, text }
  if (current && Object.keys(current).length) body.current = current
  return mq.emit(MsgTopics.configSuggest, body, { timeout: 90000 }).then((env) => {
    const backend = env && env.backend
    const result = backend && backend.result
    if (!result) throw new Error(MsgTopics.configSuggest + ': backend unreachable')
    if (!result.ok) {
      const e = new Error((result.error && result.error.message) || (MsgTopics.configSuggest + ' failed'))
      e.kind = result.error && result.error.kind
      throw e
    }
    return { fields: result.fields || {}, notes: result.notes || '' }
  })
}

/**
 * 表单智能填写（AIFORM-1）— 经点分相对主题 `form.fill`（MsgTopics.formFill）触发：
 *   多轮对话 → 后端唯一进程内工具 patch_formdata 提议 patch → 只回填前端待保存态。
 *   - payload: { form_key, mode, title, locale, form_fields[], rules?, values?, context?, messages?, limits? }
 *   - 返回: { message, patch, missing, complete, errors }
 *   - 失败 reject（Error.message = 后端 error.message；Error.kind = error.kind 供调用方分流）。
 * 本函数不写任何配置/文件；落库仍由用户点既有【保存】。
 */
export function formFill(payload) {
  return mq.emit(MsgTopics.formFill, payload, { timeout: 150000 }).then((env) => {
    const backend = env && env.backend
    const result = backend && backend.result
    if (!result) throw new Error(MsgTopics.formFill + ': backend unreachable')
    if (!result.ok) {
      const e = new Error((result.error && result.error.message) || (MsgTopics.formFill + ' failed'))
      e.kind = result.error && result.error.kind
      throw e
    }
    return {
      message: result.message || '',
      patch: result.patch && typeof result.patch === 'object' ? result.patch : {},
      missing: Array.isArray(result.missing) ? result.missing : [],
      complete: result.complete === true,
      errors: Array.isArray(result.errors) ? result.errors : [],
    }
  })
}

/**
 * optimize-error payload → 展示文案（D-41）：优先按 `code` 翻译
 * （i18n 命名空间 `optimizeError.*`，payload 整体作插值参数：`name`/`status`/`message`）；
 * 未识别 code（或缺失）→ 回落 `payload.message`（后端动态详情/兜底）。
 */
export function resolveOptimizeError(payload) {
  const p = payload || {}
  const code = p.code
  if (code) {
    const key = 'optimizeError.' + code
    if (i18n.global.te(key)) return i18n.global.t(key, p)
  }
  return p.message || 'Unknown error'
}

/**
 * 流式优化 Agent Prompt — 经 gui.prompt-optimise 消息面触发，流式结果经事件接收
 * - onToken: (content) => void
 * - onDone: (prompt) => void
 * - onError: (message) => void（message 已按 code 本地化，见 resolveOptimizeError）
 */
export function optimizeAgentPrompt(data, onToken, onDone, onError) {
  const unsubs = []
  unsubs.push(mq.on(EventNames.optimizeToken, (payload) => {
    if (onToken) onToken(payload.content)
  }))
  unsubs.push(mq.on(EventNames.optimizeDone, (payload) => {
    unsubs.forEach(fn => fn())
    if (onDone) onDone(payload.prompt || '')
  }))
  unsubs.push(mq.on(EventNames.optimizeError, (payload) => {
    unsubs.forEach(fn => fn())
    if (onError) onError(resolveOptimizeError(payload))
  }))

  // payload {title, useCase, prompt} 原样透传（对齐旧 call('OptimizeAgentPrompt', data)）。
  guiReq('prompt-optimise', data).catch(err => {
    unsubs.forEach(fn => fn())
    if (onError) onError(err.message || 'Request failed')
  })

  return { abort: () => unsubs.forEach(fn => fn()) }
}

/**
 * 摘要生成（v2 专用链路）— 经 `zprompt-summarize` 消息面触发，结果经 `zprompt-summarized` 事件返回。
 * 供原语「描述·从正文提取」用（LLM 摘要，替代旧的本地截取）。
 * - onDone: (summary) => void
 * - onError: (message) => void
 */
export function summarizeContent(data, onDone, onError) {
  const unsubs = []
  unsubs.push(mq.on(EventNames.summarized, (payload) => {
    unsubs.forEach(fn => fn())
    if (payload && payload.error) {
      if (onError) onError(payload.error)
      return
    }
    if (onDone) onDone(payload ? (payload.content || '') : '')
  }))
  guiReq(EventNames.summarize, data).catch(err => {
    unsubs.forEach(fn => fn())
    if (onError) onError((err && err.message) || 'Request failed')
  })
  return { abort: () => unsubs.forEach(fn => fn()) }
}
