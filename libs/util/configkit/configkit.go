package configkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// IntPtr 返回 n 的指针（配置字段 min/max 需要 *int 形态）。
// English keyword: int pointer helper.
func IntPtr(n int) *int { return &n }

// str 把任意值转成字符串（与 pluginsdk.Str 同口径）：nil → ""，string 原样，
// json.Number 取字面量，其它用 fmt.Sprint。
func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

// NormalizeInt 校验并归一整数配置值：TrimSpace 后按 strconv.Atoi 解析，
// 超出 [min, max] 或非整数返回 `config_invalid: <key> 必须是 <min>–<max> 的整数（收到 "<raw>"）`，
// 成功返回规范化后的十进制字符串。
// English keyword: normalize integer config value with range check.
func NormalizeInt(key string, raw any, min, max int) (string, error) {
	s := strings.TrimSpace(str(raw))
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return "", fmt.Errorf("config_invalid: %s 必须是 %d–%d 的整数（收到 %q）", key, min, max, s)
	}
	return strconv.Itoa(n), nil
}

// NormalizeBool 校验并归一布尔配置值：TrimSpace + 小写后只接受 "true"/"false"，
// 其余返回 `config_invalid: <key> 必须是 "true"/"false"（收到 "<raw>"）`（错误里保留原值，不 Trim）。
// English keyword: normalize boolean config value.
func NormalizeBool(key string, raw any) (string, error) {
	orig := str(raw)
	s := strings.ToLower(strings.TrimSpace(orig))
	if s == "true" || s == "false" {
		return s, nil
	}
	return "", fmt.Errorf("config_invalid: %s 必须是 \"true\"/\"false\"（收到 %q）", key, orig)
}

// SaveEntries 取保存载荷里的 entries 对象：缺失 / null → `config_invalid: 缺少 entries`，
// 非对象 → `config_invalid: entries 必须是对象（键 → 值）`，空对象 → `config_invalid: entries 不能为空`。
// English keyword: extract entries from save payload.
func SaveEntries(payload map[string]any) (map[string]any, error) {
	raw, ok := payload["entries"]
	if !ok || raw == nil {
		return nil, errors.New("config_invalid: 缺少 entries")
	}
	entries, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("config_invalid: entries 必须是对象（键 → 值）")
	}
	if len(entries) == 0 {
		return nil, errors.New("config_invalid: entries 不能为空")
	}
	return entries, nil
}

// ExplicitKeys 返回 values 中值非空的键，按字典序升序（稳定序）；无有效键返回 nil。
// English keyword: list explicitly persisted keys, sorted, value non-empty.
func ExplicitKeys(values map[string]string) []string {
	var out []string
	for k, v := range values {
		if v != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ExplicitKeysInOrder 返回 values 中「存在」的键，按给定 order 顺序（显式键、稳定序）；
// 与 ExplicitKeys 的区别：不要求值非空，且顺序由调用方的 allKeys 决定。
// English keyword: list present keys in declared order.
func ExplicitKeysInOrder(values map[string]string, order []string) []string {
	out := make([]string, 0, len(values))
	for _, k := range order {
		if _, ok := values[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// IsKnownKey 判定 k 是否在已知键清单 known 中（精确匹配）。
// English keyword: known key check.
func IsKnownKey(known []string, k string) bool {
	for _, v := range known {
		if v == k {
			return true
		}
	}
	return false
}
