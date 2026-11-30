// 死配置专项检查：宿主配置结构里不允许存在"只写不读"的字段。
//
// 判定方式（静态、无运行期依赖）：
//  1. 解析本包所有非测试 .go 文件，统计 `x.Field` 形式的 selector 读取；
//  2. 对目标结构体的每个字段，若全包没有任何 selector 读取 → 视为死配置；
//  3. 新增字段必须同时接入消费点，否则本测试失败。
//
// 注意：这是启发式守卫（按字段名统计），不是类型级数据流分析；同名 selector
// 可能造成误放行，但不会造成误报。字段改名/删除时同步维护 targets。
package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func TestNoDeadConfigFields(t *testing.T) {
	targets := []struct{ structName, file string }{
		{"turnCtx", "turn.go"},
		{"llmProviderCfg", "llmconfig.go"},
		{"agentTurnConfig", "agentturn.go"},
	}

	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}

	// 全包 selector 读取统计（只算非测试源码：测试读取不算接入）。
	selectors := map[string]int{}
	parsed := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed++
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				selectors[sel.Sel.Name]++
			}
			return true
		})
	}
	if parsed == 0 {
		t.Fatal("没有解析到任何非测试源文件（测试环境异常）")
	}

	for _, target := range targets {
		f, err := parser.ParseFile(fset, target.file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", target.file, err)
		}
		found := false
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok || ts.Name.Name != target.structName {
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
						t.Errorf("%s.%s 只写不读（死配置）：包内没有任何 selector 读取", target.structName, id.Name)
					}
				}
			}
			return false
		})
		if !found {
			t.Fatalf("未找到结构体 %s（%s）", target.structName, target.file)
		}
	}
}
