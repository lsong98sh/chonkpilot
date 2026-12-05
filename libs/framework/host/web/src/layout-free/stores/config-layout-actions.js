import { cloneTree, collectDocLeaves, createLeaf, findLeafInDoc, findNodeInDoc, isSplit, removeNode, splitNode, validateLayoutId, renameLayoutRefs } from '../utils/layout'
import { isTabsContainer, sortPinnedFirst, TAB_LABEL_MODES } from '../utils/regions'
import { normalizeSize } from '../utils/cssSize'
import { STORAGE_KEY, readStorage } from '../config/config-normalize'
import { saveLayoutDoc, tr, notifyLayoutState } from '../deps.js'
import { useRuntimeStore } from './runtime'

/** 是否存在「有效可见」叶子：自身可见且所有祖先可见（UILAYOUT-2）。 */
export function hasVisibleLeaf(node, ancestorVisible = true) {
  if (!node) return false
  const self = ancestorVisible && node.visible !== false
  if (!self) return false
  if (!isSplit(node)) return true
  return (node.children ?? []).some((c) => hasVisibleLeaf(c, self))
}

/** 文档内是否至少有一个有效可见叶子（含子布局 / 抽屉布局） */
export function hasVisibleLeafDoc(doc) {
  if (!doc) return false
  for (const node of [doc.layout]) if (hasVisibleLeaf(node)) return true
  for (const entry of Object.values(doc.layouts || {})) if (hasVisibleLeaf(entry?.root)) return true
  for (const d of doc.drawers || []) {
    if (d?.layoutId) {
      const root = doc.layouts?.[d.layoutId]?.root
      if (hasVisibleLeaf(root)) return true
    }
  }
  return false
}

/** 定位节点所在布局根（main 或子布局），返回可写引用。 */
function rootRefOf(doc, nodeId) {
  if (!doc || !nodeId) return null
  if (findNodeInDoc({ layout: doc.layout, layouts: {} }, nodeId)) {
    return { get: () => doc.layout, set: (v) => { doc.layout = v } }
  }
  for (const [id, entry] of Object.entries(doc.layouts || {})) {
    if (entry?.root && findNode(rootOnly(entry.root), nodeId)) {
      return { get: () => entry.root, set: (v) => { entry.root = v }, layoutId: id }
    }
  }
  return null
}

function rootOnly(root) {
  return { layout: root, layouts: {}, drawers: [] }
}

function findNode(root, id) {
  if (!root) return null
  if (root.id === id) return root
  if (isSplit(root)) {
    for (const c of root.children || []) {
      const hit = findNode(c, id)
      if (hit) return hit
    }
  }
  return null
}

export function createLayoutActions() {
  return {
    /* ---------------- 初始化 ---------------- */

    init() {
      const stored = readStorage()
      if (stored) {
        this.live = cloneTree(stored)
        this.draft = cloneTree(stored)
        this.savedJson = JSON.stringify(stored, null, 2)
      }
    },

    /**
     * 标记「草稿有未保存改动」。
     *
     * ⚠️ 这里**不再清空 messages**：以前任何一次 action（包括什么都没改的边界情况）
     * 都会顺手清掉上一次的校验错误，于是「保存被拦下」的错误列表会被随便一次点击抹掉，
     * 用户根本来不及看。错误信息的清空时机改到：save() 成功、revert()、resetAll()。
     */
    markDirty() {
      this.dirty = true
    },

    /* ---------------- 布局编辑 ---------------- */

    split(nodeId, direction) {
      const ref = rootRefOf(this.draft, nodeId)
      if (!ref) return
      ref.set(splitNode(ref.get(), nodeId, direction).root)
      this.markDirty()
    },

    addLeafToSplit(nodeId) {
      const node = findNodeInDoc(this.draft, nodeId)
      if (!node || !isSplit(node)) return
      const leaf = createLeaf(null, '')
      leaf.kind = 'single'
      node.children.push(leaf)
      const n = node.children.length
      node.sizes = Array.from({ length: n }, () => 1 / n)
      this.markDirty()
    },

    removeLeaf(nodeId) {
      const ref = rootRefOf(this.draft, nodeId)
      if (!ref) return
      const res = removeNode(ref.get(), nodeId)
      if (!res || (ref.layoutId && res === null)) {
        this.messages = ['至少保留一个区域，无法删除最后一个区域。']
        return
      }
      ref.set(res)
      this.markDirty()
    },

    /**
     * 写入某个容器的子区占比。
     * target: 'draft'（内容设置预览里拖 → 改草稿，保存后生效）
     *       | 'live' （首页运行态拖 → 直接改生效布局，拖拽结束由 saveLiveLayout 落盘）
     */
    setSplitSizes(nodeId, sizes, target = 'draft') {
      const node = findNodeInDoc(target === 'live' ? this.live : this.draft, nodeId)
      if (!node || !isSplit(node)) return
      node.sizes = sizes
      if (target === 'live') this.savedJson = JSON.stringify(this.live, null, 2)
      else this.markDirty()
    },

    /**
     * 运行态拖完分割条后落盘：把 live 配置写回（localStorage 兜底 + 宿主 `layout.free`）。
     * 不走 save()（那是编辑器的「校验 + 应用草稿」语义），但同样是配置持久化的出口。
     */
    saveLiveLayout() {
      this.savedJson = JSON.stringify(this.live, null, 2)
      try {
        localStorage.setItem(STORAGE_KEY, this.savedJson)
        this.dirty = false
      } catch {
        /* 忽略存储失败 */
      }
      // 宿主落库（§3.9 / P3③）：`gui.ui.save { layout: { free } }`；失败只提示，不阻断交互
      const wrote = saveLayoutDoc(this.live)
      if (wrote && typeof wrote.then === 'function') {
        wrote.then((r) => {
          if (r && r.ok === false) useRuntimeStore().setHint(tr('hint.layoutNotPersisted', { error: r.error || tr('hint.unknown') }))
        })
      }
    },

    setSplitDirection(nodeId, direction) {
      const node = findNodeInDoc(this.draft, nodeId)
      if (node && isSplit(node)) {
        node.direction = direction
        this.markDirty()
      }
    },

    setLeafTitle(nodeId, title) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf) return
      leaf.title = title || undefined
      this.markDirty()
    },

    /* ---------------- 命名布局库（v10） ---------------- */

    /** 新增子布局（id 可指定；缺省生成）；返回 id 或 '' */
    addLayout(name, id) {
      const lid = id || `layout-${Object.keys(this.draft.layouts || {}).length + 1}`
      const bad = validateLayoutId(lid)
      if (bad) { this.messages = [bad]; return '' }
      if (!this.draft.layouts) this.draft.layouts = {}
      if (this.draft.layouts[lid] || lid === this.draft.mainLayoutId) {
        this.messages = [`布局 id 已存在：${lid}`]
        return ''
      }
      const root = createLeaf(null, '')
      root.id = `${lid}_root`
      root.kind = 'single'
      this.draft.layouts[lid] = { name: name || lid, root }
      this.markDirty()
      return lid
    },

    /** 改名（id）：级联所有 layoutId 引用；主布局 id 也可改 */
    renameLayoutId(oldId, newId) {
      if (!oldId || !newId || oldId === newId) return false
      const bad = validateLayoutId(newId)
      if (bad) { this.messages = [bad]; return false }
      const isMain = oldId === this.draft.mainLayoutId
      if (!isMain && !this.draft.layouts?.[oldId]) return false
      if (newId === this.draft.mainLayoutId || this.draft.layouts?.[newId]) {
        this.messages = [`布局 id 已存在：${newId}`]
        return false
      }
      if (!isMain) {
        const entry = this.draft.layouts[oldId]
        delete this.draft.layouts[oldId]
        this.draft.layouts[newId] = entry
      }
      renameLayoutRefs(this.draft, oldId, newId)
      if (isMain) this.draft.mainLayoutId = newId
      this.markDirty()
      return true
    },

    setLayoutName(id, name) {
      const entry = this.draft.layouts?.[id]
      if (!entry) return
      entry.name = name || id
      this.markDirty()
    },

    /** 删除子布局（主布局 / 被引用 → 拒绝） */
    deleteLayout(id) {
      if (!id || id === this.draft.mainLayoutId) return false
      if (!this.draft.layouts?.[id]) return false
      const used = this.layoutUsage.get(id) ?? 0
      if (used > 0) { this.messages = [`布局「${id}」仍被引用，无法删除`]; return false }
      delete this.draft.layouts[id]
      this.markDirty()
      return true
    },

    /** 复制子布局为新 id */
    duplicateLayout(id, newId, name) {
      if (!id || !this.draft.layouts?.[id]) return ''
      const lid = newId || `${id}-copy`
      if (validateLayoutId(lid) || this.draft.layouts[lid] || lid === this.draft.mainLayoutId) return ''
      this.draft.layouts[lid] = { name: name || `${this.draft.layouts[id].name} 副本`, root: cloneTree(this.draft.layouts[id].root) }
      this.markDirty()
      return lid
    },

    /** 节点内容 = 子布局（split/leaf 均可用；空 = 恢复自带内容） */
    setNodeLayoutRef(nodeId, layoutId) {
      const node = findNodeInDoc(this.draft, nodeId)
      if (!node) return
      if (layoutId) {
        if (!this.draft.layouts?.[layoutId]) return
        node.layoutId = layoutId
      } else {
        delete node.layoutId
      }
      this.markDirty()
    },

    /** 页签内容 = 子布局 / 恢复 view */
    setTabLayoutRef(nodeId, index, layoutId) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs?.[index]) return
      const tab = leaf.tabs[index]
      if (layoutId) {
        if (!this.draft.layouts?.[layoutId]) return
        tab.layoutId = layoutId
        // viewKey 保留为页签身份（label / icon）；内容由 layoutId 决定
        tab.instanceKey = undefined
      } else {
        delete tab.layoutId
        if (!tab.viewKey) tab.viewKey = 'file-browser'
      }
      this.markDirty()
    },

    /** 懒挂载（首次激活前不挂载；激活后保活） */
    setLeafLazyTabs(nodeId, lazy) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !isTabsContainer(leaf)) return
      leaf.lazyTabs = lazy === true ? true : undefined
      this.markDirty()
    },

    /** 页签显示模式（both / icon / text） */
    setAreaTabLabelMode(nodeId, mode) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !isTabsContainer(leaf)) return
      leaf.tabLabelMode = TAB_LABEL_MODES.some((m) => m.value === mode) ? mode : 'both'
      this.markDirty()
    },

    /** 标签栏常驻图标命令（v10.1，2026-11-30）：区域级；空数组 = 清除 */
    setLeafTabBarCommands(nodeId, commands) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !isTabsContainer(leaf)) return
      leaf.tabBarCommands = Array.isArray(commands) && commands.length ? commands : undefined
      this.markDirty()
    },

    /* ---------------- 区域显隐（WIN-025 / UILAYOUT-2） ----------------
       语义：`visible === false` = 隐藏；缺省 / true = 可见。
       - 叶子与容器同权（容器隐藏 = 整棵子树不显示，子节点 visible 原样保留）
       - `hideLocked === true` → 禁止**直接**隐藏（祖先连带不受限）
       - 至少保留一个「有效可见」叶子（自身与所有祖先都可见）
       隐藏**不删除节点**（保活），只由渲染层 `v-show` + 尺寸过滤承担。 */

    /** 设计态：改草稿（保存后生效）；叶子 / 容器均可 */
    setLeafVisible(nodeId, visible) {
      return this.setNodeVisible(nodeId, visible, 'draft')
    },

    /** 显隐通用入口（target: draft | live） */
    setNodeVisible(nodeId, visible, target = 'draft') {
      const doc = target === 'live' ? this.live : this.draft
      const node = findNodeInDoc(doc, nodeId)
      if (!node) return false
      if (visible === false && node.hideLocked === true) return false
      const backup = node.visible
      node.visible = visible ? undefined : false
      if (!hasVisibleLeafDoc(doc)) {
        node.visible = backup
        this.messages = ['至少需要保留一个可见区域（全部隐藏时无法保存）。']
        return false
      }
      if (target === 'live') {
        this.saveLiveLayout()
        // 运行态显隐变化 → MQ `layout-state{kind:'area-visible'}`（跨窗口同步区域开合）
        notifyLayoutState('area-visible', { node_id: nodeId, visible: node.visible !== false })
      } else this.markDirty()
      return true
    },

    /** 运行态：直接改 live 并落盘 */
    setLiveLeafVisible(nodeId, visible) {
      return this.setNodeVisible(nodeId, visible, 'live')
    },

    /** 设计态：设置「不允许隐藏」标记（叶子 / 容器均可） */
    setNodeHideLocked(nodeId, locked) {
      const node = findNodeInDoc(this.draft, nodeId)
      if (!node) return false
      node.hideLocked = locked ? true : undefined
      this.markDirty()
      return true
    },

    /** 运行态按 viewKey 切换区域显隐（顶栏 area-toggles；不写死 nodeId） */
    toggleLiveLeafByView(viewKey) {
      if (!viewKey) return false
      const leaf = collectDocLeaves(this.live).find(
        (l) => l.view?.viewKey === viewKey || (l.tabs ?? []).some((t) => t.viewKey === viewKey),
      )
      if (!leaf) return false
      return this.setLiveLeafVisible(leaf.id, leaf.visible === false)
    },

    /* ---------------- 区域（三种类型） ---------------- */

    /** 切换区域类型：single | fixed-tabs | free-tabs */
    setRegionKind(nodeId, kind) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !['single', 'fixed-tabs', 'free-tabs'].includes(kind)) return
      delete leaf.layoutId
      if (kind === 'single') {
        leaf.kind = 'single'
        leaf.tabs = undefined
        if (!leaf.view) leaf.view = null
      } else {
        leaf.kind = kind
        leaf.view = undefined
        if (!Array.isArray(leaf.tabs)) leaf.tabs = []
      }
      this.markDirty()
    },

    /** 单容器：设置 view（viewKey 为空 → 空白区域） */
    setAreaView(nodeId, viewKey) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf) return
      delete leaf.layoutId
      leaf.kind = 'single'
      leaf.tabs = undefined
      leaf.view = viewKey ? { viewKey, instanceKey: null } : null
      this.markDirty()
    },

    setAreaInstanceKey(nodeId, instanceKey) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || leaf.kind !== 'single' || !leaf.view) return
      leaf.view = { ...leaf.view, instanceKey: instanceKey || null }
      this.markDirty()
    },

    /** tab 容器的标签栏位置 */
    setAreaTabPosition(nodeId, position) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !isTabsContainer(leaf)) return
      leaf.tabPosition = ['top', 'bottom', 'left', 'right'].includes(position) ? position : 'top'
      this.markDirty()
    },

    /** tab 容器（固定 / 自由）的标签页 */
    setAreaTabs(nodeId, tabs) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !isTabsContainer(leaf)) return
      delete leaf.layoutId
      leaf.tabs = tabs
      this.markDirty()
    },

    addAreaTab(nodeId) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf || !isTabsContainer(leaf)) return
      leaf.tabs = [...(leaf.tabs ?? []), { viewKey: 'file-browser', instanceKey: null, label: '' }]
      this.markDirty()
    },

    updateAreaTab(nodeId, index, patch) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs?.[index]) return
      const next = { ...leaf.tabs[index], ...patch }
      // 页签内容：viewKey XOR layoutId（切到子布局要清 view/instance，反之亦然）
      if (patch.layoutId !== undefined) {
        if (patch.layoutId) {
          // viewKey 保留为页签身份；内容由 layoutId 决定
          next.instanceKey = undefined
        } else {
          delete next.layoutId
          if (!next.viewKey) next.viewKey = 'file-browser'
        }
      } else if (patch.viewKey !== undefined) {
        delete next.layoutId
      }
      leaf.tabs[index] = next
      this.markDirty()
    },

    removeAreaTab(nodeId, index) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs) return
      leaf.tabs.splice(index, 1)
      this.markDirty()
    },

    moveAreaTab(nodeId, index, delta) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs) return
      const next = index + delta
      if (next < 0 || next >= leaf.tabs.length) return
      const [t] = leaf.tabs.splice(index, 1)
      leaf.tabs.splice(next, 0, t)
      this.markDirty()
    },

    /** 把第 index 个标签页移到首位（溢出弹框选中；与自由 tab 容器行为一致） */
    moveAreaTabToFront(nodeId, index) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs || index <= 0 || index >= leaf.tabs.length) return
      const [t] = leaf.tabs.splice(index, 1)
      leaf.tabs.unshift(t)
      this.markDirty()
    },

    /**
     * 切换固定 tab 容器里标签页的固定态。
     * **固定后立刻排到最前**（横排 = 最左 / 竖排 = 最上）；解除固定后留在原位。
     */
    toggleAreaTabPin(nodeId, index) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs?.[index]) return
      leaf.tabs[index] = { ...leaf.tabs[index], pinned: !leaf.tabs[index].pinned }
      leaf.tabs = sortPinnedFirst(leaf.tabs)
      this.markDirty()
    },

    /**
     * 批量关闭固定 tab 容器里的标签页：mode = 'this' | 'left' | 'right' | 'others' | 'all'。
     * 固定（pinned）的标签页不会被关闭。
     */
    closeAreaTabs(nodeId, index, mode) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf?.tabs) return
      // index < 0（key 解析不到）时：'right' 的 `i <= -1` 恒假会退化成「关掉所有未固定标签」，
      // 'left'/'this' 的过滤条件恒真则会「什么都不关」。两种都不是用户意图 → 直接返回。
      if (mode !== 'all' && index < 0) return
      const keep = (t) => t.pinned === true
      const list = leaf.tabs
      let next = list
      if (mode === 'all') next = list.filter(keep)
      else if (mode === 'this') next = list.filter((t, i) => i !== index || keep(t))
      else if (mode === 'others') next = list.filter((t, i) => i === index || keep(t))
      else if (mode === 'left') next = list.filter((t, i) => i >= index || keep(t))
      else if (mode === 'right') next = list.filter((t, i) => i <= index || keep(t))
      // 没有真的改到东西就不要置脏（否则「未保存」会误报，revert 还会丢掉真实改动）
      if (next.length === list.length && next.every((t, i) => t === list[i])) return
      leaf.tabs = next
      this.markDirty()
    },

    /* ---------------- 区域尺寸约束 / 同级交换 ---------------- */

    /**
     * 设置区域尺寸约束。
     * direction: 'row'（左右排布 → 宽）| 'column'（上下排布 → 高）
     * patch: { min, max }（像素；空 / 非法值 → 该约束不存在，即不限）
     *
     * 注意：Vue 3 里 `delete obj[key]` **不是响应式的** —— 直接删字段会让界面读到旧值，
     * 于是下一次输入会拿陈旧的值把前一次覆盖掉。
     * 所以这里显式重建 leaf 对象，只保留有效约束，并按父容器替换。
     */
    setLeafConstraint(nodeId, direction, patch) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf) return
      const isRow = direction === 'row'
      const minKey = isRow ? 'minWidth' : 'minHeight'
      const maxKey = isRow ? 'maxWidth' : 'maxHeight'
      // 尺寸约束支持 px / em / rem / auto / fit-content（非法 / 空 → 不限制）
      const clean = (v) =>
        v === null || v === undefined || v === ''
          ? null
          : normalizeSize(v, { fallback: null, allowPercent: false, allowAuto: true, allowFit: true })

      const next = { ...leaf }
      delete next.minWidth
      delete next.maxWidth
      delete next.minHeight
      delete next.maxHeight
      const min = clean(patch.min !== undefined ? patch.min : leaf[minKey])
      const max = clean(patch.max !== undefined ? patch.max : leaf[maxKey])
      if (min !== null) next[minKey] = min
      if (max !== null) next[maxKey] = max

      const root = this.draft.layout
      const ref = rootRefOf(this.draft, nodeId)
      if (root.id === nodeId) {
        this.draft.layout = next
      } else if (ref && ref.get()?.id === nodeId) {
        ref.set(next)
      } else {
        const parent = this.parentOf(nodeId)
        if (parent) {
          const i = parent.children.findIndex((c) => c.id === nodeId)
          if (i >= 0) parent.children[i] = next
        }
      }
      this.markDirty()
    },

    /** 尺寸两态（UILAYOUT-2）：`flex = true` → 吃掉剩余空间；否则按占比 + min/max */
    setLeafFlex(nodeId, flex) {
      const leaf = findLeafInDoc(this.draft, nodeId)
      if (!leaf) return false
      leaf.flex = flex ? 1 : undefined
      this.markDirty()
      return true
    },

    /** 与同级相邻兄弟交换位置（delta = -1 向前 / +1 向后） */
    swapSibling(nodeId, delta) {
      const parent = this.parentOf(nodeId)
      if (!parent) return false
      const idx = parent.children.findIndex((c) => c.id === nodeId)
      const target = idx + delta
      if (idx < 0 || target < 0 || target >= parent.children.length) return false
      const [node] = parent.children.splice(idx, 1)
      parent.children.splice(target, 0, node)
      this.markDirty()
      return true
    },

    /** 同级兄弟信息（用于「交换左右/上下」按钮的可用性） */
    siblingInfo(nodeId) {
      const parent = this.parentOf(nodeId)
      if (!parent) return null
      const idx = parent.children.findIndex((c) => c.id === nodeId)
      return {
        direction: parent.direction,
        index: idx,
        total: parent.children.length,
        canPrev: idx > 0,
        canNext: idx >= 0 && idx < parent.children.length - 1,
      }
    },
  }
}
