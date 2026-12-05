<template>
  <!--
    扩展区内容视图（v10）：知识 / 技能 / 工具 / 命令 / 智能体 各一个独立视图，
    由布局的 `extension-layout` 子布局承载（左侧竖排、仅图标）。

    纵向契约（用户口径）：
      · 顶部 scope（级别）下拉**固定**，不随目录滚动；
      · 下方目录是本视图唯一滚动区（单层滚动）。
  -->
  <div class="ext-asset">
    <div class="ext-asset-head">
      <Popover placement="bottom-start" :width="150">
        <template #reference>
          <button type="button" class="ext-scope" :title="t('fileTree.scope_label')">
            <span class="ext-scope-k">{{ t('fileTree.scope_label') }}</span>
            <span class="ext-scope-v">
              {{ t('fileTree.kb_level_' + level) }}
              <Icon name="chevron-down" :size="11" />
            </span>
          </button>
        </template>
        <div
          v-for="lv in LEVELS"
          :key="lv.kind"
          class="ext-level-item"
          :class="{ active: level === lv.kind }"
          v-mq:[EventNames.kbLevelSelect].click="{ kind: lv.kind }"
        >
          {{ t(lv.label) }}
        </div>
      </Popover>
    </div>
    <div class="ext-asset-body">
      <KnowledgeTree
        :key="assetKind + '-' + level"
        ref="treeRef"
        :scope="assetKind"
        :kinds="[assetKind]"
        :level="level"
        :title-key="labelKey"
        :empty-key="emptyKey"
      />
    </div>
  </div>
</template>

<script setup>
import { onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@ckfw/components/icon/Icon.vue'
import KnowledgeTree from '../filetree/KnowledgeTree.vue'
import { Popover } from '@ckfw/components/ui/index.js'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../../events/event-names'

/**
 * 五个扩展内容视图共用的实现。每个具体视图只声明 `assetKind / labelKey / emptyKey`，
 * 级别（scope）状态由本视图自己持有（每个扩展内容各自一份）。
 *
 * MQ：级别选择沿用既有 `kb-level-select {kind}`（零新增主题）；同一时刻只有一个
 * 扩展内容可见，事件到达时更新本视图即可。
 */
const props = defineProps({
  /** KnowledgeTree 的 types 范围（resource / skill / tool / prompt / agent） */
  assetKind: { type: String, required: true },
  /** 标题 i18n key（fileTree.ext_tab_*） */
  labelKey: { type: String, required: true },
  /** 空态 i18n key */
  emptyKey: { type: String, default: 'fileTree.kb_empty' },
})

const { t } = useI18n()

const LEVELS = [
  { kind: 'app', label: 'fileTree.kb_level_app' },
  { kind: 'user', label: 'fileTree.kb_level_user' },
  { kind: 'project', label: 'fileTree.kb_level_project' },
  { kind: 'prjusr', label: 'fileTree.kb_level_prjusr' },
]

const level = ref('app')
const treeRef = ref(null)
const _unsubs = []

function setLevel(kind) {
  if (LEVELS.some((lv) => lv.kind === kind)) level.value = kind
}

onMounted(() => {
  _unsubs.push(
    mq.on(EventNames.kbLevelSelect, ({ kind } = {}) => {
      if (kind) setLevel(kind)
    }),
  )
})

onUnmounted(() => {
  for (const fn of _unsubs) fn()
  _unsubs.length = 0
})

defineExpose({
  reload: () => treeRef.value?.reload(),
  get level() {
    return level.value
  },
})
</script>

<style scoped>
.ext-asset {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  min-width: 0;
  background: var(--bg-primary);
}

/* scope 头部固定（不参与目录滚动） */
.ext-asset-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-bottom: 1px solid var(--border);
  background: var(--bg-tertiary);
}

.ext-scope {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 8px;
  border: 1px solid var(--border);
  border-radius: 4px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
}

.ext-scope:hover {
  color: var(--accent);
  border-color: var(--accent);
}

.ext-scope-k {
  font-size: 10px;
  color: var(--text-muted, var(--text-secondary));
}

.ext-scope-v {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  font-size: 12px;
  color: var(--text-primary);
  white-space: nowrap;
}

/* 目录：唯一滚动区（单层滚动） */
.ext-asset-body {
  flex: 1;
  min-height: 0;
  min-width: 0;
  overflow: hidden;
}

.ext-asset-body > * {
  height: 100%;
  min-height: 0;
}

.ext-level-item {
  padding: 6px 12px;
  border-radius: 4px;
  font-size: 13px;
  color: var(--text-primary);
  cursor: pointer;
  white-space: nowrap;
}

.ext-level-item:hover {
  background: var(--bg-hover, #f0f0f0);
}

.ext-level-item.active {
  color: var(--accent);
  font-weight: 600;
}
</style>