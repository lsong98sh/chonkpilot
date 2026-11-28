package namex

import (
	"path/filepath"
	"strings"
	"unicode"
)

// maxSanitizeLen 是 Sanitize 输出文件名的字节上限（超长时保留扩展名截断）。
const maxSanitizeLen = 180

// Base 取路径的最后一段（base name）：空串、"."、".." 一律返回空串。
func Base(name string) string {
	b := filepath.Base(name)
	if b == "." || b == ".." {
		return ""
	}
	return b
}

// ReplaceIllegal 把文件名中的非法字符替换为下划线（replace illegal chars）：
// 路径分隔符与 Windows 保留字符 \ / : * ? " < > | 以及控制字符 → '_'。
func ReplaceIllegal(name string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		if unicode.IsControl(r) {
			return '_'
		}
		return r
	}, name)
}

// EnsureExt 确保文件名带指定扩展名（ensure extension）：ext 自动补前导点；
// 已以该扩展名结尾（大小写不敏感）则原样返回；name 为空或 ext 为空时原样返回。
func EnsureExt(name, ext string) string {
	if name == "" || ext == "" {
		return name
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	if strings.EqualFold(filepath.Ext(name), ext) {
		return name
	}
	return name + ext
}

// SafeExt 返回安全的小写扩展名（含点，safe ext）：无扩展名 → ".bin"；
// allow 为空时返回该扩展名；allow 非空但未命中 → ".bin"。
func SafeExt(name string, allow map[string]bool) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return ".bin"
	}
	if len(allow) == 0 {
		return ext
	}
	if allow[ext] {
		return ext
	}
	return ".bin"
}

// Sanitize 严格净化文件名（sanitize filename），语义对齐 websearch.sanitizeFilename：
// 去首尾空白、非法字符 → '_'、丢弃控制字符、去首尾 "." 与空格；空 / "." / ".." → "";
// Windows 保留设备名（CON/PRN/AUX/NUL/COM1..COM9/LPT1..LPT9）加 "_" 前缀；
// 超过 180 字节时保留扩展名截断。
func Sanitize(name string) string {
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, name)
	name = strings.Trim(name, ". ")
	if name == "" || name == "." || name == ".." {
		return ""
	}
	base := strings.ToUpper(strings.TrimSuffix(name, filepath.Ext(name)))
	if isReservedDeviceName(base) {
		name = "_" + name
	}
	if len(name) > maxSanitizeLen {
		ext := filepath.Ext(name)
		if len(ext) >= maxSanitizeLen {
			name = name[:maxSanitizeLen]
		} else {
			name = name[:maxSanitizeLen-len(ext)] + ext
		}
	}
	return name
}

// isReservedDeviceName 判定是否 Windows 保留设备名（reserved device name）。
func isReservedDeviceName(base string) bool {
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// ExtAllowed 判定文件名扩展名是否在白名单内（ext allowed）：list 每项自动补前导点、
// 转小写、跳过空项；比较大小写不敏感。
func ExtAllowed(name string, list []string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, item := range list {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if !strings.HasPrefix(item, ".") {
			item = "." + item
		}
		if ext == item {
			return true
		}
	}
	return false
}
