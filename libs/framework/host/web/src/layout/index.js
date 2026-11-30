/**
 * 自由布局容器 · 装配入口（UILAYOUT-1 §2 装配 / §7 P3⑤）。
 *
 * 职责（宿主侧唯一装配点）：
 *   1. 把**适配层**（区块注册表 / 命令落点 / 持久化 / i18n / 主题）与**机制层**
 *      （`layout-free/engine.js` 的大组件门面）接起来；
 *   2. `engine.install(app)` 注册 v-mq（宿主已装则复用）+ 去重组件（`LfIcon` / `LfSplitPanel`）
 *      + 装配全部 mq 订阅（UI 行为 / 编辑动作 / 运行期命令）；
 *   3. 暴露 `getLayoutEngine()` / `getLayoutPersist()` 供 `MainLayout` 读渲染树与落库。
 *
 * 调用时机（主仓 `main.js`）：`app.use(createPinia())` 与 `app.use(mqPlugin)` **之后**、`mount` 之前
 * —— mq 订阅会取用 Pinia store，且 v-mq 复用需要宿主指令已注册；调用前须先 `setHostDeps({...})`。
 *
 * ⚠️ 本模块 import 了 `.vue` → **不可**被 node:test 直接 import；单测请只引
 * `layout/{persist,profiles-core,i18n}.js`（均为叶子/纯模块）。
 */
import { createLayoutEngine } from '../layout-free/engine.js'
import { createLayoutTranslator, setLayoutTranslator } from './i18n.js'
import { createLayoutPersist } from './persist.js'
import { profileEditorSave, useProfileStore } from './profiles.js'
import {
  openTabs,
  toggleAreaVisible,
  openPanel,
  closePanel,
  togglePanel,
  hidePanel,
  showPanel,
  minimizePanel,
  maximizePanel,
  restorePanel,
  focusPanel,
  closeAllPanels,
} from '../layout-free/stores/actions.js'
import { panel } from '../layout-free/components/panel/index.js'
import { setLayoutDeps } from '../layout-free/deps.js'
import { EventNames } from '../events/event-names'
import { getHostDeps } from '../host-deps.js'
import mq from '../utils/mq.js'
import { dialog } from '../components/dialog/index.js'
import { Icon, icons, iconGroups } from '../components/icon/index.js'
import { SplitPanel } from '../components/split/index.js'

let engine = null
let persist = null

/**
 * 装配自由布局容器（幂等：重复调用返回同一实例）。
 * @param {import('vue').App} app 宿主 app（须已 `use(pinia)` / `use(mqPlugin)`）
 */
export function setupLayoutEngine(app) {
  if (engine) return engine

  // 业务清单由主仓注入（§2.22.2）：视图注册表工厂 / 布局落库桥 / 业务 i18n
  const deps = getHostDeps()

  // i18n：容器与适配层共用同一取值函数（命名空间 `layoutFree`）
  const translate = createLayoutTranslator(deps.i18n)
  setLayoutTranslator(translate)

  // 持久化桥（§3.9）：save → `gui.ui.save {layout:{free}}`；load → `gui.init-data` 的 layout 子对象
  const api = deps.layoutApi || {}
  persist = createLayoutPersist({ save: api.save, load: api.load })

  engine = createLayoutEngine({
    mq,
    views: typeof deps.views === 'function' ? deps.views(translate) : deps.views,
    persist,
    i18n: translate,
    /** 图标：复用宿主 `components/icon/icons.js`（name → svg 串），不引入 lucide-static（§3.1） */
    iconResolver: (name) => icons[name] || '',
    iconNames: Object.keys(icons),
    /** 图标分类（图标选择器按下拉分组；成员同上 `icons`） */
    iconGroups,
    /** 去重（§3.10）：图标 / 分栏复用宿主既有实现（注册为 `LfIcon` / `LfSplitPanel`） */
    components: { Icon, SplitPanel },
    /** 去重：复用宿主既有全局对话框服务（不再自建 DialogManager） */
    dialog,
    /** 宿主前端状态注册表（阶段1）：layout-free 变量 key 从它动态生成 / 读写。 */
    state: deps.state,
    /** 布局运行态通知（layout v10）：MQ `layout-state`，作用域 instance（同项目跨窗口）。 */
    stateNotify: (kind, payload) => mq.emit(EventNames.layoutState, { kind, ...(payload || {}) }),
  })
  engine.install(app)

  // 浮层面板（Panel）：拿宿主 app 上下文 —— 面板内容经 `<LfViewHost>` 挂载，
  // 视图内用到的全局组件（`LfIcon` 等）需要 appContext 才能解析。
  panel.setApp(app)

  // 布局档案（UILAYOUT-2 / WIN-026）：编辑器保存钩子（档案动作由宿主组件直调）
  setLayoutDeps({ editorSaveHook: profileEditorSave })

  // 诊断/联调入口（非业务 API；不参与任何逻辑）
  // actions：G-89 起内部命令不再经 `lf-*` MQ 主题 → 回归用例（GUI 黑盒）需可直调域动作；
  // 与 `profiles.apply` 同口径，仅暴露「运行态」动作（不含设计态编辑）。
  if (typeof window !== 'undefined') {
    window.__ckLayout = {
      engine,
      persist,
      profiles: useProfileStore(),
      panel,
      actions: {
        openTabs,
        toggleAreaVisible,
        openPanel,
        closePanel,
        togglePanel,
        hidePanel,
        showPanel,
        minimizePanel,
        maximizePanel,
        restorePanel,
        focusPanel,
        closeAllPanels,
      },
    }
  }
  return engine
}

/** 已装配的容器实例（未装配 → null）。 */
export function getLayoutEngine() {
  return engine
}

/** 已装配的持久化桥（未装配 → null）。 */
export function getLayoutPersist() {
  return persist
}

/** 浮层面板服务（无蒙板浮层，内容经 `<LfViewHost>` 挂载；API 与 `dialog` 同形）。 */
export { panel }
