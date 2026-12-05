/**
 * 布局 v10（2026-11-30）守卫：命名布局库 / layoutId 递归 / 尺寸表达式 / 栏新条目 /
 * 扩展区子布局 / 布局 MQ 控制面 / 聊天 LRU / 会话信息页。
 *
 * 前端无组件级运行器（`npm test` = node:test 直跑）→ 纯逻辑直接 import 断言；
 * `.vue` / 宿主入口用源码守卫（与既有约定一致）。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { register } from 'node:module'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { readSrc } from './support/feSource.mjs'

register('./support/vue-sfc-hooks.mjs', import.meta.url)
await new Promise((r) => setTimeout(r, 0))

const HERE = dirname(fileURLToPath(import.meta.url))
const FW = '../../../libs/framework/host/web/src/layout-free'
const { parseSize, normalizeSize, sizeToCss, sizeToPx, sizeParts, sizeFromParts, barThicknessPx } =
  await import(`${FW}/utils/cssSize.js`)
const {
  validateLayoutGraph,
  renameLayoutRefs,
  collectDocLeaves,
  layoutRootOf,
  collectLayoutRefs,
  createLeaf,
  createSplit,
} = await import(`${FW}/utils/layout.js`)
const { normalize } = await import(`${FW}/config/config-normalize.js`)
const { defaultLayoutDoc, migrateDoc, parseFreeDoc, EXTENSION_LAYOUT_ID, DOC_VERSION } = await import(
  '../../../libs/framework/host/web/src/layout/persist.js'
)
const { EventNames } = await import('../../../src/frontend/src/events/event-names.js')
const { FrameworkEventNames } = await import(
  '../../../libs/framework/host/web/src/events/event-names.js'
)
const { tabKeyOf, contentKeyOf, isExplicitTabKey, regionKind } = await import(
  `${FW}/utils/regions.js`
)
const { commandVars, resolveCommandPayload } = await import(`${FW}/utils/commandTemplate.js`)

/* ── 尺寸表达式 ───────────────────────────────────────── */

test('cssSize：px / em / rem / auto / fit-content / % 的解析与规范化', () => {
  assert.deepEqual(parseSize('12px'), { kind: 'px', n: 12 })
  assert.deepEqual(parseSize(12), { kind: 'px', n: 12 })
  assert.deepEqual(parseSize('1.5em'), { kind: 'em', n: 1.5 })
  assert.deepEqual(parseSize('2rem'), { kind: 'rem', n: 2 })
  assert.deepEqual(parseSize('auto'), { kind: 'auto' })
  assert.deepEqual(parseSize('fit-content'), { kind: 'fit' })
  assert.deepEqual(parseSize('50%'), { kind: 'percent', n: 50 })
  assert.equal(parseSize('nope').kind, 'invalid')
  assert.equal(parseSize(-1).kind, 'invalid')

  assert.equal(normalizeSize('12', { fallback: 'auto' }), '12px')
  assert.equal(normalizeSize('1em', { fallback: 'auto' }), '1em')
  assert.equal(normalizeSize('50%', { fallback: 'auto', allowPercent: true }), '50%')
  assert.equal(normalizeSize('50%', { fallback: 'auto' }), 'auto', '未允许百分比 → 回退')
  assert.equal(normalizeSize('fit-content', { fallback: 'auto' }), 'fit-content')
  assert.equal(normalizeSize('bad', { fallback: 'auto' }), 'auto')
})

test('cssSize：CSS 值 / 像素换算（em/rem 用根字号；auto/fit 走 fallback）', () => {
  assert.equal(sizeToCss('2em', ''), '2em')
  assert.equal(sizeToCss(0, ''), '0px')
  assert.equal(sizeToPx('2rem', 0, 16), 32)
  assert.equal(sizeToPx('1.5em', 0, 20), 30)
  assert.equal(sizeToPx('auto', 44, 16), 44)
  assert.equal(sizeToPx('fit-content', 30, 16), 30)
  assert.equal(barThicknessPx('40px', 44), 40)
  assert.equal(barThicknessPx('2.5rem', 44), 40)
  assert.equal(barThicknessPx('auto', 44), 44)
  assert.equal(barThicknessPx('fit-content', 28), 28)
  assert.equal(barThicknessPx('nope', 44), 44)
})

test('cssSize：编辑器拆分 / 合成与存储口径一致', () => {
  assert.deepEqual(sizeParts(12), { num: 12, unit: 'px' })
  assert.deepEqual(sizeParts('1.5em'), { num: 1.5, unit: 'em' })
  assert.deepEqual(sizeParts('50%'), { num: 50, unit: '%' })
  assert.deepEqual(sizeParts('auto'), { num: '', unit: 'auto' })
  assert.deepEqual(sizeParts('fit-content'), { num: '', unit: 'fit-content' })
  assert.equal(sizeFromParts(12, 'px'), 12, 'px 存数字（历史兼容）')
  assert.equal(sizeFromParts('12', 'em'), '12em')
  assert.equal(sizeFromParts(50, '%'), '50%')
  assert.equal(sizeFromParts('', 'auto'), 'auto')
  assert.equal(sizeFromParts('', 'fit-content'), 'fit-content')
  assert.equal(sizeFromParts('', 'px'), null, '空数字 → 不写字段')
})

/* ── 命名布局图 ───────────────────────────────────────── */

function docWithRefs() {
  const root = createSplit('row', [createLeaf(null, 'A'), createLeaf(null, 'B')])
  root.id = 'main_root'
  root.children[0].id = 'leaf_a'
  root.children[0].kind = 'single'
  root.children[0].view = { viewKey: 'chat', instanceKey: null }
  root.children[1].id = 'leaf_b'
  root.children[1].kind = 'fixed-tabs'
  root.children[1].tabs = [{ viewKey: 'preview', instanceKey: null }]
  root.children[1].tabPosition = 'top'
  return {
    version: 10,
    mainLayoutId: 'main-layout',
    layouts: {
      'sub-a': { name: '子布局 A', root: { id: 'sub_a_root', type: 'leaf', kind: 'single', view: { viewKey: 'chat' } } },
      'sub-b': { name: '子布局 B', root: { id: 'sub_b_root', type: 'leaf', kind: 'single', view: { viewKey: 'preview' } } },
    },
    layout: root,
    topToolbar: { background: '', zoneBackground: {}, size: 'auto', items: [] },
    statusbar: { background: '', zoneBackground: {}, size: 'auto', items: [] },
    toolbars: [],
    drawers: [],
  }
}

test('命名布局图：合法引用通过；悬空 / 重复引用 / 环 / 重复节点 id 被拒绝', () => {
  const doc = docWithRefs()
  doc.layout.children[0].layoutId = 'sub-a'
  doc.layout.children[1].tabs[0].layoutId = 'sub-b'
  assert.deepEqual(validateLayoutGraph(doc).errors, [])

  const dangling = docWithRefs()
  dangling.layout.children[0].layoutId = 'missing'
  assert.ok(validateLayoutGraph(dangling).errors.some((e) => e.includes('引用不存在的布局')))

  const dup = docWithRefs()
  dup.layout.children[0].layoutId = 'sub-a'
  dup.layout.children[1].layoutId = 'sub-a'
  assert.ok(validateLayoutGraph(dup).errors.some((e) => e.includes('被引用 2 次')))

  const cyclic = docWithRefs()
  cyclic.layout.children[0].layoutId = 'sub-a'
  cyclic.layouts['sub-a'].root.layoutId = 'sub-b'
  cyclic.layouts['sub-b'].root.layoutId = 'sub-a'
  assert.ok(validateLayoutGraph(cyclic).errors.some((e) => e.includes('成环')))

  const dupId = docWithRefs()
  dupId.layouts['sub-a'].root.id = 'leaf_a'
  assert.ok(validateLayoutGraph(dupId).errors.some((e) => e.includes('节点 id 重复')))
})

test('renameLayoutRefs：节点 / 页签 / 抽屉 / 主布局 id 全部级联', () => {
  const doc = docWithRefs()
  doc.layout.children[0].layoutId = 'sub-a'
  doc.layout.children[1].tabs[0].layoutId = 'sub-a2'
  doc.drawers = [{ id: 'd1', label: 'D', position: 'right', layoutId: 'sub-b', tabs: [] }]
  const n = renameLayoutRefs(doc, 'sub-a', 'renamed')
  assert.equal(n, 1)
  assert.equal(doc.layout.children[0].layoutId, 'renamed')
  const m = renameLayoutRefs(doc, 'main-layout', 'main-2')
  assert.equal(m, 1)
  assert.equal(doc.mainLayoutId, 'main-2')
})

test('collectDocLeaves：主布局 + 子布局叶子 + 抽屉引用（同一根只走一次）', () => {
  const doc = docWithRefs()
  assert.deepEqual(collectDocLeaves(doc).map((l) => l.id).sort(), ['leaf_a', 'leaf_b'])
  doc.layout.children[0].layoutId = 'sub-a'
  doc.layout.children[1].tabs[0].layoutId = 'sub-b'
  const ids = collectDocLeaves(doc).map((l) => l.id)
  assert.ok(ids.includes('sub_a_root') && ids.includes('sub_b_root'))
  assert.equal(layoutRootOf(doc, 'sub-a').id, 'sub_a_root')
  assert.equal(collectLayoutRefs(doc).length, 2)
})

/* ── 归一化 / 迁移 ────────────────────────────────────── */

test('normalize v10：栏 size、image / separator 条目、页签 layoutId 保留 viewKey 身份', () => {
  const cfg = normalize({
    version: 10,
    mainLayoutId: 'main-layout',
    layouts: {},
    layout: {
      id: 'root',
      type: 'leaf',
      kind: 'fixed-tabs',
      tabPosition: 'right',
      tabLabelMode: 'icon',
      tabs: [{ viewKey: 'extensions', layoutId: 'extension-layout' }],
    },
    topToolbar: { size: '3em', items: [] },
    statusbar: [],
    toolbars: [{ id: 'tb1', label: 'T', size: '2rem', items: [] }],
    drawers: [{ id: 'd1', label: 'D', position: 'right', size: '20em', tabs: [] }],
  })
  assert.equal(cfg.topToolbar.size, '3em')
  assert.equal(cfg.toolbars[0].size, '2rem')
  assert.equal(cfg.drawers[0].size, '20em')
  assert.equal(cfg.layout.tabs[0].viewKey, 'extensions', 'viewKey 作为页签身份保留')
  assert.equal(cfg.layout.tabs[0].layoutId, 'extension-layout')
  assert.equal(cfg.layout.tabs[0].instanceKey, undefined)
  assert.equal(cfg.layout.tabLabelMode, 'icon')

  const img = normalize({
    ...cfg,
    topToolbar: { items: [{ kind: 'image', src: 'data:image/png;base64,AA', width: 'auto', height: '2em' }] },
  }).topToolbar.items[0]
  assert.equal(img.kind, 'image')
  assert.equal(img.width, 'auto')
  assert.equal(img.height, '2em')
  assert.equal(img.fit, 'contain')
  assert.equal(img.srcDark, undefined, '不再保留未实现的 srcDark')

  const sep = normalize({
    ...cfg,
    topToolbar: { items: [{ kind: 'separator', thickness: '2px', margin: 1 }] },
  }).topToolbar.items[0]
  assert.equal(sep.kind, 'separator')
  assert.equal(sep.thickness, '2px')
  assert.equal(sep.margin, 1)
})

test('migrateDoc v10/v11：旧文档补命名布局库 + 扩展区子布局；默认标签栏左侧；幂等', () => {
  const old = {
    version: 9,
    layout: {
      id: 'root',
      type: 'leaf',
      kind: 'fixed-tabs',
      tabs: [
        { viewKey: 'workspace', instanceKey: null },
        { viewKey: 'extensions', instanceKey: null },
      ],
    },
    topToolbar: { background: '', zoneBackground: {}, items: [] },
    statusbar: { background: '', zoneBackground: {}, items: [] },
    toolbars: [],
    drawers: [],
  }
  const doc = migrateDoc(old)
  assert.equal(doc.version, DOC_VERSION)
  assert.equal(doc.mainLayoutId, 'main-layout')
  assert.ok(doc.layouts[EXTENSION_LAYOUT_ID], '补扩展区子布局')
  assert.equal(doc.layouts[EXTENSION_LAYOUT_ID].root.tabPosition, 'left', '扩展区默认标签栏在左侧')
  const ext = doc.layout.tabs.find((t) => t.viewKey === 'extensions')
  assert.equal(ext.layoutId, EXTENSION_LAYOUT_ID)
  assert.equal(ext.viewKey, 'extensions', '页签身份保留（导航 tab 图标/文案）')
  const again = migrateDoc(doc)
  assert.deepEqual(again.layouts, doc.layouts, '再次迁移幂等')

  // v11 迁移：仍是 v10 默认形状（right）→ 改 left；用户改过顺序 → 不动
  const v10 = defaultLayoutDoc()
  v10.version = 10
  v10.layouts[EXTENSION_LAYOUT_ID].root.tabPosition = 'right'
  assert.equal(migrateDoc(v10).layouts[EXTENSION_LAYOUT_ID].root.tabPosition, 'left', 'v10 默认形状迁移到左侧')
  const custom = defaultLayoutDoc()
  custom.version = 10
  custom.layouts[EXTENSION_LAYOUT_ID].root.tabPosition = 'right'
  custom.layouts[EXTENSION_LAYOUT_ID].root.tabs.reverse()
  assert.equal(migrateDoc(custom).layouts[EXTENSION_LAYOUT_ID].root.tabPosition, 'right', '用户自定义形状不覆盖')
})

test('parseFreeDoc：非法布局图（悬空引用）拒绝采用', () => {
  const doc = defaultLayoutDoc()
  doc.layout.children[0].layoutId = 'nope'
  assert.equal(parseFreeDoc(JSON.stringify(doc)), null)
  const ok = parseFreeDoc(JSON.stringify(defaultLayoutDoc()))
  assert.equal(ok.mainLayoutId, 'main-layout')
  assert.ok(ok.layouts[EXTENSION_LAYOUT_ID])
})

/* ── 源码守卫（宿主接线 / 交互面） ────────────────────── */

test('扩展区：5 个独立视图已注册，默认子布局左侧排列 + 仅图标', () => {
  const defs = readSrc('layout/view-definitions.js')
  for (const key of ['ext-resource', 'ext-skill', 'ext-tool', 'ext-prompt', 'ext-agent']) {
    assert.ok(defs.includes(`key: '${key}'`), `视图定义缺 ${key}`)
  }
  const reg = readSrc('layout/views.registry.js')
  for (const key of ['ext-resource', 'ext-skill', 'ext-tool', 'ext-prompt', 'ext-agent']) {
    assert.match(reg, new RegExp(`key: '${key}', component:`), `注册缺 ${key}`)
  }
  const ext = readFileSync(
    join(HERE, '../../../libs/framework/host/web/src/layout/persist.js'),
    'utf8',
  )
  assert.match(ext, /tabPosition: 'left'/)
  assert.match(ext, /tabLabelMode: 'icon'/)
})

test('布局 MQ 控制面：8 个主题订阅 + MainLayout 安装 + stateNotify 注入', () => {
  const mq = readSrc('layout/layoutMq.js')
  for (const name of [
    'layoutTabActivate',
    'layoutTabOpen',
    'layoutTabClose',
    'layoutAreaVisible',
    'layoutDrawer',
    'layoutMenuOpen',
    'layoutCommand',
  ]) {
    assert.match(mq, new RegExp(`mq\\.on\\(EventNames\\.${name}`), `缺订阅 ${name}`)
  }
  const main = readSrc('views/layout/MainLayout.vue')
  assert.match(main, /installLayoutMq\(\)/, 'MainLayout 安装控制面')
  const idx = readFileSync(
    join(HERE, '../../../libs/framework/host/web/src/layout/index.js'),
    'utf8',
  )
  assert.match(idx, /stateNotify:[\s\S]{0,120}EventNames\.layoutState/, 'layout-state 经 stateNotify 注入')

  // 运行期真值：常量若漏定义 → mq.emit(undefined)（sealed 后只告警一次，静默失效）。
  const topics = {
    layoutTabActivate: 'layout-tab-activate',
    layoutTabOpen: 'layout-tab-open',
    layoutTabClose: 'layout-tab-close',
    layoutAreaVisible: 'layout-area-visible',
    layoutDrawer: 'layout-drawer',
    layoutMenuOpen: 'layout-menu-open',
    layoutCommand: 'layout-command',
    layoutState: 'layout-state',
  }
  for (const [key, topic] of Object.entries(topics)) {
    assert.equal(EventNames[key], topic, `主仓 EventNames.${key} 缺/漂移`)
  }
  assert.equal(FrameworkEventNames.layoutState, 'layout-state', 'framework stateNotify 主题')
})

test('聊天 LRU：最多 3 个 ChatPanel、单实例可见、无页签栏', () => {
  const ws = readSrc('views/workspace/WorkspaceContent.vue')
  assert.match(ws, /const MAX_MOUNTED = 3/)
  assert.match(ws, /v-show="tab\.tabId === active\.tabId"/)
  assert.doesNotMatch(ws, /class="ws-tabs"/, '取消页签栏')
  assert.match(ws, /:follow-selection="false"/, '绑定面板不跟随全局会话切换')
  const ml = readSrc('views/chat/MessageList.vue')
  assert.match(ml, /activeClaimed/, '隐藏实例不抢活动会话声明')
  assert.match(ml, /syncSessionProp\(\)/, '绑定面板按 props.sessionId 收敛')
})

test('任务：会话节点 → 信息页；聊天记录按 session 去重打开预览', () => {
  assert.match(readSrc('views/tasks/SessionChat.vue'), /<SessionDetailView/, '会话节点 = 信息页')
  const detail = readSrc('views/tasks/SessionDetailView.vue')
  assert.match(detail, /kind: 'session-transcript'/)
  assert.match(detail, /openChat\(sid, dialogId\.value\)/, '新窗口 = 既有 openChat')
  const code = readSrc('views/codeview/CodeView.vue')
  assert.match(code, /const key = `session-transcript:\$\{sid\}`/, '预览页签按 session 去重')
})

test('预览：第一行有文件名；PrimitivePanel 不再有第二行类型标签', () => {
  const code = readSrc('views/codeview/CodeView.vue')
  assert.match(code, /class="file-name"/)
  assert.match(code, /class="file-type-tag">\{\{ tab\.renderType \}\}/)
const prim = readSrc('views/knowledge/PrimitivePanel.vue')
  assert.doesNotMatch(prim, /class="prim-head"/)
  assert.doesNotMatch(prim, /prim-type-tag/)
})

/* ── 标签栏图标命令 / 可读页签 id / MQ 载荷模板（2026-11-30） ───────────── */

const fwFile = (rel) =>
  readFileSync(join(HERE, `../../../libs/framework/host/web/src/layout-free/${rel}`), 'utf8')

test('可读页签 id：normalize 保留合法 id / 清空非法 id / 同叶重复回落旧身份', () => {
  const cfg = normalize({
    version: 10,
    mainLayoutId: 'main-layout',
    layouts: {},
    layout: {
      id: 'root',
      type: 'leaf',
      kind: 'fixed-tabs',
      tabs: [
        { viewKey: 'file-browser', tabId: 'project-view' },
        { viewKey: 'extensions', tabId: 'bad id!' },
        { viewKey: 'workspace', tabId: 'project-view' }, // 重复 → 后者清空
      ],
    },
    topToolbar: { items: [] },
    statusbar: [],
    toolbars: [],
    drawers: [],
  })
  const [a, b, c] = cfg.layout.tabs
  assert.equal(a.tabId, 'project-view')
  assert.equal(b.tabId, undefined, '非法字符 → 清空（回落旧身份）')
  assert.equal(c.tabId, undefined, '重复 id 载入期先让位（编辑器/保存会明确报错）')
})

test('图标命令 normalize：页签命令 / 标签栏常驻命令（id/icon/visible/command）', () => {
  const cfg = normalize({
    version: 10,
    mainLayoutId: 'main-layout',
    layouts: {},
    layout: {
      id: 'root',
      type: 'leaf',
      kind: 'fixed-tabs',
      tabs: [
        {
          viewKey: 'workspace',
          tabId: 'workspace-view',
          commands: [
            {
              id: 'run',
              icon: 'play',
              title: '运行',
              command: { type: 'publish-mq', topic: 'preview-tab-open', payload: {} },
            },
            { icon: '', visible: false }, // 缺 id/icon → 兜底；visible=false 保留
          ],
        },
      ],
      tabBarCommands: [
        { id: 'bar1', icon: 'refresh', command: { type: 'toggle-area-visible', nodeId: 'x' } },
      ],
    },
    topToolbar: { items: [] },
    statusbar: [],
    toolbars: [],
    drawers: [
      {
        id: 'd1',
        label: 'D',
        position: 'right',
        tabs: [
          {
            viewKey: 'file-browser',
            tabId: 'files',
            commands: [{ id: 'c1', icon: 'eye', command: { type: 'toggle-drawer', drawerId: 'd1' } }],
          },
        ],
        tabBarCommands: [{ id: 'b1', icon: 'x', command: { type: 'toggle-drawer', drawerId: 'd1' } }],
      },
    ],
  })
  const tab = cfg.layout.tabs[0]
  assert.equal(tab.commands.length, 2)
  assert.equal(tab.commands[0].visible, true, 'visible 缺省为 true')
  assert.equal(tab.commands[1].visible, false)
  assert.ok(tab.commands[1].id, '缺 id 自动补')
  assert.equal(tab.commands[1].icon, 'play', '缺图标回落 play')
  assert.equal(cfg.layout.tabBarCommands[0].id, 'bar1')
  const drawer = cfg.drawers[0]
  assert.equal(drawer.tabs[0].tabId, 'files')
  assert.equal(drawer.tabs[0].commands[0].id, 'c1')
  assert.equal(drawer.tabBarCommands[0].id, 'b1')
})

test('页签身份：tabId 优先 → viewKey|instanceKey → layout:<id>；内容 key 不受 tabId 影响', () => {
  const withId = { tabId: 'project-view', viewKey: 'workspace', instanceKey: null }
  assert.equal(tabKeyOf(withId), 'tab:project-view')
  assert.equal(isExplicitTabKey(tabKeyOf(withId)), true)
  assert.equal(tabKeyOf({ viewKey: 'workspace', instanceKey: 'k1' }), 'workspace|k1')
  assert.equal(tabKeyOf({ viewKey: 'extensions', layoutId: 'ext-layout' }), 'extensions|', 'viewKey 仍是身份')
  assert.equal(tabKeyOf({ layoutId: 'ext-layout' }), 'layout:ext-layout')
  // 自由容器去重：同一内容带不同 tabId 仍视为同一页签
  assert.equal(contentKeyOf({ tabId: 'a', viewKey: 'workspace' }), 'workspace|')
  assert.equal(contentKeyOf({ tabId: 'b', viewKey: 'workspace' }), 'workspace|')
  assert.equal(contentKeyOf({ tabId: 'a', layoutId: 'L' }), 'layout:L')
})

test('publish-mq 载荷模板：页签 / 活动页签 / 区域变量，嵌套对象数组递归求值', () => {
  const leaf = { id: 'leaf_1', title: '主区', kind: 'fixed-tabs' }
  const tab = { tabId: 'project-view', viewKey: 'workspace', label: '项目' }
  const active = { tabId: 'files', viewKey: 'file-browser', instanceKey: 'k1', label: '文件' }
  const vars = commandVars({ leaf, tab, activeTab: active })
  assert.equal(vars.tab_id, 'project-view')
  assert.equal(vars.tab_key, 'tab:project-view')
  assert.equal(vars.tab_label, '项目')
  assert.equal(vars.active_tab_id, 'files')
  assert.equal(vars.active_tab_key, 'tab:files')
  assert.equal(vars.active_instance_key, 'k1')
  assert.equal(vars.leaf_id, 'leaf_1')
  assert.equal(vars.leaf_kind, regionKind(leaf))

  const out = resolveCommandPayload(
    {
      tab: '{{tab_id}}',
      key: '{{ tab_key }}',
      label: '{{tab_label}}/{{active_tab_label}}',
      nested: { ids: ['{{tab_id}}', '{{leaf_id}}', '{{nope}}'], n: 3 },
      untouched: true,
    },
    { leaf, tab, activeTab: active },
  )
  assert.deepEqual(out, {
    tab: 'project-view',
    key: 'tab:project-view',
    label: '项目/文件',
    nested: { ids: ['project-view', 'leaf_1', ''], n: 3 },
    untouched: true,
  })
  // 无上下文 → 空串，不抛
  assert.equal(resolveCommandPayload({ a: '{{tab_id}}' }).a, '')
})

test('图标命令渲染与编辑器接线：页签命令（活动常显 + hover）/ 标签栏常驻 / 抽屉', () => {
  const container = fwFile('components/tabs/LfTabbedContainer.vue')
  assert.match(container, /:data-tab-id="tab\.tabId \|\| undefined"/)
  assert.match(container, /visibleTabCommands\(tab\)/, 'visible=false 的命令不渲染')
  assert.match(container, /emit\('tabCommand'/, '页签命令点击不激活页签')
  assert.match(container, /emit\('barCommand'/, '标签栏常驻命令 = 活动页签上下文')
  assert.match(container, /\.tab\.active \.tab-cmd[\s\S]{0,80}opacity: 0\.85/, '活动页签常显')
  assert.match(container, /\.tab:hover \.tab-cmd/, 'hover 显示')

  const drawer = fwFile('components/drawer/LfDrawerHost.vue')
  assert.match(drawer, /function tabCommands\(/, '抽屉页签命令过滤 visible')
  assert.match(drawer, /drawerBarCommands\(item\)/, '抽屉标签栏常驻命令')
  assert.match(drawer, /runDrawerTabCmd/, '抽屉页签命令执行')

  const editor = fwFile('components/settings/LfTabsEditor.vue')
  assert.match(editor, /页签 id/)
  assert.match(editor, /LfIconCommandsEditor/)
  assert.match(editor, /showBarCommands/)
  assert.match(editor, /barCommandsChange/)
})

test('图标命令模型/执行接线：归一化 / 保存校验 / 去重 / MQ tab_id 定位', () => {
  const norm = fwFile('config/config-normalize.js')
  assert.match(norm, /function normIconCommands/)
  assert.match(norm, /t\.commands = normIconCommands\(t\.commands\)/)
  assert.match(norm, /node\.tabBarCommands = normIconCommands/)
  assert.match(norm, /tabBarCommands: normIconCommands\(d\.tabBarCommands\)/)

  const store = fwFile('stores/config.js')
  assert.match(store, /tabIdChecks/, '页签 id 全文档唯一校验')
  assert.match(store, /validateTabIdDup/)
  assert.match(store, /hint\.validateTabIdBad/)
  assert.match(store, /scanIconCommands/, '图标命令占用单例名额')

  const rt = fwFile('stores/runtime.js')
  assert.match(rt, /contentKeyOf/, '自由容器去重按内容（忽略生成 tabId）')
  assert.match(rt, /payload\.tab_id = tab\.tabId/)

  const mq = readSrc('layout/layoutMq.js')
  assert.match(mq, /p\.tab_id/, 'MQ 控制面按可读 id 反查承载容器')
  assert.match(mq, /runtime\.tabsOf\(l\.id\)\.some\(match\)/, '运行期装入的页签也能按 id 定位')

  assert.match(fwFile('utils/commands.js'), /resolveCommandPayload\(cmd\.payload/, '发布载荷走模板解析')
})