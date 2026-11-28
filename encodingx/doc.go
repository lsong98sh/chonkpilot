// Package encodingx 文本编码识别与互转（encoding detection / decode / encode）。
//
// 全仓单一实现：文件域（file 插件 fileops/filetool、主仓 mcp-tools fileops）与索引域
// （vfts 引擎）共用本包，禁止在业务包再写一份「BOM 判定 / 候选打分 / GBK 解码」。
//
// 能力范围：
//   - BOM 判定（UTF-8 / UTF-16 LE-BE）与显式编码名归一；
//   - 按编码名解码为 UTF-8 字符串 / 反向编码（UTF-16 可控制是否写 BOM）；
//   - 候选编码打分（UTF-8、GBK、GB18030、Shift-JIS、Big5、EUC-KR）；
//   - 自动解码（BOM → 严格 UTF-8 → 首个「可读」候选）与原编码回写名；
//   - 「像中文」判据（常用字占比，供索引侧拒绝日/韩/繁误码）。
//
// 唯一的第三方依赖是 golang.org/x/text（纯 Go 编码表，无 cgo / 无 init 副作用）。
package encodingx
