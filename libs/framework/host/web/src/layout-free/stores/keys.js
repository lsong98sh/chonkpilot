import { defineStore } from 'pinia'
import { KEY_DEFINITIONS } from '../config/keys'
import { getState } from '../deps'

/**
 * 变量（key）store：预置变量由这里统一管理，响应式。
 * 多实例 view 的 instanceKey 指向这里的变量。
 *
 * 两种模式：
 *   - **注入宿主状态注册表**（`deps.state`，阶段1 状态注册 v1）：`list` / `valueOf` / `setValue`
 *     都走宿主 `ckStore` —— 定义来自 `definitions()`（过滤 `hidden`），值读 `ref(key).value`，
 *     写回 `set(key, value)`；`project/sessionId/filePath/taskId` 等旧 key 由宿主以 alias 提供；
 *   - **standalone / 测试（未注入）**：保持原行为，使用 `config/keys.js#KEY_DEFINITIONS` fallback。
 *
 * 禁 watch / watchEffect / $subscribe：值的响应式来自宿主 ref（模板 / getter 直接读取）。
 */

/** 宿主状态值读取：优先 `ref(key).value`，再回落 `getSync(key)`；均不可用 → undefined。 */
function readHostValue(host, key) {
  if (typeof host.ref === 'function') {
    try {
      const r = host.ref(key)
      if (r) return r.value
    } catch (_) {
      /* 回落 getSync */
    }
  }
  if (typeof host.getSync === 'function') {
    try {
      return host.getSync(key)
    } catch (_) {
      /* 回落 fallback */
    }
  }
  return undefined
}

/** 宿主变量定义 → 下拉项（shape 与 fallback 一致：`{key,label,description,defaultValue,value}`）。 */
function hostKeyList(host) {
  const defs = host.definitions()
  if (!Array.isArray(defs)) return []
  return defs
    .filter((d) => d && d.hidden !== true)
    .map((d) => {
      const value = readHostValue(host, d.key)
      return {
        key: d.key,
        label: d.label,
        description: d.description,
        defaultValue: d.defaultValue,
        value: value === undefined ? (d.defaultValue ?? '') : (value ?? ''),
      }
    })
}

export const useKeysStore = defineStore('keys', {
  state: () => {
    const values = {}
    KEY_DEFINITIONS.forEach((k) => {
      values[k.key] = k.defaultValue
    })
    return { values, definitions: KEY_DEFINITIONS }
  },
  getters: {
    /** 变量列表（含当前值），供下拉框展示 */
    list(state) {
      const host = getState()
      if (host && typeof host.definitions === 'function') {
        return hostKeyList(host)
      }
      return state.definitions.map((d) => ({
        key: d.key,
        label: d.label,
        description: d.description,
        defaultValue: d.defaultValue,
        value: state.values[d.key] ?? '',
      }))
    },
  },
  actions: {
    /** 变量名 -> 当前值（响应式读取） */
    valueOf(key) {
      if (!key) return ''
      const host = getState()
      if (host) {
        const value = readHostValue(host, key)
        if (value !== undefined) return value ?? ''
      }
      return this.values[key] ?? ''
    },
    setValue(key, value) {
      if (!key) return
      const host = getState()
      if (host && typeof host.set === 'function') {
        try {
          host.set(key, value ?? '')
        } catch (_) {
          /* 宿主写入失败仍更新 fallback，保持 standalone 形态可用 */
        }
      }
      this.values[key] = value
    },
      },
})
