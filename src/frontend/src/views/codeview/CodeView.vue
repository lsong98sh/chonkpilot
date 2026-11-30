<template>
  <div ref="rootRef" class="code-view" :class="{ empty: !tabs.length, 'is-maximized': previewMaximized }">
    <template v-if="tabs.length">
      <div class="tab-panels">
        <div
          v-for="tab in tabs"
          :key="tab.key"
          v-show="tab.key === activeKey"
          class="tab-panel"
          :data-path="tab.path || ''"
          :data-kind="tab.kind || ''"
          :class="{ 'no-pad': tab.kind === 'file' && noPadTypes.includes(tab.renderType) }"
        >
          <!-- ── 功能页 tab（settings/scenario）── -->
          <component
            v-if="tab.kind !== 'file'"
            :is="specialComponent(tab.kind)"
            :key="tab.kind === 'settings-llm' ? `${tab.key}:${tab.focusNonce || 0}` : tab.key"
            class="special-tab"
            v-bind="specialProps(tab)"
          />
          <!-- ── 文件 tab ── -->
          <template v-else>
            <div class="code-header">
              <Select
                v-if="!filetreeVisible"
                v-model="treeSelectValue"
                class="tree-selector"
                :placeholder="$t('common.select_file')"
                filterable
                :options="fileOptions"
                @update:model-value="onTreeSelect"
              />
              <span class="file-name" :title="tab.path || tab.name">{{ fileLabel(tab) }}</span>
              <span class="file-type-tag">{{ tab.renderType }}</span>
              <!-- 截断提示：>512KB 文本经 filesys.content 截断 → 与 HexView「仅显示前 N 字节」同口径（E-35） -->
              <span v-if="showTruncated(tab)" class="truncated-badge">{{ $t('common.content_truncated') }}</span>
              <span v-if="tab.renderType === 'markdown' || tab.renderType === 'html'" class="source-toggle">
                <Button text :type="tab.showSource ? 'primary' : ''" v-mq:[EventNames.codeShowSource].click>{{ $t('common.code') }}</Button>
                <Button text :type="!tab.showSource ? 'primary' : ''" v-mq:[EventNames.codeShowPreview].click>{{ $t('common.preview') }}</Button>
              </span>
            </div>
            <div class="code-body">
              <!-- 加载失败占位态：readFile 失败时置 tab.error，与空文件（content=''）区分（R7-E-4） -->
              <div v-if="tab.error" class="load-error-state">
                <Icon name="warning-filled" :size="48" color="var(--text-muted)" />
                <p>{{ $t('common.load_failed') }}</p>
              </div>
              <div v-else-if="tab.loading" class="loading-state">
                <Icon name="loading" :size="24" class="is-loading" />
                <span>{{ $t('common.loading') }}</span>
              </div>
              <FileViewer
                v-else-if="tab.renderType === 'code' || tab.renderType === 'docx' || tab.renderType === 'xlsx' || tab.renderType === 'pptx'"
                :url="tab.rawUrl"
                :name="tab.name"
                :options="fileViewerOptions(tab)"
                class="file-preview-container"
                :class="{ 'code-preview-pad': tab.renderType === 'code' }"
              />
              <MarkdownRender
                v-else-if="tab.renderType === 'markdown' && !tab.showSource"
                :content="tab.content"
                :is-dark="isDarkTheme"
                class="markdown-preview"
              />
              <pre v-else-if="tab.renderType === 'markdown' && tab.showSource" class="source-code"><code>{{ tab.content }}</code></pre>
              <!-- PDF 预览 sandbox 豁免（用户 2026-10-08）：Chromium 原生 PDF 查看器与 sandbox 属性不兼容（加 sandbox 即空白）；PDFium 内嵌 JS 默认禁用，无可利用攻击链。 -->
              <iframe
                v-else-if="tab.renderType === 'pdf'"
                :src="tab.rawUrl"
                class="pdf-preview"
                frameborder="0"
              />
              <iframe
                v-else-if="tab.renderType === 'html' && !tab.showSource"
                :src="tab.rawUrl"
                class="html-preview"
                frameborder="0"
                sandbox="allow-same-origin"
              />
              <pre v-else-if="tab.renderType === 'html' && tab.showSource" class="source-code"><code>{{ tab.content }}</code></pre>
              <div
                v-else-if="tab.renderType === 'image'"
                :ref="(el) => setImgContainer(tab.key, el)"
                class="image-preview-area"
                @wheel.prevent="onImgWheel(tab, $event)"
                @mousedown="onImgMouseDown(tab, $event)"
              >
                <img
                  :src="tab.rawUrl"
                  class="preview-image"
                  :style="imgStyle(tab)"
                  alt="preview"
                  @load="onImgLoad(tab, $event)"
                  draggable="false"
                />
                <span class="image-zoom-label">{{ Math.round(tab.imageZoom * 100) }}%</span>
              </div>
              <audio
                v-else-if="tab.renderType === 'audio'"
                :src="tab.rawUrl"
                controls
                class="media-preview"
              />
              <video
                v-else-if="tab.renderType === 'video'"
                :src="tab.rawUrl"
                controls
                class="media-preview"
              />
              <HexView
                v-else-if="tab.renderType === 'hex'"
                :key="tab.key"
                :path="tab.path"
                class="file-preview-container"
              />
              <PrimitivePanel
                v-else-if="tab.renderType === 'primitive'"
                :key="tab.key"
                :path="tab.path"
                class="primitive-panel"
              />
              <div v-else-if="tab.renderType === 'unsupported'" class="unsupported-state">
                <Icon name="warning-filled" :size="48" color="var(--text-muted)" />
                <p>{{ $t('common.preview_not_available') }}</p>
              </div>
              <pre v-else-if="tab.renderType === 'text'" class="source-code"><code>{{ tab.content }}</code></pre>
            </div>
          </template>
        </div>
      </div>
      <!-- 底部页签栏（公共 TabBar：溢出折叠/右键关闭/双击固定）
           右键菜单四项统一走 MQ（preview-tab-close-*，下方 onMounted 订阅）；此处只接页签自身交互事件 -->
      <div class="preview-tabbar-row">
        <TabBar
          :model-value="activeKey"
          :tabs="tabItems"
          position="bottom"
          :ctx-topics="previewTabCtxTopics"
          :ctx-items="previewCtxItems"
          @ctx-action="onTabCtxAction"
          @update:model-value="setActiveKey"
          @close="closeTab"
          @pin="pinTabByKey"
        />
        <!-- 预览区最大化 / 还原（审查 2026-11-27）：配置页在默认 330px 预览区里表格无法阅读，
             提供整窗临时放大，不改布局文档、不影响其它面板。Esc 还原。 -->
        <button
          type="button"
          class="preview-max-btn"
          :class="{ active: previewMaximized }"
          :title="previewMaximized ? $t('common.preview_restore') : $t('common.preview_maximize')"
          :aria-label="previewMaximized ? $t('common.preview_restore') : $t('common.preview_maximize')"
          @click="togglePreviewMaximized"
        >
          <Icon :name="previewMaximized ? 'minimize' : 'maximize'" :size="13" />
        </button>
      </div>
      />
    </template>
    <div v-else class="empty-state">
      <Icon name="document" :size="48" color="var(--text-muted)" />
      <p>{{ $t('common.select_file_to_preview') }}</p>
      <p class="hint">{{ $t('common.choose_from_sidebar') }}</p>
      <div v-if="selection.workDir" class="workspace-card">
        <div class="workspace-card__label">{{ $t('common.current_workspace') }}</div>
        <div class="workspace-card__path" :title="selection.workDir">{{ selection.workDir }}</div>
        <Button @click="openWorkspace">{{ $t('common.open_workspace') }}</Button>
      </div>
    </div>

    <!-- 选中文本浮动操作条：预览区选中文字 → 添加到主 chat 输入框 -->
    <Teleport to="body">
      <div
        v-if="selBar.visible"
        ref="selBarEl"
        class="preview-selection-bar"
        :style="{ left: selBar.x + 'px', top: selBar.y + 'px' }"
        v-mq:[EventNames.previewSelectionToChat].click
      >
        <Icon name="chat-dot-round" :size="12" />
        <span>{{ $t('chat.add_to_chat') }}</span>
      </div>
    </Teleport>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, onUnmounted, defineAsyncComponent } from 'vue'
import { useI18n } from 'vue-i18n'
const { t } = useI18n()
import Icon from '@ckfw/components/icon/Icon.vue'
import { Button, Tag, Select, message } from '@ckfw/components/ui/index.js'
import { FileViewer } from '@file-viewer/vue3'
import '@file-viewer/vue3/dist/file-viewer3.css'
import litePreset from '@file-viewer/preset-lite'
import officePreset from '@file-viewer/preset-office'
import MarkdownRender from '@ashlesss/markstream-vue'
import '@ashlesss/markstream-vue/index.css'
import HexView from './HexView.vue'
import { readFile, getFileTree, getFileTreeChildren, getFileUrl, loadInitData, saveOpenedFiles, setWorkDir, openWithDefault, openWithDialog, revealInExplorer } from '../../api/file'
import TabBar from '@ckfw/components/tabs/TabBar.vue'
import PrimitivePanel from '../knowledge/PrimitivePanel.vue'
import { isPrimitiveFile } from '../../utils/primitive'
import { createLatestWriteQueue } from '../../utils/serialWrite'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../../events/event-names'
import { GuiInitDataKeys } from '../../events/msgkeys'
import { useSelectionStore } from '../../stores/selection'
import { pickAndOpenDir } from '../../layout/workdirActions'
import PluginPageGate from '../../../packages/plugin-ui/src/PluginPageGate.vue'
import { usePlugins } from '../../../packages/plugin-ui/src/usePlugins.js'
import { useTheme } from '../../composables/useTheme'
import { schemeOf } from '../../utils/themeResolve'

// 预览区渲染器（markstream / file-viewer）自带 light/dark 两套外观：
// 主题切换必须同步下传，否则暗色主题里 Markdown 代码块 / 代码预览仍是白底。
const { theme: currentTheme } = useTheme()
const isDarkTheme = computed(() => schemeOf(currentTheme.value) === 'dark')

const baseViewerOptions = { preset: [litePreset, officePreset], theme: 'light' }
const { pluginView } = usePlugins()
// 代码预览：隐藏全局工具栏（缩放/搜索/下载/打印/导出/主题）与 renderer 内部
// 元信息栏（"EXT N lines"），直接显示代码
const codeViewerOptions = {
  preset: [litePreset, officePreset],
  theme: 'light',
  text: { toolbar: false },
  toolbar: { zoom: false, search: false, download: false, print: false, exportHtml: false, theme: false },
}
function fileViewerOptions(tab) {
  // theme 覆盖（不原地改共享常量）：渲染器随宿主主题切换 light/dark。
  const theme = isDarkTheme.value ? 'dark' : 'light'
  return tab.renderType === 'code'
    ? { ...codeViewerOptions, theme }
    : { ...baseViewerOptions, theme }
}

const props = defineProps({
  filetreeVisible: { type: Boolean, default: true },
})

// ── 多 tab 数据模型 ───────────────────────────────────
// file tab:  { key, kind:'file', path, name, fullTitle, renderType, content, loading, error, showSource, deleted, rawUrl, imageZoom, naturalSize }
// 功能 tab:  { key, kind:'settings'|'scenario', name, fullTitle }
const tabs = ref([])
const activeKey = ref(null)
// 预览区最大化（临时整窗放大，不改布局文档）：Esc / 再点按钮还原
const previewMaximized = ref(false)
function togglePreviewMaximized() {
  previewMaximized.value = !previewMaximized.value
}
function onPreviewMaxKeydown(e) {
  if (e.key === 'Escape' && previewMaximized.value) previewMaximized.value = false
}
let keySeq = 0
function nextKey() { return 'tab-' + (++keySeq) }
function basename(path) {
  const parts = String(path).replace(/\\/g, '/').split('/')
  return parts[parts.length - 1] || path
}
function findTab(pred) { return tabs.value.find(pred) }

const activeTab = computed(() => tabs.value.find(t => t.key === activeKey.value) || null)

// ── 预览激活项 → 跨 view 共享状态（selection store，UILAYOUT-1 §3.7 / §6）──
// `activeFile` = **只读镜像**（一期 CodeView 自管页签集合与内容，§4.1 ③）：页签打开 / 切换 /
// 关闭时回写，供栏条目 / 命令 / 其它 view 读；**不反向驱动** CodeView 页签。
// 激活项为功能页页签（settings / scenario…）→ 无文件镜像（path 空）。
const selection = useSelectionStore()

/** 空态：打开 / 新建工作目录（系统目录选择器可新建文件夹）。 */
async function openWorkspace() {
  await pickAndOpenDir()
}
function mirrorActiveFile() {
  const tab = activeTab.value
  if (tab && tab.kind === 'file') selection.setActiveFile({ path: tab.path, renderType: tab.renderType })
  else selection.setActiveFile({ path: '', renderType: '' })
}
/** 激活页签的**唯一入口**（含 TabBar 选中、文件/功能页打开、关闭回落）：改 activeKey 并同步镜像。 */
function setActiveKey(key) {
  activeKey.value = key || null
  mirrorActiveFile()
}

// ── 公共 TabBar 适配（底部页签栏逻辑抽出为 components/tabs/TabBar.vue）──
const tabItems = computed(() => tabs.value.map(tab => ({
  key: tab.key,
  name: tab.name,
  // tooltip（E13）：文件页签用**完整路径**（顶部不再显示文件名/路径）；其它页签回落标题。
  title: tab.path || tab.fullTitle || tab.name,
  temporary: !!tab.temporary,
  path: tab.path || '',
  kind: tab.kind || '',
  renderType: tab.renderType || '',
})))

// 预览页签右键文件动作（E14，2026-11-29）：打开（默认程序）/ 打开方式 / 资源管理器 /
// 在文件树中定位（复用 file-search：展开并选中该文件）。仅文件页签显示。
const previewCtxItems = (tab) => {
  if (!tab || tab.kind !== 'file' || !tab.path) return []
  return [
    { key: 'open', label: t('fileTree.open') },
    { key: 'openWith', label: t('fileTree.open_with') },
    { divider: true },
    { key: 'reveal', label: t('fileTree.reveal_in_explorer') },
    { key: 'locate', label: t('fileTree.locate_in_filetree') },
  ]
}

async function onTabCtxAction(key, tab) {
  const path = tab && tab.path
  if (!path) return
  try {
    if (key === 'open') await openWithDefault(path)
    else if (key === 'openWith') await openWithDialog(path)
    else if (key === 'reveal') await revealInExplorer(path)
    else if (key === 'locate') mq.emit(EventNames.fileSearch, path)
  } catch (e) {
    message.error((e && e.message) || String(e))
  }
}
function tabByKey(key) { return tabs.value.find(x => x.key === key) || null }
function pinTabByKey(key) { const tab = tabByKey(key); if (tab) pinTab(tab) }
function closeTabsRightTo(key) {
  const idx = tabs.value.findIndex(x => x.key === key)
  if (idx >= 0) closeTabs(tabs.value.slice(idx + 1).map(x => x.key))
}
function closeTabsOthersTo(key) {
  closeTabs(tabs.value.filter(x => x.key !== key).map(x => x.key))
}
// 预览页签栏右键菜单的 MQ 事件（event-names.js「预览 tab 栏右键菜单」家族）：
// **唯一路径** = TabBar 菜单项 v-mq（经 ctx-topics 注入）→ 本组件订阅（下方 onMounted）；
// 批量关闭动作不再有 emit 直连副本。
const previewTabCtxTopics = {
  closeThis: EventNames.previewTabCloseThis,
  closeRight: EventNames.previewTabCloseRight,
  closeOthers: EventNames.previewTabCloseOthers,
  closeAll: EventNames.previewTabCloseAll,
}
// 右键菜单 MQ 载荷 { key }（右键所在页签）；缺省回落当前激活页签
function ctxMenuKey(e) { return (e && e.key) || activeKey.value }

// ── 功能页 tab（懒加载组件 + i18n 标题）──
const specialComponents = {
  // 设置页（工具栏下拉菜单 → preview 开页；12-数据层）
  'settings-llm': defineAsyncComponent(() => import('../config/SettingsLLMPage.vue')),
  'settings-mcp': defineAsyncComponent(() => import('../config/SettingsMCPPage.vue')),
  'settings-tool-async': defineAsyncComponent(() => import('../config/SettingsToolAsyncPage.vue')),
  'settings-tool-sandbox': defineAsyncComponent(() => import('../config/SettingsToolSandboxPage.vue')),
  'settings-paths': defineAsyncComponent(() => import('../config/SettingsPathsPage.vue')),
  'settings-params': defineAsyncComponent(() => import('../config/SettingsParamsPage.vue')),
  'settings-project': defineAsyncComponent(() => import('../preview/ProjectConfig.vue')),
  scenario: defineAsyncComponent(() => import('../scenario/ScenarioDialogContent.vue')),
  // 「用户偏好」只读预览（左侧「项目记忆」点击 user 级条目 → 预览区，与项目级一致，不再弹窗）
  'memory-user-pref': defineAsyncComponent(() => import('../memory/UserPrefView.vue')),
  // 长任务详情页（STB-1）：状态栏条目 → open-view{status-*} → 预览区功能页
  'status-memory': defineAsyncComponent(() => import('../status/MemoryStatusDetail.vue')),
  'status-compress': defineAsyncComponent(() => import('../status/CompressStatusDetail.vue')),
  // 会话聊天记录（v10）：tasktree 会话信息页 → 预览区只读记录（按 session 去重）
  'session-transcript': defineAsyncComponent(() => import('../tasks/SessionTranscriptView.vue')),
  // 注：索引进度详情页已归插件（PLUGIN-UI-2）→ `status-index` 不再存在；
  //     待办（Todo）已迁为插件（todo）→ `todo` 不再是内置功能页。
  // 插件管理页（PLUGIN-1）
  'plugin-manager': defineAsyncComponent(() => import('../../../packages/plugin-ui/src/PluginManagerPage.vue')),
}
const PLUGIN_PAGE_PREFIX = 'plugin-page:'
/**
 * 旧内置功能页 kind → 插件页（迁移期兼容）。
 *
 * framework 的顶栏菜单（`persist.js` 的 `tb_todo`）**不感知插件 id**，只发中性的
 * `preview-tab-open{kind:'todo'}`；由主仓宿主适配层（本文件）翻译成插件页 key
 * `plugin-page:<pluginId>:<page>`（与 manifest `ui.views` 的 id 对应）。
 * 以后某个内置功能页再迁为插件时，在此登记即可，framework 无需改动。
 */
const LEGACY_PLUGIN_PAGES = {
  todo: { plugin: 'todo', page: 'main', title: '待办' },
}
function pluginPageKeyOf(kind) {
  if (!String(kind || '').startsWith(PLUGIN_PAGE_PREFIX)) return null
  const rest = String(kind).slice(PLUGIN_PAGE_PREFIX.length)
  const [id, page] = rest.split(':')
  return id && page ? { id, page } : null
}
function specialComponent(kind) {
  // 插件页经承载门挂载（G-107）：entry（视图注册）未就绪时不挂 PluginPageHost，
  // 避免其 onMounted check() 在 entry='' 下落 idle 态后无人重跑 → 页面永久空白。
  if (pluginPageKeyOf(kind)) return PluginPageGate
  return specialComponents[kind] || null
}

/** 文件页签名（第一行文件标识；扩展预览同样走这里，第二行不再重复类型标签） */
function fileLabel(tab) {
  return tab.name || (tab.path ? String(tab.path).split(/[\/]/).pop() : '') || ''
}

// 功能页组件附加 props：项目配置页支持定位到具体页签（innerTab + innerTabNonce）；
// 插件页传 pluginId/pageId（entry 由承载门解析，G-107）；其它功能页不注入额外属性。
function specialProps(tab) {
  if (tab.kind === 'settings-project') {
    return { innerTab: tab.innerTab || '', innerTabNonce: tab.innerTabNonce || 0 }
  }
  if (tab.kind === 'settings-llm') {
    // 聚焦请求（可选）：SettingsLLMPage 加载后按 provider 名直接打开编辑框。
    return { focusLlm: tab.focusLlm || '', focusNonce: tab.focusNonce || 0 }
  }
  if (tab.kind === 'session-transcript') {
    return {
      sessionId: tab.sessionId || '',
      dialogId: tab.dialogId || '',
      topSessionId: tab.topSessionId || '',
    }
  }
  const pg = pluginPageKeyOf(tab.kind)
  if (pg) {
    // entry / title 由 PluginPageGate 内部解析（视图就绪才挂载，G-107）；此处只传定位键。
    return { pluginId: pg.id, pageId: pg.page }
  }
  return {}
}

// 功能 tab 标题（i18n）
function specialTitle(kind) {
  const pg = pluginPageKeyOf(kind)
  if (pg) return pluginView(pg.id, pg.page)?.title || `${pg.id} · ${pg.page}`
  switch (kind) {
    case 'plugin-manager': return t('layoutFree.plugin.manager')
    case 'settings-llm': return t('config.page.llm')
    case 'settings-mcp': return t('config.page.mcp')
    case 'settings-tool-async': return t('config.page.toolAsync')
    case 'settings-tool-sandbox': return t('config.page.toolSandbox')
    case 'settings-paths': return t('config.page.paths')
    case 'settings-params': return t('config.page.params')
    case 'settings-project': return t('config.page.project')
    case 'scenario': return t('scenario.title')
    case 'memory-user-pref': return t('projectConfig.memory_user_pref')
    case 'status-memory': return t('statusBar.detail.memoryTitle')
    case 'status-compress': return t('statusBar.detail.compressTitle')
    case 'session-transcript': return t('taskView.transcript_title')
    default: return kind
  }
}

/** 会话聊天记录页签：key = `session-transcript:<session_id>`（去重粒度 = 会话） */
function openSessionTranscriptTab(event) {
  const sid = String((event && event.session_id) || '')
  if (!sid) return
  const key = `session-transcript:${sid}`
  const label = (event && event.title) || specialTitle('session-transcript')
  const found = tabs.value.find((t) => t.key === key)
  if (found) {
    if (event.dialog_id) found.dialogId = event.dialog_id
    if (event.top_session_id) found.topSessionId = event.top_session_id
    setActiveKey(key)
    return
  }
  const tab = reactive({
    key,
    kind: 'session-transcript',
    sessionId: sid,
    dialogId: (event && event.dialog_id) || '',
    topSessionId: (event && event.top_session_id) || '',
    name: label,
    fullTitle: label,
  })
  tabs.value.push(tab)
  setActiveKey(key)
}

function openSpecialTab(kind, title, innerTab, focusLlm) {
  let tab = findTab(t => t.kind === kind)
  if (tab) {
    setActiveKey(tab.key)
    // 已开页：可选 innerTab（如项目配置页签）→ 更新请求（nonce 递增以触发页内切换）
    if (innerTab) {
      tab.innerTab = innerTab
      tab.innerTabNonce = (tab.innerTabNonce || 0) + 1
    }
    // settings-llm 的可选聚焦目标（provider 名）：同样用 nonce 触发子组件重聚焦
    // （SettingsLLMPage 以 key 含 nonce 的方式重挂载 → 加载后打开该 LLM 的编辑框）。
    if (kind === 'settings-llm' && focusLlm) {
      tab.focusLlm = focusLlm
      tab.focusNonce = (tab.focusNonce || 0) + 1
    }
    return
  }
  tab = reactive({
    key: nextKey(),
    kind,
    name: title || specialTitle(kind),
    fullTitle: title || specialTitle(kind),
  })
  if (innerTab) {
    tab.innerTab = innerTab
    tab.innerTabNonce = 1
  }
  if (kind === 'settings-llm' && focusLlm) {
    tab.focusLlm = focusLlm
    tab.focusNonce = 1
  }
  tabs.value.push(tab)
  setActiveKey(tab.key)
}

// ── 文件树下拉（filetreeVisible=false 时的文件选择器）──
const flatFiles = ref([])
const treeSelectValue = ref('')
const fileOptions = computed(() => flatFiles.value.map(f => ({ label: f.name, value: f.path })))

// 文件选择器（filetreeVisible=false 时的文件下拉）：filesys.list{work_dir,path} 只返回
// 浅层子项，这里递归展开全部子目录，供下拉选择任意文件。
async function flattenTreeAsync(nodes, list = []) {
  for (const node of nodes || []) {
    if (!node.is_dir) {
      list.push({ path: node.path, name: node.name })
      continue
    }
    try {
      const res = await getFileTreeChildren(node.path)
      await flattenTreeAsync(res.children || [], list)
    } catch (e) {
      // 子目录读取失败：跳过该目录（不阻塞整个文件列表）
    }
  }
  return list
}

async function loadFileTree() {
  try {
    const res = await getFileTree()
    flatFiles.value = []
    await flattenTreeAsync(res.tree?.children || [], flatFiles.value)
  } catch (e) {
    console.error('Failed to load file tree:', e)
  }
}

function onTreeSelect(path) {
  if (path) mq.emit(EventNames.fileOpen, { path })
}

// ── renderType 判定 ───────────────────────────────────
const codeExtensions = ['js', 'ts', 'py', 'go', 'java', 'css', 'json', 'xml', 'yaml', 'yml', 'sh', 'bat', 'cmd', 'ps1', 'psm1', 'vbs', 'sql', 'rs', 'vue', 'cpp', 'c', 'h', 'hpp', 'swift', 'kt', 'rb', 'ruby', 'php', 'pl', 'r', 'm', 'properties', 'log']
const noPadTypes = ['code', 'pdf', 'docx', 'xlsx', 'pptx', 'image', 'audio', 'video', 'markdown', 'html', 'primitive']
const hexExtensions = ['exe', 'dll', 'so', 'bin', 'obj', 'lib', 'dylib', 'class', 'pyc', 'o', 'a', 'out', 'wasm', 'dat']
const unsupportedExtensions = ['zip', '7z', 'rar', 'tar', 'gz']

function getBinaryType(ext) {
  const docx = ['docx', 'doc']
  const xlsx = ['xlsx', 'xls']
  const pptx = ['pptx', 'ppt']
  const images = ['png', 'jpg', 'jpeg', 'gif', 'svg', 'webp', 'ico', 'bmp']
  const audio = ['mp3', 'wav', 'wma', 'ogg']
  const video = ['mp4', 'webm', 'mkv', 'avi', 'mov']
  if (docx.includes(ext)) return 'docx'
  if (xlsx.includes(ext)) return 'xlsx'
  if (pptx.includes(ext)) return 'pptx'
  if (images.includes(ext)) return 'image'
  if (audio.includes(ext)) return 'audio'
  if (video.includes(ext)) return 'video'
  return ''
}

function getExtension(path) { return path?.split('.').pop()?.toLowerCase() || '' }

function isBackupFile(path) {
  if (!path) return false
  // 后缀/前缀比较统一小写（spec §5：所有扩展名比较均 .toLowerCase()；E-15）。
  const name = (path.split('\\').pop()?.split('/').pop() || '').toLowerCase()
  return name.endsWith('~') || name.startsWith('~$') || name.endsWith('.swp') || name.endsWith('.swo')
}

function computeRenderType(path) {
  if (path && path.startsWith('db://')) return 'none'
  if (isBackupFile(path)) return 'unsupported'
  if (isPrimitiveFile(path)) return 'primitive' // *.tool.md / *.skill.md / *.prompt.md / *.resource.md / *.agent.md（智能体编辑器）
  const ext = getExtension(path)
  if (ext === 'md') return 'markdown'
  if (ext === 'pdf') return 'pdf'
  if (codeExtensions.includes(ext)) return 'code'
  if (ext === 'html' || ext === 'htm') return 'html'
  const binType = getBinaryType(ext)
  if (binType) return binType
  if (hexExtensions.includes(ext)) return 'hex'
  if (unsupportedExtensions.includes(ext)) return 'unsupported'
  return 'text'
}

// ── 打开 / 加载 ───────────────────────────────────────
async function handleFileOpen(event) {
  const path = event?.path
  if (!path) return

  // db:// 虚拟路径（数据库查看器已移除）：无可渲染内容，忽略
  if (path.startsWith('db://')) return

  const temporary = event?.temporary === true // 单击=临时页签（FP）；双击/其他=固定

  const existing = findTab(tab => tab.kind === 'file' && tab.path === path)
  if (existing) {
    // 双击打开已存在的临时页签 → 转为固定
    if (!temporary && existing.temporary) existing.temporary = false
    setActiveKey(existing.key)
    return
  }

  // 临时页签规则：每个 preview 同时最多一个临时页签（覆盖旧临时页签）
  if (temporary) {
    const tmp = tabs.value.find(t => t.kind === 'file' && t.temporary)
    if (tmp) closeTab(tmp.key)
  }

  const tab = reactive({
    key: nextKey(),
    kind: 'file',
    path,
    name: basename(path),
    fullTitle: path,
    temporary,
    renderType: computeRenderType(path),
    loading: false,
    content: '',
    truncated: false,
    showSource: false,
    rawUrl: getFileUrl(path),
    imageZoom: 1,
    naturalSize: { w: 0, h: 0 },
  })
  tabs.value.push(tab)
  setActiveKey(tab.key)

  // 打开文件持久化：**立即做一次全量写**（I-81：原先"单元素覆盖写 + 300ms 去抖全量写"并发，
  // 若在该窗口内进程被杀，键会退化为只剩最后打开的一个文件 → 下次启动页签丢失）。
  // db:// 虚拟文件由 flushOpenedFiles 内部过滤。
  flushOpenedFiles()
  await loadFileTab(tab)
}

// 双击临时页签 tab → 转为固定页签（FP：双击临时页签的 tab 也可转固定）
function pinTab(tab) {
  if (tab && tab.kind === 'file' && tab.temporary) {
    tab.temporary = false
  }
}

// showTruncated 是否展示截断提示：仅对**由 tab.content 渲染**的类型（markdown/html/text）；
// code 预览走 FileViewer 经 /show 取全量字节流，不受 filesys.content 截断影响（E-35）。
const CONTENT_RENDER_TYPES = ['markdown', 'html', 'text']
function showTruncated(tab) {
  return tab.truncated && CONTENT_RENDER_TYPES.includes(tab.renderType)
}

async function loadFileTab(tab) {
  const rt = tab.renderType
  if (rt === 'none' || rt === 'primitive') return
  const ext = getExtension(tab.path)
  const binType = getBinaryType(ext)
  const isPdf = ext === 'pdf'
  if (binType || isPdf || hexExtensions.includes(ext) || unsupportedExtensions.includes(ext)) return
  tab.loading = true
  tab.error = false
  try {
    const result = await readFile(tab.path)
    if (!tabs.value.includes(tab)) return // tab 已关闭，丢弃
    tab.content = result.content || ''
    // >512KB 文本由 filesys.content 截断（result.truncated=true）→ 透出提示，避免误以为看到完整文件（E-35）
    tab.truncated = !!result.truncated
  } catch (err) {
    console.error('Failed to read file:', err)
    tab.content = ''
    tab.truncated = false
    tab.error = true // 加载失败占位态，与空文件区分（R7-E-4）
  } finally {
    if (tabs.value.includes(tab)) tab.loading = false
  }
}

function handleTabOpen(event) {
  const kind = event?.kind
  if (!kind) return
  if (kind === 'plugin-page') {
    if (!event.plugin || !event.page) return
    openSpecialTab(`plugin-page:${event.plugin}:${event.page}`, event.title, null)
    return
  }
  // 会话聊天记录：按 session_id 去重（同一会话复用同一页签；不同会话各自一个）
  if (kind === 'session-transcript') {
    openSessionTranscriptTab(event)
    return
  }
  // 旧内置功能页 kind → 插件页（framework 菜单只发中性 kind，翻译在主仓完成）。
  const legacy = LEGACY_PLUGIN_PAGES[kind]
  if (legacy) {
    openSpecialTab(`plugin-page:${legacy.plugin}:${legacy.page}`, event.title || legacy.title, null)
    return
  }
  openSpecialTab(kind, event.title, event.tab, event.llm)
}

function closeTab(key) {
  const idx = tabs.value.findIndex(t => t.key === key)
  if (idx < 0) return
  tabs.value.splice(idx, 1)
  if (activeKey.value === key) {
    const next = tabs.value[Math.min(idx, tabs.value.length - 1)]
    setActiveKey(next ? next.key : null)
  }
  if (!tabs.value.length) previewMaximized.value = false
  persistOpenedFiles()
}

// 批量关闭（右键菜单）：保持最后一个 tab 激活
function closeTabs(keys) {
  const set = new Set(keys)
  if (!set.size) return
  const removingActive = set.has(activeKey.value)
  tabs.value = tabs.value.filter(t => !set.has(t.key))
  if (removingActive) {
    const next = tabs.value[tabs.value.length - 1]
    setActiveKey(next ? next.key : null)
  }
  if (!tabs.value.length) previewMaximized.value = false
  persistOpenedFiles()
}

function closeAllTabs() {
  tabs.value.splice(0, tabs.value.length)
  setActiveKey(null)
  persistOpenedFiles()
}

// 按路径收口：命中路径自身 或 其下子路径的**文件页签**全部关闭（目录删除 → 连其下所有页签）。
function closeTabsByPath(changedKey) {
  const hit = tabs.value
    .filter(t => t.kind === 'file')
    .filter(t => {
      const k = normPathKey(t.path)
      return k === changedKey || k.startsWith(changedKey + '/')
    })
    .map(t => t.key)
  if (hit.length) closeTabs(hit)
}

let persistTimer = null
// opened-files 落库的**串行 + 合并最新**队列（见 utils/serialWrite.js）：
//
// 必要性（2026-11-07 实跑定位）：启动恢复逐文件重放 fileOpen（a.txt → b.txt）时，两次
// `flushOpenedFiles` 在同一轮事件循环内各发一条 `gui.ui.save`；persist 侧并发处理、**落库顺序
// 不保证**。实测链头收敛为 `['a.txt']`（先写的 [a] 后落地，覆盖了后写的 [a,b]）→ 重启后
// `prj opened-files` 退化，再下次启动只剩一个页签。串行化保证「最后一次写」= 最新全量列表
// （last-write-wins），与 I-81「打开即全量写」互补；同轮多次调用合并为一次最新全量写。
const enqueueOpenedFiles = createLatestWriteQueue(saveOpenedFiles)
// flushOpenedFiles 立即把当前页签列表整体落库（取消待执行去抖，保证"最后一次写"是完整列表）。
function flushOpenedFiles() {
  clearTimeout(persistTimer)
  persistTimer = null
  const paths = tabs.value
    .filter(t => t.kind === 'file' && !t.path.startsWith('db://'))
    .map(t => t.path)
  enqueueOpenedFiles(paths)
}
// persistOpenedFiles 高频变更（关/切页签）走 300ms 去抖，最终仍是全量写。
function persistOpenedFiles() {
  clearTimeout(persistTimer)
  persistTimer = setTimeout(flushOpenedFiles, 300)
}

// ── 图片缩放 / 平移（per-tab 状态）──
const imgContainers = new Map()
function setImgContainer(key, el) {
  if (el) imgContainers.set(key, el)
  else imgContainers.delete(key)
}

function imgStyle(tab) {
  const z = tab.imageZoom
  const { w, h } = tab.naturalSize
  if (w && h) {
    return { width: `${w * z}px`, height: `${h * z}px`, maxWidth: 'none', maxHeight: 'none' }
  }
  return { maxWidth: '100%', maxHeight: '100%', objectFit: 'contain' }
}

function onImgLoad(tab, e) {
  tab.naturalSize = { w: e.target.naturalWidth, h: e.target.naturalHeight }
}

function onImgWheel(tab, e) {
  const delta = e.deltaY > 0 ? -0.05 : 0.05
  tab.imageZoom = Math.max(0.1, Math.min(5, Math.round((tab.imageZoom + delta) * 100) / 100))
}

const imgDrag = ref(null)
function onImgMouseDown(tab, e) {
  const container = imgContainers.get(tab.key)
  if (!container) return
  if (e.button !== 0) return
  imgDrag.value = {
    key: tab.key,
    startX: e.clientX,
    startY: e.clientY,
    scrollLeft: container.scrollLeft,
    scrollTop: container.scrollTop,
  }
  container.style.cursor = 'grabbing'
  window.addEventListener('mousemove', onImgWindowMouseMove)
  window.addEventListener('mouseup', onImgMouseUp)
}

function onImgWindowMouseMove(e) {
  if (!imgDrag.value) return
  const container = imgContainers.get(imgDrag.value.key)
  if (!container) return
  const dx = e.clientX - imgDrag.value.startX
  const dy = e.clientY - imgDrag.value.startY
  container.scrollLeft = imgDrag.value.scrollLeft - dx
  container.scrollTop = imgDrag.value.scrollTop - dy
}

function onImgMouseUp() {
  if (imgDrag.value) {
    const container = imgContainers.get(imgDrag.value.key)
    if (container) container.style.cursor = ''
  }
  imgDrag.value = null
  window.removeEventListener('mousemove', onImgWindowMouseMove)
  window.removeEventListener('mouseup', onImgMouseUp)
}

// ── 文件变更刷新（多 tab：匹配 path 的所有 file tab）──
// filesys.changed 载荷：{work_dir, path, operation, children?}（61-消息一览 §2.4）
// children = 目录批次，非本视图关注（单文件才处理）。
// I-48：tab.path 来自 file-open（前端拼接，盘符可能大写），事件 path 来自
// watcher（filepath.ToSlash，盘符大小写随 work_dir 声明方）→ 直接 === 可能不命中。
// Windows 路径大小写不敏感、分隔符混用，匹配前统一正斜杠 + 小写比较（归一化 key）。
function normPathKey(p) {
  return String(p || '').replace(/\\/g, '/').toLowerCase()
}
let changedSeq = 0
async function onFileChanged(data) {
  if (!data || Array.isArray(data.children)) return
  const changedPath = data?.path
  if (!changedPath) return
  const changedKey = normPathKey(changedPath)

  // 删除（文件 / 目录）→ **关闭**路径命中的已开页签（目录 = 连其下全部页签）：
  // 不再保留「已删除」占位页签（2026-10-15 需求：树形导航删除后页签须关闭）。
  const op = data.operation || data.op
  if (op === 'remove' || op === 'deleted') {
    closeTabsByPath(changedKey)
    return
  }

  const ext = getExtension(changedPath)
  if (getBinaryType(ext) || ext === 'pdf' || hexExtensions.includes(ext) || unsupportedExtensions.includes(ext)) return
  // 原语文件（*.type.md，renderType='primitive'）由 PrimitivePanel 自管，不在此重载原始内容。
  const target = tabs.value.find(tab => tab.kind === 'file' && normPathKey(tab.path) === changedKey && tab.renderType !== 'primitive')
  if (!target) return

  const seq = ++changedSeq
  try {
    const result = await readFile(target.path)
    if (seq !== changedSeq) return
    const newContent = result.content || ''
    target.truncated = !!result.truncated
    target.error = false
    if (newContent !== target.content) {
      target.content = newContent
    }
  } catch (err) {
    console.error('[CodeView] failed to reload changed file:', err)
    if (seq === changedSeq) target.error = true // 重载失败 → 占位态（R7-E-4）
  }
}

// ── 预览区选中文本 → 主 chat（浮动操作条 + 拖拽，复用 chat-insert-text 通道）──
const rootRef = ref(null)
const selBarEl = ref(null)
const selBar = reactive({ visible: false, x: 0, y: 0, text: '' })

const DROP_SELECTOR = '[data-drop-target="chat-input"]'
let selTimer = null
let dragCandidate = null // 拖拽候选（mousedown 落在选区上）
let dragText = ''
let dragGhostEl = null // 跟随鼠标的幽灵浮层
let dragTargetEl = null // 当前高亮的 drop 目标

// 选区是否完全位于预览区根节点内
function isSelectionInside(container) {
  const sel = window.getSelection()
  if (!sel || sel.isCollapsed || !sel.rangeCount) return false
  let anchor = sel.anchorNode
  let focus = sel.focusNode
  if (!anchor || !focus) return false
  if (anchor.nodeType === Node.TEXT_NODE) anchor = anchor.parentNode
  if (focus.nodeType === Node.TEXT_NODE) focus = focus.parentNode
  return container.contains(anchor) && container.contains(focus)
}

// 鼠标坐标是否落在选区矩形内（按住选中文本才能拖拽）
function isPointInSelection(x, y) {
  const sel = window.getSelection()
  if (!sel || sel.isCollapsed || !sel.rangeCount) return false
  for (let i = 0; i < sel.rangeCount; i++) {
    const rects = sel.getRangeAt(i).getClientRects()
    for (const r of rects) {
      if (x >= r.left && x <= r.right && y >= r.top && y <= r.bottom) return true
    }
  }
  return false
}

function hideSelBar() {
  selBar.visible = false
  selBar.text = ''
  // 预览区选中文本 → 跨 view 共享状态（selection.activeSelection，UILAYOUT-1 §3.7）：
  // 快照由生产者（本组件）落库（`preview-selection-to-chat` 载荷为空，无法由订阅者取值）。
  // range 槽一期不采集（DOM Range → 字符偏移映射属后续增强），恒为 null。
  selection.setActiveSelection({ text: '' })
}

function updateSelBar() {
  if (dragGhostEl) return
  const root = rootRef.value
  const sel = window.getSelection()
  if (!root || root.classList.contains('empty') || !sel || sel.isCollapsed || !sel.rangeCount) {
    hideSelBar()
    return
  }
  if (!isSelectionInside(root)) {
    hideSelBar()
    return
  }
  const text = sel.toString()
  if (!text.trim()) {
    hideSelBar()
    return
  }
  const rect = sel.getRangeAt(0).getBoundingClientRect()
  if (!rect || (!rect.width && !rect.height)) {
    hideSelBar()
    return
  }
  selBar.text = text
  selection.setActiveSelection({ text }) // 镜像当前选区（见 hideSelBar 注）
  const barW = 116
  selBar.x = Math.max(4, Math.min(rect.left + rect.width / 2 - barW / 2, window.innerWidth - barW - 8))
  selBar.y = Math.max(4, rect.top - 34)
  selBar.visible = true
}

function onSelectionChange() {
  clearTimeout(selTimer)
  selTimer = setTimeout(updateSelBar, 120)
}

function clearPreviewSelection() {
  const sel = window.getSelection()
  if (sel) sel.removeAllRanges()
}

// 浮动操作条「添加到对话」→ 插入主 chat 输入框
function onSelectionToChat() {
  if (selBar.text) {
    mq.emit(EventNames.chatInsertText, { text: selBar.text })
  }
  clearPreviewSelection()
  hideSelBar()
}

// ── 拖拽：按住选中文本拖动到 chat 输入框 ──
function onWinMouseDown(e) {
  // 点击浮动操作条自身：不隐藏、不拦截（让 click 正常触发）
  if (selBarEl.value && selBarEl.value.contains(e.target)) return
  hideSelBar()
  if (e.button !== 0) return
  const root = rootRef.value
  if (!root || root.classList.contains('empty') || !root.contains(e.target)) return
  const sel = window.getSelection()
  if (!sel || sel.isCollapsed || !sel.rangeCount) return
  if (!isSelectionInside(root)) return
  if (!isPointInSelection(e.clientX, e.clientY)) return
  // 按住选中文本：阻止浏览器取消选择，进入拖拽候选
  dragCandidate = { x: e.clientX, y: e.clientY }
  dragText = sel.toString()
  e.preventDefault()
}

function onWinMouseMove(e) {
  if (!dragCandidate) return
  const dx = e.clientX - dragCandidate.x
  const dy = e.clientY - dragCandidate.y
  if (!dragGhostEl && Math.hypot(dx, dy) >= 5) {
    startDragGhost(e)
  }
  if (dragGhostEl) {
    dragGhostEl.style.left = e.clientX + 'px'
    dragGhostEl.style.top = e.clientY + 'px'
    updateDropTarget(e)
  }
}

function startDragGhost(e) {
  const ghost = document.createElement('div')
  ghost.className = 'preview-drag-ghost'
  const preview = dragText.length > 60 ? dragText.slice(0, 60) + '…' : dragText
  ghost.textContent = '『' + preview + '』'
  ghost.style.left = e.clientX + 'px'
  ghost.style.top = e.clientY + 'px'
  document.body.appendChild(ghost)
  dragGhostEl = ghost
  hideSelBar()
  clearPreviewSelection()
  document.body.style.userSelect = 'none'
}

function updateDropTarget(e) {
  const el = document.elementFromPoint(e.clientX, e.clientY)
  const target = el ? el.closest(DROP_SELECTOR) : null
  if (target !== dragTargetEl) {
    if (dragTargetEl) dragTargetEl.classList.remove('drag-over')
    dragTargetEl = target
    if (dragTargetEl) dragTargetEl.classList.add('drag-over')
  }
}

function onWinMouseUp(e) {
  if (dragGhostEl) {
    const el = document.elementFromPoint(e.clientX, e.clientY)
    const target = el ? el.closest(DROP_SELECTOR) : null
    if (target && dragText) {
      mq.emit(EventNames.chatInsertText, { text: dragText })
    }
    cleanupDrag()
  }
  dragCandidate = null
}

function onWinScroll() {
  if (!dragGhostEl) hideSelBar()
}

function cleanupDrag() {
  if (dragGhostEl) {
    dragGhostEl.remove()
    dragGhostEl = null
  }
  if (dragTargetEl) {
    dragTargetEl.classList.remove('drag-over')
    dragTargetEl = null
  }
  document.body.style.userSelect = ''
  dragText = ''
}

// ── 事件订阅 ──────────────────────────────────────────
const _mqUnsubs = []

onMounted(() => {
  window.addEventListener('keydown', onPreviewMaxKeydown)
  _mqUnsubs.push(mq.on(EventNames.fileOpen, handleFileOpen))
  _mqUnsubs.push(mq.on(EventNames.fileChanged, onFileChanged))
  _mqUnsubs.push(mq.on(EventNames.previewTabOpen, handleTabOpen))
  // 预览页签栏右键菜单（唯一路径：菜单 v-mq → 此处订阅，四项齐备；同时供测试/命令驱动）
  _mqUnsubs.push(mq.on(EventNames.previewTabCloseAll, closeAllTabs))
  _mqUnsubs.push(mq.on(EventNames.previewTabCloseThis, e => closeTab(ctxMenuKey(e))))
  _mqUnsubs.push(mq.on(EventNames.previewTabCloseRight, e => closeTabsRightTo(ctxMenuKey(e))))
  _mqUnsubs.push(mq.on(EventNames.previewTabCloseOthers, e => closeTabsOthersTo(ctxMenuKey(e))))
  // 头部按钮事件化：作用于当前激活 tab
  _mqUnsubs.push(mq.on(EventNames.codeShowSource, () => { if (activeTab.value) activeTab.value.showSource = true }))
  _mqUnsubs.push(mq.on(EventNames.codeShowPreview, () => { if (activeTab.value) activeTab.value.showSource = false }))
  // 预览区选中文本 → 主 chat
  _mqUnsubs.push(mq.on(EventNames.previewSelectionToChat, onSelectionToChat))
  window.addEventListener('mousedown', onWinMouseDown, true)
  window.addEventListener('mousemove', onWinMouseMove, true)
  window.addEventListener('mouseup', onWinMouseUp, true)
  document.addEventListener('selectionchange', onSelectionChange)
  window.addEventListener('scroll', onWinScroll, true)
  window.addEventListener('blur', cleanupDrag)
  loadFileTree()
  // 启动恢复上次打开的文件（多 tab 列表；兼容旧版单个 openedFile）
  loadInitData().then(r => {
    const workDir = r && r[GuiInitDataKeys.workDir]
    if (workDir) setWorkDir(String(workDir).replace(/\\/g, '/'))
    const opened = r && r[GuiInitDataKeys.openedFiles]
    const single = r && r[GuiInitDataKeys.openedFile]
    const files = (opened && opened.length) ? opened : (single ? [single] : [])
    files.forEach(p => mq.emit(EventNames.fileOpen, { path: p }))
  }).catch(() => {})
})

onUnmounted(() => {
  window.removeEventListener('keydown', onPreviewMaxKeydown)
  for (const fn of _mqUnsubs) fn()
  _mqUnsubs.length = 0
  onImgMouseUp()
  window.removeEventListener('mousedown', onWinMouseDown, true)
  window.removeEventListener('mousemove', onWinMouseMove, true)
  window.removeEventListener('mouseup', onWinMouseUp, true)
  document.removeEventListener('selectionchange', onSelectionChange)
  window.removeEventListener('scroll', onWinScroll, true)
  window.removeEventListener('blur', cleanupDrag)
  clearTimeout(selTimer)
  // 卸载须一并清理页签落库去抖定时器（否则组件卸载后回调仍触发一次落库）与图片容器引用（防泄漏）。
  clearTimeout(persistTimer)
  persistTimer = null
  imgContainers.clear()
  cleanupDrag()
})
</script>

<style scoped>
.code-view {
  height: 100%;
  display: flex;
  flex-direction: column;
  background: var(--bg-primary);
}

.code-view.empty {
  align-items: center;
  justify-content: center;
}

/* 预览区最大化：固定覆盖应用内容区（保留顶栏 / 状态栏可见），不改布局文档 */
.code-view.is-maximized {
  position: fixed;
  top: var(--toolbar-height, 44px);
  left: 0;
  right: 0;
  bottom: var(--statusbar-height, 24px);
  height: auto; /* 覆盖 .code-view 的 height:100%，让 top/bottom 决定高度 */
  z-index: 700;
  background: var(--bg-primary);
  box-shadow: 0 0 0 1px var(--border), 0 12px 40px rgba(0, 0, 0, 0.18);
}

/* 底部页签行：TabBar + 最大化按钮（按钮固定在最右，不参与页签溢出计算） */
.preview-tabbar-row {
  display: flex;
  align-items: stretch;
  flex-shrink: 0;
  height: var(--panel-header-height, 28px);
  background: var(--bg-secondary);
  border-top: 1px solid var(--border);
}
.preview-tabbar-row :deep(.tb-bar) {
  flex: 1;
  min-width: 0;
  border-top: none;
}
.preview-max-btn {
  flex-shrink: 0;
  width: 30px;
  display: flex;
  align-items: center;
  justify-content: center;
  border: none;
  border-left: 1px solid var(--border);
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
}
.preview-max-btn:hover,
.preview-max-btn.active {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.tab-panels {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.tab-panel {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.tab-panel.no-pad .code-body {
  padding: 0;
}

.code-header {
  display: flex;
  align-items: center;
  padding: 6px 16px;
  background: var(--bg-secondary);
  border-bottom: 1px solid var(--border);
  font-size: 13px;
  color: var(--text-secondary);
  flex-shrink: 0;
  gap: 8px;
}


.tree-selector {
  width: 180px;
  margin-right: 12px;
  flex-shrink: 0;
}

.file-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
  max-width: 260px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.file-type-tag {
  font-size: 10px;
  padding: 1px 6px;
  border-radius: 3px;
  background: var(--bg-surface);
  /* 10px 标签在 --bg-surface 上：text-muted 在 light/nord 只有 3.5~3.7:1，改用
     text-secondary（light 5.4:1 / nord 5.6:1 / dark 5.3:1）。 */
  color: var(--text-secondary);
  text-transform: uppercase;
  flex-shrink: 0;
}

.truncated-badge {
  font-size: 10px;
  padding: 1px 6px;
  border-radius: 3px;
  background: var(--warning, #e6a23c);
  color: var(--bg-primary);
  flex-shrink: 0;
}

.db-config-tag {
  flex-shrink: 0;
}

.source-toggle {
  display: inline-flex;
  gap: 2px;
  margin-left: auto;
  flex-shrink: 0;
}

.code-body {
  flex: 1;
  min-height: 0;
  padding: 8px;
  overflow: auto;
  display: flex;
  flex-direction: column;
}

.special-tab {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 12px 16px;
  background: var(--bg-primary);
}

.loading-state {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 40px 0;
  color: var(--text-muted);
  font-size: 13px;
}

.markdown-preview {
  flex: 1;
  min-height: 0;
  overflow: auto;
  /* 预览内容左右留 0.5em，避免文字贴边 */
  padding: 0 0.5em;
}

.source-code {
  flex: 1;
  min-height: 0;
  margin: 0;
  padding: 12px;
  overflow: auto;
  font-family: var(--font-mono, Consolas, monospace);
  font-size: 13px;
  line-height: 1.6;
  color: var(--text-primary);
  background: var(--bg-primary);
  white-space: pre-wrap;
  word-break: break-all;
}

.pdf-preview,
.html-preview {
  flex: 1;
  min-height: 0;
  width: 100%;
  border: none;
  background: var(--bg-surface);
}

.image-preview-area {
  flex: 1;
  min-height: 0;
  overflow: auto;
  display: flex;
  align-items: center;
  justify-content: center;
  position: relative;
  background: var(--bg-secondary);
  cursor: grab;
}

.image-preview-area:active {
  cursor: grabbing;
}

.preview-image {
  display: block;
  user-select: none;
  -webkit-user-drag: none;
}

.image-zoom-label {
  position: absolute;
  right: 10px;
  bottom: 10px;
  font-size: 12px;
  color: var(--text-muted);
  background: var(--bg-surface);
  padding: 2px 8px;
  border-radius: 3px;
  pointer-events: none;
}

.media-preview {
  max-width: 100%;
  margin: auto;
}

.file-preview-container {
  flex: 1;
  min-height: 0;
}

/* 代码预览左右半个字留白 */
.code-preview-pad {
  padding: 0 0.5em;
}

.unsupported-state {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--text-muted);
  font-size: 13px;
}

/* 加载失败占位态（R7-E-4）：与 .unsupported-state 同版式 */
.load-error-state {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--text-muted);
  font-size: 13px;
}

.empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--text-muted);
  font-size: 13px;
}

.empty-state .hint {
  font-size: 12px;
  color: var(--text-muted);
  opacity: 0.7;
}

.workspace-card {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  max-width: 560px;
  margin-top: 12px;
  padding: 12px 16px;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: var(--bg-secondary);
}

.workspace-card__label {
  font-size: 12px;
  color: var(--text-muted);
}

.workspace-card__path {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
  color: var(--text-secondary);
}

/* 浮动条：背景用主题强调色 token（原引用未定义 token `--accent-color` + 兜底 #409eff，
   恒落硬编码，白字仅 2.78:1；改 `--accent` + 主题最深文字色后三主题均 ≥4.5 */
.preview-selection-bar {
  position: fixed;
  z-index: 3000;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 10px;
  border-radius: 6px;
  background: var(--accent);
  color: var(--bg-primary);
  font-size: 12px;
  cursor: pointer;
  box-shadow: 0 2px 8px rgba(0, 0, 0, 0.2);
  user-select: none;
  white-space: nowrap;
}

.preview-selection-bar:hover {
  filter: brightness(1.08);
}
</style>

<!-- 拖拽幽灵层为运行时动态创建（无 scoped 属性），需全局样式 -->
<style>
.preview-drag-ghost {
  position: fixed;
  z-index: 3001;
  max-width: 320px;
  padding: 5px 10px;
  border-radius: 6px;
  background: var(--accent);
  color: var(--bg-primary);
  font-size: 12px;
  line-height: 1.5;
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.25);
  pointer-events: none;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transform: translate(6px, -8px);
  opacity: 0.92;
  font-family: var(--font-mono, Consolas, monospace);
}
</style>
