package models

import (
	"path/filepath"
	"reflect"
	"testing"
)

// TestRecentsSaveLoadRemove：「最近项目」文件（托盘菜单来源）前插去重 / 大小写不敏感移除 / 幂等。
func TestRecentsSaveLoadRemove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flash-recents.json")

	if err := SaveRecent(path, "a"); err != nil {
		t.Fatalf("SaveRecent(a): %v", err)
	}
	if err := SaveRecent(path, "b"); err != nil {
		t.Fatalf("SaveRecent(b): %v", err)
	}
	if err := SaveRecent(path, "a"); err != nil { // 已存在 → 前移，不重复
		t.Fatalf("SaveRecent(a again): %v", err)
	}
	if got := LoadRecents(path); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("LoadRecents = %v, want [a b]", got)
	}

	if err := RemoveRecent(path, "A"); err != nil { // 大小写不敏感
		t.Fatalf("RemoveRecent(A): %v", err)
	}
	if got := LoadRecents(path); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("after remove = %v, want [b]", got)
	}

	if err := RemoveRecent(path, "missing"); err != nil { // 幂等
		t.Fatalf("RemoveRecent(missing): %v", err)
	}
	if got := LoadRecents(path); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("after idempotent remove = %v, want [b]", got)
	}

	// 文件不存在 → 无操作、不报错。
	if err := RemoveRecent(filepath.Join(t.TempDir(), "none.json"), "x"); err != nil {
		t.Fatalf("RemoveRecent(missing file): %v", err)
	}
}

// TestRecentsCap：最多 RecentsCap 条，最近在前。
func TestRecentsCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flash-recents.json")
	for i := 0; i < RecentsCap+3; i++ {
		if err := SaveRecent(path, string(rune('a'+i))); err != nil {
			t.Fatalf("SaveRecent(%d): %v", i, err)
		}
	}
	got := LoadRecents(path)
	if len(got) != RecentsCap {
		t.Fatalf("cap = %d, want %d", len(got), RecentsCap)
	}
	if got[0] != string(rune('a'+RecentsCap+2)) {
		t.Fatalf("最近在前失败: first=%q", got[0])
	}
}
