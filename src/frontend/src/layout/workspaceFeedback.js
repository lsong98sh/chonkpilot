/**
 * workspace-action 失败反馈（全局一次）。
 *
 * v-mq / 菜单触发不 await 动作应答，失败不能静默：
 * 后端 `workspace-action` 失败时定向广播 `workspace-action-failed{instance_id,message,code}`
 * （只投源窗口），本模块按 code 映射文案并 toast。成功路径由
 * `data-session-meta-changed` / `gui.project.changed` 广播驱动，不需要这里处理。
 */
import mq from '@ckfw/utils/mq.js'
import { message } from '@ckfw/components/ui/index.js'
import { i18n } from '../plugins/i18n'
import { EventNames } from '../events/event-names'

const CODE_KEYS = {
  bad_kind: 'fileTree.project_action_failed',
  bad_request: 'fileTree.project_action_failed',
  project_required: 'fileTree.project_action_failed',
  project_in_use: 'fileTree.project_in_use',
  session_required: 'fileTree.session_action_failed',
  session_meta_unavailable: 'fileTree.session_action_failed',
  session_meta_failed: 'fileTree.session_meta_failed',
}

function textOf(d) {
  const code = String((d && d.code) || '')
  const key = CODE_KEYS[code]
  if (key && i18n && i18n.global && i18n.global.te(key)) return i18n.global.t(key)
  return String((d && d.message) || '')
}

/** 安装全局失败提示（返回退订函数；应用生命周期内常驻）。 */
export function installWorkspaceFeedback() {
  return mq.on(EventNames.workspaceActionFailed, (d) => {
    const text = textOf(d)
    if (text) message.error(text)
  })
}
