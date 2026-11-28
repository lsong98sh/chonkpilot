// Package strlist 提供分隔符列表解析：逗号 / 分号 / 换行切分（保序保重复或去重）、
// 空白与空项剔除、按行解析 `key=value` 映射。
//
// Package strlist provides stateless list parsing helpers: comma/semicolon/newline
// splitting (order-preserving, optional dedup), trim-and-drop-empty, and per-line
// `key=value` map parsing. English keywords: split, dedup, key-value.
package strlist
