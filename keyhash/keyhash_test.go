package keyhash_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/keyhash"
)

func TestSHA1Hex(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "da39a3ee5e6b4b0d3255bfef95601890afd80709"},
		{"abc", "a9993e364706816aba3e25717850c26c9cd0d89d"},
	}
	for _, c := range cases {
		if got := keyhash.SHA1Hex(c.in); got != c.want {
			t.Errorf("SHA1Hex(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSHA1Short(t *testing.T) {
	full := keyhash.SHA1Hex("abc")
	cases := []struct {
		name   string
		in     string
		n, len int
		want   string
	}{
		{"zero", "abc", 0, 0, ""},
		{"negative", "abc", -3, 0, ""},
		{"manifest style", "abc", 8, 16, "a9993e364706816a"},
		{"one byte", "abc", 1, 2, "a9"},
		{"over size clamped", "abc", 25, 40, full},
		{"empty input", "", 4, 8, "da39a3ee"},
	}
	for _, c := range cases {
		got := keyhash.SHA1Short(c.in, c.n)
		if got != c.want {
			t.Errorf("%s: SHA1Short(%q, %d) = %q, want %q", c.name, c.in, c.n, got, c.want)
		}
		if len(got) != c.len {
			t.Errorf("%s: length = %d, want %d", c.name, len(got), c.len)
		}
	}
	if !strings.HasPrefix(full, "a9993e36") {
		t.Errorf("unexpected full hash prefix: %q", full)
	}
}
