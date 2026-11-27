// hot_test.go —— 注册 ≠ hot（S0）：hot 列表的空值语义。
package mgr

import (
	"reflect"
	"testing"
)

func TestHotToolsFor(t *testing.T) {
	cases := []struct {
		name     string
		reported []string
		manifest []string
		want     []string
	}{
		{"上报优先", []string{"a"}, []string{"b"}, []string{"a"}},
		{"上报为空取 manifest", nil, []string{"b"}, []string{"b"}},
		{"都空 = 无 hot（不再回落 *）", nil, nil, nil},
		{"显式空切片也 = 无 hot", []string{}, []string{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hotToolsFor(tc.reported, tc.manifest)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hotToolsFor(%v, %v) = %v, want %v", tc.reported, tc.manifest, got, tc.want)
			}
		})
	}
}