// 用户配置的「附加参数 / 头信息」合并（LLM 编辑页两个页签；LR-11 之后的 usr 配置直达 router）。
//
// 语义：
//   - ExtraParams：适配器先按协议生成结构化请求体，再整体转 map 合并用户键值；同名时**用户值覆盖**
//     适配器生成值，但 `model` / `messages` / `input` / `tools` / `stream` 等**核心结构字段**
//     一律**拒绝**（返回 invalid，不再静默忽略 —— 静默忽略会让配置错误无反馈）：覆盖这些字段会
//     破坏协议必需形状。
//   - ExtraHeaders：合并进出站 HTTP 头；键按 `http.CanonicalHeaderKey` 归一（大小写不敏感），
//     **用户头优先于默认鉴权头**（默认鉴权头先入 map，用户头后写覆盖）。
package adaptor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/lsong98sh/chonkpilot-agent/router/internal/canon"
)

// coreRequestBodyKeys 是**禁止被附加参数覆盖**的核心协议字段（三协议并集）。
// 覆盖这些字段会破坏适配器生成的消息 / 工具 / 流式语义 → 返回 invalid（不静默忽略）。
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

// MergeExtraParams 把用户附加参数合并进已构造的请求体。
//
// 空配置 → 原样返回。以下情况**不再静默**：
//   - 请求体无法编码 / 不是 JSON 对象 → protocol；
//   - 键为空、值为 nil、值与 JSON 不兼容（不可序列化）→ invalid；
//   - 键命中核心协议字段（`coreRequestBodyKeys`）→ invalid（明确拒绝，保留适配器生成值）。
//
// 返回值仍为可再次 JSON 编码的 map（JSON 字段顺序不保证，属正常行为）。调用方把返回的
// *canon.Error 直接作为本次 Stream 的失败返回（Router 投 error 事件）。
func MergeExtraParams(body any, extra map[string]any) (any, *canon.Error) {
	if len(extra) == 0 {
		return body, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, canon.NewError(canon.ErrorProtocol, "编码请求体失败: "+err.Error())
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, canon.NewError(canon.ErrorProtocol, "请求体不是 JSON 对象，无法合并附加参数")
	}
	for k, v := range extra {
		k = strings.TrimSpace(k)
		switch {
		case k == "":
			return nil, canon.NewError(canon.ErrorInvalid, "附加参数键不能为空")
		case coreRequestBodyKeys[k]:
			return nil, canon.NewError(canon.ErrorInvalid,
				fmt.Sprintf("附加参数不得覆盖核心协议字段 %q", k))
		case v == nil:
			return nil, canon.NewError(canon.ErrorInvalid,
				fmt.Sprintf("附加参数 %q 的值为 null，仅支持 string / number / bool / object", k))
		}
		if _, err := json.Marshal(v); err != nil {
			return nil, canon.NewError(canon.ErrorInvalid,
				fmt.Sprintf("附加参数 %q 的值不可序列化为 JSON: %v", k, err))
		}
		obj[k] = v
	}
	return obj, nil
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
