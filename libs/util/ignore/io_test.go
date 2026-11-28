package ignore_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/ignore"
)

// ─── 辅助 ────────────────────────────────────────────────

func ioWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ioWalked 返回 stack/规则配置下被遍历到的文件（相对 root，'/' 分隔，已排序）。
func ioWalked(t *testing.T, root string, opts ignore.Options) []string {
	t.Helper()
	var out []string
	err := ignore.WalkDir(root, opts, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
	sort.Strings(out)
	return out
}

// ioIsolateGlobal 把全局 ignore 指向空的临时目录（避免开发机 ~/.config/git/ignore 干扰断言）。
func ioIsolateGlobal(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func ioAssertFiles(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("遍历结果不符\n got=%v\nwant=%v", got, want)
	}
}

// ─── 遍历（含逐级 .gitignore / exclude / 全局 ignore / 用户输入）────

// ioBuildTree 造统一测试树（返回值 = root）。
func ioBuildTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	ioWriteFile(t, filepath.Join(root, ".gitignore"), strings.Join([]string{
		"*.log",
		"!keep.log",
		"dist2/",
		"secret.txt",
	}, "\n")+"\n")
	ioWriteFile(t, filepath.Join(root, "a.txt"), "a")
	ioWriteFile(t, filepath.Join(root, "x.log"), "x")
	ioWriteFile(t, filepath.Join(root, "keep.log"), "k")
	ioWriteFile(t, filepath.Join(root, "secret.txt"), "s")
	ioWriteFile(t, filepath.Join(root, "dist2", "y.txt"), "y")
	ioWriteFile(t, filepath.Join(root, "node_modules", "pkg", "i.js"), "n")
	ioWriteFile(t, filepath.Join(root, ".chonkpilot", "codegraph", "meta.json"), "{}")
	ioWriteFile(t, filepath.Join(root, ".git", "config"), "[core]")
	ioWriteFile(t, filepath.Join(root, "sub", ".gitignore"), "*.txt\n!needed.txt\n")
	ioWriteFile(t, filepath.Join(root, "sub", "b.txt"), "b")
	ioWriteFile(t, filepath.Join(root, "sub", "needed.txt"), "n")
	ioWriteFile(t, filepath.Join(root, "sub", "deep", ".gitignore"), "!b.txt\n")
	ioWriteFile(t, filepath.Join(root, "sub", "deep", "b.txt"), "d")
	return root
}

func TestWalkDirStackGitignore(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildTree(t)
	got := ioWalked(t, root, ignore.Options{StackGitignore: true})
	ioAssertFiles(t, got, []string{
		".gitignore", "a.txt", "keep.log",
		"sub/.gitignore", "sub/deep/.gitignore", "sub/deep/b.txt", "sub/needed.txt",
	})
}

func TestWalkDirNoStack(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildTree(t)
	got := ioWalked(t, root, ignore.Options{StackGitignore: false})
	// 不读任何 .gitignore：仅内置强制 + 默认排除生效（根 .gitignore 的 dist2/ 不再生效）
	ioAssertFiles(t, got, []string{
		".gitignore", "a.txt", "dist2/y.txt", "keep.log", "secret.txt",
		"sub/.gitignore", "sub/b.txt", "sub/deep/.gitignore", "sub/deep/b.txt", "sub/needed.txt",
		"x.log",
	})
}

func TestWalkDirParentIgnoredChildNegationUseless(t *testing.T) {
	ioIsolateGlobal(t)
	root := t.TempDir()
	ioWriteFile(t, filepath.Join(root, ".gitignore"), "build/\n")
	ioWriteFile(t, filepath.Join(root, "build", ".gitignore"), "!keep.go\n")
	ioWriteFile(t, filepath.Join(root, "build", "keep.go"), "p")
	ioWriteFile(t, filepath.Join(root, "build", "other.go"), "p")
	ioWriteFile(t, filepath.Join(root, "main.go"), "p")

	got := ioWalked(t, root, ignore.Options{StackGitignore: true})
	// build/ 被忽略 → 不下降 → 其子级 '!' 无法救回
	ioAssertFiles(t, got, []string{".gitignore", "main.go"})
}

func TestWalkDirGitInfoExcludeAndGlobal(t *testing.T) {
	root := t.TempDir()
	ioWriteFile(t, filepath.Join(root, ".git", "info", "exclude"), "excluded-by-info.txt\n")
	ioWriteFile(t, filepath.Join(root, "excluded-by-info.txt"), "e")
	ioWriteFile(t, filepath.Join(root, "keep.txt"), "k")
	ioWriteFile(t, filepath.Join(root, "global.tmp"), "g")

	xdg := t.TempDir()
	ioWriteFile(t, filepath.Join(xdg, "git", "ignore"), "*.tmp\n")
	t.Setenv("XDG_CONFIG_HOME", xdg)

	ioAssertFiles(t, ioWalked(t, root, ignore.Options{StackGitignore: true}), []string{"keep.txt"})
	// 不叠加时不读 exclude / 全局 ignore
	ioAssertFiles(t, ioWalked(t, root, ignore.Options{StackGitignore: false}),
		[]string{"excluded-by-info.txt", "global.tmp", "keep.txt"})
}

func TestWalkDirUserRulesHighestPriority(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildTree(t)
	got := ioWalked(t, root, ignore.Options{
		StackGitignore: true,
		UserRules:      []string{"!x.log", "secret.txt", "sub/"},
	})
	// 用户规则最高优先级：x.log 反选回；sub/ 整目录排除（覆盖更深层 .gitignore）
	ioAssertFiles(t, got, []string{".gitignore", "a.txt", "keep.log", "x.log"})
}

func TestWalkDirUserRuleFileLevel(t *testing.T) {
	ioIsolateGlobal(t)
	root := t.TempDir()
	ioWriteFile(t, filepath.Join(root, "a", "skip.go"), "p")
	ioWriteFile(t, filepath.Join(root, "a", "keep.go"), "p")
	got := ioWalked(t, root, ignore.Options{UserRules: []string{"a/skip.go"}})
	ioAssertFiles(t, got, []string{"a/keep.go"})
}

// ─── Matcher 实例复用（与包级 WalkDir 同源）─────────────────

func TestMatcherInstanceReuse(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildTree(t)
	m := ignore.New(root, ignore.Options{StackGitignore: true})
	if m.Root() != filepath.Clean(root) {
		t.Fatalf("Root()=%q, want %q", m.Root(), filepath.Clean(root))
	}
	// 两次遍历使用同一实例（规则缓存复用），结果必须一致。
	a := matcherFiles(t, m)
	b := matcherFiles(t, m)
	ioAssertFiles(t, a, b)
	// Ignored 与 WalkDir 口径一致。
	if !m.Ignored("x.log") || m.Ignored("keep.log") || !m.Ignored("node_modules/pkg/i.js") {
		t.Fatal("Matcher.Ignored 口径不符")
	}
}

// matcherFiles 用实例 WalkDir 枚举保留文件（相对 root，排序）。
func matcherFiles(t *testing.T, m *ignore.Matcher) []string {
	t.Helper()
	var out []string
	if err := m.WalkDir(func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(m.Root(), p)
		if rerr != nil {
			return rerr
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	}); err != nil {
		t.Fatalf("Matcher.WalkDir: %v", err)
	}
	sort.Strings(out)
	return out
}

// ─── 配置 → 规则助手（ConfigOptions）────────────────────────

// ioMapGet 由 map 造 get（未命中 → ok=false，等价「键不存在」）。
func ioMapGet(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func TestConfigOptions(t *testing.T) {
	root := t.TempDir()
	keys := ignore.Keys{
		Enabled:        "plugins.demo.codegraph.enabled",
		SkipDirs:       "plugins.demo.codegraph.skip-dirs",
		StackGitignore: "plugins.demo.codegraph.stack-gitignore",
	}
	opts, enabled, err := ignore.ConfigOptions(keys, ioMapGet(map[string]string{
		keys.Enabled:        "true",
		keys.SkipDirs:       "dist/, !dist/keep.txt\nlogs;  \n!logs/a,dist/",
		keys.StackGitignore: "true",
	}), root)
	if err != nil {
		t.Fatalf("ConfigOptions: %v", err)
	}
	if !enabled || !opts.StackGitignore {
		t.Fatalf("enabled/stack 不符：enabled=%v stack=%v", enabled, opts.StackGitignore)
	}
	want := []string{"dist/", "!dist/keep.txt", "logs", "!logs/a", "dist/"}
	if strings.Join(opts.UserRules, "|") != strings.Join(want, "|") {
		t.Fatalf("规则拆分应保序不去重：got=%v want=%v", opts.UserRules, want)
	}

	// 缺省键（get 未命中）→ enabled=false、无用户规则、stack=false
	opts2, enabled2, _ := ignore.ConfigOptions(keys, ioMapGet(nil), root)
	if enabled2 || opts2.StackGitignore || len(opts2.UserRules) != 0 {
		t.Fatalf("缺省应关闭：enabled=%v stack=%v rules=%v", enabled2, opts2.StackGitignore, opts2.UserRules)
	}

	// 空键名 = 该配置项不参与（全空 → 缺省）
	opts4, enabled4b, _ := ignore.ConfigOptions(ignore.Keys{}, ioMapGet(map[string]string{
		"some.other.key": "true",
	}), root)
	if enabled4b || opts4.StackGitignore {
		t.Fatalf("空键名应按缺省：enabled=%v stack=%v", enabled4b, opts4.StackGitignore)
	}

	// 空串规则 → 无用户规则（非 nil 也可，长度必须为 0）
	opts3, _, _ := ignore.ConfigOptions(keys, ioMapGet(map[string]string{keys.SkipDirs: "  \n , ; "}), root)
	if len(opts3.UserRules) != 0 {
		t.Fatalf("全空白规则应无规则：%v", opts3.UserRules)
	}

	// 空 workdir → err（配置错误），enabled 仍按配置读出（调用方可降级）
	_, enabled4, err4 := ignore.ConfigOptions(keys, ioMapGet(map[string]string{
		keys.Enabled: "true",
	}), "")
	if err4 == nil || !enabled4 {
		t.Fatalf("空 workdir 应报错且 enabled 仍按配置：err=%v enabled=%v", err4, enabled4)
	}
	// workdir 不存在 → 不报错（逐级 .gitignore 读取静默容忍缺失，判定降级为「不排除」）
	if _, _, err := ignore.ConfigOptions(keys, ioMapGet(nil), filepath.Join(root, "does-not-exist")); err != nil {
		t.Fatalf("workdir 不存在不应报错：%v", err)
	}
}

// ─── 含祖先剪枝的判定（Ignored）────────────────────────────

// ioBuildIgnoredTree 造 Ignored 用例树（返回值 = root）：
//
//	.gitignore: *.gen.go / !special.gen.go / sub/ / anchored/only.txt
//	a.gen.go（忽略）· special.gen.go（'!' 反选）· main.go（保留）
//	anchored/only.txt（锚定忽略）· anchored/other.txt（保留）
//	sub/.gitignore: !x.go · sub/x.go —— sub/ 被剪枝 → 子项不可救回
func ioBuildIgnoredTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	ioWriteFile(t, filepath.Join(root, ".gitignore"), strings.Join([]string{
		"*.gen.go",
		"!special.gen.go",
		"sub/",
		"anchored/only.txt",
	}, "\n")+"\n")
	ioWriteFile(t, filepath.Join(root, "main.go"), "p")
	ioWriteFile(t, filepath.Join(root, "a.gen.go"), "p")
	ioWriteFile(t, filepath.Join(root, "special.gen.go"), "p")
	ioWriteFile(t, filepath.Join(root, "anchored", "only.txt"), "p")
	ioWriteFile(t, filepath.Join(root, "anchored", "other.txt"), "p")
	ioWriteFile(t, filepath.Join(root, "sub", ".gitignore"), "!x.go\n")
	ioWriteFile(t, filepath.Join(root, "sub", "x.go"), "p")
	ioWriteFile(t, filepath.Join(root, "sub", "deep", "y.go"), "p")
	return root
}

func TestIgnoredStackGitignore(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildIgnoredTree(t)
	m := ignore.New(root, ignore.Options{StackGitignore: true})

	for _, tc := range []struct {
		rel  string
		want bool
		why  string
	}{
		{"main.go", false, "无规则命中"},
		{"a.gen.go", true, "非锚定文件规则"},
		{"special.gen.go", false, "同级 '!' 反选正常生效"},
		{"anchored/only.txt", true, "含 '/' 的规则相对根锚定"},
		{"anchored/other.txt", false, "锚定规则不误伤同目录其它文件"},
		{"sub", true, "尾斜杠目录规则（自身）"},
		{"sub/x.go", true, "祖先剪枝：sub/ 被排除，子级 '!' 反选不可救回"},
		{"sub/deep/y.go", true, "祖先剪枝（多级）"},
		{".git/config", true, "内置强制排除（.git/）"},
		{".chonkpilot/x", true, "内置强制排除（.chonkpilot/）"},
		{"", false, "根自身恒不排除"},
		{"sub/", true, "带尾斜杠入参归一后仍判剪枝"},
	} {
		if got := m.Ignored(tc.rel); got != tc.want {
			t.Errorf("Ignored(%q)=%v，期望 %v（%s）", tc.rel, got, tc.want, tc.why)
		}
	}
}

func TestIgnoredNoStackReadsNoIgnoreFiles(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildIgnoredTree(t)
	ioWriteFile(t, filepath.Join(root, "node_modules", "pkg", "i.js"), "n")
	// stack=false：不读任何 ignore 文件（根 .gitignore / 各级 .gitignore 均不生效），
	// 但内置强制排除与默认排除（node_modules/ 等）照旧 —— 与 WalkDir 口径一致。
	m := ignore.New(root, ignore.Options{StackGitignore: false})
	if m.Ignored("a.gen.go") {
		t.Error("stack=false 不应读根 .gitignore（a.gen.go 不该被排除）")
	}
	if m.Ignored("sub/x.go") {
		t.Error("stack=false 不应读各级 .gitignore（sub/x.go 不该被排除）")
	}
	if !m.Ignored("node_modules/pkg/i.js") {
		t.Error("默认排除（node_modules/）在 stack=false 时仍生效")
	}
	if !m.Ignored(".git/objects/ab") {
		t.Error("内置强制排除在 stack=false 时仍生效")
	}
}

func TestIgnoredUserRulesAndBuiltinForced(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildIgnoredTree(t)
	// 用户规则最高优先级：'!' 反选回被 .gitignore 排除的 a.gen.go；同时不可反选内置强制。
	m := ignore.New(root, ignore.Options{StackGitignore: true,
		UserRules: []string{"!a.gen.go", "!.git/", "!.chonkpilot/"}})
	if m.Ignored("a.gen.go") {
		t.Error("用户 '!' 规则应反选回 a.gen.go")
	}
	if !m.Ignored(".git/config") {
		t.Error("内置强制排除 .git/ 不可被用户 '!' 反选")
	}
	if !m.Ignored(".chonkpilot/x") {
		t.Error("内置强制排除 .chonkpilot/ 不可被用户 '!' 反选")
	}
	// 用户规则新增文件级排除
	m2 := ignore.New(root, ignore.Options{UserRules: []string{"anchored/other.txt"}})
	if !m2.Ignored("anchored/other.txt") {
		t.Error("用户文件级规则应生效")
	}
}

// TestIgnoredMatchesWalkDir 交叉验证：磁盘上每个路径，Ignored(p) ⇔ WalkDir 会跳过 p
// （两者共用同一 decide 与祖先剪枝口径）。
func TestIgnoredMatchesWalkDir(t *testing.T) {
	ioIsolateGlobal(t)
	root := ioBuildIgnoredTree(t)
	ioWriteFile(t, filepath.Join(root, "node_modules", "pkg", "i.js"), "n")
	m := ignore.New(root, ignore.Options{StackGitignore: true, UserRules: []string{"!special.gen.go", "anchored/other.txt"}})

	kept := map[string]bool{}
	err := m.WalkDir(func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel != "." {
			kept[rel] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir 枚举: %v", err)
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if got, want := m.Ignored(rel), !kept[rel]; got != want {
			t.Errorf("Ignored(%q)=%v，WalkDir 保留=%v（期望 Ignored=%v）", rel, got, kept[rel], want)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir 枚举: %v", err)
	}
}
