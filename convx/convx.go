package convx

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ToStr 把任意值转成字符串：nil → ""，string 原样，json.Number 取字面量，
// []byte 转 string，其它用 fmt.Sprint。
// English keyword: value to string.
func ToStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

// Truthy 宽松判定真值：TrimSpace 后转小写，命中 true/1/yes/y/on 为真，其余为假。
// English keyword: truthy string.
func Truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "y", "on":
		return true
	}
	return false
}

// IntLoose 宽松解析整数：允许前导 +/- 与后续非数字内容（取连续数字前缀），
// 无数字前缀或溢出返回 0。
// English keyword: loose integer parse, leading digits.
func IntLoose(s string) int {
	s = strings.TrimSpace(s)
	i := 0
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start {
		return 0
	}
	n, err := strconv.Atoi(s[start:i])
	if err != nil {
		return 0
	}
	if neg {
		return -n
	}
	return n
}

// IntStrict 严格解析整数：仅接受 TrimSpace 后可被 strconv.Atoi 完整解析的内容。
// English keyword: strict integer parse.
func IntStrict(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return n, true
}

// Clamp 把 v 夹取到 [lo, hi]；lo > hi 时按 lo 处理（返回 lo）。
// English keyword: clamp integer range.
func Clamp(v, lo, hi int) int {
	if lo > hi {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
