/**
 * 尺寸表达式（统一能力，2026-11-30）。
 *
 * 需求：所有高度/尺寸配置值支持 `px / em / rem / auto / fit-content`（宽度类另保留既有 `N%`）。
 *
 * 存储形态（规范化后）：
 *   - 数字            → px（历史兼容）
 *   - `"12px"|"12em"|"12rem"|"50%"|"auto"|"fit-content"`
 *
 * 渲染：直接用 `sizeToCss()` 生成 CSS 值；需要参与布局计算（占比/clamp）时用
 * `sizeToPx()` 换算：px/em/rem 可静态换算；auto/fit-content 返回 fallback，
 * 由调用方以 ResizeObserver 实测值覆盖（见 MainLayout / bar 渲染）。
 */

const LEN_RE = /^\s*(\d+(?:\.\d+)?)(px|em|rem)?\s*$/i

export const SIZE_UNITS = ['px', 'em', 'rem', 'auto', 'fit-content']

/** 根字号（em/rem 换算基准；SSR/测试无 document → 16） */
export function rootFontSize() {
  if (typeof document === 'undefined' || !document.documentElement) return 16
  const v = parseFloat(getComputedStyle(document.documentElement).fontSize)
  return Number.isFinite(v) && v > 0 ? v : 16
}

/**
 * 解析尺寸表达式。
 * @returns {{kind:'px'|'em'|'rem'|'percent'|'auto'|'fit'|'invalid', n?:number}}
 */
export function parseSize(value) {
  if (typeof value === 'number') {
    return Number.isFinite(value) && value >= 0 ? { kind: 'px', n: value } : { kind: 'invalid' }
  }
  if (typeof value !== 'string') return { kind: 'invalid' }
  const s = value.trim().toLowerCase()
  if (s === 'auto') return { kind: 'auto' }
  if (s === 'fit-content') return { kind: 'fit' }
  if (s.endsWith('%')) {
    const n = Number(s.slice(0, -1))
    return Number.isFinite(n) && n >= 0 ? { kind: 'percent', n } : { kind: 'invalid' }
  }
  const m = LEN_RE.exec(s)
  if (!m) return { kind: 'invalid' }
  const n = Number(m[1])
  if (!Number.isFinite(n) || n < 0) return { kind: 'invalid' }
  const unit = (m[2] || 'px').toLowerCase()
  return { kind: unit === 'em' ? 'em' : unit === 'rem' ? 'rem' : 'px', n }
}

/** 规范化：非法 → fallback；数字保留为数字（历史兼容），字符串保留单位。 */
export function normalizeSize(value, {
  fallback = 'auto', allowPercent = false, allowAuto = true, allowFit = true,
} = {}) {
  const p = parseSize(value)
  if (p.kind === 'invalid') return fallback
  if (p.kind === 'percent' && !allowPercent) return fallback
  if (p.kind === 'auto' && !allowAuto) return fallback
  if (p.kind === 'fit' && !allowFit) return fallback
  if (p.kind === 'px' && typeof value === 'number') return p.n
  if (p.kind === 'px') return p.n === 0 ? 0 : `${p.n}px`
  if (p.kind === 'percent') return `${p.n}%`
  if (p.kind === 'em') return `${p.n}em`
  if (p.kind === 'rem') return `${p.n}rem`
  return p.kind === 'auto' ? 'auto' : 'fit-content'
}

/** 规范值 → CSS 值（0/数字 → px；auto/fit-content 原样） */
export function sizeToCss(value, fallback = 'auto') {
  const p = parseSize(value)
  if (p.kind === 'invalid') return fallback
  if (p.kind === 'auto') return 'auto'
  if (p.kind === 'fit') return 'fit-content'
  if (p.kind === 'percent') return `${p.n}%`
  if (p.kind === 'em') return `${p.n}em`
  if (p.kind === 'rem') return `${p.n}rem`
  return `${p.n}px`
}

/** 规范值 → 像素（em/rem 按根字号；auto/fit/percent → fallback） */
export function sizeToPx(value, fallback = 0, rootPx = rootFontSize()) {
  const p = parseSize(value)
  if (p.kind === 'px') return p.n
  if (p.kind === 'em') return p.n * rootPx
  if (p.kind === 'rem') return p.n * rootPx
  return fallback
}

/** 是否内容驱动（auto/fit-content） */
export function isContentSize(value) {
  const k = parseSize(value).kind
  return k === 'auto' || k === 'fit'
}

/**
 * 栏厚度（父容器需要的像素值）：
 *   显式 px/em/rem → 精确值（≤0 视为非法）；
 *   auto / fit-content / 非法 / 百分比 → `fallbackPx`（由实测/主题兜底）。
 */
export function barThicknessPx(size, fallbackPx) {
  const p = parseSize(size)
  if (p.kind !== 'px' && p.kind !== 'em' && p.kind !== 'rem') return fallbackPx
  const px = sizeToPx(size, fallbackPx)
  return Number.isFinite(px) && px > 0 ? px : fallbackPx
}

/* ── 编辑器拆分 / 合成（数值输入 + 单位下拉，与存储形态同一口径）──────
 *
 * `sizeParts()` → { num, unit }：unit ∈ px | em | rem | % | auto | fit-content。
 * `sizeFromParts()` → 存储值：px 存数字（历史兼容），%、em、rem 存字符串，
 *   auto / fit-content 存关键字；空 / 非法 → null（调用方删字段）。
 */
export function sizeParts(value) {
  const p = parseSize(value)
  if (p.kind === 'invalid') return { num: '', unit: 'px' }
  if (p.kind === 'auto') return { num: '', unit: 'auto' }
  if (p.kind === 'fit') return { num: '', unit: 'fit-content' }
  return { num: p.n > 0 ? p.n : '', unit: p.kind === 'percent' ? '%' : p.kind }
}

export function sizeFromParts(num, unit) {
  if (unit === 'auto' || unit === 'fit-content') return unit
  const n = Number(num)
  if (!Number.isFinite(n) || n <= 0) return null
  if (unit === '%') return `${Math.round(n)}%`
  if (unit === 'em' || unit === 'rem') return `${n}${unit}`
  return Math.round(n)
}