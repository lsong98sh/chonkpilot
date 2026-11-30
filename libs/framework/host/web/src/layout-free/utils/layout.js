let seq = 0

export function uid(prefix = 'n') {
  seq += 1
  return `${prefix}_${Date.now().toString(36)}${seq.toString(36)}`
}

export function createLeaf(view = null, title = '') {
  return { id: uid('leaf'), type: 'leaf', title, view }
}

/** direction: 'row'（左右分割） | 'column'（上下分割） */
export function createSplit(direction, children) {
  const size = children.length ? 1 / children.length : 1
  return {
    id: uid('split'),
    type: 'split',
    direction,
    sizes: children.map(() => size),
    children,
  }
}

export function isLeaf(node) {
  return !!node && node.type === 'leaf'
}

export function isSplit(node) {
  return !!node && node.type === 'split'
}

/** 深度优先遍历 */
export function walk(node, fn) {
  if (!node) return
  fn(node)
  if (isSplit(node)) node.children.forEach((c) => walk(c, fn))
}

export function collectLeaves(node) {
  const out = []
  walk(node, (n) => {
    if (isLeaf(n)) out.push(n)
  })
  return out
}

export function findNode(root, id) {
  if (!root || !id) return null
  if (root.id === id) return root
  if (isSplit(root)) {
    for (const child of root.children) {
      const found = findNode(child, id)
      if (found) return found
    }
  }
  return null
}

export function findLeaf(root, id) {
  if (!id) return null
  const node = findNode(root, id)
  return node && isLeaf(node) ? node : null
}

export function findParent(root, id) {
  if (isSplit(root)) {
    if (root.children.some((c) => c.id === id)) return root
    for (const child of root.children) {
      const found = findParent(child, id)
      if (found) return found
    }
  }
  return null
}

/** 从根到目标节点的路径（含目标节点） */
export function pathTo(root, id) {
  if (!root) return []
  if (root.id === id) return [root]
  if (isSplit(root)) {
    for (const child of root.children) {
      const sub = pathTo(child, id)
      if (sub.length) return [root, ...sub]
    }
  }
  return []
}

/**
 * 把 targetId 所在区域一分为二（就地修改传入的树，并返回新的根）。
 * - 目标是叶子：替换为一个 split 容器，产生两个区。
 * - 目标是容器：统一方向后追加一个新区域。
 * 返回新产生的区域 id；未找到目标时 newLeafId 为 null。
 */
export function splitNode(root, targetId, direction = 'row') {
  const newLeaf = createLeaf(null, '')
  let created = false

  /** 在树中查找目标并替换，返回替换后的节点（可能被包装成新容器） */
  const visit = (node) => {
    if (!node) return node
    if (node.id === targetId) {
      created = true
      if (isSplit(node)) {
        node.children.push(newLeaf)
        node.direction = direction
        node.sizes = rebalance(node.children.length)
        return node
      }
      return createSplit(direction, [node, newLeaf])
    }
    if (isSplit(node)) {
      for (let i = 0; i < node.children.length; i += 1) {
        const before = node.children[i]
        const after = visit(before)
        if (created) {
          if (after !== before) node.children[i] = after
          return node
        }
      }
    }
    return node
  }

  const nextRoot = visit(root)
  return { root: created ? nextRoot : root, newLeafId: created ? newLeaf.id : null }
}

function rebalance(count) {
  return Array.from({ length: count }, () => 1 / count)
}

/**
 * 删除区域；容器只剩一个子节点时自动塌陷。
 * 返回新的根；目标不存在时原样返回。
 */
export function removeNode(root, id) {
  if (!root) return root
  if (root.id === id) return null
  if (!isSplit(root)) return root

  const idx = root.children.findIndex((c) => c.id === id)
  if (idx >= 0) {
    root.children.splice(idx, 1)
    root.sizes = rebalance(root.children.length)
    if (root.children.length === 1) return root.children[0]
    if (root.children.length === 0) return null
    return root
  }

  for (let i = 0; i < root.children.length; i += 1) {
    const before = root.children[i]
    const after = removeNode(before, id)
    if (after === before) continue
    if (after === null) {
      root.children.splice(i, 1)
      root.sizes = rebalance(root.children.length)
      if (root.children.length === 1) return root.children[0]
      if (root.children.length === 0) return null
      return root
    }
    root.children[i] = after
    return root
  }
  return root
}

/** 找到所有承载指定 view 的区域（默认自由 tabs 区） */
export function findTabsHosts(root, viewKey = 'free-tabs') {
  return collectLeaves(root).filter((l) => l.view?.viewKey === viewKey)
}

/* ── 视图池 key 收集（纯函数；不 import stores/viewPool 避免环）────── */

/**
 * 视图池统一 key = `${viewKey}|${instanceKey ?? ''}`。
 * 与 `stores/viewPool.js#viewPoolKey` 同口径；在此自拼是为了让 utils 保持零依赖。
 */
export function poolKeyOf(viewKey, instanceKey) {
  return `${viewKey || ''}|${instanceKey ?? ''}`
}

/**
 * 收集布局树里会进入视图池的 key：`leaf.view` + `leaf.tabs[]`。
 * 允许传入已有 `out` 累积（去重），也允许自定义 `keyOf(viewKey, instanceKey)`。
 */
export function collectViewKeys(root, out = [], keyOf = poolKeyOf) {
  const add = (ref) => {
    // 内容由子布局（layoutId）承载 → 该 viewKey 只是页签身份，不参与视图池
    if (!ref || !ref.viewKey || ref.layoutId) return
    const key = keyOf(ref.viewKey, ref.instanceKey)
    if (!out.includes(key)) out.push(key)
  }
  walk(root, (node) => {
    if (!isLeaf(node)) return
    add(node.view)
    if (Array.isArray(node.tabs)) node.tabs.forEach(add)
  })
  return out
}

/** 栏条目（含菜单 children 递归）里的 `kind:'view'` 条目 → 池 key */
function collectBarItemViewKeys(items, out, keyOf) {
  for (const item of Array.isArray(items) ? items : []) {
    if (!item) continue
    if (item.kind === 'view' && item.viewKey) {
      const key = keyOf(item.viewKey, item.instanceKey)
      if (!out.includes(key)) out.push(key)
    }
    if (Array.isArray(item.children)) collectBarItemViewKeys(item.children, out, keyOf)
  }
  return out
}

/** 栏对象（或旧数组形态）的条目 */
function barItems(bar) {
  return Array.isArray(bar) ? bar : bar?.items
}

/**
 * 收集整个布局文档里会进入视图池的 view key（去重，返回 string[]）：
 *   - `doc.layout` 树（leaf.view / leaf.tabs）
 *   - `doc.topToolbar.items` / `doc.statusbar.items`（kind='view'；菜单 children 递归）
 *   - `doc.toolbars[].items`（同上）
 *   - `doc.drawers[].tabs[]`
 */
export function collectDocViewKeys(doc, keyOf = poolKeyOf) {
  const out = []
  if (!doc || typeof doc !== 'object') return out
  // v10：主 + 被引用的子布局（递归、去重）；未引用的库布局不保活。
  for (const root of reachableLayoutRoots(doc)) collectViewKeys(root, out, keyOf)
  collectBarItemViewKeys(barItems(doc.topToolbar), out, keyOf)
  collectBarItemViewKeys(barItems(doc.statusbar), out, keyOf)
  for (const toolbar of Array.isArray(doc.toolbars) ? doc.toolbars : []) {
    collectBarItemViewKeys(toolbar?.items, out, keyOf)
  }
  for (const drawer of Array.isArray(doc.drawers) ? doc.drawers : []) {
    for (const tab of Array.isArray(drawer?.tabs) ? drawer.tabs : []) {
      if (!tab || !tab.viewKey || tab.layoutId) continue
      const key = keyOf(tab.viewKey, tab.instanceKey)
      if (!out.includes(key)) out.push(key)
    }
  }
  return out
}

export function cloneTree(value) {
  return JSON.parse(JSON.stringify(value))
}

/* ═══════════════════════════════════════════════════════════════
 * 命名布局库（v10，2026-11-30）
 *
 *   doc.layouts    = { [layoutId]: { name, root } }   // 子布局库（不含 main）
 *   doc.mainLayoutId = 主布局 id（doc.layout 是它的权威树）
 *   节点/页签/抽屉可选 `layoutId` 引用子布局（每处 XOR；同一子布局至多引用一次）。
 *
 * 这里只放**纯函数**（无 store 依赖），渲染/编辑/校验共用。
 * ═══════════════════════════════════════════════════════════════ */

/** 子布局根：`doc.layouts[layoutId].root`；不存在 → null */
export function layoutRootOf(doc, layoutId) {
  if (!doc || !layoutId) return null
  const entry = doc.layouts && doc.layouts[layoutId]
  return entry && entry.root ? entry.root : null
}

/** 节点内容引用：`node.layoutId` → 子布局根；也接受页签/抽屉对象 */
export function referencedLayoutRoot(doc, ref) {
  return ref && ref.layoutId ? layoutRootOf(doc, ref.layoutId) : null
}

/** 主布局根（doc.layout 为权威；缺省回落 mainLayoutId 指针） */
export function mainLayoutRoot(doc) {
  if (!doc) return null
  return doc.layout || layoutRootOf(doc, doc.mainLayoutId)
}

/** 遍历一个布局根，并**跟随 layoutId 引用**（按引用去重；防环 + 深度上限） */
export function walkResolved(root, fn, doc, state = { seen: new Set(), depth: 0, maxDepth: 32 }) {
  if (!root) return
  const node = referencedLayoutRoot(doc, root) || root
  if (root.layoutId) {
    if (state.seen.has(root.layoutId)) return
    state.seen.add(root.layoutId)
  }
  if (state.depth > state.maxDepth) return
  fn(node, root)
  if (!isSplit(node)) return
  const next = { seen: state.seen, depth: state.depth + 1, maxDepth: state.maxDepth }
  for (const child of node.children || []) walkResolved(child, fn, doc, next)
}

/** 收集可达布局根（main + 被引用子布局，递归；去重，防环） */
export function reachableLayoutRoots(doc) {
  const out = []
  const seenLayouts = new Set()
  const visitRoot = (root, depth) => {
    if (!root || depth > 32) return
    out.push(root)
    walk(root, (node) => {
      const refs = []
      if (node && node.layoutId) refs.push(node)
      if (Array.isArray(node?.tabs)) refs.push(...node.tabs.filter((t) => t && t.layoutId))
      for (const ref of refs) {
        if (seenLayouts.has(ref.layoutId)) continue
        const sub = layoutRootOf(doc, ref.layoutId)
        if (!sub) continue
        seenLayouts.add(ref.layoutId)
        visitRoot(sub, depth + 1)
      }
      // 抽屉在 doc 层，不在此树内
    })
  }
  visitRoot(mainLayoutRoot(doc), 0)
  for (const drawer of Array.isArray(doc?.drawers) ? doc.drawers : []) {
    for (const ref of [drawer, ...(Array.isArray(drawer?.tabs) ? drawer.tabs : [])]) {
      if (!ref || !ref.layoutId || seenLayouts.has(ref.layoutId)) continue
      const sub = layoutRootOf(doc, ref.layoutId)
      if (!sub) continue
      seenLayouts.add(ref.layoutId)
      visitRoot(sub, 1)
    }
  }
  return out
}

/** 文档可达叶子（含子布局引用；同一根只走一次） */
export function collectDocLeaves(doc) {
  const out = []
  for (const root of reachableLayoutRoots(doc)) {
    walk(root, (n) => {
      if (isLeaf(n)) out.push(n)
    })
  }
  return out
}

/** 在文档可达树中找节点（不跟随 layoutId 进入子布局内部） */
export function findNodeInDoc(doc, id) {
  if (!id) return null
  for (const root of reachableLayoutRoots(doc)) {
    const found = findNode(root, id)
    if (found) return found
  }
  return null
}

export function findLeafInDoc(doc, id) {
  const node = findNodeInDoc(doc, id)
  return node && isLeaf(node) ? node : null
}

export function findParentInDoc(doc, id) {
  for (const root of reachableLayoutRoots(doc)) {
    const found = findParent(root, id)
    if (found) return found
  }
  return null
}

/** 文档中所有 leaf/tab/drawer 的 layoutId 引用清单（用于改名级联/校验） */
export function collectLayoutRefs(doc) {
  const out = [] // { layoutId, holder, kind: 'node'|'tab'|'drawer' }
  const visitNode = (node) => {
    if (!node) return
    if (node.layoutId) out.push({ layoutId: node.layoutId, holder: node, kind: 'node' })
    if (Array.isArray(node.tabs)) {
      for (const tab of node.tabs) {
        if (tab && tab.layoutId) out.push({ layoutId: tab.layoutId, holder: tab, kind: 'tab' })
      }
    }
    if (isSplit(node)) (node.children || []).forEach(visitNode)
  }
  visitNode(mainLayoutRoot(doc))
  for (const entry of Object.values((doc && doc.layouts) || {})) visitNode(entry?.root)
  for (const drawer of Array.isArray(doc?.drawers) ? doc.drawers : []) {
    if (drawer && drawer.layoutId) out.push({ layoutId: drawer.layoutId, holder: drawer, kind: 'drawer' })
    if (Array.isArray(drawer?.tabs)) {
      for (const tab of drawer.tabs) {
        if (tab && tab.layoutId) out.push({ layoutId: tab.layoutId, holder: tab, kind: 'tab' })
      }
    }
  }
  return out
}

/** 布局 id → 引用次数 */
export function layoutUsageCount(doc) {
  const map = new Map()
  for (const ref of collectLayoutRefs(doc)) map.set(ref.layoutId, (map.get(ref.layoutId) || 0) + 1)
  return map
}

const LAYOUT_ID_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/

/** 校验布局 id 字面量（创建/改名用；返回错误文案或 ''） */
export function validateLayoutId(id) {
  if (!id) return '布局 id 不能为空'
  if (!LAYOUT_ID_RE.test(id)) return '布局 id 只能用小写字母/数字/-/_，1–64 字符，且首字符为字母或数字'
  return ''
}

/**
 * 校验命名布局图：悬空引用 / 环 / 重复引用 / 重复节点 id / 非法 id。
 * @returns {{ok:boolean, errors:string[]}}
 */
export function validateLayoutGraph(doc) {
  const errors = []
  const layouts = (doc && doc.layouts) || {}
  for (const [id, entry] of Object.entries(layouts)) {
    const bad = validateLayoutId(id)
    if (bad) errors.push(bad)
    if (!entry || !entry.root) errors.push(`布局 ${id} 缺少 root`)
  }
  if (doc && doc.mainLayoutId && !mainLayoutRoot(doc)) errors.push(`mainLayoutId 指向不存在的布局：${doc.mainLayoutId}`)

  const ids = new Set()
  const scanIds = (node, layoutId) => {
    if (!node) return
    if (node.id) {
      if (ids.has(node.id)) errors.push(`节点 id 重复：${node.id}（布局 ${layoutId || 'main'}）`)
      ids.add(node.id)
    }
    if (node.layoutId) {
      if (!layoutRootOf(doc, node.layoutId)) errors.push(`引用不存在的布局：${node.layoutId}`)
    }
    if (Array.isArray(node.tabs)) {
      for (const tab of node.tabs) {
        if (tab && tab.layoutId && !layoutRootOf(doc, tab.layoutId)) {
          errors.push(`页签引用不存在的布局：${tab.layoutId}`)
        }
      }
    }
    if (isSplit(node)) (node.children || []).forEach((c) => scanIds(c, layoutId))
  }
  scanIds(mainLayoutRoot(doc), 'main')
  for (const [id, entry] of Object.entries(layouts)) scanIds(entry?.root, id)
  for (const drawer of Array.isArray(doc?.drawers) ? doc.drawers : []) {
    if (drawer && drawer.layoutId && !layoutRootOf(doc, drawer.layoutId)) {
      errors.push(`抽屉引用不存在的布局：${drawer.layoutId}`)
    }
    for (const tab of Array.isArray(drawer?.tabs) ? drawer.tabs : []) {
      if (tab && tab.layoutId && !layoutRootOf(doc, tab.layoutId)) {
        errors.push(`抽屉页签引用不存在的布局：${tab.layoutId}`)
      }
    }
  }

  // 环检测：从每个布局根出发跟随引用
  const visit = (root, stack, depth) => {
    if (!root) return
    if (depth > 32) {
      errors.push('布局引用深度超过 32')
      return
    }
    walk(root, (node) => {
      const refs = []
      if (node && node.layoutId) refs.push(node.layoutId)
      if (Array.isArray(node?.tabs)) refs.push(...node.tabs.filter((t) => t && t.layoutId).map((t) => t.layoutId))
      for (const id of refs) {
        if (!layoutRootOf(doc, id)) continue
        if (stack.includes(id)) {
          errors.push(`布局引用成环：${[...stack, id].join(' → ')}`)
          continue
        }
        visit(layoutRootOf(doc, id), [...stack, id], depth + 1)
      }
    })
  }
  visit(mainLayoutRoot(doc), ['main'], 0)
  for (const id of Object.keys(layouts)) {
    if (!layoutRootOf(doc, id)) continue
    visit(layoutRootOf(doc, id), [id], 0)
  }

  // 同一子布局至多引用一次（运行时状态按 leaf id 全局键控）
  for (const [id, count] of layoutUsageCount(doc)) {
    if (count > 1) errors.push(`布局 ${id} 被引用 ${count} 次（当前版本最多 1 次）`)
  }
  return { ok: errors.length === 0, errors }
}

/** 把文档内所有指向 oldId 的引用改成 newId（改名级联；返回受影响数量） */
export function renameLayoutRefs(doc, oldId, newId) {
  if (!doc || !oldId || !newId || oldId === newId) return 0
  let n = 0
  const patch = (ref) => {
    if (ref && ref.layoutId === oldId) {
      ref.layoutId = newId
      n += 1
    }
  }
  const visitNode = (node) => {
    if (!node) return
    patch(node)
    if (Array.isArray(node.tabs)) node.tabs.forEach(patch)
    if (isSplit(node)) (node.children || []).forEach(visitNode)
  }
  visitNode(mainLayoutRoot(doc))
  for (const entry of Object.values(doc.layouts || {})) visitNode(entry?.root)
  for (const drawer of Array.isArray(doc.drawers) ? doc.drawers : []) {
    patch(drawer)
    if (Array.isArray(drawer.tabs)) drawer.tabs.forEach(patch)
  }
  if (doc.mainLayoutId === oldId) {
    doc.mainLayoutId = newId
    n += 1
  }
  return n
}
