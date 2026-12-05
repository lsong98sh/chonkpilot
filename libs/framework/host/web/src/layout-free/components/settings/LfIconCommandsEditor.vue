<template>
  <div class="icmds">
    <div class="ic-head">
      <b>{{ title }}</b>
      <span class="count">共 {{ model.length }} 个</span>
      <span class="grow" />
      <button class="mini add" :disabled="disabled" @click="add">＋ {{ addLabel }}</button>
    </div>
    <div v-if="!model.length" class="ic-empty">{{ emptyText }}</div>

    <div v-for="(c, i) in model" :key="c.id || i" class="ic-item">
      <div class="ic-row">
        <input
          class="ic-icon"
          type="text"
          :value="c.icon ?? ''"
          placeholder="图标名（如 play / refresh）"
          @input="patch(i, { icon: $event.target.value })"
        />
        <input
          class="ic-title"
          type="text"
          :value="c.title ?? ''"
          placeholder="悬停提示（可选）"
          @input="patch(i, { title: $event.target.value })"
        />
        <label class="ic-visible">
          <input
            type="checkbox"
            :checked="c.visible !== false"
            @change="patch(i, { visible: $event.target.checked })"
          />
          显示
        </label>
        <button class="mini" title="上移" :disabled="i === 0" @click="move(i, -1)">↑</button>
        <button class="mini" title="下移" :disabled="i === model.length - 1" @click="move(i, 1)">↓</button>
        <button class="mini danger" title="删除" @click="remove(i)">✕</button>
      </div>
      <LfCommandEditor
        :model="c.command ?? null"
        :slot-key="`${slotPrefix}#cmd#${c.id || i}`"
        @change="(cmd) => patch(i, { command: cmd })"
      />
    </div>
  </div>
</template>

<script setup>
/**
 * 图标命令列表编辑器（2026-11-30）。
 *
 * 复用于两处：页签自身命令（tab.commands）与标签栏常驻命令（leaf.tabBarCommands）。
 * 每条 = { id, icon, title, visible, command }；命令体复用 `LfCommandEditor`
 * （`publish-mq` 的载荷模板提示也在那里）。
 *
 * 交互与其它编辑器一致：本组件算出完整数组，经 `@change` 交给父级落库（父级唯一写入口）。
 */
import LfCommandEditor from './LfCommandEditor.vue'

const props = defineProps({
  /** [{ id, icon, title, visible, command }] */
  model: { type: Array, required: true },
  title: { type: String, default: '图标命令' },
  emptyText: { type: String, default: '尚无命令。' },
  addLabel: { type: String, default: '添加命令' },
  /** 命令编辑器里单例占用登记的前缀 */
  slotPrefix: { type: String, default: '' },
  disabled: { type: Boolean, default: false },
})

const emit = defineEmits(['change'])

function commit(next) {
  emit('change', next)
}

function newId() {
  return `cmd_${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`
}

function add() {
  if (props.disabled) return
  commit([...props.model, { id: newId(), icon: 'play', title: '', visible: true, command: null }])
}

function patch(i, part) {
  commit(props.model.map((c, idx) => (idx === i ? { ...c, ...part } : c)))
}

function move(i, delta) {
  const next = [...props.model]
  const target = i + delta
  if (target < 0 || target >= next.length) return
  const [item] = next.splice(i, 1)
  next.splice(target, 0, item)
  commit(next)
}

function remove(i) {
  const next = [...props.model]
  next.splice(i, 1)
  commit(next)
}
</script>

<style scoped>
.icmds {
  border: 1px solid var(--lf-border);
  border-radius: 6px;
  padding: 6px;
  background: #fff;
  margin-top: 4px;
}

.ic-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 4px;
  font-size: 11px;
}

.ic-head .count {
  font-size: 10px;
  color: var(--lf-text-weak);
}

.ic-head .grow {
  flex: 1;
}

.ic-empty {
  font-size: 10px;
  color: var(--lf-text-weak);
  padding: 3px 0;
}

.ic-item {
  border-top: 1px dashed var(--lf-border);
  padding-top: 5px;
  margin-top: 5px;
}

.ic-row {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
}

.ic-row input[type='text'] {
  height: 22px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  padding: 0 5px;
  min-width: 0;
}

.ic-icon {
  width: 120px;
  flex: none;
}

.ic-title {
  flex: 1;
  min-width: 110px;
}

.ic-visible {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  font-size: 10px;
  color: var(--lf-text-weak);
  flex: none;
}

.mini {
  width: 22px;
  height: 22px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  background: #fff;
  color: var(--lf-text-weak);
  flex: none;
  line-height: 1;
  cursor: pointer;
}

.mini.add {
  width: auto;
  padding: 0 8px;
}

.mini:hover:not(:disabled) {
  border-color: var(--lf-accent);
  color: var(--lf-accent);
}

.mini:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}

.mini.danger:hover {
  border-color: #d33;
  color: #d33;
}
</style>