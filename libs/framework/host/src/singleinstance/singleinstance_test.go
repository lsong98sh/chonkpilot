package singleinstance

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func withTempLocalAppData(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
}

// TestGlobalPathMachineScoped：整机级路径不随 HOME/LOCALAPPDATA 变化；测试隔离用
// CHONKPILOT_INSTANCE_DIR 显式覆盖到临时目录。
func TestGlobalPathMachineScoped(t *testing.T) {
	t.Setenv("CHONKPILOT_INSTANCE_DIR", "")
	p := GlobalPath()
	if filepath.Base(p) != "global.sock" {
		t.Fatalf("GlobalPath=%q 应以 global.sock 结尾", p)
	}
	if !strings.Contains(strings.ToLower(p), "chonkpilot") {
		t.Fatalf("GlobalPath=%q 应在 chonkpilot 目录下", p)
	}
	// 按用户的 LOCALAPPDATA 变化不得影响整机路径。
	userDir := t.TempDir()
	t.Setenv("LOCALAPPDATA", userDir)
	if got := GlobalPath(); got != p {
		t.Fatalf("GlobalPath 不应受 LOCALAPPDATA 影响: %q != %q", got, p)
	}
	// 测试隔离覆盖。
	iso := t.TempDir()
	t.Setenv("CHONKPILOT_INSTANCE_DIR", iso)
	if got, want := GlobalPath(), filepath.Join(iso, "global.sock"); got != want {
		t.Fatalf("CHONKPILOT_INSTANCE_DIR 覆盖失败: got %q want %q", got, want)
	}
}

// TestAcquireGlobalSingleton：同一实例目录只能有一个持有者；释放后可重新获取。
func TestAcquireGlobalSingleton(t *testing.T) {
	t.Setenv("CHONKPILOT_INSTANCE_DIR", t.TempDir())
	a, err := AcquireGlobal()
	if err != nil {
		t.Fatalf("first AcquireGlobal: %v", err)
	}
	if _, err := AcquireGlobal(); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second AcquireGlobal 应为 ErrAlreadyRunning, got %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	b, err := AcquireGlobal()
	if err != nil {
		t.Fatalf("re-AcquireGlobal after close: %v", err)
	}
	_ = b.Close()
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

	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, dup := 0, 0
	var other []error
	insts := make([]*Instance, 0, 1)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			inst, err := Acquire(root)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
				insts = append(insts, inst)
			case errors.Is(err, ErrAlreadyRunning):
				dup++
			default:
				other = append(other, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(other) != 0 {
		t.Fatalf("败者必须得到明确的 ErrAlreadyRunning，不得是清理/设施错误：%v", other)
	}
	if wins != 1 || dup != n-1 {
		t.Fatalf("并发双启应恰好一个赢家、其余均为重复：wins=%d dup=%d other=%d", wins, dup, len(other))
	}
	if len(insts) != 1 {
		t.Fatalf("赢家实例数应为 1，实际 %d", len(insts))
	}
	if err := insts[0].Close(); err != nil {
		t.Fatalf("Close 赢家: %v", err)
	}
	// 锁释放后，新的 acquire 必须成功（不能残留在「永远判重」状态）。
	again, err := Acquire(root)
	if err != nil {
		t.Fatalf("锁释放后应可再次获取: %v", err)
	}
	if !dialOK(again.Path()) {
		t.Fatalf("再次获取的实例应可 dial: %s", again.Path())
	}
	if err := again.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestAcquireResidualSocketAndLockRecovered：进程崩溃后 socket 与仲裁锁文件都残留
// （锁已随进程由内核释放），新进程必须能回收并取得单例。
func TestAcquireResidualSocketAndLockRecovered(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")
	p := Path(root)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p, lockPath(p)} {
		if err := os.WriteFile(f, []byte("stale"), 0o644); err != nil {
			t.Fatalf("写残留 %s: %v", f, err)
		}
	}
	inst, err := Acquire(root)
	if err != nil {
		t.Fatalf("残留 socket + 锁文件应可回收: %v", err)
	}
	if !dialOK(p) {
		t.Fatal("回收后实例应可 dial")
	}
	_ = inst.Close()
}

// TestAcquireAfterHolderProcessExit：真实跨进程验证 —— 持锁进程存活期间新进程只能
// 得到 ErrAlreadyRunning；持锁进程不 Close 直接退出（模拟崩溃）后 socket 文件残留，
// OS 锁由内核释放，新进程必须能回收并取得单例。
func TestAcquireAfterHolderProcessExit(t *testing.T) {
	withTempLocalAppData(t)
	root := filepath.Join(t.TempDir(), ".chonkpilot")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("定位测试二进制: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestAcquireHelperProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CHONKPILOT_SI_HELPER=1", "CHONKPILOT_SI_ROOT="+root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动持锁子进程: %v", err)
	}
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "READY" {
				close(ready)
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("15s 内未等到持锁子进程 READY")
	}

	if _, err := Acquire(root); !errors.Is(err, ErrAlreadyRunning) {
		_ = cmd.Process.Kill()
		t.Fatalf("持锁进程存活时应返回 ErrAlreadyRunning，实际 %v", err)
	}

	// 关闭 stdin → 子进程返回且故意不 Close：socket 文件残留、进程退出时 OS 释放锁。
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("持锁子进程退出: %v", err)
	}

	inst, err := Acquire(root)
	if err != nil {
		t.Fatalf("持锁进程退出后应可回收残留 socket: %v", err)
	}
	if !dialOK(inst.Path()) {
		t.Fatalf("回收后的实例应可 dial: %s", inst.Path())
	}
	_ = inst.Close()
}

// TestAcquireHelperProcess 是 TestAcquireAfterHolderProcessExit 的子进程夹具：
// 取到单例后打印 READY 并阻塞在 stdin；返回时故意不 Close（模拟进程退出/崩溃）。
func TestAcquireHelperProcess(t *testing.T) {
	if os.Getenv("CHONKPILOT_SI_HELPER") != "1" {
		return
	}
	inst, err := Acquire(os.Getenv("CHONKPILOT_SI_ROOT"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper Acquire: %v\n", err)
		os.Exit(2)
	}
	fmt.Println("READY")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = inst.Path() // 保证实例存活到进程退出（阻止过早被 GC finalizer 关闭）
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
