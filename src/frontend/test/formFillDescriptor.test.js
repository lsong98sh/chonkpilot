/**
 * AIFORM-1 表单智能填写前端纯函数：
 *   - when-map 规则（条件必填/显隐）；
 *   - 点分 key 合并（capability.reasoning）；
 *   - 请求快照：sensitive 剔除 + 生效字段 + 待填值；
 *   - 填写前二次过滤 / missing 计算。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  applyRules,
  buildFormFillPayload,
  filterFormPatch,
  mergeFormPatch,
  missingFields,
} from '../src/ai/form/descriptor.js'

const fields = [
  { key: 'name', label: '名称', type: 'string', required: true },
  { key: 'transport', label: '传输方式', type: 'enum', required: true, options: ['stdio', 'http', 'sse'] },
  { key: 'url', label: 'URL', type: 'string' },
  { key: 'runtime', label: '运行时', type: 'string' },
  { key: 'apiKey', label: '密钥', type: 'string', sensitive: true, fillable: false },
]

const rules = [
  { when: { transport: ['http', 'sse'] }, then: { show: ['url'], required: ['url'], hide: ['runtime'] } },
  { when: { transport: 'stdio' }, then: { show: ['runtime'], required: ['runtime'], hide: ['url'] } },
]

test('applyRules: http 显示/必填 url，隐藏 runtime', () => {
  const { visible, required } = applyRules(fields, rules, { transport: 'http' })
  assert.equal(visible.has('url'), true)
  assert.equal(visible.has('runtime'), false)
  assert.equal(required.has('url'), true)
  assert.equal(required.has('runtime'), false)
})

test('applyRules: stdio 显示/必填 runtime，隐藏 url', () => {
  const { visible, required } = applyRules(fields, rules, { transport: 'stdio' })
  assert.equal(visible.has('runtime'), true)
  assert.equal(visible.has('url'), false)
  assert.equal(required.has('runtime'), true)
})

test('mergeFormPatch: 点分 key 保持扁平（applyPatch 负责写回嵌套）', () => {
  const merged = mergeFormPatch({ capability: { reasoning: 3 } }, { 'capability.reasoning': 5 })
  assert.equal(merged['capability.reasoning'], 5)
  assert.equal(merged.capability.reasoning, 3)
})

test('buildFormFillPayload: 剔除 sensitive，按 pending 解析条件字段', () => {
  const descriptor = {
    key: 'config.mcp',
    title: 'MCP',
    fields,
    rules,
    ai: { sensitive: ['apiKey'] },
  }
  const payload = buildFormFillPayload({
    descriptor,
    mode: 'create',
    values: { name: 'github', transport: 'stdio', apiKey: 'sk-secret' },
    pendingPatch: { transport: 'http' },
    messages: [{ role: 'user', content: '用 HTTP 连 GitHub' }],
  })
  assert.equal(payload.form_key, 'config.mcp')
  assert.equal(payload.form_fields.some((field) => field.key === 'apiKey'), false)
  assert.equal(Object.prototype.hasOwnProperty.call(payload.values, 'apiKey'), false)
  assert.equal(payload.form_fields.some((field) => field.key === 'url'), true)
  assert.equal(payload.form_fields.find((field) => field.key === 'url')?.required, true)
  assert.equal(payload.form_fields.some((field) => field.key === 'runtime'), false)
  assert.deepEqual(payload.messages, [{ role: 'user', content: '用 HTTP 连 GitHub' }])
})

test('buildFormFillPayload: 编辑态 immutable 字段变为 fillable=false', () => {
  const descriptor = {
    key: 'x',
    fields: [{ key: 'name', label: '名称', type: 'string' }],
    ai: { immutableOnEdit: ['name'] },
  }
  const payload = buildFormFillPayload({
    descriptor,
    mode: 'edit',
    values: { name: 'keep' },
  })
  assert.equal(payload.form_fields[0].fillable, false)
  assert.equal(payload.form_fields[0].immutable, true)
})

test('filterFormPatch: 未知/敏感/枚举外拒绝', () => {
  const effective = fields.filter((field) => !field.sensitive)
  const { valid, errors } = filterFormPatch(effective, {
    name: 'github',
    transport: 'ftp',
    unknown: 1,
    apiKey: 'sk',
  })
  assert.equal(valid.name, 'github')
  assert.equal(Object.keys(valid).length, 1)
  assert.equal(errors.some((item) => item.includes('transport')), true)
  assert.equal(errors.some((item) => item.includes('unknown')), true)
  assert.equal(errors.some((item) => item.includes('apiKey')), true)
})

test('missingFields: http 条件下 url 必填', () => {
  const effective = [
    { key: 'name', type: 'string', required: true, fillable: true },
    { key: 'url', type: 'string', required: true, fillable: true },
  ]
  const missing = missingFields(effective, { name: 'github' }, {}, 'create')
  assert.deepEqual(missing, ['url'])
})