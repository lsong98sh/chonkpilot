package pathx

import (
	"os"
	"path/filepath"
	"strings"
)

// ErrNoInstance 是缺少 instance（宿主未注入调用上下文）时的统一错误文案（missing instance）：
// 此时无法解析 !/ 临时目录。文案与主仓 paths.ErrNoInstance 逐字一致。
const ErrNoInstance = "缺少 instance（宿主未注入调用上下文），无法解析 !/ 或注入 env"

// ExpandHome 把 ~ / ~/x / ~\x 前缀展开为用户主目录（expand home）；~foo（非 ~/ 前缀）不展开，
// 按字面返回。用户主目录不可得时原样返回。
func ExpandHome(p string) string {
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
		return p
	}
	if len(p) >= 2 && p[0] == '~' && (p[1] == '/' || p[1] == '\\') {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// Clean 返回路径的词法净化结果（clean path），等价于 filepath.Clean。
func Clean(p string) string {
	return filepath.Clean(p)
}

// ResolveDir 解析 CLI 目录字符串（resolve dir，历史语义）：先展开 ~ 前缀，绝对路径 Clean 原样，
// 其余 Join(base, raw) 后 Clean（允许 ../ 跳出 base）。raw 为空返回空；
// base 为空时相对路径按字面 Clean 后返回；不接受 !/ 前缀。
func ResolveDir(raw, base string) string {
	if raw == "" {
		return ""
	}
	s := ExpandHome(raw)
	if filepath.IsAbs(s) {
		return filepath.Clean(s)
	}
	return filepath.Clean(filepath.Join(base, s))
}

// SanitizeInstance 清洗 instance id（sanitize instance）：仅保留字母/数字/-/_/.，
// 其余替换为 _；空值或平凡值（"."、".."）→ ""。
func SanitizeInstance(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" || out == "." || out == ".." {
		return ""
	}
	return out
}

// TrimTempPrefix 识别 !/ 或 !\ 前缀（temp prefix）并返回其后的相对部分（去掉前导分隔符）。
func TrimTempPrefix(raw string) (string, bool) {
	if strings.HasPrefix(raw, "!/") || strings.HasPrefix(raw, `!\`) {
		return strings.TrimLeft(raw[2:], `/\`), true
	}
	return "", false
}

// JoinUnderRoot 把相对部分接到根下（join under root）；`..` 越出根（Clean 后不再以根为前缀）
// → ok=false，拒绝 `!/../../x` 之类的穿越。
func JoinUnderRoot(root, rel string) (string, bool) {
	root = filepath.Clean(root)
	joined := filepath.Clean(filepath.Join(root, rel))
	if joined != root && !strings.HasPrefix(joined, root+string(filepath.Separator)) {
		return "", false
	}
	return joined, true
}

// Resolve 是路径解析的唯一入口（resolve path，R-11 严格语义），tempRoot 由调用方传入
// （替代主仓的进程级临时根缓存）。规则顺序：
//
//  1. raw == ""            → ("", "")（空值交给调用方做必填校验）
//  2. !/ 或 !\ 前缀        → <tempRoot>/...；tempRoot 为空 → ("", ErrNoInstance)；
//     `..` 越出 tempRoot → ("", InvalidPathMessage(raw))
//  3. ~ / ~/x / ~\x        → 展开用户主目录（ExpandHome；~foo 不展开）
//  4. filepath.IsAbs       → filepath.Clean 原样
//  5. 其余：base != ""     → filepath.Clean(Join(base, raw))（仅供 CLI 参数解析）；
//     base == ""           → ("", InvalidPathMessage(raw))（相对路径拒绝）
//
// 返回 (解析后路径, 错误消息)；错误消息非空表示不合规。
func Resolve(tempRoot, raw, base string) (string, string) {
	if raw == "" {
		return "", ""
	}
	if rest, ok := TrimTempPrefix(raw); ok {
		if tempRoot == "" {
			return "", ErrNoInstance
		}
		p, ok := JoinUnderRoot(tempRoot, rest)
		if !ok {
			return "", InvalidPathMessage(raw)
		}
		return p, ""
	}
	s := ExpandHome(raw)
	if filepath.IsAbs(s) {
		return filepath.Clean(s), ""
	}
	if base != "" {
		return filepath.Clean(filepath.Join(base, s)), ""
	}
	return "", InvalidPathMessage(raw)
}

// InvalidPathMessage 构造路径不合规的统一错误消息（invalid path message，单一实现，
// 含原值 + 允许的三种前缀写法与示例）。文案与主仓 paths.InvalidPathMessage 逐字一致。
func InvalidPathMessage(raw string) string {
	return "路径必须是绝对路径、以 ~/ 开头的用户目录、或以 !/ 开头的临时目录：" + raw +
		"（例：C:\\work\\proj\\src\\main.py、~/data/x.txt、!/tmp.csv；DSL 内可用 {{env.CHONKPILOT_WORKDIR}} 拼项目内路径）"
}

// Within 判定 p 是否等于 root 或落在 root 之内（within root，含 root 自身）：
// 先 Clean 再用 filepath.Rel 归一，`..` 开头或绝对结果（越界）→ false。
func Within(root, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// Same 判定两个路径是否指向同一位置（same path）：Clean 后做大小写不敏感比较
// （strings.EqualFold），适配 Windows 大小写不敏感的盘符/目录名。
func Same(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// isFilePath 判定是否为可展开的文件路径（排除 `db://`、`http://` 等带 scheme 的引用）。
func isFilePath(p string) bool {
	return !strings.Contains(p, "://")
}

// ToLogical 把绝对路径归一为落库用逻辑路径（to logical，相对 workdir、斜杠归一）：
//   - 空串 / 带 scheme（`db://` 等）/ workdir 为空 → 原样；
//   - 非绝对（已是逻辑相对路径）→ 斜杠归一后原样；
//   - workdir 内（含 workdir 本身）→ 相对 workdir 的斜杠路径（workdir 本身 → ""）；
//   - workdir 之外（`..` 越界）→ 原样绝对路径（不产出 `../` 逻辑路径）。
func ToLogical(workdir, p string) string {
	if p == "" || workdir == "" || !isFilePath(p) {
		return p
	}
	if !filepath.IsAbs(p) {
		return filepath.ToSlash(p)
	}
	rel, err := filepath.Rel(filepath.Clean(workdir), filepath.Clean(p))
	if err != nil {
		return p
	}
	if rel == "." {
		return ""
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p
	}
	return filepath.ToSlash(rel)
}

// FromLogical 把落库逻辑路径还原为绝对路径（from logical，展开 workdir）：
//   - 空串 / 带 scheme（`db://` 等）→ 原样；
//   - 绝对路径（旧数据 / workdir 外）→ 原样；
//   - 相对路径 → Join(workdir, rel)（workdir 为空 → 原样）。
func FromLogical(workdir, p string) string {
	if p == "" || !isFilePath(p) {
		return p
	}
	if filepath.IsAbs(p) {
		return p
	}
	if workdir == "" {
		return p
	}
	return filepath.Join(workdir, filepath.FromSlash(p))
}
