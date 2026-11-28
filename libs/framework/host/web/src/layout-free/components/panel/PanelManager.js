/**
 * Panel（浮层面板）命令式管理器 —— 用法与宿主 `dialog` 对齐：
 *
 *   const handle = panel.showView({ viewKey: 'memoryStatus' }, { title, x, y, width, height })
 *   handle.minimize() / handle.maximize() / handle.restore()
 *   handle.hide()     / handle.show()          // 隐藏保留实例（view 不卸载）
 *   handle.focus()                             // 提到其他面板之上
 *   handle.close()                             // 销毁（view 卸载）
 *
 * 与 DialogManager 的差异：
 *   · **没有蒙板**，点击面板外部不关闭；
 *   · z-order 由本管理器统一分配：点击哪个面板，哪个就排到栈顶（`raise`）；
 *   · 面板内容是 **view**（`LfViewHost` 非池化挂载，同 dialog 口径），也可 `showContent` 传组件。
 *
 * 层级区间 `[PANEL_Z_BASE, PANEL_Z_BASE + PANEL_Z_SPAN]`：高于抽屉 / 内容设置编辑器，
 * 低于宿主对话框（2000+）。
 */
import { h, reactive, render } from 'vue'
import LfPanelShell from './LfPanelShell.vue'
import LfViewHost from '../../views/LfViewHost.vue'
import { DefaultPanelOptions, PANEL_Z_BASE, PANEL_Z_SPAN } from './panelOptions'
import { viewLabel } from '../../config/views'
import { resolveInitialPosition } from '../../utils/panelGeometry'

function callSafely(fn, arg, label) {
  if (typeof fn !== 'function') return
  try {
    fn(arg)
  } catch (e) {
    console.warn(`[PanelManager] ${label} 回调异常：`, e)
  }
}

export class PanelManager {
  constructor() {
    /** id -> { container, shellRef, closeHooks, events } */
    this.panels = new Map()
    /** 自底向上的 z-order（末尾 = 栈顶） */
    this.order = []
    this.seq = 0
    /** 宿主 app 上下文（缺省 → 视图内的全局组件（如 LfIcon）解析不到；装配层应调用 setApp） */
    this.mainContext = null
  }

  /** 注入宿主 Vue app 上下文（幂等；须在首次 show 前调用）。 */
  setApp(app) {
    this.mainContext = (app && app._context) || null
    return this
  }

  /**
   * 打开一个「view 面板」。
   * @param {string|{viewKey:string,instanceKey?:string,params?:object,label?:string}} viewRef
   * @param {object} [options] 见 `DefaultPanelOptions`
   * @param {object} [events] { onClosed, onHidden, onShown, onMinimize, onMaximize, onRestore, onMove, onResize, onActivate }
   * @returns {object|null} 面板句柄
   */
  showView(viewRef, options = {}, events = {}) {
    const ref = typeof viewRef === 'string' ? { viewKey: viewRef } : viewRef || {}
    if (!ref.viewKey) {
      console.warn('[PanelManager] showView 缺少 viewKey')
      return null
    }
    const normalized = {
      viewKey: ref.viewKey,
      instanceKey: ref.instanceKey ?? null,
      params: ref.params ?? {},
      label: ref.label ?? '',
    }
    const merged = {
      ...options,
      title: options.title || normalized.label || viewLabel(normalized.viewKey),
    }
    return this._create(() => h(LfViewHost, { viewRef: normalized, pooled: false }), merged, events)
  }

  /** `showView` 的别名（与 dialog.show 的直觉对齐；内容必须是 view 引用）。 */
  show(viewRef, options = {}, events = {}) {
    return this.showView(viewRef, options, events)
  }

  /**
   * 打开任意组件的面板（宿主自定义内容；不参与视图池）。
   * @param {import('vue').Component} component
   * @param {object} [props]
   */
  showContent(component, props = {}, options = {}, events = {}) {
    if (!component) {
      console.warn('[PanelManager] showContent 缺少组件')
      return null
    }
    return this._create(() => h(component, props || {}), { ...options }, events)
  }

  _create(contentFactory, options, events) {
    const id = `lfpanel_${(this.seq += 1)}`
    const reactiveOptions = reactive({ ...DefaultPanelOptions, ...options })

    const width = Number(reactiveOptions.width)
    const height = Number(reactiveOptions.height)
    const pos = resolveInitialPosition({
      x: reactiveOptions.x,
      y: reactiveOptions.y,
      width: Number.isFinite(width) ? width : 480,
      height: Number.isFinite(height) ? height : 360,
      viewport: { innerWidth: window.innerWidth, innerHeight: window.innerHeight },
      cascadeIndex: this.panels.size,
    })

    const container = document.createElement('div')
    container.id = id
    container.className = 'lf-panel-root'
    document.body.appendChild(container)

    const vnode = h(
      LfPanelShell,
      {
        panelId: id,
        options: reactiveOptions,
        initialX: pos.x,
        initialY: pos.y,
        onActivate: () => {
          this.raise(id)
          callSafely(events.onActivate, { id }, 'onActivate')
        },
        onClose: () => this.close(id),
        onHide: () => callSafely(events.onHidden, { id }, 'onHidden'),
        onShow: () => callSafely(events.onShown, { id }, 'onShown'),
        onMinimize: () => callSafely(events.onMinimize, { id }, 'onMinimize'),
        onMaximize: () => callSafely(events.onMaximize, { id }, 'onMaximize'),
        onRestore: () => callSafely(events.onRestore, { id }, 'onRestore'),
        onMove: (rect) => callSafely(events.onMove, { id, ...rect }, 'onMove'),
        onResize: (rect) => callSafely(events.onResize, { id, ...rect }, 'onResize'),
      },
      { default: contentFactory },
    )
    if (this.mainContext) vnode.appContext = this.mainContext
    render(vnode, container)

    // 根级 render 时函数 ref 的 owner 为 null → 与 DialogManager 同法从 vnode 取 exposed
    const shellRef = (container._vnode && container._vnode.component && container._vnode.component.exposed) || null
    const closeHooks = typeof events.onClose === 'function' ? [events.onClose] : []
    this.panels.set(id, { container, shellRef, closeHooks, events })
    this.order.push(id)
    this.applyZ()
    shellRef?.focus?.()

    return this._handle(id, reactiveOptions)
  }

  _handle(id, reactiveOptions) {
    const manager = this
    return {
      id,
      close: () => manager.close(id),
      show: () => {
        manager.panels.get(id)?.shellRef?.show?.()
        manager.raise(id)
      },
      hide: () => manager.panels.get(id)?.shellRef?.hide?.(),
      minimize: () => manager.panels.get(id)?.shellRef?.minimize?.(),
      maximize: () => manager.panels.get(id)?.shellRef?.maximize?.(),
      restore: () => manager.panels.get(id)?.shellRef?.restore?.(),
      toggleMaximize: () => manager.panels.get(id)?.shellRef?.toggleMaximize?.(),
      focus: () => {
        manager.raise(id)
        manager.panels.get(id)?.shellRef?.focus?.()
      },
      setTitle: (title) => manager.panels.get(id)?.shellRef?.setTitle?.(title),
      setOptions: (opts) => {
        if (opts && typeof opts === 'object') Object.assign(reactiveOptions, opts)
      },
      move: (x, y) => manager.panels.get(id)?.shellRef?.setPosition?.(x, y),
      resize: (width, height) => manager.panels.get(id)?.shellRef?.setSize?.(width, height),
      getState: () => manager.panels.get(id)?.shellRef?.getState?.() || 'normal',
      isVisible: () => Boolean(manager.panels.get(id)?.shellRef?.isVisible?.()),
      /** 注册关闭回调（可多次；返回取消函数）。 */
      onClose: (cb) => {
        const rec = manager.panels.get(id)
        if (!rec || typeof cb !== 'function') return () => {}
        rec.closeHooks.push(cb)
        return () => {
          const i = rec.closeHooks.indexOf(cb)
          if (i >= 0) rec.closeHooks.splice(i, 1)
        }
      },
    }
  }

  /** 激活：把面板移到 z-order 栈顶并重排层级。 */
  raise(id) {
    const i = this.order.indexOf(id)
    if (i < 0) return
    if (i !== this.order.length - 1) {
      this.order.splice(i, 1)
      this.order.push(id)
      this.applyZ()
    }
  }

  /** 重排：栈底 → `PANEL_Z_BASE`，栈顶 → 上限内；被隐藏的面板也保留槽位（恢复时顺序稳定）。 */
  applyZ() {
    this.order.forEach((id, i) => {
      const rec = this.panels.get(id)
      rec?.shellRef?.setZIndex?.(PANEL_Z_BASE + Math.min(i, PANEL_Z_SPAN))
    })
  }

  /** 关闭并销毁（view 卸载）。幂等。 */
  close(id) {
    const rec = this.panels.get(id)
    if (!rec) return
    const container = document.getElementById(id) || rec.container
    try {
      if (container && container._vnode) render(null, container)
    } catch (e) {
      console.warn(`[PanelManager] close(${id}) 卸载失败：`, e)
    }
    if (container && container.parentNode) container.parentNode.removeChild(container)
    this.panels.delete(id)
    const i = this.order.indexOf(id)
    if (i >= 0) this.order.splice(i, 1)
    this.applyZ()

    for (const cb of rec.closeHooks.slice()) callSafely(cb, id, 'onClose')
    callSafely(rec.events && rec.events.onClosed, { id }, 'onClosed')
  }

  closeAll() {
    for (const id of Array.from(this.panels.keys())) this.close(id)
  }

  getCount() {
    return this.panels.size
  }

  /** 栈顶（可见）面板 id；无面板 → null。 */
  topId() {
    for (let i = this.order.length - 1; i >= 0; i -= 1) {
      const id = this.order[i]
      if (this.panels.has(id)) return id
    }
    return null
  }
}

export const panel = new PanelManager()