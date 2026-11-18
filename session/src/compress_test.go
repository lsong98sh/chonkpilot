// 压缩纯计算部分的 L1 直测：CAS 命中与丢弃。
// （四步策略的输入构造 / 摘要快照回填见 `adaptive_test.go`；旧三段 API 用例已随批次 3 删除。）
package session

import "testing"

// TestCASAccept：只有当前快照仍停在压缩基准时才允许写入。
func TestCASAccept(t *testing.T) {
	if !CASAccept("t3", "t3") {
		t.Fatal("快照轮次 == 基准 → 命中")
	}
	if CASAccept("t4", "t3") {
		t.Fatal("快照已推进 → 丢弃")
	}
	if CASAccept("t3", "") {
		t.Fatal("无基准 → 不写")
	}
}
