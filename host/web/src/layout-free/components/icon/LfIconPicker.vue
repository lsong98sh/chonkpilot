<template>
  <LfDropdown :name="`icon-${nameKey}`" :min-width="360" :max-height="460" align="left">
    <template #trigger>
      <button
        class="icon-picker-trigger"
        :title="value ? `图标：${value}` : '选择图标'"
        @click="toggleDropdown(`icon-${nameKey}`)"
      >
        <LfIcon :name="value" :size="15" fallback="·" />
        <span class="caret">▾</span>
      </button>
    </template>

    <div class="icon-popup">
      <div class="ip-head">
        <input
          type="text"
          class="ip-search"
          placeholder="搜索图标（英文名，如 layout / folder / chat）"
          :value="query"
          @input="query = $event.target.value"
        />
        <span class="ip-count">{{ matchedCount }}</span>
        <button class="ip-clear" title="清除图标" @click="pick('')">✕</button>
      </div>

      <!-- 按分类分组（IDE / 办公 / LLM / 代码 / 文件 / 工具 / 配置 / 箭头 / 媒体 / 通用） -->
      <div class="ip-groups">
        <section v-for="g in shownGroups" :key="g.key" class="ip-group">
          <div class="ip-group-title">
            {{ g.label }}<span class="ip-group-count">{{ g.icons.length }}</span>
          </div>
          <div class="ip-grid">
            <button
              v-for="n in g.icons"
              :key="n"
              class="ip-cell"
              :class="{ active: n === value }"
              :title="n"
              @click="pick(n)"
            >
              <LfIcon :name="n" :size="16" fallback="·" />
            </button>
          </div>
        </section>
      </div>
      <div v-if="!matchedCount" class="ip-empty">没有匹配的图标</div>
    </div>
  </LfDropdown>
</template>

<script setup>
import { computed, ref } from 'vue'
import LfDropdown from '../../components/ui/LfDropdown.vue'
import { getLayoutDeps } from '../../deps.js'
import { useEditStore } from '../../stores/edit'
import { toggleDropdown } from '../../stores/actions'

defineProps({
  /** 当前图标值（图标名） */
  value: { type: String, default: '' },
  /** 下拉唯一 key 后缀（一般传条目 id，保证多个选择器互不干扰） */
  nameKey: { type: String, required: true },
})

const emit = defineEmits(['pick'])

const edit = useEditStore()
const query = ref('')

/**
 * 可选图标清单由宿主注入（components/icon/icons.js）：
 *  - `iconGroups` 分类清单（优先，用于分组展示）；
 *  - `iconNames` 平坦清单（兜底：宿主没注入分类时单组展示）。
 */
const groups = computed(() => {
  const deps = getLayoutDeps()
  const names = deps.iconNames ?? []
  const list = Array.isArray(deps.iconGroups) ? deps.iconGroups : []
  const valid = (n) => names.includes(n)
  const out = list
    .map((g) => ({ key: g.key ?? g.label, label: g.label ?? g.key, icons: (g.icons ?? []).filter(valid) }))
    .filter((g) => g.icons.length)
  if (out.length) return out
  return [{ key: 'all', label: '全部', icons: names.slice() }]
})

/** 搜索过滤：保留分类结构（分类内过滤），并去掉空分类 */
const shownGroups = computed(() => {
  const q = query.value.trim().toLowerCase()
  if (!q) return groups.value
  return groups.value
    .map((g) => ({ ...g, icons: g.icons.filter((n) => n.includes(q)) }))
    .filter((g) => g.icons.length)
})

const matchedCount = computed(() => shownGroups.value.reduce((n, g) => n + g.icons.length, 0))

function pick(name) {
  emit('pick', name)
  // 选完即收起选择器（与菜单条目一致的交互）
  edit.closeDropdowns()
}
</script>

<style scoped>
.icon-picker-trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 3px;
  height: 25px;
  min-width: 44px;
  padding: 0 6px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  background: #fff;
  color: var(--lf-text);
  cursor: pointer;
  flex: none;
}

.icon-picker-trigger:hover {
  border-color: var(--lf-accent);
  color: var(--lf-accent);
}

.icon-picker-trigger .caret {
  font-size: 9px;
  opacity: 0.7;
}

.icon-popup {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 400px;
  overflow: auto;
}

.ip-head {
  display: flex;
  gap: 4px;
  align-items: center;
  position: sticky;
  top: 0;
  background: #fff;
  padding-bottom: 4px;
  z-index: 2;
}

.ip-search {
  flex: 1;
  height: 24px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  padding: 0 6px;
  font-size: 12px;
}

.ip-count {
  font-size: 11px;
  color: var(--lf-text-weak);
  min-width: 26px;
  text-align: right;
}

.ip-clear {
  width: 24px;
  height: 24px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  background: #fff;
  color: var(--lf-text-weak);
  cursor: pointer;
}

.ip-clear:hover {
  border-color: #d33;
  color: #d33;
}

.ip-groups {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

/* 分类标题吸顶，滚动时始终知道当前分类 */
.ip-group-title {
  display: flex;
  align-items: center;
  gap: 5px;
  position: sticky;
  top: 28px;
  z-index: 1;
  height: 22px;
  padding: 0 2px;
  background: #fff;
  font-size: 11px;
  font-weight: 600;
  color: var(--lf-text-weak);
}

.ip-group-count {
  color: var(--lf-accent);
  background: var(--lf-accent-soft);
  border-radius: 8px;
  padding: 0 5px;
  font-weight: 500;
}

/* 每行固定 8 个，点击即选 */
.ip-grid {
  display: grid;
  grid-template-columns: repeat(8, minmax(0, 1fr));
  gap: 4px;
}

.ip-cell {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 30px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--lf-text);
  cursor: pointer;
}

.ip-cell:hover {
  background: var(--lf-accent-soft);
  color: var(--lf-accent);
}

.ip-cell.active {
  border-color: var(--lf-accent);
  background: var(--lf-accent-soft);
  color: var(--lf-accent);
}

.ip-empty {
  font-size: 12px;
  color: var(--lf-text-weak);
  padding: 8px;
  text-align: center;
}
</style>
