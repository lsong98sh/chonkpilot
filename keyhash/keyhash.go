package keyhash

import (
	"crypto/sha1"
	"encoding/hex"
)

// SHA1Hex 返回字符串 sha1 的完整十六进制摘要（sha1 hex，40 个 hex 字符）。
func SHA1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SHA1Short 返回 sha1 摘要前 n 字节的十六进制（sha1 short hash，2*n 个 hex 字符）：
// n <= 0 → ""；n > 20 → 按 20（sha1.Size）处理。n == 8 即 codegraph manifestKeyOf 口径。
func SHA1Short(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n > sha1.Size {
		n = sha1.Size
	}
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:n])
}
