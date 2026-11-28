package strlist_test

import (
	"reflect"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/strlist"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"混合分隔符", "a,b;c\n d\re", []string{"a", "b", "c", "d", "e"}},
		{"去空白", " a , b ", []string{"a", "b"}},
		{"保留重复", "a,b,a", []string{"a", "b", "a"}},
		{"空串", "", nil},
		{"仅分隔符", " , ; \n ", nil},
		{"连续分隔符", "a,,b", []string{"a", "b"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strlist.Split(c.in); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Split(%q) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestSplitDedup(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"去重保序", "b,a,b,c", []string{"b", "a", "c"}},
		{"去空白后去重", " a , A , a", []string{"a", "A"}},
		{"空串", "", nil},
		{"仅分隔符", ",,", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strlist.SplitDedup(c.in); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("SplitDedup(%q) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestTrimDropEmpty(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"去空白与空项", []string{" a ", "", "b"}, []string{"a", "b"}},
		{"全空返回 nil", []string{"", "   "}, nil},
		{"nil 返回 nil", nil, nil},
		{"保留重复", []string{"a", "a"}, []string{"a", "a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strlist.TrimDropEmpty(c.in); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("TrimDropEmpty(%#v) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestSplitKV(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want map[string]string
	}{
		{
			"基本解析",
			"a=1\nb = 2\n\nnovalue\nc=x=y",
			map[string]string{"a": "1", "b": "2", "c": "x=y"},
		},
		{"空串返回空 map", "", map[string]string{}},
		{"无等号行跳过", "a\nb", map[string]string{}},
		{"空值保留", "a=", map[string]string{"a": ""}},
		{"重复键后者为准", "a=1\na=2", map[string]string{"a": "2"}},
		{"CRLF 换行", "a=1\r\nb=2\r\n", map[string]string{"a": "1", "b": "2"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strlist.SplitKV(c.in); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("SplitKV(%q) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestSplitKVNeverNil(t *testing.T) {
	if got := strlist.SplitKV(""); got == nil {
		t.Fatal("SplitKV(\"\") 返回 nil，期望非 nil map")
	}
}
