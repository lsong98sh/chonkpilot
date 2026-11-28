package safepath

import (
	"os"
	"path/filepath"
	"strings"
)

// RefuseUnsafeRoot 判定路径是否为不可删除的危险根（refuse unsafe root）：拒绝文件系统根 /
// 盘符根、用户主目录根、以及 C:\Users / C:\Windows 这类系统一级目录。
// 返回拒绝原因（非空即拒绝），安全路径返回 ""。文案与 filetool.unsafeRoot 逐字一致。
func RefuseUnsafeRoot(path string) string {
	clean := filepath.Clean(path)
	if filepath.Dir(clean) == clean {
		return "refuse to delete filesystem root"
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if strings.EqualFold(clean, filepath.Clean(home)) {
			return "refuse to delete user home directory"
		}
	}
	// 盘符根（C:\）在 Clean 后形如 C:\，其 Dir 仍是自身 → 已被上面拦住；
	// 额外挡住 C:\Users 这类一级目录。
	if vol := filepath.VolumeName(clean); vol != "" {
		rest := strings.TrimPrefix(clean, vol)
		rest = strings.Trim(rest, `\/`)
		if rest == "" || strings.EqualFold(rest, "users") || strings.EqualFold(rest, "windows") {
			return "refuse to delete a system-level directory"
		}
	}
	return ""
}

// IsWithin 判定 child 是否等于或位于 parent 之内（is within，含 parent 自身）：
// 大小写不敏感，且分隔符归一（'/' 与 '\' 等价）。
func IsWithin(child, parent string) bool {
	c := strings.ToLower(filepath.ToSlash(filepath.Clean(child)))
	p := strings.TrimSuffix(strings.ToLower(filepath.ToSlash(filepath.Clean(parent))), "/")
	if c == p {
		return true
	}
	return strings.HasPrefix(c, p+"/")
}
