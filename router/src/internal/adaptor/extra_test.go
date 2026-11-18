// 附加参数合并（extra.go）白盒：核心字段冲突 / 非法值 / 不可编码体 → 明确错误（不再静默）。
package adaptor

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/router/internal/canon"
)

// TestMergeExtraParamsRejectsInvalid：核心键 / nil 值 / 不可序列化值 → invalid；
// 请求体不可编码 / 非对象 → protocol；正常键值 → 合并成功。
func TestMergeExtraParamsRejectsInvalid(t *testing.T) {
	body := map[string]any{"model": "m", "messages": []any{}, "stream": true}

	cases := []struct {
		name  string
		body  any
		extra map[string]any
		kind  canon.ErrorKind
	}{
		{"核心字段 model", body, map[string]any{"model": "hijack"}, canon.ErrorInvalid},
		{"核心字段 messages", body, map[string]any{"messages": "x"}, canon.ErrorInvalid},
		{"空键", body, map[string]any{"  ": 1}, canon.ErrorInvalid},
		{"nil 值", body, map[string]any{"top_k": nil}, canon.ErrorInvalid},
		{"不可序列化值", body, map[string]any{"top_k": func() {}}, canon.ErrorInvalid},
		{"请求体不可编码", func() {}, map[string]any{"top_k": 1}, canon.ErrorProtocol},
		{"请求体非对象", 42, map[string]any{"top_k": 1}, canon.ErrorProtocol},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := MergeExtraParams(c.body, c.extra)
			if err == nil || err.Kind != c.kind || got != nil {
				t.Fatalf("MergeExtraParams=(%v,%+v) want (nil, %s)", got, err, c.kind)
			}
		})
	}

	merged, err := MergeExtraParams(body, map[string]any{"top_k": 7})
	if err != nil {
		t.Fatalf("合法附加参数应合并：%v", err)
	}
	obj, ok := merged.(map[string]any)
	if !ok || obj["top_k"] != 7 || obj["model"] != "m" {
		t.Fatalf("合并结果=%#v want map{top_k:7, model:m}", merged)
	}
}
