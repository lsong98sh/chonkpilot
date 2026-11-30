<!--
  自由布局形态 · 顶部工具栏外壳（UILAYOUT-1 §7 P4①）。

  职责：把机制层的「栏」渲染成宿主顶栏 —— 品牌（静态块，不入配置）+ `LfBarZones`
  （条目取 `layout.free` 文档的 `topToolbar`）+ **窗口控件固定右端**（`#right-extra` 插槽，
  不进配置：删掉就无法操作窗口，§4.2）。

  交互：条目点击由机制层 `v-mq` 直接发（`button` → 既有主题 / `menu` → 菜单树 / `view` → 内嵌组件）；
  宿主侧对「发布 MQ 动作」到既有主题的处理在 `layout/barActions.js`（本组件挂载时安装）。
  `-webkit-app-region: drag` 提供窗口拖拽区；交互子元素一律 `no-drag`。
-->
<template>
  <div
    ref="rootRef"
    class="toolbar ck-topbar"
    :style="thicknessStyle"
    @dblclick="onTopBarDblClick"
    @mousedown="onDragStart"
  >
    <div class="ck-brand">
      <img class="ck-brand-logo" src="/chonkpilot.png" alt="ChonkPilot" draggable="false" />
    </div>
    <div class="ck-zones">
      <LfBarZones
        name="topToolbar"
        :items="items"
        :background="bar.background"
        :zone-background="bar.zoneBackground"
        :default-left-width="190"
        :default-right-width="340"
        :max-side-width="1400"
        empty-text=""
      >
        <template #right-extra>
          <WindowControls />
        </template>
      </LfBarZones>
    </div>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, onUnmounted, ref } from 'vue'
import LfBarZones from '../layout-free/components/bar/LfBarZones.vue'
import WindowControls from './bar-views/WindowControls.vue'
import { EventNames } from '../events/event-names'
import { GuiWindowResizeKeys } from '../events/msgkeys'
import mq from '../utils/mq'
import { getLayoutEngine } from './index.js'
import { getHostDeps } from '../host-deps.js'
import { useWindowMaximized } from '../components/shell/useWindowMaximized'
import { parseSize, sizeToCss } from '../layout-free/utils/cssSize'

const engine = getLayoutEngine()

// 最大化时禁用 move（2026-11-04 用户口径）：caption 命中不发（宿主 StartResize 亦有权威拦截）。
const { isMaximized } = useWindowMaximized()

// 顶栏拖拽移动（frameless 主窗口）：WebView2 的 `app-region` 非客户区**能生效**，但命中区按
// DOM 元素逐个切分 —— 顶栏实测被切成 40 多条 2~3px 细条，直觉位置（顶栏中部 y=20）返回
// HTCLIENT，实际点不中（2026-11-01 复测，判据见 `TECH-POC/webview2-windowgesture`）→
// 与边缘 resize 同链路：非交互区 mousedown → gui.window.resize{hit:'caption'} →
// 宿主 `WM_NCLBUTTONDOWN(HTCAPTION)` 进入系统移动模态循环（61 §1）。
const NO_DRAG = 'button, input, textarea, select, a, .bar-item-shell, .bar-view, .split-resizer'
let dragState = null
function onDragStart(e) {
  if (e.button !== 0) return
  const t = e.target
  if (t && t.closest && t.closest(NO_DRAG)) return
  // 不立即进入移动循环：先等鼠标位移超过阈值（4px）再发起 → 保留单击/双击
  // （顶栏 dblclick = 最大化/还原；若 mousedown 即 StartResize，系统移动循环会吞掉双击）。
  dragState = { x: e.screenX, y: e.screenY }
  window.addEventListener('mousemove', onDragMove, true)
  window.addEventListener('mouseup', onDragEnd, { capture: true, once: true })
}
// 双击非交互区 = 最大化/还原（复用宿主 `applyWindowCommand` 的切换语义，不自行判断
// isMaximized）；落在按钮 / 栏条目等交互元素上时让给控件自身处理。
function onTopBarDblClick(e) {
  if (e.target && e.target.closest && e.target.closest(NO_DRAG)) return
  mq.emit(EventNames.guiWindowStatus, { command: 'maximize' })
}
function onDragMove(e) {
  if (!dragState) return
  if (isMaximized.value) { cleanupDrag(); return }
  const dx = e.screenX - dragState.x
  const dy = e.screenY - dragState.y
  if (dx * dx + dy * dy < 16) return
  cleanupDrag()
  mq.emit(EventNames.guiWindowResize, { [GuiWindowResizeKeys.hit]: 'caption' })
}
function onDragEnd() {
  cleanupDrag()
}
function cleanupDrag() {
  dragState = null
  window.removeEventListener('mousemove', onDragMove, true)
  window.removeEventListener('mouseup', onDragEnd, true)
}

/** 条目取 live、背景取 draft（§3.6 编辑态预览语义） */
const bar = computed(() =>
  engine ? engine.renderBar('topToolbar') : { items: [], background: '', zoneBackground: {} },
)
const items = computed(() => bar.value.items ?? [])

/* ── 栏厚度（v10）：按摆放方向取高；px/em/rem 显式，auto 跟随主题，fit-content 贴合内容 ──
   fit-content / auto 的真实像素由 ResizeObserver 实测后上抛给 MainLayout 的外层分割面板。 */
const emit = defineEmits(['thickness'])
const rootRef = ref(null)
const thicknessStyle = computed(() => {
  const p = parseSize(bar.value.size)
  if (p.kind === 'invalid' || p.kind === 'auto') return {}
  if (p.kind === 'fit') return { height: 'fit-content' }
  return { height: sizeToCss(bar.value.size, '') }
})
let thicknessRo = null
function reportThickness() {
  const h = rootRef.value ? Math.ceil(rootRef.value.offsetHeight) : 0
  if (h > 0) emit('thickness', h)
}

let uninstall = null
onMounted(() => {
  reportThickness()
  if (typeof ResizeObserver === 'function' && rootRef.value) {
    thicknessRo = new ResizeObserver(reportThickness)
    thicknessRo.observe(rootRef.value)
  }
  // 顶栏动作（业务清单）由主仓注入：framework 不认识任何业务条目（§2.22.2 依赖方向铁律）
  const barActions = getHostDeps().barActions
  uninstall = barActions && typeof barActions.install === 'function' ? barActions.install() : null
})
onUnmounted(() => {
  if (typeof uninstall === 'function') uninstall()
  cleanupDrag()
})
onBeforeUnmount(() => {
  if (thicknessRo) {
    thicknessRo.disconnect()
    thicknessRo = null
  }
})
</script>

<style scoped>
.ck-topbar {
  height: var(--toolbar-height);
  display: flex;
  align-items: center;
  padding: 0 0 0 8px;
  background: var(--toolbar-bg);
  border-bottom: 1px solid var(--border);
  user-select: none;
  /* frameless 拖拽区 */
  -webkit-app-region: drag;
}
.ck-brand {
  flex: none;
  padding: 0 10px 0 4px;
  margin-right: 4px;
  border-right: 1px solid var(--border);
  height: 100%;
  display: flex;
  align-items: center;
}
/* 品牌 logo：源 `image/chonkpilot.png`（构建前由 `src/frontend/public/` 静态投放，URL 恒定 `/chonkpilot.png`）。
   图片 512x123，顶栏 44px 高 → 取 24px 高（宽 ≈ 100px），与原文字品牌宽度相当。 */
.ck-brand-logo {
  height: 24px;
  width: auto;
  display: block;
  -webkit-user-drag: none;
  user-select: none;
}
.ck-zones {
  flex: 1;
  min-width: 0;
  height: 100%;
}
</style>

<style>
/* 拖拽区**下沉到实际命中的子容器**：WebView2 的非客户区（app-region）按鼠标命中元素
   自身的计算样式判定（不是仅看父级矩形）；顶栏整条被 `.ck-brand` / `.bar-zones` /
   `.bar-zone` 铺满 → 只给 `.ck-topbar` 设 drag 时命中的是子元素 → 没有拖拽区（move 不生效）。
   故这些容器自身也标 drag（`app-region` 标准属性 + `-webkit-app-region` 兼容别名）。 */
.toolbar.ck-topbar,
.toolbar.ck-topbar .ck-brand,
.toolbar.ck-topbar .ck-brand-logo,
.toolbar.ck-topbar .bar-zones,
.toolbar.ck-topbar .bar-zone {
  app-region: drag;
  -webkit-app-region: drag;
}

/* 顶栏内**交互元素**退出拖拽区（否则点不动）；view 条目（搜索框等）同样处理。
   条目外壳（.bar-item-shell）/控件/三区之间的分隔条一律 no-drag。 */
.toolbar.ck-topbar .bar-item-shell,
.toolbar.ck-topbar .bar-btn,
.toolbar.ck-topbar input,
.toolbar.ck-topbar button,
.toolbar.ck-topbar a,
.toolbar.ck-topbar .bar-view,
.toolbar.ck-topbar .split-resizer {
  app-region: no-drag;
  -webkit-app-region: no-drag;
}
</style>
