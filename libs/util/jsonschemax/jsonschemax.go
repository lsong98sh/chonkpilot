package jsonschemax

import "fmt"

// NormalizeObject 归一 schema 顶层 type：nil / 空对象 → {"type":"object"}；
// type 为 "object" → 原样返回；type 缺失（或非字符串）→ 复制并补 "type":"object"（不改入参）；
// 其它 type → 错误 `input schema must have type "object", got "<type>"`。
// English keyword: normalize json schema object type.
func NormalizeObject(schema map[string]any) (map[string]any, error) {
	if len(schema) == 0 {
		return map[string]any{"type": "object"}, nil
	}
	switch typ, _ := schema["type"].(string); typ {
	case "object":
		return schema, nil
	case "":
		out := make(map[string]any, len(schema)+1)
		for k, v := range schema {
			out[k] = v
		}
		out["type"] = "object"
		return out, nil
	default:
		return nil, fmt.Errorf("input schema must have type \"object\", got %q", typ)
	}
}
