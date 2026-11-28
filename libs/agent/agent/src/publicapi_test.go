package agent

// P4.3 导出面白名单：agent 根包的公开 API 必须与 testdata/public_api.txt 完全一致。
//
// 白名单只覆盖**可调用面**（导出 type/func/method/const/var 名）；导出字段与结构标签
// 不在此文件（字段变更由公开 API 文档与 review 约束）。
//
// 新增/删除公开标识符时：
//
//	UPDATE_PUBLIC_API=1 go test -run TestPublicAPISurface ./...
//
// 然后人工 review testdata/public_api.txt 的 diff，确认是**有意**的 API 变更。
// internal/run 与 runpub 是独立包，不在本白名单内（runpub 的公开面见其包文档）。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const publicAPIGolden = "testdata/public_api.txt"
const publicAPIHeader = "# agent 根包公开 API 白名单（P4.3）；由 UPDATE_PUBLIC_API=1 生成，需人工 review"

// collectPublicAPI 解析当前目录的非测试 Go 文件，返回排序后的公开标识符列表。
func collectPublicAPI(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	var out []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		fs := token.NewFileSet()
		af, err := parser.ParseFile(fs, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range af.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				if d.Recv == nil {
					out = append(out, "func "+d.Name.Name)
					continue
				}
				base := receiverBase(d.Recv.List[0].Type)
				if base != "" && ast.IsExported(base) {
					out = append(out, "method "+base+"."+d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							out = append(out, "type "+s.Name.Name)
						}
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						for _, n := range s.Names {
							if n.IsExported() {
								out = append(out, kind+" "+n.Name)
							}
						}
					}
				}
			}
		}
	}
	sort.Strings(out)
	// GenDecl 的 TypeSpec 在类型分组里可能出现同名 type（不会重复定义，但去重更稳）。
	uniq := out[:0]
	for i, v := range out {
		if i > 0 && v == out[i-1] {
			continue
		}
		uniq = append(uniq, v)
	}
	return uniq
}

// receiverBase 提取方法接收者的基础类型名（忽略指针与泛型实参）。
func receiverBase(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiverBase(t.X)
	case *ast.IndexExpr:
		return receiverBase(t.X)
	case *ast.IndexListExpr:
		return receiverBase(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

func readPublicAPIGolden(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(publicAPIGolden)
	if err != nil {
		t.Fatalf("read %s: %v（先运行 UPDATE_PUBLIC_API=1 go test -run TestPublicAPISurface）", publicAPIGolden, err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func TestPublicAPISurface(t *testing.T) {
	got := collectPublicAPI(t)
	if os.Getenv("UPDATE_PUBLIC_API") == "1" {
		if err := os.MkdirAll(filepath.Dir(publicAPIGolden), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		content := publicAPIHeader + "\n" + strings.Join(got, "\n") + "\n"
		if err := os.WriteFile(publicAPIGolden, []byte(content), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		t.Logf("updated %s (%d entries)", publicAPIGolden, len(got))
		return
	}

	want := readPublicAPIGolden(t)
	if len(got) != len(want) {
		t.Fatalf("public API surface size changed: got %d, want %d\n%s\n（如为有意变更：UPDATE_PUBLIC_API=1 go test -run TestPublicAPISurface，并 review diff）",
			len(got), len(want), publicAPIDiff(got, want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("public API surface changed at #%d: got %q, want %q\n%s", i, got[i], want[i], publicAPIDiff(got, want))
		}
	}
}

// publicAPIDiff 给出白名单差异（最多 20 行）。
func publicAPIDiff(got, want []string) string {
	gotSet := make(map[string]bool, len(got))
	for _, v := range got {
		gotSet[v] = true
	}
	wantSet := make(map[string]bool, len(want))
	for _, v := range want {
		wantSet[v] = true
	}
	var lines []string
	for _, v := range got {
		if !wantSet[v] {
			lines = append(lines, "  + "+v)
		}
	}
	for _, v := range want {
		if !gotSet[v] {
			lines = append(lines, "  - "+v)
		}
	}
	if len(lines) > 20 {
		lines = append(lines[:20], "  …")
	}
	return strings.Join(lines, "\n")
}
