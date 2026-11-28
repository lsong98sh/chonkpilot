/**
 * toolStatus 单测（2026-11-27 审查 P0）：
 *   ① wire/DB 词表 completed → done（历史工具卡不得再显示运行中）；
 *   ② 未知/空状态 fail-closed 成 unknown（不得回落 running，避免误给停止/转异步入口）；
 *   ③ provisional 视为 running；取消/中断保持区分；
 *   ④ 覆盖 61-messages.schema.json fieldDictionary.tool_call_status 的全部枚举。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { normalizeToolStatus, TOOL_STATUS_UNKNOWN } from '../src/utils/toolStatus.js'

const here = dirname(fileURLToPath(import.meta.url))
const schemaPath = join(here, '..', '..', '..', 'docs', 'spec', '60-reference', '61-messages.schema.json')
const schema = JSON.parse(readFileSync(schemaPath, 'utf8'))
const schemaEnum = schema.fieldDictionary.tool_call_status.desc
  .match(/[a-z_]+(?=\/|$)/gi)

test('schema 枚举全部有明确归一（无未知回落）', () => {
  for (const s of schemaEnum) {
    assert.notEqual(normalizeToolStatus(s), TOOL_STATUS_UNKNOWN, `schema 状态 ${s} 未覆盖`)
  }
})

test('completed（落库词）→ done', () => {
  assert.equal(normalizeToolStatus('completed'), 'done')
  assert.equal(normalizeToolStatus('COMPLETED'), 'done')
})

test('未知/空 → unknown（fail-closed，不再 running）', () => {
  assert.equal(normalizeToolStatus(''), 'unknown')
  assert.equal(normalizeToolStatus(undefined), 'unknown')
  assert.equal(normalizeToolStatus('awaiting'), 'unknown')
  assert.notEqual(normalizeToolStatus('awaiting'), 'running')
})

test('provisional → running；取消/中断区分', () => {
  assert.equal(normalizeToolStatus('provisional'), 'running')
  assert.equal(normalizeToolStatus('cancelled'), 'cancelled')
  assert.equal(normalizeToolStatus('canceled'), 'cancelled')
  assert.equal(normalizeToolStatus('interrupted'), 'interrupted')
  assert.notEqual(normalizeToolStatus('cancelled'), normalizeToolStatus('interrupted'))
})

test('cancelling（本地停止中）是独立展示态，不并入 running/cancelled', () => {
  assert.equal(normalizeToolStatus('cancelling'), 'cancelling')
  assert.equal(normalizeToolStatus('canceling'), 'cancelling')
  assert.notEqual(normalizeToolStatus('cancelling'), 'running')
  assert.notEqual(normalizeToolStatus('cancelling'), 'cancelled')
})
