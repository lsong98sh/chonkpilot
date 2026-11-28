package ignore_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/ignore"
)

// ─── 辅助 ────────────────────────────────────────────────

// parseOne 解析单行规则并要求恰好得到 1 条。
func parseOne(t *testing.T, line string) ignore.Rule {
	t.Helper()
	rules := ignore.Parse(line, "")
	if len(rules) != 1 {
		t.Fatalf("Parse(%q) 应得 1 条规则，实际 %d", line, len(rules))
	}
	return rules[0]
}

// matchLine 解析单行规则并判定是否命中 rel。
func matchLine(t *testing.T, line, rel string, isDir bool) bool {
	t.Helper()
	return parseOne(t, line).Match(rel, isDir)
}

// ─── 规则语法（gitignore(5) 用例族）────────────────────────

func TestParseSkipsCommentsAndBlanks(t *testing.T) {
	for _, content := range []string{"", "\n\n", "   \n", "# 注释\n  \n", "\t\n", "\r\n"} {
		if got := ignore.Parse(content, ""); len(got) != 0 {
			t.Errorf("Parse(%q) 应无规则，实际 %d 条", content, len(got))
		}
	}
}

func TestParseEscapes(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		rel     string
		want    bool
		comment string
	}{
		{"转义井号为字面", `\#notcomment`, "#notcomment", true, `'\#' 应匹配字面 '#'`},
		{"转义叹号为字面", `\!notnegate`, "!notnegate", true, `'\!' 应匹配字面 '!'`},
		{"行尾空格忽略", "foo   ", "foo", true, "行尾未转义空格应被忽略"},
		{"行尾空格不参与匹配", "foo   ", "foo ", false, "空格已忽略 → 不含空格"},
		{"转义空格保留", `foo\ `, "foo ", true, `'\ ' 保留为字面空格`},
	}
	for _, tc := range cases {
		if got := matchLine(t, tc.line, tc.rel, false); got != tc.want {
			t.Errorf("[%s] Match(%q) = %v，期望 %v（%s）", tc.name, tc.rel, got, tc.want, tc.comment)
		}
	}
}

// TestNegationRule 覆盖 '!' 反选（negation）：Parse 保留规则，Match 结果为「不忽略」。
func TestNegationRule(t *testing.T) {
	r := parseOne(t, "!keep.log")
	if !r.Match("keep.log", false) {
		t.Fatal("'!keep.log' 规则本身应匹配 keep.log")
	}
	if ignore.Match(nil, []ignore.Rule{r}, "keep.log", false) {
		t.Error("命中 '!' 规则应判定为不忽略")
	}
}

func TestGlobStarNotCrossSlash(t *testing.T) {
	cases := []struct {
		line, rel string
		isDir     bool
		want      bool
		comment   string
	}{
		{"*.log", "x.log", false, true, "非锚定规则匹配根层同名"},
		{"*.log", "a/b.log", false, true, "非锚定规则匹配任意层级"},
		{"a/*.log", "a/x.log", false, true, "锚定规则匹配一级"},
		{"a/*.log", "a/b/x.log", false, false, "'*' 不得跨 '/'（多级）"},
		{"a*b", "a/b", false, false, "'*' 不得跨 '/'"},
		{"a?b", "axb", false, true, "'?' 匹配单个字符"},
		{"a?b", "a/b", false, false, "'?' 不得跨 '/'"},
	}
	for _, tc := range cases {
		if got := matchLine(t, tc.line, tc.rel, tc.isDir); got != tc.want {
			t.Errorf("Match(%q, %q) = %v，期望 %v（%s）", tc.line, tc.rel, got, tc.want, tc.comment)
		}
	}
}

func TestDoubleStarPositions(t *testing.T) {
	cases := []struct {
		line, rel string
		isDir     bool
		want      bool
	}{
		{"**/foo", "foo", false, true},
		{"**/foo", "a/foo", false, true},
		{"**/foo", "a/b/foo", false, true},
		{"**/foo", "bar/foo2", false, false},
		{"foo/**", "foo/a", false, true},
		{"foo/**", "foo/a/b", false, true},
		{"foo/**", "foo", true, false},
		{"a/**/b", "a/b", false, true},
		{"a/**/b", "a/x/b", false, true},
		{"a/**/b", "a/x/y/b", false, true},
		{"a/**/b", "a/b/c", false, false},
	}
	for _, tc := range cases {
		if got := matchLine(t, tc.line, tc.rel, tc.isDir); got != tc.want {
			t.Errorf("'%s' 匹配 %q = %v，期望 %v", tc.line, tc.rel, got, tc.want)
		}
	}
}

func TestCharClass(t *testing.T) {
	cases := []struct {
		line, rel string
		want      bool
	}{
		{"foo[0-9].txt", "foo1.txt", true},
		{"foo[0-9].txt", "fooa.txt", false},
		{"[!a]bc", "xbc", true},
		{"[!a]bc", "abc", false},
		{"[a", "[a", true}, // 未闭合 '[' 按字面匹配
	}
	for _, tc := range cases {
		if got := matchLine(t, tc.line, tc.rel, false); got != tc.want {
			t.Errorf("'%s' 匹配 %q = %v，期望 %v", tc.line, tc.rel, got, tc.want)
		}
	}
}

func TestDirOnly(t *testing.T) {
	cases := []struct {
		line, rel string
		isDir     bool
		want      bool
		comment   string
	}{
		{"build/", "build", true, true, "尾 '/' 匹配根层目录"},
		{"build/", "a/build", true, true, "尾 '/' 匹配任意层级目录"},
		{"build/", "build", false, false, "尾 '/' 不匹配同名文件"},
		{"build", "build", false, true, "无尾 '/' 同时匹配文件与目录"},
	}
	for _, tc := range cases {
		if got := matchLine(t, tc.line, tc.rel, tc.isDir); got != tc.want {
			t.Errorf("Match(%q, %q, dir=%v) = %v，期望 %v（%s）",
				tc.line, tc.rel, tc.isDir, got, tc.want, tc.comment)
		}
	}
}

func TestAnchoredVsNonAnchored(t *testing.T) {
	cases := []struct {
		line, rel string
		want      bool
		comment   string
	}{
		{"/top.txt", "top.txt", true, "前导 '/' 匹配根层"},
		{"/top.txt", "a/top.txt", false, "前导 '/' 不匹配深层"},
		{"a/b", "a/b", true, "含 '/' 相对根锚定"},
		{"a/b", "x/a/b", false, "不含前导 '/' 但含 '/' 仍锚定"},
		{"b", "b", true, "无 '/' 匹配根层"},
		{"b", "a/b", true, "无 '/' 匹配任意层级"},
	}
	for _, tc := range cases {
		if got := matchLine(t, tc.line, tc.rel, false); got != tc.want {
			t.Errorf("'%s' 匹配 %q = %v，期望 %v（%s）", tc.line, tc.rel, got, tc.want, tc.comment)
		}
	}
}

// TestRuleBase 覆盖 base 语义：规则只作用于其来源目录之下。
func TestRuleBase(t *testing.T) {
	rules := ignore.Parse("*.log", "sub")
	if len(rules) != 1 {
		t.Fatalf("应得 1 条规则，实际 %d", len(rules))
	}
	if !rules[0].Match("sub/x.log", false) {
		t.Error("base=sub 的规则应匹配 sub/x.log")
	}
	if rules[0].Match("x.log", false) {
		t.Error("base=sub 的规则不应匹配 root 层文件")
	}
	if rules[0].Match("sub", true) {
		t.Error("base=sub 的规则不应匹配来源目录自身")
	}
}

func TestOrderedLastMatchWins(t *testing.T) {
	cases := []struct {
		name    string
		content string
		rel     string
		want    bool
	}{
		{"忽略后反选", "*.log\n!important.log\n", "x.log", true},
		{"反选生效", "*.log\n!important.log\n", "important.log", false},
		{"顺序颠倒仍忽略", "!important.log\n*.log\n", "important.log", true},
	}
	for _, tc := range cases {
		rules := ignore.Parse(tc.content, "")
		if got := ignore.Match(nil, rules, tc.rel, false); got != tc.want {
			t.Errorf("[%s] Match(%q) = %v，期望 %v", tc.name, tc.rel, got, tc.want)
		}
	}
}

func TestBuiltinForcedNotNegatable(t *testing.T) {
	neg := ignore.Parse("!.git/\n!.chonkpilot/\n!.svn/\n", "")
	for _, rel := range []string{".git", ".chonkpilot", "a/.svn"} {
		if !ignore.Match(ignore.BuiltinRules(), neg, rel, true) {
			t.Errorf("内置强制排除 %s 不可被 '!' 反选", rel)
		}
	}
	// 默认排除（可反选）
	def := ignore.DefaultRules()
	all := append(append([]ignore.Rule{}, def...), ignore.Parse("!dist/\n", "")...)
	if ignore.Match(nil, all, "dist", true) {
		t.Error("默认排除 dist 应可被用户 '!' 反选")
	}
	if !ignore.Match(nil, def, "dist", true) {
		t.Error("默认排除 dist 应默认生效")
	}
}

// TestBuiltinAndDefaultCoverage 校验常量规则表覆盖的条目（只读表，逐条断言）。
func TestBuiltinAndDefaultCoverage(t *testing.T) {
	builtin := []struct {
		rel  string
		want bool
	}{
		{".git", true},
		{".svn", true},
		{".hg", true},
		{".chonkpilot", true},
		{"src", false},
	}
	for _, tc := range builtin {
		if got := ignore.Match(ignore.BuiltinRules(), nil, tc.rel, true); got != tc.want {
			t.Errorf("BuiltinRules 对 %q = %v，期望 %v", tc.rel, got, tc.want)
		}
	}
	def := []struct {
		rel  string
		want bool
	}{
		{"node_modules", true},
		{"__pycache__", true},
		{".venv", true},
		{"venv", true},
		{".trae", true},
		{"dist", true},
		{"build", true},
		{".next", true},
		{".nuxt", true},
		{"out", true},
		{"target", true},
		{"vendor", true},
		{"src", false},
	}
	for _, tc := range def {
		if got := ignore.Match(nil, ignore.DefaultRules(), tc.rel, true); got != tc.want {
			t.Errorf("DefaultRules 对 %q = %v，期望 %v", tc.rel, got, tc.want)
		}
	}
}

// ─── 父目录剪枝（prune）────────────────────────────────────

// TestParentPruning 覆盖「目录被忽略 = 不下降」：祖先目录命中 → 后代整体排除，
// 子级 '!' 规则无法救回。
func TestParentPruning(t *testing.T) {
	rules := ignore.Parse("sub/\n!sub/x.go\n", "")
	pruned := func(rel string, isDir bool) bool {
		for _, anc := range ignore.AncestorDirs(rel) {
			if ignore.Match(nil, rules, anc, true) {
				return true
			}
		}
		return ignore.Match(nil, rules, rel, isDir)
	}
	cases := []struct {
		rel   string
		isDir bool
		want  bool
		why   string
	}{
		{"sub", true, true, "目录自身被尾斜杠规则命中"},
		{"sub/x.go", false, true, "祖先 sub/ 剪枝，子级 '!' 不可救回"},
		{"sub/deep/y.go", false, true, "多级祖先剪枝"},
		{"other.go", false, false, "无祖先命中且自身无命中"},
	}
	for _, tc := range cases {
		if got := pruned(tc.rel, tc.isDir); got != tc.want {
			t.Errorf("pruned(%q) = %v，期望 %v（%s）", tc.rel, got, tc.want, tc.why)
		}
	}
}

func TestAncestorDirs(t *testing.T) {
	cases := []struct {
		rel  string
		want []string
	}{
		{"a/b/c.go", []string{"a", "a/b"}},
		{"a", nil},
		{"", nil},
		{".git/config", []string{".git"}},
	}
	for _, tc := range cases {
		got := ignore.AncestorDirs(tc.rel)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("AncestorDirs(%q) = %v，期望 %v", tc.rel, got, tc.want)
		}
	}
}

func TestNormalizeRel(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{".", ""},
		{"  a/b  ", "a/b"},
		{`a\b\c.go`, "a/b/c.go"},
		{"/a/b", "a/b"},
		{"./a/./b", "a/b"},
		{"a//b", "a/b"},
		{"../x", "../x"}, // 上跳路径原样保留（越界由调用方判定）
	}
	for _, tc := range cases {
		if got := ignore.NormalizeRel(tc.in); got != tc.want {
			t.Errorf("NormalizeRel(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}
