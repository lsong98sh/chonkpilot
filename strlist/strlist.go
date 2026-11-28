package strlist

import "strings"

// splitFunc 判定分隔符：逗号 / 分号 / 换行 / 回车（英文：comma, semicolon, newline）。
func splitFunc(r rune) bool {
	return r == ',' || r == ';' || r == '\n' || r == '\r'
}

// Split 按 , ; \n \r 切分 s，逐项 TrimSpace 并丢弃空项；保序且保留重复。
// 无有效项时返回 nil。English keyword: split list, order-preserving with duplicates.
func Split(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, splitFunc) {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// SplitDedup 与 Split 同规则切分，但按首次出现顺序去重；无有效项时返回 nil。
// English keyword: split list with dedup, order-preserving.
func SplitDedup(s string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.FieldsFunc(s, splitFunc) {
		p := strings.TrimSpace(part)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// TrimDropEmpty 逐项 TrimSpace 并丢弃空项（保序保重复）；全部为空时返回 nil。
// English keyword: trim and drop empty items.
func TrimDropEmpty(items []string) []string {
	var out []string
	for _, it := range items {
		if s := strings.TrimSpace(it); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// SplitKV 按行解析 `key=value`：跳过空行与不含 "=" 的行；键取第一个 "=" 之前、
// 值取之后，两者均 TrimSpace；重复键以后出现者为准。总会返回非 nil map。
// English keyword: parse key=value lines into map.
func SplitKV(s string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r'
	}) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		i := strings.IndexByte(line, '=')
		if i < 0 {
			continue
		}
		out[strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
	}
	return out
}
