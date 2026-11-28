package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// fixedNow 是测试注入的时间基准（2026-11-24T00:00:00Z 附近）。
const fixedNow int64 = 1764000000000

// TestParseItemsDefensive：历史值可能是空串 / 非法 JSON / 非数组 / 脏条目 → 绝不 panic，逐条丢弃。
func TestParseItemsDefensive(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"empty", "", 0},
		{"spaces", "   \n ", 0},
		{"bad json", "{bad", 0},
		{"object not array", `{"text":"x"}`, 0},
		{"null", "null", 0},
		{"mixed dirty", `[{"text":"ok"},null,{"text":"  "},42,{"text":7}]`, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := len(parseItems(c.raw, fixedNow)); got != c.want {
				t.Fatalf("parseItems(%q) len=%d want %d", c.raw, got, c.want)
			}
		})
	}
}

// TestNormalizeItemsCompat：旧字段 completed / 缺失时间戳 / 缺失或重复 id 都必须被规范化。
func TestNormalizeItemsCompat(t *testing.T) {
	input := []any{
		map[string]any{"id": "a", "text": " one ", "completed": true},
		map[string]any{"id": "a", "text": "dup id", "done": false},
		map[string]any{"text": "no id", "createdAt": "1700000000000", "updatedAt": float64(1700000000001)},
		map[string]any{"id": "b", "text": "done str", "done": "1"},
	}
	items := normalizeItems(input, fixedNow)
	if len(items) != 4 {
		t.Fatalf("len=%d want 4", len(items))
	}
	if items[0].Text != "one" || !items[0].Done || items[0].CreatedAt != fixedNow {
		t.Fatalf("item0=%+v", items[0])
	}
	if items[1].ID == "a" {
		t.Fatalf("重复 id 应重新生成：%+v", items[1])
	}
	if items[2].CreatedAt != 1700000000000 || items[2].UpdatedAt != 1700000000001 {
		t.Fatalf("时间戳规范化失败：%+v", items[2])
	}
	if !items[3].Done {
		t.Fatalf(`done:"1" 应为 true：%+v`, items[3])
	}
	if items[2].ID == "" || items[1].ID == items[2].ID {
		t.Fatalf("id 必须唯一非空")
	}
}

// TestEncodeItemsShape：存储值必须仍是 JSON **字符串**，字段名与旧实现完全一致。
func TestEncodeItemsShape(t *testing.T) {
	value, err := encodeItems([]Item{})
	if err != nil || value != "[]" {
		t.Fatalf("空列表编码=%q err=%v", value, err)
	}
	item := Item{ID: "id-1", Text: "hello", Done: true, CreatedAt: 1, UpdatedAt: 2}
	value, err = encodeItems([]Item{item})
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal([]byte(value), &decoded); err != nil {
		t.Fatalf("编码结果不是 JSON：%v", err)
	}
	if len(decoded) != 1 {
		t.Fatalf("len=%d", len(decoded))
	}
	for _, key := range []string{"id", "text", "done", "createdAt", "updatedAt"} {
		if _, ok := decoded[0][key]; !ok {
			t.Fatalf("缺少字段 %s：%v", key, decoded[0])
		}
	}
	if len(decoded[0]) != 5 {
		t.Fatalf("字段数=%d want 5（不得新增字段）：%v", len(decoded[0]), decoded[0])
	}
}

// TestEncodeItemsTooLarge：整份快照超过宿主 config 值上限 → 明确报错（不截断）。
func TestEncodeItemsTooLarge(t *testing.T) {
	items := make([]Item, 0, 40)
	for i := 0; i < 40; i++ {
		items = append(items, Item{ID: newID(), Text: strings.Repeat("x", MaxText)})
	}
	_, err := encodeItems(items)
	if err == nil || !strings.Contains(err.Error(), "too_large") {
		t.Fatalf("期望 too_large，got %v", err)
	}
}

// TestValidatedText：trim / 空 / 超长。
func TestValidatedText(t *testing.T) {
	if s, code := validatedText("  hi  "); s != "hi" || code != "" {
		t.Fatalf("got %q %q", s, code)
	}
	if _, code := validatedText("   "); code != "empty" {
		t.Fatalf("empty got %q", code)
	}
	if _, code := validatedText(strings.Repeat("字", MaxText+1)); code != "too_long" {
		t.Fatalf("too_long got %q", code)
	}
}

// TestAddUpdateDelete：增删改的核心语义（含未命中 / 空文本）。
func TestAddUpdateDelete(t *testing.T) {
	items := []Item{}
	items, added, code := addItem(items, "  first  ", fixedNow)
	if code != "" || added == nil || added.Text != "first" || added.CreatedAt != fixedNow {
		t.Fatalf("add: %+v code=%q", added, code)
	}
	if _, _, code := addItem(items, "  ", fixedNow); code != "empty" {
		t.Fatalf("空文本应报 empty：%q", code)
	}

	text := "renamed"
	done := true
	next, updated, found, code := updateItem(items, added.ID, &text, &done, fixedNow+10)
	if code != "" || !found || updated == nil || updated.Text != "renamed" || !updated.Done {
		t.Fatalf("update: %+v found=%v code=%q", updated, found, code)
	}
	if updated.UpdatedAt != fixedNow+10 || updated.CreatedAt != fixedNow {
		t.Fatalf("时间戳：%+v", updated)
	}

	if _, _, found, _ := updateItem(next, "nope", &text, nil, fixedNow); found {
		t.Fatal("未命中 id 不应 found")
	}
	if _, _, _, code := updateItem(next, added.ID, nil, nil, fixedNow); code != "" {
		// 纯函数层不校验「至少一项」，由 Service 校验；这里 nil/nil = no-op 且仍 found。
		t.Fatalf("nil/nil 在纯函数层应可 no-op：%q", code)
	}

	rest, removed, ok := removeItem(next, added.ID)
	if !ok || removed == nil || len(rest) != 0 {
		t.Fatalf("remove: ok=%v removed=%v rest=%d", ok, removed, len(rest))
	}
}

// TestClearSortFilter：清除已完成 / 稳定排序 / 过滤搜索。
func TestClearSortFilter(t *testing.T) {
	items := []Item{
		{ID: "done-old", Text: "done", Done: true, CreatedAt: 1},
		{ID: "active-late", Text: "B Task", Done: false, CreatedAt: 20},
		{ID: "active-early", Text: "a task", Done: false, CreatedAt: 10},
	}
	cleared, n := clearDone(items)
	if n != 1 || len(cleared) != 2 {
		t.Fatalf("clearDone n=%d len=%d", n, len(cleared))
	}
	sorted := sortItems(items)
	if sorted[0].ID != "active-early" || sorted[1].ID != "active-late" || sorted[2].ID != "done-old" {
		t.Fatalf("排序错误：%+v", sorted)
	}
	if got := filterItems(items, "active", ""); len(got) != 2 {
		t.Fatalf("active len=%d", len(got))
	}
	if got := filterItems(items, "done", ""); len(got) != 1 {
		t.Fatalf("done len=%d", len(got))
	}
	if got := filterItems(items, "all", "TASK"); len(got) != 2 {
		t.Fatalf("query 应不区分大小写：%d", len(got))
	}
	if got := filterItems(items, "all", "b ta"); len(got) != 1 || got[0].ID != "active-late" {
		t.Fatalf("query=b ta got %+v", got)
	}
	total, active, done := counts(items)
	if total != 3 || active != 2 || done != 1 {
		t.Fatalf("counts=%d/%d/%d", total, active, done)
	}
}
