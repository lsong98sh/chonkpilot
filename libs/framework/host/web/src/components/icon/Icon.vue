<template>
  <span
    class="b-icon"
    :class="{ 'is-loading': isSpinning, 'is-missing': isMissing }"
    :style="style"
    :title="isMissing ? `未定义图标：${name}` : undefined"
    v-html="content"
  />
</template>

<script setup>
import { computed } from 'vue'
import { icons } from './icons'

const props = defineProps({
  name: { type: String, default: '' },
  size: { type: [Number, String], default: 16 },
  color: { type: String, default: 'currentColor' },
  /** 未定义图标名的兜底字符；传 '' 则什么都不渲染 */
  fallback: { type: String, default: '·' }
})

const warned = new Set()

const iconSvg = computed(() => {
  if (!props.name) return ''
  const hit = icons[props.name]
  if (!hit && !warned.has(props.name)) {
    warned.add(props.name)
    console.warn(`[Icon] 未定义的图标名：${props.name}（请补到 components/icon/icons.js）`)
  }
  return hit || ''
})

const isMissing = computed(() => !!props.name && !iconSvg.value)
const content = computed(() => iconSvg.value || (isMissing.value ? props.fallback : ''))
const isSpinning = computed(() => props.name === 'loading')
const style = computed(() => ({ fontSize: props.size + 'px', color: props.color }))
</script>

<style scoped>
.b-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  line-height: 0;
}
.b-icon :deep(svg) {
  width: 1em;
  height: 1em;
  display: block;
}
.b-icon.is-loading :deep(svg) {
  /* 2026-11-03 实测：`linear infinite` 旋转会让 WebView2 持续以 ~60fps 推进合成帧
   *（宿主 UI 线程 CPU 70–85%、WM_NULL 探针 >500ms → 窗口卡顿）。
   * 改为 8 段阶梯（≈10fps）+ 有限次数（≈12s）：短加载仍可见转圈，长驻「加载中 / 启动中」
   * 会自动停住（状态文案仍在），避免任何无限动画长期占用渲染帧。 */
  animation: b-icon-spin 0.8s steps(8, end) 15;
}
.b-icon.is-missing {
  line-height: 1;
  opacity: 0.45;
}
@keyframes b-icon-spin {
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
}
</style>
