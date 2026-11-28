# API 目录（自动生成，勿手改）

> 生成：`go run ./cmd/gencatalog`；新增/修改导出函数后重跑并一起提交。

| 包 | 函数 | 说明 |
|---|---|---|
| `argv` | `Split(s string) ([]string, error)` | Split 按空白拆分命令行（split command line）：空格与制表符为分隔符；双引号内保持整段并 |
| `configkit` | `ExplicitKeys(values map[string]string) []string` | ExplicitKeys 返回 values 中值非空的键，按字典序升序（稳定序）；无有效键返回 nil。 |
| `configkit` | `ExplicitKeysInOrder(values map[string]string, order []string) []string` | ExplicitKeysInOrder 返回 values 中「存在」的键，按给定 order 顺序（显式键、稳定序）； |
| `configkit` | `IntPtr(n int) *int` | IntPtr 返回 n 的指针（配置字段 min/max 需要 *int 形态）。 |
| `configkit` | `IsKnownKey(known []string, k string) bool` | IsKnownKey 判定 k 是否在已知键清单 known 中（精确匹配）。 |
| `configkit` | `NormalizeBool(key string, raw any) (string, error)` | NormalizeBool 校验并归一布尔配置值：TrimSpace + 小写后只接受 "true"/"false"， |
| `configkit` | `NormalizeInt(key string, raw any, min, max int) (string, error)` | NormalizeInt 校验并归一整数配置值：TrimSpace 后按 strconv.Atoi 解析， |
| `configkit` | `SaveEntries(payload map[string]any) (map[string]any, error)` | SaveEntries 取保存载荷里的 entries 对象：缺失 / null → `config_invalid: 缺少 entries`， |
| `convx` | `Clamp(v, lo, hi int) int` | Clamp 把 v 夹取到 [lo, hi]；lo > hi 时按 lo 处理（返回 lo）。 |
| `convx` | `IntLoose(s string) int` | IntLoose 宽松解析整数：允许前导 +/- 与后续非数字内容（取连续数字前缀）， |
| `convx` | `IntStrict(s string) (int, bool)` | IntStrict 严格解析整数：仅接受 TrimSpace 后可被 strconv.Atoi 完整解析的内容。 |
| `convx` | `ToStr(v any) string` | ToStr 把任意值转成字符串：nil → ""，string 原样，json.Number 取字面量， |
| `convx` | `Truthy(s string) bool` | Truthy 宽松判定真值：TrimSpace 后转小写，命中 true/1/yes/y/on 为真，其余为假。 |
| `daterange` | `Parse(from, to string) (Range, error)` | Parse 解析日期区间（parse date range）：from/to 为 YYYY-MM-DD，空串表示不限； |
| `encodingx` | `AutoName(data []byte) string` | AutoName 返回「回写时应使用的编码名」（识别顺序与 DecodeAuto 一致）： |
| `encodingx` | `BOMName(data []byte) string` | BOMName 返回数据开头 BOM 对应的编码名（"utf-8" / "utf-16le" / "utf-16be"；无 BOM → ""）。 |
| `encodingx` | `BestAuto(data []byte) (Candidate, bool)` | BestAuto 高置信度识别遗留编码。 |
| `encodingx` | `Candidates(data []byte) []Candidate` | Candidates 给出数据全部可解码的候选编码（UTF-8 仅在严格合法时出现）， |
| `encodingx` | `Confidence(cands []Candidate) string` | Confidence 依据前两名分差给出置信度（high / medium / low）。 |
| `encodingx` | `Decode(name string, data []byte) (string, error)` | Decode 按编码名解码为字符串。UTF-8 原样返回（不剥 BOM，由调用方决定）； |
| `encodingx` | `DecodeAuto(data []byte) (string, string)` | DecodeAuto 自动解码：UTF-16 BOM → 严格 UTF-8 → 依次尝试 GBK / Shift-JIS / Big5 / EUC-KR |
| `encodingx` | `DisplayName(data []byte) string` | DisplayName 返回显示用编码名（UTF-16LE/BE / UTF-8 / binary）： |
| `encodingx` | `Encode(name, s string, withBOM bool) ([]byte, error)` | Encode 按编码名把字符串编码为字节。UTF-8 原样（BOM 由调用方决定）； |
| `encodingx` | `IsUTF8Text(data []byte) bool` | IsUTF8Text 判断数据是否为严格合法 UTF-8 且不含 NUL（供「写入用 auto 编码」判断）。 |
| `encodingx` | `LooksLikeChinese(s string) bool` | LooksLikeChinese 判定解码结果是否像中文：非 ASCII 词字符（汉字 / 假名 / 谚文）中， |
| `encodingx` | `Normalize(name string) string` | Normalize 归一编码名：大小写 / 连字符 / 下划线 / 常见别名（cp936→gbk、sjis→shift_jis 等）。 |
| `encodingx` | `Sample(s string, maxRunes int) string` | Sample 截取用于人工 / LLM 判断的样本（按 rune 截断，避免切碎多字节字符）。 |
| `encodingx` | `Visible(s string) bool` | Visible 判断解码结果是否「可读」：替换符数量少于文本 rune 数的一半。 |
| `extx` | `Normalize(exts []string) []string` | Normalize 归一扩展名列表（normalize extensions）：去空、补 '.' 前缀、小写、 |
| `extx` | `Set(exts []string) map[string]bool` | Set 把扩展名列表转为集合（extension set）：小写、补 '.' 前缀、去空、去重。 |
| `glob` | `Match(name, pattern string) bool` | Match 判定 name 是否匹配单个 glob 模式（glob match / single pattern）。 |
| `glob` | `MatchAny(name string, patterns []string) bool` | MatchAny 判定 name 是否命中 patterns 中任一模式（match any / OR）。 |
| `glob` | `MatchCSV(name, patterns string) bool` | MatchCSV 判定 name 是否命中「逗号 / 竖线分隔」的多模式串（CSV patterns）。 |
| `ignore` | `AncestorDirs(rel string) []string` | AncestorDirs 返回 rel 的全部祖先目录（ancestor dirs / prune，自浅至深，'/' 分隔； |
| `ignore` | `BuiltinRules() []Rule` | BuiltinRules 返回内置强制排除规则（builtin / forced rules）：VCS 元数据目录与 |
| `ignore` | `ConfigOptions(keys Keys, get func(key string) (string, bool), workdir string) (*Options, bool, error)` | ConfigOptions 由「配置读取器」构造遍历排除配置： |
| `ignore` | `DefaultRules() []Rule` | DefaultRules 返回默认排除规则（default rules）：依赖目录与构建产物目录。 |
| `ignore` | `ExcludeRules(root string) []Rule` | ExcludeRules <root>/.git/info/exclude 规则（缺失 → nil）。 |
| `ignore` | `FileRules(path, base string) []Rule` | FileRules 读取 path 并按 gitignore 语法解析（base 语义同 Parse）。 |
| `ignore` | `GlobalRules() []Rule` | GlobalRules 全局 ignore 规则：$XDG_CONFIG_HOME/git/ignore 或 ~/.config/git/ignore（缺失 → nil）。 |
| `ignore` | `LastMatch(rules []Rule, rel string, isDir bool) (ignored, matched bool)` | LastMatch 按「最后一条匹配的规则决定」求值（last match wins）：返回 (是否忽略, 是否命中)； |
| `ignore` | `Match(forced, ordered []Rule, rel string, isDir bool) bool` | Match 判定 rel 是否被忽略（match / evaluate）：forced 命中即忽略（不可被 '!' 反选）； |
| `ignore` | `MatchesAny(rules []Rule, rel string, isDir bool) bool` | MatchesAny 判定 rules 中是否有任一规则命中 rel（any-match，不做 '!' 语义）： |
| `ignore` | `New(root string, opts Options) *Matcher` | New 在 root 上创建排除求值实例（root 为空 → 仍可用，只是不读 .gitignore）。 |
| `ignore` | `NormalizeRel(rel string) string` | NormalizeRel 归一「相对 root」路径（normalize / relative path）：'\' → '/'， |
| `ignore` | `Parse(content, base string) []Rule` | Parse 解析一段 gitignore 文本为有序规则列表（parse / gitignore syntax）： |
| `ignore` | `WalkDir(root string, opts Options, fn fs.WalkDirFunc) error` | WalkDir 在 root 上创建一次性实例并遍历（便捷入口；批量判定请复用 Matcher）。 |
| `jsonschemax` | `NormalizeObject(schema map[string]any) (map[string]any, error)` | NormalizeObject 归一 schema 顶层 type：nil / 空对象 → {"type":"object"}； |
| `jsonval` | `Bool(v any, def bool) bool` | Bool 把任意 JSON 值转成 bool：bool 原样；字符串按 true/1/yes/on 与 false/0/no/off |
| `jsonval` | `Clone(v any) any` | Clone 经 JSON 往返深拷贝 v；序列化或反序列化失败时返回原值。 |
| `jsonval` | `Int(v any) int` | Int 把任意 JSON 值转成 int：支持 int / int64 / float64 / json.Number / 数字字符串， |
| `jsonval` | `Lookup(m map[string]any, path string) (any, bool)` | Lookup 按点路径查找嵌套对象：path 为空返回 m, true；路径任一段缺失或 |
| `jsonval` | `MergeMissing(args, defaults map[string]any) map[string]any` | MergeMissing 返回新 map：先复制 args，再用 defaults 填补 args 缺失的键； |
| `jsonval` | `Str(v any) string` | Str 把任意 JSON 值转成字符串：nil → ""，string 原样，json.Number 取字面量， |
| `jsonval` | `Unwrap(b []byte) any` | Unwrap 解析 JSON 并在含非 nil "result" 键的对象上逐层剥壳（最多 3 层）； |
| `jsonval` | `UnwrapMap(b []byte) map[string]any` | UnwrapMap 解析 JSON 并解包 result 信封，随后断言为对象；不是对象或解析失败返回 nil。 |
| `keyhash` | `SHA1Hex(s string) string` | SHA1Hex 返回字符串 sha1 的完整十六进制摘要（sha1 hex，40 个 hex 字符）。 |
| `keyhash` | `SHA1Short(s string, n int) string` | SHA1Short 返回 sha1 摘要前 n 字节的十六进制（sha1 short hash，2*n 个 hex 字符）： |
| `mimex` | `ByExt(ext string) string` | ByExt 按扩展名推断 MIME（mime by extension）：扩展名带不带前导点均可、大小写不敏感； |
| `mimex` | `IsText(mime string) bool` | IsText 判定 MIME 是否为文本类型（is text mime）：text/ 前缀、若干 application 文本类型， |
| `mqmatch` | `Match(pattern, subject string) bool` | Match 判定 subject 是否命中 pattern（match / topic）。例： |
| `mqmatch` | `MatchTokens(pattern, subject []string) bool` | MatchTokens 判定 subject 段序列是否命中 pattern 段序列（match tokens / recursive）。 |
| `mqmatch` | `Split(subject string) []string` | Split 按 '.' 把主题切成段（split / segments）；空主题 → nil（零段）。 |
| `namex` | `Base(name string) string` | Base 取路径的最后一段（base name）：空串、"."、".." 一律返回空串。 |
| `namex` | `EnsureExt(name, ext string) string` | EnsureExt 确保文件名带指定扩展名（ensure extension）：ext 自动补前导点； |
| `namex` | `ExtAllowed(name string, list []string) bool` | ExtAllowed 判定文件名扩展名是否在白名单内（ext allowed）：list 每项自动补前导点、 |
| `namex` | `ReplaceIllegal(name string) string` | ReplaceIllegal 把文件名中的非法字符替换为下划线（replace illegal chars）： |
| `namex` | `SafeExt(name string, allow map[string]bool) string` | SafeExt 返回安全的小写扩展名（含点，safe ext）：无扩展名 → ".bin"； |
| `namex` | `Sanitize(name string) string` | Sanitize 严格净化文件名（sanitize filename），语义对齐 websearch.sanitizeFilename： |
| `pathutil` | `HostEnv() map[string]string` | HostEnv 返回宿主注入的 CHONKPILOT_* 五元组（缺失为空串）；TEMPDIR/EXEDIR 由本进程自算。 |
| `pathutil` | `InvalidMessage(raw string) string` | InvalidMessage 构造路径不合规的统一错误消息（含原值与允许的三种写法）。 |
| `pathutil` | `Resolve(raw, instanceID string) (string, string)` | Resolve 解析工具参数路径（R-11 严格语义）： |
| `pathutil` | `TempRoot(instanceID string) (string, error)` | TempRoot 返回指定 instance 的临时目录根：<系统 temp>/chonkpilot/<sanitize(instance)>。 |
| `pathx` | `Clean(p string) string` | Clean 返回路径的词法净化结果（clean path），等价于 filepath.Clean。 |
| `pathx` | `ExpandHome(p string) string` | ExpandHome 把 ~ / ~/x / ~\x 前缀展开为用户主目录（expand home）；~foo（非 ~/ 前缀）不展开， |
| `pathx` | `FromLogical(workdir, p string) string` | FromLogical 把落库逻辑路径还原为绝对路径（from logical，展开 workdir）： |
| `pathx` | `InvalidPathMessage(raw string) string` | InvalidPathMessage 构造路径不合规的统一错误消息（invalid path message，单一实现， |
| `pathx` | `JoinUnderRoot(root, rel string) (string, bool)` | JoinUnderRoot 把相对部分接到根下（join under root）；`..` 越出根（Clean 后不再以根为前缀） |
| `pathx` | `Resolve(tempRoot, raw, base string) (string, string)` | Resolve 是路径解析的唯一入口（resolve path，R-11 严格语义），tempRoot 由调用方传入 |
| `pathx` | `ResolveDir(raw, base string) string` | ResolveDir 解析 CLI 目录字符串（resolve dir，历史语义）：先展开 ~ 前缀，绝对路径 Clean 原样， |
| `pathx` | `Same(a, b string) bool` | Same 判定两个路径是否指向同一位置（same path）：Clean 后做大小写不敏感比较 |
| `pathx` | `SanitizeInstance(id string) string` | SanitizeInstance 清洗 instance id（sanitize instance）：仅保留字母/数字/-/_/.， |
| `pathx` | `ToLogical(workdir, p string) string` | ToLogical 把绝对路径归一为落库用逻辑路径（to logical，相对 workdir、斜杠归一）： |
| `pathx` | `TrimTempPrefix(raw string) (string, bool)` | TrimTempPrefix 识别 !/ 或 !\ 前缀（temp prefix）并返回其后的相对部分（去掉前导分隔符）。 |
| `pathx` | `Within(root, p string) bool` | Within 判定 p 是否等于 root 或落在 root 之内（within root，含 root 自身）： |
| `redact` | `IsSecretName(name string) bool` | IsSecretName 判定名字是否属于密钥类（大小写不敏感的子串匹配）： |
| `redact` | `Mask(s string) string` | Mask 返回密钥回显掩码：先 TrimSpace；空 → ""；长度 <= 8 → "****"； |
| `redact` | `Text(s string, secrets ...string) string` | Text 把文本 s 中出现的 secret 原文替换为 "***"：长度 < 3 的 secret（含空串）跳过， |
| `safepath` | `IsWithin(child, parent string) bool` | IsWithin 判定 child 是否等于或位于 parent 之内（is within，含 parent 自身）： |
| `safepath` | `RefuseUnsafeRoot(path string) string` | RefuseUnsafeRoot 判定路径是否为不可删除的危险根（refuse unsafe root）：拒绝文件系统根 / |
| `sandbox` | `EnsureLowIL(dir string) error` | EnsureLowIL 在非 Windows 平台恒返回 [ErrUnsupportedPlatform]。 |
| `sandbox` | `EnsureLowIL(dir string) error` | EnsureLowIL 给目录打 Low IL 标签（`(OI)(CI)L`，递归继承到新建子项），使 Low IL 子进程可写。 |
| `sandbox` | `EnsureLowILCached(dir string) error` | EnsureLowILCached 给目录打 Low IL 标签（幂等；进程内缓存**成功**结果）。 |
| `sandbox` | `ExistingRealPath(p string) string` | ExistingRealPath 返回**已存在**目录的真实路径；解析失败回落 Clean。 |
| `sandbox` | `Prepare(cmd *exec.Cmd, spec Spec) error` | Prepare 只把 Low IL 令牌挂到 cmd 上（不 Start、不建 Job）， |
| `sandbox` | `Prepare(cmd *exec.Cmd, spec Spec) error` | Prepare 在非 Windows 平台恒返回 [ErrUnsupportedPlatform]。 |
| `sandbox` | `RealPath(p string) string` | RealPath 返回路径的真实形态：整条路径可解析 → EvalSymlinks 结果； |
| `sandbox` | `Start(cmd *exec.Cmd, spec Spec) (cleanup func(), err error)` | Start 以 Low Integrity Level 令牌启动 cmd，并在启动后把进程放进 Job Object。 |
| `sandbox` | `Start(cmd *exec.Cmd, spec Spec) (cleanup func(), err error)` | Start 在非 Windows 平台恒返回 [ErrUnsupportedPlatform]。 |
| `scriptrun` | `ElevationMessage(command, detail string) string` | ElevationMessage 组装「需要管理员权限」的提示文案（附可复制命令行）。 |
| `scriptrun` | `Run(ctx context.Context, opt Options) (Result, error)` | Run 执行一次脚本/命令。返回的 error 表示**参数级/前置条件**失败（runtime 非法、 |
| `strlist` | `Split(s string) []string` | Split 按 , ; \n \r 切分 s，逐项 TrimSpace 并丢弃空项；保序且保留重复。 |
| `strlist` | `SplitDedup(s string) []string` | SplitDedup 与 Split 同规则切分，但按首次出现顺序去重；无有效项时返回 nil。 |
| `strlist` | `SplitKV(s string) map[string]string` | SplitKV 按行解析 `key=value`：跳过空行与不含 "=" 的行；键取第一个 "=" 之前、 |
| `strlist` | `TrimDropEmpty(items []string) []string` | TrimDropEmpty 逐项 TrimSpace 并丢弃空项（保序保重复）；全部为空时返回 nil。 |
| `strx` | `FirstNonEmpty(vals ...string) string` | FirstNonEmpty 返回首个非空字符串；全部为空（或未传参）时返回 ""。 |
| `strx` | `NormalizeEnum(v string, allowed []string, fallback string) string` | NormalizeEnum 把 v 归一为 allowed 中的标准写法：先 TrimSpace，再大小写不敏感匹配； |
| `strx` | `SafeSeg(s, fallback string) string` | SafeSeg 把 s 净化为安全路径片段：保留 A-Za-z0-9-_.，其余字符逐个替换为 "_"； |
| `strx` | `ScopedKey(scope, id string) string` | ScopedKey 拼接作用域键：scope 为空时返回 id，否则返回 scope + "\x00" + id。 |
| `strx` | `Slug(s string) string` | Slug 把 s 归一为 slug：转小写，非 [a-z0-9] 的连续段替换为 "-"，去掉首尾 "-"； |
| `strx` | `TruncBytes(s string, max int) string` | TruncBytes 按字节截断 s（max <= 0 返回 ""），截断点回退到合法 UTF-8 边界。 |
| `strx` | `TruncRunes(s string, max int) string` | TruncRunes 按 rune 截断 s，最多保留 max 个 rune；max <= 0 返回 ""。 |
| `strx` | `TruncRunesEllipsis(s string, max int) string` | TruncRunesEllipsis 按 rune 截断并在截断时追加 "…"，总 rune 数不超过 max； |
| `taskx` | `Get[T any](ctx context.Context, k Key[T]) (T, bool)` | Get 读取 k 对应的值；缺失或类型不符时 ok=false。 |
| `taskx` | `Go[T any](ctx context.Context, spec Spec, h Handler[T], action Action[T]) *Job[T]` | Go 启动单次调用外壳并立即返回 Job。 |
| `taskx` | `NewKey[T any](name string) Key[T]` | NewKey 创建一个带名字的泛型上下文键。 |
| `taskx` | `SystemTimer() TimerFactory` | SystemTimer 返回基于 time.Timer 的工厂。 |
| `taskx` | `With[T any](ctx context.Context, k Key[T], v T) context.Context` | With 返回携带 k=v 的派生 ctx。 |
| `textx` | `CountLines(data []byte) int` | CountLines 统计逻辑行数（count lines）：统计 '\n' 个数；末字节非 '\n' 且 len > 0 |
| `textx` | `EstimateTokens(s string) int` | EstimateTokens 粗估 token 数（estimate tokens）：rune 数除以 2。 |
| `textx` | `HasUTF16BOM(data []byte) bool` | HasUTF16BOM 报告数据是否以 UTF-16 LE / BE BOM 开头（UTF-16 BOM detection）。 |
| `textx` | `IsBinary(data []byte) bool` | IsBinary 判定数据是否为二进制（binary detection）：前 8192 字节含 NUL 即二进制； |
| `textx` | `NormalizeNewlines(s string) string` | NormalizeNewlines 把 CRLF 归一为 LF（normalize newlines）；单独的 '\r' 保持原样。 |
| `textx` | `SplitLines(text string) []string` | SplitLines 把文本切成行（split lines）：CRLF 先归一为 LF，再按 '\n' 切分， |
| `trayconsole` | `Start(opts Options) (*Console, error)` | Start 创建托盘图标与（隐藏的）输出窗口，返回可写入的 Console。 |
| `trayconsole` | `Start(opts Options) (*Console, error)` | Start 在非 Windows 平台不支持托盘窗口（调用方回落为仅 stderr）。 |
| `winproc` | `EnsureKillOnCloseJob()` | EnsureKillOnCloseJob 令当前进程加入一个 kill-on-close 的 Job Object（幂等：进程内只建一次； |
| `winproc` | `EnsureKillOnCloseJob()` | EnsureKillOnCloseJob 非 Windows 平台为 no-op（Job Object 为 Windows 专有机制；C-40）。 |
| `winproc` | `KillTree(pid int) error` | KillTree 终止指定进程及其**全部子孙进程**（Windows：`taskkill /T /F`）。 |
| `winproc` | `KillTree(pid int) error` | KillTree 非 Windows 平台仅终止指定进程（无 taskkill /T 等价树杀；调用方主要用于 Windows）。 |
| `winproc` | `SysProcAttr() *syscall.SysProcAttr` | SysProcAttr 返回隐藏子进程控制台窗口的进程创建属性： |
| `winproc` | `SysProcAttr() *syscall.SysProcAttr` | SysProcAttr 非 Windows 平台无「控制台窗口」概念，返回 nil（不设置进程属性）， |
