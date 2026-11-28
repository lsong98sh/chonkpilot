package mgr

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

// PLUGIN-INSTANCE-1：`plugin.publish{instance_id}` → 广播载荷**顶层**带该值（GUI 桥按精确相等过滤）；
// 不带 → 无该键（逐字节等价旧口径，广播给所有窗口）。
func TestPublishUIEventInstanceID(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()

	var got map[string]any
	sub, err := bus.On(TopicUIEvent, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if err := json.Unmarshal(v.Payload, &m); err == nil {
			got = m
		}
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	m := New(Options{Bus: bus})
	wait := func() map[string]any {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if got != nil {
				return got
			}
			time.Sleep(5 * time.Millisecond)
		}
		return got
	}

	// ① 定向：顶层 instance_id = 目标窗口
	m.publishUIEvent("codegraph", "win-1", TopicUIEvent, json.RawMessage(`{"progress":3}`))
	first := wait()
	if first == nil || first["instance_id"] != "win-1" || first["id"] != "codegraph" || first["topic"] != TopicUIEvent {
		t.Fatalf("targeted payload = %#v", first)
	}

	// ② 缺省：无 instance_id 键（广播）
	got = nil
	m.publishUIEvent("codegraph", "", TopicUIEvent, json.RawMessage(`{"progress":4}`))
	second := wait()
	if second == nil {
		t.Fatal("broadcast payload not received")
	}
	if _, ok := second["instance_id"]; ok {
		t.Fatalf("broadcast payload must not carry instance_id: %#v", second)
	}
	if second["id"] != "codegraph" {
		t.Fatalf("broadcast id = %#v", second["id"])
	}
}
