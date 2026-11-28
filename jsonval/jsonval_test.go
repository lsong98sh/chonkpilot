package jsonval_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/jsonval"
)

func TestStr(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, ""},
		{"字符串", "abc", "abc"},
		{"json.Number", json.Number("1.50"), "1.50"},
		{"字节切片", []byte("ab"), "ab"},
		{"整数", 42, "42"},
		{"布尔", false, "false"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.Str(c.in); got != c.want {
				t.Fatalf("Str(%#v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestInt(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int
	}{
		{"nil", nil, 0},
		{"int", 7, 7},
		{"int64", int64(8), 8},
		{"float64 截断", 9.9, 9},
		{"json.Number", json.Number("10"), 10},
		{"数字字符串", "11", 11},
		{"数字字符串带空白", " 12 ", 12},
		{"非数字字符串", "x", 0},
		{"小数 json.Number 返回 0", json.Number("1.5"), 0},
		{"bool 不支持", true, 0},
		{"nil 指针", (*int)(nil), 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.Int(c.in); got != c.want {
				t.Fatalf("Int(%#v) = %d, want %d", c.in, got, c.want)
			}
		})
	}
}

func TestBool(t *testing.T) {
	cases := []struct {
		name string
		in   any
		def  bool
		want bool
	}{
		{"bool true", true, false, true},
		{"bool false", false, true, false},
		{"字符串 true", "TRUE", false, true},
		{"字符串 1", " 1 ", false, true},
		{"字符串 yes", "yes", false, true},
		{"字符串 on", "on", false, true},
		{"字符串 false", "false", true, false},
		{"字符串 0", "0", true, false},
		{"字符串 no", "no", true, false},
		{"字符串 off", "off", true, false},
		{"未知字符串取默认", "maybe", true, true},
		{"int 非 0", 3, false, true},
		{"int 0", 0, true, false},
		{"int64 非 0", int64(-1), false, true},
		{"float64 0", 0.0, true, false},
		{"float64 非 0", 2.5, false, true},
		{"json.Number 非 0", json.Number("2"), false, true},
		{"json.Number 0", json.Number("0"), true, false},
		{"nil 取默认", nil, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.Bool(c.in, c.def); got != c.want {
				t.Fatalf("Bool(%#v, %v) = %v, want %v", c.in, c.def, got, c.want)
			}
		})
	}
}

func TestUnwrap(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want any
	}{
		{"无 result 返回整对象", `{"a":1}`, map[string]any{"a": float64(1)}},
		{"单层解包", `{"result":{"a":1}}`, map[string]any{"a": float64(1)}},
		{"两层解包", `{"result":{"result":{"a":1}}}`, map[string]any{"a": float64(1)}},
		{"三层解包", `{"result":{"result":{"result":5}}}`, float64(5)},
		{"最多三层", `{"result":{"result":{"result":{"result":5}}}}`, map[string]any{"result": float64(5)}},
		{"result 为 null 不解包", `{"result":null}`, map[string]any{"result": nil}},
		{"数组原样", `[1,2]`, []any{float64(1), float64(2)}},
		{"非法 JSON 返回 nil", `{`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.Unwrap([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Unwrap(%q) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestUnwrapMap(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want map[string]any
	}{
		{"解包后为对象", `{"result":{"a":1}}`, map[string]any{"a": float64(1)}},
		{"解包后非对象返回 nil", `{"result":5}`, nil},
		{"非法 JSON 返回 nil", `nope`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.UnwrapMap([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("UnwrapMap(%q) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestMergeMissing(t *testing.T) {
	cases := []struct {
		name     string
		args     map[string]any
		defaults map[string]any
		want     map[string]any
	}{
		{
			"args 优先",
			map[string]any{"a": 1},
			map[string]any{"a": 2, "b": 3},
			map[string]any{"a": 1, "b": 3},
		},
		{
			"nil args 全用默认",
			nil,
			map[string]any{"b": 3},
			map[string]any{"b": 3},
		},
		{
			"nil defaults 原样",
			map[string]any{"a": 1},
			nil,
			map[string]any{"a": 1},
		},
		{
			"args 显式 nil 不被覆盖",
			map[string]any{"a": nil},
			map[string]any{"a": 2},
			map[string]any{"a": nil},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.MergeMissing(c.args, c.defaults); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("MergeMissing(%#v, %#v) = %#v, want %#v", c.args, c.defaults, got, c.want)
			}
		})
	}
}

func TestMergeMissingReturnsNewMap(t *testing.T) {
	args := map[string]any{"a": 1}
	got := jsonval.MergeMissing(args, map[string]any{"b": 2})
	got["a"] = 99
	if args["a"] != 1 {
		t.Fatalf("MergeMissing 修改了入参 args：%#v", args)
	}
	if got == nil {
		t.Fatal("MergeMissing 返回 nil，期望非 nil map")
	}
}

func TestClone(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want any
	}{
		{"对象深拷贝", map[string]any{"a": float64(1)}, map[string]any{"a": float64(1)}},
		{"数组", []any{"x", float64(2)}, []any{"x", float64(2)}},
		{"标量", "s", "s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := jsonval.Clone(c.in); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Clone(%#v) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestCloneNotShared(t *testing.T) {
	src := map[string]any{"a": []any{"x"}}
	got, _ := jsonval.Clone(src).(map[string]any)
	got["a"].([]any)[0] = "changed"
	if src["a"].([]any)[0] != "x" {
		t.Fatal("Clone 返回的副本与入参共享底层数据")
	}
}

func TestCloneFailureReturnsOriginal(t *testing.T) {
	ch := make(chan int)
	got, ok := jsonval.Clone(ch).(chan int)
	if !ok || got != ch {
		t.Fatal("Clone 对不可序列化值应返回原值")
	}
}

func TestLookup(t *testing.T) {
	m := map[string]any{
		"a": map[string]any{"b": 1},
		"c": "str",
	}
	cases := []struct {
		name  string
		m     map[string]any
		path  string
		want  any
		found bool
	}{
		{"空路径返回自身", m, "", m, true},
		{"单层", m, "c", "str", true},
		{"两层", m, "a.b", 1, true},
		{"中间层不是对象", m, "c.d", nil, false},
		{"键缺失", m, "a.x", nil, false},
		{"路径过深", m, "a.b.c", nil, false},
		{"nil map 空路径", nil, "", map[string]any(nil), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := jsonval.Lookup(c.m, c.path)
			if ok != c.found || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Lookup(%#v, %q) = (%#v, %v), want (%#v, %v)", c.m, c.path, got, ok, c.want, c.found)
			}
		})
	}
}
