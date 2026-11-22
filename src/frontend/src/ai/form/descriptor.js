/**
 * 表单智能填写（AIFORM-1）前端纯函数。
 *
 * 定位：手写表单的 **AI 契约辅助**，不是低代码表单引擎。
 *   - 表单仍然是手写 Vue；descriptor 只描述“AI 可理解和填充的字段”；
 *   - `rules` 是最小 when-map（多 key = AND；标量 = eq；数组 = in），只在前端解析；
 *   - `values` 用 JSON；支持点分 key（如 `capability.reasoning`）映射到嵌套对象。
 */

export function isPlainObject(value) {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

export function deepClone(value) {
  if (value == null || typeof value !== 'object') return value
  if (typeof globalThis.structuredClone === 'function') {
    try {
      return globalThis.structuredClone(value)
    } catch (_) {
      // 含不可克隆值 → 回落 JSON
    }
  }
  try {
    return JSON.parse(JSON.stringify(value))
  } catch (_) {
    return Array.isArray(value) ? value.slice() : { ...value }
  }
}

/** 读取点分路径；优先直接键（兼容字面量带点 key）。 */
export function getPath(object, path) {
  if (object == null || path == null || path === '') return undefined
  if (Object.prototype.hasOwnProperty.call(object, path)) return object[path]
  const parts = String(path).split('.')
  let current = object
  for (const part of parts) {
    if (current == null) return undefined
    current = current[part]
  }
  return current
}

/** 写入点分路径（就地修改 object；缺失中间对象自动创建）。 */
export function setPath(object, path, value) {
  if (object == null || path == null || path === '') return object
  const parts = String(path).split('.')
  let current = object
  for (let i = 0; i < parts.length - 1; i += 1) {
    const part = parts[i]
    if (!isPlainObject(current[part])) current[part] = {}
    current = current[part]
  }
  current[parts[parts.length - 1]] = value
  return object
}

export function fieldFillable(field) {
  return !!field && field.fillable !== false && field.sensitive !== true
}

function valuesEqual(actual, expected) {
  if (actual === expected) return true
  if (actual == null || expected == null) return false
  return String(actual) === String(expected)
}

/** when 匹配：所有 key 同时满足（AND）；标量 = eq；数组 = in。 */
export function whenMatches(when, draft) {
  if (!isPlainObject(when)) return false
  const entries = Object.entries(when)
  if (!entries.length) return true
  return entries.every(([key, expected]) => {
    const actual = getPath(draft, key)
    if (Array.isArray(expected)) return expected.some((item) => valuesEqual(actual, item))
    return valuesEqual(actual, expected)
  })
}

/**
 * 解析规则：返回生效的 visible/required/disabled 集合。
 * 规则只影响 AI 视图与 missing 提示；服务端只做结构门禁，最终保存仍走既有校验。
 */
export function applyRules(fields, rules, draft) {
  const visible = new Set()
  const required = new Set()
  const disabled = new Set()
  for (const field of fields || []) {
    if (!field || !field.key) continue
    visible.add(field.key)
    if (field.required) required.add(field.key)
  }
  for (const rule of rules || []) {
    if (!rule || !whenMatches(rule.when, draft)) continue
    const then = rule.then || {}
    for (const key of then.hide || []) visible.delete(key)
    for (const key of then.show || []) visible.add(key)
    for (const key of then.disable || []) disabled.add(key)
    for (const key of then.enable || []) disabled.delete(key)
    for (const key of then.required || []) {
      if (visible.has(key)) required.add(key)
    }
  }
  return { visible, required, disabled }
}

/** 生效字段：可见、未禁用、非敏感；编辑态不可改字段保留但 fillable=false。 */
export function effectiveFields(descriptor, draft, mode = 'create') {
  const fields = descriptor?.fields || []
  const { visible, required, disabled } = applyRules(fields, descriptor?.rules || [], draft)
  const immutableOnEdit = new Set(descriptor?.ai?.immutableOnEdit || [])
  const out = []
  for (const field of fields) {
    if (!field || !field.key) continue
    if (!visible.has(field.key) || disabled.has(field.key) || field.sensitive) continue
    const immutable = field.immutable === true || immutableOnEdit.has(field.key)
    const fillable = fieldFillable(field) && !(mode === 'edit' && immutable)
    out.push({
      ...field,
      required: required.has(field.key),
      fillable,
      immutable,
    })
  }
  return out
}

function mergePlain(target, patch) {
  const out = isPlainObject(target) ? { ...target } : {}
  for (const [key, value] of Object.entries(patch || {})) {
    if (isPlainObject(value) && isPlainObject(out[key])) {
      out[key] = mergePlain(out[key], value)
    } else {
      out[key] = deepClone(value)
    }
  }
  return out
}

/**
 * 合并 patch 到 values（对象递归、数组整体替换；字段 `merge:"replace"` 时对象也整体替换）。
 * 返回新对象，不修改入参。
 *
 * 注意：patch 的 key 保持**扁平**（与 descriptor/服务端一致，如 `capability.reasoning`）。
 * 父表单的 applyPatch 负责用 setPath 写回嵌套对象；这里不展开点分路径，避免 pendingPatch
 * 变成嵌套对象后与字段 key 对不上。
 */
export function mergeFormPatch(values, patch, descriptor = {}) {
  const out = deepClone(values || {})
  const fields = descriptor?.fields || []
  const byKey = new Map(fields.map((field) => [field.key, field]))
  for (const [key, value] of Object.entries(patch || {})) {
    const field = byKey.get(key)
    const existing = getPath(out, key)
    if (isPlainObject(value) && isPlainObject(existing) && field?.merge !== 'replace') {
      out[key] = mergePlain(existing, value)
    } else {
      out[key] = deepClone(value)
    }
  }
  return out
}

/** 按字段白名单过滤 patch（最终「填写」前的二次过滤）。 */
export function filterFormPatch(fields, patch) {
  const valid = {}
  const errors = []
  const byKey = new Map((fields || []).map((field) => [field.key, field]))
  for (const [key, value] of Object.entries(patch || {})) {
    const field = byKey.get(key)
    if (!field) {
      errors.push(`/${key}: 不是当前可见字段`)
      continue
    }
    if (!fieldFillable(field)) {
      errors.push(`/${key}: 该字段不允许 AI 填写`)
      continue
    }
    const type = String(field.type || 'string').toLowerCase()
    if (Array.isArray(field.options) && field.options.length && !field.options.map(String).includes(String(value))) {
      errors.push(`/${key}: 取值不在枚举内`)
      continue
    }
    if (type === 'string' || type === 'enum') {
      if (typeof value !== 'string') {
        errors.push(`/${key}: 需要是 string`)
        continue
      }
    } else if (type === 'number') {
      if (typeof value !== 'number' || !Number.isFinite(value)) {
        errors.push(`/${key}: 需要是 number`)
        continue
      }
    } else if (type === 'integer') {
      if (!Number.isInteger(value)) {
        errors.push(`/${key}: 需要是 integer`)
        continue
      }
    } else if (type === 'boolean') {
      if (typeof value !== 'boolean') {
        errors.push(`/${key}: 需要是 boolean`)
        continue
      }
    } else if (type === 'array') {
      if (!Array.isArray(value)) {
        errors.push(`/${key}: 需要是 array`)
        continue
      }
    } else if (type === 'object') {
      if (!isPlainObject(value)) {
        errors.push(`/${key}: 需要是 object`)
        continue
      }
    }
    valid[key] = value
  }
  return { valid, errors }
}

/** 计算还缺的必填字段（确定性；与后端 missingOf 同口径）。 */
export function missingFields(fields, values, patch, mode = 'create') {
  const draft = mergePlain(contextValues(values), patch)
  const missing = []
  for (const field of fields || []) {
    if (!field || !field.key || !field.required) continue
    if (!fieldFillable(field)) continue
    if (mode === 'edit' && field.immutable) continue
    const value = getPath(draft, field.key)
    if (value == null || (typeof value === 'string' && !value.trim())) missing.push(field.key)
  }
  return missing
}

function contextValues(values) {
  return isPlainObject(values) ? values : {}
}

/**
 * 组装 form.fill 请求。
 * - draft = values + pendingPatch（AI 待填也算“当前视图”）；
 * - fields = 按 draft 解析规则后的生效字段；
 * - values 只带生效字段（sensitive 字段已在 effectiveFields 剔除）。
 */
export function buildFormFillPayload({
  descriptor,
  mode = 'create',
  title = '',
  locale = 'zh-CN',
  values = {},
  pendingPatch = {},
  messages = [],
  context = {},
  limits = {},
} = {}) {
  const draft = mergeFormPatch(values, pendingPatch, descriptor)
  const fields = effectiveFields(descriptor, draft, mode)
  const payloadValues = {}
  for (const field of fields) {
    const value = getPath(draft, field.key)
    if (value !== undefined) payloadValues[field.key] = value
  }
  const history = (messages || [])
    .filter((message) => message && message.content && (message.role === 'user' || message.role === 'assistant'))
    .slice(-20)
    .map((message) => ({ role: message.role, content: String(message.content) }))
  return {
    form_key: descriptor?.key || '',
    mode,
    title: title || descriptor?.title || descriptor?.key || '',
    locale,
    form_fields: fields,
    rules: descriptor?.rules || [],
    values: payloadValues,
    context: { ...(descriptor?.context || {}), ...(context || {}) },
    messages: history,
    limits: { max_fields: 60, max_messages: 20, max_content: 4000, ...(limits || {}) },
  }
}

/** 表单页签用的 schema 视图：把字段/当前值/待填值摊平成可渲染结构。 */
export function schemaView(fields, values, pendingPatch) {
  return (fields || []).map((field) => ({
    ...field,
    current: getPath(values, field.key),
    pending: getPath(pendingPatch, field.key),
  }))
}