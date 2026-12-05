<template>
  <div class="input-box">
    <!-- INBOX 摘要条（2026-11-01）：输入框上方一行，展示**第一条**排队 / 插话项（超长省略号）；
         点击向上弹出**全量** inbox 列表（该会话全部 pending 项，桌面与手机两端共享，不按来源过滤）。
         每行末尾三个图标按钮：插话 / 取消插话 · 删除 · 撤回编辑（= 删除 + 内容回填输入框）。 -->
    <div v-if="queueCount > 0" class="inbox-bar">
      <Popover placement="top-start" :width="400" :close-on-content-click="false">
        <template #reference>
          <div class="inbox-bar-line" :title="rawText(firstInboxItem)">
            <Icon name="lightning" :size="13" />
            <span class="inbox-bar-text">{{ itemPreview(firstInboxItem) }}</span>
            <span class="inbox-bar-count">{{ queueCount }}</span>
            <Icon name="top" :size="12" />
          </div>
        </template>
        <div class="inbox-popover">
          <div class="inbox-pop-head">{{ $t('chat.inbox_title', { count: queueCount }) }}</div>
          <div v-if="queueItems.length === 0" class="queue-empty">{{ $t('chat.queue_empty') }}</div>
          <div
            v-for="it in queueItems"
            :key="it.id"
            class="inbox-item"
            :class="{ 'is-intent': it.inboxType === 'insert' }"
          >
            <span class="inbox-item-source">{{ sourceLabel(it) }}</span>
            <span class="inbox-item-content" :title="rawText(it)">{{ itemPreview(it) }}</span>
            <span class="inbox-item-actions">
              <Button
                text
                size="mini"
                :title="it.inboxType === 'insert' ? $t('chat.inbox_cancel_insert') : $t('chat.inbox_insert')"
                v-mq:[EventNames.chatQueueAction].click="{ id: it.id, action: it.inboxType === 'insert' ? 'revert' : 'insert' }"
              >
                <Icon :name="it.inboxType === 'insert' ? 'circle-close' : 'lightning'" :size="13" />
              </Button>
              <Button
                text
                size="mini"
                :title="$t('chat.queue_delete')"
                v-mq:[EventNames.chatQueueAction].click="{ id: it.id, action: 'delete' }"
              >
                <Icon name="delete" :size="13" />
              </Button>
              <Button
                text
                size="mini"
                :title="$t('chat.queue_recall')"
                v-mq:[EventNames.chatQueueAction].click="{ id: it.id, action: 'recall' }"
              >
                <Icon name="edit" :size="13" />
              </Button>
            </span>
          </div>
        </div>
      </Popover>
    </div>

    <!-- 附件区：图片缩略图 + 文件 chip（上传中显示状态，就绪后可删除） -->
    <div v-if="attachments.length" class="attach-list">
      <div v-for="(a, i) in attachments" :key="a.uid || i" class="attach-chip" :class="['attach-' + a.kind, { pending: a.pending }]">
        <img v-if="a.kind === 'image'" :src="a.url" class="attach-thumb" alt="" />
        <Icon v-else name="document" :size="13" />
        <span class="attach-name" :title="a.name">{{ a.name }}</span>
        <span v-if="a.pending" class="attach-status">{{ $t('chat.uploading') }}</span>
        <span v-else class="attach-remove" :title="$t('common.delete')" @click.stop="removeAttachment(i)">
          <Icon name="close" :size="12" />
        </span>
      </div>
    </div>

    <!-- 输入区上方一行：选择提示词（单选，25 §7）+ 已选 prompt 的 tag（`/<prompt-name>`，可移除）。
         选择器按钮**常驻**（未选中也显示）；提示词内容发送时并入 user 消息（零契约变更）。
         下方工具栏（.input-actions-left）不再承载提示词选择。 -->
    <div class="prompt-row">
      <Popover placement="top-start" :width="260">
        <template #reference>
          <Button text size="mini" class="prompt-pick-btn" :title="$t('chat.prompt_pick')" @click="loadPrompts">
            <Icon name="magic-stick" :size="13" />
            <span>{{ selectedPrompt ? promptTagOf(selectedPrompt.name) : $t('chat.prompt_pick') }}</span>
          </Button>
        </template>
        <div class="prompt-popover">
          <div v-if="promptsLoading" class="prompt-empty">{{ $t('common.loading') }}</div>
          <div v-else-if="promptOptions.length === 0" class="prompt-empty">{{ $t('chat.prompt_empty') }}</div>
          <template v-else>
            <!-- 「无」项：单选清除（等价 remove）；当前未选择时高亮为选中态 -->
            <div class="prompt-item prompt-item-none" :class="{ active: !selectedPrompt }" @click="onPickNone">
              <span class="prompt-item-name">{{ $t('chat.prompt_none') }}</span>
            </div>
            <div
              v-for="p in promptOptions"
              :key="p.path"
              class="prompt-item"
              :class="{ active: selectedPrompt && selectedPrompt.path === p.path }"
              @click="onPickPrompt(p)"
            >
              <span class="prompt-item-name">{{ promptTagOf(p.name) }}</span>
              <span v-if="p.description" class="prompt-item-desc" :title="p.description">{{ p.description }}</span>
              <span class="prompt-item-level">{{ $t('scenario.level.' + (p.level || 'user')) }}</span>
            </div>
          </template>
        </div>
      </Popover>
      <div v-if="selectedPrompt" class="prompt-tags">
        <Tag size="small" type="warning" :title="selectedPrompt.path">
          <span class="prompt-tag-name">{{ promptTagOf(selectedPrompt.name) }}</span>
          <span class="prompt-tag-remove" :title="$t('chat.prompt_remove')" @click.stop="removePrompt">
            <Icon name="close" :size="12" />
          </span>
        </Tag>
      </div>
    </div>

    <!-- 富文本输入区（contenteditable 自研轻量，不引入重型编辑器库）：
         普通文本自动增高；Enter 发送，Shift/Ctrl/Alt/Meta+Enter 换行；
         粘贴/拖入图片 → 附件；拖入文件 → chip；data-drop-target 供文件树拖入路径插入
         （2026-11-02 起输入框右上角趴一只小猫：下巴压在输入框上边框、身体被输入框遮住，
          输入框右侧露出一小节尾巴；睁眼/闭眼两张图交替 = 眨眼） -->
    <div class="input-area">
      <div class="cat-peek" aria-hidden="true">
        <img class="cat-face" :src="catSrc" alt="" draggable="false" />
      </div>
      <div
        ref="editRef"
        class="b-textarea--autosize richtext-input"
        contenteditable="true"
        data-drop-target="chat-input"
        :data-placeholder="$t('chat.input_placeholder')"
        @input="onEdit"
        @keydown="handleKeydown"
        @compositionstart="onCompositionStart"
        @compositionend="onCompositionEnd"
        @blur="onCompositionEnd"
        @paste="onPaste"
        @drop.prevent="onDrop"
        @dragover.prevent
      ></div>
      <div class="cat-tail" aria-hidden="true"></div>
    </div>
    <!-- INPUTVAL-1：单条消息 ≤16K 字符（contenteditable 无 maxlength → 输入/粘贴时截断 + 可见提示）。 -->
    <div v-if="overLimit" class="input-limit">{{ limitText }}</div>

    <div class="input-actions">
      <div class="input-actions-left">
        <!-- 上下文占用环（最近一次发给 LLM 的输入 token / 该 LLM 的上下文窗口）；
             始终显示：无用量数据（本会话尚未发生 LLM step）→ 空环。 -->
        <UsageRing :usage="usage" @open-config="$emit('open-config')" />
        <slot name="controls" />
      </div>
      <div class="input-actions-right">
        <!-- 发送 / 取消 = 同一个圆形图标按钮（位置重叠，不再并排两个按钮；2026-12-01）：
             有内容 → 发送（忙碌时按发送 = 入队，MessageList 按 isLoading 路由）；
             无内容 + 会话有任务 → 取消（红底白方块）；
             无内容 + 无任务 → 发送（蓝灰底，禁用）。 -->
        <button
          type="button"
          class="chat-action"
          :class="chatAction === 'cancel' ? 'is-cancel' : canSend ? 'is-send' : 'is-send is-idle'"
          :data-chat-action="chatAction"
          :title="chatActionTitle"
          :aria-label="chatActionTitle"
          :disabled="chatAction === 'send' && !canSend"
          @click="onChatAction"
        >
          <Icon :name="chatAction === 'cancel' ? 'stop' : 'arrow-up'" :size="18" />
        </button>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, nextTick, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { Button, Popover, Tag, message as uiMessage } from '@ckfw/components/ui/index.js'
import Icon from '@ckfw/components/icon/Icon.vue'
import mq from '@ckfw/utils/mq.js'
import { MsgTopics, GuiUploadKeys } from '../../events/msgkeys'
import { getFileUrl } from '../../api/file'
import { EventNames } from '../../events/event-names'
import { formatItemText } from '../../composables/useSendQueue'
import { useChatPrompts } from '../../composables/useChatPrompts'
import { composeUserText, promptTagOf } from '../../utils/chatPrompt'
import UsageRing from '../../components/common/UsageRing.vue'
// INPUTVAL-1：单条 ≤16K 字符；附件单文件 ≤20 MB、单条最多 9 个。
import {
  MAX_CHAT_CHARS, MAX_ATTACHMENT_BYTES, MAX_ATTACHMENTS,
  charLen, attachmentTooLarge, attachmentCountExceeded,
} from '../../utils/fieldRules'

const { t } = useI18n()

const props = defineProps({
  loading: { type: Boolean, default: false },
  // 待发队列（当前 LLM）指示
  queueCount: { type: Number, default: 0 },
  queueItems: { type: Array, default: () => [] },
  // 上下文占用（`llm-usage` 合并后的会话状态；null = 尚未发生 LLM step → 不渲染环）
  usage: { type: Object, default: null },
})

const emit = defineEmits(['send', 'cancel', 'open-config'])

// 富文本状态：text = 纯文本视图（innerText 同步）；attachments = 附件（图片/文件，含上传中）
const text = ref('')
const attachments = ref([])
const editRef = ref(null)
// IME 组合输入状态：中文/日文选词时 Enter 是「确认候选」，不得触发送出。
// WebView2/Chromium 的 KeyboardEvent.isComposing 在部分输入法下会滞后，故显式记录
// composition 生命周期，并在 keydown 同时看 keyCode 229（IME 处理键）。
const composing = ref(false)

// 输入框上沿的小猫（静态图，源 `image/cat1.png` / `image/cat2.png`，构建前投放 public）：
// cat1 = 睁眼、cat2 = 闭眼 → 定时切到闭眼 160ms 再切回 = 眨眼。
const CAT_OPEN = '/cat1.png'
const CAT_BLINK = '/cat2.png'
const catSrc = ref(CAT_OPEN)
let catBlinkInterval = null
let catBlinkTimer = null

// ── prompt 选择（知识库 `*.prompt.md`，25 §7）──
// 单选（文档未明示多选 → 置单选，属可扩展点）；选中后内容**并入 user 消息文本**（零契约变更），
// HTML 上以 `/<prompt-name>` 的 tag 显示（可移除）；发送 / 入队后随输入区一并清空（一次性注入）。
const {
  available: promptOptions,
  selected: selectedPrompt,
  loading: promptsLoading,
  load: loadPrompts,
  pick: pickPrompt,
  remove: removePrompt,
} = useChatPrompts()

async function onPickPrompt(p) {
  const ok = await pickPrompt(p)
  if (!ok) uiMessage.error(t('chat.prompt_load_failed', { name: promptTagOf(p && p.name) }))
}

// 「无（不使用提示词）」项：单选清除 —— 等价 remove()（未选 → 不注入任何提示词）。
function onPickNone() {
  removePrompt()
}

// 上传中（gui.upload 未回执）：禁止发送——避免把尚未落盘的附件引用发出去（图片发给 LLM 依赖落盘路径）。
// 已选 prompt（内容非空、即使未输入文本）也可发送：prompt 内容本身就是一条 user 消息
// （空内容 prompt 不构成可发送内容 → 与 MessageList 的「空文本不入轮」一致）。
const uploading = computed(() => attachments.value.some(a => a.pending))
const hasPromptContent = computed(() => !!(selectedPrompt.value && String(selectedPrompt.value.content || '').trim()))
// INPUTVAL-1：单条消息上限（按 Unicode 码点，与后端 maxChatInputChars 同口径）。
const overLimit = computed(() => charLen(text.value) > MAX_CHAT_CHARS)
const limitText = computed(() => t('fieldRules.messageTooLong', { len: charLen(text.value), max: MAX_CHAT_CHARS }))
/** 是否已有可发送内容（文本 / 附件 / 已选 prompt）——决定发送/取消图标互斥态 */
const hasContent = computed(() => !!(text.value.trim() || attachments.value.length || hasPromptContent.value))
const canSend = computed(() => !overLimit.value && !uploading.value && hasContent.value)

/**
 * 单一动作按钮（2026-12-01）：
 *   有内容 → send（忙碌时发送 = 入队）；无内容 + 会话有任务 → cancel；无内容 + 空闲 → send（禁用态）。
 */
const chatAction = computed(() => (hasContent.value || !props.loading ? 'send' : 'cancel'))
const chatActionTitle = computed(() => t(chatAction.value === 'cancel' ? 'common.cancel' : 'common.send'))

function onChatAction() {
  if (chatAction.value === 'cancel') {
    emit('cancel')
    return
  }
  handleSend()
}

// 摘要条展示**第一条** inbox 项（按服务端 created_at 升序，由 syncInbox 保序）。
const firstInboxItem = computed(() => props.queueItems[0] || null)

// 来源标识（桌面 / 手机 / 模型自动接续）：两端共享同一 inbox，不按来源过滤。
function sourceLabel(it) {
  const s = it?.payload?.source || it?.source || ''
  if (s === 'mobile') return t('chat.inbox_source_mobile')
  if (s === 'llm') return t('chat.inbox_source_llm')
  return t('chat.inbox_source_desktop')
}

// popover 列表项预览：每行一条（内容截断 + 省略号）
function itemPreview(it) {
  const content = formatItemText(it)
  return content.length > 40 ? content.slice(0, 40) + '…' : content
}

// 原始文本（title 提示完整内容）
function rawText(it) {
  return it?.payload?.text || it?.type || ''
}

// ── 编辑区 ──

function onEdit() {
  text.value = editRef.value ? editRef.value.innerText : ''
  // 超限 → 就地截断到上限（不静默扩大，也不阻止输入；提示条同时可见）。
  if (charLen(text.value) > MAX_CHAT_CHARS && editRef.value) {
    text.value = Array.from(text.value).slice(0, MAX_CHAT_CHARS).join('')
    editRef.value.innerText = text.value
    const sel = window.getSelection()
    if (sel) {
      const r = document.createRange()
      r.selectNodeContents(editRef.value)
      r.collapse(false)
      sel.removeAllRanges()
      sel.addRange(r)
    }
  }
  autoResize()
}

function autoResize() {
  const el = editRef.value
  if (!el) return
  el.style.height = 'auto'
  // 最小高度 = 3 行正文（行高 20px）+ 上下内边距 10px
  const minH = 70
  const maxH = 240
  const h = el.scrollHeight
  el.style.height = Math.min(Math.max(h, minH), maxH) + 'px'
  el.style.overflowY = h > maxH ? 'auto' : 'hidden'
}

// 序列化发送内容为 markdown 纯文本（20-gui）：
//   图片 → ![名](dir/名)；文件 → [名](dir/名)；随后接文本（附件在前）
//   引用 = **相对数据根**的 `dir/名`（server 落盘决定，见 61 §1 gui.upload）
//   + 已选 prompt（25 §7）：内容并入 user 消息文本头部（**零契约变更**：消息面字段不变）
function serialize() {
  const parts = []
  for (const a of attachments.value) {
    if (a.kind === 'image') parts.push(`![${a.name}](${a.ref})`)
    else parts.push(`[${a.name}](${a.ref})`)
  }
  const t = (text.value || '').trim()
  if (t) parts.push(t)
  return composeUserText(parts.join('\n'), selectedPrompt.value)
}

// 忙碌（loading）时不拦截：消息先入发送队列（MessageList onMessageSend → useSendQueue），
// turn 结束后由 drainQueue 自动发送（§3.4.1 发送键在忙碌态仍可用 = 自动入队，2026-12-01）。
function handleSend() {
  if (!canSend.value) return
  emit('send', serialize())
  clearEdit()
}

function clearEdit() {
  text.value = ''
  attachments.value = []
  removePrompt() // 已选 prompt 为**一次性注入**（内容已并入本次 user 消息）→ 发送后清空
  if (editRef.value) editRef.value.innerHTML = ''
  nextTick(() => autoResize())
}

// Enter 发送；Shift/Ctrl/Alt/Meta+Enter 换行（contenteditable 中 Ctrl/Alt/Meta+Enter 需手动插行）
// IME 组合输入中（选词 / 候选确认）一律不处理：Enter 属于输入法，不属于发送。
function onCompositionStart() {
  composing.value = true
}

function onCompositionEnd() {
  composing.value = false
}

function handleKeydown(e) {
  if (e.key !== 'Enter') return
  if (e.isComposing || e.keyCode === 229 || composing.value) return
  if (e.shiftKey || e.ctrlKey || e.altKey || e.metaKey) {
    if (!e.shiftKey) {
      e.preventDefault()
      document.execCommand('insertLineBreak')
    }
    return
  }
  e.preventDefault()
  handleSend()
}

// 粘贴：图片 → 上传附件；纯文本 → 光标处插入（防带样式 HTML）
function onPaste(e) {
  const files = e.clipboardData && e.clipboardData.files
  if (files && files.length) {
    e.preventDefault()
    for (const f of Array.from(files)) {
      if (f.type.startsWith('image/')) upload(f)
    }
    return
  }
  e.preventDefault()
  const pasted = e.clipboardData && e.clipboardData.getData('text/plain')
  if (pasted) insertAtCursor(pasted)
}

// 拖入：有文件 → 上传附件（本组件处理，stopPropagation 阻止冒泡到 document）；
// 无文件（文件树拖拽路径）→ 不处理，冒泡给 document onDocDrop 插入路径
function onDrop(e) {
  const files = e.dataTransfer && e.dataTransfer.files
  if (files && files.length) {
    e.stopPropagation()
    for (const f of Array.from(files)) upload(f)
  }
}

// 附件唯一标识自增序号（上传回执按 uid 定位，避免删除其它附件导致下标漂移）
let attachSeq = 0

// ── 附件上传（gui.upload → server 落盘 <数据根>/tmp/uploads/<name>，result 只回 name）──
// 先插入「上传中」chip（图片用本地 dataUrl 作缩略图即时可见），回执后补 ref=`tmp/uploads/<name>`
// 转为可发送；失败 → 移除该 chip 并明确报错（不静默丢）。
function upload(file) {
  // INPUTVAL-1：单文件 ≤20 MB、单条最多 9 个（超限明确提示，不上传）。
  if (attachmentTooLarge(file.size)) {
    uiMessage.warning(t('fieldRules.attachmentTooLarge', { max: MAX_ATTACHMENT_BYTES / (1024 * 1024) }))
    return
  }
  if (attachmentCountExceeded(attachments.value.length + 1)) {
    uiMessage.warning(t('fieldRules.tooManyAttachments', { max: MAX_ATTACHMENTS }))
    return
  }
  const kind = file.type && file.type.startsWith('image/') ? 'image' : 'file'
  const uid = 'att-' + (++attachSeq)
  attachments.value.push({ uid, kind, name: file.name, ref: '', url: '', pending: true })
  const find = () => attachments.value.find(a => a.uid === uid)
  readAsDataURL(file).then(dataUrl => {
    const a = find()
    if (a && kind === 'image') a.url = dataUrl // 本地预览（落盘前的缩略图）
    nextTick(() => autoResize())
    return mq.emit(MsgTopics.guiUpload, { name: file.name, data: dataUrl, kind, dir: 'tmp/uploads' })
  }).then((env) => {
    const res = env && env.backend && env.backend.result
    const a = find()
    if (!a) return
    const name = res && res[GuiUploadKeys.name]
    if (!name) throw new Error('upload: empty result')
    a.ref = 'tmp/uploads/' + name
    a.pending = false
    nextTick(() => autoResize())
  }).catch(e => {
    const i = attachments.value.findIndex(a => a.uid === uid)
    if (i >= 0) attachments.value.splice(i, 1)
    uiMessage.error(t('chat.upload_failed', { name: file.name }))
    console.warn('[InputBox] upload failed:', e)
  })
}

function readAsDataURL(file) {
  return new Promise((resolve, reject) => {
    const r = new FileReader()
    r.onload = () => resolve(r.result)
    r.onerror = reject
    r.readAsDataURL(file)
  })
}

function removeAttachment(i) {
  attachments.value.splice(i, 1)
}

// ── 光标位置插入（预览区选中文本 → 对话 / 文件树拖入路径）──
function insertAtCursor(insertText) {
  const el = editRef.value
  if (!el) {
    text.value += insertText
    return
  }
  el.focus()
  const sel = window.getSelection()
  if (sel && sel.rangeCount) {
    const range = sel.getRangeAt(0)
    range.deleteContents()
    const tn = document.createTextNode(insertText)
    range.insertNode(tn)
    range.setStartAfter(tn)
    range.collapse(true)
    sel.removeAllRanges()
    sel.addRange(range)
  } else {
    el.appendChild(document.createTextNode(insertText))
  }
  onEdit()
}

function onInsertText(payload) {
  // mq 回调直接收 payload（{text}），非事件对象
  if (payload && typeof payload === 'object' && payload.text) {
    insertAtCursor(payload.text)
  } else if (typeof payload === 'string' && payload) {
    insertAtCursor(payload)
  }
}

// canceled 队列简化 / 撤回：待发内容写回（含附件标记的 md 文本；缩略图回显为文本标记）
function onQueueRestore({ text: restored }) {
  if (!restored) return
  setEditText(text.value ? restored + '\n' + text.value : restored)
}

// 外部注入附件（截图按钮 / 后续拖入）：与粘贴/拖入图片同一链路。
// payload = {kind, name, ref, url?}（ref = 相对数据根的 `dir/名`，见 61 §1 gui.upload）。
function onInsertAttachment(payload) {
  if (!payload || !payload.ref) return
  attachments.value.push({
    kind: payload.kind || 'file', name: payload.name || 'attachment',
    ref: payload.ref, url: payload.url || '',
  })
  nextTick(() => autoResize())
}

function setEditText(t) {
  // 解析 md 附件标记（写回内容）→ 恢复为缩略图/chip + 纯文本
  const { attachments: atts, text: clean } = parseAttachmentMarkers(t)
  text.value = clean
  attachments.value = atts.map(a => ({
    kind: a.kind, name: a.name, ref: a.ref,
    url: getFileUrl(a.ref),
  }))
  if (editRef.value) {
    editRef.value.innerHTML = ''
    editRef.value.appendChild(document.createTextNode(clean))
  }
  placeCaretAtEnd()
  nextTick(() => autoResize())
}

// 从 md 文本提取附件标记：![名](dir/名) → image；[名](dir/名) → file（仅本地/上传引用，排除 http 链接）
function parseAttachmentMarkers(md) {
  const atts = []
  let clean = md
  clean = clean.replace(/!\[([^\]]*)\]\(([^)\s]+)\)/g, (m, name, ref) => {
    if (isLocalPath(ref)) atts.push({ kind: 'image', name: name || 'image', ref })
    return ''
  })
  clean = clean.replace(/\[([^\]]*)\]\(([^)\s]+)\)/g, (m, name, ref) => {
    if (isLocalPath(ref)) atts.push({ kind: 'file', name: name || 'file', ref })
    return ''
  })
  return { attachments: atts, text: clean.trim() }
}

// 本地引用判定：Windows 绝对路径（历史消息）或 相对数据根的上传引用（tmp/uploads/、screenshot/）。
function isLocalPath(p) {
  if (/^https?:/i.test(p)) return false
  return /^[A-Za-z]:[\\/]/.test(p) || /^(?:tmp\/uploads|screenshot)\//.test(p)
}

function placeCaretAtEnd() {
  const el = editRef.value
  if (!el) return
  el.focus()
  const range = document.createRange()
  range.selectNodeContents(el)
  range.collapse(false)
  const sel = window.getSelection()
  sel.removeAllRanges()
  sel.addRange(range)
}

let unsubInsertText = null
let unsubChatSend = null
let unsubQueueRestore = null
let unsubInsertAttachment = null

onMounted(() => {
  unsubInsertText = mq.on(EventNames.chatInsertText, onInsertText)
  unsubChatSend = mq.on(EventNames.chatSend, handleSend)
  unsubQueueRestore = mq.on(EventNames.chatQueueRestore, onQueueRestore)
  unsubInsertAttachment = mq.on(EventNames.chatInsertAttachment, onInsertAttachment)
  nextTick(() => autoResize())
  // 小猫眨眼：每 4s 闭眼 160ms（两个定时器在卸载时都要清，避免组件销毁后仍改状态）。
  catBlinkInterval = setInterval(() => {
    catSrc.value = CAT_BLINK
    catBlinkTimer = setTimeout(() => { catSrc.value = CAT_OPEN }, 160)
  }, 4000)
})

onUnmounted(() => {
  if (unsubInsertText) unsubInsertText()
  if (unsubChatSend) unsubChatSend()
  if (unsubQueueRestore) unsubQueueRestore()
  if (unsubInsertAttachment) unsubInsertAttachment()
  if (catBlinkInterval) clearInterval(catBlinkInterval)
  if (catBlinkTimer) clearTimeout(catBlinkTimer)
})
</script>

<style scoped>
.input-box {
  /* 右侧多留 6px：给输入框右侧「露出的猫尾巴」腾出不被裁的空间 */
  padding: 8px 14px 8px 8px;
  border-top: 1px solid var(--border);

  flex-shrink: 0;
}

/* 输入区（小猫 / 尾巴的定位容器）：猫与尾巴均为**绝对定位**，不占布局、不撑开输入区 */
.input-area {
  position: relative;
}

/* 小猫：只显示露在输入框上沿以上的头（下巴切在上边框线上），身体部分被裁掉 → 等同被输入框遮住。
   `bottom: 100%` 使可见区域的底边与输入框上边框重合；z-index 低于输入框（白底压住身体）。
   绝对定位向上浮出：与上方「提示词行」的右侧空区重叠，但不改变任何元素位置。
   **宽度只留头部包围盒**（原图 512x477 中头部占 x=38..364，按 110px 渲染即 8..78px）：
   容器 70px + 图片左移 8px，消除原图右侧 30px 空白 → 猫头右缘 = 输入框右边框 - 2px。 */
.cat-peek {
  position: absolute;
  right: 2px;
  bottom: 100%;
  width: 70px;
  height: 46px;
  overflow: hidden;
  pointer-events: none;
  user-select: none;
  z-index: 0;
}
/* 原图 512x477（透明底）：宽 110 → 高 102.5，上沿 46px 恰好切在下巴处 */
.cat-face {
  position: absolute;
  left: -8px;
  top: 0;
  width: 110px;
  height: auto;
  -webkit-user-drag: none;
}

/* 尾巴：同一张图取右下角尾巴区域（原图 368,272 起的 144x153），压在输入框右侧、
   内侧一半被输入框白底遮住 → 只露出一小节。
   `top` 为到输入框**上边框**的固定距离（不用 50%：输入框长高时尾巴不能跟着往下跑）。
   `right` 与 `.cat-peek` 同向平移 4px（6px → 2px），保证头与尾巴仍是同一只猫。 */
.cat-tail {
  position: absolute;
  right: -16px;
  top: 6px;
  width: 31px;
  height: 33px;
  background-image: url('/cat1.png');
  background-repeat: no-repeat;
  background-size: 110px auto;
  background-position: -79px -58.4px;
  pointer-events: none;
  z-index: 0;
}

.b-textarea--autosize {
  width: 100%;
  padding: 5px 11px;
  border: 1px solid var(--border);
  /* 圆角比全局 --border-radius(4px) 略大：猫咪趴边的视觉更柔和 */
  border-radius: 10px;
  font-size: var(--font-size-sm);
  /* 内部底：同时作为遮挡猫身/尾巴内侧的不透明层（故需 z-index 高于 .cat-peek / .cat-tail）。
     THEME-1 三主题：用输入底 token（light=白 / dark=#313244 / nord=#434c5e）——
     写死 #fff 会让暗色主题下整个输入区仍是一块白板。 */
  background: var(--input-bg);
  position: relative;
  z-index: 1;
  color: var(--text-primary);
  outline: none;
  transition: border-color 0.2s;
  box-sizing: border-box;
  line-height: 20px;
  font-family: inherit;
  /* 最小高度 = 3 行正文（20px × 3）+ 上下内边距 10px */
  min-height: 70px;
  max-height: 240px;
}
.b-textarea--autosize:focus {
  border-color: var(--accent);
}
/* 预览区选中文本拖拽悬停时的高亮提示 */
.b-textarea--autosize.drag-over {
  border-color: var(--accent);
  box-shadow: 0 0 0 2px rgba(64, 158, 255, 0.18);
}

/* 富文本编辑区：纯文本换行保留、空态 placeholder */
.richtext-input {
  white-space: pre-wrap;
  word-break: break-word;
  overflow-y: auto;
  user-select: text;
}
.richtext-input:empty::before {
  content: attr(data-placeholder);
  color: var(--text-muted, #999);
  pointer-events: none;
}
/* 输入超长提示（INPUTVAL-1：≤16K 字符；粘贴截断 + 可见提示） */
.input-limit {
  margin-top: 4px;
  font-size: 12px;
  color: var(--danger);
}

/* 附件区 */
.attach-list {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 6px;
}
.attach-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  max-width: 220px;
  padding: 3px 8px 3px 4px;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: var(--bg-secondary, #f5f5f5);
  font-size: 12px;
  color: var(--text-primary);
}
.attach-thumb {
  width: 28px;
  height: 28px;
  object-fit: cover;
  border-radius: 4px;
  flex-shrink: 0;
}
.attach-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* 上传中：chip 降透明度 + 状态文案（发送按钮同时禁用，见 canSend） */
.attach-chip.pending {
  opacity: 0.6;
}
.attach-status {
  flex-shrink: 0;
  color: var(--text-muted, #999);
  white-space: nowrap;
}
.attach-remove {
  flex-shrink: 0;
  cursor: pointer;
  color: var(--text-muted, #999);
  padding: 0 2px;
}
.attach-remove:hover {
  color: var(--danger, #f56c6c);
}

/* ── 输入区上方一行：提示词选择器 + 已选 tag（`/<prompt-name>`；25 §7）── */
.prompt-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 6px;
}
.prompt-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.prompt-tag-name {
  font-weight: 600;
}
.prompt-tag-remove {
  margin-left: 6px;
  cursor: pointer;
  opacity: 0.7;
}
.prompt-tag-remove:hover {
  opacity: 1;
}

/* ── prompt 选择器（输入区上方；popover 内容）── */
.prompt-pick-btn {
  font-size: 12px;
}
.prompt-popover {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 260px;
  overflow-y: auto;
}
.prompt-empty {
  font-size: 12px;
  color: var(--text-muted, #999);
  padding: 4px 0;
}
.prompt-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px 6px;
  border-radius: 4px;
  cursor: pointer;
}
.prompt-item:hover {
  background: var(--bg-hover, #f0f0f0);
}
.prompt-item.active {
  background: var(--accent, #409eff);
  color: #fff;
}
/* 「无」项：置于列表顶部，用分隔线与可选提示词区分 */
.prompt-item-none {
  border-bottom: 1px solid var(--border);
  border-radius: 4px 4px 0 0;
  margin-bottom: 4px;
}
.prompt-item-name {
  flex-shrink: 0;
  font-size: 12px;
  font-weight: 600;
}
.prompt-item-desc {
  flex: 1;
  min-width: 0;
  font-size: 11px;
  color: var(--text-muted, #999);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.prompt-item.active .prompt-item-desc {
  color: #fff;
  opacity: 0.85;
}
.prompt-item-level {
  flex-shrink: 0;
  font-size: 10px;
  color: var(--text-muted, #999);
}
.prompt-item.active .prompt-item-level {
  color: #fff;
  opacity: 0.85;
}

.input-actions {
  display: flex;
  justify-content: space-between;
  align-items: center;
  /* P0-2：chat 列压到最小 280px 时左侧控件（场景/LLM Tag + 图标 + prompt + 队列）曾溢出被裁；
     允许换行 + 组间 gap → 右侧发送键始终可见可用。 */
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 8px;
}

.input-actions-left {
  display: flex;
  align-items: center;
  gap: 6px;
  /* 左侧组自身可换行（控件逐个折行），min-width: 0 允许收缩，不撑破父容器 */
  flex-wrap: wrap;
  min-width: 0;
}

.input-actions-right {
  display: flex;
  align-items: center;
  gap: 6px;
  /* 换行到第二行时仍靠右（左组占据首行）；且不因 flex 收缩而挤压发送键 */
  margin-left: auto;
  flex-shrink: 0;
}

/* 发送 / 取消：同一个圆形图标按钮（2026-12-01）。
   发送 = 蓝底白色 ↑（箭头 + 竖线）；取消 = 红底白色方块（stop 为实心矩形）；
   空闲空内容 = 蓝灰底（禁用观感）。 */
.chat-action {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 34px;
  height: 34px;
  padding: 0;
  border: none;
  border-radius: 50%;
  color: #fff;
  background: var(--accent, #409eff);
  cursor: pointer;
  flex: none;
  transition: background 0.15s ease, filter 0.15s ease;
}

.chat-action.is-send:hover:not(:disabled) {
  filter: brightness(1.07);
}

.chat-action.is-send.is-idle,
.chat-action.is-send:disabled {
  /* 蓝灰：避免「有内容可发」与「空内容」共用高饱和主色 */
  background: color-mix(in srgb, var(--accent, #409eff) 34%, #8b98a5);
  color: #fff;
  cursor: default;
  filter: none;
}

.chat-action.is-cancel {
  background: var(--danger, #dc3545);
}

.chat-action.is-cancel:hover {
  filter: brightness(1.08);
}

.chat-action :deep(svg) {
  display: block;
}

/* INBOX 摘要条（输入框上方一行；点击向上弹出全量列表） */
.inbox-bar {
  margin-bottom: 4px;
}

.inbox-bar-line {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 3px 8px;
  border: 1px solid var(--border);
  border-radius: 6px;
  font-size: 12px;
  color: var(--accent);
  cursor: pointer;
  user-select: none;
}

.inbox-bar-line:hover {
  background: var(--bg-hover, #f0f0f0);
}

.inbox-bar-text {
  flex: 1;
  min-width: 0;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inbox-bar-count {
  flex-shrink: 0;
  min-width: 16px;
  height: 16px;
  line-height: 16px;
  text-align: center;
  border-radius: 8px;
  background: var(--accent);
  color: var(--bg-secondary);
  font-size: 11px;
  padding: 0 4px;
}

.inbox-popover {
  display: flex;
  flex-direction: column;
  gap: 2px;
  max-height: 320px;
  overflow-y: auto;
}

.inbox-pop-head {
  font-size: 12px;
  color: var(--text-muted, #999);
  padding: 2px 4px 4px;
}

.inbox-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px 6px;
  border-radius: 4px;
}

.inbox-item:hover {
  background: var(--bg-hover, #f0f0f0);
}

/* 已登记插话意向：左侧强调色条 */
.inbox-item.is-intent {
  box-shadow: inset 2px 0 0 var(--accent);
}

.inbox-item-source {
  flex-shrink: 0;
  font-size: 11px;
  color: var(--text-muted, #999);
  min-width: 28px;
}

.inbox-item-content {
  flex: 1;
  min-width: 0;
  font-size: 12px;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inbox-item-actions {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 2px;
  color: var(--text-muted, #999);
}

.queue-empty {
  font-size: 12px;
  color: var(--text-muted, #999);
  padding: 4px 0;
}
</style>
