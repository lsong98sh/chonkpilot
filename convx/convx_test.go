package convx_test

import (
	"encoding/json"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/convx"
)

func TestToStr(t *testing.T) {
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
		{"布尔", true, "true"},
		{"浮点", 1.5, "1.5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := convx.ToStr(c.in); got != c.want {
				t.Fatalf("ToStr(%#v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestTruthy(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"true", "true", true},
		{"大写 TRUE 带空白", " TRUE ", true},
		{"1", "1", true},
		{"yes", "yes", true},
		{"y", "y", true},
		{"on", "on", true},
		{"false", "false", false},
		{"0", "0", false},
		{"空串", "", false},
		{"未知词", "maybe", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := convx.Truthy(c.in); got != c.want {
				t.Fatalf("Truthy(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func TestIntLoose(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"纯数字", "42", 42},
		{"前导负号加后缀", "-12abc", -12},
		{"前导正号", "+7", 7},
		{"带空白", " 42 ", 42},
		{"小数取整数前缀", "12.9", 12},
		{"无数字", "abc", 0},
		{"仅符号", "-", 0},
		{"空串", "", 0},
		{"溢出返回 0", "999999999999999999999", 0},
		{"零负号", "-0", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := convx.IntLoose(c.in); got != c.want {
				t.Fatalf("IntLoose(%q) = %d, want %d", c.in, got, c.want)
			}
		})
	}
}

func TestIntStrict(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
		ok   bool
	}{
		{"纯数字", "42", 42, true},
		{"负数", "-5", -5, true},
		{"带空白", " 42 ", 42, true},
		{"带后缀", "12abc", 0, false},
		{"小数", "1.5", 0, false},
		{"空串", "", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := convx.IntStrict(c.in)
			if got != c.want || ok != c.ok {
				t.Fatalf("IntStrict(%q) = (%d, %v), want (%d, %v)", c.in, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestClamp(t *testing.T) {
	cases := []struct {
		name      string
		v, lo, hi int
		want      int
	}{
		{"区间内", 5, 1, 10, 5},
		{"低于下界", 0, 1, 10, 1},
		{"高于上界", 11, 1, 10, 10},
		{"等于下界", 1, 1, 10, 1},
		{"等于上界", 10, 1, 10, 10},
		{"lo 大于 hi 取 lo", 5, 10, 1, 10},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := convx.Clamp(c.v, c.lo, c.hi); got != c.want {
				t.Fatalf("Clamp(%d, %d, %d) = %d, want %d", c.v, c.lo, c.hi, got, c.want)
			}
		})
	}
}
