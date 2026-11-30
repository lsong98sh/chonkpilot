// workspace-action：置顶/归档/项目元数据动作的唯一后端入口。
// 菜单与 LLM 工具发同一主题；session 分支写数据面（由其广播 meta-changed），
// project 分支走 Manager（由其广播 project.changed）。
package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/buscall"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

type fakeSessionMeta struct {
	mu  sync.Mutex
	got []fakeSessionMetaCall
	err error
}

type fakeSessionMetaCall struct {
	InstanceID, WorkDir, DataDir, SessionID, DialogID string
	Archived, Pinned                                  *bool
}

func (f *fakeSessionMeta) SetSessionMeta(instanceID, workDir, dataDir, sessionID, dialogID string, archived, pinned *bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, fakeSessionMetaCall{
		InstanceID: instanceID, WorkDir: workDir, DataDir: dataDir,
		SessionID: sessionID, DialogID: dialogID, Archived: archived, Pinned: pinned,
	})
	return f.err
}

func newActionManager(t *testing.T, meta SessionMetaOps) (*Manager, mq.Bus) {
	t.Helper()
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	m := New(bus, Options{Logf: t.Logf, SessionMeta: meta})
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(m.Stop)
	return m, bus
}

func TestWorkspaceActionSessionPin(t *testing.T) {
	meta := &fakeSessionMeta{}
	_, bus := newActionManager(t, meta)
	call := buscall.New(bus)
	defer call.Close()

	res, err := call.CallWithTimeout(context.Background(), 2*time.Second, msgkeys.TopicWorkspaceAction, map[string]any{
		"kind": "session", "instance_id": "ins-1", "work_dir": "/w",
		"session_id": "s-1", "pinned": true,
	})
	if err != nil {
		t.Fatalf("workspace-action: %v", err)
	}
	if m, _ := res.(map[string]any); m["ok"] != true {
		t.Fatalf("result=%v", res)
	}
	if len(meta.got) != 1 {
		t.Fatalf("session meta 调用次数=%d", len(meta.got))
	}
	g := meta.got[0]
	if g.SessionID != "s-1" || g.InstanceID != "ins-1" || g.Pinned == nil || !*g.Pinned || g.Archived != nil {
		t.Fatalf("调用参数不符: %+v", g)
	}
}

func TestWorkspaceActionProjectPinBroadcasts(t *testing.T) {
	m, bus := newActionManager(t, nil)
	wd := filepath.Join(t.TempDir(), "proj")

	got := make(chan map[string]any, 2)
	sub, err := bus.On(msgkeys.TopicGuiProjectChanged, 0,
		func(_ context.Context, _ string, v *mq.Value) error {
			var p map[string]any
			_ = json.Unmarshal(v.Payload, &p)
			got <- p
			return nil
		})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	call := buscall.New(bus)
	defer call.Close()
	if _, err := call.CallWithTimeout(context.Background(), 2*time.Second, msgkeys.TopicWorkspaceAction, map[string]any{
		"kind": "project", "work_dir": wd, "pinned": true,
	}); err != nil {
		t.Fatalf("workspace-action: %v", err)
	}

	select {
	case p := <-got:
		projects, _ := p["projects"].([]any)
		if len(projects) != 1 {
			t.Fatalf("project.changed 应含 1 个项目: %+v", p)
		}
		row, _ := projects[0].(map[string]any)
		if row["work_dir"] != wd || row["pinned"] != true {
			t.Fatalf("项目行不符: %+v", row)
		}
		if _, has := p["instance_id"]; has {
			t.Fatalf("project.changed 不应带 instance_id（需全局）: %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 gui.project.changed")
	}

	// 幂等落库：内存 meta 已置顶。
	list := m.Projects()
	if len(list) != 1 || !list[0].Pinned {
		t.Fatalf("Projects=%+v", list)
	}
}

func TestWorkspaceActionFailureNotifiesSourceWindow(t *testing.T) {
	_, bus := newActionManager(t, nil) // 未接线 session 端口

	failed := make(chan map[string]any, 1)
	sub, err := bus.On(msgkeys.TopicWorkspaceActionFailed, 0,
		func(_ context.Context, _ string, v *mq.Value) error {
			var p map[string]any
			_ = json.Unmarshal(v.Payload, &p)
			failed <- p
			return nil
		})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	call := buscall.New(bus)
	defer call.Close()
	res, err := call.CallWithTimeout(context.Background(), 2*time.Second, msgkeys.TopicWorkspaceAction, map[string]any{
		"kind": "session", "instance_id": "ins-9", "session_id": "s-9", "archived": true,
	})
	if err != nil {
		t.Fatalf("workspace-action: %v", err)
	}
	if m, _ := res.(map[string]any); m["ok"] != false {
		t.Fatalf("未接线端口应失败: %v", res)
	}
	select {
	case p := <-failed:
		if p["instance_id"] != "ins-9" || p["code"] != "session_meta_unavailable" {
			t.Fatalf("失败事件不符: %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 workspace-action-failed")
	}
}

// TestWorkspaceActionProjectReorderNoWorkDir（2026-11-29 回归）：拖拽排序载荷 =
// `{kind:"project", order:[...]}`（**不带 work_dir**，排序是全量数组）；此前
// `kind=project` 一律要求 work_dir → 拖拽被拒（`work_dir required`），顺序不持久化。
func TestWorkspaceActionProjectReorderNoWorkDir(t *testing.T) {
	m, bus := newActionManager(t, nil)
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	for _, wd := range []string{a, b} {
		if err := os.MkdirAll(wd, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", wd, err)
		}
		if _, err := m.RegisterProject(wd, ""); err != nil {
			t.Fatalf("RegisterProject(%s): %v", wd, err)
		}
	}

	call := buscall.New(bus)
	defer call.Close()
	res, err := call.CallWithTimeout(context.Background(), 2*time.Second, msgkeys.TopicWorkspaceAction, map[string]any{
		"kind": "project", "order": []string{b, a},
	})
	if err != nil {
		t.Fatalf("workspace-action: %v", err)
	}
	if mm, _ := res.(map[string]any); mm["ok"] != true {
		t.Fatalf("order-only 应成功: %v", res)
	}
	list := m.Projects()
	if len(list) != 2 || filepath.Clean(list[0].WorkDir) != filepath.Clean(b) {
		t.Fatalf("顺序未生效（期望 b 在前）: %+v", list)
	}

	// remove 仍需 work_dir（缺 → 明确报错，不静默成功）。
	res, err = call.CallWithTimeout(context.Background(), 2*time.Second, msgkeys.TopicWorkspaceAction, map[string]any{
		"kind": "project", "remove": true,
	})
	if err != nil {
		t.Fatalf("workspace-action(remove): %v", err)
	}
	if mm, _ := res.(map[string]any); mm["ok"] != false {
		t.Fatalf("remove 缺 work_dir 应失败: %v", res)
	}
}
