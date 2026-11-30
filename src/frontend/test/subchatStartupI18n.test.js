/**
 * 启动阶段 i18n 越界守卫（2026-11-30，R10）。
 *
 * `maybeShowUnfinishedSubChats()` 由 App 启动序列（`init()`，非 setup 上下文）调用，且在
 * `await listSubChats()` **之后**才取文案 → 不能用 `useI18n()`（vue-i18n 会抛
 * `MUST_BE_CALL_SETUP_TOP` → 未处理拒绝，启动提醒永不弹出；run10 R-MQ-SCOPE-01 噪声来源）。
 * 非 setup 叶子模块统一走全局实例 `i18n.global.t`。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readSrc } from './support/feSource.mjs'

test('启动提醒文案取全局 i18n（setup 外不得 useI18n）', () => {
  const src = readSrc('composables/useSubChats.js')
  assert.doesNotMatch(src, /import \{[^}]*\buseI18n\b[^}]*\} from 'vue-i18n'/,
    'useSubChats.js 处于 setup 之外，不得 import useI18n')
  assert.doesNotMatch(src, /\buseI18n\(\)/, '不得调用 useI18n()（MUST_BE_CALL_SETUP_TOP）')
  assert.match(src, /const t = \(key, params\) => i18n\.global\.t\(key, params\)/,
    '启动路径文案须走 i18n.global.t')
  assert.match(src, /^import \{ i18n \} from '\.\.\/plugins\/i18n'$/m,
    '须直接依赖全局 i18n 实例')
})