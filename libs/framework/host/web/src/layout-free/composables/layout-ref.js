/**
 * 命名布局引用（`layoutId`）的渲染解析。
 *
 * 数据语义（v10）：
 *   · 节点（split / leaf）、页签、抽屉都可带 `layoutId`，内容 = 该子布局的根；
 *   · 每处引用 XOR 自带内容（split 的 children / leaf 的 view·tabs / tab 的 viewKey）；
 *   · 同一个子布局至多被引用一次（校验保证），但渲染层仍须防环兜底
 *     （存量文档 / 手工改 JSON 可能绕过编辑器校验）。
 *
 * 解析来源：设计态取 `draft`（编辑器预览所见即所存），运行态取 `live`
 * （结构取 live、背景取 draft，与 `renderLayoutRoot` 同一口径）。
 */
import { useConfigStore } from '../stores/config'

/** 载荷链最大深度（与 utils/layout.js 的校验上限同口径） */
export const MAX_LAYOUT_REF_DEPTH = 32

/** 在一个 setup 内使用：返回 (layoutId) => 布局根 | null */
export function useLayoutRefRoot(design) {
  const config = useConfigStore()
  return (layoutId) => {
    if (!layoutId) return null
    const root = design
      ? config.draftLayoutRoot(layoutId)
      : config.renderLayoutRoot(layoutId)
    return root || null
  }
}

/**
 * 子布局显示名（页签/编辑器展示用）：`layouts[id].name`，找不到 → id 本身。
 * @param {object} doc live 或 draft 配置
 */
export function layoutDisplayName(doc, layoutId) {
  if (!layoutId) return ''
  const entry = doc?.layouts?.[layoutId]
  return entry?.name || layoutId
}