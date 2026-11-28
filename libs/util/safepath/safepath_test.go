package safepath_test

import (
	"os"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/safepath"
)

func TestRefuseUnsafeRoot(t *testing.T) {
	const (
		fsRoot  = "refuse to delete filesystem root"
		homeDir = "refuse to delete user home directory"
		sysDir  = "refuse to delete a system-level directory"
	)
	cases := []struct{ name, in, want string }{
		{"drive root", `C:\`, fsRoot},
		{"other drive root", `E:\`, fsRoot},
		{"users dir", `C:\Users`, sysDir},
		{"users dir lowercase slash", `c:/users`, sysDir},
		{"windows dir", `C:\Windows`, sysDir},
		{"normal dir", `C:\Users\someone\docs`, ""},
		{"temp dir", `E:\TEMP\x`, ""},
		{"relative dir", "a/b", ""},
	}
	for _, c := range cases {
		if got := safepath.RefuseUnsafeRoot(c.in); got != c.want {
			t.Errorf("%s: RefuseUnsafeRoot(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if got := safepath.RefuseUnsafeRoot(home); got != homeDir {
			t.Errorf("RefuseUnsafeRoot(home=%q) = %q, want %q", home, got, homeDir)
		}
	}
}

func TestIsWithin(t *testing.T) {
	cases := []struct {
		child, parent string
		want          bool
	}{
		{`C:\root\a.txt`, `C:\root`, true},
		{`C:\root`, `C:\root`, true},
		{`C:\ROOT\A.TXT`, `c:\root`, true},
		{`C:/root/a.txt`, `C:\root`, true},
		{`C:\root\a\b`, `C:\root`, true},
		{`C:\rootx`, `C:\root`, false},
		{`C:\other\a`, `C:\root`, false},
		{`C:\root\..\a`, `C:\root`, false},
		{`C:\root`, `C:\root\sub`, false},
		{`C:\a`, `C:\`, true},
	}
	for _, c := range cases {
		if got := safepath.IsWithin(c.child, c.parent); got != c.want {
			t.Errorf("IsWithin(%q, %q) = %v, want %v", c.child, c.parent, got, c.want)
		}
	}
}
