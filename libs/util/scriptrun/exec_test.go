package scriptrun

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunFileRejectsRelative R-11：file 参数为相对路径 → 参数级错误。
func TestRunFileRejectsRelative(t *testing.T) {
	_, err := Run(context.Background(), Options{Runtime: "python", File: "script.py"})
	if err == nil {
		t.Fatal("相对 file 应失败")
	}
	if !strings.Contains(err.Error(), "file") || !strings.Contains(err.Error(), "script.py") {
		t.Fatalf("错误消息应指明 file 与原值，got %q", err.Error())
	}
}

// TestRunFileAcceptsAbsolute 绝对路径不再被路径校验拦截（后续因脚本不存在而失败）。
func TestRunFileAcceptsAbsolute(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "not-exist.py")
	t.Setenv("CHONKPILOT_INTERPRETERS", `{"python":"python"}`)
	_, err := Run(context.Background(), Options{Runtime: "python", File: abs})
	if err == nil {
		t.Fatal("不存在的绝对脚本应失败")
	}
	if strings.Contains(err.Error(), "路径必须是绝对路径") {
		t.Fatalf("绝对路径不应触发 R-11 拒绝，got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "脚本文件不存在") {
		t.Fatalf("应因脚本不存在失败，got %q", err.Error())
	}
}

// TestRunCwdRejectsRelative R-11：cwd（运行目录）为相对路径 → 参数级错误。
func TestRunCwdRejectsRelative(t *testing.T) {
	_, err := Run(context.Background(), Options{Runtime: "cmd", Command: "echo hi", Cwd: "sub/dir"})
	if err == nil {
		t.Fatal("相对 cwd 应失败")
	}
	if !strings.Contains(err.Error(), "cwd") || !strings.Contains(err.Error(), "sub/dir") {
		t.Fatalf("错误消息应指明 cwd 与原值，got %q", err.Error())
	}
}

// TestRunInterpreterRejectsRelative R-11：interpreter 为相对路径 → 参数级错误。
func TestRunInterpreterRejectsRelative(t *testing.T) {
	_, err := Run(context.Background(), Options{Runtime: "python", Command: "print(1)", Interpreter: "python"})
	if err == nil {
		t.Fatal("相对 interpreter 应失败")
	}
	if !strings.Contains(err.Error(), "interpreter") || !strings.Contains(err.Error(), "python") {
		t.Fatalf("错误消息应指明 interpreter 与原值，got %q", err.Error())
	}
}

// TestRunCommandFileEitherOr：command 与 file 必须且仅有一个有值。
func TestRunCommandFileEitherOr(t *testing.T) {
	if _, err := Run(context.Background(), Options{Runtime: "shell"}); err == nil ||
		!strings.Contains(err.Error(), "必须且仅有一个") {
		t.Fatalf("两者皆空应失败，got %v", err)
	}
	if _, err := Run(context.Background(), Options{Runtime: "shell", Command: "echo hi", File: `C:\x.ps1`}); err == nil ||
		!strings.Contains(err.Error(), "必须且仅有一个") {
		t.Fatalf("两者皆有应失败，got %v", err)
	}
}

// TestRunRuntimeWhitelist：未知 runtime 拒绝；空 runtime 归一为 shell。
func TestRunRuntimeWhitelist(t *testing.T) {
	if _, err := Run(context.Background(), Options{Runtime: "haskell", Command: "x"}); err == nil ||
		!strings.Contains(err.Error(), "不支持的 runtime") {
		t.Fatalf("未知 runtime 应失败，got %v", err)
	}
	rt, err := normalizeRuntime("")
	if err != nil || rt != "shell" {
		t.Fatalf("空 runtime 应归一为 shell，got %q err=%v", rt, err)
	}
	for _, name := range []string{"shell", "cmd", "bash", "python", "js", "powershell", "vbs", "java"} {
		if _, err := normalizeRuntime(name); err != nil {
			t.Fatalf("白名单 runtime %q 被拒绝: %v", name, err)
		}
	}
}

// TestJavaTempScriptExtIsJava 回归 I-80：java 临时脚本扩展名必须为 .java。
func TestJavaTempScriptExtIsJava(t *testing.T) {
	script := "public class Hello { public static void main(String[] a){ System.out.println(\"x\"); } }"
	argv, cleanup, err := buildCommand("java", "javafake", script, "")
	if err != nil {
		t.Fatalf("buildCommand: %v", err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	if len(argv) != 2 {
		t.Fatalf("argv = %v, want [interp, script]", argv)
	}
	if ext := filepath.Ext(argv[1]); ext != ".java" {
		t.Fatalf("java 临时脚本扩展名 = %q, want .java", ext)
	}
	if b, err := os.ReadFile(argv[1]); err != nil || string(b) != script {
		t.Fatalf("临时脚本内容不符：err=%v content=%q", err, string(b))
	}
}

// TestDefaultRuntimeShellUsesPowerShell 白盒：缺省 runtime=shell 在 Windows 走 PowerShell
// （`-NoProfile -NonInteractive -Command`），保证老 task_run 调用的 PowerShell 语法继续有效。
func TestDefaultRuntimeShellUsesPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("仅 Windows 断言 PowerShell argv")
	}
	rt, err := normalizeRuntime("")
	if err != nil {
		t.Fatalf("normalizeRuntime: %v", err)
	}
	argv, cleanup, err := buildCommand(rt, defaultPowerShell(), "echo hi", "")
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		t.Fatalf("buildCommand: %v", err)
	}
	want := []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", "echo hi"}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %v, want %v", argv, want)
	}

	// file 形态：同前缀 + -File
	argv, _, err = buildCommand(rt, defaultPowerShell(), "", `C:\tmp\a.ps1`)
	if err != nil {
		t.Fatalf("buildCommand(file): %v", err)
	}
	want = []string{"powershell", "-NoProfile", "-NonInteractive", "-File", `C:\tmp\a.ps1`}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("file argv = %v, want %v", argv, want)
	}

	// 配置成 cmd 时回落 cmd 语义（/c）
	argv, _, err = buildCommand(rt, "C:\\Windows\\System32\\cmd.exe", "echo hi", "")
	if err != nil {
		t.Fatalf("buildCommand(cmd interp): %v", err)
	}
	if len(argv) != 3 || argv[1] != "/c" {
		t.Fatalf("cmd 覆盖 argv = %v, want [cmd /c echo hi]", argv)
	}
}

// TestRunShellCommandExecutes 端到端：缺省 runtime=shell 跑一条命令并返回输出。
func TestRunShellCommandExecutes(t *testing.T) {
	res, err := Run(context.Background(), Options{Command: "echo ck-task-run-ok", Timeout: 60 * time.Second})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("应执行成功，got %+v", res)
	}
	if res.Runtime != "shell" || !strings.Contains(res.Output, "ck-task-run-ok") {
		t.Fatalf("runtime/输出不符: %+v", res)
	}
}

// TestRunTimeoutKillsTree：超时 → ok:false + 超时文案（且进程树被杀，Run 及时返回）。
func TestRunTimeoutKillsTree(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("超时用例使用 Windows 的 ping / cmd")
	}
	start := time.Now()
	res, err := Run(context.Background(), Options{
		Runtime: "cmd", Command: "ping -n 6 127.0.0.1", Timeout: 1 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.OK {
		t.Fatalf("超时应 ok:false，got %+v", res)
	}
	if !strings.Contains(res.Error, "超时") {
		t.Fatalf("错误文案应含「超时」，got %q", res.Error)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("超时未及时返回：%v", elapsed)
	}
}

// TestRequiresElevationClassification：启动错误 740 / 5 → 需提权；普通错误 → 否。
func TestRequiresElevationClassification(t *testing.T) {
	if !requiresElevation(syscall.Errno(740)) {
		t.Fatal("ERROR_ELEVATION_REQUIRED(740) 应判定为需提权")
	}
	if !requiresElevation(syscall.Errno(5)) {
		t.Fatal("启动 ERROR_ACCESS_DENIED(5) 应判定为需提权")
	}
	if requiresElevation(errors.New("boom")) {
		t.Fatal("普通错误不应判定为需提权")
	}
}

// TestRequiresElevationExit5NotElevation（2026-11-09）：运行期退出码 5 是普通失败，
// 不得再被误判为“需要管理员权限”。
func TestRequiresElevationExit5NotElevation(t *testing.T) {
	argv := []string{"sh", "-c", "exit 5"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd", "/c", "exit 5"}
	}
	err := exec.Command(argv[0], argv[1:]...).Run()
	if err == nil {
		t.Fatal("exit 5 应返回错误")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 5 {
		t.Fatalf("前置条件失败：期望 ExitError(5)，got %v", err)
	}
	if requiresElevation(err) {
		t.Fatal("运行期 exit 5 不应判定为需提权")
	}
}

// TestMergeChildEnvCaseInsensitive（2026-11-09）：Windows 下 env 名大小写不敏感，
// group 的 `Path` 覆盖 base 的 `PATH`，子进程只保留一份。
func TestMergeChildEnvCaseInsensitive(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("大小写不敏感仅 Windows")
	}
	out := mergeChildEnv([]string{"PATH=old", "FOO=1"}, map[string]string{"Path": "new"})
	if got := getEnvFold(out, "PATH"); got != "new" {
		t.Fatalf("PATH 未被覆盖为 new：%q", got)
	}
	count := 0
	for _, kv := range out {
		i := strings.IndexByte(kv, '=')
		if i >= 0 && strings.EqualFold(kv[:i], "PATH") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("子进程应只保留一份 PATH，got %d：%v", count, out)
	}
}

// TestBuildCommandShellFileWindows（2026-11-09）：Windows `shell + file` 按扩展名分派。
func TestBuildCommandShellFileWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("仅 Windows 的 shell + file 分派")
	}
	cases := []struct {
		file string
		want []string
	}{
		{`C:\tmp\a.ps1`, []string{"powershell", "-NoProfile", "-NonInteractive", "-File", `C:\tmp\a.ps1`}},
		{`C:\tmp\a.bat`, []string{"cmd", "/c", `C:\tmp\a.bat`}},
		{`C:\tmp\a.cmd`, []string{"cmd", "/c", `C:\tmp\a.cmd`}},
		{`C:\tmp\a.exe`, []string{`C:\tmp\a.exe`}},
		{`C:\tmp\a.com`, []string{`C:\tmp\a.com`}},
	}
	for _, c := range cases {
		argv, cleanup, err := buildCommand("shell", "powershell", "", c.file)
		if cleanup != nil {
			cleanup()
		}
		if err != nil {
			t.Fatalf("%s: buildCommand 失败: %v", c.file, err)
		}
		if strings.Join(argv, "\x00") != strings.Join(c.want, "\x00") {
			t.Fatalf("%s: argv = %v, want %v", c.file, argv, c.want)
		}
	}
	_, _, err := buildCommand("shell", "powershell", "", `C:\tmp\a.txt`)
	if err == nil || !strings.Contains(err.Error(), "shell 只能执行") {
		t.Fatalf("未知扩展名应明确报错，got %v", err)
	}
}

// TestOutputCaptureWritesFile（2026-11-09）：超过 limit 时完整输出落盘，
// 预览 ≤ limit，total/truncated 正确；文件创建失败时降级为截断。
func TestOutputCaptureWritesFile(t *testing.T) {
	dir := t.TempDir()
	const limit = 10
	full := strings.Repeat("0123456789", 5) // 50 字节
	w := newOutputCapture(limit, dir)
	if _, err := w.Write([]byte(full[:7])); err != nil {
		t.Fatal(err)
	}
	if w.OutputFile() != "" {
		t.Fatal("未超限不应创建文件")
	}
	if _, err := w.Write([]byte(full[7:])); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if !w.Dropped() {
		t.Fatal("超限应 Dropped()=true")
	}
	if w.Total() != int64(len(full)) {
		t.Fatalf("total = %d, want %d", w.Total(), len(full))
	}
	if got := w.OutputBytes(); got != limit {
		t.Fatalf("预览字节 = %d, want %d", got, limit)
	}
	path := w.OutputFile()
	if path == "" {
		t.Fatal("落盘文件路径为空")
	}
	if !strings.HasPrefix(filepath.Base(path), "task-run-") || !strings.HasSuffix(path, ".log") {
		t.Fatalf("文件名不符 task-run-*.log：%s", path)
	}
	if err := w.FileError(); err != nil {
		t.Fatalf("落盘不应失败：%v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取落盘文件失败：%v", err)
	}
	if string(b) != full {
		t.Fatalf("文件内容不完整：got %q want %q", string(b), full)
	}

	// 文件创建失败 → fileErr 记录、无 output_file、预览仍截断。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := newOutputCapture(limit, filepath.Join(blocker, "sub"))
	if _, err := bad.Write([]byte(full)); err != nil {
		t.Fatal(err)
	}
	bad.Close()
	if bad.FileError() == nil {
		t.Fatal("目录不可创建时应记录 FileError")
	}
	if bad.OutputFile() != "" {
		t.Fatalf("落盘失败不应返回 output_file，got %q", bad.OutputFile())
	}
	if !bad.Dropped() || bad.OutputBytes() != limit {
		t.Fatalf("落盘失败应降级为截断：dropped=%v bytes=%d", bad.Dropped(), bad.OutputBytes())
	}
}

// TestElevationMessageContainsCommandLine：拒绝访问提示必须附**原命令行**（供用户复制）。
func TestElevationMessageContainsCommandLine(t *testing.T) {
	const cmd = `net session /delete`
	msg := ElevationMessage(cmd, "exit status 5")
	if !strings.Contains(msg, cmd) {
		t.Fatalf("提示文案应含原命令行 %q，got %q", cmd, msg)
	}
	if !strings.Contains(msg, "管理员") || !strings.Contains(msg, "PowerShell") {
		t.Fatalf("提示文案应说明需管理员身份并给出 PowerShell/CMD 指引，got %q", msg)
	}
}

// TestRunRequiresUnsupported：非 python/js 的 runtime 不支持 requires。
func TestRunRequiresUnsupported(t *testing.T) {
	_, err := Run(context.Background(), Options{
		Runtime: "powershell", Command: "echo hi", Requires: []string{"x"},
	})
	if err == nil || !strings.Contains(err.Error(), "暂不支持 requires") {
		t.Fatalf("应报 requires 不支持，got %v", err)
	}
}

// TestRunRequiresNeedsDepsDir（P0）：python/js 的 requires 必须给项目内依赖目录，
// 缺失时明确拒绝（不得退回全局 site-packages / node_modules）。
func TestRunRequiresNeedsDepsDir(t *testing.T) {
	for _, rt := range []string{"python", "js"} {
		_, err := Run(context.Background(), Options{
			Runtime: rt, Command: "echo hi", Requires: []string{"x"},
			Interpreters: map[string]string{"python": "python", "js": "node"},
		})
		if err == nil || !strings.Contains(err.Error(), "项目内依赖目录") {
			t.Fatalf("%s: 缺少 DepsDir 应拒绝安装，got %v", rt, err)
		}
	}
}

// TestDepsEnv 依赖目录注入：python → PYTHONPATH/PATH；js → NODE_PATH/PATH。
func TestDepsEnv(t *testing.T) {
	deps := filepath.Join(t.TempDir(), ".chonkpilot", "deps")
	env := depsEnv([]string{"PATH=/usr/bin", "Path=C:\\old"}, "python", deps)
	if got := getEnvFold(env, "PYTHONPATH"); got != deps {
		t.Fatalf("python PYTHONPATH=%q want %q", got, deps)
	}
	if got := getEnvFold(env, "PATH"); !strings.HasPrefix(got, filepath.Join(deps, "bin")) {
		t.Fatalf("python PATH 未前置依赖 bin：%q", got)
	}
	env = depsEnv(nil, "js", deps)
	if got := getEnvFold(env, "NODE_PATH"); got != filepath.Join(deps, "node_modules") {
		t.Fatalf("js NODE_PATH=%q", got)
	}
	if got := getEnvFold(env, "PATH"); !strings.HasPrefix(got, filepath.Join(deps, "node_modules", ".bin")) {
		t.Fatalf("js PATH 未前置 node_modules/.bin：%q", got)
	}
	if got := getEnvFold(env, "npm_config_cache"); got != filepath.Join(deps, ".cache", "npm") {
		t.Fatalf("js npm cache=%q", got)
	}
}

// TestInstallRequiresInstallsIntoDeps（离线可用）：给个人项目目录 + 不存在的包名会失败，
// 但断言错误里包含项目内安装目录，证明安装目标已改到 deps（不会在 site-packages 侧）。
// 只有解释器存在时才执行（避免 CI 无 python）。
func TestInstallRequiresInstallsIntoDeps(t *testing.T) {
	if _, err := exec.LookPath("python"); err != nil {
		t.Skip("无 python")
	}
	deps := filepath.Join(t.TempDir(), "deps")
	if err := os.MkdirAll(deps, 0o755); err != nil {
		t.Fatal(err)
	}
	err := installRequires(context.Background(), Sandbox{}, "python", "python", deps,
		[]string{"chonkpilot-no-such-pkg-xyz==0.0.1"},
		append(os.Environ(), "PIP_NO_INDEX=1", "PIP_RETRIES=0"))
	if err == nil {
		t.Fatal("不存在的包应安装失败")
	}
	if !strings.Contains(err.Error(), deps) {
		t.Fatalf("错误应包含项目内安装目录 %s，got %v", deps, err)
	}
}

// TestRunEnvOverride：用户 env 覆盖继承环境并传给子进程。
func TestRunEnvOverride(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("断言使用 PowerShell 语法")
	}
	res, err := Run(context.Background(), Options{
		Command: "echo $env:CK_TASK_PROBE",
		Env:     map[string]string{"CK_TASK_PROBE": "probe-ok"},
		Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Output, "probe-ok") {
		t.Fatalf("用户 env 未生效: %+v", res)
	}
}
