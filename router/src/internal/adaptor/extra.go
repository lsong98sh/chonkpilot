// 用户配置的「附加参数 / 头信息」合并（LLM 编辑页两个页签；LR-11 之后的 usr 配置直达 router）。
//
// 语义：
//   - ExtraParams：适配器先按协议生成结构化请求体，再整体转 map 合并用户键值；同名时**用户值覆盖**
//     适配器生成值，但 `model` / `messages` / `input` / `tools` / `stream` 等**核心结构字段**
//     一律忽略（防止用户参数把协议必需形状改坏）。
//   - ExtraHeaders：合并进出站 HTTP 头；键按 `http.CanonicalHeaderKey` 归一（大小写不敏感），
//     **用户头优先于默认鉴权头**（默认鉴权头先入 map，用户头后写覆盖）。
package adaptor

import (
	"encoding/json"
	"net/http"
	"strings"
)

// coreRequestBodyKeys 是**禁止被附加参数覆盖**的核心协议字段（三协议并集）。
// 覆盖这些字段会破坏适配器生成的消息 / 工具 / 流式语义，故静默忽略（保留适配器值）。
var coreRequestBodyKeys = map[string]bool{
	"model":          true,
	"messages":       true,
	"input":          true,
	"instructions":   true,
	"system":         true,
	"tools":          true,
	"tool_choice":    true,
	"stream":         true,
	"stream_options": true,
}

// MergeExtraParams 把用户附加参数合并进已构造的请求体：空配置 → 原样返回；
// 非对象体 / JSON 编码失败 → 原样返回（不因附加参数破坏主链路）。
// 返回值为可再次 JSON 编码的 map（JSON 字段顺序不保证，属正常行为）。
func MergeExtraParams(body any, extra map[string]any) any {
	if len(extra) == 0 {
		return body
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return body
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return body
	}
	for k, v := range extra {
		if k == "" || v == nil || coreRequestBodyKeys[k] {
			continue
		}
		obj[k] = v
	}
	return obj
}

// MergeHeaders 合并默认头与用户额外头：用户头（大小写不敏感）覆盖默认头；空键过滤。
// 返回新 map（不修改入参）。
func MergeHeaders(base, extra map[string]string) map[string]string {
	if len(extra) == 0 {
		return base
	}
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[http.CanonicalHeaderKey(k)] = v
	}
	for k, v := range extra {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out
}
