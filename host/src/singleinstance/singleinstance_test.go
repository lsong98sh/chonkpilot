package singleinstance

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func withTempLocalAppData(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
}

func TestDataRootFingerprint(t *testing.T) {
	base := `E:\TEMP\ck-pf-a\.chonkpilot`
	fp := DataRootFingerprint(base)
	if fp == "" || len(fp) != 16 {
		t.Fatalf("指纹应非空且为 16 个十六进制字符，实际=%q", fp)
	}
	for _, same := range []string{
		`e:\temp\ck-pf-a\.chonkpilot`,
		`E:/TEMP/ck-pf-a/.chonkpilot`,
		`E:\TEMP\ck-pf-a\.chonkpilot\`,
		` E:\TEMP\ck-pf-a\.chonkpilot `,
	} {
		if got := DataRootFingerprint(same); got != fp {
			t.Fatalf("规范化后应得同一指纹：%q → %q，期望 %q", same, got, fp)
		}
	}
	if DataRootFingerprint(`E:\TEMP\ck-pf-b\.chonkpilot`) == fp {
		t.Fatal("不同数据根不应得到同一指纹")
	}
	if DataRootFingerprint("") != "" || DataRootFingerprint("   ") != "" {
		t.Fatal("空数据根指纹应为空")
	}
}

func TestAcquireFirstAndSecond(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")

	inst, err := Acquire(root)
	if err != nil {
		t.Fatalf("首启应成功: %v", err)
	}
	if inst.Path() == "" {
		t.Fatal("实例路径不应为空")
	}
	_, err = Acquire(root)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("二次启动应返回 ErrAlreadyRunning，实际 %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(inst.Path()); !os.IsNotExist(err) {
		t.Fatalf("Close 后 socket 文件应被移除，stat err=%v", err)
	}
	inst2, err := Acquire(root)
	if err != nil {
		t.Fatalf("释放后应可再次获取: %v", err)
	}
	_ = inst2.Close()
}

func TestAcquireDifferentRootsCoexist(t *testing.T) {
	withTempLocalAppData(t)
	a, err := Acquire(filepath.Join(t.TempDir(), "a", ".chonkpilot"))
	if err != nil {
		t.Fatalf("A: %v", err)
	}
	defer a.Close()
	b, err := Acquire(filepath.Join(t.TempDir(), "b", ".chonkpilot"))
	if err != nil {
		t.Fatalf("不同数据根应可并存: %v", err)
	}
	defer b.Close()
}

func TestAcquireStaleFileRecovered(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")
	p := Path(root)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	// 模拟崩溃残留：普通文件占位（无监听者）。
	if err := os.WriteFile(p, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst, err := Acquire(root)
	if err != nil {
		t.Fatalf("残留文件应可恢复: %v", err)
	}
	_ = inst.Close()
}

func TestAcquireConcurrentOnlyOneWins(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")

	const n = 4
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, dup := 0, 0
	insts := make([]*Instance, 0, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			inst, err := Acquire(root)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				wins++
				insts = append(insts, inst)
			} else if errors.Is(err, ErrAlreadyRunning) {
				dup++
			}
		}()
	}
	wg.Wait()
	for _, i := range insts {
		_ = i.Close()
	}
	if wins != 1 {
		t.Fatalf("并发双启应只有一个赢家，wins=%d dup=%d", wins, dup)
	}
}

// TestSendDeliversCommand：第二实例 Send → 既有实例 handler 收到同一条命令。
func TestSendDeliversCommand(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")
	inst, err := Acquire(root)
	if err != nil {
		t.Fatalf("首启应成功: %v", err)
	}
	defer inst.Close()

	got := make(chan Command, 1)
	inst.SetHandler(func(c Command) { got <- c })

	want := Command{Cmd: CmdActivate, WorkDir: `E:\work\demo`}
	if err := Send(root, want); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case c := <-got:
		if c != want {
			t.Fatalf("命令不一致：got %+v want %+v", c, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("2s 内未收到命令")
	}
}

// TestSendBeforeHandlerBuffered：业务尚未装 handler 时收到的命令只留最新一条，装 handler 时补发。
func TestSendBeforeHandlerBuffered(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")
	inst, err := Acquire(root)
	if err != nil {
		t.Fatalf("首启应成功: %v", err)
	}
	defer inst.Close()

	if err := Send(root, Command{Cmd: CmdActivate, WorkDir: `E:\a`}); err != nil {
		t.Fatalf("Send(1): %v", err)
	}
	waitPending(t, inst, `E:\a`)
	if err := Send(root, Command{Cmd: CmdActivate, WorkDir: `E:\b`}); err != nil {
		t.Fatalf("Send(2): %v", err)
	}
	waitPending(t, inst, `E:\b`)

	var got []Command
	inst.SetHandler(func(c Command) { got = append(got, c) })
	if len(got) != 1 || got[0].WorkDir != `E:\b` {
		t.Fatalf("应只补发最新一条，实际 %+v", got)
	}
}

// waitPending 等 accept 侧把命令写入缓存（Send 只保证写完成，不保证对端已读）。
func waitPending(t *testing.T, inst *Instance, workDir string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		inst.mu.Lock()
		p := inst.pending
		inst.mu.Unlock()
		if p != nil && p.WorkDir == workDir {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("2s 内未缓存命令 %s（pending=%+v）", workDir, p)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSendNoInstanceFails：没有实例在听 → Send 返回 error（调用方据此回落提示）。
func TestSendNoInstanceFails(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")
	if err := Send(root, Command{Cmd: CmdActivate}); err == nil {
		t.Fatal("无实例时 Send 应返回 error")
	}
}

// TestReadCommandRejects：旧探针（空）/ 超长 / 非法 JSON / 缺 cmd 一律忽略。
func TestReadCommandRejects(t *testing.T) {
	cases := map[string]string{
		"empty":    "",
		"garbage":  "not-json\n",
		"no-cmd":   `{"workdir":"E:\\x"}` + "\n",
		"too-long": `{"cmd":"activate","workdir":"` + string(make([]byte, maxCommandLen)) + `"}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			go func() {
				_, _ = client.Write([]byte(payload))
				_ = client.Close()
			}()
			if _, ok := readCommand(server); ok {
				t.Fatalf("%s 应被忽略", name)
			}
		})
	}
}
