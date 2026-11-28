/**
 * ChonkPilot 平台基座前端机制包 · 公开出口。
 *
 * 主仓（应用侧）只从 `@ckfw`（vite alias → 本包 `src/`）取机制与注册方法：
 *   - 装配：`setHostDeps` / `setupLayoutEngine` / `getLayoutEngine` / `getLayoutPersist`
 *   - 通信：`mq`（default）/ `mqPlugin`
 *   - 通用控件：`dialog` / `DialogShell` / `Icon` / `icons` / `SplitPanel`
 *   - 窗口 chrome：`ChonkTopBar` / `WindowControls` / `WindowResizeHandles`
 *   - 日志窗口：`LogView`
 *   - 常量：`EventNames`（framework 分片）/ `GuiWindowResizeKeys`
 *
 * 业务清单（视图注册表 / 命令落点 / 业务 i18n / 业务 API）**不进本包**，由主仓注入。
 */
export { default as mq, mqPlugin } from './utils/mq.js'
export { currentInstanceId } from './utils/instanceState.js'

// 插件 iframe 受控 mq 入口（PLUGIN-UI-1）：插件页 `window.top.ckMq.new(window)`。
export { createCkMq, installGlobalCkMq } from './plugin-ui/ckMq.js'

export { dialog } from './components/dialog/index.js'
export { default as DialogShell } from './components/dialog/DialogShell.vue'
export { Icon, icons } from './components/icon/index.js'
export { SplitPanel } from './components/split/index.js'
export { default as TabBar } from './components/tabs/TabBar.vue'
export { default as EmptyState } from './components/common/EmptyState.vue'

export { default as ChonkTopBar } from './layout/ChonkTopBar.vue'
export { default as WindowControls } from './layout/bar-views/WindowControls.vue'
export { default as WindowResizeHandles } from './components/shell/WindowResizeHandles.vue'
export { default as LogView } from './views/log/LogView.vue'

export { setupLayoutEngine, getLayoutEngine, getLayoutPersist } from './layout/index.js'
export { createLayoutTranslator, setLayoutTranslator, lfT } from './layout/i18n.js'
export {
  createLayoutPersist,
  extractFreeDoc,
  applyDocToConfig,
  defaultLayoutDoc,
  parseFreeDoc,
  toFreeString,
} from './layout/persist.js'
export {
  useProfileStore,
  createLayoutProfile,
  switchLayoutProfile,
  editLayoutProfile,
  renameLayoutProfile,
  deleteLayoutProfile,
  restoreLayoutProfile,
  openNewLayoutDialog,
  profileEditorSave,
} from './layout/profiles.js'

export { setHostDeps, getHostDeps } from './host-deps.js'
export { FrameworkEventNames, EventNames } from './events/event-names.js'
export { GuiWindowResizeKeys } from './events/msgkeys.js'
