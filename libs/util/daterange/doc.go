// Package daterange 提供日期区间解析与包含判定（date range，闭区间）。
//
// 语义对齐 chonkpilot-plugins/file 的 filetool.parseFindPeriod：入参为 YYYY-MM-DD 字符串，
// 空串表示不限；To 取当日 23:59:59.999999999（含当日全天）。解析只用固定布局，
// 不依赖当前时间。
package daterange
