package ignore

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lsong98sh/chonkpilot-util/strlist"
)

// 本文件是 gitignore(5) 语义的 **I/O 外壳**（读盘 / 逐级 .gitignore 叠加 / 目录遍历 / 规则缓存），
// 纯解析与匹配内核见 ignore.go。
//
// 规则来源与优先级（低 → 高，最后一条匹配的规则决定，「!」= 取消忽略）：
//
//	内置强制排除（BuiltinRules，不可被任何 '!' 反选）
//	→ 默认排除（DefaultRules，可被 '!' 反选）
//	→ 全局 ignore（GlobalRules，仅 XDG 默认位置）
//	→ .git/info/exclude（ExcludeRules）
//	→ 各级 .gitignore（目录越深优先级越高，同目录内行序在后覆盖在前）
//	→ 用户输入（Options.UserRules，最高优先级，等价 git 命令行 --exclude）
//
// 目录被忽略 = 不下降（父目录命中忽略规则即 SkipDir，其子级 '!' 规则无法救回），
// 与 git 一致；文件命中即跳过（在扩展名判定之前）。
//
// 已知与 git 的差异：
//   - 不查 git 索引：已跟踪文件照样受忽略规则约束；
//   - 不解析 core.excludesFile（仅 XDG 默认位置）；
//   - 不要求 workdir 是 git 仓库（勾选即生效）。
//
// 用法（实例化 API）：先 `m := ignore.New(root, opts)` 创建一次，再反复调用
// `m.Ignored(rel)` / `m.WalkDir(fn)`；同一实例内逐级 .gitignore 只解析一次（O(paths)）。

// Options 是遍历排除配置（不含 root；root 由 New 传入）。
type Options struct {
	// StackGitignore 是否叠加 gitignore 体系规则（全局 ignore / .git/info/exclude / 各级 .gitignore）。
	// false = 仅「内置强制排除 + 默认排除 + 用户输入」。
	StackGitignore bool
	// UserRules 用户输入的规则（设置页「排除的目录和文件」，每项一条 gitignore 规则；最高优先级）。
	UserRules []string
}

// Keys 是一次「配置 → 排除规则」读取所用的显式键名（由调用方给出）。
//
//	Enabled        == "true" → enabled
//	SkipDirs                 → UserRules（逗号/分号/换行分隔，保序不去重，空串 = 无规则）
//	StackGitignore == "true" → StackGitignore（false → 不读任何 ignore 文件）
//
// 空键名 = 该项按缺省（enabled=false / 无规则 / 不叠加）。
type Keys struct {
	Enabled        string
	SkipDirs       string
	StackGitignore string
}

// ConfigOptions 由「配置读取器」构造遍历排除配置：
//
//	get 返回 (值, 是否命中)；workdir 为规则根（仅用于空值校验，实际根由 New 传入）。
//	workdir 为空（配置错误）→ 返回 err（opts / enabled 仍按已读到的配置填充）。
func ConfigOptions(keys Keys, get func(key string) (string, bool), workdir string) (*Options, bool, error) {
	enabled := false
	if keys.Enabled != "" {
		if v, ok := get(keys.Enabled); ok {
			enabled = v == "true"
		}
	}
	opts := &Options{}
	if keys.SkipDirs != "" {
		if v, ok := get(keys.SkipDirs); ok {
			opts.UserRules = strlist.Split(v)
		}
	}
	if keys.StackGitignore != "" {
		if v, ok := get(keys.StackGitignore); ok {
			opts.StackGitignore = v == "true"
		}
	}
	if strings.TrimSpace(workdir) == "" {
		return opts, enabled, errors.New("ignore: empty workdir")
	}
	return opts, enabled, nil
}

// Matcher 是一个规则根上的排除求值实例（并发安全）。
//
// 创建一次后复用：逐级 .gitignore 惰性解析并按目录缓存，因此批量判定为 O(paths)。
type Matcher struct {
	root  string
	stack bool

	mu     sync.Mutex
	forced []Rule
	base   []Rule
	user   []Rule
	own    map[string][]Rule // 各目录 .gitignore 规则（惰性加载）
	loaded map[string]bool   // own 已加载标记（含空规则 → 不重复读盘）
}

// New 在 root 上创建排除求值实例（root 为空 → 仍可用，只是不读 .gitignore）。
func New(root string, opts Options) *Matcher {
	if strings.TrimSpace(root) != "" {
		root = filepath.Clean(root)
	}
	m := &Matcher{
		root:   root,
		stack:  opts.StackGitignore,
		forced: BuiltinRules(),
		base:   DefaultRules(),
		user:   Parse(strings.Join(opts.UserRules, "\n"), ""),
		own:    map[string][]Rule{},
		loaded: map[string]bool{},
	}
	if opts.StackGitignore {
		m.base = append(m.base, GlobalRules()...)
		if root != "" {
			m.base = append(m.base, ExcludeRules(root)...)
		}
	}
	return m
}

// Root 返回规则根（Clean 后；空 = 未指定）。
func (m *Matcher) Root() string { return m.root }

// WalkDir 深度优先遍历实例根目录：跳过被忽略的目录（不下降）与文件，其余交给 fn。
// 根自身恒不被忽略（始终以 rel="" 调用 fn）。
func (m *Matcher) WalkDir(fn fs.WalkDirFunc) error {
	if m == nil {
		return nil
	}
	root := m.root
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fn(p, d, err)
		}
		rel := relOf(root, p)
		if rel != "" && m.decide(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir // 目录被忽略 = 不下降
			}
			return nil
		}
		return fn(p, d, err)
	})
}

// WalkDir 在 root 上创建一次性实例并遍历（便捷入口；批量判定请复用 Matcher）。
func WalkDir(root string, opts Options, fn fs.WalkDirFunc) error {
	return New(root, opts).WalkDir(fn)
}

// Ignored 判定 rel（相对实例根，'/' 分隔）是否被排除：
// = 该路径自身命中，或任一祖先目录按「目录剪枝」命中。根自身恒不排除。
// 与 WalkDir 严格同源（共用 decide）。
func (m *Matcher) Ignored(rel string) bool {
	if m == nil {
		return false
	}
	rel = NormalizeRel(rel)
	if rel == "" || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	if strings.TrimSpace(m.root) == "" {
		return false
	}
	isDir := false
	if fi, err := os.Stat(filepath.Join(m.root, filepath.FromSlash(rel))); err == nil {
		isDir = fi.IsDir()
	}
	for _, anc := range AncestorDirs(rel) {
		if m.decide(anc, true) {
			return true // 祖先目录被剪枝
		}
	}
	return m.decide(rel, isDir)
}

// decide 判定 rel 是否被忽略：从最高优先级来源反向扫描，首个匹配者决定。
func (m *Matcher) decide(rel string, isDir bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if MatchesAny(m.forced, rel, isDir) {
		return true // 强制排除：不可被 '!' 反选
	}
	if hit, ok := LastMatch(m.user, rel, isDir); ok {
		return hit
	}
	for dir := dirOf(rel); ; dir = dirOf(dir) {
		m.loadOwn(dir)
		if hit, ok := LastMatch(m.own[dir], rel, isDir); ok {
			return hit
		}
		if dir == "" {
			break
		}
	}
	hit, _ := LastMatch(m.base, rel, isDir)
	return hit
}

// loadOwn 惰性读取目录 dirRel 的 .gitignore（stack 关闭 / 已加载 → 跳过）。调用方须持锁。
func (m *Matcher) loadOwn(dirRel string) {
	if !m.stack || m.loaded[dirRel] {
		return
	}
	m.loaded[dirRel] = true
	dir := m.root
	if dirRel != "" {
		dir = filepath.Join(m.root, filepath.FromSlash(dirRel))
	}
	if r := FileRules(filepath.Join(dir, gitignoreName), dirRel); len(r) > 0 {
		m.own[dirRel] = r
	}
}

// FileRules 读取 path 并按 gitignore 语法解析（base 语义同 Parse）。
// 文件不存在/不可读 → nil（静默，不中断索引）。
func FileRules(path, base string) []Rule {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return Parse(string(b), base)
}

// GlobalRules 全局 ignore 规则：$XDG_CONFIG_HOME/git/ignore 或 ~/.config/git/ignore（缺失 → nil）。
// 刻意不解析 ~/.gitconfig 的 core.excludesFile（已知差异，见包注释）。
func GlobalRules() []Rule {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil
		}
		dir = filepath.Join(home, ".config")
	}
	return FileRules(filepath.Join(dir, "git", "ignore"), "")
}

// ExcludeRules <root>/.git/info/exclude 规则（缺失 → nil）。
func ExcludeRules(root string) []Rule {
	return FileRules(filepath.Join(root, ".git", "info", "exclude"), "")
}

// ─── 内部 ────────────────────────────────────────────────

const gitignoreName = ".gitignore"

// relOf root → p 的相对路径（'/' 分隔；root 自身 → ""）。
func relOf(root, p string) string {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return ""
	}
	r = filepath.ToSlash(r)
	if r == "." {
		return ""
	}
	return r
}

// dirOf rel 的父目录（'/' 分隔；顶层 → ""）。
func dirOf(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return ""
}
