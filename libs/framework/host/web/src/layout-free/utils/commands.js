import { useConfigStore } from '../stores/config'
import { useRuntimeStore } from '../stores/runtime'
import { viewLabel } from '../config/views'
import { regionKind } from '../utils/regions'
import { getMq } from '../deps.js'
import { tr } from '../deps.js'
import { resolveCommandPayload } from '../utils/commandTemplate'
import { openDialog, openTabs, openDrawer, toggleDrawer, closeActiveTabs, toggleAreaVisible } from '../stores/actions'

/** 自由 tab 容器区域 → 展示名（targetLeafId 为空表示自动） */
export function describeTabsTarget(targetLeafId) {
  const config = useConfigStore()
  const runtime = useRuntimeStore()
  const leaves = config.freeTabsLeaves
  if (targetLeafId) {
    const leaf = leaves.find((l) => l.id === targetLeafId)
    return leaf?.title || targetLeafId
  }
  const active = leaves.find((l) => l.id === runtime.activeLeafId)
  if (active) return `${active.title || '自由 tab 容器'}（当前区域）`
  return leaves[0] ? `${leaves[0].title || '自由 tab 容器'}（第一个）` : '无可用容器'
}

/**
 * 执行一条布局文档里的命令（所有入口统一走这里）。
 *
 * G-89（2026-10-31）：机制层内部命令（对话框 / 页签 / 抽屉）**直接调用域动作**，
 * 不再经 `lf-*` MQ 主题；只有 `publish-mq` 仍发布**既有宿主主题**（跨模块边界，合法）。
 *   { type: 'open-dialog', viewKey, instanceKey, title? }
 *   { type: 'open-tabs',   viewKey, instanceKey, targetLeafId? }
 *   { type: 'open-drawer', drawerId, viewKey?, instanceKey? }
 *   { type: 'close-tabs-active', targetLeafId? }
 *   { type: 'toggle-drawer', drawerId }
 *   { type: 'toggle-area-visible', nodeId? | viewKey? }   运行态显隐（WIN-025）
 *   { type: 'publish-mq', topic, payload? }   载荷字符串支持 `{{tab_id}}` 等页签模板（见上方说明）
 *
 * `ctx`（2026-11-30）= 命令来源的页签上下文 `{ leaf?, tab?, activeTab? }`：
 * 页签内命令的 `tab` 是自身；标签栏常驻命令的 `tab` 是当前活动页签。
 */
export function runCommand(cmd, ctx = {}) {
  const runtime = useRuntimeStore()
  if (!cmd || !cmd.type) {
    runtime.setHint('该条目未配置命令')
    return { ok: false, message: '该条目未配置命令' }
  }
  switch (cmd.type) {
    case 'open-dialog':
      openDialog({ viewKey: cmd.viewKey, instanceKey: cmd.instanceKey ?? null, title: cmd.title || '' })
      break
    case 'open-tabs':
      openTabs({
        targetLeafId: cmd.targetLeafId ?? null,
        viewKey: cmd.viewKey,
        instanceKey: cmd.instanceKey ?? null,
        layoutId: cmd.layoutId,
      })
      break
    case 'open-drawer':
      openDrawer({ drawerId: cmd.drawerId, viewKey: cmd.viewKey ?? null, instanceKey: cmd.instanceKey ?? null })
      break
    case 'toggle-drawer':
      toggleDrawer(cmd.drawerId)
      break
    case 'close-tabs-active':
      closeActiveTabs({ targetLeafId: cmd.targetLeafId ?? null })
      break
    case 'toggle-area-visible':
      toggleAreaVisible({ nodeId: cmd.nodeId ?? '', viewKey: cmd.viewKey ?? '' })
      break
    case 'publish-mq':
      // 〔UILAYOUT-1 裁决 1（2026-10-16）〕条目可直接发布一条**既有宿主主题** + 载荷。
      // 机制层不认识任何宿主主题，只把配置里的 `{topic, payload}` 原样交给 mq；
      // **零新增/零改形**（配置里只允许引用既有主题）。缺 topic → 无效命令（按钮点击 no-op / 菜单项禁用）。
      if (!cmd.topic) {
        runtime.setHint('该条目未配置命令')
        return { ok: false, message: '该条目未配置命令' }
      }
      getMq().emit(cmd.topic, resolveCommandPayload(cmd.payload ?? {}, ctx))
      break
    default:
      runtime.setHint('该条目未配置命令')
      return { ok: false, message: '该条目未配置命令' }
  }
  return { ok: true, message: describeCommand(cmd) }
}

/** 命令的中文描述，用于编辑器摘要 */
export function describeCommand(cmd) {
  if (!cmd) return '未配置命令'
  const config = useConfigStore()
  switch (cmd.type) {
    case 'open-dialog':
      return `对话框打开 ${viewLabel(cmd.viewKey)}`
    case 'open-tabs':
      return `在自由 tab 容器「${describeTabsTarget(cmd.targetLeafId)}」打开 ${viewLabel(cmd.viewKey)}`
    case 'open-drawer': {
      const drawer = config.drawerById(cmd.drawerId)
      const label = drawer ? drawer.label : cmd.drawerId || '未选择抽屉'
      return `打开抽屉「${label}」${cmd.viewKey ? ` · ${viewLabel(cmd.viewKey)}` : ' · 默认内容'}`
    }
    case 'close-tabs-active':
      return `关闭自由 tab 容器「${describeTabsTarget(cmd.targetLeafId)}」当前标签页`
    case 'toggle-drawer': {
      const drawer = config.drawerById(cmd.drawerId)
      const label = drawer ? drawer.label : cmd.drawerId || '未选择抽屉'
      return `开 / 关抽屉「${label}」（已打开则关闭）`
    }
    case 'toggle-area-visible': {
      const target = cmd.nodeId || (cmd.viewKey ? viewLabel(cmd.viewKey) : '未选择区域')
      return `显示 / 隐藏区域「${target}」（运行态，立即落盘）`
    }
    case 'publish-mq':
      return cmd.topic
        ? tr('command.describe.publishMq', { topic: cmd.topic })
        : tr('command.describe.publishMqEmpty')
    default:
      return `未知命令类型：${cmd.type}`
  }
}

/** 命令类型清单（编辑器下拉用） */
export const COMMAND_TYPES = [
  { value: 'open-dialog', label: '1. 以对话框方式打开 view' },
  { value: 'open-tabs', label: '2. 将 view 在某个自由 tab 容器打开' },
  { value: 'open-drawer', label: '3. 打开抽屉（抽屉内容 = view）' },
  { value: 'toggle-drawer', label: '3b. 开 / 关抽屉（同一个按钮切换）' },
  { value: 'close-tabs-active', label: '4. 关闭目标自由 tab 容器的当前标签页' },
  { value: 'toggle-area-visible', label: '4b. 显示 / 隐藏区域（运行态）' },
  { value: 'publish-mq', label: '5. 发布 MQ 动作（既有主题 + 载荷）' },
]

/** 区域的 view 清单（用于占用登记等） */
export function viewsOfLeaf(leaf) {
  if (!leaf || regionKind(leaf) !== 'single') return leaf?.tabs ?? []
  return leaf.view ? [leaf.view] : []
}
