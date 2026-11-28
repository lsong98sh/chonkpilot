package pathx_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/pathx"
)

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no user home dir")
	}
	cases := []struct{ name, in, want string }{
		{"bare tilde", "~", home},
		{"slash child", "~/data/x.txt", filepath.Join(home, "data/x.txt")},
		{"backslash child", `~\data\x.txt`, filepath.Join(home, `data\x.txt`)},
		{"tilde name not expanded", "~foo", "~foo"},
		{"plain abs", `C:\work\x`, `C:\work\x`},
		{"empty", "", ""},
	}
	for _, c := range cases {
		if got := pathx.ExpandHome(c.in); got != c.want {
			t.Errorf("%s: ExpandHome(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestClean(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "."},
		{"a", "a"},
		{"a/../b", "b"},
		{"./a", "a"},
		{"a/b/..", "a"},
		{"a/..", "."},
	}
	for _, c := range cases {
		if got := pathx.Clean(c.in); got != c.want {
			t.Errorf("Clean(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestResolveDir(t *testing.T) {
	home, herr := os.UserHomeDir()
	cases := []struct {
		name, raw, base, want string
	}{
		{"empty raw", "", `C:\base`, ""},
		{"abs kept", `C:\work\x`, `C:\other`, `C:\work\x`},
		{"relative under base", "data", `C:\base`, `C:\base\data`},
		{"relative empty base", "data", "", "data"},
		{"escape base", "../data", `C:\base\sub`, `C:\base\data`},
	}
	for _, c := range cases {
		if got := pathx.ResolveDir(c.raw, c.base); got != c.want {
			t.Errorf("%s: ResolveDir(%q, %q) = %q, want %q", c.name, c.raw, c.base, got, c.want)
		}
	}
	if herr == nil && home != "" {
		if got, want := pathx.ResolveDir("~/d", ""), filepath.Join(home, "d"); got != want {
			t.Errorf("ResolveDir(~/d) = %q, want %q", got, want)
		}
	}
}

func TestSanitizeInstance(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc-1_2.x", "abc-1_2.x"},
		{"  a b ", "a_b"},
		{"", ""},
		{".", ""},
		{"..", ""},
		{"a/b", "a_b"},
		{"a\tb", "a_b"},
		{"中文", "__"},
	}
	for _, c := range cases {
		if got := pathx.SanitizeInstance(c.in); got != c.want {
			t.Errorf("SanitizeInstance(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTrimTempPrefix(t *testing.T) {
	cases := []struct {
		in, wantRest string
		wantOK       bool
	}{
		{"!/a/b", "a/b", true},
		{`!\a\b`, `a\b`, true},
		{"!/", "", true},
		{"!a", "", false},
		{"/a", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		rest, ok := pathx.TrimTempPrefix(c.in)
		if rest != c.wantRest || ok != c.wantOK {
			t.Errorf("TrimTempPrefix(%q) = (%q, %v), want (%q, %v)", c.in, rest, ok, c.wantRest, c.wantOK)
		}
	}
}

func TestJoinUnderRoot(t *testing.T) {
	cases := []struct {
		root, rel, want string
		wantOK          bool
	}{
		{`C:\root`, "a/b", `C:\root\a\b`, true},
		{`C:\root`, "", `C:\root`, true},
		{`C:\root`, "sub/../x.txt", `C:\root\x.txt`, true},
		{`C:\root`, "../x", "", false},
		{`C:\root`, "a/../../x", "", false},
	}
	for _, c := range cases {
		got, ok := pathx.JoinUnderRoot(c.root, c.rel)
		if got != c.want || ok != c.wantOK {
			t.Errorf("JoinUnderRoot(%q, %q) = (%q, %v), want (%q, %v)", c.root, c.rel, got, ok, c.want, c.wantOK)
		}
	}
}

func TestResolve(t *testing.T) {
	home, herr := os.UserHomeDir()
	cases := []struct {
		name, tempRoot, raw, base string
		wantPath, wantErr         string
	}{
		{"empty raw", `C:\tmp\i`, "", `C:\base`, "", ""},
		{"temp prefix", `C:\tmp\i`, "!/a.txt", "", `C:\tmp\i\a.txt`, ""},
		{"temp prefix escape", `C:\tmp\i`, "!/../x", "", "", pathx.InvalidPathMessage("!/../x")},
		{"temp missing root", "", "!/a.txt", "", "", pathx.ErrNoInstance},
		{"abs", `C:\tmp\i`, `C:\work\..\x.txt`, "", `C:\x.txt`, ""},
		{"rel with base", `C:\tmp\i`, "rel/x.txt", `C:\base`, `C:\base\rel\x.txt`, ""},
		{"rel without base", `C:\tmp\i`, "rel/x.txt", "", "", pathx.InvalidPathMessage("rel/x.txt")},
	}
	for _, c := range cases {
		gotPath, gotErr := pathx.Resolve(c.tempRoot, c.raw, c.base)
		if gotPath != c.wantPath || gotErr != c.wantErr {
			t.Errorf("%s: Resolve(%q, %q, %q) = (%q, %q), want (%q, %q)",
				c.name, c.tempRoot, c.raw, c.base, gotPath, gotErr, c.wantPath, c.wantErr)
		}
	}
	if herr == nil && home != "" {
		got, gerr := pathx.Resolve("", "~/x.txt", "")
		if want := filepath.Join(home, "x.txt"); got != want || gerr != "" {
			t.Errorf("Resolve(~/x.txt) = (%q, %q), want (%q, \"\")", got, gerr, want)
		}
	}
}

func TestInvalidPathMessage(t *testing.T) {
	msg := pathx.InvalidPathMessage("rel/x.txt")
	if len(msg) == 0 {
		t.Fatal("empty message")
	}
	if want := "rel/x.txt"; !contains(msg, want) {
		t.Errorf("message %q does not contain %q", msg, want)
	}
	if want := "路径必须是绝对路径"; !contains(msg, want) {
		t.Errorf("message %q does not start with %q", msg, want)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestWithin(t *testing.T) {
	cases := []struct {
		root, p string
		want    bool
	}{
		{`C:\root`, `C:\root`, true},
		{`C:\root`, `C:\root\a`, true},
		{`C:\root`, `C:\root\a\b.txt`, true},
		{`C:\root`, `C:\rootx`, false},
		{`C:\root`, `C:\other\a`, false},
		{`C:\root`, `C:\root\..\x`, false},
		{`C:\root\sub`, `C:\root`, false},
	}
	for _, c := range cases {
		if got := pathx.Within(c.root, c.p); got != c.want {
			t.Errorf("Within(%q, %q) = %v, want %v", c.root, c.p, got, c.want)
		}
	}
}

func TestSame(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{`C:\A\b.txt`, `c:\a\B.TXT`, true},
		{`a\b\..\c`, `a\c`, true},
		{`C:\a`, `C:\b`, false},
	}
	for _, c := range cases {
		if got := pathx.Same(c.a, c.b); got != c.want {
			t.Errorf("Same(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestToLogical(t *testing.T) {
	cases := []struct {
		name, workdir, p, want string
	}{
		{"empty p", `C:\work`, "", ""},
		{"empty workdir", "", `C:\work\a.txt`, `C:\work\a.txt`},
		{"scheme kept", `C:\work`, "db://x", "db://x"},
		{"already relative", `C:\work`, `a\b.txt`, "a/b.txt"},
		{"inside workdir", `C:\work`, `C:\work\a\b.txt`, "a/b.txt"},
		{"workdir itself", `C:\work`, `C:\work`, ""},
		{"outside workdir", `C:\work`, `C:\other\x.txt`, `C:\other\x.txt`},
	}
	for _, c := range cases {
		if got := pathx.ToLogical(c.workdir, c.p); got != c.want {
			t.Errorf("%s: ToLogical(%q, %q) = %q, want %q", c.name, c.workdir, c.p, got, c.want)
		}
	}
}

func TestFromLogical(t *testing.T) {
	cases := []struct {
		name, workdir, p, want string
	}{
		{"empty p", `C:\work`, "", ""},
		{"scheme kept", `C:\work`, "http://x/y", "http://x/y"},
		{"abs kept", `C:\work`, `C:\other\x.txt`, `C:\other\x.txt`},
		{"relative joined", `C:\work`, "a/b.txt", filepath.Join(`C:\work`, `a\b.txt`)},
		{"empty workdir", "", "a/b.txt", "a/b.txt"},
	}
	for _, c := range cases {
		if got := pathx.FromLogical(c.workdir, c.p); got != c.want {
			t.Errorf("%s: FromLogical(%q, %q) = %q, want %q", c.name, c.workdir, c.p, got, c.want)
		}
	}
}
