// 工作区项目清单（usr projects 表）在 Manager 侧的投影：
//   - Start 载入 meta（清单里可见，即使本进程从未打开）；
//   - 实例打开/退出只改 open 态，清单行保留；
//   - add / update(label/order/pinned/show_archived) / remove 持久化。
package workspace

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

type fakeProjectStore struct {
	mu   sync.Mutex
	rows map[string]ProjectMeta
	del  []string
}

func newFakeProjectStore(rows ...ProjectMeta) *fakeProjectStore {
	f := &fakeProjectStore{rows: map[string]ProjectMeta{}}
	for _, r := range rows {
		f.rows[projectTestKey(r.WorkDir)] = r
	}
	return f
}

func projectTestKey(wd string) string { return normKey(wd) }

func (f *fakeProjectStore) List() ([]ProjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ProjectMeta, 0, len(f.rows))
	for _, r := range f.rows {
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeProjectStore) Upsert(meta ProjectMeta) error { return f.UpsertMany([]ProjectMeta{meta}) }

func (f *fakeProjectStore) UpsertMany(metas []ProjectMeta) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range metas {
		f.rows[projectTestKey(m.WorkDir)] = m
	}
	return nil
}

func (f *fakeProjectStore) Delete(workDir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, projectTestKey(workDir))
	f.del = append(f.del, workDir)
	return nil
}

func newStoreManager(t *testing.T, store ProjectStore) (*Manager, mq.Bus) {
	t.Helper()
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	m := New(bus, Options{Logf: t.Logf, Projects: store})
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(m.Stop)
	return m, bus
}

func TestProjectsListLoadsPersistedMeta(t *testing.T) {
	a := filepath.Join(t.TempDir(), "a")
	b := filepath.Join(t.TempDir(), "b")
	store := newFakeProjectStore(
		ProjectMeta{WorkDir: a, Label: "A", Sort: 2048, Pinned: false},
		ProjectMeta{WorkDir: b, Label: "B", Sort: 1024, Pinned: true, ShowArchived: true},
	)
	m, _ := newStoreManager(t, store)

	list := m.Projects()
	if len(list) != 2 {
		t.Fatalf("应载入 2 个持久化项目，实际 %d: %+v", len(list), list)
	}
	if list[0].WorkDir != b || !list[0].Pinned {
		t.Fatalf("置顶项目应排第一: %+v", list)
	}
	if list[0].Label != "B" || !list[0].ShowArchived {
		t.Fatalf("显示名/归档开关应带回: %+v", list[0])
	}
	if list[0].Open || list[1].Open {
		t.Fatal("未在本进程打开的项目 open 应为 false")
	}
}

func TestProjectUpdateLabelOrderPinShowArchived(t *testing.T) {
	a := filepath.Join(t.TempDir(), "a")
	b := filepath.Join(t.TempDir(), "b")
	store := newFakeProjectStore(
		ProjectMeta{WorkDir: a, Sort: 0},
		ProjectMeta{WorkDir: b, Sort: 1024},
	)
	m, _ := newStoreManager(t, store)

	label := "我的项目"
	pinned := true
	show := true
	m.applyProjectUpdate(a, &label, nil, &pinned, &show)
	m.applyProjectUpdate("", nil, []string{b, a}, nil, nil)

	rows, _ := store.List()
	byKey := map[string]ProjectMeta{}
	for _, r := range rows {
		byKey[projectTestKey(r.WorkDir)] = r
	}
	ra := byKey[projectTestKey(a)]
	if ra.Label != label || !ra.Pinned || !ra.ShowArchived {
		t.Fatalf("label/pinned/show_archived 未落库: %+v", ra)
	}
	if ra.Sort <= byKey[projectTestKey(b)].Sort {
		t.Fatalf("order 数组顺序应写回 sort（b 在前）: a=%v b=%v", ra.Sort, byKey[projectTestKey(b)].Sort)
	}
}

func TestProjectInstanceExitKeepsListRow(t *testing.T) {
	wd := filepath.Join(t.TempDir(), "inst")
	store := newFakeProjectStore()
	m, bus := newStoreManager(t, store)

	emit(t, bus, msgkeys.TopicInstanceRegister, map[string]any{
		"instance_id": "i-1", "work_dir": wd, "user": "u",
	})
	if len(m.Projects()) != 1 || !m.Projects()[0].Open {
		t.Fatalf("实例注册后项目应在清单且 open: %+v", m.Projects())
	}
	emit(t, bus, msgkeys.TopicInstanceExit, map[string]any{"instance_id": "i-1"})
	list := m.Projects()
	if len(list) != 1 {
		t.Fatalf("实例退出后清单行应保留（open=false），实际 %+v", list)
	}
	if list[0].Open {
		t.Fatalf("实例退出后 open 应为 false: %+v", list[0])
	}
	if len(store.rows) != 1 {
		t.Fatalf("清单行应仍在持久化层: %+v", store.rows)
	}
}

func TestUnregisterMetaOnlyProjectDeletesRow(t *testing.T) {
	wd := filepath.Join(t.TempDir(), "meta-only")
	store := newFakeProjectStore(ProjectMeta{WorkDir: wd, Sort: 0})
	m, _ := newStoreManager(t, store)
	if len(m.Projects()) != 1 {
		t.Fatalf("预置清单应载入: %+v", m.Projects())
	}
	if !m.UnregisterProject(wd) {
		t.Fatal("meta-only 项目应可移除")
	}
	if len(m.Projects()) != 0 {
		t.Fatalf("移除后清单应为空: %+v", m.Projects())
	}
	if len(store.rows) != 0 || len(store.del) != 1 {
		t.Fatalf("应删除持久化行: rows=%+v del=%v", store.rows, store.del)
	}
}
