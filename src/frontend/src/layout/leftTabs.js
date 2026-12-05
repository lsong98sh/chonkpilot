/**
 * 左侧导航 tab 激活（宿主适配层）。
 *
 * 背景：左侧 5 个视图（workspace / filetree / sessions / memory / extensions）由布局里的
 * 一个 fixed-tabs 叶子承载；既有业务入口仍发 `filetree-mode-select` / `sessions-open`
 * （工具栏会话按钮、扩展页子 tab、e2e）→ 本模块把**既有事件**翻译成「激活对应固定页签」，
 * 不新增消息主题、不让组件各自持有模式状态（模式真相源 = 布局 runtime.activeFixedTab）。
 */
import mq from '@ckfw/utils/mq.js'
import { getLayoutEngine } from '@ckfw/layout/index.js'
import { setFixedTab } from '@ckfw/layout-free/stores/actions.js'
import { useRuntimeStore } from '@ckfw/layout-free/stores/runtime.js'
import { tabKeyOf } from '@ckfw/layout-free/utils/regions.js'
import { EventNames } from '../events/event-names'

/** 旧 mode → viewKey（workspaces 是历史叫法；sessions 为恢复的会话列表视图）。 */
const MODE_TO_VIEW = {
  workspaces: 'workspace',
  workspace: 'workspace',
  project: 'filetree',
  filetree: 'filetree',
  sessions: 'sessions',
  memory: 'memory',
  extensions: 'extensions',
}

/**
 * 在**整份布局文档**（主布局 + 子布局库）里找第一个含目标 view 的 fixed-tabs 叶子。
 * v10 起「扩展」页签的内容在 `extension-layout` 子布局里，只扫主树会找不到。
 */
function findLeaf(viewKey) {
  const live = getLayoutEngine()?.state?.config?.live
  if (!live) return null
  const roots = [live.layout, ...Object.values(live.layouts ?? {}).map((e) => e?.root)].filter(Boolean)
  for (const root of roots) {
    const stack = [root]
    while (stack.length) {
      const node = stack.pop()
      if (!node) continue
      if (node.type === 'leaf') {
        const tabs = Array.isArray(node.tabs) ? node.tabs : []
        if (tabs.some((t) => t && t.viewKey === viewKey)) return node
        continue
      }
      if (Array.isArray(node.children)) stack.push(...node.children)
    }
  }
  return null
}

/** 激活某个 view 的固定页签（找不到承载叶子/页签 → false，不抛）。 */
export function activateLeftView(viewKey) {
  const leaf = findLeaf(viewKey)
  if (!leaf) return false
  const tab = (leaf.tabs || []).find((t) => t && t.viewKey === viewKey)
  if (!tab) return false
  setFixedTab(leaf.id, tabKeyOf(tab), tab)
  return true
}

/** 当前左侧导航激活的 viewKey（无记录 → 第一个页签）。 */
export function activeLeftViewKey() {
  const runtime = useRuntimeStore()
  const leaf = findLeaf('workspace')
  if (!leaf) return ''
  const raw = runtime.activeFixedTab[leaf.id]
  const active = (leaf.tabs || []).find((t) => tabKeyOf(t) === raw)
  // 页签身份取 viewKey（子布局页签也会保留 viewKey；纯子布局页签没有则回落到第一个）
  return active?.viewKey || (leaf.tabs || [])[0]?.viewKey || ''
}

/** 安装事件订阅（幂等由调用方保证；返回卸载函数）。 */
export function installLeftTabs() {
  const offs = [
    mq.on(EventNames.filetreeModeSelect, (d) => {
      const view = d && MODE_TO_VIEW[d.mode]
      if (view) activateLeftView(view)
      // 扩展区内部 5 个子页签（知识/技能/工具/命令/智能体）现在由 extension-layout 承载：
      // 既有 `filetree-mode-select{ext}` 继续可用 → 激活对应固定页签。
      if (d && d.ext) activateLeftView(`ext-${d.ext}`)
    }),
    mq.on(EventNames.sessionsOpen, () => activateLeftView('sessions')),
    // 旧分段时代的「模式切换」：保持 工作区 ↔ 扩展 循环语义。
    mq.on(EventNames.filetreeModeToggle, () => {
      activateLeftView(activeLeftViewKey() === 'workspace' ? 'extensions' : 'workspace')
    }),
  ]
  return () => {
    for (const off of offs) {
      if (typeof off === 'function') off()
    }
  }
}
