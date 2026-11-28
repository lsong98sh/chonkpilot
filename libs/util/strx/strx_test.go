package strx_test

import (
	"reflect"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/strx"
)

func TestFirstNonEmpty(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"首个非空", []string{"", "", "a", "b"}, "a"},
		{"全空", []string{"", ""}, ""},
		{"无参数", nil, ""},
		{"空白也算非空", []string{" ", ""}, " "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.FirstNonEmpty(c.in...); got != c.want {
				t.Fatalf("FirstNonEmpty(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestTruncRunes(t *testing.T) {
	cases := []struct {
		name string
		s    string
		max  int
		want string
	}{
		{"ASCII 截断", "abcde", 3, "abc"},
		{"多字节截断", "中文abc", 2, "中文"},
		{"无需截断", "abc", 5, "abc"},
		{"max 为 0", "abc", 0, ""},
		{"max 为负", "abc", -1, ""},
		{"空串", "", 3, ""},
		{"恰好等长", "中文", 2, "中文"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.TruncRunes(c.s, c.max); got != c.want {
				t.Fatalf("TruncRunes(%q, %d) = %q, want %q", c.s, c.max, got, c.want)
			}
		})
	}
}

func TestTruncRunesEllipsis(t *testing.T) {
	cases := []struct {
		name string
		s    string
		max  int
		want string
	}{
		{"截断加省略号", "abcdef", 4, "abc…"},
		{"无需截断", "abcd", 4, "abcd"},
		{"max 为 1", "abc", 1, "…"},
		{"max 为 0", "abc", 0, "…"},
		{"空串不补省略号", "", 0, ""},
		{"多字节总长不超 max", "中文中文", 3, "中文…"},
		{"max 为负", "中", -2, "…"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.TruncRunesEllipsis(c.s, c.max); got != c.want {
				t.Fatalf("TruncRunesEllipsis(%q, %d) = %q, want %q", c.s, c.max, got, c.want)
			}
		})
	}
}

func TestTruncBytes(t *testing.T) {
	cases := []struct {
		name string
		s    string
		max  int
		want string
	}{
		{"ASCII 截断", "abc", 2, "ab"},
		{"无需截断", "abc", 10, "abc"},
		{"多字节恰好完整", "中a", 4, "中a"},
		{"回退到 rune 边界", "中中", 4, "中"},
		{"切在多字节内部", "中a", 2, ""},
		{"max 为 0", "abc", 0, ""},
		{"max 为负", "abc", -5, ""},
		{"空串", "", 3, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.TruncBytes(c.s, c.max); got != c.want {
				t.Fatalf("TruncBytes(%q, %d) = %q, want %q", c.s, c.max, got, c.want)
			}
		})
	}
}

func TestSafeSeg(t *testing.T) {
	cases := []struct {
		name     string
		s        string
		fallback string
		want     string
	}{
		{"斜杠替换", "a/b", "fb", "a_b"},
		{"保留合法字符", "a-b_c.d9", "fb", "a-b_c.d9"},
		{"空格替换", "a b", "fb", "a_b"},
		{"空串回落", "", "fb", "fb"},
		{"单点回落", ".", "fb", "fb"},
		{"双点回落", "..", "fb", "fb"},
		{"相对路径净化", "../x", "fb", ".._x"},
		{"多字节替换", "中", "fb", "_"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.SafeSeg(c.s, c.fallback); got != c.want {
				t.Fatalf("SafeSeg(%q, %q) = %q, want %q", c.s, c.fallback, got, c.want)
			}
		})
	}
}

func TestSlug(t *testing.T) {
	cases := []struct {
		name string
		s    string
		want string
	}{
		{"空格与大小写", "Hello World", "hello-world"},
		{"多段合并", "  Hello,  World!!  ", "hello-world"},
		{"已是 slug", "already-slug", "already-slug"},
		{"下划线转横线", "A_B", "a-b"},
		{"数字保留", "v1.2.3", "v1-2-3"},
		{"纯符号回落", "---", "item"},
		{"空串回落", "", "item"},
		{"非 ASCII 回落", "中文", "item"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.Slug(c.s); got != c.want {
				t.Fatalf("Slug(%q) = %q, want %q", c.s, got, c.want)
			}
		})
	}
}

func TestNormalizeEnum(t *testing.T) {
	cases := []struct {
		name    string
		v       string
		allowed []string
		want    string
	}{
		{"精确命中", "json", []string{"json", "yaml"}, "json"},
		{"大小写不敏感", "JSON", []string{"json", "yaml"}, "json"},
		{"去空白后命中", " yaml ", []string{"json", "yaml"}, "yaml"},
		{"混合大小写", "YaMl", []string{"json", "yaml"}, "yaml"},
		{"未命中回落", "xml", []string{"json", "yaml"}, "none"},
		{"空白名单", "json", nil, "none"},
		{"空串命中空元素", "", []string{"", "x"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.NormalizeEnum(c.v, c.allowed, "none"); got != c.want {
				t.Fatalf("NormalizeEnum(%q, %v) = %q, want %q", c.v, c.allowed, got, c.want)
			}
		})
	}
}

func TestScopedKey(t *testing.T) {
	cases := []struct {
		name  string
		scope string
		id    string
		want  string
	}{
		{"空作用域", "", "id", "id"},
		{"非空作用域", "s", "id", "s\x00id"},
		{"两者皆空", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strx.ScopedKey(c.scope, c.id); got != c.want {
				t.Fatalf("ScopedKey(%q, %q) = %q, want %q", c.scope, c.id, got, c.want)
			}
		})
	}
}

func TestTruncRunesReturnsValidPrefix(t *testing.T) {
	got := strx.TruncRunes("中文字符", 3)
	want := []rune("中文字符")[:3]
	if !reflect.DeepEqual([]rune(got), want) {
		t.Fatalf("TruncRunes 结果 rune = %v, want %v", []rune(got), want)
	}
}
