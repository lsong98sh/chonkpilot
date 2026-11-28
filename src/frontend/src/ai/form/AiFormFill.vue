<template>
  <div class="ai-fill">
    <button type="button" class="ai-fill-trigger" @click="openPanel">
      <Icon name="bot" :size="14" /> {{ t('aiForm.trigger') }}
    </button>

    <Teleport to="body">
      <div v-if="open" class="af-mask" @click.self="closePanel">
        <section class="af-panel" role="dialog" :aria-label="t('aiForm.title')">
          <header class="af-head">
            <div class="af-title"><Icon name="bot" :size="15" /><b>{{ t('aiForm.title') }}</b></div>
            <button type="button" class="af-close" :aria-label="t('aiForm.close')" @click="closePanel">
              <Icon name="close" :size="13" />
            </button>
          </header>

          <div class="af-tabs">
            <button type="button" :class="{ on: tab === 'chat' }" @click="tab = 'chat'">{{ t('aiForm.tabChat') }}</button>
            <button type="button" :class="{ on: tab === 'schema' }" @click="tab = 'schema'">
              {{ t('aiForm.tabSchema') }}<span v-if="pendingCount"> · {{ t('aiForm.pendingCount', { count: pendingCount }) }}</span>
            </button>
          </div>

          <div v-if="tab === 'chat'" class="af-chat">
            <div v-for="(message, index) in messages" :key="index" class="af-message" :class="message.role">
              <span class="af-avatar">{{ message.role === 'user' ? t('aiForm.roleUser') : t('aiForm.roleAssistant') }}</span>
              <div class="af-bubble" v-html="renderMarkdown(message.content)"></div>
            </div>
            <p v-if="sending" class="af-typing">{{ t('aiForm.typing') }}</p>
            <p v-if="error" class="af-error">{{ error }}</p>
          </div>

          <div v-else class="af-schema">
            <SchemaTree
              :fields="snapshotFields"
              :values="values"
              :pending="pendingPatch"
              :ai-suggested="aiSuggested"
            />
          </div>

          <div v-if="missing.length" class="af-missing">
            {{ t('aiForm.missing', { fields: missing.map(labelOf).join(t('aiForm.listSeparator')) }) }}
          </div>

          <div v-if="gateErrors.length" class="af-gate">
            <b>{{ t('aiForm.gateTitle') }}</b>
            <ul>
              <li v-for="(item, index) in gateErrors" :key="index">{{ item }}</li>
            </ul>
          </div>

          <div v-if="filledNotice" class="af-notice">{{ filledNotice }}</div>
          <div v-if="showClosePrompt" class="af-close-prompt">
            <span>{{ t('aiForm.closePrompt') }}</span>
            <button class="af-btn" type="button" @click="keepOpen">{{ t('aiForm.keepOpen') }}</button>
            <button class="af-btn primary" type="button" @click="closeAfterFill">{{ t('aiForm.close') }}</button>
          </div>

          <footer class="af-foot">
            <textarea
              v-model="input"
              class="af-input"
              rows="2"
              :placeholder="t('aiForm.inputPlaceholder')"
              :disabled="sending"
              @keydown.ctrl.enter.prevent="send()"
              @keydown.meta.enter.prevent="send()"
            ></textarea>
            <div class="af-actions">
              <button v-if="aiSuggested.length" class="af-btn" type="button" @click="undo">{{ t('aiForm.undo') }}</button>
              <button class="af-btn" type="button" :disabled="!pendingCount" @click="apply">
                {{ pendingCount ? t('aiForm.applyCount', { count: pendingCount }) : t('aiForm.apply') }}
              </button>
              <button class="af-btn primary" type="button" :disabled="!canSend" @click="send()">
                {{ sending ? t('aiForm.sending') : t('aiForm.send') }}
              </button>
            </div>
          </footer>
        </section>
      </div>
    </Teleport>
  </div>
</template>

<script setup>
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import { useI18n } from 'vue-i18n'
import { Icon } from '@ckfw/components/icon/index.js'
import SchemaTree from './SchemaTree.vue'

const { t } = useI18n()

function renderMarkdown(content) {
  return DOMPurify.sanitize(marked(content || ''))
}

/**
 * 表单智能填写入口：按钮 + 浮层面板（会话 / Schema 两页签）。
 * `form` 是 useFormFill 的返回值；本组件不直接改表单，只 emit 逻辑在 composable 里。
 */
const props = defineProps({
  form: { type: Object, required: true },
  values: { type: Object, default: () => ({}) },
})

const {
  open,
  tab,
  messages,
  input,
  sending,
  error,
  pendingPatch,
  missing,
  gateErrors,
  aiSuggested,
  filledNotice,
  showClosePrompt,
  snapshotFields,
  canSend,
  pendingCount,
  openPanel,
  closePanel,
  send,
  apply,
  undo,
  closeAfterFill,
  keepOpen,
} = props.form

function labelOf(key) {
  const field = (snapshotFields.value || []).find((item) => item.key === key)
  return field?.label || key
}
</script>

<style scoped>
.ai-fill { display: inline-flex; }
.ai-fill-trigger {
  display: inline-flex; align-items: center; gap: 5px;
  padding: 4px 9px; border: 1px solid #cfe0f4; border-radius: 6px;
  background: #f7faff; color: #2e5496; font-size: 9px; white-space: nowrap; cursor: pointer;
}
.ai-fill-trigger:hover { border-color: var(--blue, #2e5496); background: #eef5ff; }

.af-mask {
  position: fixed; inset: 0; z-index: 1400;
  display: flex; align-items: flex-end; justify-content: flex-end;
  padding: 18px; background: rgba(15, 30, 56, 0.08);
}
.af-panel {
  width: 400px; max-height: min(620px, calc(100vh - 36px));
  display: flex; flex-direction: column; overflow: hidden;
  border: 1px solid #cfe0f4; border-radius: 11px; background: #fff;
  box-shadow: 0 18px 48px rgba(15, 30, 56, 0.24);
}
.af-head {
  flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; gap: 8px;
  padding: 8px 10px; border-bottom: 1px solid var(--line, #e4e9f0);
  background: linear-gradient(180deg, #f7faff, #fff);
}
.af-title { display: flex; align-items: center; gap: 6px; }
.af-title b { color: var(--navy, #1f2d3d); font-size: 10.5px; }
.af-close {
  width: 22px; height: 22px; display: grid; place-items: center;
  border: 0; border-radius: 6px; background: transparent; color: var(--mute, #7a8798); font-size: 10px; cursor: pointer;
}
.af-close:hover { background: var(--pale, #eef3f9); color: var(--navy, #1f2d3d); }
.af-tabs { flex: 0 0 auto; display: flex; gap: 2px; padding: 6px 8px 0; border-bottom: 1px solid var(--line, #e4e9f0); }
.af-tabs button {
  padding: 5px 9px; border: 1px solid transparent; border-bottom: 0; border-radius: 6px 6px 0 0;
  background: transparent; color: var(--mid, #536273); font-size: 9px; cursor: pointer;
}
.af-tabs button.on { border-color: var(--line, #e4e9f0); background: #fff; color: var(--navy, #1f2d3d); font-weight: 600; }
.af-chat {
  flex: 1 1 auto; min-height: 190px; overflow: auto;
  display: flex; flex-direction: column; gap: 7px; padding: 9px 10px; background: #f8fafd;
}
.af-message { display: flex; gap: 6px; align-items: flex-start; }
.af-message.user { flex-direction: row-reverse; }
.af-avatar {
  flex: 0 0 20px; width: 20px; height: 20px; display: grid; place-items: center;
  border-radius: 6px; background: #eaf3ff; color: var(--navy, #1f2d3d); font-size: 7.5px; font-weight: 700;
}
.af-message.user .af-avatar { background: var(--navy, #1f2d3d); color: #fff; }
.af-bubble {
  max-width: calc(100% - 28px); padding: 6px 8px;
  border: 1px solid var(--line, #e4e9f0); border-radius: 2px 8px 8px 8px;
  background: #fff; color: var(--mid, #536273); font-size: 9.5px; line-height: 1.6; word-break: break-word;
}
.af-bubble :deep(p) { margin: 0 0 4px; }
.af-bubble :deep(p:last-child) { margin-bottom: 0; }
.af-message.user .af-bubble { border-radius: 8px 2px 8px 8px; background: var(--navy, #1f2d3d); color: #fff; }
.af-typing { margin: 0; color: var(--mute, #7a8798); font-size: 8.5px; }
.af-error { margin: 0; padding: 5px 7px; border: 1px solid #f1d4d4; border-radius: 6px; background: #fff5f5; color: #a33a3a; font-size: 8.5px; }
.af-schema { flex: 1 1 auto; min-height: 190px; overflow: auto; background: #f8fafd; }
.af-missing {
  flex: 0 0 auto; padding: 5px 10px; border-top: 1px dashed var(--line, #e4e9f0);
  color: #8a6420; font-size: 8.5px; background: #fffbf2;
}
.af-gate {
  flex: 0 0 auto; max-height: 96px; overflow: auto; padding: 5px 10px;
  border-top: 1px solid #f1d4d4; background: #fff5f5; color: #a33a3a; font-size: 8px;
}
.af-gate b { display: block; margin-bottom: 2px; font-size: 8.5px; }
.af-gate ul { margin: 0; padding-left: 14px; }
.af-notice {
  flex: 0 0 auto; padding: 5px 10px; border-top: 1px dashed var(--line, #e4e9f0);
  color: #257a45; font-size: 8.5px; background: #f4fbf6;
}
.af-close-prompt {
  flex: 0 0 auto; display: flex; align-items: center; gap: 6px; padding: 6px 10px;
  border-top: 1px solid var(--line, #e4e9f0); background: #f7faff; font-size: 8.5px; color: var(--mid, #536273);
}
.af-close-prompt span { margin-right: auto; }
.af-foot { flex: 0 0 auto; padding: 7px 8px 8px; border-top: 1px solid var(--line, #e4e9f0); background: #fff; }
.af-input {
  width: 100%; box-sizing: border-box; padding: 6px 8px;
  border: 1px solid var(--line, #e4e9f0); border-radius: 7px;
  background: #fbfcfe; color: var(--ink, #1f2d3d); font-size: 9.5px; line-height: 1.55; resize: vertical;
}
.af-input:focus { outline: none; border-color: #9fc0e7; background: #fff; }
.af-actions { display: flex; align-items: center; justify-content: flex-end; gap: 5px; margin-top: 5px; }
.af-btn {
  padding: 4px 8px; border: 1px solid var(--line, #e4e9f0); border-radius: 6px;
  background: #fff; color: var(--mid, #536273); font-size: 9px; cursor: pointer;
}
.af-btn:hover:not(:disabled) { border-color: #b9cde7; color: var(--navy, #1f2d3d); }
.af-btn.primary { border-color: var(--navy, #1f2d3d); background: var(--navy, #1f2d3d); color: #fff; }
.af-btn:disabled { opacity: 0.5; cursor: not-allowed; }
</style>