package glob_test

import (
	"os"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/glob"
)

func TestMatch(t *testing.T) {
	// 非 `**` 分支走 filepath.Match：分隔符语义随平台（Windows 为 '\\'），
	// 故「不跨分隔符」的断言一律用 os.PathSeparator 拼样例。
	sep := string(os.PathSeparator)
	cases := []struct {
		name    string
		pattern string
		want    bool
		comment string
	}{
		{"x.log", "*.log", true, "filepath.Match 基本通配"},
		{"x.txt", "*.log", false, "扩展名不符"},
		{"a1.txt", "a[0-9].txt", true, "字符类"},
		{"ab.txt", "a[0-9].txt", false, "字符类不命中"},
		{"a" + sep + "b.log", "*.log", false, "无 ** 时 * 不跨系统分隔符"},
		{"a" + sep + "x.log", "a" + sep + "*.log", true, "锚定单 * 匹配同级"},
		{"a" + sep + "b" + sep + "x.log", "a" + sep + "*.log", false, "单 * 不跨系统分隔符（多级）"},
		{"aab", "a?b", true, "? 单字符"},
		{"a" + sep + "b", "a?b", false, "? 不跨系统分隔符"},
		{"a/b/c.go", "a/**/*.go", true, "** 跨目录"},
		{"a/c.go", "a/**/*.go", false, "** 之后仍要求字面 '/'（本实现不折叠零层）"},
		{"a/b/c/d.go", "a/**/*.go", true, "** 跨多层"},
		{"a/x/y.go", "a/**/y.go", true, "中间 **"},
		{"a/y.go", "a/**/y.go", false, "中间 ** 至少吃一层"},
		{"a/b/c.go", "**/*.go", true, "前导 **"},
		{"c.go", "**/*.go", false, "前导 '**/' 需至少一个分隔符"},
		{"x/y/z", "**", true, "整条 ** 匹配任意"},
		{"", "", true, "空模式匹配空名"},
	}
	for _, tc := range cases {
		if got := glob.Match(tc.name, tc.pattern); got != tc.want {
			t.Errorf("Match(%q, %q) = %v，期望 %v（%s）",
				tc.name, tc.pattern, got, tc.want, tc.comment)
		}
	}
}

func TestMatchAny(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		want     bool
	}{
		{"x.log", []string{"*.go", "*.log"}, true},
		{"x.md", []string{"*.go", "*.log"}, false},
		{"x.md", nil, false},
		{"x.md", []string{"", ""}, false},
		{"a/b/c.go", []string{"nothing", "a/**/*.go"}, true},
	}
	for _, tc := range cases {
		if got := glob.MatchAny(tc.name, tc.patterns); got != tc.want {
			t.Errorf("MatchAny(%q, %v) = %v，期望 %v", tc.name, tc.patterns, got, tc.want)
		}
	}
}

func TestMatchCSV(t *testing.T) {
	cases := []struct {
		name     string
		patterns string
		want     bool
		comment  string
	}{
		{"x.log", "*.go, *.log", true, "逗号分隔"},
		{"x.log", "*.go|*.log", true, "竖线分隔"},
		{"x.md", "*.go, *.log", false, "均不命中"},
		{"x.md", "", true, "空串 = 全放行"},
		{"x.md", "   ", false, "全空白 = 无有效模式（与原实现一致）"},
		{"x.md", ",,", false, "全空项 = 不命中"},
		{"a/b/c.txt", "*.go, a/**/*.txt", true, "** 多模式"},
		{"b.txt", "*.go, a/**/*.txt", false, "多模式不误伤根层"},
	}
	for _, tc := range cases {
		if got := glob.MatchCSV(tc.name, tc.patterns); got != tc.want {
			t.Errorf("MatchCSV(%q, %q) = %v，期望 %v（%s）",
				tc.name, tc.patterns, got, tc.want, tc.comment)
		}
	}
}
