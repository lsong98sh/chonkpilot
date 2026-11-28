package jsonschemax_test

import (
	"reflect"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/jsonschemax"
)

func TestNormalizeObject(t *testing.T) {
	cases := []struct {
		name    string
		in      map[string]any
		want    map[string]any
		wantErr string
	}{
		{
			"nil 返回空 object",
			nil,
			map[string]any{"type": "object"},
			"",
		},
		{
			"空对象补 type",
			map[string]any{},
			map[string]any{"type": "object"},
			"",
		},
		{
			"已是 object 原样",
			map[string]any{"type": "object", "properties": map[string]any{}},
			map[string]any{"type": "object", "properties": map[string]any{}},
			"",
		},
		{
			"缺 type 补齐并保留字段",
			map[string]any{"properties": map[string]any{"a": "b"}},
			map[string]any{"type": "object", "properties": map[string]any{"a": "b"}},
			"",
		},
		{
			"type 为空串按缺失处理",
			map[string]any{"type": ""},
			map[string]any{"type": "object"},
			"",
		},
		{
			"type 非字符串按缺失处理",
			map[string]any{"type": 123},
			map[string]any{"type": "object"},
			"",
		},
		{
			"非 object 报错",
			map[string]any{"type": "string"},
			nil,
			`input schema must have type "object", got "string"`,
		},
		{
			"数组 type 报错",
			map[string]any{"type": "array"},
			nil,
			`input schema must have type "object", got "array"`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := jsonschemax.NormalizeObject(c.in)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("NormalizeObject(%#v) err = %v, want %q", c.in, err, c.wantErr)
				}
				if got != nil {
					t.Fatalf("NormalizeObject(%#v) 报错时应返回 nil，got %#v", c.in, got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("NormalizeObject(%#v) = (%#v, %v), want (%#v, nil)", c.in, got, err, c.want)
			}
		})
	}
}

func TestNormalizeObjectDoesNotMutateInput(t *testing.T) {
	in := map[string]any{"properties": map[string]any{}}
	if _, err := jsonschemax.NormalizeObject(in); err != nil {
		t.Fatalf("NormalizeObject 意外报错：%v", err)
	}
	if _, ok := in["type"]; ok {
		t.Fatalf("NormalizeObject 修改了入参：%#v", in)
	}
}
