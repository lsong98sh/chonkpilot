package mgr

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// maxLineBuf 是单行缓冲上限：插件写出超长行（长时间无换行）时放弃按行解析，
// 避免内存无界增长（该行仍原样进全局日志，只是不参与项目镜像）。
const maxLineBuf = 64 << 10

// logMirror 是插件进程 stdout/stderr 的**逐行分流器**（PLUGIN-LOG-1）：
//
//   - 全部字节**原样**写入全局插件日志（`<插件数据根>/plugins/<id>/logs/plugin.log`），
//     行为与改造前（直接重定向文件）逐字一致；
//   - 含 `wd=<workDir>` 标签的行**镜像追加**到该项目日志（路径由 projectPath 决定）；
//   - 无 wd 标签的行只进全局（不属于任何项目）。
//
// 行解析跨 Write 缓冲（进程按块写 stderr，一行可能被拆成多次写）；标签值可用双引号
// 包裹（路径含空格时插件侧必须加引号）。写入失败（目录不可建 / 无权限等）只跳过
// 镜像，不影响全局日志与插件进程。
type logMirror struct {
	global io.Writer
	// projectPath 把 wd 映射为项目镜像日志的绝对路径；nil / 返回空 = 不镜像。
	projectPath func(workDir string) string

	mu    sync.Mutex
	buf   []byte
	skip  bool // 当前行超长 → 丢弃到下一个换行为止
	files map[string]*os.File
}

func newLogMirror(global io.Writer, projectPath func(workDir string) string) *logMirror {
	return &logMirror{global: global, projectPath: projectPath, files: map[string]*os.File{}}
}

// Write 先写全局日志（保证全局文件字节不变），再做逐行镜像。
func (m *logMirror) Write(p []byte) (int, error) {
	n, err := m.global.Write(p)
	m.mu.Lock()
	m.consume(p)
	m.mu.Unlock()
	return n, err
}

// Close 处理末尾无换行的残行并关闭已打开的镜像文件（幂等）。
func (m *logMirror) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.buf) > 0 && !m.skip {
		m.mirror(string(m.buf))
	}
	m.buf = m.buf[:0]
	for k, f := range m.files {
		_ = f.Close()
		delete(m.files, k)
	}
	return nil
}

// consume 在锁内切分完整行。
func (m *logMirror) consume(p []byte) {
	for len(p) > 0 {
		if m.skip {
			i := bytes.IndexByte(p, '\n')
			if i < 0 {
				return
			}
			m.skip = false
			p = p[i+1:]
			continue
		}
		if i := bytes.IndexByte(p, '\n'); i >= 0 {
			m.buf = append(m.buf, p[:i]...)
			m.mirror(strings.TrimSuffix(string(m.buf), "\r"))
			m.buf = m.buf[:0]
			p = p[i+1:]
			continue
		}
		if len(m.buf)+len(p) > maxLineBuf {
			m.buf = m.buf[:0]
			m.skip = true
			return
		}
		m.buf = append(m.buf, p...)
		return
	}
}

// mirror 把一行按 wd 标签写入对应项目的镜像日志（不改变全局日志）。
func (m *logMirror) mirror(line string) {
	if m.projectPath == nil {
		return
	}
	wd := parseWD(line)
	if wd == "" || !filepath.IsAbs(wd) {
		return
	}
	path := m.projectPath(wd)
	if path == "" {
		return
	}
	f := m.files[path]
	if f == nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return
		}
		var err error
		f, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		m.files[path] = f
	}
	_, _ = f.WriteString(line + "\n")
}

// parseWD 从日志行提取项目标签值：优先 `wd=`，迁移期兼容历史写法 `workdir=`
// （插件逐个替换前的存量日志行）。值支持双引号包裹。
func parseWD(line string) string {
	for i := 0; i < len(line); i++ {
		if line[i] != 'w' {
			continue
		}
		if i > 0 && !isTagBoundary(line[:i]) {
			continue
		}
		if rest, ok := strings.CutPrefix(line[i:], "wd="); ok {
			if v := tagValue(rest); v != "" {
				return v
			}
			continue
		}
		if rest, ok := strings.CutPrefix(line[i:], "workdir="); ok {
			if v := tagValue(rest); v != "" {
				return v
			}
		}
	}
	return ""
}

// isTagBoundary 判定标签前的内容是否构成标签起点（单词内出现的 `wd=` 不算）。
// prefix 是标签之前的整段文本（可为多字节中文，如 `（workdir=…`）。
func isTagBoundary(prefix string) bool {
	r, _ := utf8.DecodeLastRuneInString(prefix)
	switch r {
	case ' ', '\t', '\u3000', '[', '(', '{', ',', '=', '（', '，', '：', '；', '、', '」':
		return true
	}
	return false
}

// tagValue 解析标签值：`"..."` 取引号内；否则读到空白 / 常见分隔标点为止
// （日志文案常在值后紧接「）」/「，」等中文标点）。
//
// 兼容两种来源：插件直写 stderr 的裸文本，以及 slog TextHandler 包装后的行
// （整条 msg 被加引号、路径里的 `\` 被转义成 `\\`、引号变 `\"`）。
func tagValue(s string) string {
	if s == "" {
		return ""
	}
	quoted := false
	switch {
	case s[0] == '"':
		quoted, s = true, s[1:]
	case strings.HasPrefix(s, `\"`):
		quoted, s = true, s[2:]
	}
	if quoted {
		for i := 0; i < len(s); i++ {
			if s[i] == '"' {
				return unescapeLog(s[:i])
			}
			if s[i] == '\\' && i+1 < len(s) && s[i+1] == '"' {
				return unescapeLog(s[:i])
			}
		}
		return ""
	}
	for i, r := range s {
		if isValueStop(r) {
			return unescapeLog(strings.TrimRight(s[:i], ".,;:)]}"))
		}
	}
	return unescapeLog(strings.TrimRight(s, ".,;:)]}"))
}

// unescapeLog 还原 slog 文本输出对路径的转义（`\\` → `\`）；空串保持空。
func unescapeLog(v string) string {
	v = strings.TrimSpace(strings.ReplaceAll(v, `\\`, `\`))
	return v
}

// isValueStop 判定未加引号的标签值结束符。
func isValueStop(r rune) bool {
	switch r {
	case ' ', '\t', '\u3000', '（', '）', '，', '；', '：', '。', '、', '「', '」',
		'"', '\'', ')', ']', '}', ',', ';':
		return true
	}
	return false
}
