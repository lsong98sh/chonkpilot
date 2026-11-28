/**
 * barLabels —— 布局文档里**默认栏条目文案**的 i18n 迁移（2026-11-27 审查）。
 *
 * 问题：框架默认布局把中文标签直接写进布局文档（`chonkTopToolbar()` 等），文档会持久化，
 * 切到英文后顶栏/配置菜单仍是中文。
 *
 * 方案（不迁移旧文档、不改框架默认值）：
 *   - 渲染期由 `LfBarItem` / `LfBarMenuTree` 读 `labelI18n`/`tooltipI18n`（layoutFree 命名空间）；
 *   - 本模块在布局装配后，把**已知默认中文文案**补成对应 key（自定义标签不动）；
 *   - 同一条目只补齐一次；key 会随内存配置存在，切语言由渲染层取当前语言，不改写文档。
 *
 * 新增默认栏条目时，把中文文案补进 MAP（未知文案保持原样，天然 fail-safe）。
 */

const MAP = {
  打开: 'bar.open',
  配置: 'bar.settings',
  待办: 'bar.todo',
  打开待办面板: 'bar.todoOpen',
  'LLM 配置': 'bar.settingsLlm',
  'MCP 配置': 'bar.settingsMcp',
  工具异步: 'bar.settingsToolAsync',
  工具沙箱: 'bar.settingsToolSandbox',
  路径配置: 'bar.settingsPaths',
  参数配置: 'bar.settingsParams',
  项目配置: 'bar.settingsProject',
  插件维护: 'bar.settingsPlugins',
  主题: 'bar.theme',
  浅色: 'bar.themeLight',
  深色: 'bar.themeDark',
  语言: 'bar.language',
  场景: 'bar.scenario',
  会话: 'bar.sessions',
  任务详情: 'bar.taskDetail',
  '任务详情（显示 / 隐藏任务区）': 'bar.taskDetailTip',
}

function applyItem(item) {
  if (!item || typeof item !== 'object') return
  if (!item.labelI18n && MAP[item.label]) item.labelI18n = MAP[item.label]
  if (!item.tooltipI18n && MAP[item.tooltip]) item.tooltipI18n = MAP[item.tooltip]
  if (Array.isArray(item.children)) item.children.forEach(applyItem)
}

function applyBar(bar) {
  if (!bar || !Array.isArray(bar.items)) return
  bar.items.forEach(applyItem)
}

/**
 * 给布局配置里的默认栏条目补 `labelI18n` / `tooltipI18n`。
 * @param {{ live?: object, draft?: object }} config `engine.state.config`（Pinia store）
 */
export function localizeBarLabels(config) {
  if (!config) return
  for (const key of ['live', 'draft']) {
    const doc = config[key]
    if (!doc) continue
    applyBar(doc.topToolbar)
    applyBar(doc.statusbar)
    if (Array.isArray(doc.toolbars)) doc.toolbars.forEach(applyBar)
    if (Array.isArray(doc.drawers)) {
      for (const d of doc.drawers) {
        if (!d) continue
        if (!d.labelI18n && MAP[d.label]) d.labelI18n = MAP[d.label]
        if (Array.isArray(d.tabs)) {
          for (const t of d.tabs) {
            if (t && !t.labelI18n && MAP[t.label]) t.labelI18n = MAP[t.label]
          }
        }
      }
    }
  }
}
