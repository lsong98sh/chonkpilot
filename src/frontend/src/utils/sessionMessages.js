import { ref } from 'vue'
import { message } from '@ckfw/components/ui/index.js'
import { i18n } from '../plugins/i18n'
import { classifyError } from './errorMessage'
import { mergeHistoryWithLocals, withoutDuplicates } from './sessionMerge'
import { normalizeToolStatus } from './toolStatus'

function computeContentSize(callArgs, result) {
  let sz = 0
  if (callArgs) sz += typeof callArgs === 'string' ? callArgs.length : JSON.stringify(callArgs).length
  if (result) sz += result.length
  return sz
}

function computeBrief(tool, simplified, resultSimplified, status, purpose) {
  let brief = purpose || simplified || (tool + '(...)')
  if (status === 'done') {
    const rb = resultSimplified || 'ok'
    brief += '  ' + rb
  } else if (status === 'failed') {
    const rb = resultSimplified || 'failed'
    brief += '  ' + rb
  }
  if (brief.length > 160) {
    brief = brief.slice(0, 157) + '...'
  }
  return brief
}

function dbMsgToView(dbMsg) {
  if (dbMsg.type === 'tool_pair') {
    const simplified = dbMsg.simplified || ''
    const resultSimplified = dbMsg.result_simplified || ''
    // 落库词表是 completed（kernel.ToolStatusCompleted），前端展示词是 done —— 历史消息在
    // 进入视图前统一归一，避免「已完成的工具卡重载后显示运行中」（审查 2026-11-27）。
    const status = normalizeToolStatus(dbMsg.status || 'done')
    const resultSuccess = dbMsg.result_success !== false
    // brief 落库即 purpose（LLM 必填的调用理由），作为标题/摘要的基底
    const purpose = dbMsg.brief || ''
    const brief = computeBrief(dbMsg.tool, simplified, resultSimplified, status, purpose)
    return {
      id: 'tp_' + (dbMsg.tool_call_id || Math.random().toString(36).slice(2, 10)),
      role: dbMsg.role || 'assistant',
      type: 'tool_pair',
      tool_call_id: dbMsg.tool_call_id,
      task_id: dbMsg.task_id, // 任务节点 id（tk-*，content 落库值）：tool-pair 事件回退匹配键
      turn_id: dbMsg.turn_id, // 所属轮次（tool-retry 载荷 {session, turn} 的 turn 来源）
      tool: dbMsg.tool,
      purpose: purpose,
      simplified: simplified,
      result_simplified: resultSimplified,
      status: status,
      brief: brief,
      content_size: computeContentSize(dbMsg.arguments, dbMsg.result),
      arguments: dbMsg.arguments || '',
      result: dbMsg.result || '',
      has_more: !!dbMsg.has_more,
      result_success: resultSuccess,
      // 通知轮标记（若落库视图携带）
      notify: dbMsg.notify,
      notify_turn: dbMsg.notify_turn,
      createdAt: dbMsg.created_at,
      _meta: dbMsg._meta || null, // 该工具自身的 meta 子集（I-60；来自落库记录）→ 本地判断裁决项
      fromHistory: true, // 来自 DB 的历史消息：reasoning 默认折叠
    }
  }
  return {
    id: dbMsg.message_id,
    role: dbMsg.role,
    type: dbMsg.type || 'text',
    // 用户消息来源标记（text/notify/continue/resume）：历史恢复后通知轮判定用
    kind: dbMsg.kind || '',
    content: dbMsg.content || '',
    has_more: !!dbMsg.has_more,
    createdAt: dbMsg.created_at,
    fromHistory: true, // 来自 DB 的历史消息：reasoning 默认折叠
  }
}

/**
 * Create a new session message state instance with paginated loading support.
 * Each chat view (ChatPanel, SessionChat) should have its own instance.
 */
export function createSessionMessages() {
  const messages = ref([])
  const turns = ref([])          // 最近加载批次的 turn 列表（正序，最后一个=最新；含 finish_reason）
  const turnActive = ref(false)
  const hasMore = ref(true)        // whether there are older turns to load
  const loadingMore = ref(false)   // whether a load-more is in progress
  const loadingMessages = ref(false) // 初始加载进行中：防止 onScroll/auto-preload 在加载未完成时误触发 loadMore
  let currentSection = null
  let loadedTurnIds = new Set()    // set of turn IDs already loaded
  let currentSessionId = null       // track which session is loaded
  let loadGen = 0                   // 加载代次：切换会话/teardown 递增；await 后校验以丢弃过期批次
  let msgIdSeq = 0                  // 消息 id 自增后缀：Date.now() 同毫秒会撞 → 追加序号保证唯一
  let autoPreloadTimer = null       // 自动预取（后台补一批更早消息）定时器句柄（loadMessages/teardown 清理）
  let currentDialogId = ''          // 当前会话所属对话（一树一库；子会话 viewer 由父组件显式给）

  // ── 「加载中」占位（发送后立即显示 LLM 处理进度）──
  // 独立状态，**不在 messages 数组内**：loadMessages 整体替换 messages（历史回填）
  // 不会把它冲掉（T5 方案 B）。显示 "处理上下文 → 发送 → 思考中" 进度；
  // 首个真实内容（文本/推理/工具调用）到达或轮次终态（complete/error）时收起。
  const pending = ref(false)
  const pendingStatus = ref('processing')

  function showPending(status = 'processing') {
    pending.value = true
    pendingStatus.value = status
  }

  function setPendingStatus(status) {
    pendingStatus.value = status
  }

  function hidePending() {
    pending.value = false
  }

  function handleToken(data) {
    turnActive.value = true

    // 任何真实内容（文本/推理/工具调用/工具结果）到达即收起占位
    hidePending()

    if (data.type === 'tool_call') {
      // 去重：DB 历史已含同 tool_call_id 的 pair（子会话切换/中途重载后仍有流事件时）
      if (messages.value.some(m => m.type === 'tool_pair' && m.tool_call_id === data.tool_call_id)) {
        currentSection = null
        return
      }
      const callSimplified = data.simplified || (data.tool + '(...)')
      const displayName = data.display_name || data.purpose || ''
      const msg = {
        role: 'assistant',
        type: 'tool_pair',
        tool_call_id: data.tool_call_id,
        tool: data.tool,
        display_name: displayName,
        purpose: displayName, // 兼容旧字段（历史消息/旧事件）
        simplified: callSimplified,
        result_simplified: null,
        status: 'pending',
        arguments: data.arguments,
        result: null,
        result_success: null,
        // 通知轮标记（若事件携带）：工具重试候选判定据此排除通知轮产物
        notify: data.notify,
        notify_turn: data.notify_turn,
        _meta: data._meta || null, // 该工具自身的 meta 子集（I-60；随 llm-receive tool-call 推送）
        id: 'tp_' + data.tool_call_id,
        createdAt: new Date().toISOString(),
        localOnly: true, // 本地流式新增（loadMessages 竞态保护用；DB 回填条目无此标记）
      }
      msg.brief = computeBrief(msg.tool, msg.simplified, null, 'pending', displayName)
      msg.content_size = computeContentSize(data.arguments, null)
      messages.value.push(msg)
      currentSection = null
      return
    }

    if (data.type === 'tool_result') {
      const pair = messages.value.find(m => m.type === 'tool_pair' && m.tool_call_id === data.tool_call_id)
      if (pair) {
        pair.status = data.success === false ? 'failed' : 'done'
        pair.result_simplified = data.simplified || ''
        pair.result = data.content || data.result || ''
        pair.result_success = data.success !== false
        pair.brief = computeBrief(pair.tool, pair.simplified, pair.result_simplified, pair.status, pair.purpose)
        pair.content_size = computeContentSize(pair.arguments, pair.result)
      }
      currentSection = null
      return
    }

    const sectionKey = data.type === 'reasoning' ? 'reasoning' : 'text'

    // 追加条件：最后一条正是本 turn 的 assistant 文本/推理段。
    // 仅靠 currentSection 判断会被"turn 流式中途插入的用户消息"污染——
    // 此时 messages 末尾是 user 气泡，继续追加会把流式内容写进用户消息。
    // （busy 入队场景：LLM 忙碌时用户消息在落库回执后插入，流式继续）
    const last = messages.value[messages.value.length - 1]
    if (last && last.role === 'assistant' && last.type === sectionKey) {
      last.content += (data.content || '')
    } else {
      messages.value.push({
        id: Date.now().toString() + (sectionKey === 'reasoning' ? 'r' : 't') + (++msgIdSeq),
        role: 'assistant',
        type: sectionKey,
        content: data.content || '',
        createdAt: new Date().toISOString(),
        localOnly: true, // 本地流式新增（loadMessages 竞态保护用）
      })
      currentSection = sectionKey
    }
  }

  /**
   * llm-receive 拆分（20-gui）：server 协议 llm-receive{type} 一个主题
   * 承载全部流内容，这里把 server 载荷映射为 handleToken 的旧输入格式：
   *   type=text      → {type:'text',      content: text}
   *   type=reason    → {type:'reasoning', content: text}
   *   type=tool-call → {type:'tool_call', tool_call_id, tool, arguments, simplified, purpose}
   */
  function handleReceive(data) {
    if (!data || !data.type) return
    const t = data.type
    if (t === 'text' || t === 'reason') {
      // server 定稿载荷为 {session, turn, type, payload:{text}}；payload 缺失时兼容扁平 text。
      // 文本/推理只有这一条权威路径（旧 llm-token 兼容事件已删除）。
      const p = (data.payload && typeof data.payload === 'object') ? data.payload : data
      const content = typeof p.text === 'string' ? p.text : ''
      if (content) handleToken({ type: t === 'reason' ? 'reasoning' : 'text', content })
    } else if (t === 'tool-call') {
      // server 定稿载荷为 {session, turn, type, payload}（61-消息一览 §4.3）；payload 缺失时
      // 兼容扁平形态。仅本分支展开（工具卡片无其它创建路径）。
      const p = (data.payload && typeof data.payload === 'object') ? data.payload : data
      handleToken({
        type: 'tool_call',
        tool_call_id: p.tool_call_id,
        tool: p.tool,
        arguments: p.arguments || '',
        simplified: p.simplified,
        purpose: p.display_name || p.purpose,
        display_name: p.display_name || p.purpose,
        notify: p.notify,
        notify_turn: p.notify_turn,
        _meta: p._meta, // 该工具自身的 meta 子集（I-60；server 随 tool-call 推送）
      })
    }
  }

  function handleDone() {
    // 轮次终态（正常/取消/错误都收敛于此）：收起「加载中」占位
    hidePending()
    currentSection = null
    turnActive.value = false
  }

  /**
   * 轮次错误气泡（批 2 – 错误呈现面）：原始串（`err.Error()`，如
   * `[timeout] … context deadline exceeded` / `-32602`）经 errorMessage 分类映射
   * → 展示层用人话文案（`errorKey`/`errorParams`），**原始串原样保留在 content**
   * （折叠可查、可复制，诊断不丢信息；同时维持 lastTurnIncomplete 启发式对
   * 「assistant 且带 content」的既有判定，见 MessageList.lastTurnIncomplete）。
   */
  function handleError(data) {
    hidePending()
    const cls = classifyError(data)
    messages.value.push({
      id: Date.now().toString() + 'e' + (++msgIdSeq),
      role: 'assistant',
      type: 'error', // 专用类型：展示层渲染「人话文案 + 原始错误」
      errorKey: cls.key,
      errorParams: cls.params,
      content: cls.detail,
      createdAt: new Date().toISOString(),
    })
    currentSection = null
    turnActive.value = false
  }

  /**
   * Load the latest batch of messages for a session.
   * Replaces the entire messages array.
   *
   * 注：「加载中」占位是**独立状态**（pending/pendingStatus，不在 messages 内）→
   * 本函数的整体替换不会影响它（T5 方案 B）。
   */
  async function loadMessages(sessionId, dialogId = '') {
    if (!sessionId) return
    sessionId = sessionId.trim()
    if (!sessionId) return
    // 一树一库：子会话（任务详情 viewer）须带所属主会话的 dialog_id（顶层目录只列主会话）。
    currentDialogId = dialogId || ''

    // 代次守卫：切换会话/teardown 推进 loadGen → 本批 await 返回时 gen 已不符即丢弃，
    // 避免慢速返回把上一个会话的消息写进当前视图、或把新一代的 loading 标志置回。
    const gen = ++loadGen

    // 切换/重载会话：取消上一会话挂起的自动预取定时器
    if (autoPreloadTimer) { clearTimeout(autoPreloadTimer); autoPreloadTimer = null }
    messages.value = []
    turnActive.value = false
    currentSection = null
    hasMore.value = true
    loadingMore.value = false
    loadingMessages.value = true
    loadedTurnIds = new Set()
    currentSessionId = sessionId

    try {
      const { getTurnsPaginated } = await import('../api/session')
      // 目标消息数/字节数放大：普通对话 turn 单 turn 可达数十条消息，
      // 50 条/200KB 的旧参数会让每批只返回 2~10 个 turn，滚顶加载体验极差。
      const res = await getTurnsPaginated(sessionId, '', 300, 4 * 1024 * 1024, currentDialogId)
      if (gen !== loadGen) return // 代次已变：丢弃本批，不写任何状态
      if (res && res.messages) {
        // 竞态保护（2026-10-31）：loadMessages 期间本地新增的消息（乐观 user 气泡 / 流式
        // assistant 段）不能被历史快照整体替换冲掉——历史快照可能早于这些消息落库。
        // 去重口径（2026-11-07）：按**消息身份**（id / tool_call_id）判重——tool_pair 的本地
        // 卡 role=assistant、DB 视图 role=tool，旧的 role+type+content 判重永不命中 →
        // 流式中途/之后历史重载会把同一次调用渲染两张（同 tp_<tool_call_id>，:key 冲突）。
        const hist = res.messages.map(dbMsgToView)
        const locals = messages.value.filter(m => m && m.localOnly)
        messages.value = mergeHistoryWithLocals(hist, locals)
      }
      hasMore.value = !!(res && res.has_more)
      turns.value = (res && res.turns) || []
      if (res && res.turns) {
        for (const t of res.turns) {
          loadedTurnIds.add(t.turn_id)
        }
      }
      // Auto-preload: if there are more turns, fetch one extra batch in background
      // so the user doesn't hit the top immediately.
      if (hasMore.value && messages.value.length > 0) {
        if (autoPreloadTimer) clearTimeout(autoPreloadTimer)
        autoPreloadTimer = setTimeout(() => {
          autoPreloadTimer = null
          loadMoreMessages().catch(() => {})
        }, 100)
      }
      return res
    } catch (e) {
      if (gen !== loadGen) return // 过期批次的失败不提示（属已切换的会话）
      console.warn('[sessionMessages] Failed to load messages:', e)
      message.error(i18n.global.t('chat.load_messages_failed') + ': ' + (e.message || e))
    } finally {
      if (gen === loadGen) loadingMessages.value = false // 仅当前代次收尾，避免覆盖新一代
    }
  }

  /**
   * Load older messages (before the current oldest loaded turn).
   * Prepends to the messages array.
   */
  async function loadMoreMessages() {
    // 初始加载进行中禁止 loadMore：loadMessages 尚未完成时 hasMore 被临时置 true、
    // loadedTurnIds 为空（beforeTurnId=''），此时并发 loadMore 会重复抓取最新批次并前置，
    // 造成消息重复显示（子会话首次打开/会话切换时可见）。
    if (loadingMessages.value || !hasMore.value || loadingMore.value || !currentSessionId) return
    // 代次快照：await 期间若切换会话/teardown，本批结果作废（不前置到错会话）。
    const gen = loadGen
    loadingMore.value = true

    try {
      // 游标 = 当前已加载最老的 turn（turns.value 正序，loadMore 前置更早批次后
      // turns.value[0] 即为最新一批的最老 turn）。此前误用 loadedTurnIds 的
      // Set 首元素——Set 插入序固定为首次加载批次，游标不推进导致 loadMore
      // 反复拉取同一批（消息重复、hasMore 永不耗尽）。
      const beforeTurnId = turns.value.length > 0 ? (turns.value[0].turn_id || '') : ''

      const { getTurnsPaginated } = await import('../api/session')
      const res = await getTurnsPaginated(currentSessionId, beforeTurnId, 300, 4 * 1024 * 1024, currentDialogId)

      if (gen !== loadGen) return // 代次已变：丢弃本批，不写任何状态
      if (res && res.messages && res.messages.length > 0) {
        const oldMsgs = res.messages.map(dbMsgToView)
        // 前插更早历史：同一 id / tool_call_id 已在当前列表（含本地流式）→ 丢弃旧份，
        // 避免重复 :key 与同一次工具调用出现两张卡。
        messages.value = [...withoutDuplicates(messages.value, oldMsgs), ...messages.value]
      }
      hasMore.value = !!(res && res.has_more)
      turns.value = [...((res && res.turns) || []), ...turns.value]
      if (res && res.turns) {
        for (const t of res.turns) {
          loadedTurnIds.add(t.turn_id)
        }
      }
    } catch (e) {
      if (gen !== loadGen) return // 过期批次的失败不提示（属已切换的会话）
      // 上滑加载更多失败原先只 console（用户看不到任何反馈，界面静默停在顶部）→
      // 与首屏失败同口径给出可见提示（轻提示，可再上滑重试；消息不丢，下次触发即重试）。
      console.warn('[sessionMessages] Failed to load more messages:', e)
      message.warning(i18n.global.t('chat.load_more_failed'))
    } finally {
      if (gen === loadGen) loadingMore.value = false // 仅当前代次收尾，避免覆盖新一代
    }
  }

  function teardown() {
    loadGen++ // 使在途加载全部失效（其 finally 不再回写状态）
    if (autoPreloadTimer) { clearTimeout(autoPreloadTimer); autoPreloadTimer = null }
    messages.value = []
    turnActive.value = false
    currentSection = null
    hasMore.value = true
    loadingMore.value = false
    loadingMessages.value = false
    pending.value = false
    pendingStatus.value = 'processing'
    loadedTurnIds = new Set()
    currentSessionId = null
  }

  return {
    messages,
    turns,
    turnActive,
    hasMore,
    loadingMore,
    loadingMessages,
    pending,
    pendingStatus,
    handleToken,
    handleReceive,
    handleDone,
    handleError,
    loadMessages,
    loadMoreMessages,
    teardown,
    showPending,
    setPendingStatus,
    hidePending,
  }
}
