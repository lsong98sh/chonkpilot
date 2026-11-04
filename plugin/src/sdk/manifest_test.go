package pluginsdk

import (
	"os"
	"path/filepath"
	"testing"
)

// PLUGIN-LOAD-1 D12：完整 manifest 由插件自读 —— 优先 manifest.json；
// 极简 plugin.json（无 schema）不是完整 manifest，必须跳过；旧布局（plugin.json 含 schema）兼容。
func TestLoadManifestRaw(t *testing.T) {
	root := t.TempDir()
	t.Setenv(EnvRoot, root)

	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 只有极简 plugin.json → 不当作完整 manifest。
	write("plugin.json", `{"id":"demo","cmd":["demo.exe"]}`)
	if raw, mf := loadManifestRaw(); raw != nil || mf != nil {
		t.Fatalf("极简 plugin.json 不应被当作完整 manifest: %v %v", raw, mf)
	}

	// manifest.json 优先。
	write("manifest.json", `{"schema":"chonkpilot.plugin/v1","id":"demo","version":"2.0.0"}`)
	if _, mf := loadManifestRaw(); mf == nil || mf.Version != "2.0.0" {
		t.Fatalf("应读到 manifest.json: %+v", mf)
	}

	// 删除 manifest.json → 回落到旧布局（plugin.json 含 schema）。
	if err := os.Remove(filepath.Join(root, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	write("plugin.json", `{"schema":"chonkpilot.plugin/v1","id":"demo","version":"1.0.0"}`)
	if _, mf := loadManifestRaw(); mf == nil || mf.Version != "1.0.0" {
		t.Fatalf("旧布局 plugin.json 应兼容: %+v", mf)
	}
}
