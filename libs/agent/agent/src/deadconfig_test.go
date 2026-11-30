// 死配置专项检查（内核侧）：公开配置结构不允许"只写不读"。
//
// 与宿主侧 `src/lib/llm/server/deadconfig_test.go` 同法：按 field 名统计
// `x.Field` selector 读取；零读取即失败。新增字段必须同时接入消费点。
package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func scanSelectors(t *testing.T, dir string) map[string]int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	out := map[string]int{}
	parsed := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, dir+"/"+name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s/%s: %v", dir, name, err)
		}
		parsed++
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				out[sel.Sel.Name]++
			}
			return true
		})
	}
	if parsed == 0 {
		t.Fatalf("dir %s 没有可解析的非测试源文件", dir)
	}
	return out
}

func checkStructFields(t *testing.T, fset *token.FileSet, file, structName string, selectors map[string]int) {
	t.Helper()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != structName {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return false
		}
		found = true
		for _, fld := range st.Fields.List {
			for _, id := range fld.Names {
				if selectors[id.Name] == 0 {
					t.Errorf("%s.%s 只写不读（死配置）：没有任何 selector 读取", structName, id.Name)
				}
			}
		}
		return false
	})
	if !found {
		t.Fatalf("未找到结构体 %s（%s）", structName, file)
	}
}

func TestNoDeadKernelConfigFields(t *testing.T) {
	fset := token.NewFileSet()
	// ChatOptions 的读取分布在根包（agent.go / chat.go）。
	checkStructFields(t, fset, "types.go", "ChatOptions", scanSelectors(t, "."))
	// run.Config 的读取分布在内核执行器包。
	checkStructFields(t, fset, "internal/run/runner.go", "Config", scanSelectors(t, "internal/run"))
}
