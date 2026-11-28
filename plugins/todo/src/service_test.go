package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// fakeBridge 是宿主桥桩：只实现 get/set 两个能力方法，值保存在内存。
type fakeBridge struct {
	value    string
	gets     int
	sets     int
	lastInst string
	lastKeys []string
}

func (f *fakeBridge) Call(_ context.Context, method string, args any) (json.RawMessage, error) {
	m, ok := args.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("args 非 map: %T", args)
	}
	if inst, ok := m["instance_id"].(string); ok {
		f.lastInst = inst
	} else {
		f.lastInst = ""
	}
	switch method {
	case "plugin/v1/config.prjusr.get":
		if got := m["id"]; got != storageField {
			return nil, fmt.Errorf("get id=%v want %q", got, storageField)
		}
		f.gets++
		return json.Marshal(map[string]any{"data": f.value})
	case "plugin/v1/config.prjusr.set":
		entries, ok := m["entries"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("entries 非 map: %T", m["entries"])
		}
		v, ok := entries[storageField].(string)
		if !ok {
			return nil, fmt.Errorf("entries[%s] 非字符串: %T", storageField, entries[storageField])
		}
		f.value = v
		f.sets++
		f.lastKeys = f.lastKeys[:0]
		for k := range entries {
			f.lastKeys = append(f.lastKeys, k)
		}
		return json.Marshal(map[string]any{"ok": true})
	default:
		return nil, fmt.Errorf("unexpected method: %s", method)
	}
}

func newTestService(f *fakeBridge) *Service {
	now := fixedNow
	return NewService(&prjUsrStore{call: f}, func() int64 {
		now += 1
		return now
	})
}

// TestServiceAddPersistsOldShape：新增后写回 prjusr 的仍是旧形状（JSON 字符串数组 + 5 字段）。
func TestServiceAddPersistsOldShape(t *testing.T) {
	bridge := &fakeBridge{}
	svc := newTestService(bridge)
	ctx := context.Background()

	res, err := svc.Add(ctx, "gui-1", "  buy milk  ")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !res.Changed || res.Item == nil || res.Item.Text != "buy milk" || res.Total != 1 {
		t.Fatalf("Add result=%+v", res)
	}
	if bridge.sets != 1 || bridge.lastInst != "gui-1" {
		t.Fatalf("写入次数=%d inst=%q（prjusr 必须带窗口实例）", bridge.sets, bridge.lastInst)
	}
	if len(bridge.lastKeys) != 1 || bridge.lastKeys[0] != storageField {
		t.Fatalf("写入字段=%v want [%s]", bridge.lastKeys, storageField)
	}
	items := parseItems(bridge.value, fixedNow)
	if len(items) != 1 || items[0].Text != "buy milk" || items[0].Done {
		t.Fatalf("持久化内容=%s", bridge.value)
	}
	if !strings.Contains(bridge.value, `"createdAt"`) || !strings.Contains(bridge.value, `"updatedAt"`) {
		t.Fatalf("字段名漂移：%s", bridge.value)
	}
}

// TestServiceUpdateDelete：done / text 更新，未命中报错，删除。
func TestServiceUpdateDelete(t *testing.T) {
	bridge := &fakeBridge{}
	svc := newTestService(bridge)
	ctx := context.Background()

	res, err := svc.Add(ctx, "gui-1", "one")
	if err != nil {
		t.Fatal(err)
	}
	id := res.Item.ID
	done := true
	res, err = svc.Update(ctx, "gui-1", id, nil, &done)
	if err != nil || res.Item == nil || !res.Item.Done || res.Active != 0 || res.Done != 1 {
		t.Fatalf("update done: res=%+v err=%v", res, err)
	}
	text := "renamed"
	res, err = svc.Update(ctx, "gui-1", id, &text, nil)
	if err != nil || res.Item.Text != "renamed" {
		t.Fatalf("update text: res=%+v err=%v", res, err)
	}
	if _, err := svc.Update(ctx, "gui-1", "missing", &text, nil); err == nil ||
		!strings.Contains(err.Error(), "not_found") {
		t.Fatalf("未命中应报 not_found：%v", err)
	}
	res, err = svc.Delete(ctx, "gui-1", id)
	if err != nil || res.Deleted != 1 || len(res.Items) != 0 {
		t.Fatalf("delete: res=%+v err=%v", res, err)
	}
	if _, err := svc.Delete(ctx, "gui-1", id); err == nil || !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("重复删除应报 not_found：%v", err)
	}
}

// TestServiceListFilterAndClear：过滤 / 搜索 / 清除已完成。
func TestServiceListFilterAndClear(t *testing.T) {
	bridge := &fakeBridge{}
	svc := newTestService(bridge)
	ctx := context.Background()

	a, _ := svc.Add(ctx, "gui-1", "alpha")
	b, _ := svc.Add(ctx, "gui-1", "beta")
	done := true
	if _, err := svc.Update(ctx, "gui-1", b.Item.ID, nil, &done); err != nil {
		t.Fatal(err)
	}

	res, err := svc.List(ctx, "gui-1", "active", "")
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != a.Item.ID {
		t.Fatalf("active filter: %+v err=%v", res, err)
	}
	if res.Total != 2 || res.Active != 1 || res.Done != 1 {
		t.Fatalf("计数应为全量：total=%d active=%d done=%d", res.Total, res.Active, res.Done)
	}
	res, err = svc.List(ctx, "gui-1", "all", "ALP")
	if err != nil || len(res.Items) != 1 || res.Items[0].Text != "alpha" {
		t.Fatalf("query: %+v err=%v", res, err)
	}
	if _, err := svc.List(ctx, "gui-1", "pending", ""); err == nil ||
		!strings.Contains(err.Error(), "invalid_filter") {
		t.Fatalf("非法 filter 应报错：%v", err)
	}

	res, err = svc.ClearDone(ctx, "gui-1")
	if err != nil || res.Cleared != 1 || len(res.Items) != 1 || res.Items[0].ID != a.Item.ID {
		t.Fatalf("clear-done: %+v err=%v", res, err)
	}
}

// TestServiceEmptyInstanceOmitted：无实例上下文时不伪造 instance_id（交由宿主默认）。
func TestServiceEmptyInstanceOmitted(t *testing.T) {
	bridge := &fakeBridge{}
	svc := newTestService(bridge)
	if _, err := svc.Add(context.Background(), "", "x"); err != nil {
		t.Fatal(err)
	}
	if bridge.lastInst != "" {
		t.Fatalf("空实例不应写入 instance_id：%q", bridge.lastInst)
	}
}
