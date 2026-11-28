// Command utilguard 扫描 ChonkPilot 同级仓，拦截「又重新自造一套 utility」的写法。
//
// 规则：
//  1. 函数名黑名单：命中即提示改用 chonkpilot-util 的对应函数；
//     已委托 util 的薄封装（函数体内出现 util 调用）自动放行。
//  2. 特征实现：RuneCountInString/2、IndexByte(...,0)、FieldsFunc 分号列表等。
//  3. 依赖方向：chonkpilot-util 自身只允许标准库依赖（唯一例外见 utilAllowedDeps）。
//
// 用法（在 chonkpilot-util 仓根执行）：
//
//	go run ./cmd/utilguard                 # 只报「新增」违规（对照 baseline）
//	go run ./cmd/utilguard -all            # 报全部违规
//	go run ./cmd/utilguard -write-baseline # 重写 baseline（迁移期用）
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// denyFuncs 函数名黑名单：名字 → 应改用的 util 函数。
var denyFuncs = map[string]string{
	"firstNonEmpty":    "strx.FirstNonEmpty",
	"splitRules":       "strlist.Split",
	"splitList":        "strlist.SplitDedup",
	"splitComma":       "strlist.TrimDropEmpty(strings.Split(...))",
	"parseHiddenDirs":  "strlist.SplitDedup",
	"sanitizeInstance": "pathx.SanitizeInstance",
	"sanitizePluginID": "strx.SafeSeg",
	"sanitizeIDSeg":    "strx.SafeSeg",
	"sanitizeFilename": "namex.Sanitize",
	"truncRunes":       "strx.TruncRunes",
	"truncateEventMsg": "strx.TruncBytes",
	"countLines":       "textx.CountLines",
	"isBinary":         "textx.IsBinary",
	"IsBinaryBytes":    "textx.IsBinary",
	"HasUTF16BOM":      "textx.HasUTF16BOM",
	"samePath":         "pathx.Same",
	"matchSubject":     "mqmatch.Match",
	"matchTokens":      "mqmatch.MatchTokens",
	"normalizeExts":    "extx.Normalize",
	"newExtSet":        "extx.Set",
	"intPtr":           "configkit.IntPtr",
	"normalizeInt":     "configkit.NormalizeInt",
	"normalizeBool":    "configkit.NormalizeBool",
	"saveEntries":      "configkit.SaveEntries",
	"explicitKeys":     "configkit.ExplicitKeysInOrder",
	"atoiSafe":         "convx.IntLoose",
	"isTruthy":         "convx.Truthy",
	"DecodeText":       "encodingx.DecodeAuto",
	"detectEncoding":   "encodingx.Candidates / Confidence / Sample",
	"decodeByName":     "encodingx.Decode",
	"encodeByName":     "encodingx.Encode",
	"normalizeEncoding": "encodingx.Normalize",
	"scoreDecoded":     "encodingx.Candidates（内部打分）",
	"sortCandidates":   "encodingx.Candidates",
	"confidenceOf":     "encodingx.Confidence",
	"sampleOf":         "encodingx.Sample",
	"looksLikeUTF8":    "encodingx.IsUTF8Text",
	"encodeUTF16":      "encodingx.Encode",
	"stripUTF16BOM":    "encodingx.Decode（内部剥 BOM）",
	"utf16OrderOf":     "encodingx.BOMName",
	"hasVisible":       "encodingx.Visible",
	"EncodingName":     "encodingx.DisplayName",
	"encodeFor":        "encodingx.AutoName + Encode",
	"looksLikeChinese": "encodingx.LooksLikeChinese",
}

// utilCallPrefixes 判定「已经是 util 薄封装」的函数体特征。
var utilCallPrefixes = []string{
	"chonkpilot-util/",
	"strx.", "strlist.", "convx.", "pathx.", "namex.", "glob.",
	"ignore.", "textx.", "jsonval.", "configkit.", "mqmatch.",
	"extx.", "safepath.", "redact.", "argv.", "daterange.",
	"keyhash.", "mimex.", "jsonschemax.", "encodingx.",
}

// utilAllowedDeps util 自身允许的唯一第三方依赖（纯 Go 编码表；2026-10-31 用户口径：
// 编码识别 / 转 UTF-8 必须单源进 util，不允许各仓各写一份）。
var utilAllowedDeps = []string{
	"golang.org/x/text",
}

// skipDirs 不扫描的目录（第三方、产物、IDE）。
var skipDirs = map[string]bool{
	".git": true, ".idea": true, ".vscode": true, ".trae": true,
	"node_modules": true, "dist": true, "vendor": true,
	"third_party": true, "testdata": true, ".specx": true,
}

// targets 扫描的同级仓前缀（排除旧仓 / fork；util 自身只做依赖方向检查）。
var skipRepos = map[string]bool{
	"chonkpilot.old":      true,
	"chonkpilot.old2":     true,
	"chonkpilot-webview2": true,
}

type finding struct {
	Repo    string `json:"repo"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

func (f finding) key() string {
	return f.Repo + "|" + f.File + "|" + f.Rule
}

func main() {
	root := flag.String("root", "", "扫描根目录（默认 = 当前目录的上一级）")
	baselinePath := flag.String("baseline", "utilguard-baseline.txt", "baseline 文件（相对当前目录）")
	writeBaseline := flag.Bool("write-baseline", false, "把当前全部违规写入 baseline")
	all := flag.Bool("all", false, "忽略 baseline，报告全部违规")
	maxPrint := flag.Int("max", 200, "最多打印条数")
	flag.Parse()

	cwd, err := os.Getwd()
	if err != nil {
		fail("getwd: %v", err)
	}
	if *root == "" {
		*root = filepath.Dir(cwd)
	}
	findings, err := scanAll(*root)
	if err != nil {
		fail("scan: %v", err)
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].key() < findings[j].key() })

	if *writeBaseline {
		if err := writeBaselineFile(*baselinePath, findings); err != nil {
			fail("write baseline: %v", err)
		}
		fmt.Printf("baseline 已写入 %s（%d 条）\n", *baselinePath, len(findings))
		return
	}

	known := map[string]bool{}
	if !*all {
		known = readBaseline(*baselinePath)
	}
	var fresh []finding
	for _, f := range findings {
		if !known[f.key()] {
			fresh = append(fresh, f)
		}
	}
	printFindings(fresh, *maxPrint)
	if len(fresh) > 0 {
		fmt.Printf("\n共 %d 条新增违规（baseline 内 %d 条已豁免）。\n", len(fresh), len(findings)-len(fresh))
		os.Exit(1)
	}
	fmt.Printf("utilguard: 通过（baseline 豁免 %d 条，无新增）\n", len(findings))
}

// scanAll 扫描 root 下所有 chonkpilot* 同级仓 + util 自身依赖方向。
func scanAll(root string) ([]finding, error) {
	items, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []finding
	for _, it := range items {
		if !it.IsDir() {
			continue
		}
		name := it.Name()
		if !strings.HasPrefix(name, "chonkpilot") || skipRepos[name] {
			continue
		}
		repoDir := filepath.Join(root, name)
		if name == "chonkpilot-util" {
			out = append(out, checkUtilDeps(repoDir)...)
			continue
		}
		fs, err := scanRepo(name, repoDir)
		if err != nil {
			return nil, err
		}
		out = append(out, fs...)
	}
	return out, nil
}

// scanRepo 扫描单个仓的全部 .go（跳过测试与生成文件）。
func scanRepo(repo, dir string) ([]finding, error) {
	var out []finding
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, "_gen.go") {
			return nil
		}
		fs, err := scanFile(repo, dir, p)
		if err != nil {
			return nil // 单文件解析失败不阻断全仓扫描
		}
		out = append(out, fs...)
		return nil
	})
	return out, err
}

// scanFile 解析单文件，应用函数名黑名单与特征实现规则。
func scanFile(repo, repoDir, path string) ([]finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	rel, _ := filepath.Rel(repoDir, path)
	rel = filepath.ToSlash(rel)
	var out []finding
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		body := render(fset, fd.Body)
		if utilDelegated(body) || allowComment(fd) {
			continue
		}
		line := fset.Position(fd.Pos()).Line
		if want, bad := denyFuncs[fd.Name.Name]; bad {
			out = append(out, finding{repo, rel, line, "func:" + fd.Name.Name, "请改用 " + want})
			continue
		}
		if r, msg, hit := patternRule(body); hit {
			out = append(out, finding{repo, rel, line, r, msg})
		}
	}
	return out, nil
}

// patternRule 识别典型「自造工具」实现片段。
func patternRule(body string) (rule, msg string, hit bool) {
	switch {
	case strings.Contains(body, "RuneCountInString") && strings.Contains(body, "/ 2"):
		return "pattern:token-estimate", "请改用 textx.EstimateTokens", true
	case strings.Contains(body, "IndexByte(") && strings.Contains(body, ", 0)"):
		return "pattern:binary-check", "请改用 textx.IsBinary", true
	case strings.Contains(body, "FieldsFunc") && strings.Contains(body, "';'"):
		return "pattern:list-split", "请改用 strlist.Split", true
	case strings.Contains(body, "EqualFold") && strings.Contains(body, "filepath.Clean"):
		return "pattern:path-equal", "请改用 pathx.Same", true
	}
	return "", "", false
}

// utilDelegated 函数体是否已调用 util（薄封装放行）。
func utilDelegated(body string) bool {
	for _, p := range utilCallPrefixes {
		if strings.Contains(body, p) {
			return true
		}
	}
	return false
}

// allowComment 函数注释中出现 utilguard:allow 时放行（需写明理由）。
func allowComment(fd *ast.FuncDecl) bool {
	if fd.Doc == nil {
		return false
	}
	return strings.Contains(fd.Doc.Text(), "utilguard:allow")
}

// checkUtilDeps 校验 util 自身只依赖标准库（utilAllowedDeps 例外）。
func checkUtilDeps(dir string) []finding {
	var out []finding
	if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "require ") && !allowedDep(line) {
				out = append(out, finding{"chonkpilot-util", "go.mod", 0, "deps:require", "util 只允许标准库依赖（" + line + "）"})
			}
		}
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if perr != nil {
			return nil
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			first := path
			if i := strings.IndexByte(first, '/'); i >= 0 {
				first = first[:i]
			}
			if strings.Contains(first, ".") && !strings.HasPrefix(path, "github.com/lsong98sh/chonkpilot-util") && !allowedDep(path) {
				rel, _ := filepath.Rel(dir, p)
				out = append(out, finding{"chonkpilot-util", filepath.ToSlash(rel), fset.Position(imp.Pos()).Line, "deps:import", "util 只允许标准库依赖：" + path})
			}
		}
		return nil
	})
	return out
}

// allowedDep 是否为 utilAllowedDeps 中的白名单依赖（前缀匹配）。
func allowedDep(line string) bool {
	for _, dep := range utilAllowedDeps {
		if strings.Contains(line, dep) {
			return true
		}
	}
	return false
}

// render 打印 AST 节点为源码文本。
func render(fset *token.FileSet, n ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, fset, n)
	return b.String()
}

// readBaseline 读取 baseline（key 每行一条）。
func readBaseline(path string) map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			out[line] = true
		}
	}
	return out
}

// writeBaselineFile 写 baseline（排序、去重）。
func writeBaselineFile(path string, findings []finding) error {
	seen := map[string]bool{}
	var lines []string
	for _, f := range findings {
		k := f.key()
		if seen[k] {
			continue
		}
		seen[k] = true
		lines = append(lines, k)
	}
	sort.Strings(lines)
	content := "# utilguard baseline（迁移期豁免；只允许减少，不允许新增）\n" + strings.Join(lines, "\n") + "\n"
	return os.WriteFile(path, []byte(content), 0o644)
}

// printFindings 输出违规清单。
func printFindings(list []finding, max int) {
	for i, f := range list {
		if i >= max {
			fmt.Printf("... 其余 %d 条省略\n", len(list)-max)
			break
		}
		pos := f.File
		if f.Line > 0 {
			pos = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		fmt.Printf("%-22s %-60s %-28s %s\n", f.Repo, pos, f.Rule, f.Message)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}
