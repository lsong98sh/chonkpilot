<template>
  <div class="session-transcript">
    <!-- 群聊：展示板（只读，按会话加载参与者 + 板面） -->
    <GroupChatBoard v-if="isGroup" :session-id="sessionId" />
    <!-- 普通 / 单聊：只读消息列表（固定会话；不跟随全局 session-changed） -->
    <MessageList
      v-else-if="sessionId"
      :session-id="sessionId"
      :dialog-id="dialogId"
      :top-session-id="topSessionId"
      :viewer="true"
      :follow-selection="false"
      direction="bottom"
    />
    <div v-else class="st-empty">{{ $t('taskView.transcript_no_session') }}</div>
  </div>
</template>

<script setup>
/**
 * 预览区 · 会话聊天记录（v10，2026-11-30）。
 *
 * 由 tasktree 的会话信息页入口打开：`preview-tab-open{kind:'session-transcript', session_id,
 * dialog_id, top_session_id}` → `CodeView` 按 **session 去重**（同一会话复用同一页签）。
 *
 * 只读：`MessageList viewer=true` 常驻订阅本会话事件、**不跟随**全局 `session-changed`；
 * 群聊走既有 `GroupChatBoard`（参与者/板面展示板）。
 */
import { computed, onMounted, ref } from 'vue'
import MessageList from '../chat/MessageList.vue'
import GroupChatBoard from '../chat/GroupChatBoard.vue'
import { getSession } from '../../api/session'
import { isGroupChatKind } from '../../utils/groupchat.js'

const props = defineProps({
  sessionId: { type: String, default: '' },
  dialogId: { type: String, default: '' },
  topSessionId: { type: String, default: '' },
})

const kind = ref('')

const isGroup = computed(() => isGroupChatKind(kind.value))

onMounted(async () => {
  if (!props.sessionId) return
  try {
    const data = await getSession(props.sessionId)
    kind.value = (data && data.kind) || ''
  } catch (e) {
    console.warn('[SessionTranscriptView] data-session-get failed:', e)
  }
})
</script>

<style scoped>
.session-transcript {
  height: 100%;
  min-height: 0;
  min-width: 0;
  display: flex;
}

.session-transcript > * {
  flex: 1;
  min-width: 0;
  min-height: 0;
}

.st-empty {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--text-muted, var(--text-secondary));
  font-size: 12px;
}
</style>