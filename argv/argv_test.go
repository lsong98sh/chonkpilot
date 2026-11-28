package argv_test

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-util/argv"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		name, in string
		want     []string
	}{
		{"empty", "", nil},
		{"spaces only", "   \t ", nil},
		{"plain", "plugin.exe --port 8080", []string{"plugin.exe", "--port", "8080"}},
		{"double quotes", `run "a b" c`, []string{"run", "a b", "c"}},
		{"tab separated", "a\tb", []string{"a", "b"}},
		{"quotes stripped inline", `"a"b`, []string{"ab"}},
		{"single quote not grouping", `a'b c'`, []string{"a'b", "c'"}},
		{"lead trailing spaces", `  x  y  `, []string{"x", "y"}},
		{"escaped path", `"C:\Program Files\x.exe" -v`, []string{`C:\Program Files\x.exe`, "-v"}},
	}
	for _, c := range cases {
		got, err := argv.Split(c.in)
		if err != nil {
			t.Errorf("%s: Split(%q) unexpected error: %v", c.name, c.in, err)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: Split(%q) = %v, want %v", c.name, c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: Split(%q)[%d] = %q, want %q", c.name, c.in, i, got[i], c.want[i])
			}
		}
	}
}

func TestSplitUnbalanced(t *testing.T) {
	for _, in := range []string{`"a`, `a "b`, `"`} {
		got, err := argv.Split(in)
		if err == nil {
			t.Errorf("Split(%q) = %v, want error", in, got)
			continue
		}
		if err.Error() != argv.ErrUnbalancedQuote {
			t.Errorf("Split(%q) error = %q, want %q", in, err.Error(), argv.ErrUnbalancedQuote)
		}
	}
}
