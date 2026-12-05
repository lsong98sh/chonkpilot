/**
 * 聊天发送 / 取消按钮（2026-12-01）源码守卫：
 * 同一圆形图标按钮互斥显示——有内容=发送（蓝底 ↑）；空内容+会话有任务=取消（红底白方块）；
 * 空内容+空闲=发送（蓝灰禁用）。不再并排「发送 / 取消 / 入队」多个按钮。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readSrc } from './support/feSource.mjs'

test('聊天发送/取消：同一圆形图标按钮，状态互斥（蓝↑ / 红白方块 / 空闲蓝灰）', () => {
  const box = readSrc('views/chat/InputBox.vue')

  // 状态机：有内容 → send；无内容 + loading → cancel；无内容 + 空闲 → send（禁用观感）
  assert.match(box, /const hasContent = computed\(/)
  assert.match(
    box,
    /const chatAction = computed\(\(\) => \(hasContent\.value \|\| !props\.loading \? 'send' : 'cancel'\)\)/,
  )
  assert.match(
    box,
    /const canSend = computed\(\(\) => !overLimit\.value && !uploading\.value && hasContent\.value\)/,
  )

  // 同一个按钮 + data 标记 + 互斥禁用
  assert.match(box, /:data-chat-action="chatAction"/)
  assert.match(box, /chatAction === 'cancel' \? 'is-cancel' : canSend \? 'is-send' : 'is-send is-idle'/)
  assert.match(box, /:disabled="chatAction === 'send' && !canSend"/)
  assert.match(box, /Icon :name="chatAction === 'cancel' \? 'stop' : 'arrow-up'"/)

  // 点击分派：cancel → emit('cancel')；send → handleSend（忙碌时 MessageList 自动入队）
  assert.match(box, /function onChatAction\(\)/)
  assert.match(box, /if \(chatAction\.value === 'cancel'\) \{\s*emit\('cancel'\)/)
  assert.doesNotMatch(box, /handleQueue/, '不再保留独立入队按钮路径')

  // 图标按钮配色（蓝 / 红 / 蓝灰）
  assert.match(box, /\.chat-action\.is-cancel \{\s*background: var\(--danger/)
  assert.match(box, /\.chat-action\.is-send\.is-idle,[\s\S]{0,120}background: color-mix\(in srgb, var\(--accent/)

  // 右侧操作区只渲染一个 button（发送/取消重叠）
  const start = box.indexOf('class="input-actions-right"')
  assert.ok(start > 0)
  const rightBlock = box.slice(start, box.indexOf('</div>', start))
  assert.equal((rightBlock.match(/<button/g) || []).length, 1, '发送/取消必须是同一个按钮')

  const panel = readSrc('views/chat/ChatPanel.vue')
  assert.doesNotMatch(panel, /handleQueue|@queue=/)
})