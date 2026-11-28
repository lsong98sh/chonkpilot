// ui.go —— 插件自持 webui 资源（PLUGIN-UI-1）。
//
// 宿主经 `plugin/v1/ui.asset.get` 读取本插件 embed 的静态文件（`/plugins/todo/...`）。
// 产物目录不带 webui/：唯一源 = 本插件源码 `webui/`（`//go:embed all:webui`）。
package main

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

const uiAssetRoot = "webui"

// uiAssetGet 实现 `plugin/v1/ui.asset.get`：入参 `{path}`，返回 `{data, size}`。
// 越界路径 → invalid_path；未命中 → not_found（宿主按 404 处理）。
func uiAssetGet(_ context.Context, payload map[string]any) (any, error) {
	raw, _ := payload["path"].(string)
	rel, ok := normalizeUIAssetPath(raw)
	if !ok {
		return nil, fmt.Errorf("invalid_path: %q", raw)
	}
	b, err := fs.ReadFile(webuiFS, uiAssetRoot+"/"+rel)
	if err != nil {
		return nil, fmt.Errorf("not_found: %s", rel)
	}
	return map[string]any{"data": b, "size": len(b)}, nil
}

// normalizeUIAssetPath 只放行 webui/ 下的相对路径（无 .. / 反斜杠 / 盘符）。
func normalizeUIAssetPath(p string) (string, bool) {
	s := strings.TrimSpace(p)
	if s == "" || strings.ContainsAny(s, `\:`) || strings.HasPrefix(s, "/") {
		return "", false
	}
	s = strings.TrimPrefix(s, uiAssetRoot+"/")
	if s == "" || s == "." || strings.HasPrefix(s, "/") || strings.Contains(s, "..") {
		return "", false
	}
	clean := path.Clean(s)
	if clean != s || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}
