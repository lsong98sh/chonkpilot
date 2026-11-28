# chonkpilot-util

ChonkPilot 全仓共用的**无状态 utility**：只做「输入 → 输出」，不持库、不缓存、不起 goroutine、不读写文件系统、不依赖业务包。

## 硬约束

- 只允许标准库依赖；**唯一白名单 = `golang.org/x/text`**（纯 Go 编码表，仅 `encodingx` 使用）。
- 禁止 `init()`、包级可变变量、`sync`、`time.Now`、随机源（需要时由调用方传入）。
- 允许只读常量表（扩展名表、MIME 表等）。
- 每个子包独立引用；**禁止聚合入口包**（聚合会把 `init` 与重依赖一起拉进 exe）。

## 子包

| 子包 | 职责 |
|------|------|
| `strx` | 字符串：首非空、rune 安全截断、安全片段、slug、枚举归一 |
| `strlist` | 逗号/分号/换行列表解析（保序保重复 / 去重） |
| `convx` | 任意值转字符串、bool/int 宽松与严格解析、clamp |
| `pathx` | 路径展开、解析、越界判定、逻辑路径转换 |
| `namex` | 文件名净化、扩展名归一/白名单（含 Windows 保留名） |
| `glob` | glob 匹配（支持 `**`） |
| `ignore` | gitignore 语义解析与匹配（纯内核） |
| `textx` | 行切分/计数、换行归一、二进制判定、token 估算 |
| `encodingx` | 编码识别/解码/编码（BOM、UTF-16、GBK/GB18030、候选打分、中文判据） |
| `jsonval` | JSON 值取值、信封解包、默认合并、深拷贝 |
| `configkit` | 插件配置脚手架（int 归一、entries 解析、显式键） |
| `mqmatch` | MQ 主题 `*` / `>` 匹配 |
| `extx` | 扩展名归一与集合 |
| `safepath` | 危险根目录拒绝、包含判定 |
| `redact` | 密钥掩码与名称判定 |
| `argv` | 引号感知的命令行切分 |
| `daterange` | `YYYY-MM-DD` 区间解析与判定 |
| `keyhash` | SHA1 短 key |
| `mimex` | 扩展名 → MIME、文本类型判定 |
| `jsonschemax` | JSON Schema 顶层 object 归一 |

## 验证

```powershell
$env:GOROOT="e:\GoDev\go1.26"
$env:Path = "e:\GoDev\go1.26\bin;" + $env:Path
go build ./...
go test ./...
```
