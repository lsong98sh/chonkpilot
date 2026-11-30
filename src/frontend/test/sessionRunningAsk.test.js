/**
 * 会话「等待回答」图标（2026-11-22）：不新增 awaiting_user 状态，展示由 tool_names 派生。
 *
 * 覆盖：
 *   ① 后端：session-running-list 每项带 tool_names（在飞/待派发工具名）；
 *      未答 ask 时合成 ask_user（ask 是异步交接，等回答时已不在在飞集合）。
 *   ② 前端：SessionsPane 以 tool_names 含 ask_user 显示交互图标；并用 gui.ask.list
 *      兜底已收尾但仍有未答 ask 的会话。
 *   ③ i18n 双语键一致 + 契约 notes 已记录新字段。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { readSrc } from './support/feSource.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const repoDir = join(here, '..', '..') // → src
const readRepo = (rel) => readFileSync(join(repoDir, rel), 'utf8')
const readGo = (rel) => readRepo(join('lib', rel))

const statusStore = readSrc('stores/sessionStatus.js')
const sessionItem = readSrc('views/sessions/SessionItem.vue')
const chatApi = readSrc('api/chat.js')
const handlerGo = readGo(join('llm', 'server', 'handler_session.go'))
const turnGo = readGo(join('llm', 'server', 'turn.go'))
const askGo = readGo(join('llm', 'server', 'handler_ask.go'))
const schema = JSON.parse(readRepo(join('..', 'docs', 'spec', '60-reference', '61-messages.schema.json')))

const locales = {
  'zh-CN': JSON.parse(readSrc('locales/zh-CN/chat.json')),
  'en-US': JSON.parse(readSrc('locales/en-US/chat.json')),
}

test('后端：session-running-list 返回 tool_names，未答 ask 合成 ask_user', () => {
  assert.match(handlerGo, /tool_names/, 'handler_session.go 应写 tool_names')
  assert.match(handlerGo, /outstandingToolNames\(\)/, '应取全部帧的在飞工具名')
  assert.match(handlerGo, /hasPendingAskLocked/, '应判定该 turn 是否有未答 ask')
  assert.match(handlerGo, /askUserToolName/, '应合成 ask_user')
  assert.match(turnGo, /func \(tc \*turnCtx\) outstandingToolNames\(\)/, 'turn.go 应有只读快照方法')
  assert.match(askGo, /const askUserToolName = "ask_user"/, 'ask_user 契约名应集中声明')
  // 两阶段锁：函数内先解锁、再取工具名（避免 s.mu → tc.mu 锁序反转）。
  assert.match(handlerGo, /s\.mu\.Unlock\(\)/, '应有解锁点')
  assert.match(handlerGo, /outstandingToolNames\(\)/, '应在锁外取工具名')
})

test('前端：sessionStatus 用 tool_names + Ask 缓存派生「等待回答」，SessionItem 统一渲染', () => {
  assert.match(statusStore, /it\.tool_names/, '运行列表应读取 tool_names')
  assert.match(statusStore, /toolNames\.includes\('ask_user'\)/, 'ask_user 应触发等待回答状态')
  assert.match(statusStore, /this\.asks\[sid\]/, '应有 Ask 缓存兜底判定')
  assert.match(statusStore, /guiAskList/, '应使用宿主 gui.ask.list 快照')
  assert.match(sessionItem, /mouse-pointer-click/, '等待回答使用交互图标')
  assert.match(sessionItem, /fileTree\.session_status_ask/, '图标有 i18n 标题')
  assert.match(statusStore, /statusOf\(session\)/, '按会话派生状态（优先级聚合）')
  assert.match(statusStore, /refreshRunning\(\)/, '轮询刷新运行态')
  assert.match(chatApi, /tool_names/, 'api 注释应记录 tool_names')
})

test('i18n：等待回答标题双语一致', () => {
  for (const [loc, dict] of Object.entries(locales)) {
    assert.equal(typeof dict.session_ask_pending, 'string', `${loc} 缺 session_ask_pending`)
    assert.ok(dict.session_ask_pending.trim().length > 0, `${loc} session_ask_pending 为空`)
  }
  assert.notEqual(locales['zh-CN'].session_ask_pending, locales['en-US'].session_ask_pending)
})

test('契约：session-running-list notes 记录 tool_names', () => {
  const entry = schema.topics.find((m) => m.topic === 'session-running-list')
  assert.ok(entry, 'schema 应含 session-running-list')
  assert.match(entry.notes, /tool_names/, 'notes 应说明 tool_names')
  assert.match(entry.notes, /ask_user/, 'notes 应说明 ask_user 合成')
})