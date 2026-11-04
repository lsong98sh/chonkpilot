package mgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestMirror 构造一个把 wd 映射到 <root>/<basename>.log 的分流器。
func newTestMirror(t *testing.T, root string) (*logMirror, *os.File, string) {
	t.Helper()
	globalPath := filepath.Join(root, "plugin.log")
	global, err := os.OpenFile(globalPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open global log: %v", err)
	}
	m := newLogMirror(global, func(wd string) string {
		return filepath.Join(root, "projects", filepath.Base(wd)+".log")
	})
	return m, global, globalPath
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// 两个 workdir 交错写 → 各自镜像只含本 wd 行；全局保留全部（PLUGIN-LOG-1 ④）。
func TestLogMirrorSplitsByWorkDir(t *testing.T) {
	root := t.TempDir()
	m, global, globalPath := newTestMirror(t, root)
	defer global.Close()
	wdA := filepath.Join(t.TempDir(), "projA")
	wdB := filepath.Join(t.TempDir(), "projB")

	_, _ = m.Write([]byte("boot global line\n"))
	_, _ = m.Write([]byte("index start wd=" + wdA + "\n"))
	_, _ = m.Write([]byte("index start wd=" + wdB + "\n"))
	_, _ = m.Write([]byte("index done wd=" + wdA + "\n"))
	if err := m.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	globalText := readFile(t, globalPath)
	for _, want := range []string{"boot global line", "wd=" + wdA, "wd=" + wdB} {
		if !strings.Contains(globalText, want) {
			t.Fatalf("全局日志缺行 %q：\n%s", want, globalText)
		}
	}
	a := readFile(t, filepath.Join(root, "projects", "projA.log"))
	if strings.Count(a, "\n") != 2 || !strings.Contains(a, "index start wd="+wdA) || !strings.Contains(a, "index done wd="+wdA) {
		t.Fatalf("projA 镜像应只有本 wd 的两行，实际：\n%s", a)
	}
	if strings.Contains(a, wdB) {
		t.Fatalf("projA 镜像混入 projB 行：\n%s", a)
	}
	b := readFile(t, filepath.Join(root, "projects", "projB.log"))
	if strings.Count(b, "\n") != 1 || strings.Contains(b, wdA) {
		t.Fatalf("projB 镜像应只有本 wd 的一行，实际：\n%s", b)
	}
}

// 无 wd 行只进全局，不丢（PLUGIN-LOG-1 ④）。
func TestLogMirrorNoWDOnlyGlobal(t *testing.T) {
	root := t.TempDir()
	m, global, globalPath := newTestMirror(t, root)
	defer global.Close()
	_, _ = m.Write([]byte("plugin ready\n"))
	_, _ = m.Write([]byte("config reloaded\n"))
	_ = m.Close()

	if got := readFile(t, globalPath); got != "plugin ready\nconfig reloaded\n" {
		t.Fatalf("全局日志应逐字保留，实际：%q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "projects")); !os.IsNotExist(err) {
		t.Fatalf("无 wd 行不应创建项目镜像目录（err=%v）", err)
	}
}

// 跨 Write 的半个行也能正确分流；末尾无换行的残行在 Close 时补镜像。
func TestLogMirrorPartialWrites(t *testing.T) {
	root := t.TempDir()
	m, global, _ := newTestMirror(t, root)
	defer global.Close()
	wd := filepath.Join(t.TempDir(), "projX")

	_, _ = m.Write([]byte("first wd="))
	_, _ = m.Write([]byte(wd))
	_, _ = m.Write([]byte(" tail"))
	_, _ = m.Write([]byte("\nlast wd=" + wd))
	_ = m.Close()

	got := readFile(t, filepath.Join(root, "projects", "projX.log"))
	if got != "first wd="+wd+" tail\nlast wd="+wd+"\n" {
		t.Fatalf("跨块行分流错误，实际：%q", got)
	}
}

// 重启（新分流器实例）追加而非覆盖；目录不存在时自动创建（PLUGIN-LOG-1 ④）。
func TestLogMirrorRestartAppends(t *testing.T) {
	root := t.TempDir()
	wd := filepath.Join(t.TempDir(), "projR")
	line := "run wd=" + wd + "\n"

	m1, g1, _ := newTestMirror(t, root)
	_, _ = m1.Write([]byte(line))
	_ = m1.Close()
	_ = g1.Close()

	m2, g2, _ := newTestMirror(t, root)
	_, _ = m2.Write([]byte(line))
	_ = m2.Close()
	_ = g2.Close()

	got := readFile(t, filepath.Join(root, "projects", "projR.log"))
	if got != line+line {
		t.Fatalf("重启后应追加，实际：%q", got)
	}
}

// 带空格路径用双引号包裹时可解析。
func TestLogMirrorQuotedWorkDir(t *testing.T) {
	root := t.TempDir()
	m, global, _ := newTestMirror(t, root)
	defer global.Close()
	wd := filepath.Join(t.TempDir(), "My Proj")

	_, _ = m.Write([]byte(`index wd="` + wd + `" done` + "\n"))
	_ = m.Close()

	got := readFile(t, filepath.Join(root, "projects", "My Proj.log"))
	if !strings.Contains(got, "My Proj") {
		t.Fatalf("带引号的 wd 未镜像，实际：%q", got)
	}
}

// 标签解析：`wd=` 优先、兼容 `workdir=`、拒绝单词内出现、中文标点截断。
func TestParseWD(t *testing.T) {
	cases := []struct{ name, line, want string }{
		{"canonical", "index start wd=E:\\proj\\a", `E:\proj\a`},
		{"alias", "codegraph: 打点失败（workdir=E:\\proj\\b，连续 3 次）", `E:\proj\b`},
		{"cjk-paren", "清除索引（instance=x，wd=E:\\proj\\c）", `E:\proj\c`},
		{"quoted", `save wd="E:\My Dir\x" ok`, `E:\My Dir\x`},
		{"slog-escaped", `time=2026-10-31T10:00:00Z level=INFO msg="codegraph: 文档索引（wd=E:\\BizWorks\\proj）→ 跳过"`, `E:\BizWorks\proj`},
		{"slog-quoted", `level=INFO msg="save wd=\"E:\\My Dir\" ok"`, `E:\My Dir`},
		{"not-a-tag", "buildwdx=E:\\x", ""},
		{"flag-style", "--workdir=E:\\x", ""},
		{"empty", "wd= rest", ""},
		{"none", "plugin ready", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseWD(c.line); got != c.want {
				t.Fatalf("parseWD(%q) = %q，期望 %q", c.line, got, c.want)
			}
		})
	}
}

// 非绝对路径的 wd 不镜像（防止日志文本带出的相对路径/垃圾路径落盘）。
func TestLogMirrorSkipsRelativeWD(t *testing.T) {
	root := t.TempDir()
	m, global, globalPath := newTestMirror(t, root)
	defer global.Close()
	_, _ = m.Write([]byte("x wd=relative/proj\n"))
	_ = m.Close()

	if _, err := os.Stat(filepath.Join(root, "projects")); !os.IsNotExist(err) {
		t.Fatalf("相对路径不应触发镜像（err=%v）", err)
	}
	if !strings.Contains(readFile(t, globalPath), "relative/proj") {
		t.Fatal("全局日志应保留该行")
	}
}
