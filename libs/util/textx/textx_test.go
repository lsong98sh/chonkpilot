package textx_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/textx"
)

func TestSplitLines(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"空串", "", nil},
		{"单行无尾换行", "a", []string{"a"}},
		{"单行有尾换行", "a\n", []string{"a"}},
		{"两行", "a\nb", []string{"a", "b"}},
		{"两行有尾换行", "a\nb\n", []string{"a", "b"}},
		{"CRLF", "a\r\nb\r\n", []string{"a", "b"}},
		{"仅尾换行", "\n", []string{""}},
		{"多尾换行只去一个", "a\n\n", []string{"a", ""}},
		{"保留中间空行", "a\n\nb", []string{"a", "", "b"}},
	}
	for _, tc := range cases {
		got := textx.SplitLines(tc.in)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("[%s] SplitLines(%q) = %v，期望 %v", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestCountLines(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"空", "", 0},
		{"单行无尾换行", "a", 1},
		{"单行有尾换行", "a\n", 1},
		{"两行无尾换行", "a\nb", 2},
		{"两行有尾换行", "a\nb\n", 2},
		{"仅换行", "\n", 1},
		{"两换行", "\n\n", 2},
		{"尾多空行各计一行", "a\nb\n\n", 3},
		{"CRLF 只数 LF", "a\r\nb\r\n", 2},
	}
	for _, tc := range cases {
		if got := textx.CountLines([]byte(tc.in)); got != tc.want {
			t.Errorf("[%s] CountLines(%q) = %d，期望 %d", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestNormalizeNewlines(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"a\r\nb", "a\nb"},
		{"a\r\nb\r\n", "a\nb\n"},
		{"a\nb", "a\nb"},
		{"a\rb", "a\rb"}, // 单独 \r 保持原样
	}
	for _, tc := range cases {
		if got := textx.NormalizeNewlines(tc.in); got != tc.want {
			t.Errorf("NormalizeNewlines(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestHasUTF16BOM(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want bool
	}{
		{"LE", []byte{0xFF, 0xFE, 'a', 0}, true},
		{"BE", []byte{0xFE, 0xFF, 0, 'a'}, true},
		{"短", []byte{0xFF}, false},
		{"空", nil, false},
		{"普通", []byte("abc"), false},
	}
	for _, tc := range cases {
		if got := textx.HasUTF16BOM(tc.in); got != tc.want {
			t.Errorf("[%s] HasUTF16BOM(%v) = %v，期望 %v", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestIsBinary(t *testing.T) {
	big := make([]byte, 9000)
	for i := range big {
		big[i] = 'a'
	}
	big[8000] = 0 // 8192 字节内 → 二进制

	far := make([]byte, 9000)
	for i := range far {
		far[i] = 'a'
	}
	far[8500] = 0 // 超出前 8192 → 仍判文本

	cases := []struct {
		name string
		in   []byte
		want bool
	}{
		{"空", nil, false},
		{"纯文本", []byte("hello\nworld\n"), false},
		{"含 NUL", []byte("he\x00llo"), true},
		{"UTF-16LE BOM 视为文本", []byte{0xFF, 0xFE, 'a', 0, 'b', 0}, false},
		{"UTF-16BE BOM 视为文本", []byte{0xFE, 0xFF, 0, 'a', 0, 'b'}, false},
		{"8192 内 NUL", big, true},
		{"超出 8192 的 NUL 不看", far, false},
	}
	for _, tc := range cases {
		if got := textx.IsBinary(tc.in); got != tc.want {
			t.Errorf("[%s] IsBinary = %v，期望 %v", tc.name, got, tc.want)
		}
	}
}

func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"a", 0},
		{"ab", 1},
		{"abcd", 2},
		{"中文测试", 2}, // rune 计，而非字节
	}
	for _, tc := range cases {
		if got := textx.EstimateTokens(tc.in); got != tc.want {
			t.Errorf("EstimateTokens(%q) = %d，期望 %d", tc.in, got, tc.want)
		}
	}
}
