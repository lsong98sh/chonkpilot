import { regionKind, tabKeyOf } from './regions.js'

/**
 * `publish-mq` 载荷模板（2026-11-30）：字符串里的 `{{name}}` 在**执行时刻**用页签上下文求值。
 *
 * 可用变量（无值 → 空串）：
 *   绑定页签（页签内命令 = 该页签；常驻命令 = 当前活动页签）：
 *     tab_id / tab_key / tab_label / view_key / instance_key / layout_id
 *   当前活动页签：
 *     active_tab_id / active_tab_key / active_tab_label /
 *     active_view_key / active_instance_key / active_layout_id
 *   区域（叶子）：
 *     leaf_id / leaf_title / leaf_kind
 *
 * 只解析 `payload`（topic 必须保持静态：主题在启动时已 seal，不能动态生成）。
 *
 * 纯函数（不依赖 pinia / mq），单测直接 import。
 */
const TEMPLATE_RE = /\{\{\s*([A-Za-z0-9_]+)\s*\}\}/g

function tabVars(tab) {
  return {
    tab_id: tab?.tabId || '',
    tab_key: tab ? tabKeyOf(tab) : '',
    tab_label: tab?.label || '',
    view_key: tab?.viewKey || '',
    instance_key: tab?.instanceKey ?? '',
    layout_id: tab?.layoutId || '',
  }
}

export function commandVars(ctx = {}) {
  const leaf = ctx.leaf || null
  const tab = ctx.tab || ctx.activeTab || null
  const active = ctx.activeTab || null
  const tv = tabVars(tab)
  const av = tabVars(active)
  return {
    leaf_id: leaf?.id || ctx.leafId || '',
    leaf_title: leaf?.title || '',
    leaf_kind: leaf ? regionKind(leaf) : '',
    ...tv,
    active_tab_id: av.tab_id,
    active_tab_key: av.tab_key,
    active_tab_label: av.tab_label,
    active_view_key: av.view_key,
    active_instance_key: av.instance_key,
    active_layout_id: av.layout_id,
  }
}

function resolveDeep(value, vars) {
  if (typeof value === 'string') {
    return value.replace(TEMPLATE_RE, (_, name) => (vars[name] ?? ''))
  }
  if (Array.isArray(value)) return value.map((v) => resolveDeep(v, vars))
  if (value && typeof value === 'object') {
    const out = {}
    for (const [k, v] of Object.entries(value)) out[k] = resolveDeep(v, vars)
    return out
  }
  return value
}

/** 解析命令载荷模板（纯函数，便于单测）。 */
export function resolveCommandPayload(payload, ctx = {}) {
  return resolveDeep(payload, commandVars(ctx))
}