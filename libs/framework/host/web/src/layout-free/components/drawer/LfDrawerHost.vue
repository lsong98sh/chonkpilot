<template>
  <!-- 全局蒙板：有任何模态抽屉打开时铺满全屏 -->
  <div
    v-if="hasModal"
    class="drawer-overlay"
    :style="{ zIndex: overlayZ }"
    @click="closeTopModal"
  />

  <div
    v-for="item in openDrawers"
    :key="item.drawerId"
    class="drawer"
    :class="[`drawer-${item.def?.position ?? 'right'}`, { 'is-modal': item.modal }]"
    :style="drawerStyle(item)"
  >
    <div class="drawer-head">
      <LfIcon :name="item.def?.icon || item.icon || 'panel-right'" :size="14" />
      <span class="ttl">{{ item.def?.label ?? (item.label || item.drawerId) }}</span>
      <span class="grow" />
      <button
        class="d-btn"
        title="关闭抽屉"
        @click="closeDrawer(item.drawerId)"
      >
        ✕
      </button>
    </div>

    <div class="drawer-main" :class="{ vertical: isToolbarVertical(item) }">
      <LfBarStrip
        v-if="toolbarItems(item).length && toolbarPosition(item) === 'top'"
        :items="toolbarItems(item)"
        position="top"
        :name="`drawer-${item.drawerId}`"
        :background="toolbarDef(item)?.background ?? ''"
        :zone-background="toolbarDef(item)?.zoneBackground ?? {}"
        :default-side-width="140"
        :size="toolbarDef(item)?.size"
      />
      <LfBarStrip
        v-if="toolbarItems(item).length && toolbarPosition(item) === 'left'"
        :items="toolbarItems(item)"
        position="left"
        :name="`drawer-${item.drawerId}`"
        :background="toolbarDef(item)?.background ?? ''"
        :zone-background="toolbarDef(item)?.zoneBackground ?? {}"
        :default-side-width="120"
        :size="toolbarDef(item)?.size"
      />

      <div class="drawer-body">
        <!-- 抽屉内容 = 子布局（drawer.layoutId）：整个抽屉体渲染子布局根，不再有抽屉页签 -->
        <template v-if="item.def?.layoutId">
          <LfLayoutNodeRenderer
            v-if="rootOf(item.def.layoutId)"
            :node="rootOf(item.def.layoutId)"
            :depth="1"
            :layout-chain="[item.def.layoutId]"
          />
          <div v-else class="drawer-empty">
            {{ tr('container.layoutRefMissing', { layoutId: item.def.layoutId }) }}
          </div>
        </template>
        <template v-else>
          <div v-if="showDrawerTabs(item)" class="drawer-tabs">
            <button
              v-for="(t, i) in selectableViews(item)"
              :key="tabKey(t, i)"
              class="drawer-tab"
              :class="{ active: activeKey(item) === tabKey(t, i) }"
              @click="selectTab(item.drawerId, tabKey(t, i))"
            >
              <LfIcon :name="iconOf(t)" :size="13" />
              <span>{{ labelOf(t) }}</span>
              <span v-if="t.instanceKey" class="key">{{ t.instanceKey }}</span>
              <!-- 抽屉页签内命令（2026-11-30）：活动常显、非活动 hover；点击不切页签 -->
              <span v-if="tabCommands(t).length" class="drawer-tab-cmds">
                <button
                  v-for="c in tabCommands(t)"
                  :key="c.id"
                  class="drawer-tab-cmd"
                  :data-command-id="c.id"
                  :title="c.title || c.command?.type || ''"
                  @click.stop="runDrawerTabCmd(item, t, c)"
                >
                  <LfIcon :name="c.icon" :size="11" />
                </button>
              </span>
            </button>
            <!-- 抽屉标签栏末端常驻命令 -->
            <span class="drawer-tab-grow" />
            <button
              v-for="c in drawerBarCommands(item)"
              :key="c.id"
              class="drawer-tab-cmd is-bar"
              :data-command-id="c.id"
              :title="c.title || c.command?.type || ''"
              @click.stop="runDrawerBarCmd(item, c)"
            >
              <LfIcon :name="c.icon" :size="12" />
            </button>
          </div>
          <div class="drawer-view">
            <!-- 页签内容 = 子布局（tab.layoutId） -->
            <LfLayoutNodeRenderer
              v-if="currentTab(item)?.layoutId && rootOf(currentTab(item).layoutId)"
              :node="rootOf(currentTab(item).layoutId)"
              :depth="1"
              :layout-chain="[currentTab(item).layoutId]"
            />
            <div v-else-if="currentTab(item)?.layoutId" class="drawer-empty">
              {{ tr('container.layoutRefMissing', { layoutId: currentTab(item).layoutId }) }}
            </div>
            <LfViewHost v-else-if="currentView(item)" :view-ref="currentView(item)" />
            <div v-else class="drawer-empty">该抽屉没有可显示的内容。</div>
          </div>
        </template>
      </div>

      <LfBarStrip
        v-if="toolbarItems(item).length && toolbarPosition(item) === 'right'"
        :items="toolbarItems(item)"
        position="right"
        :name="`drawer-${item.drawerId}`"
        :background="toolbarDef(item)?.background ?? ''"
        :zone-background="toolbarDef(item)?.zoneBackground ?? {}"
        :default-side-width="120"
        :size="toolbarDef(item)?.size"
      />
      <LfBarStrip
        v-if="toolbarItems(item).length && toolbarPosition(item) === 'bottom'"
        :items="toolbarItems(item)"
        position="bottom"
        :name="`drawer-${item.drawerId}`"
        :background="toolbarDef(item)?.background ?? ''"
        :zone-background="toolbarDef(item)?.zoneBackground ?? {}"
        :default-side-width="140"
        :size="toolbarDef(item)?.size"
      />
    </div>
  </div>
</template>

<script setup>
import { computed, reactive } from 'vue'
import LfViewHost from '../../views/LfViewHost.vue'
import LfLayoutNodeRenderer from '../layout/LfLayoutNodeRenderer.vue'
import LfBarStrip from '../../components/bar/LfBarStrip.vue'
import { useConfigStore } from '../../stores/config'
import { useRuntimeStore } from '../../stores/runtime'
import { viewIcon, viewLabel } from '../../config/views'
import { closeDrawer } from '../../stores/actions'
import { tabKeyOf } from '../../utils/regions'
import { runCommand } from '../../utils/commands'
import { useLayoutRefRoot, layoutDisplayName } from '../../composables/layout-ref'
import { sizeToCss } from '../../utils/cssSize'
import { tr } from '../../deps.js'

const config = useConfigStore()
const runtime = useRuntimeStore()
const resolveRoot = useLayoutRefRoot(false)

function rootOf(layoutId) {
  return layoutId ? resolveRoot(layoutId) : null
}

/** 抽屉内当前激活的内容（按抽屉 id 记录，key = tabKey） */
const activeTab = reactive({})

const openDrawers = computed(() =>
  runtime.drawers.map((d) => {
    const def = config.liveDrawerById(d.drawerId)
    return {
      ...d,
      def,
      modal: def?.modal !== false,
      tabs: def?.tabs ?? [],
    }
  }),
)

const hasModal = computed(() => openDrawers.value.some((d) => d.modal))
const overlayZ = 1400

function drawerStyle(item) {
  const pos = item.def?.position ?? 'right'
  const horizontal = pos === 'left' || pos === 'right'
  // 抽屉尺寸支持 px/em/rem（配置已规范化；非法回落 360px）
  const size = sizeToCss(item.def?.size ?? 360, '360px')
  return {
    zIndex: 1401,
    [horizontal ? 'width' : 'height']: size,
  }
}

function topModalDrawer() {
  const modal = openDrawers.value.filter((d) => d.modal)
  const last = modal[modal.length - 1]
  return last ? { drawerId: last.drawerId } : null
}

/** 点击蒙板：关闭最上层模态抽屉（G-89：直接调 store 动作，不走 mq） */
function closeTopModal() {
  const top = topModalDrawer()
  if (top) closeDrawer(top.drawerId)
}

/* ── 抽屉自定义工具栏 ─────────────────────────────────── */

/** 抽屉挂载的自定义工具栏条目（未挂载 / 已删除 → 空数组） */
function toolbarDef(item) {
  const id = item.def?.toolbarId
  if (!id) return null
  return config.liveToolbarById(id) ?? null
}

function toolbarItems(item) {
  return toolbarDef(item)?.items ?? []
}

function toolbarPosition(item) {
  const p = item.def?.toolbarPosition
  return ['top', 'bottom', 'left', 'right'].includes(p) ? p : 'top'
}

function isToolbarVertical(item) {
  const p = toolbarPosition(item)
  return toolbarItems(item).length > 0 && (p === 'left' || p === 'right')
}

/** 抽屉可展示的内容：抽屉自身配置的 tabs + 命令带来的额外 view */
function selectableViews(item) {
  const list = [...(item.tabs ?? [])]
  if (item.viewKey) {
    list.push({ viewKey: item.viewKey, instanceKey: item.instanceKey ?? null, label: '' })
  }
  return list
}

function tabKey(t, i) {
  return `${tabKeyOf(t)}|${i}`
}

/** 页签显示名：优先 tab.label → 视图名（身份）→ 子布局名 */
function labelOf(t) {
  if (t.label) return t.label
  if (t.viewKey) return viewLabel(t.viewKey)
  return t.layoutId ? layoutDisplayName(config.live, t.layoutId) : ''
}

function iconOf(t) {
  if (t.viewKey) return viewIcon(t.viewKey)
  return t.layoutId ? 'layout-template' : ''
}

/** 抽屉内切换内容（UI 局部状态，不参与命令层） */
function selectTab(drawerId, key) {
  activeTab[drawerId] = key
}

function activeKey(item) {
  const list = selectableViews(item)
  const stored = activeTab[item.drawerId]
  if (stored && list.some((t, i) => tabKey(t, i) === stored)) return stored
  // 命令指定了 view → 默认选中它（按内容匹配，tabId 参与身份后不能拼字符串比 key）
  if (item.viewKey) {
    const idx = list.findIndex(
      (t) => t.viewKey === item.viewKey && (t.instanceKey ?? null) === (item.instanceKey ?? null),
    )
    if (idx >= 0) return tabKey(list[idx], idx)
  }
  return list.length ? tabKey(list[0], 0) : ''
}

/** 当前激活的页签配置（含 layoutId 场景） */
function currentTab(item) {
  const list = selectableViews(item)
  const key = activeKey(item)
  return list.find((t, i) => tabKey(t, i) === key) ?? null
}

function currentView(item) {
  const tab = currentTab(item)
  if (!tab || tab.layoutId) return null
  return { viewKey: tab.viewKey, instanceKey: tab.instanceKey ?? null }
}

/* ── 抽屉标签栏命令（2026-11-30）── */

/** 抽屉常驻命令（配置项；visible=false 隐藏） */
function drawerBarCommands(item) {
  return (item.def?.tabBarCommands || []).filter((c) => c && c.visible !== false)
}

/** 抽屉页签内命令（visible=false 隐藏） */
function tabCommands(tab) {
  return (tab?.commands || []).filter((c) => c && c.visible !== false)
}

/**
 * 是否画抽屉页签栏：多内容 view；或单内容但配了页签命令 / 常驻命令
 * （否则命令图标无处可放，2026-11-30）。
 */
function showDrawerTabs(item) {
  const list = selectableViews(item)
  if (list.length > 1) return true
  return drawerBarCommands(item).length > 0 || list.some((t) => tabCommands(t).length > 0)
}

/** 命令上下文里的「区域」：抽屉自身（leaf_id = drawer:<id>） */
function drawerLeaf(item) {
  return { id: `drawer:${item.drawerId}`, title: item.def?.label || '', kind: 'drawer' }
}

/** 当前活动页签模型（命令模板变量） */
function activeDrawerTab(item) {
  const t = currentTab(item)
  return t ? { ...t, key: activeKey(item) } : null
}

function runDrawerTabCmd(item, tab, entry) {
  runCommand(entry?.command, {
    leaf: drawerLeaf(item),
    tab,
    activeTab: activeDrawerTab(item),
  })
}

function runDrawerBarCmd(item, entry) {
  const active = activeDrawerTab(item)
  runCommand(entry?.command, { leaf: drawerLeaf(item), tab: active, activeTab: active })
}
</script>

<style scoped>
.drawer-overlay {
  position: fixed;
  inset: 0;
  background: rgba(18, 26, 40, 0.32);
}

.drawer {
  position: fixed;
  display: flex;
  flex-direction: column;
  /* 抽屉面跟主题（`--lf-panel` → `--ck-surface`）；写死 #fff 会让暗色主题整块白。 */
  background: var(--lf-panel);
  box-shadow: 0 12px 44px rgba(16, 26, 44, 0.28);
  overflow: hidden;
}

.drawer-right {
  top: 0;
  right: 0;
  bottom: 0;
  border-left: 1px solid var(--lf-border-strong);
}

.drawer-left {
  top: 0;
  left: 0;
  bottom: 0;
  border-right: 1px solid var(--lf-border-strong);
}

.drawer-top {
  top: 0;
  left: 0;
  right: 0;
  border-bottom: 1px solid var(--lf-border-strong);
}

.drawer-bottom {
  bottom: 0;
  left: 0;
  right: 0;
  border-top: 1px solid var(--lf-border-strong);
}

.drawer-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 6px;
  height: 32px;
  padding: 0 8px 0 12px;
  border-bottom: 1px solid var(--lf-border);
  background: var(--lf-bar);
}

.drawer-head .ttl {
  font-weight: 600;
  font-size: 13px;
}

.drawer-head .grow {
  flex: 1;
}

.d-btn {
  width: 24px;
  height: 22px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--lf-text-weak);
}

.d-btn:hover {
  background: var(--lf-tree-hover);
  color: var(--ck-danger, #d33);
}

.drawer-tabs {
  flex: none;
  display: flex;
  align-items: stretch;
  gap: 2px;
  padding: 3px 6px 0;
  border-bottom: 1px solid var(--lf-border);
  background: var(--lf-bg);
  overflow-x: auto;
}

.drawer-tab {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  border: 1px solid transparent;
  border-bottom: none;
  border-radius: 6px 6px 0 0;
  background: var(--lf-tree-hover);
  color: var(--lf-text-weak);
  font-size: 12px;
  white-space: nowrap;
}

.drawer-tab.active {
  background: var(--lf-panel);
  color: var(--lf-text);
  font-weight: 600;
  border-color: var(--lf-border);
}

.drawer-tab .key {
  font-size: 10px;
  color: var(--lf-accent);
  background: var(--lf-accent-soft);
  border-radius: 8px;
  padding: 0 4px;
}

/* 页签内命令：活动常显、非活动 hover；常驻命令（is-bar）始终可见 */
.drawer-tab-cmds {
  display: inline-flex;
  align-items: center;
  gap: 1px;
}

.drawer-tab-cmd {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 17px;
  height: 17px;
  padding: 0;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
  opacity: 0;
}

.drawer-tab.active .drawer-tab-cmd,
.drawer-tab:hover .drawer-tab-cmd,
.drawer-tab-cmd.is-bar {
  opacity: 0.85;
}

.drawer-tab-cmd:hover {
  opacity: 1;
  background: var(--lf-accent-soft);
  color: var(--lf-accent);
}

.drawer-tab-grow {
  flex: 1;
}

.drawer-main {
  flex: 1;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

/* 工具栏在左右两侧时，内容与工具栏横向并排 */
.drawer-main.vertical {
  flex-direction: row;
}

.drawer-body {
  flex: 1;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.drawer-view {
  flex: 1;
  min-height: 0;
  min-width: 0;
  display: flex;
}

.drawer-view > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

.drawer-empty {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--lf-text-weak);
  font-size: 12px;
}
</style>
