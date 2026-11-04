package gui

// owner_store_test.go —— 归属存储单源（P5 / 41 G-101）：注入 OwnerStore 后框架不再自持副本。

import "testing"

type fakeOwnerStore struct {
	m map[string]ownerRec
}

func (f *fakeOwnerStore) OwnerOf(sessionID string) (string, string, bool) {
	rec, ok := f.m[sessionID]
	return rec.instance, rec.turn, ok
}

func (f *fakeOwnerStore) SetOwner(sessionID, instanceID, turn string) {
	f.m[sessionID] = ownerRec{instance: instanceID, turn: turn}
}

func (f *fakeOwnerStore) ClearOwnerIf(sessionID, instanceID, turn string) {
	if rec, ok := f.m[sessionID]; ok && rec.instance == instanceID && rec.turn == turn {
		delete(f.m, sessionID)
	}
}

func (f *fakeOwnerStore) ForgetInstance(instanceID string) {
	for s, rec := range f.m {
		if rec.instance == instanceID {
			delete(f.m, s)
		}
	}
}

func TestOwnerStoreDelegation(t *testing.T) {
	e := NewEnv(EnvConfig{WorkDir: `C:\ws`})
	fs := &fakeOwnerStore{m: map[string]ownerRec{}}
	e.SetOwnerStore(fs)

	e.setOwner("s1", "inst1", "t1")
	if got := e.ownerInstance("s1"); got != "inst1" {
		t.Fatalf("归属未写入注入存储: %q", got)
	}
	if _, ok := e.owners["s1"]; ok {
		t.Fatal("注入存储后框架不应保留副本")
	}

	// 轮次不匹配 → 不清（异步复核不得清掉新一轮）。
	e.clearOwnerIf("s1", "inst1", "t0")
	if got := e.ownerInstance("s1"); got != "inst1" {
		t.Fatalf("轮次不匹配不应清除: %q", got)
	}
	e.clearOwnerIf("s1", "inst1", "t1")
	if got := e.ownerInstance("s1"); got != "" {
		t.Fatalf("同实例同轮应清除: %q", got)
	}

	e.setOwner("s2", "inst2", "t2")
	e.forgetOwnersOfInstance("inst2")
	if _, ok := fs.m["s2"]; ok {
		t.Fatal("整窗释放未落到注入存储")
	}

	// 撤销注入 → 回落内置 map（测试 / 无 PM 形态）。
	e.SetOwnerStore(nil)
	e.setOwner("s3", "inst3", "t3")
	if rec, ok := e.owners["s3"]; !ok || rec.instance != "inst3" {
		t.Fatal("撤销注入后应回落内置 map")
	}
}
