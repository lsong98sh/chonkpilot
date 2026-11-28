package extx

import (
	"sort"
	"strings"
)

// Normalize 归一扩展名列表（normalize extensions）：去空、补 '.' 前缀、小写、
// 去重、升序排序。始终返回非 nil 切片（无有效项 → 空切片）。
func Normalize(exts []string) []string {
	set := Set(exts)
	out := make([]string, 0, len(set))
	for e := range set {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

// Set 把扩展名列表转为集合（extension set）：小写、补 '.' 前缀、去空、去重。
// 键形如 ".go"、".ts"；空项与纯空白项被丢弃。
func Set(exts []string) map[string]bool {
	m := make(map[string]bool, len(exts))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		m[e] = true
	}
	return m
}
