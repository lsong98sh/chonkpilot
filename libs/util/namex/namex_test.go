package namex_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/namex"
)

func TestBase(t *testing.T) {
	cases := []struct{ in, want string }{
		{`C:\x\y.txt`, "y.txt"},
		{"a/b.txt", "b.txt"},
		{"y.txt", "y.txt"},
		{".", ""},
		{"..", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := namex.Base(c.in); got != c.want {
			t.Errorf("Base(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestReplaceIllegal(t *testing.T) {
	cases := []struct{ in, want string }{
		{`a/b\c:d*e?f"g<h>i|j`, "a_b_c_d_e_f_g_h_i_j"},
		{"a\tb", "a_b"},
		{"a b", "a b"},
		{"ok-name_1.txt", "ok-name_1.txt"},
	}
	for _, c := range cases {
		if got := namex.ReplaceIllegal(c.in); got != c.want {
			t.Errorf("ReplaceIllegal(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestEnsureExt(t *testing.T) {
	cases := []struct{ name, ext, want string }{
		{"a", "md", "a.md"},
		{"a.md", "md", "a.md"},
		{"a.MD", ".md", "a.MD"},
		{"a.txt", "md", "a.txt.md"},
		{"", "md", ""},
		{"a.txt", "", "a.txt"},
		{"a.tar.gz", "gz", "a.tar.gz"},
	}
	for _, c := range cases {
		if got := namex.EnsureExt(c.name, c.ext); got != c.want {
			t.Errorf("EnsureExt(%q, %q) = %q, want %q", c.name, c.ext, got, c.want)
		}
	}
}

func TestSafeExt(t *testing.T) {
	allow := map[string]bool{".txt": true, ".md": true}
	cases := []struct {
		name  string
		allow map[string]bool
		want  string
	}{
		{"a.TXT", nil, ".txt"},
		{"a", nil, ".bin"},
		{"a.txt", allow, ".txt"},
		{"a.MD", allow, ".md"},
		{"a.exe", allow, ".bin"},
		{"a", allow, ".bin"},
		{"a.tar.gz", nil, ".gz"},
	}
	for _, c := range cases {
		if got := namex.SafeExt(c.name, c.allow); got != c.want {
			t.Errorf("SafeExt(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSanitize(t *testing.T) {
	longName := strings.Repeat("a", 200) + ".md"
	cases := []struct{ name, in, want string }{
		{"illegal chars", `  a/b:c.txt  `, "a_b_c.txt"},
		{"dot only", ".", ""},
		{"dotdot", "..", ""},
		{"dots trimmed", "...", ""},
		{"empty", "", ""},
		{"reserved upper", "CON", "_CON"},
		{"reserved with ext", "con.txt", "_con.txt"},
		{"reserved com9", "COM9", "_COM9"},
		{"reserved lpt9", "lpt9.log", "_lpt9.log"},
		{"control dropped", "a\x01b.txt", "ab.txt"},
		{"pipe", "a|b.txt", "a_b.txt"},
		{"trailing dot space", "a.txt. ", "a.txt"},
		{"long truncated", longName, strings.Repeat("a", 177) + ".md"},
	}
	for _, c := range cases {
		if got := namex.Sanitize(c.in); got != c.want {
			t.Errorf("%s: Sanitize(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestExtAllowed(t *testing.T) {
	cases := []struct {
		name string
		list []string
		want bool
	}{
		{"a.MD", []string{"md"}, true},
		{"a.md", []string{" .MD ", ""}, true},
		{"a.txt", []string{"jpg", "png"}, false},
		{"a.png", []string{" .png "}, true},
		{"noext", []string{"png"}, false},
		{"whatever", nil, false},
	}
	for _, c := range cases {
		if got := namex.ExtAllowed(c.name, c.list); got != c.want {
			t.Errorf("ExtAllowed(%q, %v) = %v, want %v", c.name, c.list, got, c.want)
		}
	}
}
