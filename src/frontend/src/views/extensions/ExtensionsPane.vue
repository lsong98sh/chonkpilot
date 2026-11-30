<template>
  <!-- 「扩展」页（P3，2026-10-01）：filetree 区分段「扩展」的落地视图。
       顶部 = 5 个子 tab（知识 resources / 技能 skills / 工具 tools / 命令 prompts / 智能体 agents）；
       右侧 = 【级别】选择（popup 下拉，替代原 KnowledgeTree 内联级别按钮组）。
       内部按子 tab 渲染 KnowledgeTree（复用，kinds 过滤）；**级别状态由本页统一持有并下发给子树**
       （KnowledgeTree 仅经 props.level 读取，不再自持级别）。
       MQ 零新增：子 tab 复用 filetree-mode-select（payload 增可选 ext 字段），
       级别复用 kb-level-select（payload {kind}）。 -->
  <div class="extensions-pane">
    <!-- 左侧竖排图标栏（2026-11-29）：顶部 = 作用域（级别）+ 下拉三角；下方 = 5 个页签图标。
         作用域仍复用既有 kb-level-select；页签仍复用 filetree-mode-select{ext}（零新增主题）。 -->
    <div class="ext-rail">
      <Popover placement="bottom-start" :width="132">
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
        >{{ t(lv.label) }}</div>
      </Popover>
      <div class="ext-tabs-v">
        <button
          v-for="tab in SUBTABS"
          :key="tab.key"
          type="button"
          class="ext-tab"
          :class="{ active: subTab === tab.key }"
          :title="t(tab.label)"
          :data-ext-tab="tab.key"
          v-mq:[EventNames.filetreeModeSelect].click="{ mode: 'extensions', ext: tab.key }"
          @click="setSubTab(tab.key)"
        >
          <Icon :name="tab.icon" :size="17" />
          <span class="ext-tab-label">{{ t(tab.label) }}</span>
        </button>
      </div>
    </div>
    <div class="ext-body">
      <KnowledgeTree
        :key="subTab + '-' + level"
        ref="treeRef"
        :scope="subTab"
        :kinds="activeTab.kinds"
        :level="level"
        :title-key="activeTab.label"
        :empty-key="activeTab.empty"
      />
    </div>
  </div>
</template>

<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@ckfw/components/icon/Icon.vue'
import KnowledgeTree from '../filetree/KnowledgeTree.vue'
import { Popover } from '@ckfw/components/ui/index.js'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../../events/event-names'

defineOptions({ name: 'ExtensionsPane' })

const { t } = useI18n()

// 5 子 tab：知识(resources) / 技能(skills) / 工具(tools) / 命令(prompts) / 智能体(agents)
// kinds = 该子 tab 的类型范围（交 KnowledgeTree 过滤）；label = 标题/子 tab 文案；empty = 空态文案。
const SUBTABS = [
  { key: 'resource', label: 'fileTree.ext_tab_resource', empty: 'fileTree.kb_empty', kinds: ['resource'], icon: 'book-open' },
  { key: 'skill', label: 'fileTree.ext_tab_skill', empty: 'fileTree.kb_empty', kinds: ['skill'], icon: 'sparkles' },
  { key: 'tool', label: 'fileTree.ext_tab_tool', empty: 'fileTree.kb_empty', kinds: ['tool'], icon: 'wrench' },
  { key: 'prompt', label: 'fileTree.ext_tab_prompt', empty: 'fileTree.kb_empty', kinds: ['prompt'], icon: 'terminal' },
  { key: 'agent', label: 'fileTree.ext_tab_agent', empty: 'fileTree.kb_empty', kinds: ['agent'], icon: 'bot' },
]

// 四级级别（系统/用户/项目/项目私有）
const LEVELS = [
  { kind: 'app', label: 'fileTree.kb_level_app' },
  { kind: 'user', label: 'fileTree.kb_level_user' },
  { kind: 'project', label: 'fileTree.kb_level_project' },
  { kind: 'prjusr', label: 'fileTree.kb_level_prjusr' },
]

const subTab = ref(SUBTABS[0].key)
const level = ref('app')
const treeRef = ref(null)
const _unsubs = []

const activeTab = computed(() => SUBTABS.find(tb => tb.key === subTab.value) || SUBTABS[0])

function setSubTab(key) {
  if (SUBTABS.some(tb => tb.key === key)) subTab.value = key
}

function setLevel(kind) {
  if (LEVELS.some(lv => lv.kind === kind)) level.value = kind
}

onMounted(() => {
  // 子 tab 复用 filetree-mode-select（payload 增可选 ext 字段；仅扩展页受理 ext）
  _unsubs.push(mq.on(EventNames.filetreeModeSelect, (d) => {
    if (d && d.ext) setSubTab(d.ext)
  }))
  // 级别选择复用 kb-level-select（{kind}）
  _unsubs.push(mq.on(EventNames.kbLevelSelect, ({ kind }) => {
    if (kind) setLevel(kind)
  }))
})

onUnmounted(() => {
  for (const fn of _unsubs) fn()
  _unsubs.length = 0
})

defineExpose({
  reload: () => treeRef.value?.reload(),
  get level() { return level.value },
  get subTab() { return subTab.value },
})
</script>

<style scoped>
.extensions-pane {
  height: 100%;
  display: flex;
  flex-direction: row;
  min-width: 0;
  background: var(--bg-primary);
}
/* 左侧竖排图标栏：顶部作用域选择 + 5 页签（图标在上、文案在下） */
.ext-rail {
  flex: none;
  width: 76px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px 4px;
  border-right: 1px solid var(--border);
  background: var(--bg-tertiary);
  overflow-y: auto;
}
.ext-scope {
  display: flex;
  flex-direction: column;
  gap: 1px;
  width: 100%;
  padding: 4px 6px;
  border: 1px solid var(--border);
  border-radius: 4px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  text-align: left;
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
  justify-content: space-between;
  gap: 2px;
  font-size: 12px;
  color: var(--text-primary);
  white-space: nowrap;
}
.ext-tabs-v {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.ext-tab {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 3px;
  padding: 7px 2px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  user-select: none;
}
.ext-tab:hover {
  background: var(--bg-hover, rgba(0, 0, 0, 0.05));
}
.ext-tab.active {
  background: var(--accent-bg);
  color: var(--accent, #409eff);
}
.ext-tab-label {
  font-size: 11px;
  line-height: 14px;
  white-space: nowrap;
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
.ext-body {
  flex: 1;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}
</style>
