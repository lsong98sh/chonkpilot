package pluginsdk

import "testing"

func TestTagWorkDir(t *testing.T) {
	cases := []struct{ name, wd, msg, want string }{
		{"append", `E:\proj\a`, "index start", `index start wd=E:\proj\a`},
		{"empty-wd", "", "plugin ready", "plugin ready"},
		{"blank-wd", "   ", "plugin ready", "plugin ready"},
		{"already-tagged", `E:\proj\a`, "start wd=E:\\proj\\a", "start wd=E:\\proj\\a"},
		{"legacy-alias", `E:\proj\a`, "start workdir=E:\\proj\\a", "start workdir=E:\\proj\\a"},
		{"spaces-quoted", `E:\My Proj`, "save", `save wd="E:\My Proj"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := TagWorkDir(c.wd, c.msg); got != c.want {
				t.Fatalf("TagWorkDir(%q,%q) = %q，期望 %q", c.wd, c.msg, got, c.want)
			}
		})
	}
}
