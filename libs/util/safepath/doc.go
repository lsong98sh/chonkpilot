// Package safepath 提供删除/移动前的「危险根目录」拒绝与父子包含判定（unsafe root / is within）。
//
// 语义对齐 chonkpilot-plugins/file 的 filetool.fsops（unsafeRoot / isWithin）：纯字符串判定，
// 不访问文件系统（仅安全地查询用户主目录用于比对）。
package safepath
