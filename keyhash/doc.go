// Package keyhash 提供 sha1 派生的稳定短键（sha1 key hash）。
//
// 语义参考 chonkpilot-plugins/codegraph 的 manifestKeyOf：文件唯一 key = sha1(绝对路径)
// 前 8 字节的十六进制（16 hex 字符）。
package keyhash
