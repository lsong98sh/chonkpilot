// Package scriptrun 是多 runtime 脚本执行器（task_run / crontab 等共用）。
//
// 来源：原 task 插件 `lib/scriptrun`（2026-10-31 上收 chonkpilot-util）。
//
// runtime 白名单：shell / cmd / bash / python / js / powershell / vbs / java。
// 参数：command（脚本/命令内容）与 file（脚本文件绝对路径）**二选一**；runtime 缺省 shell；
// requires（pip/npm 自动安装）；interpreter（显式解释器，优先级最高）；cwd（运行目录，
// 内部即原 workdir）；env；args；超时由调用方设定（超时即杀整棵进程树）。
//
// 解释器解析顺序：
//  1. `interpreter` 参数（可执行文件路径，受 R-11 路径约束）
//  2. 调用方配置（如 task 插件配置页的解释器路径；`shell` 另有 Shell 覆盖项）
//  3. `CHONKPILOT_INTERPRETERS` 环境变量（`{runtime: 路径}` JSON；迁移期兼容）
//  4. 系统默认（cmd/bash；Windows 的 shell = PowerShell，其它平台 = /bin/sh）
//
// Windows 的 `shell` 一律走 PowerShell（`-NoProfile -NonInteractive -Command`）；`cmd` / `bash`
// 为显式 runtime。跑 exe 不需要额外 runtime：用 `shell`（Windows = PowerShell）或 `cmd`，
// `file` = exe 路径，或 `command` = exe 路径 + 参数。
//
// 提权：**不做** elevated 参数、不走 UAC —— 以调用方进程权限运行；**启动**失败于
// ERROR_ELEVATION_REQUIRED(740) / ERROR_ACCESS_DENIED(5) 时 `ok:false` + 提示文案
// （附可复制的命令行，请用户以管理员身份打开 PowerShell / CMD 后手动粘贴执行）。
// 运行期退出码 5 只是普通非 0 失败，不再误判为需要管理员权限。
//
// 输出：默认只保留前 MaxOutput 字节预览；调用方设置 CaptureDir 时，超过上限的完整
// stdout+stderr 会写入该目录下的 `task-run-*.log`（0600，不自动删除），并在 Result 中
// 返回 output_file / output_bytes / total_bytes。
package scriptrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lsong98sh/chonkpilot-util/pathutil"
	"github.com/lsong98sh/chonkpilot-util/sandbox"
	"github.com/lsong98sh/chonkpilot-util/winproc"
)

// runtimes 支持的 runtime 白名单（与工具契约一致）。
var runtimes = map[string]struct{}{
	"shell": {}, "cmd": {}, "bash": {},
	"python": {}, "js": {}, "powershell": {}, "vbs": {}, "java": {},
}

// scriptExt 代码文件型 runtime 的临时脚本扩展名。
// java 必须为 .java：JDK 11+ 单文件源码模式（JEP 330）要求 `java <file>.java`，
// 其它扩展名会被当作类名 → ClassNotFoundException。
var scriptExt = map[string]string{
	"python": ".py", "js": ".js", "powershell": ".ps1", "vbs": ".vbs", "bash": ".sh", "java": ".java",
}

// defaultOutputLimit 是 stdout+stderr 累计读取上限（8MB）：超出即封顶丢弃尾部，
// 防脚本产出无界输出全量入内存；调用方的配置上限（MaxOutputKB）更小时以其为准。
const defaultOutputLimit = 8 << 20

// installTimeout 是依赖安装（pip/npm）的独立上限：安装可能因网络/交互而挂起。
const installTimeout = 5 * time.Minute

// installOutputLimit 是依赖安装输出的捕获上限（只用于错误详情，不落盘）。
const installOutputLimit = 64 << 10

// Options 是一次脚本执行的入参（由工具 handler 组装，不含任何配置读取）。
type Options struct {
	Runtime      string            // runtime（空 = shell；已在 Run 内归一）
	Command      string            // 脚本/命令内容（与 File 二选一）
	File         string            // 脚本文件路径（与 Command 二选一）
	Cwd          string            // 运行目录（空 = 不设置）
	InstanceID   string            // 调用实例（解析 !/ 临时目录）
	Requires     []string          // 依赖（python → pip install；js → npm install）
	Interpreter  string            // 显式解释器（优先级最高）
	Env          map[string]string // 用户显式环境变量（同名覆盖）
	DepsDir      string            // 依赖安装目录（Requires 非空时必填；项目内目录，禁止写全局 site-packages/node_modules）
	Args         []string          // 追加到命令行的参数
	Interpreters map[string]string // 调用方配置：runtime → 解释器（含 shell 覆盖）
	Timeout      time.Duration     // 超时（<=0 → 120s；超时杀整棵进程树）
	MaxOutput    int               // 输出字节上限（<=0 → 8MB）
	CaptureDir   string            // 输出超限时完整 stdout+stderr 落盘目录（空 = 不落盘，保持旧行为）
	Sandbox      Sandbox           // 进程级写隔离（缺省零值 = 不隔离）
}

// Sandbox 是脚本执行的进程级写隔离参数（Windows：Low IL + Job Object；只限写、不限读）。
//
// 调用方职责：Enabled 时先对 Writable 中各目录调用 [sandbox.EnsureLowIL]（幂等），
// 否则子进程对它们也只能读不能写（fail-closed）。平台不支持时本包降级为普通执行。
type Sandbox struct {
	Enabled  bool
	Writable []string // 允许写目录（须已打 Low IL 标签）
	Limits   sandbox.Limits
}

// Result 是一次执行的结果（形状沿用 task_run）。
type Result struct {
	Runtime   string `json:"runtime"`
	Command   string `json:"command"`
	Cwd       string `json:"cwd"`
	ExitCode  int    `json:"exit_code"`
	MS        int64  `json:"ms"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`

	// 输出落盘（2026-11-09）：仅当输出超过 MaxOutput 且调用方给了 CaptureDir 时才有文件。
	OutputFile      string `json:"output_file,omitempty"`       // 完整输出文件绝对路径
	OutputBytes     int64  `json:"output_bytes"`                // Output 预览字节数（不含截断提示）
	TotalBytes      int64  `json:"total_bytes"`                 // stdout+stderr 原始总字节数
	OutputFileError string `json:"output_file_error,omitempty"` // 落盘失败原因（失败时降级为截断）
}

// Run 执行一次脚本/命令。返回的 error 表示**参数级/前置条件**失败（runtime 非法、
// command 与 file 二选一违规、路径不合规、解释器未配置、依赖安装失败等）；
// 运行期失败（退出码非 0、超时、拒绝访问）以 Result{OK:false, Error} 返回。
func Run(ctx context.Context, opt Options) (Result, error) {
	rt, err := normalizeRuntime(opt.Runtime)
	if err != nil {
		return Result{}, err
	}
	command := strings.TrimSpace(opt.Command)
	filePath := strings.TrimSpace(opt.File)
	if (command == "") == (filePath == "") {
		return Result{}, errors.New("command 与 file 必须且仅有一个有值")
	}

	cwd, msg := pathutil.Resolve(strings.TrimSpace(opt.Cwd), opt.InstanceID)
	if msg != "" {
		return Result{}, errors.New("cwd：" + msg)
	}
	if filePath != "" {
		resolved, msg := pathutil.Resolve(filePath, opt.InstanceID)
		if msg != "" {
			return Result{}, errors.New("file：" + msg)
		}
		filePath = resolved
	}

	interp, err := resolveInterpreter(rt, opt.Interpreter, opt.Interpreters, opt.InstanceID)
	if err != nil {
		return Result{}, err
	}

	// 宿主注入环境（R-11 二次升级）：本进程 CHONKPILOT_* → 子进程环境；用户显式 env 优先。
	childEnv := mergeChildEnv(os.Environ(), pathutil.HostEnv(), opt.Env)

	// 计时从依赖安装之前开始：Result.MS 包含 pip/npm 安装耗时（可能数十秒）。
	start := time.Now()

	if len(opt.Requires) > 0 {
		deps := strings.TrimSpace(opt.DepsDir)
		if deps == "" {
			if rt != "python" && rt != "js" {
				return Result{}, fmt.Errorf("runtime %s 暂不支持 requires 依赖安装", rt)
			}
			// 安全边界：没有项目内依赖目录就不安装，避免以插件进程权限写全局
			// site-packages / node_modules（P0，2026-11-08）。
			return Result{}, errors.New("requires 需要项目内依赖目录（DepsDir）：拒绝安装到全局 site-packages / node_modules")
		}
		depsAbs, msg := pathutil.Resolve(deps, opt.InstanceID)
		if msg != "" {
			return Result{}, errors.New("依赖目录：" + msg)
		}
		if err := os.MkdirAll(depsAbs, 0o755); err != nil {
			return Result{}, fmt.Errorf("创建项目内依赖目录失败（%s）：%w", depsAbs, err)
		}
		childEnv = depsEnv(childEnv, rt, depsAbs)
		if err := installRequires(ctx, installSandbox(opt.Sandbox, depsAbs), rt, interp, depsAbs, opt.Requires, childEnv); err != nil {
			return Result{}, err
		}
	}

	argv, cleanup, err := buildCommand(rt, interp, command, filePath)
	if err != nil {
		return Result{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	argv = append(argv, opt.Args...)

	limit := opt.MaxOutput
	if limit <= 0 || limit > defaultOutputLimit {
		limit = defaultOutputLimit
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	display := displayCommand(command, argv)

	out := newOutputCapture(limit, opt.CaptureDir)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	runErr := execute(cctx, argv, cwd, childEnv, out, opt.Sandbox)
	out.Close()
	res := Result{
		Runtime:     rt,
		Command:     display,
		Cwd:         cwd,
		ExitCode:    0,
		MS:          time.Since(start).Milliseconds(),
		Output:      previewOf(out),
		Truncated:   out.Dropped(),
		OK:          true,
		OutputFile:  out.OutputFile(),
		OutputBytes: int64(out.OutputBytes()),
		TotalBytes:  out.Total(),
	}
	if err := out.FileError(); err != nil {
		res.OutputFileError = err.Error()
	}
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		res.OK = false
		res.ExitCode = exitCodeOf(runErr)
		res.Error = fmt.Sprintf("超时（%s）已终止（已杀进程树）", formatTimeout(timeout))
		return res, nil
	}
	if runErr == nil {
		return res, nil
	}
	res.ExitCode = exitCodeOf(runErr)
	res.OK = false
	if requiresElevation(runErr) {
		res.Error = ElevationMessage(display, runErr.Error())
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		res.Error = fmt.Sprintf("脚本执行失败（exit %d）：%s", res.ExitCode, runErr)
		return res, nil
	}
	res.ExitCode = -1
	res.Error = runErr.Error()
	return res, nil
}

// execute 构造并运行命令；ctx 取消/超时 → 杀**整棵进程树**（Windows: taskkill /T /F）。
// sb.Enabled → 以 Low IL 令牌启动并放入 Job（平台不支持时降级为普通执行）。
func execute(ctx context.Context, argv []string, dir string, env []string, w io.Writer, sb Sandbox) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = winproc.SysProcAttr()
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = env
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 3 * time.Second
	if !sb.Enabled {
		return cmd.Run()
	}
	cleanup, err := sandbox.Start(cmd, sandbox.Spec{WritableRoots: sb.Writable, Limits: sb.Limits})
	if err != nil {
		if errors.Is(err, sandbox.ErrUnsupportedPlatform) {
			return cmd.Run() // 非 Windows：无该能力，降级为普通执行（不阻断脚本）
		}
		return err
	}
	defer cleanup()
	return cmd.Wait()
}

// killTree 杀掉 cmd 的整棵进程树（Windows: taskkill /T /F；其它平台回落 Process.Kill）。
func killTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if runtime.GOOS == "windows" {
		// 先按树杀（shell 会再派生真实命令，只杀 shell 会留下孤儿）；失败再由 Process.Kill 兜底。
		_ = winproc.KillTree(cmd.Process.Pid)
	}
	return cmd.Process.Kill()
}

// normalizeRuntime 归一并校验 runtime（空 = shell）。
func normalizeRuntime(raw string) (string, error) {
	rt := strings.ToLower(strings.TrimSpace(raw))
	if rt == "" {
		return "shell", nil
	}
	if _, ok := runtimes[rt]; !ok {
		return "", fmt.Errorf("不支持的 runtime: %s（可选 shell/cmd/bash/python/js/powershell/vbs/java）", rt)
	}
	return rt, nil
}

// resolveInterpreter 解析解释器（顺序见包注释）。显式 interpreter 受 R-11 约束；
// 调用方配置 / 环境变量为内部注入，不做配置侧绝对路径校验（与迁移前口径一致）。
func resolveInterpreter(rt, explicit string, cfg map[string]string, instanceID string) (string, error) {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		resolved, msg := pathutil.Resolve(explicit, instanceID)
		if msg != "" {
			return "", errors.New("interpreter：" + msg)
		}
		return resolved, nil
	}
	if v := strings.TrimSpace(cfg[rt]); v != "" {
		return v, nil
	}
	if m := interpretersFromEnv(); m != nil {
		if v := strings.TrimSpace(m[rt]); v != "" {
			return v, nil
		}
	}
	switch rt {
	case "cmd":
		return "cmd", nil
	case "bash":
		return "bash", nil
	case "powershell":
		return defaultPowerShell(), nil
	case "shell":
		if runtime.GOOS == "windows" {
			return defaultPowerShell(), nil
		}
		return "sh", nil
	}
	return "", fmt.Errorf("runtime %q 未配置解释器路径：请在插件配置页填写「%s 解释器」，或显式传 interpreter", rt, rt)
}

// defaultPowerShell 返回 Windows PowerShell 的可执行名（走 PATH）。
func defaultPowerShell() string { return "powershell" }

// interpretersFromEnv 解析 CHONKPILOT_INTERPRETERS（`{runtime: 解释器}` JSON 对象）；
// 缺失/非法 → nil。迁移期兼容（配置已归各插件，宿主不再注入）。
func interpretersFromEnv() map[string]string {
	raw := strings.TrimSpace(os.Getenv(pathutil.EnvInterpreters))
	if raw == "" {
		return nil
	}
	m := map[string]string{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

// buildCommand 构造执行命令。命令串型（shell/cmd/bash）：解释器 + 串或脚本文件；
// 代码文件型：临时脚本文件（或用户 file） + 解释器。返回 argv 与清理函数。
func buildCommand(rt, interp, script, filePath string) ([]string, func(), error) {
	switch rt {
	case "cmd":
		if filePath != "" {
			return []string{interp, "/c", filePath}, nil, nil
		}
		return []string{interp, "/c", script}, nil, nil
	case "bash":
		if filePath != "" {
			return []string{interp, filePath}, nil, nil
		}
		return []string{interp, "-c", script}, nil, nil
	case "shell":
		if runtime.GOOS == "windows" {
			if filePath != "" {
				// 按扩展名分派：非 .ps1 交给 PowerShell -File 会被当成“不是脚本文件”。
				// 分派优先于 shell 解释器覆盖（配置成 cmd 时，.ps1 仍用 PowerShell）。
				switch strings.ToLower(filepath.Ext(filePath)) {
				case ".ps1":
					ps := interp
					if isCmdInterp(ps) {
						ps = defaultPowerShell()
					}
					return []string{ps, "-NoProfile", "-NonInteractive", "-File", filePath}, nil, nil
				case ".bat", ".cmd":
					return []string{"cmd", "/c", filePath}, nil, nil
				case ".exe", ".com":
					return []string{filePath}, nil, nil
				default:
					return nil, nil, errors.New("shell 只能执行 .ps1/.bat/.cmd/.exe/.com；请改用 runtime=cmd 或显式 interpreter")
				}
			}
			// Windows 的 shell = PowerShell（老 task_run 行为）；配置成 cmd 时回落 cmd 语义。
			if isCmdInterp(interp) {
				return []string{interp, "/c", script}, nil, nil
			}
			return []string{interp, "-NoProfile", "-NonInteractive", "-Command", script}, nil, nil
		}
		if filePath != "" {
			return []string{interp, filePath}, nil, nil
		}
		return []string{interp, "-c", script}, nil, nil
	}

	// 代码文件型
	if filePath != "" {
		if _, err := os.Stat(filePath); err != nil {
			return nil, nil, fmt.Errorf("脚本文件不存在: %s", filePath)
		}
		return []string{interp, filePath}, nil, nil
	}
	ext := scriptExt[rt]
	if ext == "" {
		ext = ".txt"
	}
	f, err := os.CreateTemp("", "ck_script_*"+ext)
	if err != nil {
		return nil, nil, fmt.Errorf("创建临时脚本失败: %s", err)
	}
	path := f.Name()
	if _, err := f.WriteString(script); err != nil {
		f.Close()
		os.Remove(path)
		return nil, nil, fmt.Errorf("写入临时脚本失败: %s", err)
	}
	f.Close()
	// powershell 需绕过执行策略
	if rt == "powershell" {
		return []string{interp, "-ExecutionPolicy", "Bypass", "-File", path}, func() { os.Remove(path) }, nil
	}
	return []string{interp, path}, func() { os.Remove(path) }, nil
}

// isCmdInterp 判定解释器是否为 cmd（`cmd` / `C:\Windows\System32\cmd.exe` 等）。
func isCmdInterp(interp string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(interp)))
	return base == "cmd" || base == "cmd.exe"
}

// displayCommand 返回可复制的命令行：命令串形态 = 原命令文本；文件形态 = 完整 argv。
func displayCommand(command string, argv []string) string {
	if strings.TrimSpace(command) != "" {
		return command
	}
	return strings.Join(argv, " ")
}

// exitCodeOf 取退出码（非 ExitError → -1）。
func exitCodeOf(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// formatTimeout 把超时折成便于阅读的秒串（整秒不带小数）。
func formatTimeout(d time.Duration) string {
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", int64(d/time.Second))
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// requiresElevation 判定错误是否为「需要管理员权限」：
// 只认**启动**失败于 ERROR_ELEVATION_REQUIRED(740) / ERROR_ACCESS_DENIED(5)。
// 运行期退出码 5 是普通非 0 失败（2026-11-09：删除 `ee.ExitCode()==5` 误判）。
func requiresElevation(err error) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	return errors.As(err, &errno) && (errno == 740 || errno == 5)
}

// ElevationMessage 组装「需要管理员权限」的提示文案（附可复制命令行）。
// 抽成导出函数便于白盒断言（文案是契约的一部分）。
func ElevationMessage(command, detail string) string {
	return "需要管理员权限（Windows 返回 ERROR_ELEVATION_REQUIRED(740) 或 ERROR_ACCESS_DENIED(5)），" +
		"本工具不提权、不弹 UAC。请以管理员身份打开 PowerShell / CMD 后手动粘贴执行：\n" +
		command + "\n（原始错误：" + detail + "）"
}

// mergeChildEnv 合并子进程环境：base（os.Environ）为底，groups 依序覆盖（后组同名优先），
// 按变量名去重（保留最后一次取值）。Windows 下变量名**大小写不敏感**：`PATH` / `Path`
// 视为同一个变量，子进程只保留一份（输出保留后组/首个的原始拼写）。
func mergeChildEnv(base []string, groups ...map[string]string) []string {
	idx := map[string]int{}
	out := make([]string, 0, len(base))
	for _, kv := range base {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		key := envKey(k)
		if _, dup := idx[key]; dup {
			continue
		}
		idx[key] = len(out)
		out = append(out, kv)
	}
	for _, g := range groups {
		for k, v := range g {
			kv := k + "=" + v
			key := envKey(k)
			if i, ok := idx[key]; ok {
				out[i] = kv
				continue
			}
			idx[key] = len(out)
			out = append(out, kv)
		}
	}
	return out
}

// envKey 返回环境变量名的去重键：Windows 大小写归一，其它平台精确匹配。
func envKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// installSandbox 返回安装用的沙箱参数：沙箱启用时临时把 deps 追加进可写白名单
// （仅安装用，脚本本身不受影响）。打标失败不阻断安装流程 —— deps 不在白名单内会导致
// 安装器写不进去（fail-closed），由安装错误如实返回。
func installSandbox(sb Sandbox, deps string) Sandbox {
	if !sb.Enabled {
		return sb
	}
	out := sb
	out.Writable = append([]string{}, sb.Writable...)
	if err := sandbox.EnsureLowILCached(deps); err == nil {
		out.Writable = append(out.Writable, deps)
	}
	return out
}

// installRequires 安装依赖到**项目内依赖目录**（静默执行，不支持交互式安装）：
// python → pip install --target <deps>；js → npm install --prefix <deps>；其余不支持。
// deps 由调用方保证落在项目工作目录内（见 Options.DepsDir），不写全局 site-packages/node_modules。
//
// 安装命令复用 execute（ctx 可取消、超时杀进程树、沙箱启用时走 Low IL + Job），
// 输出用 64KiB 的小 capture 捕获，失败时截断附在错误里。
func installRequires(ctx context.Context, sb Sandbox, rt, interp, deps string, requires []string, env []string) error {
	ictx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	// 安装器自身的临时/缓存目录也收进 deps（避免写用户全局缓存；非强制隔离，失败仅影响性能）。
	tmpDir, cacheDir := filepath.Join(deps, ".tmp"), filepath.Join(deps, ".cache")
	_ = os.MkdirAll(tmpDir, 0o755)
	_ = os.MkdirAll(cacheDir, 0o755)
	env = setEnvFold(env, "TEMP", tmpDir)
	env = setEnvFold(env, "TMP", tmpDir)
	env = setEnvFold(env, "TMPDIR", tmpDir)
	var argv []string
	tool := ""
	switch rt {
	case "python":
		argv = append([]string{
			interp, "-m", "pip", "install", "--disable-pip-version-check", "-q",
			"--upgrade", "--target", deps,
		}, requires...)
		tool = "pip install"
		env = setEnvFold(env, "PIP_CACHE_DIR", filepath.Join(cacheDir, "pip"))
	case "js":
		argv = append([]string{
			"npm", "install", "--no-save", "--no-package-lock", "--no-audit", "--no-fund",
			"--prefix", deps,
		}, requires...)
		tool = "npm install"
		env = setEnvFold(env, "npm_config_prefix", deps)
		env = setEnvFold(env, "npm_config_cache", filepath.Join(cacheDir, "npm"))
	default:
		return fmt.Errorf("runtime %s 暂不支持 requires 依赖安装", rt)
	}
	out := newOutputCapture(installOutputLimit, "")
	runErr := execute(ictx, argv, deps, env, out, sb)
	out.Close()
	if runErr == nil {
		return nil
	}
	detail := strings.TrimSpace(out.String())
	if detail == "" {
		return fmt.Errorf("%s 失败（安装目录 %s）：%w", tool, deps, runErr)
	}
	return fmt.Errorf("%s 失败（安装目录 %s）：%v\n%s", tool, deps, runErr, detail)
}

// depsEnv 把项目内依赖目录注入本次执行环境：脚本能 import / require 到刚安装的包，
// 且不再从全局 site-packages / node_modules 取值。
func depsEnv(env []string, rt, deps string) []string {
	switch rt {
	case "python":
		env = setEnvFold(env, "PYTHONPATH", prependPathList(deps, getEnvFold(env, "PYTHONPATH")))
		bin := filepath.Join(deps, "bin")
		env = setEnvFold(env, "PATH", prependPathList(bin, getEnvFold(env, "PATH")))
	case "js":
		nodeModules := filepath.Join(deps, "node_modules")
		env = setEnvFold(env, "NODE_PATH", prependPathList(nodeModules, getEnvFold(env, "NODE_PATH")))
		bin := filepath.Join(nodeModules, ".bin")
		env = setEnvFold(env, "PATH", prependPathList(bin, getEnvFold(env, "PATH")))
		env = setEnvFold(env, "npm_config_cache", filepath.Join(deps, ".cache", "npm"))
	}
	return env
}

// prependPathList 把 dir 放到列表首位（列表分隔符 = 平台 ListSeparator；空列表安全）。
func prependPathList(dir, existing string) string {
	if strings.TrimSpace(existing) == "" {
		return dir
	}
	return dir + string(os.PathListSeparator) + existing
}

// getEnvFold 按变量名取环境值（Windows 大小写不敏感；缺失 → 空串）。
func getEnvFold(env []string, name string) string {
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i < 0 {
			continue
		}
		if envNameEqual(kv[:i], name) {
			return kv[i+1:]
		}
	}
	return ""
}

// setEnvFold 设置环境变量（同名覆盖；Windows 上找 `Path`/`PATH` 等任一写法）。
func setEnvFold(env []string, name, value string) []string {
	for i, kv := range env {
		j := strings.IndexByte(kv, '=')
		if j < 0 {
			continue
		}
		if envNameEqual(kv[:j], name) {
			env[i] = name + "=" + value
			return env
		}
	}
	return append(env, name+"="+value)
}

// envNameEqual 比较环境变量名（Windows 大小写不敏感）。
func envNameEqual(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// outputCapture 捕获 stdout+stderr（并发安全：stdout/stderr 可能共写）：
//   - 前 limit 字节始终保留在内存（预览）；
//   - 首次超过 limit 且 captureDir 非空 → 创建 `task-run-*.log`（0600），把已有预览
//     与当前写入完整落盘，之后所有字节继续写文件，buf 仍只保留前 limit 字节；
//   - 未超过 limit → 不创建文件（调用方无需清理）；
//   - 落盘失败 → 记录 fileErr、删除半成品并退化为纯截断，**不影响脚本执行**。
type outputCapture struct {
	mu         sync.Mutex
	limit      int
	buf        []byte
	total      int64
	file       *os.File
	path       string
	fileErr    error
	captureDir string
}

func newOutputCapture(limit int, captureDir string) *outputCapture {
	if limit < 0 {
		limit = 0
	}
	return &outputCapture{limit: limit, captureDir: strings.TrimSpace(captureDir)}
}

func (w *outputCapture) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.total += int64(len(p))
	remain := w.limit - len(w.buf)
	if remain > 0 && len(p) <= remain {
		w.buf = append(w.buf, p...)
		if w.file != nil {
			w.writeFileLocked(p)
		}
		return len(p), nil
	}
	// 首次超限：先落盘已有预览（不含本次 p），再完整写 p，最后把预览补到 limit。
	w.openFileLocked()
	if w.file != nil {
		w.writeFileLocked(p)
	}
	if remain > 0 {
		w.buf = append(w.buf, p[:remain]...)
	}
	return len(p), nil
}

// openFileLocked 在首次超限时创建落盘文件（幂等：失败后不再重试）。
func (w *outputCapture) openFileLocked() {
	if w.file != nil || w.fileErr != nil || w.captureDir == "" {
		return
	}
	if err := os.MkdirAll(w.captureDir, 0o755); err != nil {
		w.fileErr = err
		return
	}
	f, err := os.CreateTemp(w.captureDir, "task-run-*.log")
	if err != nil {
		w.fileErr = err
		return
	}
	if _, err := f.Write(w.buf); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		w.fileErr = err
		return
	}
	w.file = f
	w.path = f.Name()
}

// writeFileLocked 把 p 完整写入文件；写失败 → 删除半成品并退化为截断。
func (w *outputCapture) writeFileLocked(p []byte) {
	if _, err := w.file.Write(p); err != nil {
		w.failFileLocked(err)
	}
}

func (w *outputCapture) failFileLocked(err error) {
	w.fileErr = err
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	if w.path != "" {
		_ = os.Remove(w.path)
		w.path = ""
	}
}

// Close 结束落盘：flush/Sync/Close；失败记入 fileErr（文件内容保留）。
func (w *outputCapture) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return
	}
	if err := w.file.Sync(); err != nil {
		w.fileErr = err
	}
	if err := w.file.Close(); err != nil {
		w.fileErr = err
	}
	w.file = nil
}

// String 返回累计预览（前 limit 字节；不含截断提示）。
func (w *outputCapture) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf)
}

// Dropped 返回输出是否超过 limit（无论是否成功落盘）。
func (w *outputCapture) Dropped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total > int64(w.limit)
}

// OutputBytes 返回预览字节数（≤ limit）。
func (w *outputCapture) OutputBytes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.buf)
}

// Total 返回 stdout+stderr 原始总字节数。
func (w *outputCapture) Total() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total
}

// OutputFile 返回完整输出文件路径（未落盘 / 落盘失败 → 空串）。
func (w *outputCapture) OutputFile() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.path
}

// FileError 返回落盘失败原因（成功或未尝试 → nil）。
func (w *outputCapture) FileError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fileErr
}

// previewOf 组装返回给模型的 output：截断时在预览尾部追加提示（成功落盘给路径；
// 落盘失败给失败提示；未配置 CaptureDir 保持旧行为不追加）。
func previewOf(w *outputCapture) string {
	preview := strings.TrimSpace(w.String())
	if !w.Dropped() {
		return preview
	}
	if path := w.OutputFile(); path != "" {
		return preview + "\n…[输出已截断：完整输出见 " + path + "]"
	}
	if w.FileError() != nil {
		return preview + "\n…[输出已截断，完整输出落盘失败]"
	}
	return preview
}
