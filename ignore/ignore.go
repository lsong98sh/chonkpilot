package ignore

import (
	"path"
	"regexp"
	"strings"
)

// Rule 是一条已编译的 gitignore 规则（immutable rule）：字段不导出，
// 只能经 Parse / BuiltinRules / DefaultRules 构造，避免外部拼出非法规则。
type Rule struct {
	negate  bool           // '!' 取反（negation：取消忽略）
	dirOnly bool           // 尾 '/'：仅匹配目录（directory-only）
	base    string         // 规则来源目录（相对 root，'/' 分隔，"" = root）
	re      *regexp.Regexp // 相对 base 的匹配式（anchored regexp）
}

// Parse 解析一段 gitignore 文本为有序规则列表（parse / gitignore syntax）：
// 空行、注释与无效行丢弃，其余保序返回。
//
// base = 规则来源目录相对 root 的 '/' 路径（"" = root）；含 '/' 的规则相对 base 锚定。
func Parse(content, base string) []Rule {
	var out []Rule
	for _, line := range strings.Split(content, "\n") {
		if r, ok := parseLine(line, base); ok {
			out = append(out, r)
		}
	}
	return out
}

// BuiltinRules 返回内置强制排除规则（builtin / forced rules）：VCS 元数据目录与
// ChonkPilot 自身索引目录。恒先生效，且不可被 '!' 反选（not negatable）。
func BuiltinRules() []Rule {
	return parsePatterns([]string{".git/", ".svn/", ".hg/", ".chonkpilot/"})
}

// DefaultRules 返回默认排除规则（default rules）：依赖目录与构建产物目录。
// 可被调用方的 '!' 规则反选（negatable）。
func DefaultRules() []Rule {
	return parsePatterns([]string{
		"node_modules/", "__pycache__/", ".venv/", "venv/", ".trae/",
		"dist/", "build/", ".next/", ".nuxt/", "out/", "target/", "vendor/",
	})
}

// Match 判定 rel 是否被忽略（match / evaluate）：forced 命中即忽略（不可被 '!' 反选）；
// 否则 ordered 按「低 → 高」有序求值，最后一条匹配的规则决定（last match wins）。
//
// rel 为相对 root 的 '/' 分隔路径；isDir 表示该路径是否为目录。
func Match(forced, ordered []Rule, rel string, isDir bool) bool {
	if matchesAny(forced, rel, isDir) {
		return true
	}
	m, _ := lastMatch(ordered, rel, isDir)
	return m
}

// MatchesAny 判定 rules 中是否有任一规则命中 rel（any-match，不做 '!' 语义）：
// 供调用方实现「强制排除」与逐级规则分组求值。English keyword: any rule matches.
func MatchesAny(rules []Rule, rel string, isDir bool) bool {
	return matchesAny(rules, rel, isDir)
}

// LastMatch 按「最后一条匹配的规则决定」求值（last match wins）：返回 (是否忽略, 是否命中)；
// 未命中时 ignored 为 false。供需要区分「未命中」与「命中且取反」的调用方复用。
// English keyword: last matching rule wins, with hit flag.
func LastMatch(rules []Rule, rel string, isDir bool) (ignored, matched bool) {
	return lastMatch(rules, rel, isDir)
}

// Match 判定单条规则是否匹配 rel（match）：rel 为相对 root 的 '/' 分隔路径，
// isDir 表示其是否为目录；尾 '/' 规则只匹配目录。
func (r Rule) Match(rel string, isDir bool) bool {
	if r.dirOnly && !isDir {
		return false
	}
	sub := rel
	if r.base != "" {
		if !strings.HasPrefix(rel, r.base+"/") {
			return false // 规则不适用于其来源目录本身及外部路径
		}
		sub = rel[len(r.base)+1:]
	}
	return r.re.MatchString(sub)
}

// Negate 返回该规则是否为取反规则（'!'，negation）：命中取反规则表示「取消忽略」。
// English keyword: negation rule.
func (r Rule) Negate() bool { return r.negate }

// NormalizeRel 归一「相对 root」路径（normalize / relative path）：'\' → '/'，
// 去首 '/' 与 './'，折叠 '.' 段与多余分隔；"."（= root 自身）归一为 ""。
func NormalizeRel(rel string) string {
	rel = strings.TrimSpace(rel)
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = path.Clean(strings.TrimPrefix(rel, "/"))
	if rel == "." {
		return ""
	}
	return rel
}

// AncestorDirs 返回 rel 的全部祖先目录（ancestor dirs / prune，自浅至深，'/' 分隔；
// 根 "" 不含）。例："a/b/c.go" → ["a", "a/b"]；"a" → nil。
//
// 供调用方实现「父目录被忽略 = 不下降」的剪枝语义。
func AncestorDirs(rel string) []string {
	var out []string
	for i := 0; i < len(rel); i++ {
		if rel[i] == '/' {
			out = append(out, rel[:i])
		}
	}
	return out
}

// ─── 内部 ────────────────────────────────────────────────

func parsePatterns(patterns []string) []Rule {
	out := make([]Rule, 0, len(patterns))
	for _, p := range patterns {
		if r, ok := parseLine(p, ""); ok {
			out = append(out, r)
		}
	}
	return out
}

// parseLine 解析单行 gitignore 规则（parse one line）；非规则行（空行 / 注释 / 无效）→ ok=false。
func parseLine(raw, base string) (Rule, bool) {
	line := trimTrailingSpace(strings.TrimSuffix(raw, "\r"))
	if line == "" {
		return Rule{}, false
	}
	if strings.HasPrefix(line, `\#`) {
		line = line[1:] // 转义 '#' = 字面 '#'
	} else if strings.HasPrefix(line, "#") {
		return Rule{}, false // 注释（comment）
	}
	negate := false
	if strings.HasPrefix(line, `\!`) {
		line = line[1:] // 转义 '!' = 字面 '!'
	} else if strings.HasPrefix(line, "!") {
		negate = true
		line = line[1:]
	}
	dirOnly := false
	if strings.HasSuffix(line, "/") {
		dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return Rule{}, false
	}
	anchored := false
	if strings.HasPrefix(line, "/") {
		line = strings.TrimPrefix(line, "/")
		anchored = true
	}
	if line == "" {
		return Rule{}, false
	}
	if strings.Contains(line, "/") {
		anchored = true // 含 '/'（非仅尾斜杠）= 相对 base 锚定
	}
	return Rule{negate: negate, dirOnly: dirOnly, base: base, re: compile(line, anchored)}, true
}

// trimTrailingSpace 去掉行尾未被 '\' 转义的空白（' ' / '\t'）；`\ ` 保留为字面空格。
func trimTrailingSpace(s string) string {
	i := len(s)
	for i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
		bs := 0
		for j := i - 2; j >= 0 && s[j] == '\\'; j-- {
			bs++
		}
		if bs%2 == 1 {
			break // 被转义 → 字面空白
		}
		i--
	}
	return s[:i]
}

// compile 把（去锚点 / 去目录标记后的）pattern 编译为相对 base 的匹配式。
// anchored=false → 可匹配任意层级（前缀 (?:[^/]+/)*）。
func compile(pattern string, anchored bool) *regexp.Regexp {
	parts := strings.Split(pattern, "/")
	var b strings.Builder
	b.WriteString(`\A`)
	if !anchored {
		b.WriteString(`(?:[^/]+/)*`)
	}
	for i, p := range parts {
		if i > 0 && parts[i-1] != "**" {
			b.WriteString("/")
		}
		if p == "**" {
			if len(parts) == 1 || i == len(parts)-1 {
				b.WriteString(`.*`) // 尾随 '**'（或整条 '**'）：匹配其下全部
			} else {
				b.WriteString(`(?:[^/]+/)*`) // 前导 / 中间 '**'：匹配零或多个目录层
			}
			continue
		}
		b.WriteString(globSegment(p))
	}
	b.WriteString(`\z`)
	return regexp.MustCompile(b.String())
}

// globSegment 把单个路径段（不含 '/'）的 glob 转为正则片段：
// '*' / '?' 不跨 '/'；'[...]' 字符类（'!' / '^' 取反）；'\x' 转义为字面 x。
func globSegment(seg string) string {
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; c {
		case '\\':
			if i+1 < len(seg) {
				b.WriteString(regexp.QuoteMeta(string(seg[i+1])))
				i++
			} else {
				b.WriteString(`\\`)
			}
		case '*':
			b.WriteString(`[^/]*`)
		case '?':
			b.WriteString(`[^/]`)
		case '[':
			j := i + 1
			if j < len(seg) && (seg[j] == '!' || seg[j] == '^') {
				j++
			}
			if j < len(seg) && seg[j] == ']' {
				j++
			}
			for j < len(seg) && seg[j] != ']' {
				j++
			}
			if j >= len(seg) { // 未闭合 → 字面 '['
				b.WriteString(`\[`)
				break
			}
			cls := seg[i+1 : j]
			if strings.HasPrefix(cls, "!") {
				cls = "^" + cls[1:]
			}
			cls = strings.ReplaceAll(cls, `\`, `\\`)
			b.WriteString("[")
			b.WriteString(cls)
			b.WriteString("]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// matchesAny forced 规则中任一命中即忽略（不可反选）。
func matchesAny(rules []Rule, rel string, isDir bool) bool {
	for i := range rules {
		if rules[i].Match(rel, isDir) {
			return true
		}
	}
	return false
}

// lastMatch 从后往前取首个命中规则（= 有序列表中最后一条匹配）：
// 命中负向规则 → 忽略；命中 '!' 规则 → 不忽略；无命中 → (false, false)。
func lastMatch(rules []Rule, rel string, isDir bool) (ignored, matched bool) {
	for i := len(rules) - 1; i >= 0; i-- {
		if rules[i].Match(rel, isDir) {
			return !rules[i].negate, true
		}
	}
	return false, false
}
