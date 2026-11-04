// 工具 schema 归一（原 meta_tools.go 的通用助手，GATEWAY-2 L5 纯化后仅保留注册面需要的部分）。
package mcpgateway

import (
	"fmt"

	"github.com/lsong98sh/chonkpilot-util/jsonschemax"
)

// normalizeInputSchema 校验/补齐工具 schema：顶层 type 必须为 object（缺失补 {"type":"object"}，
// 其它 type 报错）——官方 SDK AddTool 对非 object/缺失 schema 直接 panic（参考 mcp-server contract.go buildTool）。
func normalizeInputSchema(name string, schema map[string]any) (map[string]any, error) {
	out, err := jsonschemax.NormalizeObject(schema)
	if err != nil {
		return nil, fmt.Errorf("tool %s: %w", name, err)
	}
	return out, nil
}
