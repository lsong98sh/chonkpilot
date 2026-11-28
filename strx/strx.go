package strx

import (
	"strings"
	"unicode/utf8"
)

// FirstNonEmpty 返回首个非空字符串；全部为空（或未传参）时返回 ""。
// 判定按原值，不做 TrimSpace。English keyword: first non-empty value.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// TruncRunes 按 rune 截断 s，最多保留 max 个 rune；max <= 0 返回 ""。
// English keyword: rune-safe truncate.
func TruncRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

// TruncRunesEllipsis 按 rune 截断并在截断时追加 "…"，总 rune 数不超过 max；
// 无需截断时原样返回；max <= 1 时返回 "…"（空串除外）。
// English keyword: rune-safe truncate with ellipsis.
func TruncRunesEllipsis(s string, max int) string {
	runes := utf8.RuneCountInString(s)
	if runes <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return TruncRunes(s, max-1) + "…"
}

// TruncBytes 按字节截断 s（max <= 0 返回 ""），截断点回退到合法 UTF-8 边界。
// English keyword: byte-safe truncate on UTF-8 boundary.
func TruncBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	b := s[:max]
	for len(b) > 0 && !utf8.ValidString(b) {
		b = b[:len(b)-1]
	}
	return b
}

// SafeSeg 把 s 净化为安全路径片段：保留 A-Za-z0-9-_.，其余字符逐个替换为 "_"；
// 空串、"." 与 ".." 直接返回 fallback。
// English keyword: safe path segment sanitize.
func SafeSeg(s, fallback string) string {
	if s == "" || s == "." || s == ".." {
		return fallback
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// Slug 把 s 归一为 slug：转小写，非 [a-z0-9] 的连续段替换为 "-"，去掉首尾 "-"；
// 结果为空时返回 "item"。English keyword: slug normalize.
func Slug(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pendingDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if pendingDash && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingDash = false
			b.WriteRune(r)
			continue
		}
		pendingDash = true
	}
	if b.Len() == 0 {
		return "item"
	}
	return b.String()
}

// NormalizeEnum 把 v 归一为 allowed 中的标准写法：先 TrimSpace，再大小写不敏感匹配；
// 命中返回 allowed 中的原元素，未命中返回 fallback。
// English keyword: enum normalization, case-insensitive match.
func NormalizeEnum(v string, allowed []string, fallback string) string {
	s := strings.TrimSpace(v)
	for _, a := range allowed {
		if strings.EqualFold(s, a) {
			return a
		}
	}
	return fallback
}

// ScopedKey 拼接作用域键：scope 为空时返回 id，否则返回 scope + "\x00" + id。
// English keyword: scoped key compose.
func ScopedKey(scope, id string) string {
	if scope == "" {
		return id
	}
	return scope + "\x00" + id
}
