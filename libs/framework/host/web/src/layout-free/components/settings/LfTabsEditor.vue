<template>
  <div class="tabs-editor">
    <div class="te-head">
      <b>{{ title }}</b>
      <span class="count">共 {{ model.length }} 个</span>
      <span class="grow" />
      <button class="lf-btn" :disabled="!hostNodeId" @click="add">＋ 添加</button>
    </div>

    <div v-if="!model.length" class="te-empty">{{ emptyText }}</div>

    <div v-for="(tab, i) in model" :key="i" class="te-item">
      <div class="te-row">
        <span class="idx">{{ i + 1 }}</span>
        <select :value="contentValue(tab)" @change="onView(i, $event)">
          <optgroup label="视图">
            <option
              v-for="v in optionsFor(i)"
              :key="v.key"
              :value="v.key"
              :disabled="v.disabled && v.key !== tab.viewKey"
            >
              {{ v.label }}{{ v.disabled && v.key !== tab.viewKey ? v.takenLabel : '' }}
            </option>
          </optgroup>
          <optgroup v-if="layoutOptions.length" label="子布局">
            <option v-for="l in layoutOptions" :key="l.id" :value="`layout:${l.id}`">
              {{ l.name }}（{{ l.id }}）
            </option>
          </optgroup>
        </select>
        <select
          v-if="!tab.layoutId && isMulti(tab.viewKey)"
          :value="tab.instanceKey ?? ''"
          title="多实例 view 需要配套 key"
          @change="onKey(i, $event)"
        >
          <option value="">不使用 key</option>
          <option v-for="k in keyList" :key="k.key" :value="k.key">
            {{ k.label }}（{{ k.key }} = {{ k.value }}）
          </option>
        </select>
        <span v-else class="single">{{ tab.layoutId ? '子布局' : '单例' }}</span>
        <input
          class="tid"
          type="text"
          :value="tab.tabId ?? ''"
          :title="tab.tabId ? `稳定标识 = tab:${tab.tabId}` : '可读页签 id（如 project-view）；留空保持默认身份'"
          placeholder="页签 id（如 project-view）"
          @input="onTabId(i, $event)"
        />
        <input type="text" :value="tab.label ?? ''" placeholder="标签文字（可选）" @input="onLabel(i, $event)" />
        <button class="mini" title="上移" :disabled="i === 0" @click="move(i, -1)">↑</button>
        <button
          class="mini"
          title="下移"
          :disabled="i === model.length - 1"
          @click="move(i, 1)"
        >
          ↓
        </button>
        <button class="mini danger" title="删除" @click="remove(i)">✕</button>
      </div>
      <div class="te-sub">
        <button class="te-cmd-toggle" :class="{ open: expanded.has(i) }" @click="toggle(i)">
          {{ expanded.has(i) ? '▾' : '▸' }} 页签命令（{{ (tab.commands ?? []).length }}）
        </button>
      </div>
      <div v-if="expanded.has(i)" class="te-cmd-body">
        <LfIconCommandsEditor
          :model="tab.commands ?? []"
          title="页签内命令图标"
          empty-text="尚无页签命令。"
          add-label="添加页签命令"
          :slot-prefix="`${slot?.prefix ?? hostNodeId}#${i}`"
          @change="(next) => onTabCommands(i, next)"
        />
      </div>
    </div>

    <!-- 标签栏常驻命令（区域级；抽屉也可传） -->
    <div v-if="showBarCommands" class="te-bar-cmds">
      <LfIconCommandsEditor
        :model="barCommands"
        title="标签栏常驻命令图标"
        empty-text="尚无常驻命令。"
        add-label="添加常驻命令"
        :slot-prefix="`${slot?.prefix ?? hostNodeId}#bar`"
        @change="(next) => emit('barCommandsChange', next)"
      />
    </div>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue'
import { getView } from '../../config/views'
import { useKeysStore } from '../../stores/keys'
import { useConfigStore } from '../../stores/config'
import LfIconCommandsEditor from './LfIconCommandsEditor.vue'

/**
 * 标签页编辑器（区域 与 抽屉 共用）。
 *
 * ⚠️ 交互是「父级持有数组」模式：本组件算出**改完之后的完整数组**，经 `@change` 交给父级落库。
 * G-89（2026-10-31）：不再额外发布 `lf-area-tabs-*` 主题 —— 同进程内父级回调即唯一写入口。
 */

const props = defineProps({
  /** 标签页配置数组 [{ viewKey, instanceKey, label }] */
  model: { type: Array, required: true },
  /** 宿主 view key（排除自身，避免嵌套） */
  hostKey: { type: String, default: '' },
  /** 该配置所属节点 id（区域场景；抽屉场景传 'drawer' 表示可编辑） */
  hostNodeId: { type: String, default: '' },
  /** 避免循环嵌套；抽屉 / 自由 tabs 内容允许任意 view */
  allowedAny: { type: Boolean, default: false },
  /**
   * 占用登记：slotKey 前缀 + 位置。
   * 形如 { prefix: 'area:leaf_x', label: '区域「文件」' } → 第 i 个标签页的 slot = `${prefix}#${i}`
   */
  slot: { type: Object, default: null },
  title: { type: String, default: '标签页配置' },
  emptyText: { type: String, default: '尚未配置内容。' },
  /** 标签栏常驻命令（区域级）；showBarCommands=false 时不渲染 */
  barCommands: { type: Array, default: () => [] },
  showBarCommands: { type: Boolean, default: false },
})

const emit = defineEmits(['change', 'barCommandsChange'])

const keys = useKeysStore()
const config = useConfigStore()

/** 展开「页签命令」编辑器的行（本地 UI 状态，不入配置） */
const expanded = ref(new Set())
function toggle(i) {
  const next = new Set(expanded.value)
  if (next.has(i)) next.delete(i)
  else next.add(i)
  expanded.value = next
}

const keyList = computed(() => keys.list)

/** 单例占用：每个标签页自己的 slot（自己不算占用） */
function slotKeyOf(index) {
  if (!props.slot?.prefix) return ''
  return `${props.slot.prefix}#${index}`
}

function optionsFor(index) {
  const exclude = props.allowedAny ? [] : [props.hostKey]
  return config.viewOptions(slotKeyOf(index), exclude)
}

function isMulti(viewKey) {
  return getView(viewKey)?.mode === 'multi'
}

/** 落库：把完整数组交给父级 —— 父级持有数组并负责写进 config / 运行时。 */
function commit(next) {
  emit('change', next)
}

function add() {
  const opts = optionsFor(props.model.length)
  const first = opts.find((v) => !v.disabled && v.mode === 'singleton') ?? opts.find((v) => !v.disabled)
  if (!first) return
  commit([
    ...props.model,
    { viewKey: first.key, instanceKey: first.mode === 'multi' ? keyList.value[0]?.key ?? null : null, label: '' },
  ])
}

/** 页签内容 = 子布局（layoutId 优先）或视图（viewKey）；viewKey 同时充当页签身份 */
function contentValue(tab) {
  return tab.layoutId ? `layout:${tab.layoutId}` : tab.viewKey
}

const layoutOptions = computed(() =>
  Object.entries(config.draft.layouts ?? {}).map(([id, entry]) => ({ id, name: entry?.name || id })),
)

function onView(i, e) {
  const raw = String(e.target.value || '')
  if (raw.startsWith('layout:')) {
    const layoutId = raw.slice(7)
    if (!layoutId) return
    emit(
      'change',
      props.model.map((t, idx) =>
        idx === i ? { ...t, layoutId, instanceKey: undefined } : t,
      ),
    )
    return
  }
  const viewKey = raw
  const def = getView(viewKey)
  emit(
    'change',
    props.model.map((t, idx) =>
      idx === i
        ? { ...t, layoutId: undefined, viewKey, instanceKey: def?.mode === 'multi' ? keyList.value[0]?.key ?? null : null }
        : t,
    ),
  )
}

function onKey(i, e) {
  const instanceKey = e.target.value || null
  emit('change', props.model.map((t, idx) => (idx === i ? { ...t, instanceKey } : t)))
}

function onLabel(i, e) {
  const label = e.target.value
  emit('change', props.model.map((t, idx) => (idx === i ? { ...t, label } : t)))
}

/** 可读页签 id（稳定身份 `tab:<id>`；留空回落 viewKey/layout 身份）。非法字符由保存校验拦截。 */
function onTabId(i, e) {
  const raw = String(e.target.value || '').trim()
  emit('change', props.model.map((t, idx) => (idx === i ? { ...t, tabId: raw || undefined } : t)))
}

/** 页签内命令（整组替换，父级落库） */
function onTabCommands(i, next) {
  emit('change', props.model.map((t, idx) => (idx === i ? { ...t, commands: next } : t)))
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
.tabs-editor {
  border: 1px solid var(--lf-border);
  border-radius: 8px;
  padding: 8px;
  background: #fbfcfe;
  margin-bottom: 10px;
}

.te-head {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 6px;
}

.te-head .count {
  font-size: 10px;
  color: var(--lf-text-weak);
}

.te-head .grow {
  flex: 1;
}

.te-empty {
  font-size: 11px;
  color: #9a6a00;
  background: #fff8e6;
  border: 1px solid #f0dca8;
  border-radius: 6px;
  padding: 6px 8px;
}

.te-item {
  border-top: 1px dashed var(--lf-border);
  padding: 4px 0;
}

.te-row {
  display: flex;
  align-items: center;
  gap: 5px;
  padding: 2px 0;
  flex-wrap: wrap;
}

.te-row .tid {
  flex: 0 0 140px;
}

.te-sub {
  padding: 2px 0 0 21px;
}

.te-cmd-toggle {
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  background: #fff;
  color: var(--lf-text-weak);
  font-size: 10px;
  padding: 2px 6px;
  cursor: pointer;
}

.te-cmd-toggle.open,
.te-cmd-toggle:hover {
  border-color: var(--lf-accent);
  color: var(--lf-accent);
}

.te-cmd-body {
  padding-left: 21px;
}

.te-bar-cmds {
  margin-top: 8px;
  padding-top: 6px;
  border-top: 1px solid var(--lf-border);
}

.te-row select,
.te-row input {
  height: 24px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  padding: 0 6px;
  background: #fff;
  min-width: 0;
}

.te-row select:nth-of-type(1) {
  flex: 1.5;
}

.te-row select:nth-of-type(2) {
  flex: 1.2;
}

.te-row input {
  flex: 1;
}

.idx {
  width: 16px;
  font-size: 10px;
  color: var(--lf-text-weak);
  text-align: right;
  flex: none;
}

.single {
  font-size: 10px;
  color: var(--lf-text-weak);
  border: 1px dashed var(--lf-border-strong);
  border-radius: 5px;
  padding: 3px 8px;
  flex: 0 0 auto;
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
