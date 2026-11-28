/**
 * 浮层面板（Panel）几何计算 —— 叶子模块（零依赖，可直跑单测）。
 *
 * 口径（照 `components/dialog/DialogShell.vue` 的拖拽 / 缩放体验，按面板场景收敛）：
 *   · 移动：横向允许左右部分出界，但至少保留 `PANEL_VISIBLE_EDGE` 可见；纵向保证标题栏
 *     （拖拽把手）始终可见，避免面板「拖丢了」；
 *   · 缩放：八向（n/s/e/w/ne/nw/se/sw）；西 / 北侧缩放同时改坐标，保证对边不动；
 *   · 初始位置：调用方给 x/y → 只做视口内 clamp（首帧完整可见）；未给 → 级联偏移。
 */

/** 初始位置缺省边距（px） */
export const PANEL_MARGIN = 8

/** 移动时至少保留的可见边（px）：横向用于拖回，纵向用于标题栏 */
export const PANEL_VISIBLE_EDGE = 60

/** 级联步长（px）：第 n 个面板相对基准位置的偏移 */
export const PANEL_CASCADE_STEP = 28

function num(v, fallback = 0) {
  const n = Number(v)
  return Number.isFinite(n) ? n : fallback
}

function clamp(v, lo, hi) {
  return Math.min(Math.max(v, lo), hi)
}

function viewportSize(viewport) {
  return {
    width: Math.max(0, num(viewport?.innerWidth)),
    height: Math.max(0, num(viewport?.innerHeight)),
  }
}

/**
 * 初始左上角：x/y 给了就用（视口内 clamp），没给按打开顺序级联。
 *
 * @param {object} p
 * @param {number} [p.x] 初始左（未给 = 级联）
 * @param {number} [p.y] 初始上（未给 = 级联）
 * @param {number} [p.width] 声明宽（用于「完整可见」clamp）
 * @param {number} [p.height] 声明高
 * @param {{innerWidth:number,innerHeight:number}} p.viewport 视口
 * @param {number} [p.cascadeIndex] 同时打开的面板序号（0 起）
 * @returns {{x:number,y:number}}
 */
export function resolveInitialPosition({ x, y, width, height, viewport, cascadeIndex = 0 }) {
  const vp = viewportSize(viewport)
  const w = Math.max(1, num(width, 480))
  const h = Math.max(1, num(height, 360))
  const step = (Math.max(0, num(cascadeIndex)) % 8) * PANEL_CASCADE_STEP
  const fallbackX = PANEL_MARGIN + 40 + step
  const fallbackY = PANEL_MARGIN + 56 + step

  const hasX = x != null && x !== '' && Number.isFinite(Number(x))
  const hasY = y != null && y !== '' && Number.isFinite(Number(y))
  const left = hasX ? num(x) : fallbackX
  const top = hasY ? num(y) : fallbackY

  // 初始态要求完整可见（拖拽后允许部分出界）；面板比视口还大时贴左上。
  const maxX = Math.max(0, vp.width - Math.min(w, vp.width))
  const maxY = Math.max(0, vp.height - Math.min(h, vp.height))
  return { x: clamp(left, 0, maxX), y: clamp(top, 0, maxY) }
}

/**
 * 拖拽后的坐标 clamp（部分出界可接受，但不能完全丢失）。
 *
 * @param {object} p
 * @param {number} p.x 目标左
 * @param {number} p.y 目标上
 * @param {number} p.width 当前宽（实测）
 * @param {number} p.height 当前高（实测）
 * @param {{innerWidth:number,innerHeight:number}} p.viewport
 * @returns {{x:number,y:number}}
 */
export function clampMove({ x, y, width, height, viewport }) {
  const vp = viewportSize(viewport)
  const w = Math.max(0, num(width))
  const minX = -(w - PANEL_VISIBLE_EDGE)
  const maxX = Math.max(minX, vp.width - PANEL_VISIBLE_EDGE)
  const maxY = Math.max(0, vp.height - PANEL_VISIBLE_EDGE)
  return { x: clamp(num(x), minX, maxX), y: clamp(num(y), 0, maxY) }
}

/**
 * 八向缩放：返回新的 { x, y, width, height }。
 *
 * `dir` 含 'e' → 右边界动；含 'w' → 左边界动（宽与 x 反向）；'n'/'s' 同理。
 * 尺寸上限 = 视口剩余空间（不允许拖出窗口），下限 = minWidth / minHeight。
 *
 * @param {object} p
 * @param {'n'|'s'|'e'|'w'|'ne'|'nw'|'se'|'sw'} p.dir
 * @param {number} p.x 起始左
 * @param {number} p.y 起始上
 * @param {number} p.width 起始宽（实测）
 * @param {number} p.height 起始高（实测）
 * @param {number} p.dx 鼠标横向位移
 * @param {number} p.dy 鼠标纵向位移
 * @param {number} [p.minWidth] 最小宽
 * @param {number} [p.minHeight] 最小高
 * @param {{innerWidth:number,innerHeight:number}} p.viewport
 * @returns {{x:number,y:number,width:number,height:number}}
 */
export function computeResize({ dir, x, y, width, height, dx, dy, minWidth = 0, minHeight = 0, viewport }) {
  const vp = viewportSize(viewport)
  const d = String(dir || 'se')
  const minW = Math.max(0, num(minWidth))
  const minH = Math.max(0, num(minHeight))
  let left = num(x)
  let top = num(y)
  let w = Math.max(0, num(width))
  let h = Math.max(0, num(height))

  if (d.includes('e')) {
    const maxW = Math.max(minW, vp.width - left)
    w = clamp(w + num(dx), Math.min(minW, maxW), maxW)
  }
  if (d.includes('w')) {
    const right = left + w
    const maxW = Math.max(minW, right)
    w = clamp(w - num(dx), Math.min(minW, maxW), maxW)
    left = right - w
  }
  if (d.includes('s')) {
    const maxH = Math.max(minH, vp.height - top)
    h = clamp(h + num(dy), Math.min(minH, maxH), maxH)
  }
  if (d.includes('n')) {
    const bottom = top + h
    const maxH = Math.max(minH, bottom)
    h = clamp(h - num(dy), Math.min(minH, maxH), maxH)
    top = bottom - h
  }

  return { x: left, y: top, width: w, height: h }
}