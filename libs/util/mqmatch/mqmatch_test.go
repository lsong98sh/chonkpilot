package mqmatch_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/mqmatch"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"a", []string{"a"}},
		{"a.b.c", []string{"a", "b", "c"}},
		{"a..c", []string{"a", "", "c"}},
	}
	for _, tc := range cases {
		got := mqmatch.Split(tc.in)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("Split(%q) = %v，期望 %v", tc.in, got, tc.want)
		}
	}
}

func TestMatchTokens(t *testing.T) {
	cases := []struct {
		pattern []string
		subject []string
		want    bool
		comment string
	}{
		{nil, nil, true, "空对空命中"},
		{nil, []string{"a"}, false, "空模式不命中非空主题"},
		{[]string{"a"}, []string{"a"}, true, "字面相等"},
		{[]string{"a"}, []string{"b"}, false, "字面不等"},
		{[]string{"*"}, []string{"a"}, true, "单段 *"},
		{[]string{"*"}, []string{"a", "b"}, false, "* 不吞多段"},
		{[]string{"a", "*"}, []string{"a"}, false, "* 必须恰有一段"},
		{[]string{"a", "*", "c"}, []string{"a", "b", "c"}, true, "中间 *"},
		{[]string{"a", ">"}, []string{"a"}, true, "> 可吃零段"},
		{[]string{"a", ">"}, []string{"a", "b", "c"}, true, "> 吃剩余多段"},
		{[]string{">"}, []string{"a", "b"}, true, "裸 > 全命中"},
		{[]string{"a", "b"}, []string{"a", "b"}, true, "多段字面相等"},
		{[]string{"a", "b"}, []string{"a"}, false, "模式更长未命中"},
	}
	for _, tc := range cases {
		if got := mqmatch.MatchTokens(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("MatchTokens(%v, %v) = %v，期望 %v（%s）",
				tc.pattern, tc.subject, got, tc.want, tc.comment)
		}
	}
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, subject string
		want             bool
		comment          string
	}{
		{"a.b.c", "a.b.c", true, "完全相等"},
		{"a.*.c", "a.b.c", true, "* 单段"},
		{"a.*", "a.b.c", false, "* 不吞多段"},
		{"a.>", "a.b.c", true, "> 剩余"},
		{"a.>", "a", true, "> 零段"},
		{">", "", true, "裸 > 命中空主题"},
		{"a", "a.b", false, "模式更短且无 >"},
	}
	for _, tc := range cases {
		if got := mqmatch.Match(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("Match(%q, %q) = %v，期望 %v（%s）",
				tc.pattern, tc.subject, got, tc.want, tc.comment)
		}
	}
}
