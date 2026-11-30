/**
 * 平台基座自用事件通道名（framework 分片）。
 *
 * 口径（TOPO-1 §2.22.3）：framework **只保留自用键** —— 窗口 chrome（frameless move/resize）、
 * 对话框开关、通用页签右键菜单、唯一通道名；业务主题（llm / tool / data / session / 预览区…）
 * **一律留主仓**。主仓 `src/frontend/src/events/event-names.js` 以
 * `{ ...FrameworkEventNames, ...业务键 }` 合成对外唯一的 `EventNames`（字面量值逐字不变）。
 *
 * 值必须与 Go 侧 `framework/host/src/core/msgkeys` 生成结果一致；漂移由主仓
 * `test/frameworkShardParity.test.js` 断言。
 */
export const FrameworkEventNames = {
  // 唯一通道名（Go 所有消息经 EventBus 广播到该通道；前端 mq.js 只订阅它）
  channelMsg: 'msg',

  // ── 对话框（通用控件 DialogShell / Messagebox 使用）──
  dialogClose: 'dialog-close',

  // ── 通用页签右键菜单（components/tabs/TabBar.vue）──
  tabCtxThis: 'tab-ctx-this',
  tabCtxRight: 'tab-ctx-right',
  tabCtxOthers: 'tab-ctx-others',
  tabCtxAll: 'tab-ctx-all',

  // ── 窗口 chrome（ChonkTopBar / WindowControls / WindowResizeHandles）──
  windowToggle: 'window-toggle',
  guiWindowStatus: 'gui.window.status', // 统一窗口控制/查询：payload {command: null|'minimize'|'maximize'|'close'}
  guiWindowResize: 'gui.window.resize', // frameless 主窗口边缘命中 → 宿主 StartResize(HT*)（61 §1）
  windowMaximizedChanged: 'window-maximized-changed', // 后端执行最大化后广播，同步按钮图标

  // ── 布局运行态观察（v10，2026-11-30；framework `layout/index.js` 的 `stateNotify` 发出）──
  layoutState: 'layout-state',
}

/** framework 内部引用别名（等价于 FrameworkEventNames）。 */
export const EventNames = FrameworkEventNames
