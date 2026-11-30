<template>
  <div class="layout-editor">
    <!-- 左：布局区的树 -->
    <aside class="le-left">
      <div class="pane-head">
        <span class="ico"><LfIcon name="list-tree" :size="13" /></span>
        <b>布局区</b>
        <span class="grow" />
        <button class="lf-btn ghost tiny" title="全部展开" @click="edit.expandAll()">
          ⤢
        </button>
      </div>

      <!-- 布局段：主布局 + 子布局库（命名布局可被容器 / 页签 / 抽屉引用） -->
      <div class="le-lib">
        <select :value="edit.layoutId" @change="pickLayout($event.target.value)">
          <option value="">{{ mainId }}（主布局）</option>
          <option v-for="l in subLayouts" :key="l.id" :value="l.id">
            {{ l.name }}（{{ l.id }}）
          </option>
        </select>
        <button class="lf-btn ghost tiny" title="新建子布局" @click="createLayout">＋</button>
        <button class="lf-btn ghost tiny" title="复制当前布局" @click="copyLayout">⧉</button>
        <button
          class="lf-btn ghost tiny danger"
          title="删除当前子布局"
          :disabled="!edit.layoutId"
          @click="removeLayout"
        >
          ✕
        </button>
      </div>
      <div class="le-lib-fields">
        <label v-if="edit.layoutId">
          <span>名称</span>
          <input type="text" :value="editLayoutEntry?.name ?? ''" @change="onRenameName" />
        </label>
        <label>
          <span>{{ edit.layoutId ? 'id' : '主布局 id' }}</span>
          <input type="text" :value="edit.layoutId || mainId" spellcheck="false" @change="onRenameId" />
        </label>
        <span v-if="usageCount" class="le-usage">被引用 {{ usageCount }} 处</span>
      </div>

      <div class="pane-body" @click="selectNode('')" @contextmenu="onRootContext">
        <LfLayoutTree :node="editRoot" :depth="0" />
      </div>
      <div class="pane-foot">
        <button
          class="lf-btn"
          @click="splitNode(targetNodeId, 'row')"
        >
          ▥ 左右分割
        </button>
        <button
          class="lf-btn"
          @click="splitNode(targetNodeId, 'column')"
        >
          ▤ 上下分割
        </button>
      </div>
    </aside>

    <div class="le-right">
      <!-- 右上：布局效果（设计态：只读 view + 显示区域标题 + 可点选） -->
      <section class="le-preview">
        <div class="pane-head">
          <span class="ico"><LfIcon name="eye" :size="13" /></span>
          <b>布局效果</b>
          <span class="hint">点击选中区域 · 右键分割 · view 为只读设计态</span>
          <span class="grow" />
          <span class="lf-tag">选中：{{ edit.selectedNodeId || '无' }}</span>
          <span class="lf-tag">{{ leafCount }} 个区域</span>
        </div>
        <div class="preview-body" @contextmenu="onRootContext">
          <LfFreeLayoutContainer
            :layout="editRoot"
            preview
            :selected-id="edit.selectedNodeId"
          />
        </div>
      </section>

      <!-- 右下：区域设置区 -->
      <section class="le-settings">
        <LfAreaSettings />
      </section>
    </div>
  </div>
</template>

<script setup>
import { computed } from 'vue'
import LfLayoutTree from './LfLayoutTree.vue'
import LfAreaSettings from './LfAreaSettings.vue'
import LfFreeLayoutContainer from '../../components/layout/LfFreeLayoutContainer.vue'
import { useConfigStore } from '../../stores/config'
import { useEditStore } from '../../stores/edit'
import { collectDocLeaves } from '../../utils/layout'
import {
  selectNode,
  splitNode,
  addLayout,
  duplicateLayout,
  deleteLayout,
  renameLayoutId,
  setLayoutName,
} from '../../stores/actions'

const config = useConfigStore()
const edit = useEditStore()

const leafCount = computed(() => collectDocLeaves(config.draft).length)

/* ── 布局段：主布局 / 子布局 ── */
const mainId = computed(() => config.draft.mainLayoutId)
const subLayouts = computed(() =>
  Object.entries(config.draft.layouts ?? {}).map(([id, entry]) => ({ id, name: entry?.name || id })),
)
const editLayoutEntry = computed(() =>
  edit.layoutId ? config.draft.layouts?.[edit.layoutId] ?? null : null,
)
/** 当前编辑的布局根：'' → 主布局；否则取子布局根（删除后回落主布局） */
const editRoot = computed(() => {
  if (!edit.layoutId) return config.draft.layout
  return config.draft.layouts?.[edit.layoutId]?.root ?? config.draft.layout
})
const usageCount = computed(() => (edit.layoutId ? config.layoutUsage.get(edit.layoutId) ?? 0 : 0))
const targetNodeId = computed(() => edit.selectedNodeId || editRoot.value.id)

function pickLayout(id) {
  edit.selectLayout(id || '')
}

function createLayout() {
  const lid = addLayout('新布局')
  if (lid) edit.selectLayout(lid)
}

function copyLayout() {
  if (!edit.layoutId) return
  const base = `${edit.layoutId}-copy`
  let next = base
  let n = 2
  while (config.draft.layouts?.[next] || next === mainId.value) next = `${base}${n++}`
  const lid = duplicateLayout(edit.layoutId, next)
  if (lid) edit.selectLayout(lid)
}

function removeLayout() {
  if (!edit.layoutId) return
  if (deleteLayout(edit.layoutId)) edit.selectLayout('')
}

function onRenameName(e) {
  if (!edit.layoutId) return
  setLayoutName(edit.layoutId, e.target.value)
}

/** 改 id（主布局也可改）：失败时把输入框恢复成旧值（校验信息在编辑器顶部） */
function onRenameId(e) {
  const oldId = edit.layoutId || mainId.value
  const next = String(e.target.value || '').trim()
  if (!next || next === oldId) {
    e.target.value = oldId
    return
  }
  if (renameLayoutId(oldId, next)) {
    if (edit.layoutId) edit.layoutId = next
  } else {
    e.target.value = oldId
  }
}

function onRootContext(event) {
  // 落在区域/容器上的右键由子组件处理并 stopPropagation；这里只处理空白处 → 针对根节点
  event.preventDefault()
  edit.openContextMenu(editRoot.value.id, event.clientX, event.clientY)
}
</script>

<style scoped>
.layout-editor {
  display: flex;
  height: 100%;
  min-height: 0;
  background: var(--lf-bg);
}

.le-left {
  width: 280px;
  flex: none;
  display: flex;
  flex-direction: column;
  min-height: 0;
  background: var(--lf-panel);
  border-right: 1px solid var(--lf-border);
}

.le-right {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  min-height: 0;
  gap: 6px;
  padding: 6px;
}

.le-preview {
  flex: 1.15;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--lf-panel);
  border: 1px solid var(--lf-border);
  border-radius: 8px;
  overflow: hidden;
}

.le-settings {
  flex: 1;
  min-height: 0;
  background: var(--lf-panel);
  border: 1px solid var(--lf-border);
  border-radius: 8px;
  overflow: hidden;
}

.pane-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 8px;
  border-bottom: 1px solid var(--lf-border);
  background: var(--lf-bar);
  font-size: 11px;
}

.pane-head .grow {
  flex: 1;
}

.pane-head .hint {
  font-size: 10px;
  color: var(--lf-text-weak);
  margin-left: 6px;
}

.le-lib {
  flex: none;
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 6px;
  border-bottom: 1px solid var(--lf-border);
}

.le-lib select {
  flex: 1;
  min-width: 0;
}

.le-lib-fields {
  flex: none;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding: 0 6px 6px;
  border-bottom: 1px solid var(--lf-border);
  font-size: 11px;
}

.le-lib-fields label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex: 1 1 120px;
  min-width: 0;
}

.le-lib-fields input {
  flex: 1;
  min-width: 0;
}

.le-lib-fields .le-usage {
  color: var(--lf-accent);
}

.pane-body {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 4px;
}

.pane-foot {
  flex: none;
  display: flex;
  gap: 6px;
  padding: 6px;
  border-top: 1px solid var(--lf-border);
  background: var(--lf-bar);
}

.preview-body {
  flex: 1;
  min-height: 0;
  padding: 8px;
  background: var(--lf-bg);
  display: flex;
}

.preview-body > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

.tiny {
  height: 20px;
  padding: 0 6px;
}
</style>
