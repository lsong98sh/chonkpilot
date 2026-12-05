<template>
  <LfTabbedContainer
    :tabs="tabModels"
    :active-key="activeId"
    :active-index="activeIndex"
    :position="tabPosition"
    :empty-text="emptyText"
    show-close-active
    :label-mode="tabLabelMode"
    :bar-commands="barCommands"
    ctx-scope="free"
    :ctx-owner-id="leafId"
    @activate="onActivate"
    @close="onClose"
    @close-active="onCloseActive"
    @move-front="onMoveFront"
    @toggle-pin="onTogglePin"
    @close-mode="onCloseMode"
    @tab-command="onTabCommand"
    @bar-command="onBarCommand"
  >
    <template v-if="tabs.length">
      <div
        v-for="tab in tabs"
        :key="tab.tabId"
        v-show="tab.tabId === activeId"
        class="pane"
        :data-tab-layout-id="tab.layoutId || undefined"
      >
        <!-- 页签内容 = 子布局（layoutId）：递归渲染子布局根 -->
        <LfLayoutNodeRenderer
          v-if="tab.layoutId && subRootOf(tab)"
          :node="subRootOf(tab)"
          :depth="1"
          :design="design"
          :layout-chain="chainOf(tab)"
        />
        <div v-else-if="tab.layoutId" class="pane-empty">
          {{ tr('container.layoutRefMissing', { layoutId: tab.layoutId }) }}
        </div>
        <LfViewHost v-else :view-ref="toRef(tab)" :design="design" />
      </div>
    </template>
    <div v-else class="pane-empty">
      <LfIcon name="gallery-vertical" :size="26" />
      <div>{{ tr('container.freeTabsEmpty') }}</div>
      <div class="sub">
        {{ tr('container.freeTabsEmptySub') }}
      </div>
    </div>
  </LfTabbedContainer>
</template>

<script setup>
import { computed } from 'vue'
import LfTabbedContainer from '../components/tabs/LfTabbedContainer.vue'
import LfViewHost from './LfViewHost.vue'
import LfLayoutNodeRenderer from '../components/layout/LfLayoutNodeRenderer.vue'
import { useConfigStore } from '../stores/config'
import { useRuntimeStore } from '../stores/runtime'
import { viewIcon, viewLabel } from '../config/views'
import { activateTab, closeActiveTabs, closeTab, closeTabsMode, moveTabFront, toggleTabPin } from '../stores/actions'
import { findLeafInDoc } from '../utils/layout'
import { runCommand } from '../utils/commands'
import { useLayoutRefRoot } from '../composables/layout-ref'
import { tr } from '../deps.js'

const props = defineProps({
  /** 该区域的节点 id（自由 tab 容器以区域为实例） */
  leafId: { type: String, required: true },
  /** 标签栏位置 top | bottom | left | right */
  tabPosition: { type: String, default: 'top' },
  /** 设计态（只读渲染内部 view） */
  design: { type: Boolean, default: false },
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

/* ── 子布局页签（layoutId）── */
function subRootOf(tab) {
  if (!tab?.layoutId) return null
  if (props.layoutChain.includes(tab.layoutId)) return null
  if (props.layoutChain.length >= 32) return null
  return resolveRoot(tab.layoutId)
}

function chainOf(tab) {
  return [...props.layoutChain, tab.layoutId]
}

/** 页签显示名：优先 tab.label → 视图名（身份）→ 子布局名 */
function labelOf(tab) {
  if (tab.label) return tab.label
  if (tab.viewKey) return viewLabel(tab.viewKey)
  if (tab.layoutId) {
    const doc = props.design ? config.draft : config.live
    return doc.layouts?.[tab.layoutId]?.name || tab.layoutId
  }
  return ''
}

function iconOf(tab) {
  if (tab.viewKey) return viewIcon(tab.viewKey)
  return tab.layoutId ? 'layout-template' : ''
}

const tabs = computed(() => runtime.tabsOf(props.leafId))
const activeId = computed(
  () => runtime.activeTab[props.leafId] ?? tabs.value[tabs.value.length - 1]?.tabId ?? '',
)
const activeIndex = computed(() => tabs.value.findIndex((t) => t.tabId === activeId.value))
const emptyText = computed(() =>
  props.design ? tr('container.freeTabsEmptyDesign') : tr('container.freeTabsEmptyRuntime'),
)

const tabModels = computed(() =>
  tabs.value.map((t) => ({
    key: t.tabId,
    tabId: t.tabId,
    label: labelOf(t),
    icon: iconOf(t),
    instanceKey: t.instanceKey,
    viewKey: t.viewKey,
    layoutId: t.layoutId,
    commands: Array.isArray(t.commands) ? t.commands : [],
    pinned: t.pinned === true,
    title: `${labelOf(t)}${t.instanceKey ? ` · ${t.instanceKey}` : ''}`,
    closable: t.pinned !== true,
  })),
)

/** 当前活动页签模型（常驻命令上下文） */
const activeTabModel = computed(() => tabModels.value[activeIndex.value] ?? null)

/** 命令上下文里的区域节点（live / 设计草稿） */
const leafDoc = computed(() => findLeafInDoc(props.design ? config.draft : config.live, props.leafId))

/* ── 内联动作（G-89：同进程交互不走 mq）── */
function onActivate(tab) {
  activateTab(props.leafId, tab.key)
}
function onClose(tab) {
  closeTab({ leafId: props.leafId, tabId: tab.key })
}
function onCloseActive() {
  closeActiveTabs({ targetLeafId: props.leafId })
}
function onMoveFront(tab) {
  moveTabFront({ scope: 'free', ownerId: props.leafId, key: tab.key })
}
function onTogglePin(tab) {
  toggleTabPin({ scope: 'free', ownerId: props.leafId, key: tab.key })
}
function onCloseMode(mode, payload) {
  closeTabsMode(mode, payload)
}

/** 页签内命令：上下文绑定该页签（自由容器运行时 id = tabId） */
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

function toRef(tab) {
  return { viewKey: tab.viewKey, instanceKey: tab.instanceKey }
}
</script>

<style scoped>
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
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 6px;
  color: var(--lf-text-weak);
  text-align: center;
  padding: 12px;
}

.pane-empty .sub {
  font-size: 11px;
  max-width: 340px;
  line-height: 1.6;
}
</style>
