// 日志源解析（G-83 ④）：宿主 gui.log 与各插件 plugin.log 的受控映射。
// 宿主日志在 prjusr 数据根（`<workDir>/.chonkpilot/users/<user>/logs/gui.log`）；
// 插件日志在**插件平台数据根**（desktop 缺省 `%LOCALAPPDATA%\chonkpilot`）下
// `<root>/plugins/<id>/logs/plugin.log`——两者不同根，不能相互推导。
package gui

import (
	"path/filepath"
	"testing"
)

func TestResolveLogFile(t *testing.T) {
	logDir := filepath.Join(`D:\proj`, `.chonkpilot`, `users`, `u1`, `logs`)
	pluginDataDir := filepath.Join(`C:\Users\u1\AppData\Local`, `chonkpilot`)

	cases := []struct {
		name   string
		source string
		want   string
		ok     bool
	}{
		{"缺省 = 宿主", "", filepath.Join(logDir, guiLogFileName), true},
		{"显式宿主", "host", filepath.Join(logDir, guiLogFileName), true},
		{"插件", "plugin:codegraph", filepath.Join(pluginDataDir, "plugins", "codegraph", "logs", "plugin.log"), true},
		{"插件带点号", "plugin:demo-python", filepath.Join(pluginDataDir, "plugins", "demo-python", "logs", "plugin.log"), true},
		{"未知源", "file:C:\\Windows\\win.ini", "", false},
		{"路径穿越", "plugin:../../etc/passwd", "", false},
		{"sep 注入", "plugin:a/b", "", false},
		{"空插件 id", "plugin:", "", false},
	}
	for _, c := range cases {
		got, ok := resolveLogFile(logDir, pluginDataDir, c.source)
		if ok != c.ok || got != c.want {
			t.Fatalf("%s: resolveLogFile(%q) = (%q,%v)，期望 (%q,%v)", c.name, c.source, got, ok, c.want, c.ok)
		}
	}

	// 插件平台未启用（pluginDataDir 空）→ 拒绝插件源，宿主源不受影响。
	if got, ok := resolveLogFile(logDir, "", "plugin:codegraph"); ok || got != "" {
		t.Fatalf("pluginDataDir 为空时应拒绝插件源，实际 = (%q,%v)", got, ok)
	}
	if _, ok := resolveLogFile(logDir, "", "host"); !ok {
		t.Fatal("pluginDataDir 为空不应影响宿主源")
	}
}
