//go:build windows

// 运行态归属（SCOPE-1 强制不变式「同一 dialog 不得在两个窗口打开」）的宿主侧 L2 用例：
// open-chat 的归属分支（含**主窗口** owner → 返回 window_id=""）、既有 bySession 幂等分支不变、
// 归属随窗口关闭释放、归属镜像来自既有 `session-turn-start` / `session-complete`。
// 不建真实 webview：只驱动注册表 / 归属镜像（`hwnd = 0`，ShowWindow/SetForegroundWindow 为安全空操作）。
package gui

import (
	"context"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// newTestBus 建内存总线（与本包其它测试同口径）。
func newTestBus(t *testing.T) mq.Bus {
	t.Helper()
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })
	return bus
}

// newOwnerTestEnv 建只用于归属判定的 env（无 dist / 无 server）。
func newOwnerTestEnv(t *testing.T, bus mq.Bus) *hostEnv {
	t.Helper()
	return NewEnv(EnvConfig{Bus: bus})
}

// TestOpenChatOwnerIsMainWindow：**主窗口**持有运行态 → open-chat 返回 {ok, window_id:"", activated}
// 且不新建窗口（本不变式的核心断言：主窗口不进 byID / 列表，但纳入归属判定）。
func TestOpenChatOwnerIsMainWindow(t *testing.T) {
	env := newOwnerTestEnv(t, nil)
	r := newWindowRegistry()
	mainHost := &windowHost{role: roleMain, instID: "inst-main"}
	r.setMain(mainHost)
	env.setOwner("s-main", "inst-main", "t-1")

	windowID, activated, ok := r.open(env, nil, nil, "s-main", "", "")
	if !ok || !activated {
		t.Fatalf("主窗口持有时 open-chat 应 ok=true/activated=true，got ok=%v activated=%v", ok, activated)
	}
	if windowID != "" {
		t.Fatalf("主窗口的 window_id 应为空串（与 --test-port 约定一致），got %q", windowID)
	}
	if got := len(r.list()); got != 0 {
		t.Fatalf("不得新建对话窗口，list=%d", got)
	}
}

// TestOpenChatOwnerIsChatWindow：对话窗口持有运行态 → 激活该窗口（复用其 window_id），不新建。
func TestOpenChatOwnerIsChatWindow(t *testing.T) {
	env := newOwnerTestEnv(t, nil)
	r := newWindowRegistry()
	owner := &windowHost{role: roleChat, instID: "inst-chat", windowID: "w1", sessionID: "s-chat"}
	r.mu.Lock()
	r.byID["w1"] = owner
	r.bySession["s-chat"] = "w1"
	r.groupSessions["s-chat"] = false
	r.mu.Unlock()
	env.setOwner("s-chat", "inst-chat", "t-1")

	windowID, activated, ok := r.open(env, nil, nil, "s-chat", "", "")
	if !ok || !activated || windowID != "w1" {
		t.Fatalf("应激活持有点的对话窗口：window_id=%q activated=%v ok=%v", windowID, activated, ok)
	}
	if got := len(r.list()); got != 1 {
		t.Fatalf("不得新建窗口，list=%d", got)
	}
}

// TestOpenChatIdempotentWithoutOwner：无归属时既有 bySession 幂等分支不变（重复 open = 激活）。
func TestOpenChatIdempotentWithoutOwner(t *testing.T) {
	env := newOwnerTestEnv(t, nil)
	r := newWindowRegistry()
	h := &windowHost{role: roleChat, instID: "inst-chat", windowID: "w1", sessionID: "s-idem"}
	r.mu.Lock()
	r.byID["w1"] = h
	r.bySession["s-idem"] = "w1"
	r.mu.Unlock()

	windowID, activated, ok := r.open(env, nil, nil, "s-idem", "", "")
	if !ok || !activated || windowID != "w1" {
		t.Fatalf("无归属时仍应复用既有窗口：window_id=%q activated=%v ok=%v", windowID, activated, ok)
	}
	// 归属分支不得误命中（无主人）
	if _, ok := r.ownerRedirect(env, "s-idem"); ok {
		t.Fatal("无归属时 ownerRedirect 应返回 false（走既有流程）")
	}
}

// TestOwnerReleasedOnWindowClose：窗口关闭（finish）→ 该实例名下归属整窗释放。
func TestOwnerReleasedOnWindowClose(t *testing.T) {
	bus := newTestBus(t)
	env := newOwnerTestEnv(t, bus)
	r := env.windows // finish 走 env 的进程级窗口表（h.proj = nil）
	br := &stubBridge{id: "inst-chat", bus: bus}
	h := &windowHost{
		role: roleChat, instID: "inst-chat", windowID: "w1", sessionID: "s-close",
		br: br, done: make(chan struct{}),
	}
	r.mu.Lock()
	r.byID["w1"] = h
	r.bySession["s-close"] = "w1"
	r.mu.Unlock()
	env.setOwner("s-close", "inst-chat", "t-1")

	h.finish(env) // 窗口关闭收尾（真实路径：instance-exit → 整窗释放）

	if got := env.ownerInstance("s-close"); got != "" {
		t.Fatalf("窗口关闭应释放其名下归属，got %q", got)
	}
	if len(r.list()) != 0 {
		t.Fatalf("窗口应已出表：%+v", r.list())
	}
}

// TestOwnerMirrorFromTurnEvents：归属镜像来自既有事件 —— turn-start 置位；session-complete 后
// **空闲复核**（归属窗口已不存在 → 按无活动处理）释放；别的实例的 complete 不影响本归属。
func TestOwnerMirrorFromTurnEvents(t *testing.T) {
	bus := newTestBus(t)
	env := newOwnerTestEnv(t, bus)

	emit := func(typ, session, instance, turn string) {
		bus.Emit(context.Background(), typ, []byte(`{"session":"`+session+
			`","instance_id":"`+instance+`","turn":"`+turn+`"}`))
	}

	// turn-start → owner = 该实例
	emit(msgkeys.TopicSessionTurnStart, "s-ev", "inst-a", "t-1")
	waitOwner := func(session, want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && env.ownerInstance(session) != want {
			time.Sleep(20 * time.Millisecond)
		}
		if got := env.ownerInstance(session); got != want {
			t.Fatalf("归属镜像 = %q, want %q", got, want)
		}
	}
	waitOwner("s-ev", "inst-a")

	// 别的实例的 session-complete（turn 不同）→ 不影响（防串清）
	emit(msgkeys.TopicSessionComplete, "s-ev", "inst-b", "t-1")
	time.Sleep(100 * time.Millisecond)
	if got := env.ownerInstance("s-ev"); got != "inst-a" {
		t.Fatalf("他实例的 session-complete 不得清本归属，got %q", got)
	}

	// 本轮 session-complete → 空闲复核（无归属窗口 → 宁放不挡）→ 释放
	emit(msgkeys.TopicSessionComplete, "s-ev", "inst-a", "t-1")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && env.ownerInstance("s-ev") != "" {
		time.Sleep(20 * time.Millisecond)
	}
	if got := env.ownerInstance("s-ev"); got != "" {
		t.Fatalf("空闲复核后应释放归属，got %q", got)
	}
}

// TestOwnerTurnEpochGuardsRelease：上一轮的 session-complete 不得清掉**新一轮**（turn-start 已重占）
// 的归属（turn 世代守卫）。
func TestOwnerTurnEpochGuardsRelease(t *testing.T) {
	bus := newTestBus(t)
	env := newOwnerTestEnv(t, bus)
	emit := func(typ, turn string) {
		bus.Emit(context.Background(), typ, []byte(`{"session":"s-epoch","instance_id":"inst-a","turn":"`+turn+`"}`))
	}
	emit(msgkeys.TopicSessionTurnStart, "t-1")
	emit(msgkeys.TopicSessionTurnStart, "t-2") // 新一轮已起（如 inbox 排队被消费）
	emit(msgkeys.TopicSessionComplete, "t-1")  // 上一轮迟到的终态
	time.Sleep(150 * time.Millisecond)
	if rec, ok := env.ownerOf("s-epoch"); !ok || rec.turn != "t-2" {
		t.Fatalf("迟到终态不得清新一轮归属：%+v ok=%v", rec, ok)
	}
}
