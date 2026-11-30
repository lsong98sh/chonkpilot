/**
 * 宿主侧视图装配点（UIREG-1）：内置视图与插件视图**共用同一条注册 API**（`registerViews`）。
 *
 * 分层（UILAYOUT-1 §2）：
 *   - 元数据（key / label / icon / host / designable …）在 `view-definitions.js`（纯数据）；
 *   - 组件注册 / 解析的**唯一实现**在 `view-registry.js`（纯模块，`registerViews` → `resolve`）；
 *   - 本文件只做**宿主装配**：把真实 `.vue` 组件按 key 交给注册表，并把插件视图
 *     （`plugin:<id>:<view>`，iframe 承载）接到同一 API。**不再有静态组件映射表**。
 *
 * 新增区块 = `view-definitions.js` 加一条元数据 + 这里 `registerViews` 加一条
 * `{ key, component }`；新增插件视图 = 插件 manifest 的 `ui.views`（随 exe 内嵌，经 `plugin.hello` 上报；无需改本文件）。
 */
import { defineAsyncComponent, defineComponent, h } from 'vue'
import WorkspaceTree from '../views/workdirs/WorkspaceTree.vue'
import FileTree from '../views/filetree/FileTree.vue'
import SessionsPane from '../views/sessions/SessionsPane.vue'
import MemoryPane from '../views/filetree/MemoryPane.vue'
import ExtensionsPane from '../views/extensions/ExtensionsPane.vue'
import ExtResourceView from '../views/extensions/ExtResourceView.vue'
import ExtSkillView from '../views/extensions/ExtSkillView.vue'
import ExtToolView from '../views/extensions/ExtToolView.vue'
import ExtPromptView from '../views/extensions/ExtPromptView.vue'
import ExtAgentView from '../views/extensions/ExtAgentView.vue'
import WorkspaceContent from '../views/workspace/WorkspaceContent.vue'
import SessionTree from '../views/tasks/SessionTree.vue'
import SessionChat from '../views/tasks/SessionChat.vue'
import TaskDetailSlot from './views/TaskDetailSlot.vue'
import DslStepsSlot from './views/DslStepsSlot.vue'
import SearchBoxView from './bar-views/SearchBoxView.vue'
import RecentDirsView from './bar-views/RecentDirsView.vue'
import ChromeWarnView from './bar-views/ChromeWarnView.vue'
import MemoryTokenView from './bar-views/MemoryTokenView.vue'
import QueueStatusView from './bar-views/QueueStatusView.vue'
import LangSwitcherView from './bar-views/LangSwitcherView.vue'
import LayoutProfilesView from './bar-views/LayoutProfilesView.vue'
import CkStoreView from './bar-views/CkStoreView.vue'
import MemoryStatusView from './bar-views/MemoryStatusView.vue'
import CompressStatusView from './bar-views/CompressStatusView.vue'
import MemoryStatusDetail from '../views/status/MemoryStatusDetail.vue'
import CompressStatusDetail from '../views/status/CompressStatusDetail.vue'
import PluginPageHost from '../../packages/plugin-ui/src/PluginPageHost.vue'
import {
  createViewRegistry,
  registerPluginViews as registerPluginViewsWith,
  registerViews,
  registeredViewKeys,
  unregisterPluginViews,
} from './view-registry.js'

export { VIEW_DEFINITIONS, definitionOf, hostOf } from './view-definitions.js'
export { createViewRegistry, registeredViewKeys, unregisterPluginViews }

/** 预览区：与既有 `MainLayout.vue` 同口径（懒加载 CodeView，不改变既有分包）。 */
const PreviewView = defineAsyncComponent(() => import('../views/codeview/CodeView.vue'))

/*
 * 内置视图注册（与 `view-definitions.js` 的元数据 key 一一对应）。
 * 带 props 需求的区块经 `layout/views/*Slot.vue` 适配壳转发（容器的 `viewRef.params` → 组件 props）；
 * 栏视图条目（`host:'bar'`，UILAYOUT-1 §3.4 / §7 P4①）在 `layout/bar-views/` 下。
 */
registerViews([
  // ── 布局区块（左侧导航 5 视图 + 右侧主区）──
  { key: 'workspace', component: WorkspaceTree },
  { key: 'filetree', component: FileTree },
  { key: 'sessions', component: SessionsPane },
  { key: 'memory', component: MemoryPane },
  { key: 'extensions', component: ExtensionsPane },
  { key: 'ext-resource', component: ExtResourceView },
  { key: 'ext-skill', component: ExtSkillView },
  { key: 'ext-tool', component: ExtToolView },
  { key: 'ext-prompt', component: ExtPromptView },
  { key: 'ext-agent', component: ExtAgentView },
  { key: 'preview', component: PreviewView },
  { key: 'chat', component: WorkspaceContent },
  { key: 'session-tree', component: SessionTree },
  { key: 'session-chat', component: SessionChat },
  { key: 'task-detail', component: TaskDetailSlot },
  { key: 'dsl-steps', component: DslStepsSlot },
  // ── 栏视图条目（P4①）──
  { key: 'search', component: SearchBoxView },
  { key: 'recent-dirs', component: RecentDirsView },
  { key: 'chrome-warn', component: ChromeWarnView },
  { key: 'memory-token', component: MemoryTokenView },
  { key: 'queue-status', component: QueueStatusView },
  { key: 'memory-status', component: MemoryStatusView },
  { key: 'compress-status', component: CompressStatusView },
  { key: 'lang-switcher', component: LangSwitcherView },
  { key: 'layout-profiles', component: LayoutProfilesView },
  { key: 'ck-store', component: CkStoreView },
  // ── 长任务详情页（STB-1；索引进度已归插件 codegraph，见 PLUGIN-UI-2）──
  { key: 'status-memory', component: MemoryStatusDetail },
  { key: 'status-compress', component: CompressStatusDetail },
], 'builtin')

/** 插件 iframe view 的组件工厂（`PluginPageHost` 适配壳，与内置视图同一注册 API）。 */
function pluginViewComponent({ plugin, view, entry }) {
  return defineComponent({
    name: `PluginView_${plugin.id}_${view.id}`,
    render() {
      return h(PluginPageHost, {
        pluginId: plugin.id,
        pageId: view.id,
        entry,
        title: view.title || '',
      })
    },
  })
}

/** 注册/覆盖一个插件的全部 iframe view（`plugin:<id>:<view>`）。幂等：同 id 先卸载再注册。 */
export function registerPluginViews(plugin) {
  registerPluginViewsWith(plugin, pluginViewComponent)
}
