package bus

import (
	"context"
	"testing"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// 未注入 Registry 时行为完全不变（未知主题照常派发、无错误）。
func TestNoRegistryBehaviorUnchanged(t *testing.T) {
	b, err := New(Options{Prefix: "chonk."})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := b.Publish("anything-at-all", nil); err != nil {
		t.Fatalf("未注入注册表时 Publish 应放行: %v", err)
	}
	v := b.Emit(context.Background(), "also-unknown", nil).Wait()
	if v.Err() != nil {
		t.Fatalf("未注入注册表时 Emit 应无错误: %v", v.Err())
	}
}

// 注入 Registry：sealed 后未知主题 Emit 收集错误、Publish 返回错误；已知主题正常。
func TestRegistrySealedBlocksUnknownTopics(t *testing.T) {
	reg := topics.NewRegistry(topics.Spec{Topic: "known-topic", Scope: topics.ScopeGlobal})
	b, err := New(Options{Prefix: "chonk.", Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if errs := reg.Seal(); len(errs) != 0 {
		t.Fatalf("Seal errors = %v", errs)
	}

	v := b.Emit(context.Background(), "unknown-topic", nil).Wait()
	if v.Err() == nil {
		t.Fatal("sealed 后 Emit 未知主题应收集错误")
	}
	if err := b.Publish("unknown-topic", nil); err == nil {
		t.Fatal("sealed 后 Publish 未知主题应返回错误")
	}

	got := make(chan string, 1)
	if _, err := b.On("known-topic", 0, func(_ context.Context, subject string, _ *Value) error {
		got <- subject
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	v = b.Emit(context.Background(), "known-topic", nil).Wait()
	if v.Err() != nil {
		t.Fatalf("已知主题应正常派发: %v", v.Err())
	}
	if s := <-got; s != "known-topic" {
		t.Fatalf("handler subject = %q", s)
	}
	if err := b.Publish("known-topic", nil); err != nil {
		t.Fatalf("已知主题 Publish 应成功: %v", err)
	}
}

// On / Subscribe 的订阅进入注册表；Unsubscribe 后移除（不校验存在性）。
func TestRegistryTracksAndRemovesSubscriptions(t *testing.T) {
	reg := topics.NewRegistry()
	b, err := New(Options{Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	sub, err := b.On("unknown-v2", 0, func(context.Context, string, *Value) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if errs := reg.Seal(); len(errs) != 1 {
		t.Fatalf("Seal errors = %v，期望 1（未知精确订阅）", errs)
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if errs := reg.ValidateSubscriptions(); len(errs) != 0 {
		t.Fatalf("退订后 errors = %v", errs)
	}

	// v1 Subscribe 同样只登记一次。
	if _, err := b.Subscribe("unknown-v1", func(string, []byte) {}); err != nil {
		t.Fatal(err)
	}
	if errs := reg.ValidateSubscriptions(); len(errs) != 1 {
		t.Fatalf("v1 订阅 errors = %v，期望 1（不得重复登记）", errs)
	}
}

// Registry 记录的是相对主题（去掉总线前缀）。
func TestRegistrySubscriptionUsesRelativeSubject(t *testing.T) {
	reg := topics.NewRegistry(topics.Spec{Topic: "session-start", Scope: topics.ScopeInstance})
	b, err := New(Options{Prefix: "chonk.", Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if _, err := b.Subscribe("session-start", func(string, []byte) {}); err != nil {
		t.Fatal(err)
	}
	if errs := reg.Seal(); len(errs) != 0 {
		t.Fatalf("订阅应记录为相对主题（session-start）: %v", errs)
	}
}