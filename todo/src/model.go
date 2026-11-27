// model.go —— 待办条目模型与纯数据逻辑（零桥 / 零 IO，`go test` 直接覆盖）。
//
// 数据模型（与主仓旧实现逐字段兼容）：
//
//		{ id, text, done, createdAt, updatedAt }
//
//	  - id：string（uuid v4；crypto/rand 不可用时回落时间戳 + 随机串）
//	  - text：string（非空、已 trim、长度 ≤ MaxText）
//	  - done：boolean
//	  - createdAt / updatedAt：number（毫秒时间戳）
//
// 解析必须**防御**（历史值可能是空串 / 非法 JSON / 旧结构 / 脏条目）：
// 坏数据一律回落空列表或逐条丢弃，绝不让其进入 UI / 回写成更大的坏值。
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MaxText 是单条待办文本上限（字符数，按 rune 计）。
const MaxText = 2000

// maxConfigValueChars 与宿主 `plugin/v1/config.prjusr.*` 的值上限一致（32 KB / 字符）。
// 超限时明确报错（**不截断**，避免静默丢数据）；键与值形状保持不变。
const maxConfigValueChars = 32768

// storageField 是 prjusr 里的字段名：实际存储键 = `plugins.todo.prjusr.items`。
const storageField = "items"

// Item 是一条待办（JSON 字段名必须与历史数据完全一致）。
type Item struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Done      bool   `json:"done"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// newID 生成新条目 id（uuid v4 优先；随机源不可用时回落时间戳 + 随机串）。
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		b[6] = (b[6] & 0x0f) | 0x40 // version 4
		b[8] = (b[8] & 0x3f) | 0x80 // variant 10
		return hex.EncodeToString(b[0:4]) + "-" +
			hex.EncodeToString(b[4:6]) + "-" +
			hex.EncodeToString(b[6:8]) + "-" +
			hex.EncodeToString(b[8:10]) + "-" +
			hex.EncodeToString(b[10:16])
	}
	return fmt.Sprintf("todo-%s-%d", strconv.FormatInt(time.Now().Unix(), 36), time.Now().UnixNano())
}

// asTimestamp 宽容转毫秒时间戳（数字 / 数字字符串 / json.Number）；非法 → fallback。
func asTimestamp(v any, fallback int64) int64 {
	switch t := v.(type) {
	case float64:
		if !math.IsInf(t, 0) && !math.IsNaN(t) && t > 0 {
			return int64(t)
		}
	case int:
		if t > 0 {
			return int64(t)
		}
	case int64:
		if t > 0 {
			return t
		}
	case json.Number:
		if n, err := t.Int64(); err == nil && n > 0 {
			return n
		}
		if f, err := t.Float64(); err == nil && f > 0 {
			return int64(f)
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil && f > 0 {
			return int64(f)
		}
	}
	return fallback
}

// asBool 宽容布尔化（兼容 true / 1 / "true" / "1"；其余一律 false）。
func asBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t == 1
	case int:
		return t == 1
	case int64:
		return t == 1
	case json.Number:
		return t.String() == "1"
	case string:
		s := strings.TrimSpace(t)
		return s == "true" || s == "1"
	}
	return false
}

// truncateText 按 rune 截断到上限。
func truncateText(s string) string {
	if len([]rune(s)) <= MaxText {
		return s
	}
	return string([]rune(s)[:MaxText])
}

// normalizeItems 规范化条目数组：丢弃非法条目、强制字段类型、补齐 / 去重 id。
func normalizeItems(input []any, now int64) []Item {
	out := make([]Item, 0, len(input))
	seen := make(map[string]bool, len(input))
	for _, raw := range input {
		obj, ok := raw.(map[string]any)
		if !ok || obj == nil {
			continue
		}
		text := ""
		if v, ok := obj["text"]; ok && v != nil {
			text = strings.TrimSpace(fmt.Sprint(v))
		}
		if text == "" {
			continue // 空文本无意义 → 丢弃
		}
		var done bool
		if v, ok := obj["done"]; ok {
			done = asBool(v)
		} else if v, ok := obj["completed"]; ok {
			done = asBool(v) // 兼容更旧的字段名
		}
		createdAt := asTimestamp(obj["createdAt"], now)
		updatedAt := asTimestamp(obj["updatedAt"], createdAt)
		id := ""
		if v, ok := obj["id"].(string); ok {
			id = strings.TrimSpace(v)
		}
		if id == "" || seen[id] {
			id = newID()
		}
		seen[id] = true
		out = append(out, Item{
			ID:        id,
			Text:      truncateText(text),
			Done:      done,
			CreatedAt: createdAt,
			UpdatedAt: updatedAt,
		})
	}
	return out
}

// parseItems 解析持久化字符串 → 条目数组；空串 / 非法 JSON / 非数组一律回落空列表。
func parseItems(raw string, now int64) []Item {
	s := strings.TrimSpace(raw)
	if s == "" {
		return []Item{}
	}
	var decoded any
	if err := json.Unmarshal([]byte(s), &decoded); err != nil {
		return []Item{}
	}
	list, ok := decoded.([]any)
	if !ok {
		return []Item{}
	}
	return normalizeItems(list, now)
}

// encodeItems 序列化条目数组（保持历史形状：JSON 字符串数组；空列表 = `[]`）。
func encodeItems(items []Item) (string, error) {
	if items == nil {
		items = []Item{}
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("encode_items: %w", err)
	}
	if n := len([]rune(string(b))); n > maxConfigValueChars {
		return "", fmt.Errorf(
			"too_large: 待办数据 %d 字符，超过存储上限 %d（请删除部分条目或缩短文本）",
			n, maxConfigValueChars,
		)
	}
	return string(b), nil
}

// validatedText 校验用户输入文本（trim 后）。
// 返回 (规范化文本, 错误码)；错误码 = "" / "empty" / "too_long"。
func validatedText(text string) (string, string) {
	s := strings.TrimSpace(text)
	if s == "" {
		return "", "empty"
	}
	if len([]rune(s)) > MaxText {
		return s, "too_long"
	}
	return s, ""
}

// addItem 追加一条新待办（校验失败 → 原列表 + 错误码）。
func addItem(items []Item, text string, now int64) ([]Item, *Item, string) {
	v, code := validatedText(text)
	if code != "" {
		return items, nil, code
	}
	item := Item{
		ID:        newID(),
		Text:      v,
		Done:      false,
		CreatedAt: now,
		UpdatedAt: now,
	}
	return append(items, item), &item, ""
}

// updateItem 按 id 更新文本与 / 或完成状态；id 未命中 → found=false（调用方决定报错）。
func updateItem(items []Item, id string, text *string, done *bool, now int64) ([]Item, *Item, bool, string) {
	out := make([]Item, len(items))
	copy(out, items)
	var updated *Item
	found := false
	var v string
	code := ""
	if text != nil {
		v, code = validatedText(*text)
		if code != "" {
			return items, nil, false, code
		}
	}
	for i := range out {
		if out[i].ID != id {
			continue
		}
		found = true
		if text != nil {
			out[i].Text = v
		}
		if done != nil {
			out[i].Done = *done
		}
		out[i].UpdatedAt = now
		copied := out[i]
		updated = &copied
		break
	}
	return out, updated, found, code
}

// removeItem 删除单条；未命中 → found=false。
func removeItem(items []Item, id string) ([]Item, *Item, bool) {
	out := make([]Item, 0, len(items))
	var removed *Item
	for _, it := range items {
		if it.ID == id {
			copied := it
			removed = &copied
			continue
		}
		out = append(out, it)
	}
	return out, removed, removed != nil
}

// clearDone 清除全部已完成条目。
func clearDone(items []Item) ([]Item, int) {
	out := make([]Item, 0, len(items))
	for _, it := range items {
		if !it.Done {
			out = append(out, it)
		}
	}
	return out, len(items) - len(out)
}

// sortItems 稳定排序：未完成在前、已完成在后；组内按 createdAt 升序；时间戳相同保持原顺序。
func sortItems(items []Item) []Item {
	out := make([]Item, len(items))
	copy(out, items)
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Done != out[b].Done {
			return !out[a].Done
		}
		return out[a].CreatedAt < out[b].CreatedAt
	})
	return out
}

// matchesFilter 单条是否命中过滤器（filter + 不区分大小写的文本搜索）。
func matchesFilter(it Item, filter, query string) bool {
	switch filter {
	case "active":
		if it.Done {
			return false
		}
	case "done":
		if !it.Done {
			return false
		}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q != "" && !strings.Contains(strings.ToLower(it.Text), q) {
		return false
	}
	return true
}

// filterItems 过滤 + 排序（列表读取的唯一入口）。
func filterItems(items []Item, filter, query string) []Item {
	sorted := sortItems(items)
	out := make([]Item, 0, len(sorted))
	for _, it := range sorted {
		if matchesFilter(it, filter, query) {
			out = append(out, it)
		}
	}
	return out
}

// counts 汇总条目数（total / active / done）。
func counts(items []Item) (total, active, done int) {
	for _, it := range items {
		if it.Done {
			done++
		} else {
			active++
		}
	}
	return len(items), active, done
}
