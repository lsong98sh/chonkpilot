// Package textx 是文本处理的**纯函数**实现（text utilities）：行切分、行计数、
// 换行归一、UTF-16 BOM 识别、二进制判定、token 粗估。
//
// 行语文义（与 fileops 的 countLines / filetool 的 splitLines 一致）：
//
//   - 只去**恰好一个**尾换行（"a\nb\n" → 2 行；"\n\n" → 2 行；"" → 0 行）；
//   - CRLF 一律先归一为 LF。
//
// 只做字节 / 字符串换算：不读盘、不缓存、不持状态。
package textx
