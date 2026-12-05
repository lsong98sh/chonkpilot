/**
 * 恢复（resume ≠ continue，2026-12-01）源码守卫：
 *   - 主会话异常中断（断网/强制退出）且有被中断工具 → 聊天窗口出现【恢复】横幅；
 *   - 恢复由服务端权威判定（llm-resume-status），前端只展示/触发（llm-resume）；
 *   - 恢复中显示 processed/total（不静默等待）；终态走 llm-complete 收口；
 *   - 用户主动取消不可恢复；纯推理中断走「继续」（不是恢复）。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readSrc, readRepo } from './support/feSource.mjs'

test('事件名：恢复状态查询/受理/进度（与 61 契约一致）', () => {
  const names = readSrc('events/event-names.js')
  assert.match(names, /llmResumeStatus: 'llm-resume-status'/)
  assert.match(names, /llmResume: 'llm-resume'/)
  assert.match(names, /sessionResumeProgress: 'session-resume-progress'/)
  const schema = JSON.parse(readRepo('docs/spec/60-reference/61-messages.schema.json'))
  const topic = (name) => schema.topics.find((t) => t.topic === name)
  assert.equal(topic('llm-resume-status').busTopic, 'session-resume-status')
  assert.equal(topic('llm-resume').busTopic, 'session-resume')
  assert.ok(topic('session-resume-progress').event.resume_phase)
})

test('MessageList：恢复状态由服务端判定；恢复动作 ≠ 继续', () => {
  const src = readSrc('views/chat/MessageList.vue')

  // 只在主会话（viewer=false）查询；加载后与中断终态后重查。
  assert.match(src, /import \{[\s\S]{0,400}getResumeStatus, publishResume,[\s\S]{0,80}\} from '\.\.\/\.\.\/api\/chat'/)
  assert.match(src, /async function refreshResumeStatus\(\) \{\s*if \(props\.viewer\) return/)
  assert.match(src, /const resumeAvailable = ref\(false\)/)
  assert.match(src, /const resumeState = ref\('idle'\)/)
  assert.match(src, /await getResumeStatus\(sid, resolveDialogId\(\) \|\| sessionDialogOf\(sid\), props\.workDir, props\.dataDir\)/)
  // 历史加载 / 会话切换后查询（崩溃遗留 running 的就地修复依赖它）
  assert.match(src, /refreshResumeStatus\(\) \/\/ 重启：定向修复/)

  // 恢复动作：独立入口（publishResume），不复用 llm-start{continue} / chat-continue。
  assert.match(src, /async function resumeSession\(\)/)
  assert.match(src, /await publishResume\(sid, resumeTurnId\.value, resolveDialogId\(\) \|\| sessionDialogOf\(sid\), props\.workDir, props\.dataDir\)/)
  assert.doesNotMatch(src, /resumeSession[\s\S]{0,200}publishLLMContinue/, '恢复不得复用「继续」通路')

  // 进度事件 + 终态收口
  assert.match(src, /mq\.on\(EventNames\.sessionResumeProgress, onResumeProgress\)/)
  assert.match(src, /if \(typeof d\.processed === 'number'\) resumeProcessed\.value = d\.processed/)
  assert.match(src, /const wasResuming = resumeState\.value === 'running'/)
  assert.match(src, /if \(wasResuming \|\| wasInterrupted\) refreshResumeStatus\(\)/)

  // 暴露给 ChatPanel（横幅 + 动作）
  assert.match(src, /resumeAvailable, resumeState, resumePhase, resumeProcessed, resumeTotal, resumeSession/)
})

test('ChatPanel：恢复横幅（可点击 → 恢复；进行中显示 n/N）', () => {
  const src = readSrc('views/chat/ChatPanel.vue')
  assert.match(src, /messageListRef\?\.resumeState === 'running'/)
  assert.match(src, /messageListRef\?\.resumeAvailable/)
  assert.match(src, /\$t\('chat\.resume_hint'\)/)
  assert.match(src, /\$t\('chat\.resume_action'\)/)
  assert.match(src, /@click="messageListRef\?\.resumeSession\(\)"/)
  assert.match(src, /chat\.resuming/)
  // 有恢复入口/恢复中时隐藏「继续 / 重试」操作区：恢复与继续互斥，避免用户走错通路。
  assert.match(src, /v-if="!messageListRef\?\.resumeAvailable && messageListRef\?\.resumeState !== 'running' && \(messageListRef\?\.showContinue/)
  // 信息态样式（强调色），不是错误告警条
  assert.match(src, /\.llm-resume-hint \{[\s\S]{0,120}border-color: var\(--accent\)/)
})

test('恢复 API：响应解包 backend.result（未受理 → accepted:false）', () => {
  const api = readSrc('api/chat.js')
  assert.match(api, /export function getResumeStatus\(/)
  assert.match(api, /export function publishResume\(/)
  assert.match(api, /backend\.result && typeof backend\.result === 'object' \? backend\.result : \{ accepted: true \}/)
})