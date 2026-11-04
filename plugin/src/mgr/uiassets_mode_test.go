package mgr

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAssetsDefaultBytes：未声明 ui.assets → bytes（旧插件零改动）。
func TestAssetsDefaultBytes(t *testing.T) {
	m := New(Options{})
	m.plugins["p"] = runningPlugin("p", "1.0.0")
	spec, ok := m.Assets("p")
	if !ok || spec.Mode != "bytes" {
		t.Fatalf("Assets=%+v ok=%v want mode=bytes", spec, ok)
	}
	if _, ok := m.Assets("ghost"); ok {
		t.Fatalf("未登记插件应 ok=false")
	}
}

// TestUIAssetDirMode：dir 模式宿主直读磁盘，且插件未就绪也能取（不经桥）。
func TestUIAssetDirMode(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "webui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "webui", "index.html"), []byte("<html>py</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	m := New(Options{RequestPlugin: func(context.Context, string, string, any) (any, error) {
		calls++
		return nil, os.ErrNotExist
	}})
	p := runningPlugin("demo-python", "1.0.0")
	p.Root = root
	p.status = StatusDiscovered // 未就绪：dir 模式不应依赖桥
	p.Manifest.UI.Assets = &UIAssets{Mode: "dir", Root: "webui"}
	m.plugins["demo-python"] = p

	data, found, err := m.UIAsset(context.Background(), "demo-python", "index.html")
	if err != nil || !found {
		t.Fatalf("dir 模式取资源: found=%v err=%v", found, err)
	}
	if string(data) != "<html>py</html>" {
		t.Fatalf("data=%q", string(data))
	}
	if calls != 0 {
		t.Fatalf("dir 模式不应调桥，实际 %d 次", calls)
	}
	// 未命中 → found=false
	if _, found, _ := m.UIAsset(context.Background(), "demo-python", "nope.html"); found {
		t.Fatalf("未命中应 found=false")
	}
	// 越权（Clean 后逃出 root）→ 未命中/错误，绝不读到 root 外文件
	outside := filepath.Join(filepath.Dir(root), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, found, _ := m.UIAsset(context.Background(), "demo-python", "../secret.txt"); found {
		t.Fatalf("越权读取应失败，实际 data=%q", string(data))
	}
}

// TestValidateAssetsRoot：dir 的 root 必须是插件目录内的相对子路径。
func TestValidateAssetsRoot(t *testing.T) {
	good := []string{"webui", "webui/pages", "assets"}
	for _, r := range good {
		if err := validateAssetsRoot(r); err != nil {
			t.Fatalf("root=%q 应通过: %v", r, err)
		}
	}
	bad := []string{"", "..", "../webui", "webui/../../x", `C:\webui`, "/abs/webui", `webui\pages`}
	for _, r := range bad {
		if err := validateAssetsRoot(r); err == nil {
			t.Fatalf("root=%q 应被拒绝", r)
		}
	}
}

// TestUIAssetVersionDir：dir 模式版本分量追加 root 的 mtime+size（开发期改文件即失效）。
func TestUIAssetVersionDir(t *testing.T) {
	root := t.TempDir()
	webui := filepath.Join(root, "webui")
	if err := os.MkdirAll(webui, 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(Options{})
	p := runningPlugin("demo-python", "1.0.0")
	p.Root = root
	p.Manifest.UI.Assets = &UIAssets{Mode: "dir", Root: "webui"}
	m.plugins["demo-python"] = p
	base := m.UIAssetVersion("demo-python")
	if !strings.HasPrefix(base, "1.0.0#0#") {
		t.Fatalf("dir 版本分量应带 mtime+size: %q", base)
	}
}

// TestUIAssetResponseResource：插件单次响应声明 mode=resource → 走 exe 资源（非 PE → 未命中）。
func TestUIAssetResponseResource(t *testing.T) {
	m := New(Options{RequestPlugin: func(context.Context, string, string, any) (any, error) {
		return map[string]any{"mode": "resource", "resource_id": "101", "size": 0}, nil
	}})
	p := runningPlugin("demo", "1.0.0")
	p.Root = t.TempDir()
	p.Meta.Cmd = []byte(`"demo.exe"`) // 文件不存在 → 资源读取失败
	m.plugins["demo"] = p
	if _, found, err := m.UIAsset(context.Background(), "demo", "a.html"); found || err == nil {
		t.Fatalf("非 PE/不存在 exe 应未命中且有 err: found=%v err=%v", found, err)
	}
}
