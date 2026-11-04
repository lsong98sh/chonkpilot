package bridge

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	msgkeys "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// G-82①：prjusr 层插件配置 —— 键强制前缀 `plugins.<id>.prjusr.`，读侧只回自身子树。
func TestConfigPrjUsrCapability(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()

	fakeKVResponder(t, bus, msgkeys.TopicDataPrjConfigLoad, map[string]any{"data": "go,ts"})
	fakeKVResponder(t, bus, msgkeys.TopicDataPrjConfigSave, map[string]any{"ok": true})
	fakeKVResponder(t, bus, msgkeys.TopicDataPrjConfigDelete, map[string]any{"ok": true})
	fakeKVResponder(t, bus, msgkeys.TopicDataPrjConfigList, map[string]any{"list": map[string]any{
		"plugins.codegraph.prjusr.exts":     "go,ts",
		"plugins.codegraph.prjusr.skip-dir": "tmp",
		"plugins.codegraph.exts":            "rs",   // prj 层（团队共享）不返回
		"plugins.history.prjusr.x":          "y",    // 别家插件不返回
		"theme":                             "dark", // 普通键不返回
	}})
	saved := captureRequest(t, bus, msgkeys.TopicDataPrjConfigSave)
	deleted := captureRequest(t, bus, msgkeys.TopicDataPrjConfigDelete)

	reg := NewRegistry()
	registerMQCapabilities(reg, bus)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess := newUserConfigTestSession("codegraph")

	// load 无键 → 只回自身 prjusr 子树（字段名已剥前缀）
	h, _ := reg.Lookup("plugin/v1/config.prjusr.load")
	res, err := h(ctx, sess, json.RawMessage(`{"instance_id":"ins-1"}`))
	if err != nil {
		t.Fatalf("config.prjusr.load: %v", err)
	}
	got, _ := res.(map[string]any)["data"].(map[string]any)
	if len(got) != 2 || got["exts"] != "go,ts" || got["skip-dir"] != "tmp" {
		t.Fatalf("load 应只回自身 2 个字段，实际 %+v（原始应答 %#v）", got, res)
	}

	// get 单键 → 值串
	h, _ = reg.Lookup("plugin/v1/config.prjusr.get")
	res, err = h(ctx, sess, json.RawMessage(`{"id":"exts"}`))
	if err != nil {
		t.Fatalf("config.prjusr.get: %v", err)
	}
	if v, _ := res.(map[string]any)["data"].(string); v != "go,ts" {
		t.Fatalf("get = %+v，期望 data=go,ts", res)
	}

	// get 无键 → 明确报错（与 project.get 同口径）
	if _, err := h(ctx, sess, json.RawMessage(`{}`)); err == nil {
		t.Fatal("get 无键应报错")
	}

	// set → 实际写入键带 `plugins.<id>.prjusr.` 前缀
	h, _ = reg.Lookup("plugin/v1/config.prjusr.set")
	if _, err = h(ctx, sess, json.RawMessage(`{"entries":{"exts":"go"}}`)); err != nil {
		t.Fatalf("config.prjusr.set: %v", err)
	}
	req := waitRequest(t, saved)
	data, _ := req["data"].(map[string]any)
	entries, _ := data["entries"].(map[string]any)
	if _, ok := entries["plugins.codegraph.prjusr.exts"]; !ok {
		t.Fatalf("set 载荷未带 prjusr 前缀：%+v", req)
	}

	// set 非法键（含 `..`）→ 整批拒绝
	if _, err = h(ctx, sess, json.RawMessage(`{"entries":{"a..b":"x"}}`)); err == nil {
		t.Fatal("非法键应被拒绝")
	}

	// delete → 实际删除键带前缀
	h, _ = reg.Lookup("plugin/v1/config.prjusr.delete")
	if _, err = h(ctx, sess, json.RawMessage(`{"id":"exts"}`)); err != nil {
		t.Fatalf("config.prjusr.delete: %v", err)
	}
	req = waitRequest(t, deleted)
	if id, _ := req["id"].(string); id != "plugins.codegraph.prjusr.exts" {
		t.Fatalf("delete 载荷 id = %q，期望带 prjusr 前缀", id)
	}
}

// captureRequest 记录某主题收到的**请求**载荷（忽略应答）。
func captureRequest(t *testing.T, bus mq.Bus, topic string) func() map[string]any {
	t.Helper()
	var last map[string]any
	_, err := bus.On(topic, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		if json.Unmarshal(v.Payload, &m) != nil {
			return nil
		}
		if _, isReply := m["ok"]; isReply {
			return nil
		}
		last = m
		return nil
	})
	if err != nil {
		t.Fatalf("订阅 %s: %v", topic, err)
	}
	return func() map[string]any { return last }
}

// waitRequest 等待请求载荷落定（EmitData 内部异步派发）。
func waitRequest(t *testing.T, get func() map[string]any) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m := get(); m != nil {
			return m
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("未捕获到请求载荷")
	return nil
}
