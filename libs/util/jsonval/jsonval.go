package jsonval

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Str 把任意 JSON 值转成字符串：nil → ""，string 原样，json.Number 取字面量，
// []byte 转 string，其它用 fmt.Sprint。
// English keyword: json value to string.
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

// Int 把任意 JSON 值转成 int：支持 int / int64 / float64 / json.Number / 数字字符串，
// 其余（含 nil、不可解析字符串）返回 0。float64 与 json.Number 截断取整。
// English keyword: json value to int.
func Int(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		n, err := strconv.Atoi(x.String())
		if err != nil {
			return 0
		}
		return n
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

// Bool 把任意 JSON 值转成 bool：bool 原样；字符串按 true/1/yes/on 与 false/0/no/off
// （TrimSpace + 大小写不敏感）判定；数字非 0 为真；其它（含无法识别的字符串）返回 def。
// English keyword: json value to bool with default.
func Bool(v any, def bool) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		}
		return def
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case json.Number:
		n, err := x.Float64()
		if err != nil {
			return def
		}
		return n != 0
	}
	return def
}

// Unwrap 解析 JSON 并在含非 nil "result" 键的对象上逐层剥壳（最多 3 层）；
// 解析失败返回 nil，未命中 result 时返回当前层。
// English keyword: unwrap result envelope, at most 3 layers.
func Unwrap(b []byte) any {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	for i := 0; i < 3; i++ {
		m, ok := v.(map[string]any)
		if !ok {
			break
		}
		inner, ok := m["result"]
		if !ok || inner == nil {
			break
		}
		v = inner
	}
	return v
}

// UnwrapMap 解析 JSON 并解包 result 信封，随后断言为对象；不是对象或解析失败返回 nil。
// English keyword: unwrap result envelope into json object.
func UnwrapMap(b []byte) map[string]any {
	m, _ := Unwrap(b).(map[string]any)
	return m
}

// MergeMissing 返回新 map：先复制 args，再用 defaults 填补 args 缺失的键；
// args 已有键（即使值为 nil）不被覆盖。返回的 map 恒非 nil。
// English keyword: merge defaults without overriding existing keys.
func MergeMissing(args, defaults map[string]any) map[string]any {
	out := make(map[string]any, len(args)+len(defaults))
	for k, v := range defaults {
		out[k] = v
	}
	for k, v := range args {
		out[k] = v
	}
	return out
}

// Clone 经 JSON 往返深拷贝 v；序列化或反序列化失败时返回原值。
// English keyword: deep clone via JSON round-trip.
func Clone(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}

// Lookup 按点路径查找嵌套对象：path 为空返回 m, true；路径任一段缺失或
// 中间值不是对象时返回 nil, false。
// English keyword: dotted path lookup in json object.
func Lookup(m map[string]any, path string) (any, bool) {
	if path == "" {
		return m, true
	}
	var cur any = m
	for _, seg := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = obj[seg]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}
