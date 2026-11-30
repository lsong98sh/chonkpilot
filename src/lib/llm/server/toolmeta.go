// 工具能力声明的宿主适配：把 gateway / 能力文档写入的 `_meta` 解析成内核值对象。
//
// 声明面（与 .tool.md 一致）= `read_only` + `risk`；`wait_interruptible` 只作为
// 宿主/运行时的可选事实（默认 true，保持既有“等待期可插话”语义），不属于契约声明。
//
// 兼容写法：嵌套 `_meta.chonkpilot{}`、命名空间键 `_meta["chonkpilot/readOnly"]`、
// 扁平键；另兼容 MCP annotation `readOnlyHint`。
package server

import (
	"strings"

	"github.com/lsong98sh/chonkpilot-agent/agent"
	"github.com/lsong98sh/chonkpilot-agent/chat"
)

// effectiveMaxSteps 是单轮工具循环上限的唯一归一入口：
// provider 配置 > 0 生效；否则回落宿主默认（defaultMaxToolIterations）。
func effectiveMaxSteps(configured int) int {
	if configured > 0 {
		return configured
	}
	return defaultMaxToolIterations
}

// toolMetaFromSpecs 把本轮工具目录折算为 工具名 → 能力声明。
// 空目录 / 空名 → nil（内核走 defaultToolMeta）。
func toolMetaFromSpecs(specs []chat.ToolSpec) map[string]agent.ToolMeta {
	if len(specs) == 0 {
		return nil
	}
	out := make(map[string]agent.ToolMeta, len(specs))
	for _, s := range specs {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		out[name] = toolMetaFromMap(s.Meta)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// toolMetaFromMap 解析单个工具的 `_meta`；缺失/非法值一律回落默认。
func toolMetaFromMap(m map[string]any) agent.ToolMeta {
	meta := agent.ToolMeta{
		WaitInterruptible: true,
		Risk:              agent.RiskMedium,
	}
	if len(m) == 0 {
		return meta
	}
	nested, _ := m["chonkpilot"].(map[string]any)
	lookup := func(keys ...string) (any, bool) {
		for _, k := range keys {
			if nested != nil {
				if v, ok := nested[k]; ok {
					return v, true
				}
			}
			if v, ok := m["chonkpilot/"+k]; ok {
				return v, true
			}
			if v, ok := m[k]; ok {
				return v, true
			}
		}
		return nil, false
	}
	boolOf := func(v any) (bool, bool) {
		switch t := v.(type) {
		case bool:
			return t, true
		case string:
			switch strings.ToLower(strings.TrimSpace(t)) {
			case "true", "1", "yes":
				return true, true
			case "false", "0", "no":
				return false, true
			}
		case float64:
			return t != 0, true
		case int:
			return t != 0, true
		}
		return false, false
	}

	if v, ok := lookup("readOnly", "read_only", "readOnlyHint"); ok {
		if b, ok := boolOf(v); ok {
			meta.ReadOnly = b
		}
	}
	// 运行时事实（可选；契约不声明）：等待期能否安全插话/放弃。
	if v, ok := lookup("waitInterruptible", "wait_interruptible"); ok {
		if b, ok := boolOf(v); ok {
			meta.WaitInterruptible = b
		}
	}
	if v, ok := lookup("risk"); ok {
		if s, ok := v.(string); ok {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "low":
				meta.Risk = agent.RiskLow
			case "medium":
				meta.Risk = agent.RiskMedium
			case "high":
				meta.Risk = agent.RiskHigh
			case "irreversible":
				meta.Risk = agent.RiskIrreversible
			}
		}
	}
	return meta
}
