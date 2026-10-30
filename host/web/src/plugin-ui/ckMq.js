/**
 * ckMq —— 插件 iframe 的受控 mq 入口（PLUGIN-UI-1 第二段；2026-10-30 定稿）。
 *
 * 归属：**平台基座**（`framework/host/web`）。宿主窗口装配时 `installGlobalCkMq()` 自挂
 * `window.ckMq`；插件页（同源 iframe）一律：
 *
 *   const mq = window.top.ckMq.new(window)
 *   const off = mq.on('plugin-status', (p) => { ... })
 *   mq.emit('plugin-list', {})
 *
 * 口径（用户裁决 2026-10-30）：
 *   1. **注册** = `new(win)`：把 frame 的 window 引用与它的订阅表关联；**注销** = `release(win)`。
 *   2. **路由键 = 订阅方 window 引用**（`WeakMap<win, 订阅表>`）；topic / payload **绝不带 plugin id**
 *      （plugin id 只是归属标签，不是路由键）。
 *   3. **只对直接子 frame 生效**：`new(win)` 要求 `win !== window && win.parent === window`，
 *      非法 / 跨源**抛错**。降级选 A（不兜底）：插件页被直接打开时由插件自己决定是否退避。
 *   4. 暴露面**只有** `on / off / emit`（不裸暴露宿主 mq 对象）。
 *   5. 同一 frame 重载（`new(win)` 再来一次）先隐式 `release` 旧表，避免旧 JS 上下文的订阅残留。
 */
import mq from '../utils/mq.js'

/** 空实现（已释放 / 非法订阅时返回，调用方无需判空）。 */
const NOOP = () => {}

/**
 * 创建 ckMq 入口。
 * @param {object} [bus] 宿主 mq（`{on, emit}`）；单测可注入桩
 * @param {object} [root] ckMq 所在窗口（缺省 = 当前 `window`）；单测可注入桩
 * @returns {{new: (win: object) => object, release: (win: object) => void}}
 */
export function createCkMq(bus = mq, root = typeof window !== 'undefined' ? window : null) {
  /** win → { subs: [{ topic, cb, off }] } */
  const frames = new WeakMap()

  /** `win` 必须是 `root` 的直接子 frame（跨源访问 parent 会抛 → 视为非法）。 */
  function assertDirectChild(win) {
    let parent = null
    try {
      parent = win ? win.parent : null
    } catch (_) {
      parent = null
    }
    if (!win || !root || win === root || parent !== root) {
      throw new Error('ckMq.new(win): 只接受宿主窗口的直接子 frame')
    }
  }

  /** 注销该 frame 的全部订阅（幂等）。 */
  function release(win) {
    if (!win) return
    const entry = frames.get(win)
    if (!entry) return
    frames.delete(win)
    while (entry.subs.length) {
      const s = entry.subs.pop()
      try {
        s.off()
      } catch (_) {
        /* 已注销：忽略 */
      }
    }
  }

  function bindFrame(win) {
    assertDirectChild(win)
    release(win) // 同一 frame 重载：旧上下文订阅作废
    const entry = { subs: [] }
    frames.set(win, entry)
    const live = () => frames.get(win) === entry

    return {
      /** 订阅宿主 mq 主题；返回取消订阅函数。 */
      on(topic, cb) {
        if (!live() || !topic || typeof cb !== 'function') return NOOP
        const t = String(topic)
        const off = bus.on(t, (payload) => {
          if (!live()) return
          try {
            cb(payload)
          } catch (e) {
            console.warn('[ckMq] on 回调异常:', e)
          }
        })
        const rec = { topic: t, cb, off }
        entry.subs.push(rec)
        return () => {
          const i = entry.subs.indexOf(rec)
          if (i < 0) return
          entry.subs.splice(i, 1)
          try {
            rec.off()
          } catch (_) {
            /* 已注销：忽略 */
          }
        }
      },

      /** 取消订阅：带 cb 只撤该回调，不带 cb 撤该主题全部。 */
      off(topic, cb) {
        const t = String(topic)
        for (let i = entry.subs.length - 1; i >= 0; i -= 1) {
          const s = entry.subs[i]
          if (s.topic !== t) continue
          if (cb && s.cb !== cb) continue
          entry.subs.splice(i, 1)
          try {
            s.off()
          } catch (_) {
            /* 已注销：忽略 */
          }
        }
      },

      /** 发布一条 mq 消息（返回宿主 `{payload, results, backend}` 信封的 Promise）。 */
      emit(topic, payload) {
        if (!live()) return Promise.resolve(null)
        return bus.emit(topic, payload)
      },
    }
  }

  return { new: bindFrame, release }
}

/** 在宿主窗口自挂 `window.ckMq`（`main.js` 装配时调用一次；幂等）。 */
export function installGlobalCkMq(bus = mq) {
  if (typeof window === 'undefined') return null
  if (!window.ckMq) window.ckMq = createCkMq(bus, window)
  return window.ckMq
}
