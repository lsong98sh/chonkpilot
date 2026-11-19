package topics

import (
	"strings"
	"testing"
)

func TestBuiltinSpecsAndControlTopics(t *testing.T) {
	r := NewRegistry(BuiltinSpecs...)
	if len(BuiltinSpecs) == 0 {
		t.Fatal("BuiltinSpecs 不得为空（应由 genmsg 生成）")
	}
	// 契约全集应在启动时全部预注册（owner=builtin）。
	for _, s := range BuiltinSpecs {
		e, ok := r.Lookup(s.Topic)
		if !ok {
			t.Fatalf("内置主题未注册: %s", s.Topic)
		}
		if e.Owner != OwnerBuiltin {
			t.Fatalf("%s owner = %q，期望 builtin", s.Topic, e.Owner)
		}
	}
	// 注册表登记的是实际总线主题（schema `busTopic` 优先）：llm-start → session-start、
	// llm-inbox-add → inbox-add 等必须存在，避免 Seal 对真实订阅误报。
	for _, topic := range []string{"session-start", "session-send", "session-cancel", "inbox-add", "inbox-list", "server-starting", "llm.test-connection", "config.suggest"} {
		if _, ok := r.Lookup(topic); !ok {
			t.Fatalf("实际总线主题未预注册: %s", topic)
		}
	}
	// 控制主题由 Registry 内置（owner=system，scope=global，不可反注册）。
	controlTopics := []string{
		TopicRegister, TopicUnregister, TopicSeal,
		TopicRegistered, TopicUnregistered, TopicRegisterError, TopicValidation,
	}
	for _, topic := range controlTopics {
		e, ok := r.Lookup(topic)
		if !ok {
			t.Fatalf("控制主题未内置: %s", topic)
		}
		if e.Owner != OwnerSystem || e.Scope != ScopeGlobal {
			t.Fatalf("%s = %+v，期望 owner=system scope=global", topic, e)
		}
	}
	if got, want := len(r.List()), len(BuiltinSpecs)+len(controlTopics); got != want {
		t.Fatalf("List = %d，期望 %d（BuiltinSpecs + 控制主题）", got, want)
	}
}

func TestRegisterValidation(t *testing.T) {
	r := NewRegistry()
	cases := []struct {
		name string
		spec Spec
	}{
		{"空 topic", Spec{Topic: "", Scope: ScopeGlobal}},
		{"星号通配", Spec{Topic: "a.*", Scope: ScopeGlobal}},
		{"大于号通配", Spec{Topic: "a.>", Scope: ScopeGlobal}},
		{"空 scope", Spec{Topic: "a", Scope: ""}},
		{"非法 scope", Spec{Topic: "a", Scope: "device"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := r.Register(tc.spec, "test"); err == nil {
				t.Fatalf("Register(%+v) 应失败", tc.spec)
			}
		})
	}
}

func TestRegisterIdempotentAndConflict(t *testing.T) {
	r := NewRegistry()
	spec := Spec{Topic: "plugin.codegraph.index", Scope: ScopeWorkdir}
	if err := r.Register(spec, "plugin:codegraph"); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(spec, "plugin:codegraph"); err != nil {
		t.Fatalf("同 owner + 同 spec 应幂等: %v", err)
	}
	if err := r.Register(spec, "plugin:other"); err == nil {
		t.Fatal("不同 owner 应冲突")
	}
	if err := r.Register(Spec{Topic: spec.Topic, Scope: ScopeGlobal}, "plugin:codegraph"); err == nil {
		t.Fatal("同 owner 不同 spec 应报错")
	}
	e, ok := r.Lookup(spec.Topic)
	if !ok || e.Owner != "plugin:codegraph" || e.Scope != ScopeWorkdir {
		t.Fatalf("Lookup = %+v, %v", e, ok)
	}
	// 内置主题不可被普通 owner 覆盖。
	if err := r.Register(Spec{Topic: TopicRegister, Scope: ScopeGlobal}, "plugin:other"); err == nil {
		t.Fatal("内置控制主题不可覆盖")
	}
}

func TestUnregisterOwnership(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(Spec{Topic: "t.one", Scope: ScopeGlobal}, "plugin:a"); err != nil {
		t.Fatal(err)
	}
	if err := r.Unregister("t.one", "plugin:b"); err == nil {
		t.Fatal("非注册 owner 不应能反注册")
	}
	if err := r.Unregister("t.missing", "plugin:a"); err == nil {
		t.Fatal("未注册主题应报错")
	}
	if err := r.Unregister(TopicRegister, OwnerSystem); err == nil {
		t.Fatal("内置主题不可反注册（即使 owner=system）")
	}
	if err := r.Unregister("t.one", "plugin:a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Lookup("t.one"); ok {
		t.Fatal("反注册后仍可查到")
	}
}

func TestUnregisterOwner(t *testing.T) {
	r := NewRegistry()
	for _, topic := range []string{"a.one", "a.two"} {
		if err := r.Register(Spec{Topic: topic, Scope: ScopeInstance}, "plugin:a"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Register(Spec{Topic: "b.one", Scope: ScopeInstance}, "plugin:b"); err != nil {
		t.Fatal(err)
	}
	if n := r.UnregisterOwner("plugin:a"); n != 2 {
		t.Fatalf("UnregisterOwner = %d，期望 2", n)
	}
	if _, ok := r.Lookup("a.one"); ok {
		t.Fatal("a.one 未清理")
	}
	if _, ok := r.Lookup("b.one"); !ok {
		t.Fatal("b.one 不应被清理")
	}
	if got := r.OwnerTopics("plugin:b"); len(got) != 1 || got[0] != "b.one" {
		t.Fatalf("OwnerTopics = %v", got)
	}
	// 内置主题不受 UnregisterOwner 影响（本测试未预注册 BuiltinSpecs，故 builtin 项为 0）。
	if n := r.UnregisterOwner(OwnerBuiltin); n != 0 {
		t.Fatalf("UnregisterOwner(builtin) = %d，期望 0", n)
	}
	if _, ok := r.Lookup(TopicSeal); !ok {
		t.Fatal("控制主题被误删")
	}
}

func TestAllowPublishBeforeAndAfterSeal(t *testing.T) {
	r := NewRegistry(Spec{Topic: "known-topic", Scope: ScopeGlobal})
	if err := r.AllowPublish("unknown-topic"); err != nil {
		t.Fatalf("未 sealed 时应放行: %v", err)
	}
	if errs := r.Seal(); len(errs) != 0 {
		t.Fatalf("Seal errors = %v", errs)
	}
	if !r.Sealed() {
		t.Fatal("Sealed() = false")
	}
	if err := r.AllowPublish("unknown-topic"); err == nil {
		t.Fatal("sealed 后未注册主题应报错")
	}
	if err := r.AllowPublish("known-topic"); err != nil {
		t.Fatalf("已注册主题应放行: %v", err)
	}
}

func TestValidateSubscriptions(t *testing.T) {
	r := NewRegistry(Spec{Topic: "a.b", Scope: ScopeGlobal})
	r.AddSubscription("a.b") // 精确且已注册 → ok
	r.AddSubscription("a.*") // 通配且命中 → ok
	r.AddSubscription("zzz") // 精确未注册 → error
	r.AddSubscription("zzz") // 重复 → 仅报一次
	r.AddSubscription("x.*") // 通配无命中 → error
	r.AddSubscription("")    // 空 → error
	r.AddSubscription("a..b")
	r.AddSubscription("a.>.b") // > 非最后一段 → error

	errs := r.ValidateSubscriptions()
	if len(errs) != 5 {
		t.Fatalf("errors = %d，期望 5: %v", len(errs), errs)
	}
	for _, want := range []string{"zzz", "x.*", "a..b", "a.>.b"} {
		found := false
		for _, err := range errs {
			if strings.Contains(err.Error(), want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("错误列表缺少 pattern %q: %v", want, errs)
		}
	}
}

func TestSubscriptionSurvivesTopicUnregisterAndReregister(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(Spec{Topic: "plugin.topic", Scope: ScopeInstance}, "plugin:x"); err != nil {
		t.Fatal(err)
	}
	r.AddSubscription("plugin.topic")
	if errs := r.Seal(); len(errs) != 0 {
		t.Fatalf("Seal errors = %v", errs)
	}
	// 插件销毁：topic 消失，但订阅保留；发布被拒。
	if err := r.Unregister("plugin.topic", "plugin:x"); err != nil {
		t.Fatal(err)
	}
	if err := r.AllowPublish("plugin.topic"); err == nil {
		t.Fatal("反注册后发布应报错")
	}
	// 重新注册：投递恢复，订阅仍在（再次 Seal 无错误）。
	if err := r.Register(Spec{Topic: "plugin.topic", Scope: ScopeInstance}, "plugin:x"); err != nil {
		t.Fatal(err)
	}
	if err := r.AllowPublish("plugin.topic"); err != nil {
		t.Fatalf("重注册后应放行: %v", err)
	}
	if errs := r.Seal(); len(errs) != 0 {
		t.Fatalf("订阅未保留或校验异常: %v", errs)
	}
}

func TestRemoveSubscription(t *testing.T) {
	r := NewRegistry()
	id := r.AddSubscription("never-registered")
	if errs := r.Seal(); len(errs) != 1 {
		t.Fatalf("Seal errors = %v，期望 1", errs)
	}
	r.RemoveSubscription(id)
	if errs := r.Seal(); len(errs) != 0 {
		t.Fatalf("移除订阅后 Seal errors = %v", errs)
	}
}
