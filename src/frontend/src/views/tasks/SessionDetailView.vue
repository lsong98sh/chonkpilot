<template>
  <div class="session-detail">
    <div class="sd-head">
      <Icon name="chat-dot-square" :size="14" />
      <span class="sd-title">{{ title }}</span>
      <Tag v-if="sessionId" size="small" type="info" class="sd-id">#{{ sessionId.slice(0, 8) }}</Tag>
      <span class="grow" />
      <Button size="small" type="primary" @click="openTranscript">
        {{ $t('taskView.session_view_transcript') }}
      </Button>
      <Button size="small" @click="openWindow">
        {{ $t('taskView.session_open_window') }}
      </Button>
    </div>

    <div class="sd-body">
      <dl class="sd-rows">
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_title') }}</dt>
          <dd class="mono">{{ title }}</dd>
        </div>
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_id') }}</dt>
          <dd class="mono">{{ sessionId || '—' }}</dd>
        </div>
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_kind') }}</dt>
          <dd>{{ kind || '—' }}</dd>
        </div>
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_status') }}</dt>
          <dd>{{ status || '—' }}</dd>
        </div>
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_parent') }}</dt>
          <dd class="mono">{{ parentId || '—' }}</dd>
        </div>
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_top') }}</dt>
          <dd class="mono">{{ topSession || '—' }}</dd>
        </div>
        <div class="sd-row">
          <dt>{{ $t('taskView.session_info_agent') }}</dt>
          <dd>{{ agent || '—' }}</dd>
        </div>
      </dl>

      <p class="sd-tip">{{ $t('taskView.session_info_hint') }}</p>
    </div>
  </div>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@ckfw/components/icon/Icon.vue'
import { Button, Tag, message } from '@ckfw/components/ui/index.js'
import mq from '@ckfw/utils/mq.js'
import { EventNames } from '../../events/event-names'
import { getSession } from '../../api/session'
import { openChat } from '../../composables/useChatWindows'

/**
 * tasktree「工具下的会话」节点 → 右侧信息页（v10，2026-11-30）。
 *
 * 展示：标题 / session_id / kind / status / parent / top / agent；
 * 两个入口：
 *   · 查看聊天记录 → `preview-tab-open{kind:'session-transcript', session_id, dialog_id, top_session_id}`
 *     （预览区按 session 去重打开只读记录）；
 *   · 在新窗口查看 → `gui.window.open-chat`（既有 openChat，幂等激活）。
 *
 * 数据：任务树节点提供 status / top_session / parent_node_id；会话行（data-session-get）
 * 提供 title / kind / parent_id / dialog_id / agent。标题/kind 变化时重读（事件驱动，零 watch）。
 */
const props = defineProps({
  sessionId: { type: String, default: '' },
  /** tasktree 的 session 节点（可空：只按 session_id 展示） */
  node: { type: Object, default: null },
})

const { t } = useI18n()
const info = ref(null)
const dialogId = ref('')

const title = computed(() => info.value?.title || props.node?.title || props.sessionId || '')
const kind = computed(() => info.value?.kind || props.node?.kind || '')
const status = computed(() => props.node?.status || info.value?.last_status || info.value?.lifecycle || '')
const parentId = computed(() => info.value?.parent_id || props.node?.parent_node_id || '')
const topSession = computed(() => props.node?.top_session || info.value?.parent_id || props.sessionId || '')
const agent = computed(() => info.value?.agent || '')

async function load() {
  const sid = props.sessionId
  if (!sid) return
  try {
    const data = await getSession(sid)
    info.value = data || null
    dialogId.value = (data && data.dialog_id) || ''
  } catch (e) {
    console.warn('[SessionDetailView] data-session-get failed:', e)
  }
}

/** 查看聊天记录：预览区功能页（同一 session 复用同一页签） */
function openTranscript() {
  const sid = props.sessionId
  if (!sid) return
  mq.emit(EventNames.previewTabOpen, {
    kind: 'session-transcript',
    session_id: sid,
    dialog_id: dialogId.value,
    top_session_id: topSession.value,
    title: title.value,
  })
}

/** 在新窗口查看：既有纯对话窗口（幂等；已开则激活） */
async function openWindow() {
  const sid = props.sessionId
  if (!sid) return
  const r = await openChat(sid, dialogId.value)
  if (!r || !r.ok) message.warning(t('taskView.session_open_window_failed'))
}

const _unsubs = []
onMounted(() => {
  load()
  // 标题/终态变化 → 重读会话行（幂等；只认本会话）
  const onMaybe = (d) => {
    const sid = (d && (d.session_id || d.session || d.id)) || ''
    if (sid && sid !== props.sessionId) return
    load()
  }
  for (const ev of [EventNames.sessionRefresh, EventNames.sessionNew, EventNames.sessionTitleChanged, EventNames.llmComplete]) {
    _unsubs.push(mq.on(ev, onMaybe))
  }
})
onUnmounted(() => {
  for (const fn of _unsubs) fn()
  _unsubs.length = 0
})
</script>

<style scoped>
.session-detail {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  min-width: 0;
}

.sd-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-bottom: 1px solid var(--border);
  background: var(--bg-tertiary);
}

.sd-title {
  font-weight: 600;
  font-size: 13px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sd-id {
  flex: none;
}

.sd-head .grow {
  flex: 1;
}

.sd-body {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 12px;
}

.sd-rows {
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
  border: 1px solid var(--border);
  border-radius: 6px;
  overflow: hidden;
}

.sd-row {
  display: flex;
  gap: 8px;
  padding: 6px 10px;
  background: var(--bg-primary);
  font-size: 12px;
}

.sd-row:nth-child(odd) {
  background: var(--bg-secondary);
}

.sd-row dt {
  flex: none;
  width: 96px;
  color: var(--text-muted, var(--text-secondary));
}

.sd-row dd {
  margin: 0;
  min-width: 0;
  overflow-wrap: anywhere;
}

.mono {
  font-family: var(--font-mono, ui-monospace, SFMono-Regular, Consolas, monospace);
}

.sd-tip {
  margin: 10px 2px 0;
  color: var(--text-muted, var(--text-secondary));
  font-size: 11px;
  line-height: 1.7;
}
</style>