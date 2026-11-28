/**
 * 宿主依赖注入（framework/host/web 的**唯一**外部耦合点）。
 *
 * 铁律（TOPO-1 §2.22.2）：依赖方向 **主仓 → framework 单向**。framework 不得 import
 * 主仓的 `views/**`、`api/**`、`plugins/i18n`、`layout/views.registry.js`；这些一律由主仓
 * `main.js`（composition root）经 `setHostDeps({...})` 注入。
 *
 * 缺省行为（未注入，仅 standalone / 单测场景）：
 *   - `i18n`        → 恒等（`t(key)` 返回 key）；
 *   - `views`       → 空注册表（无 view 可渲染）；
 *   - `layoutApi`   → 不落库（save/load 为空操作）；
 *   - 其余组件/钩子 → 调用方自行降级（不抛错）。
 */
const state = {
  /** 宿主 vue-i18n 实例（`{ global: { t } }`）；通用控件（MessageBox）取 `global.t` */
  i18n: null,
  /**
   * view 注册表工厂：`(translate) => registry`
   * registry = `{ definitions: [{key,label,icon,mode,host,designable}], resolve(key) }`
   */
  views: null,
  /** 布局落库桥：`{ load(): Promise<doc|null>, save(doc): Promise<{ok}|{ok:false,error}> }` */
  layoutApi: null,
  /** 「新建布局」对话框组件（业务 bar-views/LayoutNewDialog.vue） */
  layoutNewDialog: null,
  /** 顶栏动作装配：`{ install(): () => void }`（业务 layout/barActions.js） */
  barActions: null,
  /**
   * 前端状态注册表（阶段1）：`{ definitions(), ref(key), getSync(key), set(key, value),
   * listStateKeys(), onChange(key, cb) }`。
   * 由主仓 `main.js` 注入（`state: ckStore`）→ `layout-free/stores/keys.js` 动态生成变量清单。
   */
  state: null,
}

/** 注入依赖（只覆盖显式传入的非空项）。 */
export function setHostDeps(deps = {}) {
  for (const [key, value] of Object.entries(deps)) {
    if (value === undefined) continue
    state[key] = value
  }
  return state
}

export function getHostDeps() {
  return state
}

/** 通用控件文案：未注入 i18n → 返回 key 本身（不抛错）。 */
export function hostT(key, params) {
  const g = state.i18n && state.i18n.global
  return g && typeof g.t === 'function' ? g.t(key, params || {}) : key
}
