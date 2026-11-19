// ini.go —— 插件启动描述 `plugin.ini` 的极简解析（只承载启动命令）。
//
// 目录布局（2026-11-18 简化模型）：
//
//	<root>/<id>/plugin.ini
//	<root>/<id>/chonkpilot-plugin-<id>.exe
//
// plugin.ini 形状：
//
//	[plugin]
//	cmd=chonkpilot-plugin-codegraph.exe
//	args=--foo --bar
//
// `args` 支持空白分隔，也兼容 JSON 字符串数组（历史/复杂参数）。
package mgr

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// parseINI 读取极简 INI：`[section]` / `key=value`，全行 `#` / `;` 注释。
// 值两端的对称引号会被剥离；键与 section 名小写归一。
func parseINI(path string) (map[string]map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	section := ""
	text := strings.TrimPrefix(string(raw), "\ufeff") // 容忍 UTF-8 BOM（Windows 编辑器常见）
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if out[section] == nil {
				out[section] = map[string]string{}
			}
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("plugin.ini 第 %d 行格式非法: %q", i+1, line)
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		if key == "" {
			return nil, fmt.Errorf("plugin.ini 第 %d 行缺少键: %q", i+1, line)
		}
		if out[section] == nil {
			out[section] = map[string]string{}
		}
		out[section][key] = unquoteINI(strings.TrimSpace(line[eq+1:]))
	}
	return out, nil
}

// unquoteINI 剥离值两端成对的单/双引号（否则原样返回）。
func unquoteINI(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}

// parseINIArgs 解析 `[plugin].args`：空 → nil；`[` 开头按 JSON 字符串数组；
// 其余按空白分隔（简单优先）。
func parseINIArgs(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			return nil, fmt.Errorf("plugin.ini [plugin].args 不是合法的 JSON 字符串数组: %w", err)
		}
		out := make([]string, 0, len(arr))
		for _, s := range arr {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	}
	return strings.Fields(raw), nil
}
