package runner

import "testing"

func TestKey(t *testing.T) {
	if got := Key("", "s1"); got != "\x00s1" {
		t.Fatalf("空 instance 应按原值组合：%q", got)
	}
	if got := Key("ins", "s1"); got != "ins\x00s1" {
		t.Fatalf("组合键不符：%q", got)
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry[string]()
	if r.Len() != 0 {
		t.Fatal("初始应为空")
	}
	r.Put(Key("a", "x"), "v1")
	r.Put(Key("b", "x"), "v2") // 同 id 不同 instance 互不覆盖
	if r.Len() != 2 {
		t.Fatalf("Len=%d want 2", r.Len())
	}
	if v, ok := r.Get(Key("a", "x")); !ok || v != "v1" {
		t.Fatalf("Get(a,x)=%q,%v", v, ok)
	}
	if v, ok := r.Take(Key("a", "x")); !ok || v != "v1" {
		t.Fatalf("Take(a,x)=%q,%v", v, ok)
	}
	if _, ok := r.Get(Key("a", "x")); ok {
		t.Fatal("Take 后应已注销")
	}
	if r.Len() != 1 {
		t.Fatalf("Len=%d want 1", r.Len())
	}
	r.Delete(Key("b", "x"))
	if r.Len() != 0 {
		t.Fatalf("Delete 后 Len=%d want 0", r.Len())
	}
}
