<template>
  <div class="bar-item-shell" :style="shellStyle" :data-pct="!item.grow && pctWidth ? '1' : undefined">
    <!-- view：栏里内嵌一个 view，宽 / 高可配（px 或 %） -->
    <div v-if="item.kind === 'view'" class="bar-view" :class="{ grow: item.grow }" :style="viewStyle" :title="tooltipText || labelText">
      <LfViewHost :view-ref="viewRef" />
    </div>

    <!-- 按钮 -->
    <button
      v-else-if="item.kind === 'button'"
      class="bar-btn"
      :class="[`style-${item.style}`]"
      :title="tooltipText || labelText"
      :disabled="item.disabled"
      @click="onCommand"
    >
      <LfIcon v-if="item.style !== 'text'" :name="item.icon ?? ''" :size="15" fallback="·" />
      <span v-if="item.style !== 'icon'" class="lbl">{{ labelText }}</span>
    </button>

    <!-- 菜单 -->
    <LfDropdown v-else :name="`bar-${item.id}`" :min-width="200" :align="align">
      <template #trigger>
        <button
          class="bar-btn"
          :class="[`style-${item.style}`, { active: isOpen }]"
          :title="tooltipText || labelText"
          :disabled="item.disabled"
          @click="toggleDropdown(`bar-${item.id}`)"
        >
          <LfIcon v-if="item.style !== 'text'" :name="item.icon ?? ''" :size="15" fallback="·" />
          <span v-if="item.style !== 'icon'" class="lbl">{{ labelText }}</span>
          <LfIcon v-if="item.style !== 'icon'" class="caret" name="chevron-down" :size="11" />
        </button>
      </template>
      <LfBarMenuTree :nodes="item.children ?? []" />
    </LfDropdown>
  </div>
</template>

<script setup>
import { computed } from 'vue'
import LfDropdown from '../../components/ui/LfDropdown.vue'
import LfBarMenuTree from './LfBarMenuTree.vue'
import LfViewHost from '../../views/LfViewHost.vue'
import { runCommand } from '../../utils/commands'
import { useEditStore } from '../../stores/edit'
import { toggleDropdown } from '../../stores/actions'
import { tr } from '../../deps.js'

const props = defineProps({
  /** 栏条目（button | menu | view） */
  item: { type: Object, required: true },
  /** 弹层对齐方向：left | right */
  align: { type: String, default: 'left' },
})

const edit = useEditStore()
const isOpen = computed(() => edit.dropdowns[`bar-${props.item.id}`] === true)

/* ── 文案：默认条目带 labelI18n（宿主迁移时按已知默认标签补齐），
   渲染期走 layoutFree 命名空间；切语言即时生效，自定义标签保持原样。 ── */
const labelText = computed(() => (props.item.labelI18n ? tr(props.item.labelI18n) : props.item.label))
const tooltipText = computed(() =>
  props.item.tooltipI18n ? tr(props.item.tooltipI18n) : (props.item.tooltip || '')
)

/** 按钮条目：直接执行配置里的命令（G-89：同进程不走 mq） */
function onCommand() {
  runCommand(props.item.command)
}

/* ── view 条目 ── */
const viewRef = computed(() => ({
  viewKey: props.item.viewKey,
  instanceKey: props.item.instanceKey ?? null,
}))

/** 尺寸值 → CSS：`数字%` 原样保留，正数 → `${n}px`（与 config-normalize#normBarSize 同口径） */
function sizeCss(v) {
  if (typeof v === 'string') {
    const s = v.trim()
    if (/^\d+(\.\d+)?%$/.test(s)) return s
  }
  const n = Number(v)
  return Number.isFinite(n) && n > 0 ? `${n}px` : ''
}

/* ── view 条目尺寸 ──
 * 百分比必须挂在外层 shell 上才有「确定的参照物」：
 * `.bar-item-shell` 是 `.bar-zone` 的 flex 子项，zone 有确定宽高；而 shell 自身
 * 宽度 auto（shrink-to-fit）时，内部子元素的 % 会退化成 auto。
 * 所以：% → shell 定 %，内层 view 填 100%；px → 仍写在内层 view 上。
 */
const pctWidth = computed(() => pctOf(props.item.width))
const pctHeight = computed(() => pctOf(props.item.height))

function pctOf(v) {
  if (typeof v !== 'string') return ''
  const s = v.trim()
  return /^\d+(\.\d+)?%$/.test(s) ? s : ''
}

const shellStyle = computed(() => {
  const s = {}
  if (props.item.grow) return s // 撑满所在区时忽略定尺
  if (pctWidth.value) {
    s.width = pctWidth.value
    s.flex = 'none'
  }
  if (pctHeight.value) s.height = '100%'
  return s
})

/** 尺寸：给了宽 / 高就定尺；grow = true 时撑满所在区（不写尺寸） */
const viewStyle = computed(() => {
  if (props.item.grow) return {}
  const s = {}
  if (pctWidth.value) {
    s.width = '100%'
  } else {
    const w = sizeCss(props.item.width)
    if (w) s.width = w
  }
  if (pctHeight.value) {
    // shell 已撑满区高（100%），这里的 % 因此等价于「相对所在区」
    s.height = pctHeight.value
  } else {
    const h = sizeCss(props.item.height)
    if (h) s.height = h
  }
  return s
})
</script>

<style scoped>
.bar-item-shell {
  display: inline-flex;
  align-items: center;
}

/* 栏里内嵌的 view（如搜索框）：定尺或撑满 */
.bar-view {
  display: flex;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

.bar-view.grow {
  flex: 1;
}

.bar-view > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

.bar-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 8px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--lf-text);
  white-space: nowrap;
}

.bar-btn:hover:not(:disabled) {
  background: var(--lf-accent-soft);
  border-color: #cddcff;
}

.bar-btn.active {
  background: var(--lf-accent-soft);
  border-color: var(--lf-accent);
}

.bar-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.bar-btn .caret {
  opacity: 0.65;
}
</style>
