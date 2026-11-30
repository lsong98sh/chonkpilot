/**
 * MQ — 对称消息中心（前后端统一 publish/on promise 语义；对齐 61-消息一览 §0）
 *
 * 后端 → 前端：Go 事件经 Eval 直调 window.mq.emitRemote(envelope)，信封为
 *   { type, payload(JSON 字符串), src, event_id, time }；
 *   emitRemote 解析 payload 后按 type 分发（同 order 有序）。
 * 前端 → 后端：mq.emit(topic, payload) = 唯一发送方式（publish）。
 *   本地按 order 分发 on 订阅者（一疑问多答，可各自写回）+ 经 fetch POST /publish 发后端；
 *   HTTP 响应 = 后端结果信封 { ok, result, errors }（errors 收集、恒 accept，发送端自查）。
 *   await mq.emit(...) = 收集回复（{ payload, results, backend }）；
 *   不 await = 事件（fire-and-forget）。无 request/RPC 方法（61-消息一览 §0.1）。
 *
 * 操作生命周期（本地请求-响应）：pre → on(main) → post/error → final。
 * 示例：
 *   mq.pre('config-save', showLoading)
 *   mq.on('config-save', async (d) => await saveConfigLocal(d))
 *   mq.post('config-save', showSuccess)
 *   mq.emit('config-save', payload)
 *
 * Vue 指令 v-mq：
 *   v-mq:[topic].[phase].[stop].[prevent].[once]="handler"
 *   phase 默认为 on（订阅）；emit 触发 mq.emit。
 */

import { currentInstanceId } from './instanceState.js'

// 回调注册表: { topic: { pre:Set, on:[{cb,order}], post:Set, error:Set, final:Set } }
const _registry = {}

// ─── 本地主题注册表（阶段 3b）───
//
// 与后端 `runtime/topics.Registry` 对称的前端**本地**登记表：
//   - `topicSpecs`：topic -> { topic, scope, owner, localOnly }（scope 见 TOPIC_SCOPES）；
//   - `subPatterns`：订阅 pattern -> 引用计数（任一阶段订阅都计入；只用于 seal 校验）；
//   - `topicsSealed` / `topicValidation`：seal 状态与最近一次校验结果；
//   - `loggedUnknown`：仅用于「未注册 topic 只告警一次」。
//
// 本注册表**不做授权 / 权限拦截**：scope 只是归属元数据，seal 后仅拒绝**未登记**主题的发布。

const TOPIC_SCOPES = ['global', 'workdir', 'instance', 'session', 'local']

/** 控制主题：与后端 registry 内置项对齐（owner=system，scope=global）。 */
const CONTROL_TOPICS = [
  'topic-register', 'topic-unregister', 'topic-seal',
  'topic-registered', 'topic-unregistered', 'topic-register-error', 'topic-validation',
]

const topicSpecs = new Map()
const subPatterns = new Map()
let topicsSealed = false
let topicValidation = []
const loggedUnknown = new Set()
const loggedRemoteUnknown = new Set()

/** 预置控制主题（模块初始化 / reset 时调用）。 */
function installControlTopics() {
  for (const topic of CONTROL_TOPICS) {
    topicSpecs.set(topic, { topic, scope: 'global', owner: 'system', localOnly: false })
  }
}
installControlTopics()

/** 订阅 pattern 计数 +1（pre/on/post/error/final 任一阶段实际新增回调时）。 */
function trackSub(pattern) {
  subPatterns.set(pattern, (subPatterns.get(pattern) || 0) + 1)
}

/** 订阅 pattern 计数 -1（实际移除回调时；计数到 0 删除 pattern）。 */
function untrackSub(pattern) {
  const n = subPatterns.get(pattern)
  if (!n) return
  if (n <= 1) subPatterns.delete(pattern)
  else subPatterns.set(pattern, n - 1)
}

function topicHasWildcard(topic) {
  return typeof topic === 'string' && (topic.includes('*') || topic.includes('>'))
}

function splitTopic(s) {
  return s === '' ? [] : s.split('.')
}

/** 与 chonkpilot-util/mqmatch 同语义：`*` 恰一段，`>` 吃剩余（含零段）。 */
function matchTokens(pattern, subject) {
  if (pattern.length === 0) return subject.length === 0
  switch (pattern[0]) {
    case '>':
      return true
    case '*':
      return subject.length > 0 && matchTokens(pattern.slice(1), subject.slice(1))
    default:
      return subject.length > 0 && pattern[0] === subject[0] && matchTokens(pattern.slice(1), subject.slice(1))
  }
}

function topicMatches(pattern, topic) {
  return matchTokens(splitTopic(pattern), splitTopic(topic))
}

/**
 * 校验订阅 pattern 语法（对齐后端 `validatePattern`）：
 * 段间 `.` 分隔；`*` / `>` 必须是独立段；`>` 只允许最后一段；不允许空段。
 * 返回错误文案或 null。
 */
function validatePattern(pattern) {
  if (typeof pattern !== 'string' || pattern === '') return 'pattern 不能为空'
  const segs = splitTopic(pattern)
  for (let i = 0; i < segs.length; i++) {
    const seg = segs[i]
    if (seg === '') return 'pattern 含空段'
    if (seg === '*') continue
    if (seg === '>') {
      if (i !== segs.length - 1) return '`>` 只允许作为最后一段'
      continue
    }
    if (topicHasWildcard(seg)) return '通配符必须是独立段'
  }
  return null
}

/** 校验主题登记载荷（topic 非空、不含通配符；scope 必须是合法值）。返回错误文案或 null。 */
function validateSpec(topic, scope) {
  if (typeof topic !== 'string' || topic === '') return 'topic 不能为空'
  if (topicHasWildcard(topic)) return 'topic 不能包含通配符（* / >）'
  if (!TOPIC_SCOPES.includes(scope)) return 'scope 非法（允许 global/workdir/instance/session/local）'
  return null
}

/**
 * 批量登记主题（内置 / 前端 local）：**不向后端发注册**，已存在跳过、不覆盖。
 * 非法条目跳过并 warn；返回成功新增数量。
 */
function installTopicSpecs(specs, { owner = 'builtin' } = {}) {
  if (!Array.isArray(specs)) {
    console.warn('[mq] installTopicSpecs 需要 spec 数组')
    return 0
  }
  let installed = 0
  for (const spec of specs) {
    if (!spec || typeof spec !== 'object') {
      console.warn('[mq] installTopicSpecs 跳过非法条目:', spec)
      continue
    }
    const topic = typeof spec.topic === 'string' ? spec.topic : ''
    const scope = typeof spec.scope === 'string' ? spec.scope : ''
    const err = validateSpec(topic, scope)
    if (err) {
      console.warn('[mq] installTopicSpecs 跳过条目 ' + String(topic) + ': ' + err)
      continue
    }
    if (topicSpecs.has(topic)) continue // 不覆盖既有（内置 / 先注册者优先）
    topicSpecs.set(topic, { topic, scope, owner, localOnly: scope === 'local' })
    installed++
  }
  return installed
}

/**
 * 登记一个主题（插件 / 前端 local）。
 *   - `registerTopic('x', { scope })` 或 `registerTopic({ topic, scope, schema })`；
 *   - scope 必填：string 形式缺省 `local`；合法值 global/workdir/instance/session/local；
 *   - 同 owner + 同 scope = 幂等 true；不同 owner（或同 owner 不同 scope）= 冲突 warn false；
 *   - 成功后，非 localOnly 且 scope !== 'local' → fire-and-forget 发 `topic-register`（不 await）。
 */
function registerTopic(topicOrSpec, opts = {}) {
  let topic = ''
  let scope
  let schema
  if (typeof topicOrSpec === 'string') {
    topic = topicOrSpec
    scope = opts.scope !== undefined ? opts.scope : 'local'
    schema = opts.schema
  } else if (topicOrSpec && typeof topicOrSpec === 'object') {
    topic = typeof topicOrSpec.topic === 'string' ? topicOrSpec.topic : ''
    scope = topicOrSpec.scope !== undefined ? topicOrSpec.scope : opts.scope
    schema = topicOrSpec.schema !== undefined ? topicOrSpec.schema : opts.schema
  } else {
    console.warn('[mq] registerTopic 需要 topic 字符串或 { topic, scope } 对象')
    return false
  }
  const err = validateSpec(topic, scope)
  if (err) {
    console.warn('[mq] registerTopic 拒绝 ' + String(topic) + ': ' + err)
    return false
  }
  const owner = opts.owner || 'frontend'
  const existing = topicSpecs.get(topic)
  if (existing) {
    if (existing.owner === owner && existing.scope === scope) return true
    console.warn(
      '[mq] registerTopic 冲突：主题 ' + topic + ' 已由 ' + existing.owner +
      '（scope=' + existing.scope + '）登记，不可被 ' + owner + ' 覆盖',
    )
    return false
  }
  const localOnly = opts.localOnly === true || scope === 'local'
  topicSpecs.set(topic, { topic, scope, owner, localOnly })
  if (!localOnly) {
    const payload = { topic, scope }
    if (schema !== undefined) payload.schema = schema
    // fire-and-forget：控制主题已内置，不会触发递归校验失败。
    mq.emit('topic-register', payload).catch(() => {})
  }
  return true
}

/**
 * 反注册本地主题：只删本地条目；订阅表**不删除**（与后端语义一致，既有订阅保留）。
 * builtin/system 主题拒绝；opts.owner 给出时须匹配。返回 boolean。
 */
function unregisterTopic(topic, opts = {}) {
  const entry = topicSpecs.get(topic)
  if (!entry) return false
  if (entry.owner === 'builtin' || entry.owner === 'system') {
    console.warn('[mq] unregisterTopic 拒绝：主题 ' + topic + ' 是内置主题，不可反注册')
    return false
  }
  if (opts.owner && opts.owner !== entry.owner) {
    console.warn('[mq] unregisterTopic 拒绝：主题 ' + topic + ' 属于 ' + entry.owner)
    return false
  }
  topicSpecs.delete(topic)
  if (!entry.localOnly && entry.scope !== 'local') {
    mq.emit('topic-unregister', { topic }).catch(() => {})
  }
  return true
}

/**
 * 校验当前订阅 pattern：
 *   - 精确 pattern 必须已登记；
 *   - 含 `*` / `>` 的 pattern 必须至少匹配一个已登记 topic；
 *   - 空 / 非法 pattern 报错。
 * 返回 `[{ pattern, error }]`。
 */
function validateTopics() {
  const patterns = [...subPatterns.keys()].sort()
  const registered = [...topicSpecs.keys()]
  const out = []
  for (const pattern of patterns) {
    const syntaxErr = validatePattern(pattern)
    if (syntaxErr) {
      out.push({ pattern, error: syntaxErr })
      continue
    }
    if (!topicHasWildcard(pattern)) {
      if (!topicSpecs.has(pattern)) out.push({ pattern, error: '主题未注册' })
      continue
    }
    if (!registered.some((t) => topicMatches(pattern, t))) {
      out.push({ pattern, error: '未匹配任何已注册主题' })
    }
  }
  return out
}

/**
 * 封存注册表（幂等）：置 sealed、校验既有订阅、向 `topic-seal` 发一条（不 await）。
 * 返回 Promise 便于测试 / 诊断；校验失败逐条 console.error。
 */
function sealTopics() {
  if (topicsSealed) {
    return Promise.resolve({
      ok: topicValidation.length === 0,
      errors: topicValidation.map((v) => v.pattern + ': ' + v.error),
    })
  }
  topicsSealed = true
  topicValidation = validateTopics()
  if (topicValidation.length > 0) {
    console.error('[mq] topic 校验失败（' + topicValidation.length + ' 项）：')
    for (const v of topicValidation) console.error('  ' + v.pattern + ': ' + v.error)
  }
  return mq.emit('topic-seal', {}).catch((e) => {
    console.warn('[mq] topic-seal 发送失败:', e)
    return null
  })
}

function listTopics() {
  return [...topicSpecs.values()]
    .map((e) => ({ ...e }))
    .sort((a, b) => (a.topic < b.topic ? -1 : a.topic > b.topic ? 1 : 0))
}

function topicSpec(topic) {
  const e = topicSpecs.get(topic)
  return e ? { ...e } : null
}

function isTopicRegistered(topic) {
  return topicSpecs.has(topic)
}

/** 测试用：清空本地注册表并重新装控制主题；**不碰** `_registry` 的 on 回调。 */
function resetTopicRegistry() {
  topicSpecs.clear()
  subPatterns.clear()
  topicsSealed = false
  topicValidation = []
  loggedUnknown.clear()
  loggedRemoteUnknown.clear()
  installControlTopics()
}

/**
 * 便捷登记：把前端本地事件名（值可能重复）以 scope='local'、localOnly=true、
 * owner='frontend' 登记；已登记（如 61 契约 TOPIC_SPECS）不覆盖。
 */
function installLocalEventTopics(eventNames) {
  const values = Array.isArray(eventNames)
    ? eventNames
    : (eventNames && typeof eventNames === 'object' ? Object.values(eventNames) : [])
  const seen = new Set()
  let installed = 0
  for (const value of values) {
    if (typeof value !== 'string' || value === '' || seen.has(value)) continue
    seen.add(value)
    if (topicSpecs.has(value)) continue
    if (topicHasWildcard(value)) {
      console.warn('[mq] installLocalEventTopics 跳过通配符事件名: ' + value)
      continue
    }
    topicSpecs.set(value, { topic: value, scope: 'local', owner: 'frontend', localOnly: true })
    installed++
  }
  return installed
}

function getTopic(topic) {
  if (!_registry[topic]) {
    _registry[topic] = {
      pre: new Set(),
      on: [], // 数组：保注册序；{ cb, order }
      post: new Set(),
      error: new Set(),
      final: new Set(),
    }
  }
  return _registry[topic]
}

/** 某 topic 的所有回调集合是否已全空。 */
function isEmptyEntry(e) {
  return e.pre.size === 0 && e.on.length === 0 && e.post.size === 0 &&
    e.error.size === 0 && e.final.size === 0
}

/** 某 topic 的集合全空时删除 entry（取消订阅后回收，避免长期运行 _registry 累积空 entry）。 */
function reclaimTopic(topic) {
  const e = _registry[topic]
  if (e && isEmptyEntry(e)) delete _registry[topic]
}

/** 将 payload 统一为可 dispatch 的值：跨端传输的 payload 是 JSON 字符串，自行解析。 */
function normalizePayload(payload) {
  if (typeof payload === 'string' && payload !== '') {
    try { return JSON.parse(payload) } catch (e) { return payload }
  }
  return payload
}

/**
 * 实例 id：**认领优先**（`instance-claim` 应答，服务端绑定为准），未认领时回落首屏注入的
 * `window.__chonkpilotInstanceId`（GUI 桥 / httpapi 在 index.html 内联注入）。
 * 业务 payload 一律必带 instance_id（61-消息一览 §0 第 21/45 行）；唯一豁免 topic =
 * server-starting（服务器级就绪广播，发布时实例尚未注册）。
 * 实现见 utils/instanceState.js（叶子模块，避免与 mq 循环依赖）；此处 re-export 兼容既有引用。
 */
export { currentInstanceId }

/** 是否普通对象（排除 null / 数组 / Date 等其它对象）。 */
function isPlainObject(v) {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return false
  const proto = Object.getPrototypeOf(v)
  return proto === Object.prototype || proto === null
}

/**
 * 给"前端 → 后端 / 纯前端"事件 payload 统一补 instance_id（前端 mq.emit 统一注入）：
 *   - 已存在 instance_id → 原样返回（不覆盖）；
 *   - 非普通对象（undefined / null / 字符串 / 数组…）或无实例 id → 原样返回（不强行包装）；
 *   - 需注入 → 返回浅拷贝（不改调用方传入的引用），本地分发与后端发布共用同一份。
 */
function withInstanceId(topic, payload) {
  if (topic === 'server-starting') return payload
  if (!isPlainObject(payload)) return payload
  if (payload.instance_id) return payload
  const id = currentInstanceId()
  if (!id) return payload
  return { ...payload, instance_id: id }
}

/**
 * 发给后端：优先走 WS 通道（S3，`window.__ck.ws` 非空且连接可用），否则回退 POST /publish。
 * 两条通道的回包信封同为 { ok, result, errors }；网络失败 → resolve(null)（发送端自查）。
 */
function publishToBackend(topic, payload, opts = {}) {
  if (wsState.url && wsReady()) return wsPublish(topic, payload, opts)
  return fetchPublish(topic, payload, opts)
}

/** payload → JSON 文本（字符串原样；空 = ''）。 */
function payloadText(payload) {
  if (payload === undefined || payload === null) return ''
  return typeof payload === 'string' ? payload : JSON.stringify(payload)
}

// ─── WS 传输（S3，2026-11-27）───
//
// 语义与 HTTP/Eval 完全同形：
//   出站 { id, type, payload } → 同 id 回包 { id, ok, result, errors }；
//   入站 { type, payload, src } = 与 Eval 调用 emitRemote 的同一信封。
// 断线只影响之后的收发（事件不补发、不重放）；连接恢复前 publish 回落 HTTP，事件回落 Eval。
const wsState = { url: '', sock: null, seq: 0, pending: new Map(), retry: 0, timer: null }

function wsReady() {
  return !!(wsState.sock && wsState.sock.readyState === 1)
}

/** 连接并保持重连（指数退避 ≤5s）。url 空 / 无 WebSocket 环境 → 不启用（回落旧通道）。 */
function initWSTransport(url) {
  if (!url || typeof WebSocket === 'undefined') return
  wsState.url = url
  connectWS()
}

function connectWS() {
  if (!wsState.url || wsState.sock) return
  let sock
  try {
    sock = new WebSocket(wsState.url)
  } catch (e) {
    console.warn('[mq] ws connect failed:', e)
    scheduleReconnect()
    return
  }
  wsState.sock = sock
  sock.onopen = () => { wsState.retry = 0 }
  sock.onmessage = (ev) => {
    let d
    try { d = JSON.parse(ev.data) } catch (e) { return }
    if (!d || typeof d !== 'object') return
    // 回包（有 id）→ 交给对应 pending；否则 = 出站事件（与 Eval 同一信封）。
    if (typeof d.id === 'number' && d.id > 0) {
      const p = wsState.pending.get(d.id)
      if (!p) return
      wsState.pending.delete(d.id)
      p({
        ok: d.ok === true,
        result: d.result !== undefined ? d.result : null,
        errors: Array.isArray(d.errors) ? d.errors : [],
        // 稳定错误码（与 errors 同序；可能缺省/空串）——fileRequest 取 err.code 用。
        error_codes: Array.isArray(d.error_codes) ? d.error_codes : undefined,
      })
      return
    }
    emitRemote(d)
  }
  sock.onclose = () => {
    wsState.sock = null
    // 未决请求立即失败（调用方自查；不跨断线重试，避免重复执行）。
    for (const [, resolve] of wsState.pending) resolve(null)
    wsState.pending.clear()
    scheduleReconnect()
  }
  // 错误统一由 onclose 收口（浏览器 onerror 后必随 onclose）。
  sock.onerror = () => {}
}

function scheduleReconnect() {
  if (!wsState.url || wsState.timer) return
  const delay = Math.min(5000, 500 * Math.max(1, ++wsState.retry))
  wsState.timer = setTimeout(() => {
    wsState.timer = null
    connectWS()
  }, delay)
}

/** WS 发送：同 id 回包；超时/断线 → resolve(null)（与 HTTP 失败同语义，恒不 reject）。 */
function wsPublish(topic, payload, opts = {}) {
  return new Promise((resolve) => {
    const id = ++wsState.seq
    let timer = null
    const done = (v) => {
      if (timer) clearTimeout(timer)
      wsState.pending.delete(id)
      resolve(v)
    }
    wsState.pending.set(id, done)
    if (opts.timeout) timer = setTimeout(() => done(null), opts.timeout)
    try {
      wsState.sock.send(JSON.stringify({ id, type: topic, payload: payloadText(payload) }))
    } catch (e) {
      console.warn('[mq] ws publish failed:', e)
      done(null)
    }
  })
}

/** HTTP 回落：POST /publish（原实现，行为不变）。 */
function fetchPublish(topic, payload, opts = {}) {
  const str = payloadText(payload)
  // 超时 AbortController：保存定时器句柄，请求收尾（finally）clearTimeout——
  // 否则计时器在请求完成后仍存活（默认 15s/30s），高频请求累积、可能对已完成请求再 abort（E5-⑤）。
  let ctl
  let timer
  if (typeof AbortController !== 'undefined' && opts.timeout) {
    ctl = new AbortController()
    timer = setTimeout(() => ctl.abort(), opts.timeout)
  }
  return fetch('/publish', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ type: topic, payload: str }),
    signal: ctl && ctl.signal,
  }).then(async (r) => {
    // HTTP 状态非 2xx（r.ok === false）→ 失败信封（不再误判成功）；仍尝试解析响应体，
    // 保留后端稳定错误码（如 413 的 code:'req_body_too_large' / topic_not_allowed 等仅存在于
    // 响应体，原实现直接丢弃 → publishError.<code> 永不命中）。解析失败（网关 HTML/文本错误页等）
    // → 回落状态码文案（E-02）。
    if (r.ok === false) {
      let body = null
      try { body = await r.json() } catch (e) { /* 非 JSON 响应体 */ }
      if (body && typeof body === 'object') {
        return {
          ok: false,
          result: body.result !== undefined ? body.result : null,
          errors: (Array.isArray(body.errors) && body.errors.length) ? body.errors : ['HTTP ' + r.status],
          code: body.code,
        }
      }
      return { ok: false, result: null, errors: ['HTTP ' + r.status + ' non-JSON response'] }
    }
    try {
      return await r.json()
    } catch (e) {
      return { ok: false, result: null, errors: ['HTTP ' + r.status + ' non-JSON response'] }
    }
  }).catch((e) => {
    console.warn('[mq] publish to backend error:', e)
    return null
  }).finally(() => {
    if (timer) clearTimeout(timer)
  })
}

/** 按 (order, 注册序) 收集 on 回调；返回该 topic 的 cb 快照数组（顺序已排好）。 */
function orderedOnCallbacks(entry) {
  if (!entry || entry.on.length === 0) return []
  return entry.on.map((x, i) => ({ cb: x.cb, order: x.order, seq: i }))
    .sort((a, b) => (a.order !== b.order ? a.order - b.order : a.seq - b.seq))
    .map(x => x.cb)
}

/**
 * 后端 → 前端唯一入口：Go 端广播（EventBus → Eval）把 WireEvent 信封传进来，
 * 按 type 分发给对应 topic 的 on 回调（回调参数为解析后的 payload）。
 * llm-receive 拆分：主主题分发后再按 payload.type 二次分发子主题。
 */
function emitRemote(envelope) {
  if (!envelope || typeof envelope !== 'object') return
  const topic = envelope.type || envelope.Type
  const payload = normalizePayload(envelope.payload !== undefined ? envelope.payload : envelope.Payload)
  // 后端事件不因本地 registry 未登记而丢弃（后端已校验）：只 warn 一次，照常 dispatch。
  if (!isTopicRegistered(topic) && !loggedRemoteUnknown.has(topic)) {
    loggedRemoteUnknown.add(topic)
    console.warn('[mq] 收到未登记的后端主题（后端已校验，照常分发）: ' + topic)
  }
  dispatch(topic, payload)
  if (topic === 'llm-receive' && payload && typeof payload === 'object' && payload.type) {
    // 动态子主题（llm-receive.<type>）不单独做本地登记校验，保持既有分发行为。
    dispatch(topic + '.' + payload.type, payload)
  }
}

/** dispatch 把 payload 按 order 分发给 topic 的 on 回调（emitRemote 内部用）。 */
function dispatch(topic, payload) {
  const entry = _registry[topic]
  if (!entry) return
  for (const cb of orderedOnCallbacks(entry)) {
    try { cb(payload) } catch (e) { console.warn('[mq] remote event error:', e) }
  }
}

const mq = {
  /**
   * 后端 → 前端入口（Go 广播经 Eval 调用本方法）。只做本地 dispatch，不再发回后端（防环）。
   */
  emitRemote,

  /** 注册 pre 阶段回调（操作开始前）。 */
  pre(topic, callback) {
    const entry = getTopic(topic)
    const added = !entry.pre.has(callback)
    if (added) {
      entry.pre.add(callback)
      trackSub(topic)
    }
    let done = false
    return () => {
      if (done) return
      done = true
      if (entry.pre.delete(callback)) untrackSub(topic)
      reclaimTopic(topic)
    }
  },

  /**
   * 注册 main 阶段回调（核心操作/事件处理），支持执行顺序：
   *   mq.on(topic, cb, order) —— order 升序执行（同 order 按注册序）；缺省 order=0。
   * 对 Go 流事件，这是唯一需要注册的阶段；对操作生命周期，这是主要业务逻辑。
   * 返回取消监听的函数。
   */
  on(topic, callback, order = 0) {
    const entry = getTopic(topic)
    const idx = entry.on.findIndex(x => x.cb === callback)
    if (idx >= 0) {
      entry.on[idx].order = order // 重复注册 → 仅更新 order（不重复计数）
    } else {
      entry.on.push({ cb: callback, order })
      trackSub(topic)
    }
    let done = false
    const unsub = () => {
      if (done) return
      done = true
      const i = entry.on.findIndex(x => x.cb === callback)
      if (i >= 0) {
        entry.on.splice(i, 1)
        untrackSub(topic)
      }
      reclaimTopic(topic)
    }
    return unsub
  },

  /** 注册 post 阶段回调（操作成功完成后）。 */
  post(topic, callback) {
    const entry = getTopic(topic)
    const added = !entry.post.has(callback)
    if (added) {
      entry.post.add(callback)
      trackSub(topic)
    }
    let done = false
    return () => {
      if (done) return
      done = true
      if (entry.post.delete(callback)) untrackSub(topic)
      reclaimTopic(topic)
    }
  },

  /** 注册 error 阶段回调（操作出错时）。 */
  error(topic, callback) {
    const entry = getTopic(topic)
    const added = !entry.error.has(callback)
    if (added) {
      entry.error.add(callback)
      trackSub(topic)
    }
    let done = false
    return () => {
      if (done) return
      done = true
      if (entry.error.delete(callback)) untrackSub(topic)
      reclaimTopic(topic)
    }
  },

  /** 注册 final 阶段回调（无论成功失败，始终执行）。 */
  final(topic, callback) {
    const entry = getTopic(topic)
    const added = !entry.final.has(callback)
    if (added) {
      entry.final.add(callback)
      trackSub(topic)
    }
    let done = false
    return () => {
      if (done) return
      done = true
      if (entry.final.delete(callback)) untrackSub(topic)
      reclaimTopic(topic)
    }
  },

  /**
   * 统一 publish：本地按 order 分发 pre/on/post|error/final + 发后端，
   * 返回 { payload, results, backend }（await = 收集回复；不 await = 事件）：
   *   - results：本地 on 回调返回值数组（一疑问多答，多订阅者各自写回）；
   *   - backend：后端结果信封 { ok, result, errors }（网络失败 = null）。
   * 查询类（data-* / filesys.* / gui.* 读写）用 await 收集；事件类忽略返回值。
   */
  async emit(topic, payload, context) {
    // seal 后未登记主题：只告警一次，不发后端、不本地派发。
    if (topicsSealed && !isTopicRegistered(topic)) {
      const message = '[mq] topic 未注册（已 sealed）: ' + topic
      if (!loggedUnknown.has(topic)) {
        loggedUnknown.add(topic)
        console.error(message)
      }
      return { payload, results: [], backend: null, errors: [message] }
    }
    // 统一注入 instance_id（纯前端事件 + 路由到后端的事件；已存在不覆盖，非对象原样）。
    payload = withInstanceId(topic, payload)
    const backendP = publishToBackend(topic, payload, context && context.timeout ? { timeout: context.timeout } : undefined)
    const entry = _registry[topic]
    if (!entry) {
      const backend = await backendP
      return { payload, results: [], backend }
    }

    const results = []
    let hasError = false

    for (const cb of entry.pre) {
      try { await cb(payload, context) } catch (e) { console.warn('[mq] pre error:', e) }
    }

    // async 包装：把 cb 的同步抛出也归一为 rejected promise（Promise.allSettled 统一收集）。
    const onPromises = orderedOnCallbacks(entry).map(cb => (async () => cb(payload, context))())

    if (onPromises.length > 0) {
      const settled = await Promise.allSettled(onPromises)
      for (const r of settled) {
        if (r.status === 'fulfilled') {
          results.push(r.value)
        } else {
          hasError = true
          console.warn('[mq] on error:', r.reason)
        }
      }
    }

    if (hasError) {
      for (const cb of entry.error) {
        try { await cb(payload, context) } catch (e) { console.warn('[mq] error handler error:', e) }
      }
    } else {
      for (const cb of entry.post) {
        try { await cb(payload, context) } catch (e) { console.warn('[mq] post error:', e) }
      }
    }

    for (const cb of entry.final) {
      try { await cb(payload, context) } catch (e) { console.warn('[mq] final error:', e) }
    }

    const backend = await backendP
    return { payload, results, backend }
  },

  /** 移除特定回调（兼容旧用法）。 */
  off(topic, callback) {
    const entry = _registry[topic]
    if (!entry) return
    const i = entry.on.findIndex(x => x.cb === callback)
    if (i >= 0) {
      entry.on.splice(i, 1)
      untrackSub(topic)
    }
    reclaimTopic(topic)
  },

  /** 移除 topic 的所有回调；订阅 pattern 计数一并清零（与后端 clear 语义一致）。 */
  clear(topic) {
    const entry = _registry[topic]
    if (!entry) return
    entry.pre.clear()
    entry.on = []
    entry.post.clear()
    entry.error.clear()
    entry.final.clear()
    delete _registry[topic]
    subPatterns.delete(topic)
  },

  // ─── 本地主题注册表 API（阶段 3b）───
  // 全部为本地登记 / 校验，不做通用授权拦截；控制主题已内置（scope=global, owner=system）。
  installTopicSpecs,
  registerTopic,
  unregisterTopic,
  sealTopics,
  validateTopics,
  listTopics,
  topicSpec,
  isTopicRegistered,
  resetTopicRegistry,
  installLocalEventTopics,
}

// ─── Vue 指令: v-mq ───
// 用法:
//   触发模式: v-mq:topic.click="payload"  →  监听 DOM 事件 → mq.emit(topic, payload)
//             `payload` 为**函数**时在事件时刻求值（`(e, instance)` 的返回值即载荷）——
//             与机制层内置指令（`layout-free/utils/mq.js`）**同协议**（2026-10-16 对齐）。
//   订阅模式: v-mq:topic.on="handler"      →  mq.on(topic, handler)（挂载时注册，卸载时取消）
//   标准修饰符: .stop .prevent .once

const MQ_SUB_PHASES = ['on', 'pre', 'post', 'error', 'final']
const RESERVED_MODS = [...MQ_SUB_PHASES, 'emit', 'once', 'stop', 'prevent']

const mqPlugin = {
  install(app) {
    app.directive('mq', {
      mounted(el, binding) {
        const topic = binding.arg
        if (!topic) {
          console.warn('[v-mq] 缺少 topic 参数，用法: v-mq:topic-name.event')
          return
        }

        const mods = Object.keys(binding.modifiers || {})

        // 1) 先检查 MQ 订阅阶段
        const mqPhase = MQ_SUB_PHASES.find(p => mods.includes(p))

        if (mqPhase) {
          // ── 订阅模式：mq.on / mq.pre / mq.post / mq.error / mq.final ──
          const cb = binding.value
          if (typeof cb !== 'function') {
            console.warn(`[v-mq] phase "${mqPhase}" 需要一个函数作为值`)
            return
          }

          let unsub
          if (mods.includes('once')) {
            const onceCb = (...args) => { cb(...args); unsub() }
            unsub = mq[mqPhase](topic, onceCb)
          } else {
            unsub = mq[mqPhase](topic, cb)
          }
          el._mqCleanup = unsub
          return
        }

        // 2) 触发模式：查找 DOM 事件名修饰符
        //    优先取第一个非保留字的 modifier，兼容 .emit（当作 .click）
        const domEvent = mods.find(m => !RESERVED_MODS.includes(m)) || 'click'

        // stop / prevent 用相同的 DOM 事件
        if (mods.includes('prevent')) {
          el.addEventListener(domEvent, (e) => e.preventDefault())
        }
        if (mods.includes('stop')) {
          el.addEventListener(domEvent, (e) => e.stopPropagation())
        }

        // 触发模式：绑定值为**函数**时在「事件时刻」求值取载荷（`(e, instance)`），非函数原样作载荷。
        // 机制层模板（`src/frontend/src/layout-free/**`）一律写 `v-mq:[t].click="() => payload"`
        // 形态，其内置指令（`layout-free/utils/mq.js`）会调用该函数；而 `layout-free/engine.js`
        // 的 `install` 判定「宿主已装 v-mq → 复用同协议指令」——故宿主侧必须**同协议**，否则
        // 发出的载荷是**函数对象**本身（订阅方读字段全为空 → 「点了没反应」；
        // 2026-10-16 UILAYOUT-1 P4 修：菜单叶子/主题/语言等条目皆中此招）。
        //
        // 载荷从**最新** binding 读取（`el._mqBinding` 由 updated 刷新）：指令的 binding 对象
        // 每轮更新都会重建，若在 mounted 缓存 value，v-for 复用的节点在条目切换后 payload 会
        // 指向旧对象（stale payload，写错目标）。
        el._mqBinding = binding
        const handler = (e) => {
          const current = el._mqBinding || binding
          const raw = current.value
          const payload = typeof raw === 'function' ? raw(e, current.instance) : raw
          mq.emit(topic, payload)
          if (mods.includes('once')) {
            el.removeEventListener(domEvent, handler)
          }
        }
        el.addEventListener(domEvent, handler)
        el._mqCleanup = () => el.removeEventListener(domEvent, handler)
      },

      updated(el, binding) {
        el._mqBinding = binding
      },

      unmounted(el) {
        if (typeof el._mqCleanup === 'function') {
          el._mqCleanup()
        }
      },
    })
  },
}

export default mq
export { mqPlugin, initWSTransport }

// 首屏注入（`<head>` 内联脚本，先于模块执行）：`window.__ck.ws` 非空 = 启用 WS 消息面。
// 空 / 缺失 → 保持 POST /publish + Eval（旧通道），二者可并存，回滚只需不注入。
if (typeof window !== 'undefined' && window.__ck && window.__ck.ws) {
  initWSTransport(window.__ck.ws)
}

// 诊断探针（测试 / 排障）：当前实际使用的后端通道。
//   'ws' = WS 已连上（发布走 WS、事件走 WS）；'ws-down' = 已配置但断线（回落 HTTP/Eval）；
//   'http' = 未配置 WS。
if (typeof window !== 'undefined') {
  window.__mqTransport = () => (wsReady() ? 'ws' : (wsState.url ? 'ws-down' : 'http'))
}
