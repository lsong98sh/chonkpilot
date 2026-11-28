<template>
  <!-- 日志窗口（PRODSIM-1）：宿主以 `<appOrigin>/#log` 打开、默认隐藏；关闭 = 收起回托盘。
       只读日志文件尾部（`/api/log/tail`），可选「宿主 / 某个插件」（G-83 ④：插件外挂后
       自身 stdout/stderr 落 `<插件数据根>/plugins/<id>/logs/plugin.log`，desktop 缺省
       = `%LOCALAPPDATA%\chonkpilot`），不参与项目视图 / 会话绑定。 -->
  <div class="log-view">
    <div class="log-view__bar">
      <span class="log-view__title">Chonkpilot 日志</span>
      <select v-model="source" class="log-view__select" @change="refresh">
        <option v-for="s in sources" :key="s.id" :value="s.id">{{ s.label }}</option>
      </select>
      <input
        v-model="filter"
        class="log-view__filter"
        type="text"
        placeholder="过滤（关键字）"
        autocomplete="off"
      />
      <select v-model="project" class="log-view__select" title="只看某个项目的插件日志（按 wd= 标签）">
        <option value="">全部项目</option>
        <option v-for="p in projects" :key="p" :value="p">{{ basename(p) }}</option>
      </select>
      <span class="log-view__spacer" />
      <label class="log-view__auto">
        <input v-model="autoScroll" type="checkbox" />
        自动滚动
      </label>
      <button class="log-view__btn" type="button" @click="refresh">刷新</button>
    </div>
    <pre ref="body" class="log-view__body">{{ shown || '（暂无日志）' }}</pre>
  </div>
</template>

<script setup>
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'

const POLL_MS = 2000
const LINES = 1000

const text = ref('')
const autoScroll = ref(true)
const body = ref(null)
const source = ref('host')
const sources = ref([{ id: 'host', label: '宿主' }])
// filter 是**行级**过滤（大小写不敏感）；project 是**按项目**过滤（PLUGIN-LOG-1）：
// 插件日志行统一带 `wd=<workdir>` 标签，选项从当前日志文本里已出现的标签收集。
const filter = ref('')
const project = ref('')
let timer = null

// 标签解析：`wd=` 优先，迁移期兼容 `workdir=`；值可加双引号（含空格路径）。
// 未加引号时读到空白或中文标点为止（**不能**排除 ASCII `:`，否则盘符 `E:` 被截断）。
const TAG_RE = /(^|[\s[({,（，：；、])w(?:d|orkdir)=("[^"]*"|[^\s（）,;、，；：。)\]}"']+)/gi

// lineWorkDirs 返回一行里出现的全部项目标签值（去掉引号与 slog 的 `\\` 转义）。
function lineWorkDirs(line) {
  const out = []
  TAG_RE.lastIndex = 0
  let m
  while ((m = TAG_RE.exec(line)) !== null) {
    let v = m[2]
    if (v.startsWith('"')) v = v.slice(1, -1)
    v = v.replace(/\\\\/g, '\\').trim()
    if (v) out.push(v)
  }
  return out
}

// projects 从当前日志文本收集出现过的项目路径（去重，保持首次出现顺序）。
const projects = computed(() => {
  const seen = new Map()
  for (const line of text.value.split('\n')) {
    for (const v of lineWorkDirs(line)) {
      const key = v.toLowerCase()
      if (!seen.has(key)) seen.set(key, v)
    }
  }
  return [...seen.values()]
})

function basename(p) {
  const i = Math.max(p.lastIndexOf('\\'), p.lastIndexOf('/'))
  return i >= 0 ? p.slice(i + 1) : p
}

const shown = computed(() => {
  const kw = filter.value.trim().toLowerCase()
  const wd = project.value.trim().toLowerCase()
  if (!kw && !wd) return text.value
  return text.value
    .split('\n')
    .filter((line) => {
      if (wd && !lineWorkDirs(line).some((v) => v.toLowerCase() === wd)) return false
      return !kw || line.toLowerCase().includes(kw)
    })
    .join('\n')
})

async function loadSources() {
  try {
    const res = await fetch('/api/log/sources', { cache: 'no-store' })
    if (res.ok) {
      const list = await res.json()
      if (Array.isArray(list) && list.length) sources.value = list
      if (!sources.value.some((s) => s.id === source.value)) source.value = 'host'
    }
  } catch { /* 列表失败保留宿主一项 */ }
}

async function refresh() {
  try {
    const res = await fetch(`/api/log/tail?lines=${LINES}&source=${encodeURIComponent(source.value)}`, { cache: 'no-store' })
    text.value = res.ok ? await res.text() : `（读取日志失败：HTTP ${res.status}）`
  } catch (e) {
    text.value = `（读取日志失败：${e && e.message ? e.message : e}）`
  }
}

function scrollToBottom() {
  if (!autoScroll.value || !body.value) return
  body.value.scrollTop = body.value.scrollHeight
}

watch(shown, () => nextTick(scrollToBottom))

// 切源 / 日志滚动后已选项目可能不再出现 → 复位为「全部项目」（避免空列表困惑）。
watch(projects, (list) => {
  if (project.value && !list.includes(project.value)) project.value = ''
})

onMounted(() => {
  loadSources().then(refresh)
  timer = setInterval(refresh, POLL_MS)
})

onUnmounted(() => {
  if (timer) clearInterval(timer)
})
</script>

<style scoped>
.log-view {
  display: flex;
  flex-direction: column;
  height: 100vh;
  background: var(--bg, #1e1e1e);
  color: var(--fg, #ddd);
  font-size: 12px;
}

.log-view__bar {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--border, #333);
  flex-shrink: 0;
}

.log-view__title {
  font-weight: 600;
}

.log-view__select {
  max-width: 220px;
  padding: 2px 6px;
  font-size: 12px;
  color: var(--fg, #ddd);
  background: var(--bg, #1e1e1e);
  border: 1px solid var(--border, #333);
  border-radius: 4px;
}

.log-view__filter {
  width: 220px;
  padding: 2px 6px;
  font-size: 12px;
  color: var(--fg, #ddd);
  background: var(--bg, #1e1e1e);
  border: 1px solid var(--border, #333);
  border-radius: 4px;
}

.log-view__spacer {
  flex: 1;
}

.log-view__auto {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  cursor: pointer;
  user-select: none;
}

.log-view__btn {
  padding: 2px 10px;
  border: 1px solid var(--border, #333);
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
}

.log-view__btn:hover {
  background: var(--hover, rgba(255, 255, 255, 0.08));
}

.log-view__body {
  flex: 1;
  margin: 0;
  padding: 8px 10px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-all;
  font-family: Consolas, 'Courier New', monospace;
  font-size: 12px;
  line-height: 1.5;
}
</style>
