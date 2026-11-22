import { computed, ref } from 'vue'
import { formFill as requestFormFill } from '../../api/config'
import { i18n } from '../../plugins/i18n'
import {
  buildFormFillPayload,
  deepClone,
  effectiveFields,
  filterFormPatch,
  mergeFormPatch,
  missingFields,
  schemaView,
} from './descriptor'

const t = (key, params) => i18n.global.t(key, params)

/**
 * 表单智能填写 composable（AIFORM-1）。
 *
 * 职责：
 *   - 持有 messages / pendingPatch / missing / gateErrors；
 *   - 每轮组装 form.fill 载荷（values + pending → 生效字段）；
 *   - 用户点「填写」时才调用父表单的 applyPatch。
 *
 * 组件不直接改表单、不落库；父表单负责 applyPatch / 保存。
 */
export function useFormFill({
  descriptor,
  mode = 'create',
  title = '',
  locale = '',
  getValues,
  applyPatch,
  setValues,
  getContext,
} = {}) {
  const open = ref(false)
  const tab = ref('chat')
  const messages = ref([])
  const input = ref('')
  const sending = ref(false)
  const error = ref('')
  const pendingPatch = ref({})
  const missing = ref([])
  const complete = ref(false)
  const gateErrors = ref([])
  const aiSuggested = ref([])
  const filledNotice = ref('')
  const showClosePrompt = ref(false)
  const snapshotFields = ref([])
  let undoSnapshot = null

  const canSend = computed(() => Boolean(input.value.trim()) && !sending.value)
  const pendingCount = computed(() => Object.keys(pendingPatch.value || {}).length)
  const hasPending = computed(() => pendingCount.value > 0)

  function resolveMode() {
    const raw = typeof mode === 'function' ? mode() : (mode && mode.value !== undefined ? mode.value : mode)
    return raw === 'edit' ? 'edit' : 'create'
  }

  function resolveLocale() {
    if (typeof locale === 'function') return locale() || 'zh-CN'
    if (locale && typeof locale === 'object' && 'value' in locale) return locale.value || 'zh-CN'
    if (typeof locale === 'string' && locale) return locale
    const current = i18n && i18n.global && i18n.global.locale
    return (current && current.value) || (typeof current === 'string' ? current : '') || 'zh-CN'
  }

  function resolveTitle() {
    const raw = typeof title === 'function' ? title() : (title && title.value !== undefined ? title.value : title)
    return raw || descriptor?.title || descriptor?.key || t('aiForm.defaultFormTitle')
  }

  function readValues() {
    const values = typeof getValues === 'function' ? getValues() : {}
    return values && typeof values === 'object' ? values : {}
  }

  function refreshSnapshot() {
    const draft = mergeFormPatch(readValues(), pendingPatch.value, descriptor)
    snapshotFields.value = schemaView(effectiveFields(descriptor, draft, resolveMode()), readValues(), pendingPatch.value)
  }

  function openPanel() {
    open.value = true
    tab.value = 'chat'
    error.value = ''
    filledNotice.value = ''
    showClosePrompt.value = false
    if (!messages.value.length) {
      const names = (descriptor?.fields || [])
        .filter((field) => field && field.key && field.fillable !== false && !field.sensitive)
        .map((field) => field.label || field.key)
        .slice(0, 8)
        .join('、')
      messages.value.push({
        role: 'assistant',
        kind: 'greeting',
        content: t('aiForm.greeting', { fields: names || t('aiForm.greetingFields') }),
      })
    }
    refreshSnapshot()
  }

  function closePanel() {
    open.value = false
    showClosePrompt.value = false
    filledNotice.value = ''
  }

  function reset() {
    messages.value = []
    pendingPatch.value = {}
    missing.value = []
    complete.value = false
    gateErrors.value = []
    aiSuggested.value = []
    error.value = ''
    filledNotice.value = ''
    showClosePrompt.value = false
    undoSnapshot = null
    refreshSnapshot()
  }

  async function send(textOverride) {
    const text = (typeof textOverride === 'string' ? textOverride : input.value).trim()
    if (!text || sending.value) return
    input.value = ''
    error.value = ''
    filledNotice.value = ''
    messages.value.push({ role: 'user', content: text })
    sending.value = true
    try {
      const payload = buildFormFillPayload({
        descriptor,
        mode: resolveMode(),
        title: resolveTitle(),
        locale: resolveLocale(),
        values: readValues(),
        pendingPatch: pendingPatch.value,
        messages: historyForApi(),
        context: typeof getContext === 'function' ? getContext() : {},
      })
      const result = await requestFormFill(payload)
      if (result.errors && result.errors.length) {
        gateErrors.value = result.errors
        missing.value = result.missing || []
        complete.value = result.complete === true
        messages.value.push({
          role: 'assistant',
          content: t('aiForm.gateRejected', { errors: result.errors.join(t('aiForm.listSeparator')) }),
        })
      } else {
        gateErrors.value = []
        if (result.patch && Object.keys(result.patch).length) {
          pendingPatch.value = mergeFormPatch(pendingPatch.value, result.patch, descriptor)
        }
        missing.value = result.missing || []
        complete.value = result.complete === true
        messages.value.push({
          role: 'assistant',
          content: result.message || fallbackMessage(result),
        })
      }
      refreshSnapshot()
    } catch (value) {
      error.value = value?.message || t('aiForm.requestFailed')
      messages.value.push({ role: 'assistant', content: t('aiForm.apology', { error: error.value }) })
    } finally {
      sending.value = false
    }
  }

  function historyForApi() {
    return messages.value
      .filter((message) => message && message.kind !== 'greeting' && message.content)
      .map((message) => ({ role: message.role === 'user' ? 'user' : 'assistant', content: message.content }))
  }

function fallbackMessage(result) {
  if (result?.patch && Object.keys(result.patch).length) return t('aiForm.partial')
  return t('aiForm.continue')
}

/** 用户点「填写」：二次过滤 → 父表单 applyPatch → 清空待填。 */
function apply() {
  const fields = snapshotFields.value
  const { valid, errors } = filterFormPatch(fields, pendingPatch.value)
  const keys = Object.keys(valid || {})
  if (!keys.length) {
    gateErrors.value = errors.length ? errors : [t('aiForm.noFields')]
    filledNotice.value = ''
    return
  }
  if (typeof setValues === 'function') undoSnapshot = deepClone(readValues())
  if (typeof applyPatch === 'function') applyPatch(valid)
  aiSuggested.value = keys
  pendingPatch.value = {}
  gateErrors.value = errors
  const remain = missingFields(fields, readValues(), {}, resolveMode())
  missing.value = remain
  complete.value = remain.length === 0
  const parts = [t('aiForm.applied', { count: keys.length })]
  if (errors.length) parts.push(t('aiForm.rejected', { count: errors.length }))
  if (remain.length) parts.push(t('aiForm.stillMissing', { fields: remain.join(t('aiForm.listSeparator')) }))
  filledNotice.value = parts.join(t('aiForm.listSeparator'))
  showClosePrompt.value = true
  refreshSnapshot()
}

  function undo() {
    if (!undoSnapshot || typeof setValues !== 'function') return
    setValues(deepClone(undoSnapshot))
    undoSnapshot = null
    aiSuggested.value = []
    pendingPatch.value = {}
    filledNotice.value = t('aiForm.undone')
    showClosePrompt.value = false
    refreshSnapshot()
  }

  function clearAiMark(key) {
    if (!key) return
    aiSuggested.value = aiSuggested.value.filter((item) => item !== key)
  }

  function clearAllAiMarks() {
    if (aiSuggested.value.length) aiSuggested.value = []
  }

  function closeAfterFill() {
    showClosePrompt.value = false
    closePanel()
  }

  function keepOpen() {
    showClosePrompt.value = false
  }

  return {
    open,
    tab,
    messages,
    input,
    sending,
    error,
    pendingPatch,
    missing,
    complete,
    gateErrors,
    aiSuggested,
    filledNotice,
    showClosePrompt,
    snapshotFields,
    canSend,
    pendingCount,
    hasPending,
    openPanel,
    closePanel,
    reset,
    send,
    apply,
    undo,
    clearAiMark,
    clearAllAiMarks,
    closeAfterFill,
    keepOpen,
    refreshSnapshot,
  }
}