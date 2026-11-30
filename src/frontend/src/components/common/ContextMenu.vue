<template>
  <Teleport to="body">
    <div
      v-if="visible"
      ref="menuRef"
      class="ck-ctx-menu"
      :style="style"
      @mousedown.stop
      @contextmenu.prevent
      @click.stop
    >
      <template v-for="(it, i) in items" :key="it.key || 'sep-' + i">
        <div v-if="it.divider" class="ck-ctx-sep" />
        <button
          v-else
          type="button"
          class="ck-ctx-item"
          :class="{ danger: it.danger, disabled: it.disabled }"
          :disabled="it.disabled"
          @click="pick(it)"
        >
          <Icon v-if="it.icon" :name="it.icon" :size="13" class="ck-ctx-icon" />
          <span class="ck-ctx-label">{{ it.label }}</span>
        </button>
      </template>
    </div>
  </Teleport>
</template>

<script setup>
import { computed, onMounted, onUnmounted } from 'vue'
import Icon from '@ckfw/components/icon/Icon.vue'
import mq from '@ckfw/utils/mq.js'

defineOptions({ name: 'ContextMenu' })

const props = defineProps({
  visible: { type: Boolean, default: false },
  x: { type: Number, default: 0 },
  y: { type: Number, default: 0 },
  /**
   * [{ key, label, icon?, danger?, disabled?, divider?,
   *    topic?, payload? }]
   * topic 非空 = 点击只发 mq（业务动作不在组件里执行）；payload 可为函数（点击时求值）。
   * 无 topic = 兼容旧 `select` 事件（UI 本地菜单）。
   */
  items: { type: Array, default: () => [] },
})

const emit = defineEmits(['select', 'close'])

const MENU_W = 184
const ITEM_H = 30

const style = computed(() => {
  const h = Math.max(32, props.items.length * ITEM_H + 12)
  const left = Math.max(4, Math.min(props.x, window.innerWidth - MENU_W - 4))
  const top = Math.max(4, Math.min(props.y, window.innerHeight - h - 4))
  return { left: left + 'px', top: top + 'px', width: MENU_W + 'px' }
})

function pick(it) {
  if (!it || it.disabled || it.divider) return
  emit('close')
  if (it.topic) {
    // 业务动作统一经 MQ（菜单/快捷键/插件/LLM 工具共用同一主题）。
    const payload = typeof it.payload === 'function' ? it.payload(it) : it.payload
    mq.emit(it.topic, payload)
    return
  }
  emit('select', it.key)
}

function onDocMouseDown(e) {
  if (!props.visible) return
  const el = e.target
  if (el && el.closest && el.closest('.ck-ctx-menu')) return
  emit('close')
}

function onKey(e) {
  if (props.visible && e.key === 'Escape') emit('close')
}

onMounted(() => {
  document.addEventListener('mousedown', onDocMouseDown, true)
  document.addEventListener('keydown', onKey)
})
onUnmounted(() => {
  document.removeEventListener('mousedown', onDocMouseDown, true)
  document.removeEventListener('keydown', onKey)
})
</script>

<style scoped>
.ck-ctx-menu {
  position: fixed;
  z-index: 3200;
  padding: 4px;
  background: var(--bg-surface, var(--bg-primary));
  border: 1px solid var(--border);
  border-radius: 8px;
  box-shadow: 0 10px 28px rgba(20, 30, 50, 0.18);
  max-height: calc(100vh - 8px);
  overflow-y: auto;
  user-select: none;
}
.ck-ctx-item {
  display: flex;
  align-items: center;
  gap: 7px;
  width: 100%;
  height: 28px;
  padding: 0 9px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
  white-space: nowrap;
}
.ck-ctx-item:hover {
  background: var(--bg-hover);
}
.ck-ctx-item.danger {
  color: var(--danger, #e55);
}
.ck-ctx-item.danger:hover {
  background: color-mix(in srgb, var(--danger, #e55) 10%, transparent);
}
.ck-ctx-item.disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.ck-ctx-item.disabled:hover {
  background: transparent;
}
.ck-ctx-icon {
  flex: none;
  color: currentColor;
}
.ck-ctx-label {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}
.ck-ctx-sep {
  height: 1px;
  margin: 4px 6px;
  background: var(--border);
}
</style>
