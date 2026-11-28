package bridge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// PLUGIN-INSTANCE-1：`plugin.publish` 的可选 `instance_id` 透传到宿主（定向投递的入口）。
// 61 口径：该字段**只增可选**——缺省时宿主收到空串（= 广播，载荷逐字节等价旧口径）。
func TestPluginPublishInstanceID(t *testing.T) {
	type got struct {
		pluginID, instanceID, topic string
		payload                     json.RawMessage
	}
	var last got
	var calls int
	srv := New(Options{})
	srv.SetPluginHooks(PluginHooks{
		Publish: func(pluginID, instanceID, topic string, payload json.RawMessage) {
			calls++
			last = got{pluginID, instanceID, topic, payload}
		},
	})
	sess := &Session{srv: srv, pluginID: "com.example.bot"}

	// ① 有值 → 定向
	args := json.RawMessage(`{"topic":"plugin-event","instance_id":"win-1","payload":{"progress":3}}`)
	if _, err := handlePublish(context.Background(), sess, args); err != nil {
		t.Fatalf("publish targeted: %v", err)
	}
	if calls != 1 || last.pluginID != "com.example.bot" || last.instanceID != "win-1" ||
		last.topic != "plugin-event" || string(last.payload) != `{"progress":3}` {
		t.Fatalf("targeted publish mismatch: %+v", last)
	}

	// ② 缺省 → 广播（instanceID 空）
	args = json.RawMessage(`{"topic":"plugin-event","payload":{}}`)
	if _, err := handlePublish(context.Background(), sess, args); err != nil {
		t.Fatalf("publish broadcast: %v", err)
	}
	if calls != 2 || last.instanceID != "" {
		t.Fatalf("broadcast publish must carry empty instanceID: %+v", last)
	}

	// ③ 非白名单 topic → 拒绝，且不触达宿主
	args = json.RawMessage(`{"topic":"session-receive","instance_id":"win-1","payload":{}}`)
	_, err := handlePublish(context.Background(), sess, args)
	if err == nil || !strings.Contains(err.Error(), CodePermissionDenied) {
		t.Fatalf("non-whitelisted topic must be denied, got %v", err)
	}
	if calls != 2 {
		t.Fatalf("denied publish must not reach host, calls=%d", calls)
	}
}
