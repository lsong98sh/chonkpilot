/**
 * 工具行「可转异步」改图标（2026-11-22）源码守卫：
 *   - manual 不再渲染文字徽标（「可转异步」），auto/async/sync 文字徽标保留；
 *   - 原独立箭头按钮与 manual 徽标合并为**唯一入口**：可点击图标（arrow-right-to-line），
 *     点击经 toolBackground → task-background 转为异步；
 *   - 阈值到达时保留 threshold-hit 高亮（提示「现在可转异步」）；
 *   - i18n 删除 tool_async_manual 孤儿键（zh/en 同步）。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readSrc } from './support/feSource.mjs'

const MSG = readSrc('views/chat/MessageItem.vue')
const LOCALES = ['zh-CN', 'en-US']

test('manual 不再有文字徽标；非 manual 徽标保留', () => {
  assert.doesNotMatch(MSG, /asyncLabel/, 'asyncLabel 计算属性应删除')
  assert.doesNotMatch(MSG, /tool_async_manual/, '不应再引用「可转异步」文案键')
  assert.match(
    MSG,
    /v-if="asyncMode && asyncMode !== 'manual'"[\s\S]{0,300}class="status-badge async"/,
    'auto/async/sync 仍显示文字徽标，manual 排除',
  )
})

test('可转异步 = 可点击图标（唯一入口，arrow-right-to-line）', () => {
  assert.match(
    MSG,
    /class="background-btn async-convert-btn"[\s\S]{0,400}name="arrow-right-to-line"/,
    'manual 图标按钮应使用 arrow-right-to-line',
  )
  assert.match(
    MSG,
    /class="background-btn async-convert-btn"[\s\S]{0,400}EventNames\.toolBackground[\s\S]{0,80}\.click\.stop/,
    '点击须触发 toolBackground（task-background）',
  )
  assert.match(MSG, /'threshold-hit': !!message\.manualThreshold/, '阈值到达须高亮 threshold-hit')
  assert.doesNotMatch(MSG, /name="arrow-right" :size="12"/, '旧独立箭头入口应删除（避免双入口）')
})

test('图标已在基座图标表注册', () => {
  const icons = readSrc('components/icon/icons.js')
  assert.match(icons, /'arrow-right-to-line':\s*'<svg/, 'arrow-right-to-line 须在图标表内')
})

test('i18n 双语删除 tool_async_manual 孤儿键', () => {
  for (const loc of LOCALES) {
    const chat = JSON.parse(readSrc('locales/' + loc + '/chat.json'))
    assert.equal(chat.tool_async_manual, undefined, `${loc} 不应再有 tool_async_manual`)
    assert.ok(typeof chat.tool_async_mode === 'string', `${loc} 保留 tool_async_mode`)
    assert.ok(typeof chat.timeout_detach === 'string', `${loc} 保留 timeout_detach（图标 title）`)
  }
})