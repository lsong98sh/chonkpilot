// Command gencatalog 生成 CATALOG.md：扫描本仓各子包的导出函数，输出
// 「包 / 函数签名 / 一句话说明」索引，供人和检索工具快速定位可复用的 utility。
//
// 用法（在仓根执行）：
//
//	go run ./cmd/gencatalog
package main

import (
	"bytes"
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

type entry struct {
	pkg  string
	name string
	sig  string
	doc  string
}

func main() {
	check := flag.Bool("check", false, "只校验 CATALOG.md 是否与代码一致（不一致退出 1）")
	flag.Parse()
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "getwd:", err)
		os.Exit(1)
	}
	dirs, err := subpackages(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "scan:", err)
		os.Exit(1)
	}
	var all []entry
	for _, dir := range dirs {
		entries, err := parseDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "parse %s: %v\n", dir, err)
			os.Exit(1)
		}
		all = append(all, entries...)
	}
	// 稳定排序：同名导出函数可能来自不同 build tag（如 windows / !windows），
	// 仅按 (pkg, name) 排序时其相对次序不确定 → 生成的 CATALOG 每次不同（-check 抖动）。
	// 故以 (pkg, name, doc, sig) 全键排序，保证输出确定。
	sort.Slice(all, func(i, j int) bool {
		if all[i].pkg != all[j].pkg {
			return all[i].pkg < all[j].pkg
		}
		if all[i].name != all[j].name {
			return all[i].name < all[j].name
		}
		if all[i].doc != all[j].doc {
			return all[i].doc < all[j].doc
		}
		return all[i].sig < all[j].sig
	})
	content := render(all)
	path := filepath.Join(root, "CATALOG.md")
	if *check {
		old, _ := os.ReadFile(path)
		if string(old) != content {
			fmt.Fprintln(os.Stderr, "CATALOG.md 与代码不一致：请运行 go run ./cmd/gencatalog 后提交")
			os.Exit(1)
		}
		fmt.Printf("CATALOG.md: 一致（%d functions）\n", len(all))
		return
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write CATALOG.md:", err)
		os.Exit(1)
	}
	fmt.Printf("CATALOG.md: %d functions\n", len(all))
}

// subpackages 列出仓根下的直接子目录（跳过 cmd / .git / 测试数据）。
func subpackages(root string) ([]string, error) {
	items, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, it := range items {
		if !it.IsDir() {
			continue
		}
		name := it.Name()
		if name == "cmd" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		out = append(out, filepath.Join(root, name))
	}
	return out, nil
}

// parseDir 解析目录内非测试 Go 文件的导出函数。
func parseDir(dir string) ([]entry, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []entry
	for pkgName, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || !fd.Name.IsExported() {
					continue
				}
				var buf bytes.Buffer
				if err := printer.Fprint(&buf, fset, fd.Type); err != nil {
					return nil, err
				}
				out = append(out, entry{
					pkg:  pkgName,
					name: fd.Name.Name,
					sig:  strings.TrimPrefix(buf.String(), "func"),
					doc:  firstLine(fd.Doc),
				})
			}
		}
	}
	return out, nil
}

// firstLine 取注释首行（去掉英文关键词前缀后的正文）。
func firstLine(doc *ast.CommentGroup) string {
	if doc == nil {
		return ""
	}
	for _, line := range strings.Split(doc.Text(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "English keyword:") {
			continue
		}
		return line
	}
	return ""
}

// render 输出 Markdown。
func render(all []entry) string {
	var b strings.Builder
	b.WriteString("# API 目录（自动生成，勿手改）\n\n")
	b.WriteString("> 生成：`go run ./cmd/gencatalog`；新增/修改导出函数后重跑并一起提交。\n\n")
	b.WriteString("| 包 | 函数 | 说明 |\n|---|---|---|\n")
	for _, e := range all {
		fmt.Fprintf(&b, "| `%s` | `%s%s` | %s |\n", e.pkg, e.name, e.sig, escape(e.doc))
	}
	return b.String()
}

// escape 处理 Markdown 表格里的竖线与换行。
func escape(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}
