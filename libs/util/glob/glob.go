package glob

import (
	"path/filepath"
	"strings"
)

// Match 判定 name 是否匹配单个 glob 模式（glob match / single pattern）。
//
// 不含 `**` → 用 filepath.Match（保留 `[...]` 字符类、`?` 等完整语义）；
// 含 `**` → 走本包实现（double star，跨路径分隔符；`*` / `?` 不跨段）。
// 空模式只匹配空名字（多模式的「空模式 = 全匹配」语义在 MatchCSV）。
func Match(name, pattern string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := filepath.Match(pattern, name)
		return ok
	}
	return matchDoubleStar(pattern, name)
}

// MatchAny 判定 name 是否命中 patterns 中任一模式（match any / OR）。
// patterns 为空 → false（未给模式 = 不命中）。
func MatchAny(name string, patterns []string) bool {
	for _, p := range patterns {
		if p == "" {
			continue
		}
		if Match(name, p) {
			return true
		}
	}
	return false
}

// MatchCSV 判定 name 是否命中「逗号 / 竖线分隔」的多模式串（CSV patterns）。
//
// 先按 ',' 与 '|' 切分并去空白、丢空项，再交给 MatchAny。
// 空串 → true（等价「未配置过滤 = 全部放行」）；全空白/全分隔符 → false（与原实现一致）。
func MatchCSV(name, patterns string) bool {
	if patterns == "" {
		return true
	}
	return MatchAny(name, splitPatterns(patterns))
}

// splitPatterns 按 ',' / '|' 切分模式串并去空白、丢空项（保序）。
func splitPatterns(patterns string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(patterns, func(r rune) bool { return r == ',' || r == '|' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// matchDoubleStar 匹配含 `**` 的模式（回溯实现）：`**` 匹配任意字符（含分隔符），
// `*` 匹配段内任意字符，`?` 匹配段内单个字符。
func matchDoubleStar(pattern, name string) bool {
	p := []rune(pattern)
	n := []rune(name)
	var match func(pi, ni int) bool
	match = func(pi, ni int) bool {
		for pi < len(p) {
			switch p[pi] {
			case '*':
				if pi+1 < len(p) && p[pi+1] == '*' {
					// `**`：匹配任意字符（含 '/'、'\\'），回溯尝试剩余位置
					pi += 2
					for k := ni; k <= len(n); k++ {
						if match(pi, k) {
							return true
						}
					}
					return false
				}
				// 单个 `*`：不跨路径分隔符
				pi++
				for {
					if match(pi, ni) {
						return true
					}
					if ni >= len(n) || isPathSep(n[ni]) {
						return false
					}
					ni++
				}
			case '?':
				if ni >= len(n) || isPathSep(n[ni]) {
					return false
				}
				pi++
				ni++
			default:
				if ni >= len(n) || n[ni] != p[pi] {
					return false
				}
				pi++
				ni++
			}
		}
		return ni == len(n)
	}
	return match(0, 0)
}

// isPathSep 报告 rune 是否为路径分隔符（'/' 或 '\\'）。
func isPathSep(r rune) bool { return r == '/' || r == '\\' }
