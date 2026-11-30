/**
 * 会话排序 + 状态标识（2026-11-28 定稿）纯逻辑守卫。
 *
 *  - 排序：项目内「置顶区 + 非置顶区」各自按 user_activity_at（缺省 updated_at）倒序；
 *    归档项单独置底（仅 showArchived 时展示）。
 *  - 状态优先级：等待回复 > 执行中 > 等待任务完成 > 错误暂停 > idle 未读 > 无。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { orderSessions, archivedSessions } from '../src/utils/sessionOrder.js'
import { useSessionStatusStore, SESSION_STATUS } from '../src/stores/sessionStatus.js'

function s(id, extra = {}) {
  return { session_id: id, title: id, ...extra }
}

test('会话排序：置顶区 + 非置顶区各自按用户活动倒序，归档置底', () => {
  const list = [
    s('normal-old', { user_activity_at: '2026-11-01T00:00:00Z' }),
    s('normal-new', { user_activity_at: '2026-11-03T00:00:00Z' }),
    s('pin-old', { pinned: true, user_activity_at: '2026-11-01T00:00:00Z' }),
    s('pin-new', { pinned: true, user_activity_at: '2026-11-04T00:00:00Z' }),
    s('arch', { archived: true, user_activity_at: '2026-11-05T00:00:00Z' }),
  ]
  assert.deepEqual(orderSessions(list).map((x) => x.session_id),
    ['pin-new', 'pin-old', 'normal-new', 'normal-old'],
    '默认不显示归档；置顶区优先，区内按用户活动倒序')
  assert.deepEqual(orderSessions(list, { showArchived: true }).map((x) => x.session_id),
    ['pin-new', 'pin-old', 'normal-new', 'normal-old', 'arch'],
    '显示归档时置底（即便归档项活动时间最新）')
  assert.deepEqual(archivedSessions(list).map((x) => x.session_id), ['arch'])
})

test('会话排序：缺 user_activity_at 的旧行回落 updated_at', () => {
  const list = [
    s('a', { updated_at: '2026-11-02T00:00:00Z' }),
    s('b', { updated_at: '2026-11-03T00:00:00Z' }),
  ]
  assert.deepEqual(orderSessions(list).map((x) => x.session_id), ['b', 'a'])
})

test('状态优先级：等待回复 > 执行中 > 等待任务完成 > 错误暂停 > idle 未读 > 无', () => {
  setActivePinia(createPinia())
  const st = useSessionStatusStore()
  const row = s('x')

  st.running.x = { toolNames: [], workDir: '' }
  st.asks.x = true
  assert.equal(st.statusOf(row), SESSION_STATUS.ASK, '有未答 ask → 等待回复')
  delete st.asks.x

  st.running.x = { toolNames: ['ask_user'], workDir: '' }
  assert.equal(st.statusOf(row), SESSION_STATUS.ASK, '在跑工具含 ask_user → 等待回复')
  st.running.x = { toolNames: ['file_read'], workDir: '' }
  assert.equal(st.statusOf(row), SESSION_STATUS.RUNNING, '运行中优先于任务/错误/idle')

  delete st.running.x
  st.taskActive.x = true
  assert.equal(st.statusOf(row), SESSION_STATUS.TASK, '后台任务树非终态 → 等待任务完成')

  delete st.taskActive.x
  st.lastStatus.x = 'error'
  assert.equal(st.statusOf(row), SESSION_STATUS.ERROR, '错误终态 → 错误暂停')

  st.lastStatus.x = 'complete'
  st.idleUnread.x = true
  assert.equal(st.statusOf(row), SESSION_STATUS.IDLE, '正常终态未读 → idle 标识')
  st.markRead('x')
  assert.equal(st.statusOf(row), SESSION_STATUS.NONE, '点击后 idle 消失')

  st.lastStatus.x = 'interrupted'
  assert.equal(st.statusOf(row), SESSION_STATUS.NONE, '用户取消 → 无标识')
})

test('状态回填：列表行 notify_unread 映射为 idle 未读', () => {
  setActivePinia(createPinia())
  const st = useSessionStatusStore()
  const row = s('n', { notify_unread: true })
  st.syncRows([row])
  assert.equal(st.statusOf(row), SESSION_STATUS.IDLE)
})
