/**
 * 配置的**规范化 / 栏 key 解析 / 引用统计**（纯逻辑，不含 store 状态）。
 *
 * 从 stores/config.js 抽出来的原因：这些函数是「输入 → 输出」的纯函数，
 * 在 store 里和 1200 行的 actions 混在一起时很难单测、也很难看清数据形状。
 * store 只负责持有 live / draft 与调度，形状规则全部集中在这里。
 */
import { uid } from '../utils/layout'
import { getView } from '../config/views'
import { defaultConfig } from '../config/defaultConfig'
import { walk, isLeaf } from '../utils/layout'
import { regionKind, upgradeLeaf, upgradeTab, TOOLBAR_POSITIONS, TAB_LABEL_MODES } from '../utils/regions'
import { normalizeSize } from '../utils/cssSize'

export const STORAGE_KEY = 'layout-free:config:v1'

/** 栏条目的三个区 */
export const BAR_ZONES = ['left', 'center', 'right']

/**
 * 配置版本：10 = 命名布局库（mainLayoutId/layouts）+ layoutId 引用 + 栏 size/新条目。
 * （历史：6 = 栏统一成对象结构 + 背景色。）
 */
export const CONFIG_VERSION = 10

/** 布局文档版本（与 CONFIG_VERSION 同口径；宿主 layout.free 也用它） */
export const DOC_VERSION = 10

/** 自定义工具栏在 barKey 里的前缀 */
export function customBarKey(id) {
  return `custom:${id}`
}

/** 旧写法 'toolbar' → 'topToolbar' */
export function migrateBarKey(key) {
  return key === 'toolbar' ? 'topToolbar' : key
}

/** 取某个栏的完整对象：{ background, zoneBackground, items } */
export function resolveBarObject(config, barKey) {
  const key = migrateBarKey(barKey)
  if (!config) return { background: '', zoneBackground: { left: '', center: '', right: '' }, items: [] }
  if (key === 'topToolbar') return config.topToolbar ?? { background: '', zoneBackground: {}, items: [] }
  if (key === 'statusbar') return config.statusbar ?? { background: '', zoneBackground: {}, items: [] }
  if (typeof key === 'string' && key.startsWith('custom:')) {
    return config.toolbars?.find((t) => t.id === key.slice(7)) ?? { background: '', zoneBackground: {}, items: [] }
  }
  return { background: '', zoneBackground: {}, items: [] }
}

/** 在配置里按 barKey 取条目数组（找不到返回空数组） */
export function resolveBarArray(config, barKey) {
  const obj = resolveBarObject(config, barKey)
  return Array.isArray(obj?.items) ? obj.items : []
}

/** 栏显示名 */
export function barLabelOf(config, barKey) {
  const key = migrateBarKey(barKey)
  if (key === 'topToolbar') return '顶部工具栏'
  if (key === 'statusbar') return '状态栏'
  const t = config?.toolbars?.find((x) => x.id === key.slice(7))
  return t ? `工具栏「${t.label}」` : '工具栏'
}

/** 三个区的背景色：只保留非空字符串，缺省为「跟随主题」 */
function normZoneBg(raw) {
  const out = { left: '', center: '', right: '' }
  if (raw && typeof raw === 'object') {
    for (const z of BAR_ZONES) {
      if (typeof raw[z] === 'string') out[z] = raw[z]
    }
  }
  return out
}

/** 背景色字段：只接受字符串（'' = 跟随主题） */
function normBg(v) {
  return typeof v === 'string' ? v : ''
}

/** 页签可读 id（2026-11-30）：字母/数字/下划线/点/连字符，≤64。非法 → 清空（回落旧身份）。 */
const TAB_ID_RE = /^[A-Za-z0-9_.-]{1,64}$/
export { TAB_ID_RE }
export function normalizeTabId(v) {
  if (typeof v !== 'string') return undefined
  const s = v.trim()
  return TAB_ID_RE.test(s) ? s : undefined
}

/** 图标命令条目（页签内命令 / 标签栏常驻命令共用）：{id,icon,title,visible,command} */
function normIconCommands(list) {
  if (!Array.isArray(list)) return undefined
  const out = []
  list.forEach((it, i) => {
    if (!it || typeof it !== 'object') return
    out.push({
      id: typeof it.id === 'string' && it.id ? it.id : `cmd-${i + 1}`,
      icon: typeof it.icon === 'string' && it.icon ? it.icon : 'play',
      title: typeof it.title === 'string' ? it.title : '',
      visible: it.visible !== false,
      command: it.command && typeof it.command === 'object' ? it.command : undefined,
    })
  })
  return out.length ? out : undefined
}

/** 页签数组规范化（固定页签 / 自由容器预置 / 抽屉内容共用）；载入期按组去重，保存校验要求全文档唯一。 */
function normTabs(tabs) {
  if (!Array.isArray(tabs)) return tabs
  const seen = new Set()
  tabs.forEach((t) => {
    if (!t || typeof t !== 'object') return
    upgradeTab(t)
    if (t.layoutId !== undefined && typeof t.layoutId !== 'string') t.layoutId = undefined
    t.tabId = normalizeTabId(t.tabId)
    // 载入期先避免 key 冲突（后出现的重复 id 回落旧身份）；编辑器/保存校验会明确报错。
    if (t.tabId && seen.has(t.tabId)) t.tabId = undefined
    if (t.tabId) seen.add(t.tabId)
    if (t.icon !== undefined) t.icon = String(t.icon || '')
    if (t.params !== undefined && (typeof t.params !== 'object' || t.params === null)) t.params = undefined
    t.commands = normIconCommands(t.commands)
  })
  return tabs
}

/**
 * 栏内 view/image 条目的尺寸：px/em/rem/auto/fit-content/`数字%`，非法 → fallback。
 * 与 `LfBarItem` / 编辑器单位下拉同一口径。
 */
function normBarSize(v, fallback) {
  return normalizeSize(v, { fallback, allowPercent: true, allowAuto: true, allowFit: true })
}

/** 分割线厚度 / 间距：px/em/rem（不支持 auto / 百分比） */
function normThickness(v, fallback) {
  return normalizeSize(v, { fallback, allowPercent: false, allowAuto: false, allowFit: false })
}

/** 栏（整条）厚度：横向 = 高、纵向 = 宽；px/em/rem/auto/fit-content */
function normBarThickness(v) {
  return normalizeSize(v, { fallback: 'auto' })
}

/** 把「可能是数组（旧结构）」的栏统一成对象结构 */
function asBar(raw) {
  if (Array.isArray(raw)) {
    return { background: '', zoneBackground: normZoneBg(null), items: raw, size: 'auto' }
  }
  if (raw && typeof raw === 'object') {
    return {
      background: normBg(raw.background),
      zoneBackground: normZoneBg(raw.zoneBackground),
      items: Array.isArray(raw.items) ? raw.items : [],
      size: normBarThickness(raw.size),
    }
  }
  return { background: '', zoneBackground: normZoneBg(null), items: [], size: 'auto' }
}

/**
 * 收集某个自定义工具栏的引用位置（显示名数组）。
 *
 * ⚠️ 必须同时扫「区域（leaf）」「容器（split）」「抽屉」三种挂载点：
 * 只扫叶子会漏掉容器，于是 removeToolbar 认为没人引用 → 允许删除 →
 * 容器上留下悬空 toolbarId（要到下次 normalize 才被清掉）。
 * getter `toolbarUsage` 与 action `removeToolbar` 共用这一份实现，避免两处判断分叉。
 */
export function collectToolbarRefs(cfg, id) {
  const out = []
  if (!cfg || !id) return out
  const scan = (root) => {
    if (!root) return
    walk(root, (n) => {
      if (n.toolbar?.toolbarId !== id) return
      out.push(n.type === 'leaf' ? `区域「${n.title || regionKind(n)}」` : `容器「${n.id}」`)
    })
  }
  scan(cfg.layout)
  for (const entry of Object.values(cfg.layouts || {})) scan(entry?.root)
  ;(cfg.drawers ?? []).forEach((d) => {
    if (d.toolbarId === id) out.push(`抽屉「${d.label}」`)
  })
  return out
}

/** 尺寸约束（表达式）：非法 → 删除；合法保留规范值 */
function normConstraint(v) {
  if (v === undefined || v === null || v === '') return undefined
  return normalizeSize(v, { fallback: null, allowPercent: false, allowAuto: true, allowFit: true })
}

/** 规范化一个节点树（主布局 / 每个子布局共用） */
function normNodeTree(root, toolbarIds) {
  if (!root || typeof root !== 'object') return root
  walk(root, (node) => {
    node.background = normBg(node.background)
    if (node.layoutId !== undefined && typeof node.layoutId !== 'string') node.layoutId = undefined
    if (!isLeaf(node)) {
      const tb = node.toolbar
      if (tb && !toolbarIds.has(tb.toolbarId)) node.toolbar = null
      else if (tb && !TOOLBAR_POSITIONS.some((p) => p.value === tb.position)) tb.position = 'top'
      return
    }
    upgradeLeaf(node)
    // 尺寸约束：px/em/rem/auto/fit-content；非法值清掉
    for (const k of ['minWidth', 'maxWidth', 'minHeight', 'maxHeight']) {
      const v = normConstraint(node[k])
      if (v === undefined || v === null) delete node[k]
      else node[k] = v
    }
    // 页签：viewKey XOR layoutId + 显示字段 / 可配置 id / 页签命令规范化
    if (Array.isArray(node.tabs)) normTabs(node.tabs)
    // 标签栏常驻图标命令（区域级；所有页签共用）
    node.tabBarCommands = normIconCommands(node.tabBarCommands)
    if (!TAB_LABEL_MODES.some((m) => m.value === node.tabLabelMode)) node.tabLabelMode = 'both'
    // 懒挂载（仅 tab 容器）：首次激活前不挂载（重型 view 不必启动时全部取数）
    node.lazyTabs = node.lazyTabs === true ? true : undefined
    // 区域自定义工具栏：位置合法 + 引用存在
    const tb = node.toolbar
    if (tb && !toolbarIds.has(tb.toolbarId)) node.toolbar = null
    else if (tb && !TOOLBAR_POSITIONS.some((p) => p.value === tb.position)) tb.position = 'top'
  })
  return root
}

/**
 * 规范化配置（v10）：命名布局库 + 栏尺寸 + 新条目类型。
 * ⚠️ 会原地修改传入对象；store 的 save/init 已先 clone。
 */
export function normalize(config) {
  const base = defaultConfig()
  if (!config || typeof config !== 'object' || !config.layout) return base

  const bar = (list) =>
    (Array.isArray(list) ? list : []).map((it) => {
      const allowed = ['button', 'menu', 'view', 'image', 'separator']
      const kind = allowed.includes(it.kind) ? it.kind : 'button'
      const out = {
        ...it,
        kind,
        zone: BAR_ZONES.includes(it.zone) ? it.zone : 'left',
      }
      if (kind === 'menu') {
        if (!Array.isArray(out.children)) out.children = []
        if (!out.style) out.style = 'text'
        if (!out.icon) out.icon = 'menu'
      } else if (kind === 'view') {
        out.children = undefined
        out.command = undefined
        const def = getView(out.viewKey)
        out.width = normBarSize(out.width, def?.defaultWidth ?? 260)
        out.height = normBarSize(out.height, def?.defaultHeight ?? 120)
        out.grow = out.grow === true
      } else if (kind === 'image') {
        out.children = undefined
        out.style = undefined
        out.src = typeof out.src === 'string' ? out.src : ''
        out.alt = typeof out.alt === 'string' ? out.alt : ''
        out.width = normBarSize(out.width, 'auto')
        out.height = normBarSize(out.height, 'auto')
        out.grow = out.grow === true
        out.fit = ['cover', 'contain', 'fill', 'none', 'scale-down'].includes(out.fit) ? out.fit : 'contain'
        // 图片条目可点击（例如 logo → 打开主页 / 关于）
        if (!out.command || typeof out.command !== 'object') out.command = undefined
      } else if (kind === 'separator') {
        out.children = undefined
        out.command = undefined
        out.style = undefined
        out.icon = undefined
        out.label = ''
        out.thickness = normThickness(out.thickness, 1)
        out.color = typeof out.color === 'string' ? out.color : ''
        out.margin = normThickness(out.margin, 4)
      } else {
        out.children = undefined
        if (!out.style) out.style = 'icon-text'
      }
      return out
    })

  const toolbars = (Array.isArray(config.toolbars) ? config.toolbars : []).map((t) => {
    const b = asBar(t)
    return {
      id: t.id || uid('toolbar'),
      label: t.label || '自定义工具栏',
      background: b.background,
      zoneBackground: b.zoneBackground,
      size: b.size,
      items: bar(b.items),
    }
  })
  const toolbarIds = new Set(toolbars.map((t) => t.id))
  const topBar = asBar(config.topToolbar ?? config.toolbar)
  const statusBar = asBar(config.statusbar)

  const layout = normNodeTree(config.layout, toolbarIds)
  const layouts = {}
  if (config.layouts && typeof config.layouts === 'object') {
    for (const [id, entry] of Object.entries(config.layouts)) {
      if (!entry || typeof entry !== 'object' || !entry.root) continue
      layouts[id] = {
        name: typeof entry.name === 'string' && entry.name ? entry.name : id,
        root: normNodeTree(entry.root, toolbarIds),
      }
    }
  }
  const mainLayoutId = typeof config.mainLayoutId === 'string' && config.mainLayoutId
    ? config.mainLayoutId
    : 'main-layout'

  const drawers = (Array.isArray(config.drawers) ? config.drawers : []).map((d) => ({
    ...d,
    layoutId: typeof d.layoutId === 'string' && d.layoutId ? d.layoutId : undefined,
    tabs: normTabs(d.tabs),
    tabBarCommands: normIconCommands(d.tabBarCommands),
    size: normalizeSize(d.size, { fallback: 360, allowPercent: false, allowAuto: false, allowFit: false }),
    toolbarId: toolbarIds.has(d.toolbarId) ? d.toolbarId : null,
    toolbarPosition: TOOLBAR_POSITIONS.some((p) => p.value === d.toolbarPosition) ? d.toolbarPosition : 'top',
  }))

  return {
    version: CONFIG_VERSION,
    mainLayoutId,
    layouts,
    layout,
    topToolbar: { ...topBar, items: bar(topBar.items) },
    statusbar: { ...statusBar, items: bar(statusBar.items) },
    toolbars,
    drawers,
  }
}

/** 从 localStorage 读配置（已规范化）；读不到或坏了返回 null */
export function readStorage() {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return null
    return normalize(JSON.parse(raw))
  } catch {
    return null
  }
}
