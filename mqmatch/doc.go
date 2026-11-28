// Package mqmatch 是 MQ 主题（subject）通配匹配的**纯函数**实现（MQ topic matching）。
//
// 语义（与 chonkpilot 的 mq / uds 侧本地订阅表一致）：
//
//	主题按 '.' 分段；`*` 匹配**恰好一段**，`>` 匹配**剩余多段**（含零段）。
//
// 只做字符串换算：不识业务主题、不持订阅表、不做 I/O。
package mqmatch
