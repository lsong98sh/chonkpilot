import { h, nextTick } from 'vue'
import { useConfigStore } from './config'
import { useRuntimeStore } from './runtime'
import { useEditStore } from './edit'
import { useKeysStore } from './keys'
import { tr } from '../deps.js'
import { getDialog, getEditorSaveHook, saveLayoutDoc } from '../deps.js'
import LfDialogView from '../views/LfDialogView.vue'
import { panel } from '../components/panel/index.js'
import { getView, viewLabel } from '../config/views'
import { hasViewTarget, retainViewKeys } from './viewPool'
import { regionKind, tabKeyOf } from '../utils/regions'
import {
  collectDocLeaves,
  collectDocViewKeys,
  findLeafInDoc,
  findNodeInDoc,
} from '../utils/layout'

/**
 * 布局域**内部动作**（G-89，2026-10-31）：
 * 同一前端进程内的组件协作不走 MQ，统一调用本模块（props / 回调 / store 动作）。
 *
 * 本文件承接原 `stores/mqCommands.js` 的全部处理体：
 *   · 运行期命令（对话框 / 自由页签 / 抽屉）与标签页操作 —— 批次 1；
 *   · 设计态编辑（编辑器 / 布局结构 / 区域 / 栏与菜单 / 抽屉 / 工具栏）与纯 UI（下拉 / 右键菜单）—— 批次 2。
 * 所有函数都在调用时刻取 Pinia store（组件事件触发时已激活）。
 */

/** 已打开的对话框句柄：机制层自编号 id -> { id, close() } */
const dialogHandles = new Map()
let dialogSeq = 0

/* ── 对话框 ───────────────────────────────────────────── */

export function openDialog(d) {
  if (!d?.viewKey) return null
  const runtime = useRuntimeStore()
  const title = d.title || viewLabel(d.viewKey)
  const dialog = getDialog()
  if (!dialog || typeof dialog.show !== 'function') {
    // 对话框服务由宿主注入（去重：复用既有 DialogManager）；未注入 → 明确提示，不静默失败
    runtime.setHint(tr('hint.dialogNotReady'))
    return null
  }
  // 宿主既有 dialog.show(componentOrVNode, options)：内容 view 以 VNode 传入（携带 props）
  const handle = dialog.show(
    h(LfDialogView, { viewKey: d.viewKey, instanceKey: d.instanceKey ?? null }),
    {
      title,
      modal: true,
      resizable: true,
      closable: true,
      draggable: true,
      width: 620,
      height: 'min(72vh, 560px)',
    },
  )
  // 机制层自编号（宿主服务不暴露 id）；close 包一层以回收句柄表
  const id = `lfdlg_${(dialogSeq += 1)}`
  dialogHandles.set(id, {
    id,
    close() {
      try {
        handle?.close?.()
      } finally {
        dialogHandles.delete(id)
      }
    },
  })
  // 宿主 DialogManager 的关闭透出（用户经 DialogShell 关闭 / 程序关闭都会回调）→ 回收句柄表
  handle?.onClose?.(() => {
    dialogHandles.delete(id)
  })
  runtime.setHint(tr('hint.dialogOpened', { title }))
  return id
}

export function closeDialog(d) {
  if (!d?.id) return
  dialogHandles.get(d.id)?.close()
}

export function closeTopDialog() {
  const ids = Array.from(dialogHandles.keys())
  const last = ids[ids.length - 1]
  if (last) dialogHandles.get(last)?.close()
}

/* ── 浮层面板（Panel） ────────────────────────────────── */

/**
 * 逻辑 panelId -> 管理器句柄（同名面板只存在一个；关闭时自动回收）。
 * Panel 与 dialog 的差异：无蒙板、点外部不关闭、点击激活即置顶。
 */
const panelHandles = new Map()

/** 只保留显式给出的选项（undefined 不得覆盖 DefaultPanelOptions 的缺省值）。 */
function compactOptions(obj) {
  const out = {}
  for (const [k, v] of Object.entries(obj)) if (v !== undefined) out[k] = v
  return out
}

function panelHandleOf(p) {
  const key = p && (p.panelId || p.id)
  return key ? panelHandles.get(key) ?? null : null
}

/**
 * 打开浮层面板（内容 = view）。`panelId` 相同且已打开 → 只激活置顶，不重复打开。
 *
 * @param {object} p
 * @param {string} [p.panelId] 逻辑 id（省略 = 管理器自编号；用于 toggle / 重复打开判定）
 * @param {string} p.viewKey view 注册表 key
 * @param {string} [p.instanceKey]
 * @param {object} [p.params]
 * @param {string} [p.label] / [p.title]
 * @param {number} [p.x] / [p.y] 初始位置（省略 = 级联）
 * @param {number|string} [p.width] / [p.height] 初始尺寸
 * @param {boolean} [p.resizable] / [p.draggable] / [p.minimizable] / [p.maximizable] / [p.closable]
 * @returns {string|null} 逻辑 panelId（可用于 closePanel / togglePanel）
 */
export function openPanel(p) {
  if (!p || !p.viewKey) return null
  if (p.panelId) {
    const existing = panelHandles.get(p.panelId)
    if (existing) {
      existing.focus()
      return p.panelId
    }
  }
  const runtime = useRuntimeStore()
  const title = p.title || p.label || viewLabel(p.viewKey)
  const handle = panel.showView(
    {
      viewKey: p.viewKey,
      instanceKey: p.instanceKey ?? null,
      params: p.params ?? {},
      label: p.label ?? '',
    },
    compactOptions({
      title,
      x: p.x,
      y: p.y,
      width: p.width,
      height: p.height,
      minWidth: p.minWidth,
      minHeight: p.minHeight,
      maxWidth: p.maxWidth,
      maxHeight: p.maxHeight,
      className: p.className,
      resizable: p.resizable === undefined ? undefined : p.resizable !== false,
      draggable: p.draggable === undefined ? undefined : p.draggable !== false,
      minimizable: p.minimizable === undefined ? undefined : p.minimizable !== false,
      maximizable: p.maximizable === undefined ? undefined : p.maximizable !== false,
      closable: p.closable === undefined ? undefined : p.closable !== false,
    }),
  )
  if (!handle) return null
  const key = p.panelId || handle.id
  panelHandles.set(key, handle)
  // 用户经 ✕ 关闭 / 程序 close 都会回收映射（幂等）
  handle.onClose(() => {
    if (panelHandles.get(key) === handle) panelHandles.delete(key)
  })
  runtime.setHint(tr('hint.panelOpened', { title }))
  return key
}

export function closePanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.close()
  return true
}

/** 已打开 → 关闭；未打开 → 按 p 打开（p 需带 viewKey）。 */
export function togglePanel(p) {
  const handle = panelHandleOf(p)
  if (handle) {
    handle.close()
    return null
  }
  return openPanel(p)
}

export function showPanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.show()
  return true
}

export function hidePanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.hide()
  return true
}

export function minimizePanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.minimize()
  return true
}

export function maximizePanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.maximize()
  return true
}

export function restorePanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.restore()
  return true
}

export function focusPanel(p) {
  const handle = panelHandleOf(p)
  if (!handle) return false
  handle.focus()
  return true
}

export function closeAllPanels() {
  panel.closeAll()
  panelHandles.clear()
}

/* ── 标签页：自由 tab 容器 ─────────────────────────────── */

/** 自由 tab 容器区域：指定 → 当前激活区域（若也是自由 tab 容器）→ 第一个 */
function resolveTabsTarget(targetLeafId) {
  const config = useConfigStore()
  const runtime = useRuntimeStore()
  if (targetLeafId && findLeafInDoc(config.live, targetLeafId)) return targetLeafId
  const leaves = collectDocLeaves(config.live)
  const active = runtime.activeLeafId
  const activeLeaf = leaves.find((l) => l.id === active)
  if (activeLeaf && regionKind(activeLeaf) === 'free-tabs') return activeLeaf.id
  return leaves.find((l) => regionKind(l) === 'free-tabs')?.id ?? null
}

export function openTabs(d) {
  if (!d?.viewKey && !d?.layoutId) return false
  const runtime = useRuntimeStore()
  // 单例 view 已在任何落点（区域 / 页签 / 抽屉 / 栏位）→ 拒绝重复打开（UILAYOUT-2 / D25）
  const def = d.viewKey ? getView(d.viewKey) : null
  if (def?.mode === 'singleton' && hasViewTarget(d.viewKey)) {
    runtime.setHint(tr('hint.alreadyOpen', { label: def.label }))
    return false
  }
  const target = resolveTabsTarget(d.targetLeafId)
  if (!target) {
    runtime.setHint(tr('hint.noFreeTabContainer'))
    return false
  }
  // 页签内容：viewKey XOR layoutId（子布局页签由 layoutId 引用）
  const ref = d.layoutId
    ? { layoutId: d.layoutId, label: d.label ?? '' }
    : { viewKey: d.viewKey, instanceKey: d.instanceKey ?? null }
  runtime.openTab(target, ref, 'command')
  return true
}

export function closeActiveTabs(d) {
  const runtime = useRuntimeStore()
  const target = resolveTabsTarget(d?.targetLeafId)
  if (!target) {
    runtime.setHint(tr('hint.noFreeTabContainer'))
    return false
  }
  runtime.closeActiveTab(target)
  return true
}

/* ── 抽屉 ─────────────────────────────────────────────── */

export function openDrawer(d) {
  return useRuntimeStore().openDrawer(d)
}

export function closeDrawer(drawerId) {
  useRuntimeStore().closeDrawer(drawerId)
}

export function toggleDrawer(drawerId) {
  useRuntimeStore().toggleDrawer(drawerId)
}

/* ── 标签页：激活 / 关闭 / 固定 / 右键菜单 ─────────────── */

/** 固定容器的标签页 key（view → `viewKey|instanceKey`；子布局 → `layout:<id>`，稳定、不含下标）→ 反解出下标 */
function fixedTabIndex(nodeId, key) {
  const leaf = useConfigStore().leaves.find((l) => l.id === nodeId)
  return (leaf?.tabs ?? []).findIndex((t) => tabKeyOf(t) === key)
}

export function activateTab(leafId, tabId) {
  useRuntimeStore().activateTab(leafId, tabId)
}

export function setFixedTab(nodeId, key, tab = null) {
  useRuntimeStore().setFixedTab(nodeId, key, tab)
}

/** 关闭一个标签页；`scope = 'fixed'` 时按固定容器配置删除，否则走运行时标签数组 */
export function closeTab(d) {
  if (d?.scope === 'fixed') {
    useConfigStore().removeAreaTab(d.ownerId, fixedTabIndex(d.ownerId, d.key))
    return
  }
  if (d?.scope === 'free') {
    useRuntimeStore().closeTab(d.ownerId, d.key)
    return
  }
  useRuntimeStore().closeTab(d.leafId, d.tabId)
}

/** 切换固定态（自由容器改运行时标签；固定容器改配置） */
export function toggleTabPin(d) {
  if (d?.scope === 'fixed') useConfigStore().toggleAreaTabPin(d.ownerId, fixedTabIndex(d.ownerId, d.key))
  else useRuntimeStore().togglePinTab(d.ownerId, d.key)
}

/** 批量关闭：mode = 'this' | 'left' | 'right' | 'others' | 'all' */
export function closeTabsMode(mode, d) {
  const config = useConfigStore()
  if (d?.scope === 'fixed') {
    if (mode === 'all') config.closeAreaTabs(d.ownerId, 0, 'all')
    else config.closeAreaTabs(d.ownerId, fixedTabIndex(d.ownerId, d.key), mode)
    return
  }
  const runtime = useRuntimeStore()
  if (mode === 'all') runtime.closeTabs(d.ownerId, '', 'all')
  else runtime.closeTabs(d.ownerId, d.key, mode)
}

/** 溢出弹框选中 → 移到首位（顺带激活它）。
 *  自由容器：真正重排运行时标签数组；固定容器：只切换激活（不动配置里的标签顺序）。 */
export function moveTabFront(d) {
  const runtime = useRuntimeStore()
  if (d?.scope === 'fixed') {
    runtime.setFixedTab(d.ownerId, d.key, d.tab ?? null)
    return
  }
  runtime.moveTabToFront(d.ownerId, d.key)
  runtime.activateTab(d.ownerId, d.key)
}

/* ═══════════════════════════════════════════════════════
 * 设计态（内容设置编辑器 / 布局结构 / 区域 / 栏与菜单 / 抽屉 / 工具栏）
 * 与纯 UI 行为（下拉 / 右键菜单 / 变量）
 * ═══════════════════════════════════════════════════════ */

/* ── 编辑器：开关 / 保存 ───────────────────────────── */

export function openEditor(tab = 'layout') {
  useEditStore().openEditor(tab)
}

export function closeEditor() {
  useEditStore().closeEditor()
}

export function selectEditorTab(tab) {
  const edit = useEditStore()
  edit.tab = tab
  edit.showJson = false
}

export function toggleEditorJson() {
  const edit = useEditStore()
  edit.showJson = !edit.showJson
}

/**
 * 保存草稿并应用。
 * 布局档案编辑（WIN-026）先交给宿主钩子；机制层不认识档案概念，
 * 钩子返回真值 = 已处理（含提示与关窗）。
 */
export async function saveEditor() {
  const config = useConfigStore()
  const runtime = useRuntimeStore()
  const edit = useEditStore()
  const hook = getEditorSaveHook()
  if (hook) {
    const handled = await hook({
      profileId: edit.profileId,
      draft: () => config.snapshotDraft(),
      validate: () => config.validate(),
    })
    if (handled) return handled
  }
  const res = config.save()
  if (res.ok) {
    runtime.pruneTabs(collectDocLeaves(config.live).map((l) => l.id))
    // 保存 = 结构真正切换：新布局需要的 key 常驻，旧独有 view 待过渡期后销毁
    nextTick(() => retainViewKeys(collectDocViewKeys(config.live)))
    // 落库（§3.9 / P3③）：`gui.ui.save { layout: { free } }` → prj 配置 `layout.free`。
    // 落库失败 → **保持编辑器打开**并提示（§6「编辑器保存时后端失败」：live 已生效但没入库）。
    const wrote = await saveLayoutDoc(config.live)
    if (wrote && wrote.ok === false) {
      runtime.setHint(tr('hint.configAppliedNotPersisted', { error: wrote.error || tr('hint.unknown') }))
      return { ok: false, errors: [String(wrote.error || tr('hint.notPersisted'))] }
    }
    runtime.setHint(tr('hint.configSaved'))
    edit.closeEditor()
  } else {
    // 校验拦下时**保持编辑器打开**，并把原因说清楚（否则用户只看到「点了没反应」）
    const n = res.errors.length
    const first = res.errors[0] ?? tr('hint.unknown')
    runtime.setHint(n > 1 ? tr('hint.saveBlockedMany', { n, first }) : tr('hint.saveBlocked', { first }))
  }
  return res
}

export function revertConfig() {
  useConfigStore().revert()
  useRuntimeStore().setHint(tr('hint.draftDiscarded'))
}

export function resetConfig() {
  useConfigStore().resetAll()
  useEditStore().select('')
  useRuntimeStore().setHint(tr('hint.configRestored'))
}

export function importJsonToDraft(text) {
  const res = useConfigStore().importJson(text)
  useRuntimeStore().setHint(res.ok ? tr('hint.imported') : tr('hint.importFailed', { error: res.error }))
  return res
}

/* ── 布局结构 ─────────────────────────────────────── */

export function selectNode(nodeId) {
  useEditStore().select(nodeId ?? '')
}

export function splitNode(nodeId, direction) {
  useConfigStore().split(nodeId, direction)
  useEditStore().select(nodeId)
}

export function addAreaToSplit(nodeId) {
  useConfigStore().addLeafToSplit(nodeId)
}

export function removeArea(nodeId) {
  useConfigStore().removeLeaf(nodeId)
  useEditStore().select('')
}

export function setSplitSizes(nodeId, sizes, target = 'draft') {
  useConfigStore().setSplitSizes(nodeId, sizes, target)
}

export function setSplitDirection(nodeId, direction) {
  useConfigStore().setSplitDirection(nodeId, direction)
}

/* ── 区域（三种类型）─────────────────────────────── */

export function setAreaTitle(nodeId, title) {
  useConfigStore().setLeafTitle(nodeId, title)
}

export function setAreaKind(nodeId, kind) {
  useConfigStore().setRegionKind(nodeId, kind)
}

export function setAreaTabPosition(nodeId, position) {
  useConfigStore().setAreaTabPosition(nodeId, position)
}

export function setAreaView(nodeId, viewKey) {
  useConfigStore().setAreaView(nodeId, viewKey)
}

export function setAreaInstanceKey(nodeId, instanceKey) {
  useConfigStore().setAreaInstanceKey(nodeId, instanceKey)
}

export function setAreaTabs(nodeId, tabs) {
  useConfigStore().setAreaTabs(nodeId, tabs)
}

export function setAreaConstraint(nodeId, direction, patch) {
  useConfigStore().setLeafConstraint(nodeId, direction, patch)
}

export function setAreaFlex(nodeId, flex) {
  useConfigStore().setLeafFlex(nodeId, flex === true)
}

/** 设计态区域显隐（WIN-025）：写草稿 */
export function setAreaVisible(nodeId, visible) {
  if (!nodeId) return false
  const config = useConfigStore()
  const ok = config.setLeafVisible(nodeId, visible !== false)
  if (!ok) {
    useRuntimeStore().setHint(tr('hint.cannotHide'))
  }
  return ok
}

/** 「不允许隐藏」标记（UILAYOUT-2）：只约束直接隐藏，祖先隐藏连带不受限 */
export function setAreaHideLocked(nodeId, locked) {
  if (!nodeId) return false
  return useConfigStore().setNodeHideLocked(nodeId, locked === true)
}

/**
 * 运行态区域显隐（WIN-025）：按 `nodeId` 或 `viewKey` 切换 live 并落盘。
 * G-89 起作为内部命令 `toggle-area-visible` 的执行体（不再借 `publish-mq` 发内部主题）。
 * `nodeId` 支持**叶子与容器**：容器隐藏 = 整棵子树不显示（如「任务树 + 任务详情」整块显隐）。
 */
export function toggleAreaVisible({ nodeId, viewKey } = {}) {
  const config = useConfigStore()
  const runtime = useRuntimeStore()
  if (nodeId) {
    const node = findNodeInDoc(config.live, nodeId)
    if (!node) return false
    const ok = config.setLiveLeafVisible(nodeId, node.visible === false)
    if (!ok) runtime.setHint(tr('hint.keepOneVisible'))
    return ok
  }
  if (viewKey) {
    const ok = config.toggleLiveLeafByView(viewKey)
    if (!ok) runtime.setHint(tr('hint.noSuchArea'))
    return ok
  }
  return false
}

/**
 * 运行态显隐的**幂等设置**（layout v10 MQ `layout-area-visible` 用）：
 * 与 toggle 不同，`visible` 是目标状态，重复消息不会来回翻转。
 */
export function setLiveAreaVisible({ nodeId, viewKey } = {}, visible) {
  const config = useConfigStore()
  const runtime = useRuntimeStore()
  let id = nodeId
  if (!id && viewKey) {
    const leaf = collectDocLeaves(config.live).find(
      (l) => l.view?.viewKey === viewKey || (l.tabs ?? []).some((t) => t.viewKey === viewKey),
    )
    id = leaf?.id
  }
  if (!id) return false
  const ok = config.setLiveLeafVisible(id, visible !== false)
  if (!ok) runtime.setHint(tr('hint.keepOneVisible'))
  return ok
}

export function setAreaToolbar(nodeId, patch) {
  useConfigStore().setAreaToolbar(nodeId, { toolbarId: patch?.toolbarId ?? null, position: patch?.position })
}

export function setDrawerToolbar(drawerId, patch) {
  useConfigStore().setDrawerToolbar(drawerId, {
    toolbarId: patch?.toolbarId,
    toolbarPosition: patch?.toolbarPosition ?? patch?.position,
  })
}

export function swapArea(nodeId, delta) {
  useConfigStore().swapSibling(nodeId, delta)
}

/* ── 栏条目 / 菜单树 ──────────────────────────────── */

export function addBarItem(bar, kind, zone = 'left') {
  const config = useConfigStore()
  const id = config.addBarItem(bar, kind, zone)
  useEditStore().selectBarItem(bar, id)
}

export function removeBarItem(bar, id) {
  const config = useConfigStore()
  const edit = useEditStore()
  const wasSelected = edit.selectedBarItem[bar] === id
  config.removeBarItem(bar, id)
  // 原为 `watch(items)` 的「删除后兜底选中」—— 改为动作内一处收敛（§4.2 禁 watch）
  if (wasSelected) edit.selectBarItem(bar, config.barList(bar)[0]?.id ?? '')
}

export function moveBarItem(bar, id, delta) {
  useConfigStore().moveBarItem(bar, id, delta)
}

export function setBarItemZone(bar, id, zone) {
  useConfigStore().setBarItemZone(bar, id, zone)
}

export function selectBarItem(bar, id) {
  useEditStore().selectBarItem(bar, id)
}

export function setBarSize(bar, size) {
  useConfigStore().setBarSize(bar, size)
}

export function setBarBackground(bar, color) {
  useConfigStore().setBarBackground(bar, color)
}

export function setZoneBackground(bar, zone, color) {
  useConfigStore().setZoneBackground(bar, zone, color)
}

export function setNodeBackground(nodeId, color) {
  useConfigStore().setNodeBackground(nodeId, color)
}

/* ── 命名布局库（v10）：布局段 / 子布局引用 / 页签显示模式 ─────────── */

export function addLayout(name, id) {
  return useConfigStore().addLayout(name, id)
}

export function renameLayoutId(oldId, newId) {
  return useConfigStore().renameLayoutId(oldId, newId)
}

export function setLayoutName(id, name) {
  useConfigStore().setLayoutName(id, name)
}

export function deleteLayout(id) {
  return useConfigStore().deleteLayout(id)
}

export function duplicateLayout(id, newId, name) {
  return useConfigStore().duplicateLayout(id, newId, name)
}

export function setDrawerLayoutRef(drawerId, layoutId) {
  useConfigStore().setDrawerLayoutRef(drawerId, layoutId)
}

export function setNodeLayoutRef(nodeId, layoutId) {
  useConfigStore().setNodeLayoutRef(nodeId, layoutId)
}

export function setTabLayoutRef(nodeId, index, layoutId) {
  useConfigStore().setTabLayoutRef(nodeId, index, layoutId)
}

export function setAreaLazyTabs(nodeId, lazy) {
  useConfigStore().setLeafLazyTabs(nodeId, lazy)
}

export function setAreaTabLabelMode(nodeId, mode) {
  useConfigStore().setAreaTabLabelMode(nodeId, mode)
}

export function setAreaTabBarCommands(nodeId, commands) {
  useConfigStore().setLeafTabBarCommands(nodeId, commands)
}

export function addMenuNode(bar, itemId, parentId, sub) {
  const config = useConfigStore()
  const id = config.addMenuNode(bar, itemId, parentId, sub)
  if (id) useEditStore().selectMenuNode(id)
}

export function removeMenuNode(bar, itemId, nodeId) {
  useConfigStore().removeMenuNode(bar, itemId, nodeId)
}

export function moveMenuNode(bar, itemId, nodeId, delta) {
  useConfigStore().moveMenuNode(bar, itemId, nodeId, delta)
}

export function selectMenuNode(nodeId) {
  useEditStore().selectMenuNode(nodeId ?? '')
}

export function setMenuNodeSub(bar, itemId, nodeId, sub) {
  useConfigStore().setMenuNodeSub(bar, itemId, nodeId, sub)
}

/* ── 抽屉 ─────────────────────────────────────────── */

export function addDrawer() {
  const id = useConfigStore().addDrawer()
  useEditStore().selectDrawer(id)
}

export function removeDrawer(id) {
  const config = useConfigStore()
  const edit = useEditStore()
  const wasSelected = edit.selectedDrawerId === id
  config.removeDrawer(id)
  // 原为 `watch(drawers)` 的兜底选中（immediate）—— 改为动作内收敛 + 组件 onMounted 兜底
  if (wasSelected) edit.selectDrawer(config.drawers[0]?.id ?? '')
}

export function moveDrawer(id, delta) {
  useConfigStore().moveDrawer(id, delta)
}

export function selectDrawer(id) {
  useEditStore().selectDrawer(id ?? '')
}

/* ── 具名自定义工具栏 ─────────────────────────────── */

export function addToolbar(label) {
  const config = useConfigStore()
  const edit = useEditStore()
  const id = config.addToolbar(label)
  edit.selectToolbar(id)
  edit.selectBarItem(`custom:${id}`, '')
}

export function moveToolbar(id, delta) {
  useConfigStore().moveToolbar(id, delta)
}

export function selectToolbar(id) {
  const edit = useEditStore()
  edit.selectToolbar(id ?? '')
  if (id) edit.selectBarItem(`custom:${id}`, '')
}

export function patchToolbar(id, patch) {
  useConfigStore().patchToolbar(id, patch)
}

export function removeToolbar(id) {
  const config = useConfigStore()
  const edit = useEditStore()
  const ok = config.removeToolbar(id)
  if (ok && edit.selectedToolbarId === id) {
    const next = config.toolbars[0]?.id ?? ''
    edit.selectToolbar(next)
    if (next) edit.selectBarItem(`custom:${next}`, '')
  }
}

/* ── 纯 UI：变量 / 下拉 / 右键菜单 ────────────────── */

export function setKeyValue(key, value) {
  if (key) useKeysStore().setValue(key, value ?? '')
}

/** 下拉开合：`open === true` = hover 展开（要求打开）；缺省 = click 切换语义 */
export function toggleDropdown(key, keep = [], open = false) {
  if (!key) return
  useEditStore().toggleDropdown(key, keep, open === true)
}

export function closeAllDropdowns() {
  useEditStore().closeDropdowns()
}

/** 区域右键菜单：按 action 执行设计态编辑动作 */
export function runContextMenuAction(action, nodeId) {
  const config = useConfigStore()
  const edit = useEditStore()
  const id = nodeId || edit.contextMenu.nodeId
  edit.closeContextMenu()
  switch (action) {
    case 'split-row':
      config.split(id, 'row')
      break
    case 'split-column':
      config.split(id, 'column')
      break
    case 'add-area':
      config.addLeafToSplit(id)
      break
    case 'remove-area':
      config.removeLeaf(id)
      break
    case 'swap-prev':
      config.swapSibling(id, -1)
      break
    case 'swap-next':
      config.swapSibling(id, 1)
      break
    case 'toggle-visible': {
      // 设计态右键：改草稿（保存后生效）
      const leaf = findLeafInDoc(config.draft, id)
      if (leaf) config.setLeafVisible(id, leaf.visible === false)
      break
    }
    case 'open-settings':
      edit.openEditor('layout')
      edit.select(id)
      break
    default:
      break
  }
}

export function closeContextMenu() {
  useEditStore().closeContextMenu()
}
