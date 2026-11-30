<template>
  <!-- 会话条目（工作区会话行 + 「会话」列表共用）：
       左侧 = 状态标识；中间 = 标题 / #id；右侧 = hover 动作（可选）+ 置顶 pin；归档项整体灰色。
       右键菜单由父级承载（本组件只抛 contextmenu），双击不触发重命名（右键菜单负责）。
       hover 卡片（title / 最近活跃 / 状态 / 活动任务数）用 fixed 定位挂到 body，避免被
       左侧栏滚动容器裁剪（禁止双滚动/裁剪吞卡片）。 -->
  <div
    ref="itemEl"
    class="session-item"
    :class="{ active, archived, pinned, editing }"
    :data-session-id="sessionId"
    :data-archived="archived ? 'true' : 'false'"
    :title="fullTitle"
    @click="$emit('click', $event)"
    @contextmenu.prevent.stop="$emit('contextmenu', $event)"
    @mouseenter="onEnter"
    @mouseleave="onLeave"
  >
    <span class="si-status" :class="'is-' + (status || 'none')" :title="statusTitle">
      <Icon v-if="status === 'ask'" name="mouse-pointer-click" :size="13" color="var(--warning, #e6a23c)" />
      <Icon v-else-if="status === 'running'" name="loading" :size="13" color="var(--accent)" />
      <Icon v-else-if="status === 'task'" name="timer" :size="13" color="var(--accent)" />
      <Icon v-else-if="status === 'error'" name="circle-close-filled" :size="13" color="var(--danger, #e55)" />
      <span v-else-if="status === 'idle'" class="si-idle-dot" />
    </span>

    <slot name="lead" />

    <span class="si-main">
      <span class="si-title-row">
        <input
          v-if="editing"
          ref="inputRef"
          class="si-input"
          :value="editingValue"
          :maxlength="maxTitle"
          @input="$emit('update:editingValue', $event.target.value)"
          @keyup.enter="$emit('rename-commit')"
          @keyup.escape="$emit('rename-cancel')"
          @blur="$emit('rename-commit')"
          @click.stop
          @mousedown.stop
        />
        <span v-else class="si-title ws-label">{{ displayTitle }}</span>
        <Icon v-if="archived" name="archive" :size="12" class="si-archived-icon" :title="$t('fileTree.session_archived')" />
        <Icon v-if="pinned" name="pin" :size="11" class="si-pin" :title="$t('fileTree.session_pinned')" />
      </span>
      <span class="si-meta">
        <span class="si-id" :title="sessionId">#{{ shortId }}</span>
      </span>
    </span>

    <!-- hover 动作（项目/会话行可选注入；点击不触发选中） -->
    <span v-if="actions.length" class="si-actions">
      <button
        v-for="a in actions"
        :key="a.key"
        type="button"
        class="si-action"
        :title="a.title"
        :data-action="a.key"
        @click.stop="$emit('action', a.key, $event)"
        @contextmenu.stop.prevent
        @mousedown.stop
      >
        <Icon :name="a.icon" :size="13" />
      </button>
    </span>

    <!-- hover 卡片：单根组件内声明 Teleport（否则多根节点会丢失父级 class/style 继承） -->
    <Teleport to="body">
    <div v-if="cardVisible" class="si-card" :style="cardStyle" role="tooltip">
      <div class="si-card-title">{{ fullTitle }}</div>
      <div class="si-card-row">
        <span class="si-card-k">{{ $t('fileTree.session_hover_last_active') }}</span>
        <span class="si-card-v">{{ lastActiveText }}</span>
      </div>
      <div class="si-card-row">
        <span class="si-card-k">{{ $t('fileTree.session_hover_status') }}</span>
        <span class="si-card-v">{{ statusTitle || $t('fileTree.session_hover_none') }}</span>
      </div>
      <div class="si-card-row">
        <span class="si-card-k">{{ $t('fileTree.session_hover_tasks') }}</span>
        <span class="si-card-v">{{ $t('fileTree.session_hover_tasks_value', { n: taskCount }) }}</span>
      </div>
      </div>
    </Teleport>
  </div>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, onUpdated, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@ckfw/components/icon/Icon.vue'
import { sessionActivityKey } from '../../utils/sessionOrder'

defineOptions({ name: 'SessionItem' })

const props = defineProps({
  session: { type: Object, default: () => ({}) },
  /** ask | running | task | error | idle | ''（来自 sessionStatus store） */
  status: { type: String, default: '' },
  active: { type: Boolean, default: false },
  archived: { type: Boolean, default: false },
  pinned: { type: Boolean, default: false },
  editing: { type: Boolean, default: false },
  editingValue: { type: String, default: '' },
  maxTitle: { type: Number, default: 128 },
  /** 活动任务数（hover 卡片；由父级从 sessionStatus store 取）。 */
  taskCount: { type: Number, default: 0 },
  /** hover 动作按钮：[{key, icon, title}]（空 = 不显示，保持旧外观）。 */
  actions: { type: Array, default: () => [] },
})

defineEmits(['click', 'contextmenu', 'action', 'update:editingValue', 'rename-commit', 'rename-cancel'])

const { t } = useI18n()
const inputRef = ref(null)

const sessionId = computed(() =>
  String((props.session && (props.session.session_id || props.session.id)) || ''),
)
const shortId = computed(() => sessionId.value.slice(0, 8))
const displayTitle = computed(
  () => (props.session && props.session.title) || shortId.value || t('chat.untitled'),
)
const fullTitle = computed(() => displayTitle.value)

const STATUS_TITLE = {
  ask: 'fileTree.session_status_ask',
  running: 'fileTree.session_status_running',
  task: 'fileTree.session_status_task',
  error: 'fileTree.session_status_error',
  idle: 'fileTree.session_status_idle',
}
const statusTitle = computed(() => (props.status ? t(STATUS_TITLE[props.status] || '') : ''))

// ── hover 卡片 ────────────────────────────────────────────────
const CARD_DELAY_MS = 260
const cardVisible = ref(false)
const cardPos = ref({ left: 0, top: 0 })
let cardTimer = null
let hideOnScroll = null

const lastActiveText = computed(() => {
  const iso = sessionActivityKey(props.session)
  if (!iso) return t('fileTree.session_hover_none')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const pad = (n) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ` +
    `${pad(d.getHours())}:${pad(d.getMinutes())}`
})

const cardStyle = computed(() => ({
  left: cardPos.value.left + 'px',
  top: cardPos.value.top + 'px',
}))

function placeCard(el) {
  const rect = el.getBoundingClientRect()
  const width = 248
  const height = 108
  let left = rect.right + 8
  if (left + width > window.innerWidth - 8) left = Math.max(8, rect.left - width - 8)
  let top = rect.top
  if (top + height > window.innerHeight - 8) top = Math.max(8, window.innerHeight - height - 8)
  cardPos.value = { left, top }
}

function showCard() {
  const el = itemEl.value
  if (!el || props.editing) return
  placeCard(el)
  cardVisible.value = true
  if (!hideOnScroll) {
    hideOnScroll = () => hideCard()
    window.addEventListener('scroll', hideOnScroll, true)
    window.addEventListener('resize', hideOnScroll)
  }
}

function hideCard() {
  cardVisible.value = false
  if (hideOnScroll) {
    window.removeEventListener('scroll', hideOnScroll, true)
    window.removeEventListener('resize', hideOnScroll)
    hideOnScroll = null
  }
}

const itemEl = ref(null)

function onEnter() {
  if (cardTimer) clearTimeout(cardTimer)
  cardTimer = setTimeout(showCard, CARD_DELAY_MS)
}

function onLeave() {
  if (cardTimer) {
    clearTimeout(cardTimer)
    cardTimer = null
  }
  hideCard()
}

watch(() => props.session, () => hideCard())

onBeforeUnmount(() => {
  if (cardTimer) clearTimeout(cardTimer)
  hideCard()
})

function focusInput() {
  if (!props.editing) return
  const el = inputRef.value
  if (!el || document.activeElement === el) return
  el.focus()
  el.select?.()
}

onMounted(() => nextTick(focusInput))
onUpdated(() => nextTick(focusInput))
</script>

<style scoped>
.session-item {
  display: flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  padding: 3px 8px;
  cursor: pointer;
  color: var(--text-secondary);
  user-select: none;
}
.session-item:hover {
  background: var(--bg-hover);
}
.session-item.active {
  color: var(--accent);
  background: var(--bg-active, var(--bg-hover));
}
.session-item.archived {
  color: var(--text-muted, var(--text-secondary));
  opacity: 0.62;
}
.session-item.pinned .si-title {
  font-weight: 600;
}

.si-status {
  flex: none;
  width: 14px;
  height: 14px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}
.si-idle-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--accent);
}

.si-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.si-title-row {
  display: flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
}
.si-title {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
}
.si-archived-icon,
.si-pin {
  flex: none;
  color: var(--text-muted, var(--text-secondary));
}
.si-pin {
  color: var(--accent);
}
.si-meta {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  font-size: 10px;
  color: var(--text-muted, var(--text-secondary));
}
.si-id {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.si-actions {
  flex: none;
  display: none;
  align-items: center;
  gap: 1px;
}
.session-item:hover .si-actions,
.session-item:focus-within .si-actions {
  display: inline-flex;
}
.si-action {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  padding: 0;
  border: none;
  border-radius: 3px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
}
.si-action:hover {
  background: var(--bg-active, var(--bg-hover));
  color: var(--text-primary);
}
.si-card {
  position: fixed;
  z-index: 4000;
  width: 248px;
  padding: 8px 10px;
  border-radius: 6px;
  border: 1px solid var(--border-color, rgba(127, 127, 127, 0.28));
  background: var(--bg-primary);
  color: var(--text-primary);
  box-shadow: 0 6px 20px rgba(0, 0, 0, 0.18);
  font-size: 12px;
  line-height: 1.5;
  pointer-events: none;
}
.si-card-title {
  font-weight: 600;
  margin-bottom: 4px;
  white-space: normal;
  word-break: break-word;
}
.si-card-row {
  display: flex;
  gap: 8px;
}
.si-card-k {
  flex: none;
  color: var(--text-muted, var(--text-secondary));
}
.si-card-v {
  flex: 1;
  min-width: 0;
  word-break: break-word;
}
.si-input {
  flex: 1;
  min-width: 0;
  height: 20px;
  padding: 0 4px;
  font: inherit;
  font-size: 12px;
  color: var(--text-primary);
  background: var(--bg-primary);
  border: 1px solid var(--accent);
  border-radius: 3px;
  outline: none;
}
</style>
