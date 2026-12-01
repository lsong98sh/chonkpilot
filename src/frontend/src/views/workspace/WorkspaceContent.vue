<template>
  <div class="ws-content">
    <div class="ws-body">
      <!-- 最多 3 个 ChatPanel 实例（LRU），同一时刻只显示 1 个：
           切换 = v-show 显隐（不重建可见态），超出 3 个最久未用的实例卸载（内存有界）。
           每个实例只读自己页签的 session（follow-selection=false），不再互相抢会话。 -->
      <template v-if="mountedTabs.length">
        <div
          v-for="tab in mountedTabs"
          :key="tab.tabId"
          v-show="tab.tabId === active.tabId"
          class="ws-pane"
          :data-tab-id="tab.tabId"
          :data-session-id="tab.sessionId"
          :data-session-title="tab.title"
          :data-active="tab.tabId === active.tabId ? 'true' : 'false'"
        >
          <ChatPanel
            :session-id="tab.sessionId"
            :work-dir="tab.workDir"
            :data-dir="dataDirOf(tab.workDir)"
            :active="tab.tabId === active.tabId"
            :follow-selection="false"
            bound
          />
        </div>
      </template>
      <!-- 无页签（首启 / 旧入口）：未绑定 ChatPanel（跟随 selection.activeSession） -->
      <ChatPanel v-else />
    </div>
  </div>
</template>

<script setup>
/**
 * 右侧内容区（一个窗口多 workdir · SESSION-SCOPE-1）。
 *
 * 聊天实例策略（v10，2026-11-30 用户确认）：
 *   · 取消页签栏 —— 页签切换直接替换聊天内容；
 *   · 最多保留 **3 个 ChatPanel 实例**（LRU）；只有当前页签的实例可见（v-show），
 *     其余保留在 DOM 里但隐藏，切回时不重新加载（消息懒加载只在首次挂载时发生）；
 *   · 超出 3 个 → 卸载最久未用的实例，内存有界；再次切回按普通挂载**惰性首屏**重新加载
 *     （最近 50 条 / 256KB ≈ 最近若干轮，不做后台预取），滚顶再续载更早历史；
 *   · 页签关闭 / 会话归档删除（store 已关页签）→ 同步从 LRU 移除并卸载实例。
 *
 * `session-changed` 的主窗口到页签桥接（2026-11-21）保持不变：
 *   - 非空 session_id：打开/激活该会话页签；
 *   - 空（新建会话）：开草稿页签；首条消息后 `bindDraftSession` 原地落成真实会话；
 *   - 无页签时（未绑定面板在显示）不做动作。
 */
import { computed, onMounted, onUnmounted, onUpdated, ref } from 'vue'
import ChatPanel from '../chat/ChatPanel.vue'
import { useWorkspacesStore } from '../../stores/workspaces'
import { useSelectionStore } from '../../stores/selection'
import { EventNames } from '../../events/event-names'
import mq from '@ckfw/utils/mq.js'

defineOptions({ name: 'WorkspaceContent' })

/** 同时保留的 ChatPanel 实例上限（LRU） */
const MAX_MOUNTED = 3

const store = useWorkspacesStore()
const selection = useSelectionStore()
const tabs = computed(() => store.tabs)
const active = computed(() => store.active)
const activeTab = computed(() => store.activeTab)

/** 最近使用顺序（tabId，第一个 = 当前）。只保留仍存在的页签。 */
const recent = ref([])

const mountedTabs = computed(() => {
  const keep = new Set(recent.value)
  return tabs.value.filter((t) => keep.has(t.tabId))
})

function touch(tabId) {
  if (!tabId) return
  recent.value = [tabId, ...recent.value.filter((x) => x !== tabId)].slice(0, MAX_MOUNTED)
}

/** 页签集合变化（关闭 / 归档删除）→ 淘汰已消失的实例 */
function prune() {
  const alive = new Set(tabs.value.map((t) => t.tabId))
  const next = recent.value.filter((id) => alive.has(id))
  if (next.length !== recent.value.length) recent.value = next
}

let lastActiveId = ''
onMounted(() => {
  lastActiveId = activeTab.value?.tabId || ''
  touch(lastActiveId)
  prune()
})
onUpdated(() => {
  const id = activeTab.value?.tabId || ''
  if (id !== lastActiveId) {
    lastActiveId = id
    touch(id)
  }
  prune()
})

function dataDirOf(workDir) {
  const p = store.projects[String(workDir || '').replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase()]
  return (p && p.dataDir) || ''
}

/** 页签归属 workdir：载荷 → 该会话在已登记项目列表中的归属 → 活动页签 → 全局工作目录 → 首个项目。 */
function targetWorkDir(workDir, sessionId) {
  if (workDir) return String(workDir)
  const sid = String(sessionId || '')
  if (sid) {
    for (const p of store.projectList) {
      if ((p.sessions || []).some((s) => (s && (s.session_id || s.id)) === sid)) return p.workDir
    }
  }
  if (activeTab.value && activeTab.value.workDir) return activeTab.value.workDir
  if (active.value.workDir) return active.value.workDir
  if (selection.workDir) return selection.workDir
  const first = store.projectList[0]
  return (first && first.workDir) || ''
}

let unsubSession = null
onMounted(() => {
  unsubSession = mq.on(EventNames.sessionChanged, (p) => {
    const sid = String((p && p.session_id) || '')
    const wd = targetWorkDir(p && p.work_dir, sid)
    if (!store.tabs.length) return // 未绑定面板在显示：由它跟随 store，避免卸载发送中的组件
    if (!sid) {
      // 新建会话：空身份草稿页签（同一 workdir 复用）。
      if (activeTab.value) store.openDraft(wd)
      return
    }
    const cur = activeTab.value
    if (cur && cur.draft) {
      store.bindDraftSession(cur.tabId, sid) // 草稿页签首条消息：原地落成真实会话
      return
    }
    if (wd) store.openSession(wd, sid, '')
  })
})
onUnmounted(() => {
  if (unsubSession) unsubSession()
  unsubSession = null
})
</script>

<style scoped>
.ws-content { height: 100%; display: flex; flex-direction: column; min-height: 0; }
.ws-body { flex: 1; min-height: 0; position: relative; }
/* v-show 隐藏的实例不占位（同一时刻只有一个可见） */
.ws-body > * { height: 100%; min-height: 0; }
.ws-pane { height: 100%; min-height: 0; }
.ws-pane > * { height: 100%; min-height: 0; }
</style>