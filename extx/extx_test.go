package extx_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/extx"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"补点小写去重排序", []string{"Go", ".TS", "go", " ts "}, []string{".go", ".ts"}},
		{"丢空项", []string{"", "  ", "go"}, []string{".go"}},
		{"全空", nil, []string{}},
		{"已带点", []string{".a", "b"}, []string{".a", ".b"}},
		{"多扩展名", []string{"tsx", "js", "jsx"}, []string{".js", ".jsx", ".tsx"}},
	}
	for _, tc := range cases {
		got := extx.Normalize(tc.in)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("[%s] Normalize(%v) = %v，期望 %v", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestSet(t *testing.T) {
	cases := []struct {
		name  string
		in    []string
		probe map[string]bool
	}{
		{"归一后命中", []string{"GO", ".ts", "  jsx "}, map[string]bool{".go": true, ".ts": true, ".jsx": true, ".js": false, "go": false}},
		{"空项不入集", []string{"", " "}, map[string]bool{"": false, ".": false}},
	}
	for _, tc := range cases {
		got := extx.Set(tc.in)
		for k, want := range tc.probe {
			if got[k] != want {
				t.Errorf("[%s] Set(%v)[%q] = %v，期望 %v", tc.name, tc.in, k, got[k], want)
			}
		}
	}
}
