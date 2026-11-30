<template>
  <!-- 容器节点：外面可以再套一圈「容器自己的自定义工具栏」（上下左右）+ 容器背景色 -->
  <div
    v-if="node.type === 'split'"
    class="node-split"
    :class="{ vertical: toolbarVertical }"
    :data-node-id="node.id"
    :data-layout-id="node.layoutId || undefined"
    :style="node.background ? { background: node.background } : {}"
  >
    <LfBarStrip
      v-if="toolbarItems.length && toolbarPos === 'top'"
      :items="toolbarItems"
      position="top"
      :name="`node-${node.id}`"
      :background="toolbarDef?.background ?? ''"
      :zone-background="toolbarDef?.zoneBackground ?? {}"
      :default-side-width="120"
        :size="toolbarDef?.size"
    />
    <LfBarStrip
      v-if="toolbarItems.length && toolbarPos === 'left'"
      :items="toolbarItems"
      position="left"
      :name="`node-${node.id}`"
      :background="toolbarDef?.background ?? ''"
      :zone-background="toolbarDef?.zoneBackground ?? {}"
      :default-side-width="100"
        :size="toolbarDef?.size"
    />
    <div class="node-split-body">
      <!-- 容器内容 = 子布局：递归渲染子布局根（自带 children 被引用覆盖，不再渲染） -->
      <LfLayoutNodeRenderer
        v-if="node.layoutId && subRoot"
        :node="subRoot"
        :depth="depth + 1"
        :design="design"
        :selected-id="selectedId"
        :layout-chain="subChain"
      />
      <div v-else-if="node.layoutId" class="node-ref-missing">
        {{ refMissingText }}
      </div>
      <LfLayoutSplit
        v-else
        :node="node"
        :depth="depth"
        :design="design"
        :selected-id="selectedId"
        :layout-chain="layoutChain"
      />
    </div>
    <LfBarStrip
      v-if="toolbarItems.length && toolbarPos === 'right'"
      :items="toolbarItems"
      position="right"
      :name="`node-${node.id}`"
      :background="toolbarDef?.background ?? ''"
      :zone-background="toolbarDef?.zoneBackground ?? {}"
      :default-side-width="100"
        :size="toolbarDef?.size"
    />
    <LfBarStrip
      v-if="toolbarItems.length && toolbarPos === 'bottom'"
      :items="toolbarItems"
      position="bottom"
      :name="`node-${node.id}`"
      :background="toolbarDef?.background ?? ''"
      :zone-background="toolbarDef?.zoneBackground ?? {}"
      :default-side-width="120"
        :size="toolbarDef?.size"
    />
  </div>

  <LfLayoutLeaf
    v-else
    :node="node"
    :depth="depth"
    :design="design"
    :selected-id="selectedId"
    :layout-chain="layoutChain"
  />
</template>

<script setup>
import { computed } from 'vue'
import LfLayoutSplit from './LfLayoutSplit.vue'
import LfLayoutLeaf from './LfLayoutLeaf.vue'
import LfBarStrip from '../../components/bar/LfBarStrip.vue'
import { useConfigStore } from '../../stores/config'
import { useLayoutRefRoot } from '../../composables/layout-ref'
import { tr } from '../../deps.js'

const props = defineProps({
  /** 布局节点：容器(split) 或 区域(leaf) */
  node: { type: Object, required: true },
  depth: { type: Number, default: 0 },
  /** 设计态（编辑器预览） */
  design: { type: Boolean, default: false },
  /** 设计态下选中的节点 id */
  selectedId: { type: String, default: '' },
  /** 已进入的 layoutId 链（防环；正常文档由校验保证无环） */
  layoutChain: { type: Array, default: () => [] },
})

const config = useConfigStore()
const resolveRoot = useLayoutRefRoot(props.design)

/* ── 容器（父容器）也可以挂自定义工具栏 ── */
const toolbarDef = computed(() => {
  const id = props.node.toolbar?.toolbarId
  return id ? config.toolbarById(id) : null
})
const toolbarItems = computed(() => toolbarDef.value?.items ?? [])
const toolbarPos = computed(() => {
  const p = props.node.toolbar?.position
  return ['top', 'bottom', 'left', 'right'].includes(p) ? p : 'top'
})
const toolbarVertical = computed(
  () => toolbarItems.value.length > 0 && (toolbarPos.value === 'left' || toolbarPos.value === 'right'),
)

/* ── 容器内容 = 子布局（layoutId）── */
const subChain = computed(() => [...props.layoutChain, props.node.layoutId])
const subRoot = computed(() => {
  if (!props.node.layoutId) return null
  // 环 / 超深：不再进入（渲染占位提示，避免无限递归）
  if (props.layoutChain.includes(props.node.layoutId)) return null
  if (props.layoutChain.length >= 32) return null
  return resolveRoot(props.node.layoutId)
})
const refMissingText = computed(() =>
  tr('container.layoutRefMissing', { layoutId: props.node.layoutId }),
)
</script>

<style scoped>
.node-split {
  display: flex;
  flex-direction: column;
  width: 100%;
  height: 100%;
  min-width: 0;
  min-height: 0;
}

.node-split.vertical {
  flex-direction: row;
}

.node-split-body {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
}

.node-split-body > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

.node-ref-missing {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 12px;
  text-align: center;
  color: var(--lf-text-weak);
  font-size: 12px;
}
</style>