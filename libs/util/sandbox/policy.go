package sandbox

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/lsong98sh/chonkpilot-util/safepath"
)

// Policy 是**可写白名单**（与 `_meta.chonkpilot.sandbox` 同形；C1/C3，2026-11-03）。
//
// 语义：Enabled=true 时，写操作只允许落在 Writable 列出的目录内（递归）；
// 读取不受限。Enabled=false / Writable 为空 → 不校验（保持旧行为）。
type Policy struct {
	Enabled  bool
	Writable []string
}

// AllowsPath 判定落盘路径 target 是否落在可写白名单内（含目录自身；递归）。
//
// 两侧都先解析**真实路径**（兼容 junction / 软链接）：目标可能尚不存在 →
// 解析其父目录后拼回文件名。未启用 / 白名单为空 → true（不施加约束）。
func (p Policy) AllowsPath(target string) bool {
	if !p.Enabled || len(p.Writable) == 0 {
		return true
	}
	t := RealPath(strings.TrimSpace(target))
	if t == "" {
		return false
	}
	for _, root := range p.Writable {
		r := RealPath(strings.TrimSpace(root))
		if r == "" {
			continue
		}
		if safepath.IsWithin(t, r) {
			return true
		}
	}
	return false
}

// RealPath 返回路径的真实形态：整条路径可解析 → EvalSymlinks 结果；
// 仅父目录可解析（目标尚未创建）→ 真实父目录 + 原文件名；都失败 → Clean 结果。
func RealPath(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(filepath.Clean(dir), filepath.Base(p))
	}
	return filepath.Clean(p)
}

// ExistingRealPath 返回**已存在**目录的真实路径；解析失败回落 Clean。
// 供调用方在打 Low IL 标签前做路径比对（避免 junction 造成的重复打标）。
func ExistingRealPath(p string) string {
	if p == "" {
		return ""
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return RealPath(p)
	}
	return filepath.Clean(p)
}
