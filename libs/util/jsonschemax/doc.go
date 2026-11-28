// Package jsonschemax 提供工具 JSON Schema 的顶层归一：确保 schema 顶层 type 为 object
// （缺失即补齐，非法 type 报错）。
//
// Package jsonschemax normalizes tool JSON schemas at the top level: the root type
// must be "object" (missing type is filled in, non-object type is an error).
// English keywords: json schema, normalize object type.
package jsonschemax
