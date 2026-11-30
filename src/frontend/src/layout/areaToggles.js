/**
 * areaToggles —— 区域显隐主题的宿主适配层（2026-11-29）。
 *
 * 背景：UILAYOUT-1 去掉了「聊天 / 文件树 / 任务区」三区显隐开关的实现，但用户**已持久化的
 * 布局文档**里仍可能有指向旧主题（`chat-toggle` / `filetree-toggle` / `tasks-toggle`）的按钮
 * → 点击只发 MQ、无人受理 = 「按钮没作用」。本模块把这三个既有主题翻译成布局机制
 * `toggleAreaVisible`（不新增主题、不改文档结构）：
 *
 *   - chat-toggle     → 叶子 `leaf_chat`（右侧聊天单容器）
 *   - filetree-toggle → 视图 filetree（项目/文件树）
 *   - tasks-toggle    → 容器 `split_left_bottom`（任务树 + 任务详情 = 任务区整体）
 *
 * 幂等：由调用方保证只安装一次（与 installLeftTabs 同管理方式）；返回卸载函数。
 */
import mq from '@ckfw/utils/mq.js'
import { toggleAreaVisible } from '@ckfw/layout-free/stores/actions.js'
import { EventNames } from '../events/event-names'

const TARGETS = {
  [EventNames.chatToggle]: { nodeId: 'leaf_chat' },
  [EventNames.filetreeToggle]: { viewKey: 'filetree' },
  [EventNames.tasksToggle]: { nodeId: 'split_left_bottom' },
}

export function installAreaToggles() {
  const offs = []
  for (const [topic, target] of Object.entries(TARGETS)) {
    offs.push(mq.on(topic, () => {
      toggleAreaVisible(target)
    }))
  }
  return () => {
    for (const off of offs) {
      if (typeof off === 'function') off()
    }
  }
}