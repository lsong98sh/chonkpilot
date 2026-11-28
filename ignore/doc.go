// Package ignore 是 gitignore(5) 语义的完整实现：纯解析/匹配内核 + I/O 外壳。
//
// 纯内核（不读盘、不缓存、不持状态）：
//
//	Parse       解析 gitignore 文本为有序规则
//	Rule.Match  单条规则判定（match）
//	Match       按「强制 + 有序」两组规则求值（evaluate）
//	BuiltinRules / DefaultRules  只读常量规则表
//	NormalizeRel / AncestorDirs  路径归一与祖先枚举
//
// I/O 外壳（实例化 API，推荐用法）：
//
//	m := ignore.New(root, ignore.Options{StackGitignore: true, UserRules: ...})
//	m.Ignored(rel)      // 判定单条相对路径（含祖先目录剪枝）
//	m.WalkDir(fn)       // 按排除规则遍历文件系统
//
// 另有包级 `WalkDir(root, opts, fn)` 便捷入口（一次性实例）。规则来源与优先级见 io.go 文件头。
//
// 语义（低 → 高，最后一条匹配的规则决定，「!」= 取消忽略 / negation）：
//
//	内置强制排除（BuiltinRules，不可被任何 '!' 反选）
//	→ 默认排除（DefaultRules，可被 '!' 反选）
//	→ 全局 ignore / info-exclude / 各级 .gitignore（StackGitignore=true 时）
//	→ 调用方用户规则（Options.UserRules，最高优先级）
//
// 「目录被忽略 = 不下降」由 Matcher 统一实现（父目录命中即剪枝，其子级 '!' 规则无法救回——与 git 一致）。
package ignore
