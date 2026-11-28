package configkit_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/configkit"
)

func TestIntPtr(t *testing.T) {
	cases := []struct {
		name string
		in   int
	}{
		{"正数", 10},
		{"零", 0},
		{"负数", -3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := configkit.IntPtr(c.in)
			if p == nil || *p != c.in {
				t.Fatalf("IntPtr(%d) = %v, want 指向 %d", c.in, p, c.in)
			}
		})
	}
}

func TestNormalizeInt(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		raw     any
		min     int
		max     int
		want    string
		wantErr string
	}{
		{"区间内", "count", "10", 1, 50, "10", ""},
		{"带空白", "count", " 7 ", 1, 50, "7", ""},
		{"数字类型入参", "count", 7, 1, 50, "7", ""},
		{"json.Number 入参", "count", json.Number("8"), 1, 50, "8", ""},
		{"下界", "count", "1", 1, 50, "1", ""},
		{"上界", "count", "50", 1, 50, "50", ""},
		{
			"低于下界",
			"count", "0", 1, 50, "",
			`config_invalid: count 必须是 1–50 的整数（收到 "0"）`,
		},
		{
			"高于上界",
			"count", "51", 1, 50, "",
			`config_invalid: count 必须是 1–50 的整数（收到 "51"）`,
		},
		{
			"非整数",
			"count", "abc", 1, 50, "",
			`config_invalid: count 必须是 1–50 的整数（收到 "abc"）`,
		},
		{
			"空值",
			"count", nil, 1, 50, "",
			`config_invalid: count 必须是 1–50 的整数（收到 ""）`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := configkit.NormalizeInt(c.key, c.raw, c.min, c.max)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("NormalizeInt(%q, %#v) err = %v, want %q", c.key, c.raw, err, c.wantErr)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("NormalizeInt(%q, %#v) = (%q, %v), want (%q, nil)", c.key, c.raw, got, err, c.want)
			}
		})
	}
}

func TestNormalizeBool(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		raw     any
		want    string
		wantErr string
	}{
		{"true", "flag", "true", "true", ""},
		{"大写 TRUE", "flag", "TRUE", "true", ""},
		{"带空白 false", "flag", " false ", "false", ""},
		{"bool 类型入参", "flag", true, "true", ""},
		{
			"非布尔字面量",
			"flag", "1", "",
			`config_invalid: flag 必须是 "true"/"false"（收到 "1"）`,
		},
		{
			"错误信息保留未 Trim 原值",
			"flag", " yes ", "",
			`config_invalid: flag 必须是 "true"/"false"（收到 " yes "）`,
		},
		{
			"nil",
			"flag", nil, "",
			`config_invalid: flag 必须是 "true"/"false"（收到 ""）`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := configkit.NormalizeBool(c.key, c.raw)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("NormalizeBool(%q, %#v) err = %v, want %q", c.key, c.raw, err, c.wantErr)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("NormalizeBool(%q, %#v) = (%q, %v), want (%q, nil)", c.key, c.raw, got, err, c.want)
			}
		})
	}
}

func TestSaveEntries(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		want    map[string]any
		wantErr string
	}{
		{
			"正常",
			map[string]any{"entries": map[string]any{"a": "1"}},
			map[string]any{"a": "1"},
			"",
		},
		{
			"缺少 entries",
			map[string]any{},
			nil,
			"config_invalid: 缺少 entries",
		},
		{
			"entries 为 null",
			map[string]any{"entries": nil},
			nil,
			"config_invalid: 缺少 entries",
		},
		{
			"entries 非对象",
			map[string]any{"entries": "x"},
			nil,
			"config_invalid: entries 必须是对象（键 → 值）",
		},
		{
			"entries 为空对象",
			map[string]any{"entries": map[string]any{}},
			nil,
			"config_invalid: entries 不能为空",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := configkit.SaveEntries(c.payload)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("SaveEntries(%#v) err = %v, want %q", c.payload, err, c.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("SaveEntries(%#v) = (%#v, %v), want (%#v, nil)", c.payload, got, err, c.want)
			}
		})
	}
}

func TestExplicitKeys(t *testing.T) {
	cases := []struct {
		name  string
		value map[string]string
		want  []string
	}{
		{
			"只取非空值并排序",
			map[string]string{"b": "1", "a": "2", "c": ""},
			[]string{"a", "b"},
		},
		{"全空返回 nil", map[string]string{"a": "", "b": ""}, nil},
		{"nil 返回 nil", nil, nil},
		{"单键", map[string]string{"k": "v"}, []string{"k"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := configkit.ExplicitKeys(c.value); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("ExplicitKeys(%#v) = %#v, want %#v", c.value, got, c.want)
			}
		})
	}
}

func TestExplicitKeysInOrder(t *testing.T) {
	cases := []struct {
		name  string
		value map[string]string
		order []string
		want  []string
	}{
		{"按声明顺序返回存在的键", map[string]string{"b": "1", "a": "2", "c": ""}, []string{"a", "b", "c"}, []string{"a", "b", "c"}},
		{"跳过不存在的键", map[string]string{"c": "1"}, []string{"a", "b", "c"}, []string{"c"}},
		{"空值也算显式落盘", map[string]string{"a": ""}, []string{"a"}, []string{"a"}},
		{"order 为空返回空", map[string]string{"a": "1"}, nil, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := configkit.ExplicitKeysInOrder(c.value, c.order); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("ExplicitKeysInOrder(%#v, %#v) = %#v, want %#v", c.value, c.order, got, c.want)
			}
		})
	}
}

func TestIsKnownKey(t *testing.T) {
	known := []string{"plugins.a.enabled", "plugins.a.count"}
	cases := []struct {
		name string
		k    string
		want bool
	}{
		{"命中", "plugins.a.count", true},
		{"未命中", "plugins.a.exts", false},
		{"空键", "", false},
		{"大小写敏感", "Plugins.A.Count", false},
		{"空清单", "plugins.a.count", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			list := known
			if c.name == "空清单" {
				list = nil
			}
			if got := configkit.IsKnownKey(list, c.k); got != c.want {
				t.Fatalf("IsKnownKey(%v, %q) = %v, want %v", list, c.k, got, c.want)
			}
		})
	}
}
