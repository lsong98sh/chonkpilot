package instance

import (
	"encoding/json"
	"testing"
)

func register(t *testing.T, m *Manager, id, workDir, parent string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"instance_id":     id,
		"work_dir":        workDir,
		"parent_instance": parent,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := m.HandleRegister(payload); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
}

// PLUGIN-INSTANCE-1：work_dir → **主窗口实例**（顶层）；子窗口实例不命中；不同 work_dir 不串。
func TestMainInstanceForWorkDir(t *testing.T) {
	m := New(nil)
	register(t, m, "main-a", `E:\proj\a`, "")
	register(t, m, "chat-a", `E:\proj\a`, "main-a") // 同 work_dir 的单聊窗口
	register(t, m, "main-b", `E:\proj\b`, "")

	if id, ok := m.MainInstanceForWorkDir(`E:\proj\a`); !ok || id != "main-a" {
		t.Fatalf("work_dir a → %q,%v", id, ok)
	}
	if id, ok := m.MainInstanceForWorkDir(`e:/proj/a`); !ok || id != "main-a" {
		t.Fatalf("normalized path → %q,%v", id, ok)
	}
	if id, ok := m.MainInstanceForWorkDir(`E:\proj\b`); !ok || id != "main-b" {
		t.Fatalf("work_dir b → %q,%v", id, ok)
	}
	if _, ok := m.MainInstanceForWorkDir(`E:\proj\missing`); ok {
		t.Fatal("未知 work_dir 不得命中")
	}
	if _, ok := m.MainInstanceForWorkDir("  "); ok {
		t.Fatal("空 work_dir 不得命中")
	}

	// 主窗口退出 → 同 work_dir 仅剩子窗口 → 不命中（顶层已消失，不回落子窗口）
	if err := m.HandleExit([]byte(`{"instance_id":"main-a"}`)); err != nil {
		t.Fatalf("exit: %v", err)
	}
	if _, ok := m.MainInstanceForWorkDir(`E:\proj\a`); ok {
		t.Fatal("主窗口退出后不得回落到子窗口实例")
	}
}
