/**
 * 布局 MQ 控制面（layout v10，2026-11-30）。
 *
 * 边界（对 G-89 的修订）：
 *   · 布局**内部**交互（组件 ↔ store）仍然直调域动作，不走 MQ；
 *   · 本文件是布局对外暴露的**控制面**：其他模块 / 插件 / 同项目其它窗口用 MQ
 *     激活页签、显隐区域、开合抽屉、打开菜单、执行命令；
 *   · 布局 → 外部观察者的运行态变化经 `layout-state` 发出（`deps.stateNotify` 注入）。
 *
 * 作用域：schema 标注 `frontend-local` → 生成器给出 `scope: 'instance'`
 * （同项目跨窗口；不跨项目进程）。
 */
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../events/event-names'
import { useConfigStore } from '@ckfw/layout-free/stores/config.js'
import { useEditStore } from '@ckfw/layout-free/stores/edit.js'
import { useRuntimeStore } from '@ckfw/layout-free/stores/runtime.js'
import {
  closeDrawer,
  closeTab,
  closeTabsMode,
  openDrawer,
  openTabs,
  setFixedTab,
  activateTab,
  setLiveAreaVisible,
  toggleDrawer,
} from '@ckfw/layout-free/stores/actions.js'
import { runCommand } from '@ckfw/layout-free/utils/commands.js'
import { collectDocLeaves } from '@ckfw/layout-free/utils/layout.js'
import { regionKind, tabKeyOf } from '@ckfw/layout-free/utils/regions.js'

/** 按 payload 定位目标区域（叶子）：leaf_id > tab_id/tab_key > layout_id > view_key > 当前激活区域 */
function resolveLeaf(p) {
  const config = useConfigStore()
  const runtime = useRuntimeStore()
  const leaves = collectDocLeaves(config.live)
  if (p.leaf_id) return leaves.find((l) => l.id === p.leaf_id) ?? null
  // 按页签可读 id / 稳定 key 反查承载容器（2026-11-30）：
  // 先查配置里的页签（固定 / 自由容器预置 / 抽屉），再查自由容器运行期装入的页签。
  if (p.tab_id || p.tab_key) {
    const match = (t) => (p.tab_id ? t.tabId === p.tab_id : tabKeyOf(t) === p.tab_key)
    const preset = leaves.find((l) => (l.tabs ?? []).some(match))
    if (preset) return preset
    for (const l of leaves) {
      if (regionKind(l) !== 'free-tabs') continue
      if (runtime.tabsOf(l.id).some(match)) return l
    }
    return null // 指定了页签但定位不到：fail-closed，不回落当前区域
  }
  if (p.layout_id) {
    return (
      leaves.find(
        (l) => l.layoutId === p.layout_id || (l.tabs ?? []).some((t) => t.layoutId === p.layout_id),
      ) ?? null
    )
  }
  if (p.view_key) {
    return (
      leaves.find(
        (l) =>
          l.view?.viewKey === p.view_key ||
          (l.tabs ?? []).some((t) => t.viewKey === p.view_key && !t.layoutId),
      ) ?? null
    )
  }
  return (
    leaves.find((l) => l.id === runtime.activeLeafId) ??
    leaves.find((l) => regionKind(l) === 'free-tabs') ??
    null
  )
}

/** 在固定容器的 tabs 里定位下标（tab_id > tab_key > layout_id > view_key(+instance_key) > index） */
function fixedIndex(leaf, p) {
  const tabs = leaf?.tabs ?? []
  if (p.tab_id) return tabs.findIndex((t) => t.tabId === p.tab_id)
  if (p.tab_key) return tabs.findIndex((t) => tabKeyOf(t) === p.tab_key)
  if (p.layout_id) return tabs.findIndex((t) => t.layoutId === p.layout_id)
  if (p.view_key) {
    return tabs.findIndex(
      (t) =>
        t.viewKey === p.view_key &&
        (p.instance_key === undefined || (t.instanceKey ?? '') === (p.instance_key ?? '')),
    )
  }
  if (Number.isInteger(p.index)) return p.index
  return -1
}

function onTabActivate(p = {}) {
  const leaf = resolveLeaf(p)
  if (!leaf) return
  if (leaf.kind === 'free-tabs') {
    const list = useRuntimeStore().tabsOf(leaf.id)
    const hit = list.find((t) => {
      if (p.tab_id) return t.tabId === p.tab_id
      if (p.tab_key) return tabKeyOf(t) === p.tab_key
      if (p.layout_id) return t.layoutId === p.layout_id
      if (p.view_key) {
        return (
          t.viewKey === p.view_key &&
          (p.instance_key === undefined || (t.instanceKey ?? '') === (p.instance_key ?? ''))
        )
      }
      return Number.isInteger(p.index) && list[p.index] === t
    })
    if (hit) activateTab(leaf.id, hit.tabId)
    return
  }
  const idx = fixedIndex(leaf, p)
  const tab = leaf.tabs?.[idx]
  if (tab) setFixedTab(leaf.id, tabKeyOf(tab), tab)
}

function onTabOpen(p = {}) {
  if (!p.view_key && !p.layout_id) return
  openTabs({
    targetLeafId: p.target_leaf_id ?? null,
    viewKey: p.view_key,
    instanceKey: p.instance_key ?? null,
    layoutId: p.layout_id,
    label: p.label ?? '',
  })
}

function onTabClose(p = {}) {
  const leaf = resolveLeaf(p)
  if (!leaf) return
  const mode = p.mode || 'this'
  if (leaf.kind === 'free-tabs') {
    const runtime = useRuntimeStore()
    const list = runtime.tabsOf(leaf.id)
    const tab = p.tab_id
      ? list.find((t) => t.tabId === p.tab_id)
      : p.tab_key
        ? list.find((t) => tabKeyOf(t) === p.tab_key)
        : mode === 'this'
          ? runtime.activeTabOf(leaf.id)
          : null
    if (mode === 'all') {
      runtime.closeTabs(leaf.id, '', 'all')
    } else if (tab) {
      if (mode === 'this') closeTab({ scope: 'free', ownerId: leaf.id, key: tab.tabId })
      else closeTabsMode(mode, { scope: 'free', ownerId: leaf.id, key: tab.tabId })
    }
    return
  }
  const idx = fixedIndex(leaf, p)
  const tab = leaf.tabs?.[idx]
  if (!tab) return
  if (mode === 'all') closeTabsMode('all', { scope: 'fixed', ownerId: leaf.id, key: '' })
  else if (mode === 'this') closeTab({ scope: 'fixed', ownerId: leaf.id, key: tabKeyOf(tab) })
  else closeTabsMode(mode, { scope: 'fixed', ownerId: leaf.id, key: tabKeyOf(tab) })
}

function onAreaVisible(p = {}) {
  setLiveAreaVisible({ nodeId: p.node_id, viewKey: p.view_key }, p.visible === true)
}

function onDrawer(p = {}) {
  if (!p.drawer_id) return
  const action = p.action || 'toggle'
  if (action === 'open') openDrawer({ drawerId: p.drawer_id })
  else if (action === 'close') closeDrawer(p.drawer_id)
  else toggleDrawer(p.drawer_id)
}

function onMenuOpen(p = {}) {
  if (!p.bar_key || !p.item_id) return
  const config = useConfigStore()
  const item = config.barList(p.bar_key).find((i) => i.id === p.item_id)
  if (!item || item.kind !== 'menu') return
  useEditStore().toggleDropdown(`bar-${p.item_id}`, [], true)
}

function onCommand(p = {}) {
  runCommand(p)
}

/** 安装控制面订阅（幂等由调用方保证）；返回卸载函数。 */
export function installLayoutMq() {
  const offs = [
    mq.on(EventNames.layoutTabActivate, onTabActivate),
    mq.on(EventNames.layoutTabOpen, onTabOpen),
    mq.on(EventNames.layoutTabClose, onTabClose),
    mq.on(EventNames.layoutAreaVisible, onAreaVisible),
    mq.on(EventNames.layoutDrawer, onDrawer),
    mq.on(EventNames.layoutMenuOpen, onMenuOpen),
    mq.on(EventNames.layoutCommand, onCommand),
  ]
  return () => {
    for (const off of offs) if (typeof off === 'function') off()
  }
}