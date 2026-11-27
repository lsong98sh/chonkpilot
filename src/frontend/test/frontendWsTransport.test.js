/**
 * 前端 WS 消息面源码守卫（S3，2026-11-27）：
 *   - `window.__ck.ws` 非空 → 启用 WS；空/缺失 → 回落 POST /publish + Eval（两通道并存，可回滚）；
 *   - 出站 = `{id,type,payload}` → 同 id 回包 `{id,ok,result,errors}`（与 HTTP 信封同形）；
 *   - 入站 = `{type,payload,src}` → 复用 emitRemote（与 Eval 调用同一信封，不新增分发路径）；
 *   - 断线：未决请求立即失败（不跨断线重试）、后续请求回落 HTTP、事件不补发。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readSrc } from './support/feSource.mjs'

// mq.js 在平台基座（@ckfw 指向 framework/host/web/src，与 vite alias 同源）。
const src = readSrc('utils/mq.js')

test('① 传输选择：ws 可用走 wsPublish，否则 fetchPublish', () => {
  const fn = src.match(/function publishToBackend\([^)]*\)\s*\{[\s\S]*?\n\}/)
  assert.ok(fn, '未找到 publishToBackend')
  assert.match(fn[0], /wsState\.url && wsReady\(\)\) return wsPublish/, 'ws 就绪须优先')
  assert.match(fn[0], /return fetchPublish\(/, '未就绪必须回落 HTTP')
})

test('② 出站/入站形状与同 id 关联', () => {
  assert.match(src, /JSON\.stringify\(\{ id, type: topic, payload: payloadText\(payload\) \}\)/, '出站信封形状')
  assert.match(src, /typeof d\.id === 'number' && d\.id > 0/, '回包按 id 关联')
  assert.match(src, /emitRemote\(d\)/, '入站事件复用 emitRemote（不新增分发路径）')
  // 回包归一为 { ok, result, errors }（与 HTTP 同形）
  assert.match(src, /ok: d\.ok === true,[\s\S]{0,120}result: d\.result !== undefined \? d\.result : null,[\s\S]{0,80}errors: Array\.isArray\(d\.errors\) \? d\.errors : \[\]/)
})

test('③ 断线语义：未决失败 + 不重放 + 回落', () => {
  const close = src.match(/sock\.onclose = \(\) => \{[\s\S]*?\n  \}/)
  assert.ok(close, '未找到 onclose')
  assert.match(close[0], /for \(const \[, resolve\] of wsState\.pending\) resolve\(null\)/, '断线时未决请求立即失败')
  assert.match(close[0], /wsState\.pending\.clear\(\)/, '清空 pending（不跨断线重试）')
  assert.match(close[0], /scheduleReconnect\(\)/, '后续连接恢复')
  // 断线处理内不得重发 pending（不跨断线重试）
  assert.doesNotMatch(close[0], /\.send\(/, '断线时不得重发未决请求')
})

test('④ 首屏启用开关', () => {
  assert.match(src, /window\.__ck\.ws/, '须读首屏注入的 ws 地址')
  assert.match(src, /initWSTransport\(window\.__ck\.ws\)/, '模块加载即连接')
  assert.match(src, /typeof WebSocket === 'undefined'/, '无 WebSocket 环境不得抛错（回落旧通道）')
})