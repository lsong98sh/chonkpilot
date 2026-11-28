package pluginsdk

import "testing"

// manifest 由插件内嵌（Options.Manifest）后解析；SDK 不再读盘。
func TestParseManifestEmbedded(t *testing.T) {
	mf, err := parseManifest([]byte(`{"id":"demo","version":"2.0.0","ui":{"views":[{"id":"config","entry":"webui/config.html"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if mf.ID != "demo" || mf.Version != "2.0.0" || len(mf.UI.Views) != 1 || mf.UI.Views[0].ID != "config" {
		t.Fatalf("解析结果不符: %+v", mf)
	}
	if _, err := parseManifest([]byte(`{`)); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
}
