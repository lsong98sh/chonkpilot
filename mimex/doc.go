// Package mimex 提供扩展名 → MIME 推断与文本类型判定（mime by extension / is text mime）。
//
// 语义对齐 chonkpilot 主仓 gui/fileserver 的 MIMEByExtension（宿主统一 MIME 表）与
// contractmd.IsTextMime。映射表与源码一致，未知扩展名回落 application/octet-stream。
package mimex
