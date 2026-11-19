<template>
  <!-- 浮层面板外壳（无蒙板 / 点外部不关闭）：标题栏 + 可放 view 的 body。
       激活（点击任意位置）由 PanelManager 统一重排 z-order —— 本组件只发 activate 事件。 -->
  <div
    ref="shellRef"
    class="lf-panel"
    :class="[`is-${panelState}`, { 'is-hidden': !visible }, resolvedOptions.className]"
    :style="shellStyle"
    :data-panel-id="panelId"
    role="region"
    :aria-label="title"
    tabindex="-1"
    @mousedown.capture="onActivate"
  >
    <div
      ref="headerRef"
      class="lf-panel-header"
      :class="{ 'is-static': !resolvedOptions.draggable || panelState === 'maximized' }"
      @mousedown.prevent="onHeaderMouseDown"
      @dblclick="onHeaderDblClick"
      @click="onHeaderClick"
    >
      <span class="lf-panel-title" :title="title">{{ title }}</span>
      <div class="lf-panel-actions">
        <button
          v-if="resolvedOptions.minimizable && panelState !== 'minimized'"
          class="lf-panel-btn"
          type="button"
          :title="tr('panel.minimize')"
          :aria-label="tr('panel.minimize')"
          @mousedown.stop
          @click.stop="minimize"
        >
          <svg width="10" height="10" viewBox="0 0 12 12" aria-hidden="true">
            <rect x="1.5" y="5.5" width="9" height="1" fill="currentColor" />
          </svg>
        </button>
        <button
          v-if="resolvedOptions.maximizable && panelState !== 'minimized'"
          class="lf-panel-btn"
          type="button"
          :title="panelState === 'maximized' ? tr('panel.restore') : tr('panel.maximize')"
          :aria-label="panelState === 'maximized' ? tr('panel.restore') : tr('panel.maximize')"
          @mousedown.stop
          @click.stop="toggleMaximize"
        >
          <svg v-if="panelState === 'maximized'" width="10" height="10" viewBox="0 0 12 12" aria-hidden="true">
            <rect x="3.5" y="0.5" width="8" height="8" rx="1" fill="none" stroke="currentColor" stroke-width="1.2" />
            <path
              d="M3.5 3.5H1.5a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h6a1 1 0 0 0 1-1v-2"
              fill="none"
              stroke="currentColor"
              stroke-width="1.2"
            />
          </svg>
          <svg v-else width="10" height="10" viewBox="0 0 12 12" aria-hidden="true">
            <rect x="1.5" y="1.5" width="9" height="9" rx="1" fill="none" stroke="currentColor" stroke-width="1.2" />
          </svg>
        </button>
        <button
          v-if="resolvedOptions.closable"
          class="lf-panel-btn is-close"
          type="button"
          :title="tr('panel.close')"
          :aria-label="tr('panel.close')"
          @mousedown.stop
          @click.stop="onClose"
        >
          <svg width="10" height="10" viewBox="0 0 12 12" aria-hidden="true">
            <path d="M1 1l10 10M11 1L1 11" stroke="currentColor" stroke-width="1.4" fill="none" />
          </svg>
        </button>
      </div>
    </div>

    <div v-show="panelState !== 'minimized'" class="lf-panel-body">
      <slot />
    </div>

    <!-- 八向缩放命中区（resizable + 普通态；最大化 / 最小化不缩放） -->
    <template v-if="resolvedOptions.resizable && panelState === 'normal'">
      <div
        v-for="dir in RESIZE_DIRS"
        :key="dir"
        class="lf-panel-resize"
        :class="`dir-${dir}`"
        @mousedown.prevent.stop="onResizeMouseDown($event, dir)"
      />
    </template>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import {
  DefaultPanelOptions,
  PANEL_MINIMIZED_WIDTH,
  PANEL_MINIMIZED_HEIGHT,
} from './panelOptions'
import { clampMove, computeResize } from '../../utils/panelGeometry'
import { tr } from '../../deps.js'

const props = defineProps({
  panelId: { type: String, required: true },
  /** 响应式选项对象（PanelManager 传入；setOptions 原地改属性即可生效） */
  options: { type: Object, required: true },
  /** 初始位置（PanelManager 已按级联 / 视口 clamp 算好） */
  initialX: { type: Number, default: 0 },
  initialY: { type: Number, default: 0 },
  /** 初始层级（打开时位于栈顶；之后由 manager 重排） */
  zIndex: { type: Number, default: 0 },
})

const emit = defineEmits([
  'activate',
  'close',
  'hide',
  'show',
  'minimize',
  'maximize',
  'restore',
  'move',
  'resize',
])

const RESIZE_DIRS = ['n', 's', 'e', 'w', 'ne', 'nw', 'se', 'sw']

/** 最小化尺寸（em → px 需要读面板自身 font-size） */
const MIN_WIDTH_EM = Number.parseFloat(PANEL_MINIMIZED_WIDTH) || 10
const MIN_HEIGHT_EM = Number.parseFloat(PANEL_MINIMIZED_HEIGHT) || 1.2

const resolvedOptions = computed(() => ({ ...DefaultPanelOptions, ...props.options }))

const shellRef = ref(null)
const headerRef = ref(null)

/** 标题：setTitle 优先，其次 options.title（setOptions({ title }) 也能生效） */
const localTitle = ref('')
const title = computed(() => localTitle.value || resolvedOptions.value.title || '')

const visible = ref(true)
/** 'normal' | 'minimized' | 'maximized' */
const panelState = ref('normal')
/** 最小化前的状态（最大化态最小化 → 还原回最大化） */
let preMinimizeState = 'normal'

const currentZIndex = ref(props.zIndex)

const position = reactive({ x: props.initialX, y: props.initialY })
const size = reactive({
  width: resolvedOptions.value.width,
  height: resolvedOptions.value.height,
})

function cssSize(v) {
  return typeof v === 'number' ? `${v}px` : v
}

function numOr0(v) {
  const n = Number(v)
  return Number.isFinite(n) ? n : 0
}

/** number → px；CSS 长度字符串原样；null / 空串 → undefined（不写 style，避免 `Number(null)=0`） */
function cssLength(v) {
  if (v == null || v === '') return undefined
  const n = Number(v)
  return Number.isFinite(n) ? `${n}px` : v
}

function viewport() {
  return { innerWidth: window.innerWidth, innerHeight: window.innerHeight }
}

const shellStyle = computed(() => {
  const base = {
    zIndex: String(currentZIndex.value),
    position: 'fixed',
    display: visible.value ? undefined : 'none',
  }
  if (panelState.value === 'maximized') {
    return {
      ...base,
      top: '8px',
      left: '8px',
      right: '8px',
      bottom: '8px',
      width: 'auto',
      height: 'auto',
      minWidth: '0',
      minHeight: '0',
      maxWidth: 'none',
      maxHeight: 'none',
    }
  }
  if (panelState.value === 'minimized') {
    return {
      ...base,
      left: `${position.x}px`,
      top: `${position.y}px`,
      width: PANEL_MINIMIZED_WIDTH,
      height: PANEL_MINIMIZED_HEIGHT,
      minWidth: '0',
      minHeight: '0',
      maxWidth: 'none',
      maxHeight: 'none',
    }
  }
  return {
    ...base,
    left: `${position.x}px`,
    top: `${position.y}px`,
    width: cssSize(size.width),
    height: cssSize(size.height),
    minWidth: cssLength(resolvedOptions.value.minWidth),
    minHeight: cssLength(resolvedOptions.value.minHeight),
    // max 为 0 / null / 空 → 不限制（`Number(null)=0` 曾导致面板被压到 0 宽）
    maxWidth: resolvedOptions.value.maxWidth ? cssLength(resolvedOptions.value.maxWidth) : undefined,
    maxHeight: resolvedOptions.value.maxHeight ? cssLength(resolvedOptions.value.maxHeight) : undefined,
  }
})

/** 点击面板任意位置 → 激活（manager 重排 z-order） */
function onActivate() {
  emit('activate')
}

function onClose() {
  emit('close')
}

/* ── 移动（标题栏） ─────────────────────────────────────── */

let dragging = false
let dragMoved = false
let dragStartX = 0
let dragStartY = 0
let dragOrigX = 0
let dragOrigY = 0

function onHeaderMouseDown(e) {
  if (!resolvedOptions.value.draggable || panelState.value === 'maximized') return
  if (e.target.closest('.lf-panel-actions')) return
  dragging = true
  dragMoved = false
  dragStartX = e.clientX
  dragStartY = e.clientY
  dragOrigX = position.x
  dragOrigY = position.y
  document.addEventListener('mousemove', onDragMove, { passive: true })
  document.addEventListener('mouseup', onDragEnd, { once: true })
}

function onDragMove(e) {
  if (!dragging) return
  const dx = e.clientX - dragStartX
  const dy = e.clientY - dragStartY
  if (Math.abs(dx) > 3 || Math.abs(dy) > 3) dragMoved = true
  const el = shellRef.value
  const next = clampMove({
    x: dragOrigX + dx,
    y: dragOrigY + dy,
    width: el ? el.offsetWidth : 0,
    height: el ? el.offsetHeight : 0,
    viewport: viewport(),
  })
  position.x = next.x
  position.y = next.y
  emit('move', { x: next.x, y: next.y })
}

function onDragEnd() {
  dragging = false
  document.removeEventListener('mousemove', onDragMove)
  document.removeEventListener('mouseup', onDragEnd)
}

/** 最小化态点标题条 → 还原（拖拽过则不触发，避免移动后误还原） */
function onHeaderClick(e) {
  if (e.target.closest('.lf-panel-actions')) return
  if (panelState.value === 'minimized' && !dragMoved) restore()
  dragMoved = false
}

function onHeaderDblClick(e) {
  if (e.target.closest('.lf-panel-actions')) return
  if (panelState.value === 'minimized') restore()
  else toggleMaximize()
}

/* ── 缩放（八向） ───────────────────────────────────────── */

/** 进行中的缩放监听（卸载 / 重入时统一注销，避免 document 监听泄漏） */
let activeResize = null

function endResize() {
  if (!activeResize) return
  document.removeEventListener('mousemove', activeResize.move, true)
  document.removeEventListener('mouseup', activeResize.up)
  activeResize = null
}

function onResizeMouseDown(e, dir) {
  if (!resolvedOptions.value.resizable || panelState.value !== 'normal') return
  endResize()
  const el = shellRef.value
  const start = {
    x: position.x,
    y: position.y,
    width: el ? el.offsetWidth : numOr0(size.width),
    height: el ? el.offsetHeight : numOr0(size.height),
  }
  const startX = e.clientX
  const startY = e.clientY

  const onMove = (ev) => {
    ev.preventDefault()
    const next = computeResize({
      dir,
      x: start.x,
      y: start.y,
      width: start.width,
      height: start.height,
      dx: ev.clientX - startX,
      dy: ev.clientY - startY,
      minWidth: numOr0(resolvedOptions.value.minWidth),
      minHeight: numOr0(resolvedOptions.value.minHeight),
      viewport: viewport(),
    })
    // maxWidth / maxHeight（可选）：数字或 CSS 长度；只在数字时参与运算
    const maxW = Number(resolvedOptions.value.maxWidth)
    const maxH = Number(resolvedOptions.value.maxHeight)
    if (Number.isFinite(maxW) && maxW > 0) next.width = Math.min(next.width, maxW)
    if (Number.isFinite(maxH) && maxH > 0) next.height = Math.min(next.height, maxH)
    position.x = next.x
    position.y = next.y
    size.width = next.width
    size.height = next.height
    emit('resize', next)
  }
  const onUp = () => endResize()

  activeResize = { move: onMove, up: onUp }
  document.addEventListener('mousemove', onMove, { passive: false, capture: true })
  document.addEventListener('mouseup', onUp, { once: true })
}

/* ── 状态迁移 ───────────────────────────────────────────── */

/** 最小化标题条的实际像素尺寸（em 相对面板 font-size） */
function minimizedPx() {
  const el = shellRef.value
  const fs = el ? Number.parseFloat(window.getComputedStyle(el).fontSize) || 13 : 13
  return { width: fs * MIN_WIDTH_EM, height: fs * MIN_HEIGHT_EM }
}

function minimize() {
  if (!resolvedOptions.value.minimizable || panelState.value === 'minimized') return
  preMinimizeState = panelState.value
  panelState.value = 'minimized'
  // 最大化态最小化 → 标题条落在最大化区域左上（而不是最大化之前的旧坐标）
  if (preMinimizeState === 'maximized') {
    position.x = 8
    position.y = 8
  }
  const m = minimizedPx()
  const next = clampMove({ x: position.x, y: position.y, width: m.width, height: m.height, viewport: viewport() })
  position.x = next.x
  position.y = next.y
  emit('minimize')
}

function maximize() {
  if (!resolvedOptions.value.maximizable || panelState.value === 'maximized') return
  preMinimizeState = 'normal'
  panelState.value = 'maximized'
  emit('maximize')
}

/**
 * 还原：最大化 → 普通；最小化 → **最小化之前的状态**（可能是最大化）。
 * 普通态调用是 no-op（避免把「还原」误当「重新布局」）。
 */
function restore() {
  if (panelState.value === 'normal') return
  panelState.value = panelState.value === 'minimized' ? preMinimizeState || 'normal' : 'normal'
  emit('restore')
}

function toggleMaximize() {
  if (panelState.value === 'maximized') restore()
  else maximize()
}

function hide() {
  if (!visible.value) return
  visible.value = false
  emit('hide')
}

function show() {
  if (visible.value) return
  visible.value = true
  emit('show')
  // 隐藏期间窗口可能变小：显示后按实测尺寸重新夹回可见范围（display:none 时 offset 为 0，等一帧）
  if (typeof requestAnimationFrame === 'function') requestAnimationFrame(onWindowResize)
}

/* ── 视口变化：夹回可见范围 ─────────────────────────────── */

function onWindowResize() {
  if (!visible.value || panelState.value === 'maximized') return
  const el = shellRef.value
  if (!el) return
  const vp = viewport()
  if (panelState.value === 'normal') {
    if (typeof size.width === 'number') size.width = Math.min(size.width, Math.max(numOr0(resolvedOptions.value.minWidth), vp.innerWidth))
    if (typeof size.height === 'number') size.height = Math.min(size.height, Math.max(numOr0(resolvedOptions.value.minHeight), vp.innerHeight))
  }
  const next = clampMove({
    x: position.x,
    y: position.y,
    width: el.offsetWidth,
    height: el.offsetHeight,
    viewport: vp,
  })
  position.x = next.x
  position.y = next.y
}

/* ── 对外方法（PanelManager 经 exposed 调用） ───────────── */

function setZIndex(z) {
  const n = Number(z)
  if (Number.isFinite(n)) currentZIndex.value = n
}

function setTitle(next) {
  localTitle.value = next == null ? '' : String(next)
}

function setPosition(x, y) {
  const el = shellRef.value
  const next = clampMove({
    x: numOr0(x),
    y: numOr0(y),
    width: el ? el.offsetWidth : numOr0(size.width),
    height: el ? el.offsetHeight : numOr0(size.height),
    viewport: viewport(),
  })
  position.x = next.x
  position.y = next.y
  emit('move', { x: next.x, y: next.y })
}

function setSize(w, h) {
  const minW = numOr0(resolvedOptions.value.minWidth)
  const minH = numOr0(resolvedOptions.value.minHeight)
  if (typeof w === 'number' && Number.isFinite(w)) size.width = Math.max(minW, w)
  else if (w != null) size.width = w
  if (typeof h === 'number' && Number.isFinite(h)) size.height = Math.max(minH, h)
  else if (h != null) size.height = h
  emit('resize', { x: position.x, y: position.y, width: size.width, height: size.height })
}

function getState() {
  return panelState.value
}

function isVisible() {
  return visible.value
}

function focusPanel() {
  shellRef.value?.focus?.()
}

onMounted(() => {
  window.addEventListener('resize', onWindowResize)
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', onWindowResize)
  endResize()
  // 与注册时的 capture 标志严格一致（否则监听泄漏）
  document.removeEventListener('mousemove', onDragMove)
  document.removeEventListener('mouseup', onDragEnd)
})

defineExpose({
  setZIndex,
  setTitle,
  setPosition,
  setSize,
  show,
  hide,
  minimize,
  maximize,
  restore,
  toggleMaximize,
  getState,
  isVisible,
  focus: focusPanel,
})
</script>

<style scoped>
.lf-panel {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  background: var(--lf-panel);
  border: 1px solid var(--lf-border-strong);
  border-radius: 8px;
  box-shadow: 0 14px 40px rgba(16, 26, 44, 0.28);
  overflow: hidden;
  font-family: var(--lf-font);
  font-size: 13px;
  color: var(--lf-text);
  outline: none;
}

.lf-panel-header {
  flex: none;
  display: flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 6px 0 10px;
  background: var(--lf-bar);
  border-bottom: 1px solid var(--lf-border);
  cursor: move;
  user-select: none;
}

.lf-panel-header.is-static {
  cursor: default;
}

.lf-panel-title {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-weight: 600;
  font-size: 12.5px;
}

.lf-panel-actions {
  display: flex;
  align-items: center;
  gap: 2px;
  flex: none;
}

.lf-panel-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  padding: 0;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--lf-text-weak);
}

.lf-panel-btn:hover {
  background: var(--lf-tree-hover);
  color: var(--lf-text);
}

.lf-panel-btn.is-close:hover {
  background: var(--ck-danger, #d33);
  color: #fff;
}

.lf-panel-body {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
  overflow: hidden;
  background: var(--lf-panel);
}

.lf-panel-body > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

/* ── 最小化：坍缩为 10em × 1.2em 标题条（位置保持不变；点标题条还原） ── */
.lf-panel.is-minimized {
  border-radius: 6px;
}

.lf-panel.is-minimized .lf-panel-header {
  height: 100%;
  gap: 2px;
  padding: 0 2px 0 6px;
  border-bottom: none;
  background: var(--lf-tree-hover);
}

.lf-panel.is-minimized .lf-panel-title {
  font-size: 10px;
  font-weight: 600;
  color: var(--lf-text);
}

.lf-panel.is-minimized .lf-panel-btn {
  width: 13px;
  height: 13px;
}

.lf-panel.is-minimized .lf-panel-btn svg {
  width: 8px;
  height: 8px;
}

/* ── 缩放命中区（本体在圆角容器内，不撑破 overflow） ── */
.lf-panel-resize {
  position: absolute;
  z-index: 2;
}

.lf-panel-resize.dir-n {
  top: 0;
  left: 8px;
  right: 8px;
  height: 5px;
  cursor: ns-resize;
}

.lf-panel-resize.dir-s {
  bottom: 0;
  left: 8px;
  right: 8px;
  height: 5px;
  cursor: ns-resize;
}

.lf-panel-resize.dir-e {
  right: 0;
  top: 8px;
  bottom: 8px;
  width: 5px;
  cursor: ew-resize;
}

.lf-panel-resize.dir-w {
  left: 0;
  top: 8px;
  bottom: 8px;
  width: 5px;
  cursor: ew-resize;
}

.lf-panel-resize.dir-ne {
  top: 0;
  right: 0;
  width: 10px;
  height: 10px;
  cursor: nesw-resize;
}

.lf-panel-resize.dir-nw {
  top: 0;
  left: 0;
  width: 10px;
  height: 10px;
  cursor: nwse-resize;
}

.lf-panel-resize.dir-se {
  right: 0;
  bottom: 0;
  width: 12px;
  height: 12px;
  cursor: nwse-resize;
  background: linear-gradient(135deg, transparent 50%, var(--lf-border-strong) 50%);
  border-radius: 0 0 8px 0;
}

.lf-panel-resize.dir-sw {
  left: 0;
  bottom: 0;
  width: 10px;
  height: 10px;
  cursor: nesw-resize;
}
</style>