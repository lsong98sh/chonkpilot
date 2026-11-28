// Package extx 是扩展名归一与集合的**纯函数**实现（extension normalize / set）。
//
// 归一规则（与 codegraph / vfts 引擎的 normalizeExts 一致）：
// 去空、补 '.' 前缀、小写、去重、排序。
//
// 只做字符串换算：不读配置、不缓存、不持状态。
package extx
