/**
 * AIFORM-1 表单智能填写（2026-11-21）：自然语言多轮对话 → LLM 调 patch_formdata 提议字段
 *   → **只回填表单待保存态**（标「AI 建议」，不落库）→ 复用既有校验/保存；敏感字段绝不代填。
 *
 * 同时保留 AICFG-1 `config.suggest` 的消息面/后端守卫（能力仍在，前端入口已统一到 AIFORM-1）。
 *
 * 覆盖：① 消息面登记（61 schema + msgkeys + Go 消费/订阅 + 前端 API）；
 *       ② descriptor 字段面（LLM / MCP / 原语）+ 「AI 建议」标注 + 零 watch；
 *       ③ 敏感字段/结构化字段禁填（apiKey / headers / env / level / 沙箱 …）。
 *
 * 前端无组件级测试运行器（`npm test` = node:test 直跑）→ `*.vue` 源码守卫 + descriptor 实键校验
 * （与 uxBatch3LLMTest / contractReconcile 同法）。
 * 消息面消费端对账（mq 驱动 + 监听断言）= Go 侧 formfill_test.go / configsuggest_test.go。
 */
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { MsgTopics } from '../src/events/msgkeys.js'
import { readSrc } from './support/feSource.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')
const repoDir = join(here, '..', '..')
const read = (rel) => readSrc(rel)
const readLocale = (loc, name) => JSON.parse(read('locales/' + loc + '/' + name))
const readGo = (rel) => readFileSync(join(repoDir, 'lib', rel), 'utf8')
const readRepo = (rel) => readFileSync(join(repoDir, rel), 'utf8')
// server 包已按职责拆分（2026-10-25，server.go 3.3k→277 行）：源码守卫读**整包**，不锚定单文件。
const readServerPkg = () => readdirSync(join(repoDir, 'lib', 'llm', 'server'))
  .filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'))
  .map((f) => readFileSync(join(repoDir, 'lib', 'llm', 'server', f), 'utf8'))
  .join('\n')
const LOCALES = ['zh-CN', 'en-US']

const contract = JSON.parse(readRepo(join('..', 'docs', 'spec', '60-reference', '61-messages.schema.json')))

// ═══════════════════════════════════════════════════════════════
// ① 消息面：契约 + msgkeys + Go 消费/订阅 + browser 白名单
// ═══════════════════════════════════════════════════════════════
test('① 契约：config.suggest 已登记（payload/result 精确形状）', () => {
  const topic = contract.topics.find((t) => t.topic === 'config.suggest')
  assert.ok(topic, '契约缺 config.suggest 主题')
  assert.equal(topic.face, 'gui')
  assert.equal(topic.direction, 'client->server')
  assert.deepEqual(Object.keys(topic.payload).sort(), ['current', 'instance_id', 'kind', 'text'])
  assert.deepEqual(Object.keys(topic.result).sort(), ['error', 'fields', 'notes', 'ok'])
  assert.equal(topic.payload.instance_id.required, true)
  assert.equal(topic.payload.kind.required, true)
  assert.equal(topic.payload.text.required, true)
  assert.equal(topic.payload.current.required, false)
  assert.equal(topic.result.ok.required, true)
  assert.equal(topic.result.fields.required, false)
})

test('① msgkeys：genmsg 已生成 MsgTopics.configSuggest = config.suggest', () => {
  assert.equal(MsgTopics.configSuggest, 'config.suggest')
  assert.ok(read('events/msgkeys.js').includes("configSuggest: 'config.suggest'"), 'msgkeys.js 缺 configSuggest')
})

test('① Go 后端：主题常量 + onConfigSuggest 订阅', () => {
  const go = readGo('llm/server/configsuggest.go')
  assert.match(go, /SubjectConfigSuggest = msgkeys\.TopicConfigSuggest/, 'Go 服务端主题须用生成键常量')
  assert.match(go, /func \(s \*Server\) onConfigSuggest\(/, '缺 onConfigSuggest handler')
  assert.match(go, /s\.promptOptimiseSpec\(/, 'provider 须现读 llm.promptOptimise（与 prompt-optimise 同口径）')
  assert.match(go, /v\.Result = configSuggestFail\(/, '失败须恒走 result 信封（不抛总线错误）')
  const serverGo = readServerPkg()
  assert.match(serverGo, /\{SubjectConfigSuggest, s\.onConfigSuggest\}/, 'server 包须订阅 config.suggest')
  // PRODSIM-1：browser 形态（httpapi 上行白名单）已删 → 该白名单守卫随文件移除。
})

test('① 前端消费：api/config.js suggestConfig 用 MsgTopics.configSuggest（禁字面量）', () => {
  const cfg = read('api/config.js')
  assert.match(cfg, /export function suggestConfig\(kind, text, current\)/, '缺 suggestConfig')
  assert.match(cfg, /mq\.emit\(MsgTopics\.configSuggest, body, \{ timeout: 90000 \}\)/, '须经 MsgTopics 常量发送（非字面量）+ 超时裕量')
  assert.doesNotMatch(cfg, /mq\.emit\(\s*'config\.suggest'/, '不得用主题字面量（契约主题须走 MsgTopics）')
})

// ═══════════════════════════════════════════════════════════════
// ① AIFORM-1：form.fill 契约 / msgkeys / Go 方法面 / 前端 API
// ═══════════════════════════════════════════════════════════════
test('① 契约：form.fill 已登记（payload/result 精确形状）', () => {
  const topic = contract.topics.find((t) => t.topic === 'form.fill')
  assert.ok(topic, '契约缺 form.fill 主题')
  assert.equal(topic.face, 'gui')
  assert.equal(topic.direction, 'client->server')
  assert.deepEqual(Object.keys(topic.payload).sort(), [
    'context', 'form_fields', 'form_key', 'instance_id', 'limits', 'locale', 'messages', 'mode', 'rules', 'title', 'values',
  ])
  assert.deepEqual(Object.keys(topic.result).sort(), [
    'complete', 'error', 'errors', 'message', 'missing', 'ok', 'patch',
  ])
  assert.equal(topic.payload.instance_id.required, true)
  assert.equal(topic.payload.form_key.required, true)
  assert.equal(topic.payload.form_fields.required, true)
})

test('① msgkeys：genmsg 已生成 MsgTopics.formFill = form.fill', () => {
  assert.equal(MsgTopics.formFill, 'form.fill')
  assert.ok(read('events/msgkeys.js').includes("formFill: 'form.fill'"), 'msgkeys.js 缺 formFill')
})

test('① Go 后端：form.fill 主题常量 + onFormFill 订阅 + 唯一进程内工具', () => {
  const go = readGo('llm/server/formfill.go')
  assert.match(go, /SubjectFormFill = msgkeys\.TopicFormFill/, 'Go 服务端主题须用生成键常量')
  assert.match(go, /func \(s \*Server\) onFormFill\(/, '缺 onFormFill handler')
  assert.match(go, /Name: "patch_formdata"/, '缺唯一进程内工具 patch_formdata')
  assert.match(go, /formFillReadTools = map\[string\]bool\{/, '缺只读工具白名单')
  for (const tool of ['web_search', 'web_fetch', 'file_find', 'file_read']) {
    assert.match(go, new RegExp(`"${tool}":\\s+true`), `白名单缺 ${tool}`)
  }
  assert.doesNotMatch(go, /"file_write":\s+true|"web_download":\s+true|"task_run":\s+true/, '写入/执行工具不得进入白名单')
  const serverGo = readServerPkg()
  assert.match(serverGo, /\{SubjectFormFill, s\.onFormFill\}/, 'server 包须订阅 form.fill')
})

test('① 前端消费：api/config.js formFill 用 MsgTopics.formFill（禁字面量）', () => {
  const cfg = read('api/config.js')
  assert.match(cfg, /export function formFill\(payload\)/, '缺 formFill')
  assert.match(cfg, /mq\.emit\(MsgTopics\.formFill, payload, \{ timeout: 150000 \}\)/, '须经 MsgTopics 常量发送 + 超时裕量')
  assert.doesNotMatch(cfg, /mq\.emit\(\s*'form\.fill'/, '不得用主题字面量（契约主题须走 MsgTopics）')
})

// ═══════════════════════════════════════════════════════════════
// ② §4 白名单（可填/禁填）——Go 侧与前端侧一致
// ═══════════════════════════════════════════════════════════════
test('② Go 白名单：三 kind 逐项对照设计稿 §4；apiKey/level/沙箱等禁填字段不在白名单', () => {
  const go = readGo('llm/server/configsuggest.go')
  const m = go.match(/configSuggestWhitelist = map\[string\]\[\]string\{([\s\S]*?)\n\}/)
  assert.ok(m, '未找到 configSuggestWhitelist')
  const wl = m[1]
  // llm：✅ name/model/protocol/thinking/reasoningEffort/capabilities + ⚠️ baseUrl/maxContextToken/maxOutputToken/temperature/maxToolIterations
  for (const f of ['"name"', '"model"', '"protocol"', '"baseUrl"', '"maxContextToken"', '"maxOutputToken"',
    '"thinking"', '"reasoningEffort"', '"capabilities"', '"temperature"', '"maxToolIterations"']) {
    assert.ok(wl.includes(f), `llm 白名单缺 ${f}`)
  }
  // mcp：✅ name/transport/description/url + ⚠️ runtime/args/env/namespace/timeout
  for (const f of ['"transport"', '"description"', '"url"', '"runtime"', '"args"', '"env"', '"namespace"', '"timeout"']) {
    assert.ok(wl.includes(f), `mcp 白名单缺 ${f}`)
  }
  // tool：✅ title/description/parameters/content + meta/refs/delegate
  for (const f of ['"title"', '"description"', '"parameters"', '"content"', '"meta"', '"refs"', '"delegate"']) {
    assert.ok(wl.includes(f), `tool 白名单缺 ${f}`)
  }
  // 禁填字段**绝不出现在任何白名单**（apiKey / level / enabled / isolate / sandbox / hot_tools）
  for (const f of ['"apiKey"', '"level"', '"enabled"', '"isolate"', '"sandbox"', '"hot_tools"']) {
    assert.ok(!wl.includes(f), `禁填字段 ${f} 不得在白名单`)
  }
})

test('② R3 LLM descriptor：AI 可填字段齐全，apiKey/headers/extraParams 绝不在内', () => {
  const src = read('views/config/llmDescriptor.js')
  assert.match(src, /export function createLlmDescriptor\(/, '缺 createLlmDescriptor')
  for (const f of ['name', 'protocol', 'baseUrl', 'model', 'maxContextToken', 'maxOutputToken',
    'maxToolIterations', 'capability.reasoning', 'capability.vision', 'reasoningEffort', 'temperature']) {
    assert.ok(src.includes(`key: '${f}'`), `llm descriptor 缺 ${f}`)
  }
  for (const f of ['apiKey', 'headers', 'extraParams']) {
    assert.ok(!src.includes(`key: '${f}'`), `敏感/结构化字段 ${f} 不得进入 AI descriptor`)
    assert.ok(new RegExp(`sensitive: \\[[^\\]]*'${f}'`).test(src), `${f} 须列入 ai.sensitive`)
  }
  assert.match(read('views/config/EditLLMDialog.vue'), /const llmDescriptor = createLlmDescriptor\(t\)/, '弹窗须使用 descriptor')
})

test('② R4 MCP descriptor：transport 联动规则齐备；level/enabled/沙箱/env/hot_tools 禁填', () => {
  const src = read('views/config/mcpDescriptor.js')
  assert.match(src, /export function createMcpDescriptor\(/, '缺 createMcpDescriptor')
  for (const f of ['name', 'transport', 'description', 'url', 'runtime', 'args', 'namespace', 'timeout']) {
    assert.ok(src.includes(`key: '${f}'`), `mcp descriptor 缺 ${f}`)
  }
  for (const f of ['level', 'enabled', 'isolate', 'cwd', 'hot_tools', 'env', 'headers', 'sandbox']) {
    assert.ok(!src.includes(`key: '${f}'`), `归属/安全字段 ${f} 不得进入 AI descriptor`)
  }
  // transport 联动：http/sse → url 必填且隐藏 runtime；stdio → runtime 必填且隐藏 url
  assert.match(src, /when: \{ transport: \['http', 'sse'\] \}/, '缺 http/sse 联动规则')
  assert.match(src, /when: \{ transport: 'stdio' \}/, '缺 stdio 联动规则')
  assert.match(src, /then: \{ show: \['url'\], required: \['url'\], hide: \['runtime', 'args'\] \}/, 'http/sse 须显示并必填 url、隐藏 runtime/args')
  assert.match(src, /then: \{ show: \['runtime', 'args'\], required: \['runtime'\], hide: \['url'\] \}/, 'stdio 须显示 runtime/args、必填 runtime、隐藏 url')

  const dialog = read('views/config/EditMCPDialog.vue')
  assert.match(dialog, /const next = transportToForm\(value\)/, 'transport 回填须写 transport ref（联动 showUrl/showSpawn）')
  assert.match(dialog, /if \(\['stdio', 'http', 'sse'\]\.includes\(next\)\) transport\.value = next/, 'transport 取值须校验')
  assert.match(dialog, /argsText\.value = normalizeArgs\(value\)\.join\('\\n'\)/, 'args 须回填到行编辑器')
})

// ═══════════════════════════════════════════════════════════════
// ③ R3/R4 UI 落点 + 「AI 建议」标注 + 零 watch + 不落库
// ═══════════════════════════════════════════════════════════════
test('③ R3 LLM 弹窗：AiFormFill 入口 + 点分写回 + 「AI 建议」标注 + 用户手填即清除', () => {
  const src = read('views/config/EditLLMDialog.vue')
  assert.match(src, /import AiFormFill from '\.\.\/\.\.\/ai\/form\/AiFormFill\.vue'/, '须复用 AiFormFill')
  assert.match(src, /import \{ useFormFill \} from '\.\.\/\.\.\/ai\/form\/useFormFill'/, '须复用 useFormFill')
  assert.match(src, /<AiFormFill :form="formFill" :values="localData" \/>/, '缺智能填写入口')
  assert.match(src, /mode: computed\(\(\) => \(props\.editIndex >= 0 \? 'edit' : 'create'\)\)/, '编辑态须传 edit')
  assert.match(src, /setPath\(localData, key, value\)/, '点分 key 须写回嵌套字段')
  assert.match(src, /v-if="aiMark\('capability\.reasoning'\)"/, '缺「AI 建议」字段标记（点分 key）')
  assert.match(src, /function aiMark\(key\)/, '缺 aiMark')
  assert.match(src, /@input="clearAiMarks"/, '用户手填须清「AI 建议」标记（零 watch）')
  assert.doesNotMatch(src, /suggestConfig|AI_LLM_FIELDS/, '旧 AICFG-1 回填实现已移除')
  assert.doesNotMatch(src, /\bwatch(Effect)?\s*\(/, '不得用 watch/watchEffect')
  assert.doesNotMatch(src, /saveUserConfig|data-user-config-save/, 'AI 填写不落库（只改待保存态）')
  assert.doesNotMatch(src, /gui\.|window\.go\./, '不得绕过 mq 直调宿主')
})

test('③ R4 MCP 弹窗：AiFormFill 入口 + 「AI 建议」标注 + 零 watch', () => {
  const src = read('views/config/EditMCPDialog.vue')
  assert.match(src, /import AiFormFill from '\.\.\/\.\.\/ai\/form\/AiFormFill\.vue'/, '须复用 AiFormFill')
  assert.match(src, /import \{ useFormFill \} from '\.\.\/\.\.\/ai\/form\/useFormFill'/, '须复用 useFormFill')
  assert.match(src, /<AiFormFill :form="formFill" :values="mcpFormValues\(\)" \/>/, '缺智能填写入口')
  assert.match(src, /const mcpDescriptor = createMcpDescriptor\(t\)/, '须使用 descriptor')
  assert.match(src, /v-if="aiMark\('transport'\)"/, '缺「AI 建议」字段标记')
  assert.match(src, /@input="clearAiMarks"/, '用户手填须清「AI 建议」标记（零 watch）')
  assert.doesNotMatch(src, /suggestConfig|AI_MCP_FIELDS/, '旧 AICFG-1 回填实现已移除')
  assert.doesNotMatch(src, /\bwatch(Effect)?\s*\(/, '不得用 watch/watchEffect')
})

// ═══════════════════════════════════════════════════════════════
// ④ R5 工具原语：title/description/content 可填；参数/引用人工确认；落库仍走既有保存
// ═══════════════════════════════════════════════════════════════
test('④ R5 原语：descriptor 只开放 title/description/content；保存仍走 savePrimitive', () => {
  const descriptor = read('views/knowledge/primitiveDescriptor.js')
  assert.match(descriptor, /export function createPrimitiveDescriptor/, '缺 createPrimitiveDescriptor')
  for (const f of ['title', 'description', 'content']) {
    assert.ok(descriptor.includes(`key: '${f}'`), `原语 descriptor 缺 ${f}`)
  }
  assert.match(descriptor, /key: 'parameters'[\s\S]*?fillable: false/, 'parameters 须禁止 AI 代填（人工确认）')
  for (const f of ['meta', 'refs', 'delegate']) {
    assert.ok(new RegExp(`sensitive: \\[[^\\]]*'${f}'`).test(descriptor), `${f} 须列入 ai.sensitive`)
  }

  const src = read('views/knowledge/PrimitivePanel.vue')
  assert.match(src, /import AiFormFill from '\.\.\/\.\.\/ai\/form\/AiFormFill\.vue'/, '须复用 AiFormFill')
  assert.match(src, /import \{ useFormFill \} from '\.\.\/\.\.\/ai\/form\/useFormFill'/, '须复用 useFormFill')
  assert.match(src, /const primitiveDescriptor = createPrimitiveDescriptor\(t\)/, '须使用 descriptor')
  assert.match(src, /<AiFormFill :form="formFill" :values="primitiveValues\(\)" \/>/, '缺智能填写入口')
  for (const f of ['title', 'description', 'content']) {
    assert.ok(src.includes(`key === '${f}'`), `applyPatch 缺 ${f}`)
  }
  assert.match(src, /savePrimitive\(props\.path, currentDoc\(\)\)/, '落库仍走既有 data-knowledge-save（savePrimitive）')
  assert.match(src, /@input="clearAiMarks"/, '用户手填须清「AI 建议」标记（零 watch）')
  assert.doesNotMatch(src, /suggestConfig|applyContractSuggest/, '旧 AICFG-1 整份回填实现已移除')
  assert.doesNotMatch(src, /\bwatch(Effect)?\s*\(/, '不得用 watch/watchEffect')
})

// ═══════════════════════════════════════════════════════════════
// ⑤ i18n：新增键双语齐备 + 占位符可插值
// ═══════════════════════════════════════════════════════════════
test('⑤ i18n：aiForm 面板键 + 仍在用的 badge/标题键 zh/en 齐备', () => {
  const AI_FORM_KEYS = ['trigger', 'title', 'close', 'tabChat', 'tabSchema', 'typing', 'missing', 'gateTitle',
    'closePrompt', 'keepOpen', 'undo', 'apply', 'send', 'sending', 'inputPlaceholder', 'greeting',
    'gateRejected', 'requestFailed', 'apology', 'partial', 'continue', 'noFields', 'applied', 'rejected',
    'stillMissing', 'undone', 'schemaEmpty', 'schemaRequired', 'schemaAiSuggested', 'schemaEmptyTable']
  for (const loc of LOCALES) {
    const aiForm = readLocale(loc, 'aiForm.json')
    for (const k of AI_FORM_KEYS) {
      assert.ok(typeof aiForm[k] === 'string' && aiForm[k].trim().length > 0, `${loc} 缺 aiForm.${k}`)
    }
    for (const k of ['pendingCount', 'greeting', 'missing', 'gateRejected', 'apology', 'applied', 'rejected', 'stillMissing']) {
      assert.match(aiForm[k], /\{[a-zA-Z]+\}/, `${loc} aiForm.${k} 须含占位符`)
    }
    const cfg = readLocale(loc, 'config.json')
    for (const k of ['aiFillDialogTitle', 'aiSuggested']) {
      assert.ok(typeof cfg.llm[k] === 'string' && cfg.llm[k].trim().length > 0, `${loc} 缺 config.llm.${k}`)
      assert.ok(typeof cfg.mcp[k] === 'string' && cfg.mcp[k].trim().length > 0, `${loc} 缺 config.mcp.${k}`)
    }
    const kl = readLocale(loc, 'knowledgeList.json')
    assert.ok(typeof kl.ai_generate_title === 'string' && kl.ai_generate_title.trim().length > 0, `${loc} 缺 knowledgeList.ai_generate_title`)
  }
})

// ═══════════════════════════════════════════════════════════════
// ⑥ ok=false / 门禁错误分支渲染（api 分流 + 面板就地提示，禁静默失败）+
//    三处零 watch / 无 window.go.* 直调
// ═══════════════════════════════════════════════════════════════
test('⑥ 错误分支：api 按 result.ok 分流（e.kind）+ 面板/门禁就地渲染（不静默失败）', () => {
  // api/config.js：失败 reject，error.kind 透传供调用方分流
  const cfg = read('api/config.js')
  assert.match(cfg, /if \(!result\.ok\)/, 'formFill 须据 result.ok 分流')
  assert.match(cfg, /e\.kind = result\.error && result\.error\.kind/, 'Error.kind 须取自 result.error.kind')
  assert.match(cfg, /if \(!result\) throw new Error\(MsgTopics\.formFill \+ ': backend unreachable'\)/, '后端不可达须显式失败')

  // 面板：传输/请求错误 → af-error；门禁错误 → af-gate 列表（均就地渲染）
  const panel = read('ai/form/AiFormFill.vue')
  assert.match(panel, /<p v-if="error" class="af-error">\{\{ error \}\}<\/p>/, '缺请求错误就地渲染')
  assert.match(panel, /<div v-if="gateErrors\.length" class="af-gate">/, '缺门禁错误就地渲染')
  assert.match(panel, /v-for="\(item, index\) in gateErrors"/, '门禁错误须逐条列出')

  // composable：result.errors 写 gateErrors + 错误助手消息；catch 写 error + 助手消息
  const composable = read('ai/form/useFormFill.js')
  assert.match(composable, /gateErrors\.value = result\.errors/, 'result.errors 须写入 gateErrors')
  assert.match(composable, /error\.value = value\?\.message \|\| t\('aiForm\.requestFailed'\)/, '请求失败须写入 error')
  assert.match(composable, /messages\.value\.push\(\{ role: 'assistant', content: t\('aiForm\.apology'/, '请求失败须追加可见助手消息')
})

test('⑥ 三处均零 watch（含 Effect）+ 无 window.go.* 直调', () => {
  for (const f of [
    'views/config/EditLLMDialog.vue',
    'views/config/EditMCPDialog.vue',
    'views/knowledge/PrimitivePanel.vue',
  ]) {
    const src = read(f)
    assert.doesNotMatch(src, /\bwatch(Effect)?\s*\(/, `${f} 不得用 watch/watchEffect`)
    assert.doesNotMatch(src, /window\.go\./, `${f} 不得直调 window.go.*（须走 utils/*.js → mq）`)
  }
})
