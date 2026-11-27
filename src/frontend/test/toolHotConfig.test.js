/**
 * 工具配置页「常驻下发（hot）」源码守卫（2026-11-27，S0）：
 *   - 注册 ≠ hot：页面用**独立 usr 键** `tool_hot`（`{"<暴露名>": true|false}`），不混入 `tool_async`；
 *   - 缺省值取契约 `_meta.hot`；与缺省一致 → 不写库；恢复默认同时清两个键；
 *   - 保存时两个键**一次提交**（同一 save 调用），空键走 delete（回落契约）。
 *
 * 前端无组件级测试运行器（`npm test` = node:test 直跑）→ 页面 / locale 源码守卫。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readSrc } from './support/feSource.mjs'

const read = (rel) => readSrc(rel)
const readLocale = (loc, name) => JSON.parse(read('locales/' + loc + '/' + name))
const LOCALES = ['zh-CN', 'en-US']
const PAGE = 'views/config/SettingsToolAsyncPage.vue'

test('① 独立键与列：CFG_HOT = tool_hot，表格有 hot 列', () => {
  const src = read(PAGE)
  assert.match(src, /const CFG_HOT = 'tool_hot'/, 'hot 覆盖须用独立 usr 键 tool_hot')
  assert.match(src, /\{ label: t\('config\.toolAsync\.hot'\), prop: 'hot'/, '表格须有 hot 列')
  assert.match(src, /#hot="\{ row \}"/, 'hot 列须有单元格模板')
  // hot 不得写进 tool_async 的条目形状（两键语义独立）
  const be = src.match(/function buildEntry\s*\([^)]*\)\s*\{[\s\S]*?\n\}/)
  assert.ok(be, '未找到 buildEntry')
  assert.doesNotMatch(be[0], /\bhot\b/, 'hot 不应混入 tool_async 条目')
})

test('② 缺省 = _meta.hot；与缺省一致不写库', () => {
  const src = read(PAGE)
  assert.match(src, /cHot: meta\.hot === true/, '契约缺省须取 _meta.hot')
  const fn = src.match(/function syncHot\(row\)\s*\{[\s\S]*?\n\}/)
  assert.ok(fn, '未找到 syncHot')
  assert.match(fn[0], /row\.hot === \(row\.cHot === true\)\) delete next\[k\]/, '与契约一致 → 删除待保存项')
  assert.match(fn[0], /else next\[k\] = row\.hot === true/, '否则写布尔覆盖')
})

test('③ 恢复默认同时清 hot；user-set 判定含 hot', () => {
  const src = read(PAGE)
  const restore = src.match(/function restoreDefault\(row\)\s*\{[\s\S]*?\n\}/)
  assert.ok(restore, '未找到 restoreDefault')
  assert.match(restore[0], /delete nextHot\[k\]/, '恢复默认须同时清 tool_hot 项')
  assert.match(restore[0], /row\.hot = row\.cHot === true/, '显示回落契约缺省')
  const set = src.match(/function isUserSet\(row\)\s*\{[\s\S]*?\n\}/)
  assert.ok(set, '未找到 isUserSet')
  assert.match(set[0], /hotWork\.value, k/, '仅 hot 有覆盖时重置按钮也应可用')
})

test('④ 保存：两个键一次提交；空键走 delete', () => {
  const src = read(PAGE)
  const save = src.match(/async function onSave\(\)\s*\{[\s\S]*?\n\}/)
  assert.ok(save, '未找到 onSave')
  assert.match(save[0], /entries\[CFG_KEY\] = workMap\.value/, '须提交 tool_async')
  assert.match(save[0], /entries\[CFG_HOT\] = hotWork\.value/, '须提交 tool_hot')
  assert.match(save[0], /await saveUserConfig\(entries\)/, '两键同一次保存（避免中间态）')
  assert.match(save[0], /resetUserKey\(CFG_HOT\)/, '空 hot 必须删键（回落契约）')
})

test('⑤ i18n：双语 hot 文案与说明齐全', () => {
  for (const loc of LOCALES) {
    const cfg = readLocale(loc, 'config.json')
    for (const k of ['hot', 'hotOn', 'hotOff', 'hotHint']) {
      assert.ok(cfg.toolAsync[k], `${loc} config.toolAsync 缺 ${k}`)
    }
  }
})