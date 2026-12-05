/**
 * 持久化：`layout.free` ↔ 既有 `gui.ui.save` / `gui.init-data`（UILAYOUT-1 §3.9 · §7 P3③）。
 *
 * 复用既有面、零新增字段名（§3.9）：
 *   - 保存：`gui.ui.save`，payload `{ layout: { free: '<布局文档 JSON 字符串>' } }`
 *           → 桥落 prj 配置 `layout.free`（`local.go` 的 `entries["layout."+k]`）；
 *   - 读取：`gui.init-data` 结果的 `layout` 子对象（`layout.*` 前缀自动带出）→ 取 `.free`；
 *   - 退出兜底：`navigator.sendBeacon('/publish', {type:'gui.ui.save', ...})`（由 MainLayout 发）。
 *
 * **为何不落 localStorage**（§3.9）：布局是「项目实例态」（与既有 `layout.*` 同域），
 * 沿用 prj 配置面才能跨 desktop / gui / browser / flash 形态一致。
 *
 * **旧字段迁移已删除**（UILAYOUT-2-A，2026-10-21）：`?layout=legacy` 与旧 7 字段
 * （`filetreeWidth` / `filetreeHeight` / `chatWidth` / `sessiontreeWidth` / `*Open`）
 * 一并移除 → 存量旧键**不再读取、不再迁移**，首次启动直接采用默认文档。
 *
 * 本模块是**纯逻辑 + 注入 IO**（`createLayoutPersist({ save, load })`）：
 * 不 import `api/file.js`（宿主 IO 由装配层注入）→ 可在 node:test 直跑。
 */
import { normalize } from '../layout-free/config/config-normalize'
import { notifyLayoutState } from '../layout-free/deps.js'
import { cloneTree, walk, validateLayoutGraph } from '../layout-free/utils/layout'

/** 文档版本（沿用参考工程 `defaultConfig.js` 的单文档模型，结构不改）
 *
 * v7（2026-11-02）：顶部工具栏分区重排（配置移到左侧、右侧图标化、任务详情改为区域显隐）
 * → 见 `migrateDoc`：旧文档的 `topToolbar` 整体替换为新默认条目。
 *
 * v8（2026-11-24）：顶部工具栏「配置」右侧新增「待办」菜单（宿主业务入口，`preview-tab-open`）。
 * → 见 `migrateDoc`：**逐项插入**（不整体替换），保留用户已有的栏定制。
 *
 * v9（2026-11-28）：左侧「工作区/项目/记忆/扩展」四分段整改为 5 个独立 view 的固定 tab 容器
 * （workspace / filetree / sessions / memory / extensions）。
 * → 见 `migrateDoc`：旧 `single + viewKey:'explorer'` 叶子就地改成 fixed-tabs（保留 id/尺寸）。
 *
 * v10（2026-11-30）：命名布局库 + layoutId 引用。
 *   - `mainLayoutId`（主布局 id，默认 `main-layout`）+ `layouts{ id: {name, root} }`；
 *   - `extensions` 导航页签内容改由子布局 `extension-layout` 承载（仅图标）；
 *   - 迁移只补缺失项：已有 layouts / 已引用 layoutId 的页签不动。
 *
 * v11（2026-12-01）：扩展区嵌套布局的标签栏改到**左侧竖排**（与左侧「扩展」页原纵向子 tab 一致）。
 *   → 仅当子布局仍是 v10 默认形状（`extension_root` + 5 个 ext-* 页签 + `tabPosition:'right'`）
 *     时改 `left`；用户自定义过的（改顺序/增删/已改位置）不动。
 */
export const DOC_VERSION = 11

/** 左侧导航固定页签（顺序 = 展示顺序；label/icon 由 view 定义提供）。 */
const LEFT_NAV_VIEWS = ['workspace', 'filetree', 'sessions', 'memory', 'extensions']

/** 扩展区子布局 id（v10 默认；页签内容由它承载）。 */
export const EXTENSION_LAYOUT_ID = 'extension-layout'

function leftNavTabs() {
  return LEFT_NAV_VIEWS.map((viewKey) => (
    viewKey === 'extensions'
      ? { viewKey, instanceKey: null, layoutId: EXTENSION_LAYOUT_ID }
      : { viewKey, instanceKey: null }
  ))
}

/** 扩展区 5 个独立视图（顺序即默认页签顺序） */
const EXT_VIEW_KEYS = ['ext-resource', 'ext-skill', 'ext-tool', 'ext-prompt', 'ext-agent']

/** 扩展区默认子布局：5 个独立视图、左侧排列、仅图标、固定集合不可关。 */
export function extensionLayoutRoot() {
  return {
    id: 'extension_root',
    type: 'leaf',
    kind: 'fixed-tabs',
    tabs: EXT_VIEW_KEYS.map((viewKey) => ({ viewKey, instanceKey: null })),
    tabPosition: 'left',
    tabLabelMode: 'icon',
    lazyTabs: true,
    tabsClosable: false,
    tabsMenu: false,
    compactLabels: false,
  }
}

/** 是否 v10 默认形状的扩展区子布局（用于 v11 位置迁移；用户自定义过则不动）。 */
function isLegacyExtensionRoot(root) {
  return Boolean(
    root &&
      root.id === 'extension_root' &&
      root.type === 'leaf' &&
      root.kind === 'fixed-tabs' &&
      root.tabPosition === 'right' &&
      Array.isArray(root.tabs) &&
      root.tabs.length === EXT_VIEW_KEYS.length &&
      EXT_VIEW_KEYS.every((key, i) => root.tabs[i]?.viewKey === key),
  )
}

/* ── 默认尺寸（语义命名，不复用已删除的旧配置键名）──────────── */
const D = {
  explorerWidth: 320,
  explorerHeight: 516,
  chatPaneWidth: 520,
  sessionListWidth: 400,
  sessionPaneHeight: 500,
  previewMin: 280,
  sessionChatMin: 240,
  explorerMin: 180,
  explorerMax: 600,
  sessionListMin: 200,
  sessionListMax: 600,
  chatMin: 280,
  chatMax: 800,
}

/** 占比归一（和 = 1；非法/全 0 → 均分） */
function ratio(list) {
  const arr = (list || []).map((v) => (Number.isFinite(Number(v)) && Number(v) > 0 ? Number(v) : 0))
  const sum = arr.reduce((a, b) => a + b, 0)
  if (!(sum > 0)) return arr.map(() => 1 / Math.max(1, arr.length))
  return arr.map((v) => Number((v / sum).toFixed(4)))
}

function leaf(id, viewKey, extra = {}) {
  return { id, type: 'leaf', kind: 'single', view: { viewKey, instanceKey: null }, ...extra }
}

function split(id, direction, children, sizes) {
  return { id, type: 'split', direction, sizes, children }
}

/**
 * 适配层默认文档（无任何落盘配置时的布局）：五区结构 + **ChonkPilot 默认栏 / 抽屉**。
 *
 * 结构（UILAYOUT-2 定稿；legacy 硬编码分支已删除，本函数是唯一默认文档来源）：
 *   row [ column [ row [explorer | preview], row [session-tree | session-chat] ] | chat ]
 */
export function defaultLayoutDoc() {
  const leftTop = split(
    'split_left_top',
    'row',
    [
      {
        id: 'leaf_file',
        type: 'leaf',
        kind: 'fixed-tabs',
        tabs: leftNavTabs(),
        tabPosition: 'top',
        // 左侧导航是固定集合：不可关、无页签右键菜单；窄宽度时文字放不下→只显图标。
        tabsClosable: false,
        tabsMenu: false,
        compactLabels: true,
        minWidth: D.explorerMin,
        maxWidth: D.explorerMax,
      },
      leaf('leaf_preview', 'preview', { minWidth: D.previewMin, flex: 1 }),
    ],
    ratio([D.explorerWidth, D.previewMin]),
  )
  const leftBottom = split(
    'split_left_bottom',
    'row',
    [
      leaf('leaf_session_tree', 'session-tree', { minWidth: D.sessionListMin, maxWidth: D.sessionListMax }),
      leaf('leaf_session_chat', 'session-chat', { minWidth: D.sessionChatMin, flex: 1 }),
    ],
    ratio([D.sessionListWidth, D.sessionChatMin]),
  )
  leftTop.flex = 1
  const leftCol = split('split_left', 'column', [leftTop, leftBottom], ratio([D.explorerHeight, D.sessionPaneHeight]))
  const chatLeaf = leaf('leaf_chat', 'chat', { minWidth: D.chatMin, maxWidth: D.chatMax })
  const body = split(
    'split_body',
    'row',
    [leftCol, chatLeaf],
    ratio([Math.max(D.explorerWidth + D.previewMin, D.sessionListWidth + D.sessionChatMin), D.chatPaneWidth]),
  )

  return {
    version: DOC_VERSION,
    mainLayoutId: 'main-layout',
    layouts: {
      [EXTENSION_LAYOUT_ID]: { name: '扩展区', root: extensionLayoutRoot() },
    },
    layout: body,
    topToolbar: chonkTopToolbar(),
    statusbar: chonkStatusbar(),
    toolbars: chonkToolbars(),
    drawers: chonkDrawers(),
  }
}

/* ── ChonkPilot 默认栏 / 抽屉（UILAYOUT-1 §7 P4①③）────────────────────────
   原 legacy 工具栏 / 状态栏（`Toolbar.vue` / `StatusBar.vue`）已随 UILAYOUT-2-B 删除，
   其入口按 §3.4「栏条目化拆解」表逐项落成条目：
     · **配置按钮 / 菜单**：只引用**既有宿主主题**（裁决 1 的「发布 MQ 动作」`publish-mq`）；
     · **实时 / 条件 / 动态项**（搜索 / 最近项目 / Chrome 告警 / 登出 / 记忆 token / 队列 / 索引徽标 /
       语言切换）：做成 `kind:'view'` 的**栏视图条目**（裁决 2）——不新增 valueExpr/badgeKey 协议；
     · **窗口控件**（最小化 / 最大化 / 关闭）+ 品牌 + 拖拽区：容器外壳的**固定件，不进配置**（§4.2）。 */

/** 发布既有 MQ 主题的动作（裁决 1） */
function pmq(topic, payload) {
  return { type: 'publish-mq', topic, payload: payload ?? {} }
}

function barButton(id, zone, label, icon, command, { style = 'icon-text', tooltip = '' } = {}) {
  return { id, kind: 'button', zone, label, icon, style, tooltip, visible: true, command }
}

function barMenu(id, zone, label, icon, children, { style = 'text', tooltip = '' } = {}) {
  return { id, kind: 'menu', zone, label, icon, style, tooltip, visible: true, children }
}

function menuLeaf(id, label, icon, command) {
  return { id, label, icon, command }
}

function barView(id, zone, viewKey, { label = '', instanceKey = null, width = 0, height = 0, grow = false, tooltip = '' } = {}) {
  return { id, kind: 'view', zone, label, viewKey, instanceKey, width, height, grow, visible: true, tooltip }
}

/** 栏对象包装（与机制层 `createBar()` 同形：对象而非数组） */
function barWith(items) {
  return { background: '', zoneBackground: { left: '', center: '', right: '' }, items }
}

/** 顶部工具栏条目（§3.4 栏拆解表）
 *
 * 分区（2026-11-02 用户定稿）：
 *   左：打开 / 最近（箭头）/ 配置 / 待办；
 *   中：全局搜索；
 *   右：场景 / 主题 / 语言 / 会话 / 任务详情 / 布局（一律图标，hover 出 tooltip）。
 * 插件维护入口已并入「配置」菜单（`tb_set_plugins`），不再单列按钮。
 * 窗口控件（最小化 / 最大化 / 关闭）属于外壳固定件，不在此表（§4.2）。
 */

/**
 * 「待办」条目（2026-11-29）：**图标 + 文字按钮**（不是下拉菜单）→ 点击直接在预览区打开待办页。
 * 只引用既有宿主主题 `preview-tab-open`（不新增主题）；业务页由主仓 `CodeView` 承载。
 */
function todoMenuItem() {
  return barButton('tb_todo', 'left', '待办', 'list-checks',
    pmq('preview-tab-open', { kind: 'todo' }), { style: 'icon-text', tooltip: '待办' })
}

export function chonkTopToolbar() {
  const settings = barMenu('tb_settings', 'left', '配置', 'setting',
    [
      menuLeaf('tb_set_llm', 'LLM 配置', 'magic-stick', pmq('preview-tab-open', { kind: 'settings-llm' })),
      menuLeaf('tb_set_mcp', 'MCP 配置', 'link', pmq('preview-tab-open', { kind: 'settings-mcp' })),
      menuLeaf('tb_set_async', '工具异步', 'lightning', pmq('preview-tab-open', { kind: 'settings-tool-async' })),
      menuLeaf('tb_set_sandbox', '工具沙箱', 'shield', pmq('preview-tab-open', { kind: 'settings-tool-sandbox' })),
      menuLeaf('tb_set_paths', '路径配置', 'tool', pmq('preview-tab-open', { kind: 'settings-paths' })),
      menuLeaf('tb_set_params', '参数配置', 'clock', pmq('preview-tab-open', { kind: 'settings-params' })),
      menuLeaf('tb_set_project', '项目配置', 'setting', pmq('preview-tab-open', { kind: 'settings-project' })),
      // 插件维护视图（每个插件一张卡片：启动命令 / 说明 / 启用开关 / 配置 + 插件注册的动作按钮）
      menuLeaf('tb_set_plugins', '插件维护', 'tool', pmq('preview-tab-open', { kind: 'plugin-manager' })),
    ], { style: 'icon-text', tooltip: '配置' })

  const theme = barMenu('tb_theme', 'right', '主题', 'magic-stick', [
    menuLeaf('tb_theme_light', '浅色', 'sunny', pmq('theme-select', { themeId: 'light' })),
    menuLeaf('tb_theme_nord', 'Nord', 'moon-night', pmq('theme-select', { themeId: 'nord' })),
    menuLeaf('tb_theme_dark', '深色', 'moon', pmq('theme-select', { themeId: 'dark' })),
  ], { style: 'icon', tooltip: '主题' })

  const lang = barMenu('tb_lang', 'right', '语言', 'language', [
    menuLeaf('tb_lang_zh', '简体中文', 'flag', pmq('lang-select', { lang: 'zh-CN' })),
    menuLeaf('tb_lang_en', 'English', 'flag', pmq('lang-select', { lang: 'en-US' })),
  ], { style: 'icon', tooltip: '语言' })

  return barWith([
    // 靠左区：打开 / 最近项目 / 配置
    barButton('tb_open', 'left', '打开', 'folder-opened', pmq('workdir-open', {})),
    barView('tb_recent', 'left', 'recent-dirs'),
    settings,
    todoMenuItem(),
    // 中间区：全局搜索（栏视图条目，§3.4）
    barView('tb_search', 'center', 'search', { grow: true }),
    // 靠右区（数组顺序 = 视觉左 → 右，机制层靠右区右对齐）
    barButton('tb_scenario', 'right', '场景', 'collection', pmq('scenario-open', {}), { style: 'icon' }),
    theme,
    lang,
    barButton('tb_sessions', 'right', '会话', 'message-box', pmq('sessions-open', {}), { style: 'icon' }),
    // 任务详情 = 任务区（任务树 + 任务详情）整体显隐（2026-11-02 用户定稿）
    barButton('tb_drawer', 'right', '任务详情', 'panel-right',
      { type: 'toggle-area-visible', nodeId: 'split_left_bottom' }, { style: 'icon', tooltip: '任务详情（显示 / 隐藏任务区）' }),
    // 布局档案下拉（UILAYOUT-2）：列表 / 切换 / 新建 / 编辑当前 / 恢复初始布局
    barView('tb_layouts', 'right', 'layout-profiles'),
    barView('tb_chrome', 'right', 'chrome-warn'),
  ])
}

/** 状态栏条目（§3.4 栏拆解表：实时项 → 栏视图条目，裁决 2；STB-1 长任务状态条目） */
export function chonkStatusbar() {
  return barWith([
    barView('sb_memory', 'left', 'memory-token'),
    // 长任务状态条目：记忆提取 / 上下文压缩（数据源 = tool-notify；点击 → preview 详情页）
    barView('sb_memory_status', 'left', 'memory-status'),
    barView('sb_compress_status', 'left', 'compress-status'),
    // 索引进度徽标已归插件（PLUGIN-UI-2）：由 codegraph 插件的 `ui.statusbar[].view=badge`
    // 动态提供（`pluginBarItems`），**不写入布局文档**（插件禁用即消失）。
    barButton('sb_devtools', 'right', 'DevTools', 'terminal', pmq('gui.devtools.open', {}), { style: 'icon' }),
    barView('sb_lang', 'right', 'lang-switcher'),
  ])
}

/** 具名自定义工具栏（挂到抽屉；默认文档非空以开放「自定义工具栏」页签） */
export function chonkToolbars() {
  return [
    {
      id: 'tb_task',
      label: '任务工具',
      background: '',
      zoneBackground: { left: '', center: '', right: '' },
      items: [
        barButton('tb_task_project', 'left', '项目配置', 'setting',
          pmq('preview-tab-open', { kind: 'settings-project' }), { style: 'icon' }),
      ],
    },
  ]
}

/** 默认抽屉（P4③：含至少一处抽屉示例，可由栏条目「任务详情」开 / 关） */
export function chonkDrawers() {
  return [
    {
      id: 'drawer_task',
      label: '任务详情',
      icon: 'clipboard-list',
      position: 'right',
      size: 380,
      modal: false,
      toolbarId: 'tb_task',
      toolbarPosition: 'bottom',
      tabs: [{ viewKey: 'task-detail', instanceKey: null, label: '任务详情' }],
    },
  ]
}

/** 解析 `layout.free`（字符串或对象）→ 规范化文档；非法 → null（调用方回落默认文档）。 */
export function parseFreeDoc(raw) {
  if (raw === undefined || raw === null || raw === '') return null
  let obj = raw
  if (typeof raw === 'string') {
    try {
      obj = JSON.parse(raw)
    } catch {
      return null
    }
  }
  if (!obj || typeof obj !== 'object' || !obj.layout) return null
  try {
    const doc = normalize(migrateDoc(obj))
    // v10：命名布局图（悬空/环/重复引用/重复节点 id）不合法 → 视为坏文档，回落默认。
    if (!validateLayoutGraph(doc).ok) return null
    return doc
  } catch {
    return null
  }
}

/**
 * 布局文档版本迁移（只做「旧 → 新」单向补齐，幂等）。
 *
 * v7（2026-11-02 用户定稿）：
 *   ① 顶部工具栏分区重排 —— 配置移到左侧、右侧图标化、任务详情改为任务区显隐；
 *      旧存档里的 `topToolbar.items` 无法逐项重排（缺新条目 / 旧命令语义已变）→ **整体替换**为新默认条目，
 *      保留用户设置过的 `background` / `zoneBackground`。
 *   ② 历史 `toggle-drawer{drawerId:'drawer_task'}` 命令由①一并收敛为新命令。
 *
 * v8（2026-11-24）：
 *   顶部工具栏「配置」右侧新增「待办」菜单 → **逐项插入**（v7 及以后的存档只缺这一条，
 *   整体替换会丢掉用户已有的栏定制）：已有 `tb_todo` 不动；插入点为 `tb_settings` 之后；
 *   用户删过配置菜单（找不到插入点）→ 追加到栏尾。
 *
 * v9（2026-11-28）：
 *   旧 `single + viewKey:'explorer'` 叶子 → 5 页签 fixed-tabs（保留 id / 尺寸 / flex）。
 *   幂等：非 explorer 叶子与已是 tab 容器的叶子不动。
 */
export function migrateDoc(obj) {
  const doc = cloneTree(obj)
  const v = Number(doc.version) || 0
  if (v >= DOC_VERSION) {
    if (!doc.mainLayoutId) doc.mainLayoutId = 'main-layout'
    if (!doc.layouts || typeof doc.layouts !== 'object') doc.layouts = {}
    doc.version = DOC_VERSION
    return doc
  }
  if (v < 7) {
    const prev = doc.topToolbar
    const next = chonkTopToolbar()
    next.background = prev?.background || ''
    next.zoneBackground = { ...next.zoneBackground, ...(prev?.zoneBackground || {}) }
    doc.topToolbar = next
  }
  // v8：逐项补齐「待办」菜单（v<7 的存档已由上面整体替换为含该条目的默认栏 → 此处幂等跳过）。
  if (v < 8 && Array.isArray(doc.topToolbar?.items)) {
    const items = doc.topToolbar.items
    if (!items.some((it) => it && it.id === 'tb_todo')) {
      const idx = items.findIndex((it) => it && it.id === 'tb_settings')
      const item = todoMenuItem()
      if (idx >= 0) items.splice(idx + 1, 0, item)
      else items.push(item)
    }
  }
  // v9：旧 explorer 单叶 → 左侧导航固定 tab 容器（保留 id/min/max/flex 等用户尺寸）。
  if (v < 9) {
    walk(doc.layout, (node) => {
      if (!node || node.type !== 'leaf') return
      const kind = node.kind || 'single'
      if (kind !== 'single' || node.view?.viewKey !== 'explorer') return
      node.kind = 'fixed-tabs'
      node.tabs = leftNavTabs()
      node.tabPosition = 'top'
      node.tabsClosable = false
      node.tabsMenu = false
      node.compactLabels = true
      delete node.view
    })
  }
  // v10：命名布局库 + 扩展区子布局（只补缺失项，幂等）。
  if (v < 10) {
    if (!doc.mainLayoutId) doc.mainLayoutId = 'main-layout'
    if (!doc.layouts || typeof doc.layouts !== 'object') doc.layouts = {}
    if (!doc.layouts[EXTENSION_LAYOUT_ID]) {
      doc.layouts[EXTENSION_LAYOUT_ID] = { name: '扩展区', root: extensionLayoutRoot() }
    }
    walk(doc.layout, (node) => {
      if (!node || node.type !== 'leaf' || !Array.isArray(node.tabs)) return
      for (const tab of node.tabs) {
        if (tab && tab.viewKey === 'extensions' && !tab.layoutId) {
          tab.layoutId = EXTENSION_LAYOUT_ID
        }
      }
    })
  }
  // v11（2026-12-01）：扩展区嵌套布局标签栏改左侧（仅迁移仍是 v10 默认形状的，用户定制不覆盖）。
  if (v < 11) {
    const root = doc.layouts?.[EXTENSION_LAYOUT_ID]?.root
    if (isLegacyExtensionRoot(root)) root.tabPosition = 'left'
  }
  if (!doc.mainLayoutId) doc.mainLayoutId = 'main-layout'
  if (!doc.layouts || typeof doc.layouts !== 'object') doc.layouts = {}
  doc.version = DOC_VERSION
  return doc
}

/**
 * 从 `gui.init-data` 的 `layout` 子对象里取自由布局文档。
 * @returns {object|null} 文档（已规范化）；无 `layout.free` / 解析失败 → null
 */
export function extractFreeDoc(layoutState) {
  if (!layoutState || typeof layoutState !== 'object') return null
  return parseFreeDoc(layoutState.free)
}

/** 文档 → `layout.free` 字符串（落库/beacon 用）。 */
export function toFreeString(doc) {
  return doc ? JSON.stringify(doc) : ''
}

/**
 * 把文档灌进布局域 store（live/draft/savedJson 三处同步，语义等价机制层 `init()` 读盘）。
 *
 * 直接写 store state（Pinia 允许）而非新增 store action：机制层（`layout-free/`）**不认识宿主**，
 * 宿主侧灌数据不应反向给机制层加「宿主默认文档」这种概念。
 */
export function applyDocToConfig(config, doc) {
  if (!config || !doc) return false
  const snapshot = normalize(cloneTree(doc))
  config.live = snapshot
  config.draft = cloneTree(snapshot)
  config.savedJson = JSON.stringify(snapshot, null, 2)
  config.dirty = false
  config.messages = []
  // 布局文档被采用（启动恢复 / 档案切换 / 编辑器保存后应用）→ 通知外部观察者
  notifyLayoutState('layout-applied', { layout_id: snapshot.mainLayoutId })
  return true
}

/**
 * 持久化桥（注入宿主 IO）。
 * @param {{save?: (freeState: object) => Promise<any>, load?: () => Promise<object>}} io
 *   save  = `(state) => saveLayoutState(state)`（`gui.ui.save`，state 落 `layout.*`）
 *   load  = `() => loadInitData()`（`gui.init-data` 应答；可选，MainLayout 走预取时不使用）
 */
export function createLayoutPersist({ save, load } = {}) {
  return {
    /** 落库（§3.9）：只写 `layout.free` 子键；失败 → `{ok:false, error}`（不抛）。 */
    async save(doc) {
      if (typeof save !== 'function' || !doc) return { ok: true }
      try {
        await save({ free: toFreeString(doc) })
        return { ok: true }
      } catch (e) {
        return { ok: false, error: (e && e.message) || String(e) }
      }
    },

    /** 读取（§3.9）：`gui.init-data` → `layout.free` → 文档（无/非法 → null）。 */
    async load() {
      if (typeof load !== 'function') return null
      try {
        return extractFreeDoc(await load())
      } catch {
        return null
      }
    },

    /** 采用 init-data 结果里的文档（无 → false，调用方自行决定回落）。 */
    adopt(config, layoutState) {
      return applyDocToConfig(config, extractFreeDoc(layoutState))
    },

    /** 灌默认文档（`?layout=free` 首次进入、或 `layout.free` 非法时的回落文档，§6）。 */
    adoptDefault(config) {
      return applyDocToConfig(config, defaultLayoutDoc())
    },
  }
}
