package bridge

import (
	"context"
	"encoding/json"
	"testing"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
)

// newInstanceTestServer 起真实总线 + framework instance.Manager（活动实例唯一视图）并注入桥。
func newInstanceTestServer(t *testing.T) *Server {
	t.Helper()
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	im := instance.New(bus)
	if err := im.Start(); err != nil {
		t.Fatalf("instance manager: %v", err)
	}
	t.Cleanup(func() {
		im.Stop()
		_ = bus.Close()
	})
	return New(Options{Bus: bus, Instances: im})
}

// registeredInstance 经总线发 `instance-register`（登记进 framework instance.Manager）。
func registeredInstance(t *testing.T, s *Server, id, workDir, parent string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"instance_id":     id,
		"work_dir":        workDir,
		"parent_instance": parent,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	emitInstance(t, s, instance.SubjectRegister, payload)
}

// exitedInstance 经总线发 `instance-exit`（从 framework instance.Manager 移除）。
func exitedInstance(t *testing.T, s *Server, id string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"instance_id": id})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	emitInstance(t, s, instance.SubjectExit, payload)
}

func emitInstance(t *testing.T, s *Server, subject string, payload []byte) {
	t.Helper()
	if s.opts.Bus == nil {
		t.Fatal("测试夹具须注入总线（活动实例视图由 instance.Manager 维护）")
	}
	if err := s.opts.Bus.Emit(context.Background(), subject, payload).Wait().Err(); err != nil {
		t.Fatalf("%s: %v", subject, err)
	}
}

// PLUGIN-INSTANCE-1：work_dir → **主窗口实例**（顶层）。子窗口实例（parent_instance 非空）不命中；
// 不同 work_dir 不串；未命中 → false（调用方丢弃，不回落广播）。
//
// 登记 / 退出都经总线（instance.Manager 订阅），断言直接反映**唯一视图**：
// 实例退出后立即不再命中（证明没有本地副本）。
func TestMainInstanceForWorkDir(t *testing.T) {
	s := newInstanceTestServer(t)
	registeredInstance(t, s, "main-a", `E:\proj\a`, "")
	registeredInstance(t, s, "chat-a", `E:\proj\a`, "main-a") // 同 work_dir 的子窗口
	registeredInstance(t, s, "main-b", `E:\proj\b`, "")

	if id, ok := s.MainInstanceForWorkDir(`E:\proj\a`); !ok || id != "main-a" {
		t.Fatalf("work_dir a → %q,%v", id, ok)
	}
	// 路径等价（大小写 / 分隔符归一）
	if id, ok := s.MainInstanceForWorkDir(`e:/proj/a`); !ok || id != "main-a" {
		t.Fatalf("normalized path → %q,%v", id, ok)
	}
	if id, ok := s.MainInstanceForWorkDir(`E:\proj\b`); !ok || id != "main-b" {
		t.Fatalf("work_dir b → %q,%v", id, ok)
	}
	if _, ok := s.MainInstanceForWorkDir(`E:\proj\missing`); ok {
		t.Fatal("未知 work_dir 不得命中")
	}
	if _, ok := s.MainInstanceForWorkDir(""); ok {
		t.Fatal("空 work_dir 不得命中")
	}

	// 子窗口退出后主窗口仍在；主窗口退出后同 work_dir 仅剩子窗口 → 不命中（顶层已消失）
	exitedInstance(t, s, "main-a")
	if _, ok := s.MainInstanceForWorkDir(`E:\proj\a`); ok {
		t.Fatal("主窗口退出后不得回落到子窗口实例")
	}
}

// 未注入实例视图（nil）→ 一律未命中（不回落、不臆造）。
func TestMainInstanceForWorkDirWithoutView(t *testing.T) {
	s := New(Options{})
	if _, ok := s.MainInstanceForWorkDir(`E:\proj\a`); ok {
		t.Fatal("未注入实例视图不得命中")
	}
	if got := s.instancesForWorkDir(`E:\proj\a`); len(got) != 0 {
		t.Fatalf("未注入实例视图不得命中：%v", got)
	}
}

// `plugin/v1/instance.resolve` 的返回形状（found / instance_id）。
func TestHandleInstanceResolve(t *testing.T) {
	s := newInstanceTestServer(t)
	registeredInstance(t, s, "main-a", `E:\proj\a`, "")

	res, err := s.handleInstanceResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	m := res.(map[string]any)
	if m["found"] != true || m["instance_id"] != "main-a" {
		t.Fatalf("resolve hit = %#v", m)
	}

	res, err = s.handleInstanceResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\x"}`))
	if err != nil {
		t.Fatalf("resolve miss: %v", err)
	}
	if res.(map[string]any)["found"] != false {
		t.Fatalf("resolve miss = %#v", res)
	}

	if _, err := s.handleInstanceResolve(context.Background(), nil, json.RawMessage(`{}`)); err == nil {
		t.Fatal("缺 work_dir 须报错")
	}
}
