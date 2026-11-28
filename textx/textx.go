package textx

import (
	"strings"
	"unicode/utf8"
)

// SplitLines 把文本切成行（split lines）：CRLF 先归一为 LF，再按 '\n' 切分，
// 并去掉**恰好一个**尾换行。空串（或只有一个尾换行）→ 按行语义返回。
//
// 例："a\r\nb\r\n" → ["a","b"]；"\n" → [""]；"" → nil。
func SplitLines(text string) []string {
	text = NormalizeNewlines(text)
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// CountLines 统计逻辑行数（count lines）：统计 '\n' 个数；末字节非 '\n' 且 len > 0
// 则 +1。空数据 → 0。
//
// 例："a\nb\n" → 2；"a\nb" → 2；"\n" → 1；"\n\n" → 2；"" → 0。
func CountLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	s := string(data)
	nl := strings.Count(s, "\n")
	if strings.HasSuffix(s, "\n") {
		return nl
	}
	return nl + 1
}

// NormalizeNewlines 把 CRLF 归一为 LF（normalize newlines）；单独的 '\r' 保持原样。
func NormalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// HasUTF16BOM 报告数据是否以 UTF-16 LE / BE BOM 开头（UTF-16 BOM detection）。
func HasUTF16BOM(data []byte) bool {
	return len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF))
}

// IsBinary 判定数据是否为二进制（binary detection）：前 8192 字节含 NUL 即二进制；
// UTF-16 BOM 开头的数据视为文本（其内容本就含 NUL 字节）。
func IsBinary(data []byte) bool {
	if HasUTF16BOM(data) {
		return false
	}
	n := len(data)
	if n > 8192 {
		n = 8192
	}
	for _, b := range data[:n] {
		if b == 0 {
			return true
		}
	}
	return false
}

// EstimateTokens 粗估 token 数（estimate tokens）：rune 数除以 2。
func EstimateTokens(s string) int {
	return utf8.RuneCountInString(s) / 2
}
