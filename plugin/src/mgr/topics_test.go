package mgr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// manifest topics 缺省 scope 补 global（不校验，非法 scope 登记时再跳过）。
func TestManifestTopicsDefaultScope(t *testing.T) {
	var mf Manifest
	raw := `{"id":"demo","topics":[{"topic":"demo.a"},{"topic":"demo.b","scope":"workdir"}]}`
	if err := json.Unmarshal([]byte(raw), &mf); err != nil {
		t.Fatal(err)
	}
	normalizeManifest(&mf)
	if len(mf.Topics) != 2 {
		t.Fatalf("topics = %+v", mf.Topics)
	}
	if mf.Topics[0].Scope != "global" {
		t.Fatalf("缺省 scope = %q，期望 global", mf.Topics[0].Scope)
	}
	if mf.Topics[1].Scope != "workdir" {
		t.Fatalf("显式 scope = %q", mf.Topics[1].Scope)
	}
}

// 插件声明登记：owner=plugin:<id>；非法 scope / 冲突只跳过，不报错。
func TestRegisterPluginTopics(t *testing.T) {
	reg := topics.NewRegistry()
	m := &Manager{opts: Options{Topics: reg, Logf: func(string, ...any) {}}}

	// 预置一个其他 owner 的同名主题 → 插件声明应冲突跳过。
	if err := reg.Register(topics.Spec{Topic: "demo.conflict", Scope: topics.ScopeGlobal}, "plugin:other"); err != nil {
		t.Fatal(err)
	}
	m.registerPluginTopics("demo", []TopicDecl{
		{Topic: "demo.a", Scope: "instance"},
		{Topic: "demo.b", Scope: "workdir"},
		{Topic: "demo.bad", Scope: "nope"},
		{Topic: "demo.conflict", Scope: "global"},
	})

	e, ok := reg.Lookup("demo.a")
	if !ok || e.Owner != "plugin:demo" || e.Scope != topics.ScopeInstance {
		t.Fatalf("demo.a = %+v, %v", e, ok)
	}
	if e, ok := reg.Lookup("demo.b"); !ok || e.Scope != topics.ScopeWorkdir {
		t.Fatalf("demo.b = %+v, %v", e, ok)
	}
	if _, ok := reg.Lookup("demo.bad"); ok {
		t.Fatal("非法 scope 应被跳过")
	}
	if e, _ := reg.Lookup("demo.conflict"); e.Owner != "plugin:other" {
		t.Fatal("冲突时不得覆盖既有 owner")
	}
	if got := reg.OwnerTopics("plugin:demo"); len(got) != 2 {
		t.Fatalf("OwnerTopics = %v，期望 2", got)
	}
}

// 插件停用（销毁）时按 owner 清掉主题；订阅表不受影响；其他 owner 保留。
func TestStopPluginClearsPluginTopics(t *testing.T) {
	reg := topics.NewRegistry()
	m := &Manager{ctx: context.Background(), opts: Options{Topics: reg, Logf: func(string, ...any) {}}}
	m.registerPluginTopics("demo", []TopicDecl{{Topic: "demo.a", Scope: "global"}})
	if err := reg.Register(topics.Spec{Topic: "other.a", Scope: topics.ScopeGlobal}, "plugin:other"); err != nil {
		t.Fatal(err)
	}
	subID := reg.AddSubscription("demo.a") // 既有订阅在 topic 消失后应保留

	p := &Plugin{ID: "demo", Manifest: &Manifest{}}
	m.stopPlugin(p, true)

	if _, ok := reg.Lookup("demo.a"); ok {
		t.Fatal("插件停用后其 topic 未清理")
	}
	if _, ok := reg.Lookup("other.a"); !ok {
		t.Fatal("其他 owner 的 topic 被误删")
	}
	// 订阅仍保留：Seal 会报告 demo.a 未注册（证明订阅未被清理）。
	errs := reg.Seal()
	found := false
	for _, err := range errs {
		if err != nil && strings.Contains(err.Error(), "demo.a") {
			found = true
		}
	}
	if !found {
		t.Fatalf("既有订阅不应被清理（Seal errors = %v）", errs)
	}
	reg.RemoveSubscription(subID)
}