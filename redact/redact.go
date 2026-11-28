package redact

import "strings"

// Mask 返回密钥回显掩码：先 TrimSpace；空 → ""；长度 <= 8 → "****"；
// 否则保留前 4 字符 + "****" + 后 4 字符。
// English keyword: mask secret for echo.
func Mask(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "****" + s[len(s)-4:]
}

// IsSecretName 判定名字是否属于密钥类（大小写不敏感的子串匹配）：
// api_key / api-key / apikey / token / secret / password / passwd / authorization / credential。
// English keyword: secret name detection, case-insensitive substring.
func IsSecretName(name string) bool {
	n := strings.ToLower(name)
	for _, kw := range [...]string{
		"api_key",
		"api-key",
		"apikey",
		"token",
		"secret",
		"password",
		"passwd",
		"authorization",
		"credential",
	} {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

// Text 把文本 s 中出现的 secret 原文替换为 "***"：长度 < 3 的 secret（含空串）跳过，
// 按传入顺序逐个替换。
// English keyword: redact secrets in text.
func Text(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) < 3 {
			continue
		}
		s = strings.ReplaceAll(s, sec, "***")
	}
	return s
}
