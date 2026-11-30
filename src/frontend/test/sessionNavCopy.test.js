/**
 * 会话导航搬迁 + 对话导航（P3-C1，2026-09-24）前端守卫。
 *
 * 覆盖：
 *  1) 左侧导航「项目 · 知识库 · 会话」页签顺序 + 原抽屉内容迁入（SessionDrawer 已删、无残留引用）
 *  2) 复制口径（用户已定）：**不含 system**、仅对话、**全部对话（非压缩后）**、与发给 LLM 一致（json-array）
 *  3) 对话导航圆点：**专用一列**（与内容分开）、**不滚动**、上限 10；原「向上/向下箭头」浮窗已移除
 *
 * 真机行为（两行 + 三点省略号 / hover 图标在文本下方 / 圆点列不滚动）由 L4 与 test_turn_nav 覆盖。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { buildCopyMessages, serializeCopyMessages, toLlmMessage } from '../src/utils/sessionCopy.js'
import { readSrc } from './support/feSource.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')
const read = (rel) => readSrc(rel)
const readLocale = (loc, name) => JSON.parse(read('locales/' + loc + '/' + name))
const LOCALES = ['zh-CN', 'en-US']

// ── 1) 左侧导航：会话页签 ─────────────────────────────────────────

test('导航：左侧导航 = 5 个独立 view 的固定页签（工作区→项目→会话→记忆→扩展）', () => {
  const persist = readFileSync(join(srcDir, '..', '..', '..', 'libs', 'framework', 'host', 'web', 'src', 'layout', 'persist.js'), 'utf8')
  const defs = read('layout/view-definitions.js')
  const order = persist.match(/const LEFT_NAV_VIEWS = \[([^\]]+)\]/)
  assert.ok(order, '默认文档应声明左侧固定页签顺序')
  assert.deepEqual(
    order[1].split(',').map((s) => s.trim().replace(/['"]/g, '')).filter(Boolean),
    ['workspace', 'filetree', 'sessions', 'memory', 'extensions'],
  )
  for (const key of ['workspace', 'filetree', 'sessions', 'memory', 'extensions']) {
    assert.match(defs, new RegExp(`key: '${key}'`), `${key} 应有独立 view 定义`)
  }
  assert.doesNotMatch(defs, /key: 'explorer'/, '旧合并视图 explorer 已移除')
  for (const loc of LOCALES) {
    const lf = readLocale(loc, 'layoutFree.json')
    for (const k of ['workspace', 'filetree', 'sessions', 'memory', 'extensions']) {
      assert.ok(lf.view[k], `${loc} layoutFree.view.${k} 缺失`)
    }
    const ft = readLocale(loc, 'fileTree.json')
    assert.ok(ft.mode_sessions, loc + ' 应有 mode_sessions 文案（兼容事件）')
    assert.ok(ft.mode_memory, loc + ' 应有 mode_memory 文案')
    assert.ok(ft.mode_extensions, loc + ' 应有 mode_extensions 文案')
  }
})

test('导航：原会话抽屉已移除；会话视图接入左侧固定页签 + 共享条目', () => {
  const layout = read('views/layout/MainLayout.vue')
  assert.doesNotMatch(layout, /SessionDrawer/, 'MainLayout 不得再引用抽屉')
  assert.match(layout, /installLeftTabs\(\)/, '工具栏 Sessions / filetree-mode-select 由 leftTabs 激活固定页签')
  const names = read('events/event-names.js')
  assert.doesNotMatch(names, /sessionDrawerClose/, 'session-drawer-close 已无生产者/消费者 → 移除')
  const pane = read('views/sessions/SessionsPane.vue')
  const item = read('views/sessions/SessionItem.vue')
  assert.match(pane, /<SessionItem/, '会话列表使用共享 SessionItem')
  assert.match(pane, /session-card/, '会话卡片类名沿用（回归用例可继续定位）')
  assert.match(item, /text-overflow: ellipsis/, '标题/元信息行超出省略')
  // 2026-11-28 定稿：右侧 hover 操作按钮全部改为右键菜单。
  assert.doesNotMatch(pane, /session-actions/, '不再渲染 hover 操作按钮组')
  assert.match(pane, /@contextmenu="openSessionMenu\(session, \$event\)"/, '右键打开会话菜单')
  // 新建按钮 = 图标（第一行）
  assert.match(pane, /sp-row[\s\S]{0,400}circle-plus/, '第一行应为图标形式的新建按钮')
})

test('导航：复制为 json-array 且不含 system（copy 口径 + 取数来源）', () => {
  const head = { role: 'system', content: '【记忆库】指引' }
  const turn1 = [
    head,
    { role: 'user', kind: 'text', content: 'q1' },
    { role: 'assistant', content: 'a1', tool_calls: [{ id: 't1', type: 'function', name: 'f', arguments: '{}' }] },
    { role: 'tool', tool_call_id: 't1', content: 'r1', meta: { x: 1 } },
  ]
  const turn2 = [
    { role: 'system', content: '[已压缩早前对话] xxx' },
    { role: 'user', kind: 'text', content: 'q2' },
  ]
  const msgs = buildCopyMessages([turn1, turn2])
  assert.equal(msgs.length, 4, '应保留全部对话消息（含 tool），仅去 system')
  assert.ok(msgs.every(m => m.role !== 'system'), '不含 system')
  assert.deepEqual(msgs.map(m => m.role), ['user', 'assistant', 'tool', 'user'], '顺序 = 轮次升序（turn1 → turn2）')
  assert.deepEqual(msgs[0], { role: 'user', content: 'q1' }, '线格式只留协议字段（kind 不外发）')
  assert.ok(Array.isArray(msgs[1].tool_calls), 'assistant 的 tool_calls 保留')
  assert.equal(msgs[2].tool_call_id, 't1', 'tool 结果保留 tool_call_id')
  assert.equal(msgs[2].meta, undefined, '_meta 等内部字段不外发')
  assert.equal(msgs[3].content, 'q2', '第二轮的对话也在（全部对话）')
  // 形式 = 与发给 LLM 一致 → json-array（可 JSON.parse 回数组）
  const text = serializeCopyMessages(msgs)
  const back = JSON.parse(text)
  assert.ok(Array.isArray(back), '序列化为 json-array')
  assert.equal(back.length, msgs.length)
  assert.equal(toLlmMessage(null), null, '空消息不产出')
})

test('会话菜单按定稿收敛：不再提供「复制对话」入口（纯函数保留）', () => {
  const pane = read('views/sessions/SessionsPane.vue')
  assert.doesNotMatch(pane, /handleCopy/, '会话菜单不再提供复制入口（2026-11-28 定稿）')
  assert.doesNotMatch(pane, /listAllTurns\(/, '不再为复制逐轮取数')
  // 纯函数仍保留（未来入口可复用），口径未变：过滤 system。
  const copy = read('utils/sessionCopy.js')
  assert.match(copy, /role \|\| ''\) === 'system'/, '过滤 system')
})

// ── 2) 对话导航圆点 + 箭头移除 ────────────────────────────────────

test('对话导航：圆点独立成列（不滚动）且上限 10，向上/向下箭头已移除', () => {
  const ml = read('views/chat/MessageList.vue')
  assert.match(ml, /MAX_NAV_CIRCLES\s*=\s*10/, '圆点上限 = 10')
  assert.match(ml, /<div class="message-body"[^>]*>/, '应新增对话区容器（导航列/行 + 内容区）')
  const idxNav = ml.indexOf('class="turn-nav"')
  const idxList = ml.indexOf('class="message-list"')
  assert.ok(idxNav > 0 && idxList > idxNav, 'turn-nav 应在 .message-list **之外**（与内容分开、不随内容滚动）')
  assert.doesNotMatch(ml, /scroll-float/, '向上/向下箭头浮窗已移除')
  assert.doesNotMatch(ml, /polyline points="5,14 12,7 19,14"/, '上箭头 SVG 已移除')
  assert.doesNotMatch(ml, /polyline points="5,10 12,17 19,10"/, '下箭头 SVG 已移除')
  const css = ml.slice(ml.indexOf('<style scoped>'))
  assert.match(css, /\.turn-nav \{[\s\S]*?flex-shrink: 0/, '导航列为固定列（不参与滚动）')
  assert.match(css, /\.turn-nav \{[\s\S]*?position: relative/, '导航列相对定位（弹层锚点）')
  for (const loc of LOCALES) {
    const common = readLocale(loc, 'common.json')
    assert.equal(common.scroll_to_top, undefined, loc + ' 回收 scroll_to_top 文案')
    assert.equal(common.scroll_to_bottom, undefined, loc + ' 回收 scroll_to_bottom 文案')
  }
})

// ── 2b) 导航方向可配（CHAT-013-S06 / [42 §2 (154)]）──────────────
// 组件参数 `direction`（top/bottom/left/right，**无用户配置项**）：默认 right；
// 主 chat = right、子会话 = bottom；每条方向同步切 flex 方向 / 尺寸轴 / 弹层方向 / 边框方向。

test('对话导航方向：组件参数 direction + 主 chat=right / 子会话=bottom', () => {
  const ml = read('views/chat/MessageList.vue')
  assert.match(ml, /direction:\s*\{[\s\S]*?default:\s*'right'/, 'direction 组件参数默认 right')
  assert.match(ml, /'top',\s*'bottom',\s*'left',\s*'right'/, 'direction 取值 top/bottom/left/right')
  // 主 chat（ChatPanel）显式 right；子会话（SessionChat viewer）显式 bottom
  assert.match(read('views/chat/ChatPanel.vue'), /<MessageList[^>]*direction="right"/, '主 chat = right')
  // v10：子会话只读消息列表移到预览区聊天记录页（SessionChat 的会话节点 = 信息页）
  assert.match(read('views/tasks/SessionTranscriptView.vue'), /<MessageList[^>]*direction="bottom"/, '聊天记录 = bottom')
  assert.match(read('views/tasks/SessionChat.vue'), /<SessionDetailView/, '会话节点 = 信息页')
  // 每条方向的 4 处同步切换（flex 方向 / 尺寸轴 width↔height / 弹层方向 / 边框方向）
  const css = ml.slice(ml.indexOf('<style scoped>'))
  assert.match(css, /\.message-body\.dir-left \{ flex-direction: row/, 'dir-left: flex 横排')
  assert.match(css, /\.dir-left \.turn-nav \{[\s\S]*?flex-direction: column[\s\S]*?width: 22px[\s\S]*?border-right/, 'dir-left: 竖列 + width + 右边框')
  assert.match(css, /\.dir-left \.turn-nav-pop \{ left: calc\(100% \+ 8px\)/, 'dir-left: 弹层向右弹')
  assert.match(css, /\.dir-right \.turn-nav \{[\s\S]*?flex-direction: column[\s\S]*?width: 22px[\s\S]*?border-left/, 'dir-right: 竖列 + width + 左边框')
  assert.match(css, /\.dir-right \.turn-nav-pop \{ right: calc\(100% \+ 8px\)/, 'dir-right: 弹层向左弹')
  assert.match(css, /\.message-body\.dir-top \{ flex-direction: column/, 'dir-top: flex 竖排')
  assert.match(css, /\.dir-top \.turn-nav \{[\s\S]*?flex-direction: row[\s\S]*?height: 22px[\s\S]*?border-bottom/, 'dir-top: 横行 + height + 下边框')
  assert.match(css, /\.dir-top \.turn-nav-pop \{ top: calc\(100% \+ 8px\)/, 'dir-top: 弹层向下弹')
  assert.match(css, /\.dir-bottom \.turn-nav \{[\s\S]*?flex-direction: row[\s\S]*?height: 22px[\s\S]*?border-top/, 'dir-bottom: 横行 + height + 上边框')
  assert.match(css, /\.dir-bottom \.turn-nav-pop \{ bottom: calc\(100% \+ 8px\)/, 'dir-bottom: 弹层向上弹')
})

// ── 展示层改名（RENAME-1，2026-10-17）：子会话 → 任务树 / 子会话详情 → 任务详情 ──
test('RENAME-1：面板标题 = 任务树 / 任务详情（zh/en）；键名与契约标识不变', () => {
  for (const loc of LOCALES) {
    const isZh = loc === 'zh-CN'
    const common = readLocale(loc, 'common.json')
    const chat = readLocale(loc, 'chat.json')
    assert.equal(common.sub_sessions, isZh ? '任务树' : 'Task Tree', loc + ' common.sub_sessions')
    assert.equal(common.session_detail, isZh ? '任务详情' : 'Task Detail', loc + ' common.session_detail')
    assert.ok(!/子会话|sub-session/i.test(chat.select_subsession), loc + ' 空态文案不得再含「子会话」')
    assert.ok(!/子会话|sub-session/i.test(chat.ask_user_subsession_title), loc + ' ask_user 标题不得再含「子会话」')
  }
  // 只改文案、不改键：两个面板标题的消费者仍指向既有 i18n 键
  assert.match(read('views/tasks/SessionTree.vue'), /common\.sub_sessions/, 'SessionTree 标题仍读 common.sub_sessions')
  assert.match(read('views/tasks/SessionChat.vue'), /common\.session_detail/, 'SessionChat 标题仍读 common.session_detail')
})
