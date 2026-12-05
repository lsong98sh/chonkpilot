<template>
  <LfTabbedContainer
    :tabs="tabModels"
    :active-key="activeKey"
    :active-index="activeIndex"
    :position="tabPosition"
    :empty-text="tr('container.fixedTabsEmpty')"
    ctx-scope="fixed"
    :ctx-owner-id="nodeId"
    :allow-close="tabsClosable"
    :allow-menu="tabsMenu"
    :adaptive-labels="compactLabels"
    :label-mode="tabLabelMode"
    :bar-commands="barCommands"
    @activate="onActivate"
    @close="onClose"
    @move-front="onMoveFront"
    @toggle-pin="onTogglePin"
    @close-mode="onCloseMode"
    @tab-command="onTabCommand"
    @bar-command="onBarCommand"
  >
    <!-- 保活（§3.11）：**已激活过的标签页都保持挂载**，仅用 v-show 控制可见 —— 切标签不卸载，
         区块身份（会话 / 流式 / 页签集合）不因切换而丢失。
         lazyTabs（v10）：**首次激活前不挂载**（扩展区 5 棵知识树不必在启动时全部取数）；
         激活后进入保活集合，之后切换不再卸载。
         key 用 `tabKeyOf` 稳定标识（不含下标）：增删标签只影响被删的那个。 -->
    <template v-for="(t, i) in tabs" :key="tabKey(t)">
      <div
        v-if="isActivated(t, i)"
        v-show="i === activeIndex"
        class="pane"
        :data-tab-key="tabKey(t)"
        :data-view-key="t.viewKey"
        :data-tab-layout-id="t.layoutId || undefined"
      >
      <!-- 页签内容 = 子布局（layoutId）：递归渲染子布局根 -->
      <LfLayoutNodeRenderer
        v-if="t.layoutId && subRootOf(t)"
        :node="subRootOf(t)"
        :depth="1"
        :design="design"
        :layout-chain="chainOf(t)"
      />
      <div v-else-if="t.layoutId" class="pane pane-ref-missing">
        {{ tr('container.layoutRefMissing', { layoutId: t.layoutId }) }}
      </div>
      <LfViewHost v-else :view-ref="viewRefOf(t)" :design="design" />
      </div>
    </template>
    <div v-if="!tabs.length" class="pane pane-empty">{{ tr('container.fixedTabsEmptyHint') }}</div>
  </LfTabbedContainer>
</template>

<script setup>
import { computed, onMounted, onUpdated, ref } from 'vue'
import LfTabbedContainer from '../components/tabs/LfTabbedContainer.vue'
import LfViewHost from './LfViewHost.vue'
import LfLayoutNodeRenderer from '../components/layout/LfLayoutNodeRenderer.vue'
import { viewIcon, viewLabel } from '../config/views'
import { useConfigStore } from '../stores/config'
import { useRuntimeStore } from '../stores/runtime'
import { closeTab, closeTabsMode, moveTabFront, setFixedTab, toggleTabPin } from '../stores/actions'
import { tabKeyOf } from '../utils/regions'
import { findLeafInDoc } from '../utils/layout'
import { runCommand } from '../utils/commands'
import { useLayoutRefRoot } from '../composables/layout-ref'
import { tr } from '../deps.js'

const props = defineProps({
  /** 区域节点 id */
  nodeId: { type: String, default: '' },
  /** 该区域的标签页配置 */
  tabs: { type: Array, default: () => [] },
  /** 标签栏位置 top | bottom | left | right */
  tabPosition: { type: String, default: 'top' },
  /** 设计态（只读渲染内部 view） */
  design: { type: Boolean, default: false },
  /** 容器级关闭开关（false = 固定导航页签）；缺省 true 保持既有行为 */
  tabsClosable: { type: Boolean, default: true },
  /** 容器级页签右键菜单开关；缺省 true 保持既有行为 */
  tabsMenu: { type: Boolean, default: true },
  /** 自适应标签文字（放不下文字→只显图标）；缺省 false 保持既有行为 */
  compactLabels: { type: Boolean, default: false },
  /** 懒挂载：首次激活前不挂载（激活后保活）；v10 */
  lazyTabs: { type: Boolean, default: false },
  /** 标签显示模式：both / icon / text（v10） */
  tabLabelMode: { type: String, default: 'both' },
  /** 已进入的 layoutId 链（子布局引用防环） */
  layoutChain: { type: Array, default: () => [] },
  /** 标签栏末端常驻命令（区域配置；2026-11-30） */
  barCommands: { type: Array, default: () => [] },
})

const runtime = useRuntimeStore()
const config = useConfigStore()
const resolveRoot = useLayoutRefRoot(props.design)

/* ── 懒挂载（lazyTabs）：首次激活前不挂载；激活后保持挂载（保活） ── */
const activated = ref(new Set())

function isActivated(t, i) {
  if (!props.lazyTabs) return true
  return i === activeIndex.value || activated.value.has(tabKey(t))
}

function rememberActive() {
  const t = props.tabs[activeIndex.value]
  if (!t) return
  const key = tabKey(t)
  if (activated.value.has(key)) return
  const next = new Set(activated.value)
  next.add(key)
  activated.value = next
}

onMounted(rememberActive)
onUpdated(rememberActive)

/**
 * 标签页的**稳定标识**：view → `viewKey|instanceKey`；子布局 → `layout:<id>`。
 * ⚠️ 刻意不用下标：下标会在编辑期增删标签时平移，导致「激活的内容莫名换掉」。
 */
function tabKey(t) {
  return tabKeyOf(t)
}

/** 子布局页签的渲染根（缺引用 / 成环 → null，渲染占位） */
function subRootOf(t) {
  if (!t?.layoutId) return null
  if (props.layoutChain.includes(t.layoutId)) return null
  if (props.layoutChain.length >= 32) return null
  return resolveRoot(t.layoutId)
}

function chainOf(t) {
  return [...props.layoutChain, t.layoutId]
}

/** 视图引用（含 `params`：区块需要的参数经它传给适配壳，§3.4） */
function viewRefOf(t) {
  return { viewKey: t.viewKey, instanceKey: t.instanceKey ?? null, label: t.label, params: t.params }
}

/**
 * 页签显示名：优先 tab.label；有 viewKey（身份，如左侧导航「扩展」）→ 视图名；
 * 纯子布局页签（无 viewKey）→ 布局名（用户可在布局库里改名）。
 */
function labelOf(t) {
  if (t.label) return t.label
  if (t.viewKey) return viewLabel(t.viewKey)
  return t.layoutId ? layoutName(t.layoutId) : ''
}

function iconOf(t) {
  if (t.viewKey) return viewIcon(t.viewKey)
  return t.layoutId ? 'layout-template' : ''
}

function layoutName(layoutId) {
  const doc = props.design ? config.draft : config.live
  return doc.layouts?.[layoutId]?.name || layoutId
}

/** 运行时记录的激活 key（老配置里可能是数字下标 → 兜底解析成稳定 key） */
const activeKeyStored = computed(() => {
  const raw = runtime.activeFixedTab[props.nodeId]
  // 稳定 key 三种前缀：`viewKey|instance` / `layout:<id>` / `tab:<tabId>`（2026-11-30）
  if (typeof raw === 'string' && (raw.includes('|') || raw.startsWith('layout:') || raw.startsWith('tab:'))) return raw
  const i = Number(raw)
  if (Number.isInteger(i) && i >= 0) return props.tabs[i] ? tabKey(props.tabs[i]) : ''
  return ''
})

/** 激活项下标：按稳定 key 反查，找不到就退回第一个 */
const activeIndex = computed(() => {
  const i = props.tabs.findIndex((t) => tabKey(t) === activeKeyStored.value)
  return i >= 0 ? i : 0
})

/**
 * 被激活的标签**被删掉**时的回落：原为 `watch(tabs)` 回写 `runtime.setFixedTab`，
 * 现改为**纯派生**（`activeIndex` 找不到稳定 key 时退回第 0 项）——
 * 可见行为一致（展示第一个标签为激活），但不再产生「派生里写 state」的副作用
 * （§4.2 禁 watch；§3.7 组件内 computed 仅用于纯展示派生）。
 */

const tabModels = computed(() =>
  props.tabs.map((t) => ({
    key: tabKey(t),
    tabId: t.tabId || '',
    label: labelOf(t),
    icon: iconOf(t),
    instanceKey: t.instanceKey,
    viewKey: t.viewKey,
    layoutId: t.layoutId,
    commands: Array.isArray(t.commands) ? t.commands : [],
    pinned: t.pinned === true,
    title: `${labelOf(t)}${t.instanceKey ? ` · ${t.instanceKey}` : ''}`,
    closable: props.tabsClosable !== false && t.pinned !== true,
  })),
)

/** 当前活动页签模型（常驻命令上下文） */
const activeTabModel = computed(() => tabModels.value[activeIndex.value] ?? null)

/** 命令上下文里的区域节点（live / 设计草稿） */
const leafDoc = computed(() => findLeafInDoc(props.design ? config.draft : config.live, props.nodeId))

/* ── 内联动作（G-89：同进程交互不走 mq）── */
function onActivate(tab) {
  setFixedTab(props.nodeId, tab.key, tab)
  if (props.lazyTabs) {
    const next = new Set(activated.value)
    next.add(tab.key)
    activated.value = next
  }
}
function onClose(tab) {
  closeTab({ scope: 'fixed', ownerId: props.nodeId, key: tab.key })
}
function onMoveFront(tab) {
  moveTabFront({ scope: 'fixed', ownerId: props.nodeId, key: tab.key, tab })
}
function onTogglePin(tab) {
  toggleTabPin({ scope: 'fixed', ownerId: props.nodeId, key: tab.key })
}
function onCloseMode(mode, payload) {
  closeTabsMode(mode, payload)
}

/** 页签内命令：上下文绑定该页签（active_* 仍是当前活动页签） */
function onTabCommand({ entry, tab } = {}) {
  runCommand(entry?.command, { leaf: leafDoc.value, tab, activeTab: activeTabModel.value })
}

/** 标签栏常驻命令：上下文绑定当前活动页签 */
function onBarCommand({ entry } = {}) {
  runCommand(entry?.command, {
    leaf: leafDoc.value,
    tab: activeTabModel.value,
    activeTab: activeTabModel.value,
  })
}

const activeKey = computed(() => {
  const t = props.tabs[activeIndex.value]
  return t ? tabKey(t) : ''
})
</script>

<style scoped>
/* 每个标签页一个 pane：全部挂载，仅激活项可见（v-show）→ 切换不卸载（§3.11） */
.pane {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
}

.pane > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

.pane-empty {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  padding: 20px;
  text-align: center;
  color: var(--lf-text-weak);
  font-size: 12px;
}

.pane-ref-missing {
  padding: 12px;
  text-align: center;
  color: var(--lf-text-weak);
  font-size: 12px;
}
</style>
