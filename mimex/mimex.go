package mimex

import "strings"

// OctetStream 是未知类型的回落 MIME（fallback mime）。
const OctetStream = "application/octet-stream"

// ByExt 按扩展名推断 MIME（mime by extension）：扩展名带不带前导点均可、大小写不敏感；
// 空与未知扩展名 → "application/octet-stream"。映射表与宿主 fileserver 一致。
func ByExt(ext string) string {
	e := strings.ToLower(strings.TrimSpace(ext))
	if e == "" {
		return OctetStream
	}
	if !strings.HasPrefix(e, ".") {
		e = "." + e
	}
	switch e {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".xml":
		return "application/xml; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".svg":
		return "image/svg+xml"
	case ".pdf":
		return "application/pdf"
	case ".txt":
		return "text/plain; charset=utf-8"
	default:
		return OctetStream
	}
}

// IsText 判定 MIME 是否为文本类型（is text mime）：text/ 前缀、若干 application 文本类型，
// 以及 +json / +xml 结构化后缀。判定口径与 contractmd.IsTextMime 一致（不做参数裁剪）。
func IsText(mime string) bool {
	if strings.HasPrefix(mime, "text/") {
		return true
	}
	switch mime {
	case "application/json", "application/xml", "application/yaml", "application/toml", "application/javascript":
		return true
	}
	return strings.HasSuffix(mime, "+json") || strings.HasSuffix(mime, "+xml")
}
