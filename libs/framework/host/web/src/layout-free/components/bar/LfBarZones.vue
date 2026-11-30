<template>
  <div ref="rootRef" class="bar-zones" :class="{ vertical }" :style="barStyle">
    <!-- 横向栏（顶部 / 底部）：三个区左右排布，可拖拽调宽 -->
    <LfSplitPanel v-if="!vertical" direction="horizontal" :panes="panes" @size-changed="onSizeChanged">
      <template #pane-0>
        <div ref="leftZoneRef" class="bar-zone zone-left" :style="zoneStyle('left')">
          <LfBarItem v-for="item in itemsOf('left')" :key="item.id" :item="item" align="left" />
          <span v-if="!itemsOf('left').length && emptyText" class="bar-empty">{{ emptyText }}</span>
        </div>
      </template>
      <template #pane-1>
        <div class="bar-zone zone-center" :style="zoneStyle('center')">
          <LfBarItem v-for="item in itemsOf('center')" :key="item.id" :item="item" align="left" />
        </div>
      </template>
      <template #pane-2>
        <div ref="rightZoneRef" class="bar-zone zone-right" :style="zoneStyle('right')">
          <LfBarItem v-for="item in itemsOf('right')" :key="item.id" :item="item" align="right" />
          <!-- 附加插槽（如「内容设置」按钮）永远贴在整条栏的最右边 -->
          <slot name="right-extra" />
        </div>
      </template>
    </LfSplitPanel>

    <!-- 纵向栏（左 / 右）：三个区上下堆叠。
         不能再套横向 SplitPanel —— 栏只有 30 多像素宽，三区并排会把内容全部裁掉。 -->
    <template v-else>
      <div ref="leftZoneRef" class="bar-zone zone-left" :style="zoneStyle('left')">
        <LfBarItem v-for="item in itemsOf('left')" :key="item.id" :item="item" align="left" />
        <span v-if="!itemsOf('left').length && emptyText" class="bar-empty">{{ emptyText }}</span>
      </div>
      <div class="bar-zone zone-center" :style="zoneStyle('center')">
        <LfBarItem v-for="item in itemsOf('center')" :key="item.id" :item="item" align="left" />
      </div>
      <div ref="rightZoneRef" class="bar-zone zone-right" :style="zoneStyle('right')">
        <LfBarItem v-for="item in itemsOf('right')" :key="item.id" :item="item" align="right" />
        <slot name="right-extra" />
      </div>
    </template>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, onUpdated, ref } from 'vue'
import LfBarItem from './LfBarItem.vue'

/**
 * 栏（工具栏 / 状态栏 / 自定义工具栏）三个区：靠左区 · 中间区 · 靠右区。
 * 区之间可拖拽调宽（1px 发丝线 + 5px 命中区，见 LfSplitPanel）；
 * 宽度按区名持久化到 localStorage，刷新后保持。
 *
 * 背景色：`background` 是整条栏，`zoneBackground` 是每个区（盖住整条栏的颜色）。
 */
const props = defineProps({
  /** 栏标识，用于持久化区宽 */
  name: { type: String, required: true },
  /** 条目列表（含 zone 字段） */
  items: { type: Array, required: true },
  /** 运行时附加条目（插件状态栏；不写入布局文档） */
  extraItems: { type: Array, default: () => [] },
  emptyText: { type: String, default: '' },
  /** 整条栏背景色（'' = 跟随主题） */
  background: { type: String, default: '' },
  /** 每个区的背景色 { left, center, right }（'' = 跟随栏） */
  zoneBackground: { type: Object, default: () => ({ left: '', center: '', right: '' }) },
  /** 靠左区 / 靠右区默认宽度 */
  defaultSideWidth: { type: Number, default: 260 },
  /** 靠左区默认宽度（缺省回落 defaultSideWidth） */
  defaultLeftWidth: { type: Number, default: 0 },
  /** 靠右区默认宽度（缺省回落 defaultSideWidth） */
  defaultRightWidth: { type: Number, default: 0 },
  /** 纵向栏（左 / 右）：三个区上下堆叠，不套横向 SplitPanel */
  vertical: { type: Boolean, default: false },
  minSideWidth: { type: Number, default: 60 },
  maxSideWidth: { type: Number, default: 900 },
})

const STORE_PREFIX = 'layout-free:bar-zones:v2:'
const rootRef = ref(null)

/** 容器实测宽度（0 = 尚未测量）：用于把两侧定宽区收敛在可用宽内，避免把右端插槽挤出窗口 */
const containerWidth = ref(0)
let ro = null
onMounted(() => {
  if (typeof ResizeObserver !== 'function' || !rootRef.value) return
  ro = new ResizeObserver((entries) => {
    const w = entries[0]?.contentRect?.width
    if (Number.isFinite(w)) containerWidth.value = w
  })
  ro.observe(rootRef.value)
})

/** 整条栏背景（空 = 不写，跟随主题） */
const barStyle = computed(() => (props.background ? { background: props.background } : {}))

/** 某个区的背景色 */
function zoneStyle(zone) {
  const c = props.zoneBackground && props.zoneBackground[zone]
  return c ? { background: c } : {}
}

function loadWidths() {
  try {
    const raw = localStorage.getItem(STORE_PREFIX + props.name)
    return raw ? JSON.parse(raw) : null
  } catch {
    return null
  }
}

const saved = loadWidths()
const leftWidth = ref(saved?.left ?? (props.defaultLeftWidth > 0 ? props.defaultLeftWidth : props.defaultSideWidth))
const rightWidth = ref(saved?.right ?? (props.defaultRightWidth > 0 ? props.defaultRightWidth : props.defaultSideWidth))

/**
 * 两侧内容的**自然宽度**（定宽区放不下内容时，条目会被 `overflow:hidden` 无声裁掉）。
 * 按子元素实测求和，作为区宽的下限兜底；宽度为百分比的 view 条目跳过
 * （百分比本身依赖区宽，计入会形成循环依赖）。
 */
const leftZoneRef = ref(null)
const rightZoneRef = ref(null)
const leftNatural = ref(0)
const rightNatural = ref(0)

function naturalWidth(zoneEl) {
  if (!zoneEl) return 0
  let total = 0
  let count = 0
  for (const el of zoneEl.children) {
    // 百分比宽度 / 撑满（flex:1）的条目会跟随区宽变化，计入会形成「越量越宽」的循环
    if (el.dataset && el.dataset.pct === '1') continue
    if (el.classList && el.classList.contains('bar-item-shell') && el.querySelector('.bar-view.grow')) continue
    total += el.getBoundingClientRect().width
    count++
  }
  // 与 `.bar-zone` 的 gap: 2px 对齐
  return Math.ceil(total + Math.max(0, count - 1) * 2)
}

function measureZone(zoneEl, out) {
  const w = naturalWidth(zoneEl)
  if (w > 0 && w !== out.value) out.value = w
}

function measureZones() {
  measureZone(leftZoneRef.value, leftNatural)
  measureZone(rightZoneRef.value, rightNatural)
}

onMounted(measureZones)
onUpdated(measureZones)

function itemsOf(zone) {
  return [...props.items, ...props.extraItems].filter(
    (i) => i.visible !== false && (i.zone ?? 'left') === zone,
  )
}

/** 中间区最小宽（与 panes 中 center.min 一致） */
const CENTER_MIN = 40
/** 两道分隔条（发丝线 1px）占位 */
const RESIZER_TOTAL = 2

/**
 * 两侧定宽的**收敛值**：persisted / 默认宽可能在窄窗口下把总宽撑出容器
 * （`.split-panel` 是 `overflow:hidden` + 定宽区 `flex-shrink:0` → 右区连同
 * `#right-extra`（窗口最小化/最大化/关闭）会被整体挤到窗口外）。
 * 这里按实测容器宽等比压缩两侧，且各自不低于 `minSideWidth`。
 */
const sideWidths = computed(() => {
  let l = Math.min(props.maxSideWidth, Math.max(props.minSideWidth, leftWidth.value, leftNatural.value))
  let r = Math.min(props.maxSideWidth, Math.max(props.minSideWidth, rightWidth.value, rightNatural.value))
  const total = containerWidth.value
  if (!total) return { left: l, right: r }
  const avail = total - RESIZER_TOTAL
  if (l + r + CENTER_MIN <= avail) return { left: l, right: r }
  const room = Math.max(props.minSideWidth * 2, avail - CENTER_MIN)
  const scale = room / (l + r)
  l = Math.max(props.minSideWidth, Math.floor(l * scale))
  r = Math.max(props.minSideWidth, Math.floor(r * scale))
  return { left: l, right: r }
})

const panes = computed(() => [
  {
    id: 'left',
    size: sideWidths.value.left,
    min: props.minSideWidth,
    max: props.maxSideWidth,
  },
  { id: 'center', flex: true, min: CENTER_MIN },
  {
    id: 'right',
    size: sideWidths.value.right,
    min: props.minSideWidth,
    max: props.maxSideWidth,
  },
])

/** 拖拽结束：按实测宽度回写并持久化 */
function onSizeChanged() {
  const zones = rootRef.value?.querySelectorAll('.bar-zone')
  if (!zones || zones.length !== 3) return
  leftWidth.value = Math.round(zones[0].getBoundingClientRect().width)
  rightWidth.value = Math.round(zones[2].getBoundingClientRect().width)
  persist()
}

let timer = null
function persist() {
  clearTimeout(timer)
  timer = setTimeout(() => {
    try {
      localStorage.setItem(
        STORE_PREFIX + props.name,
        JSON.stringify({ left: leftWidth.value, right: rightWidth.value }),
      )
    } catch {
      /* 忽略存储失败 */
    }
  }, 300)
}

onBeforeUnmount(() => {
  clearTimeout(timer)
  if (ro) {
    ro.disconnect()
    ro = null
  }
})
</script>

<style scoped>
.bar-zones {
  width: 100%;
  height: 100%;
  min-width: 0;
}

/* 纵向栏：三区上下堆叠，整条可纵向滚动（横向绝不滚动） */
.bar-zones.vertical {
  display: flex;
  flex-direction: column;
  align-items: stretch;
  overflow-x: hidden;
  overflow-y: auto;
}

.bar-zones.vertical .bar-zone {
  flex: none;
  width: 100%;
  height: auto;
  min-height: 0;
  flex-direction: column;
  align-items: center;
  gap: 2px;
  padding: 3px 0;
  overflow-x: hidden;
  overflow-y: visible;
}

.bar-zone {
  display: flex;
  align-items: center;
  gap: 2px;
  min-width: 0;
  height: 100%;
  overflow: hidden;
}

/* 内层条目直接排布：宽度百分比相对区宽计算，不能套 max-content 容器 */
.zone-left {
  justify-content: flex-start;
}

.zone-center {
  justify-content: center;
}

.zone-right {
  justify-content: flex-end;
}

.bar-empty {
  color: var(--lf-text-weak);
  font-size: 12px;
  padding: 0 6px;
  white-space: nowrap;
}

/* 栏的右边附加插槽（如「内容设置」）永远不被挤掉 */
.bar-zone.zone-right > :last-child:not(.bar-item-shell) {
  flex: none;
}
</style>

<style>
/* 栏里三个区之间的 resizer 不显示边框色（只保留 hover / 拖拽的命中反馈） */
.bar-zones .split-resizer {
  background: transparent;
}
</style>
