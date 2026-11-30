<!--
  自由布局形态 · 状态栏外壳（UILAYOUT-1 §7 P4①）。
  条目取 `layout.free` 文档的 `statusbar`（实时项 = 栏视图条目，裁决 2）。
-->
<template>
  <div ref="rootRef" class="statusbar ck-statusbar" :style="thicknessStyle">
    <LfBarZones
      name="statusbar"
      :items="items"
      :extra-items="extraItems"
      :background="bar.background"
      :zone-background="bar.zoneBackground"
      :default-left-width="420"
      :default-right-width="220"
      empty-text=""
    />
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import LfBarZones from '@ckfw/layout-free/components/bar/LfBarZones.vue'
import { getLayoutEngine } from '@ckfw/layout/index.js'
import { pluginBarItems } from '../../packages/plugin-ui/src/pluginBar.js'
import { parseSize, sizeToCss } from '@ckfw/layout-free/utils/cssSize'

const engine = getLayoutEngine()

const bar = computed(() =>
  engine ? engine.renderBar('statusbar') : { items: [], background: '', zoneBackground: {} },
)
const items = computed(() => bar.value.items ?? [])

/* ── 栏厚度（v10）：px/em/rem 显式；auto 跟随主题；fit-content 贴合内容 ──
   实测像素上抛给 MainLayout 的外层分割面板（状态栏在底部）。 */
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
onMounted(() => {
  reportThickness()
  if (typeof ResizeObserver === 'function' && rootRef.value) {
    thicknessRo = new ResizeObserver(reportThickness)
    thicknessRo.observe(rootRef.value)
  }
})
onBeforeUnmount(() => {
  if (thicknessRo) {
    thicknessRo.disconnect()
    thicknessRo = null
  }
})
// 内置常驻条目（不写布局文档）：CK Store 抽屉入口（PLUGIN-LOAD-1 D17）
const builtinItems = [
  { id: 'sb_ckstore', kind: 'view', zone: 'right', viewKey: 'ck-store', width: 24, height: 20, tooltip: 'CK Store' },
]
// 插件状态栏条目（manifest ui.statusbar[]；不写入布局文档）
const pluginItems = computed(() => [
  ...pluginBarItems('left'),
  ...pluginBarItems('center'),
  ...pluginBarItems('right'),
])
// 附加条目顺序 = 插件条目 → 内置条目（内置图标贴最右）
const extraItems = computed(() => [...pluginItems.value, ...builtinItems])
</script>

<style scoped>
.ck-statusbar {
  height: var(--statusbar-height);
  background: var(--bg-secondary, #f5f5f5);
  border-top: 1px solid var(--border);
  font-size: 12px;
  color: var(--text-muted, #888);
  flex-shrink: 0;
  user-select: none;
}
</style>

<style>
.toolbar.ck-statusbar .bar-zone,
.ck-statusbar .bar-zone {
  -webkit-app-region: no-drag;
}
</style>
