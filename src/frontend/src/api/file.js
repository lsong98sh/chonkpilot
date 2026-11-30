import mq, { currentInstanceId } from '@ckfw/utils/mq.js'
import { resolvePublishError } from '../utils/publishError.js'
import { createInitDataPrefetch } from '../utils/initDataPrefetch.js'
import { FieldKeys, GuiUiSaveKeys, FilesysListKeys, FilesysContentKeys } from '../events/msgkeys.js'
import { useSelectionStore } from '../stores/selection.js'

// 文件域直连 filesys（20-gui / 61-消息一览 §2）：
//   - 目录子项：filesys.list{work_dir, path} → HTTP result {path, is_dir, children}
//   - 文本内容：filesys.content{work_dir, path} → result {path, kind, content, truncated}
//     （二进制/大文件预览走 /show 字节流，不传内容）
//   - 写操作：filesys.create / mkdir / remove / rename / copy / duplicate → result {ok, path}
//   - 声明：filesys.watch / unwatch（展开/折叠，单向无返回）
//   - 变更广播：filesys.changed（children=目录批次 / 单文件 operation），前端 mq.on 订阅
// 返回结构保持旧契约（{content}/{tree}/{children}），组件消费字段不变；错误 err.code 保留（exists 等）。

// 前端当前工作目录（项目根）：**唯一真相源 = selection store**（UILAYOUT-1 §3.7 P2③，原模块级
// 缓存变量已删）。filesys 请求自动填充 work_dir（越界校验与 watch 范围均依赖它）。
// 写入 = 本函数（唯一漏斗）← `gui.init-data` 应答的 workDir，由 FileTree / CodeView 消费点调用；
// work_dir 无既有 mq 主题可依（§3.8 零新增主题）→ 不能改由 selectionSubscribers 写。
export function setWorkDir(dir) {
  useSelectionStore().setWorkDir(dir)
}

/** 读当前工作目录（store 唯一真相源）。 */
function currentWorkDir() {
  return useSelectionStore().workDir
}

/**
 * 发送 filesys.<action> 并 await 收集结果（publish + promise；61-消息一览 §0.1/§2）。
 * @param {string} action - list / content / create / mkdir / remove / rename / copy / watch / unwatch
 * @param {object} body - 业务载荷（path/dir/name/content/new_name/dest_dir…）
 * @param {{timeout?: number}} [opts]
 * @returns {Promise<object>} 结果载荷（children/content/ok/path…）；错误 err.code 保留（exists 等）
 */
function fileRequest(action, body = {}, opts = {}) {
  const timeout = opts.timeout || 30000
  const topic = 'filesys.' + action
  const scope = {
    [FieldKeys.work_dir]: opts.workDir || currentWorkDir(),
  }
  if (opts.dataDir) scope.data_dir = opts.dataDir
  if (opts.instanceId) scope.instance_id = opts.instanceId
  return mq.emit(topic, { ...scope, ...body }, { timeout }).then((env) => {
    const backend = env && env.backend
    if (!backend) throw new Error(topic + ': backend unreachable')
    const p = backend.result && typeof backend.result === 'object' ? backend.result : {}
    const emsg = resolvePublishError(backend) || (backend.errors && backend.errors[0]) || (p && (p.message || p.error)) || ''
    if (!backend.ok || emsg || p.code) {
      const e = new Error(emsg || (p && p.message) || (topic + ' failed'))
      // 稳定错误码：result.code 优先；否则取信封 error_codes（与 errors 同序，可含空串）。
      const codes = Array.isArray(backend.error_codes) ? backend.error_codes : []
      const code = (p && p.code) || codes.find((c) => typeof c === 'string' && c) || ''
      if (code) e.code = code
      throw e
    }
    return p
  })
}

/**
 * 目录子项快照（filesys.list）。path 为空时取工作目录根。
 * 返回 {tree: {path, is_dir, children}}（对齐旧 GetFileTree 契约）。
 */
export function getFileTree(path) {
  return fileRequest('list', { path: path || currentWorkDir() || '' })
    .then((p) => ({
      tree: { path: p[FilesysListKeys.path] || '', is_dir: true, children: p[FilesysListKeys.children] || [] },
    }))
}

/**
 * Lazy-load children of a directory (depth=1)。
 * 返回 {children}（对齐旧 GetFileTreeChildren 契约）。
 */
export function getFileTreeChildren(dir) {
  return fileRequest('list', { path: dir })
    .then((p) => ({ children: p[FilesysListKeys.children] || [] }))
}

/**
 * 文本内容（filesys.content；二进制/大文件走 /show 预览，不读内容）。
 * 返回 {content, truncated}（对齐 61 §2.1 契约：result = {path, kind, content, truncated}）。
 */
export function readFile(path) {
  return fileRequest('content', { path })
    .then((p) => ({
      content: p[FilesysContentKeys.content] || '',
      truncated: !!p[FilesysContentKeys.truncated],
    }))
}

/**
 * 获取文件的 URL（通过 AssetServer Handler 的 /show/ 端点）
 * 用于二进制预览：图片、PDF、Office 文档等
 * 返回形如 /show/D:/path/to/file?instance_id=<id> 的 URL（同源，无需 CORS）
 * instance_id 为业务惯例必带字段（61-消息一览 §0）；桥侧 /show/ 只按路径取文件，忽略该 query。
 * 另支持**相对数据根**的上传引用（🆕 2026-10-10，`tmp/uploads/<name>` / `screenshot/<name>`）：
 * fileserver 按 `UploadRoot` 解析为绝对路径后服务（见 61 §1 gui.upload）。
 */
export function getFileUrl(path) {
  if (!path) return ''
  // 按 `/` 分段编码（保留分隔符）：路径可能含空格/`#`/`?` 等保留字符，整串拼接会破坏 URL
  // （E-04）。桥侧 /show/ 读 r.URL.Path（已解码），故分段编码不影响取文件。
  const encoded = String(path).replace(/\\/g, '/').split('/').map(encodeURIComponent).join('/')
  const url = '/show/' + encoded
  const id = currentInstanceId()
  return id ? url + '?instance_id=' + encodeURIComponent(id) : url
}

// ─── File tree context menu operations ─────────────

// 文件写操作（61-消息一览 §2）：删除/重命名/复制直连 filesys（remove/rename/copy），
// 磁盘变化由 watcher 自然广播 filesys.changed；本端成功已由本地 UI 即时更新。
export function renameFile(oldPath, newName, overwrite = false) {
  return fileRequest('rename', { path: oldPath, new_name: newName, overwrite: overwrite ? 1 : 0 })
}

// 移动文件/目录到新路径（newName 含路径分隔符 → 按移动处理）；同名冲突 err.code='exists'
export function moveFile(path, newPath, overwrite = false) {
  return fileRequest('rename', { path, new_name: newPath, overwrite: overwrite ? 1 : 0 })
}

export function deleteFilePath(path) {
  return fileRequest('remove', { path })
}

// 复制文件/目录（filesys.copy，61-消息一览 §2.2）：同名冲突 err.code='exists'
// dest_dir 缺省 = 源文件所在目录；new_name 提供 = 改名复制（同目录「副本」名由前端算好传入）。
export function copyFileTo(srcPath, { dest_dir, new_name, overwrite } = {}) {
  const body = { path: srcPath, overwrite: overwrite ? 1 : 0 }
  if (dest_dir) body.dest_dir = dest_dir
  if (new_name) body.new_name = new_name
  return fileRequest('copy', body)
}

// 建文件/目录 → filesys.create / mkdir
export function createFileInDir(dirPath, fileName) {
  return fileRequest('create', { dir: dirPath, name: fileName })
}

export function createDirInDir(dirPath, dirName) {
  return fileRequest('mkdir', { dir: dirPath, name: dirName })
}

// ─── GUI 本地面辅助（gui.* 消息，61-消息一览 §1）：publish + await 收集回复，
// 与 data-session-* / filesys.* 同模式（请求结果取 backend.result，校验 ok/errors）。
// 统一 30s 超时（对齐 fileRequest；E-06）。
//
// init-data「在飞共享」缓存（E-13）：主视图（预取消费）、文件树、预览区（CodeView）、工具栏、
// 日志配置等多个消费点各自在挂载时读启动快照；**在飞期间**并发消费共享同一次请求
// （启动预取 + 首挂去重不变，E-13）。E-21 修订：缓存**一次性**——resolve/reject 后即清槽
// （finally），已完成的快照不再缓存 → 组件随 SplitPanel pane 关闭重挂时重新拉取，
// 不再回退启动旧快照。同窗口内 workdir 不可变（切换目录 = 另开进程/窗口）→ 数据仍一致。
// 失败同样清槽可重读（与 utils/initDataPrefetch 同口径）；显式失效入口 = invalidateInitDataCache。
let _initDataPromise = null

// 显式失效 init-data 单飞缓存（E-21）：清掉在飞/已完成槽位，下次 loadInitData 重新拉取。
// （在飞请求本身无法取消，仅令后续消费不再共享它。）
export function invalidateInitDataCache() {
  _initDataPromise = null
}

function guiReq(action, body = {}) {
  const topic = 'gui.' + action
  const run = () => mq.emit(topic, body, { timeout: 30000 }).then((env) => {
    const backend = env && env.backend
    if (!backend) throw new Error(topic + ': backend unreachable')
    const p = backend.result && typeof backend.result === 'object' ? backend.result : {}
    const emsg = resolvePublishError(backend) || (backend.errors && backend.errors[0]) || (p && p.error) || ''
    if (!backend.ok || emsg || p.ok === false) {
      const e = new Error(emsg || (topic + ' failed'))
      e.action = action
      throw e
    }
    return p
  })
  if (action === 'init-data') {
    if (!_initDataPromise) {
      // finally = resolve/reject 都清槽：在飞共享、完成后一次性（E-21）。
      _initDataPromise = run().finally(() => { _initDataPromise = null })
    }
    return _initDataPromise
  }
  return run()
}

export function revealInExplorer(path) {
  return guiReq('reveal', { path })
}

/** 在系统终端打开到 path 所在目录（shell = cmd | powershell）。 */
export function openInConsole(path, shell = 'cmd') {
  return guiReq('console.open', { path, shell })
}

// 右键「打开」与「打开方式」：同一主题 `gui.open-with`，由 payload `mode` 区分语义
// （61 §1 2026-11-29 增补）：
//   - mode=default → 系统默认程序打开（ShellExecute 语义，文件/目录均可）；
//   - mode=dialog（缺省）→ Windows「打开方式」对话框。
// 此前二者同义（都弹「打开方式」对话框）→「打开」行为错误，已按用户口径修正。
export function openWithDefault(path) {
  return guiReq('open-with', { path, mode: 'default' })
}

export function openWithDialog(path) {
  return guiReq('open-with', { path, mode: 'dialog' })
}

// ─── 新增 API 绑定（GUI 本地面；61-消息一览 §1）─────────────────

export function loadInitData() {
  return guiReq('init-data', {})
}

// ── 启动期预取（2026-09-22）──────────────────────────────────────────────
// 背景：主视图（MainLayout）挂载受**实例认领**（instance-claim）门控，而布局/UI 恢复用的
// init-data 过去在 MainLayout.onMounted 才发起 → 「认领往返 + init-data 往返」串行，
// 主视图先按默认布局渲染、随后才跳到落盘值（默认布局闪现；宿主 ready 早于恢复落点）。
// 预取 = 引导期（App setup）即发起一次、与认领**并行**，主视图挂载时已就绪 → 恢复随首帧生效。
// 状态机（单飞 / 一次性消费 / 失败回退）抽在 `utils/initDataPrefetch.js`（纯模块，可直测）。
const _initData = createInitDataPrefetch(() => guiReq('init-data', {}))

/** 启动期预取 init-data（App 引导调用；失败清空以便后续重取）。 */
export function prefetchInitData() {
  return _initData.prefetch()
}

/**
 * 取启动期预取结果并**消费**（一次性）：仅服务主视图首帧的布局/UI 恢复；
 * 无预取 / 已被消费 / 预取失败 → 回落实时读取（行为与既有 `loadInitData` 一致）。
 */
export function loadInitDataPrefetched() {
  return _initData.consume()
}

export function saveFileTreeState(state) {
  return guiReq('ui.save', { [GuiUiSaveKeys.filetree]: state })
}

export function saveWindowState(state) {
  return guiReq('ui.save', { [GuiUiSaveKeys.window]: state })
}

export function saveLayoutState(state) {
  return guiReq('ui.save', { [GuiUiSaveKeys.layout]: state })
}

export function saveUIState(state) {
  return guiReq('ui.save', { [GuiUiSaveKeys.ui]: state })
}

export function saveOpenedFiles(paths) {
  return guiReq('ui.save', { [GuiUiSaveKeys.opened_files]: paths || [] })
}
