/**
 * Panel（浮层面板）缺省选项与层级常量。
 *
 * 与对话框的区别（产品口径）：
 *   · **无蒙板**：面板打开时底层照常可交互（看信息 / 操作 / 同时聊天）；
 *   · **点外部不关闭**：只有标题栏 ✕ / API `close()` 才销毁；
 *   · **激活即置顶**：点击面板任意位置 → 该面板升到其他面板之上（z-order 由 PanelManager 统一分配）；
 *   · **最小化 = 坍缩为 10em × 1.2em 标题条**（保留在原位置；点标题条还原）。
 *
 * 层级：面板压在抽屉（1401）/ 内容设置（1500）之上，但低于宿主对话框（2000+）——
 * 模态对话框始终是最后一道交互层。
 */
export const PANEL_Z_BASE = 1600

/** z-order 斜率上限（1600 + 300 = 1900，仍低于宿主对话框 2000+） */
export const PANEL_Z_SPAN = 300

/** 最小化标题条尺寸（`em`，按面板自身 font-size 计算） */
export const PANEL_MINIMIZED_WIDTH = '10em'
export const PANEL_MINIMIZED_HEIGHT = '1.2em'

export const DefaultPanelOptions = {
  /** 标题栏文字 */
  title: '',
  /** 初始尺寸（number = px；也接受 CSS 长度字符串） */
  width: 480,
  height: 360,
  /** 初始位置；缺省 → 按打开顺序级联 */
  x: null,
  y: null,
  /** 尺寸下限（缩放 / setSize 生效） */
  minWidth: 240,
  minHeight: 120,
  /** 尺寸上限（可选；缺省只受视口约束） */
  maxWidth: null,
  maxHeight: null,
  /** 是否允许拖拽右下 / 四边缩放 */
  resizable: true,
  /** 是否允许拖标题栏移动 */
  draggable: true,
  minimizable: true,
  maximizable: true,
  closable: true,
  /** 附加 class（主题 / 业务定制） */
  className: '',
}