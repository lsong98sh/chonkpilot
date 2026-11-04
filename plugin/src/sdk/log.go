package pluginsdk

import (
	"fmt"
	"strings"
)

// Logf 输出一条插件日志，并**带项目标签** `wd=<workDir>`（PLUGIN-LOG-1）：
// 宿主按该标签把行镜像追加到 `<workDir>/.chonkpilot/users/<OS 用户名>/logs/plugins/<id>.log`
// （全局 `plugin.log` 始终保留全部行）。
//
// workDir 为空 / 消息里已含 `wd=` → 不重复加标签（该行只进全局）。
// workDir 通常取 `CallContext.WorkDir` / 事件载荷的 `work_dir` / `context.work_dir`。
func (p *Plugin) Logf(workDir, format string, args ...any) {
	p.log.Info(TagWorkDir(workDir, fmt.Sprintf(format, args...)))
}

// TagWorkDir 在消息末尾追加 ` wd=<workDir>`（路径含空格时加双引号，便于宿主逐行解析）。
// workDir 为空、或消息已带 `wd=` / `workdir=`（迁移期历史写法）→ 原样返回。
func TagWorkDir(workDir, msg string) string {
	wd := strings.TrimSpace(workDir)
	if wd == "" || strings.Contains(msg, "wd=") || strings.Contains(msg, "workdir=") {
		return msg
	}
	if strings.ContainsAny(wd, " \t") {
		wd = `"` + wd + `"`
	}
	return msg + " wd=" + wd
}
