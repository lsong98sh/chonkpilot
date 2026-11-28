//go:build windows

package sandbox

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

// 本包**只用标准库**（utilguard：util 不允许第三方依赖）：
// 全部 Win32 调用经 syscall.NewLazyDLL 直调（与 winproc 同一范式）。
const (
	// lowIntegritySID 是 Low Integrity Level 的强制标签 SID（S-1-16-4096）：
	// revision=1 / subauth count=1 / authority=16（SECURITY_MANDATORY_LABEL_AUTHORITY）/
	// subauth[0]=4096（0x1000，Low IL）。共 12 字节。
	lowSIDRevision  = 1
	lowSIDSubAuths  = 1
	lowSIDAuthority = 16
	lowSIDSubAuth   = 4096
	lowSIDLength    = 12

	// seGroupIntegrity 是 TOKEN_MANDATORY_LABEL.Attributes 的 SE_GROUP_INTEGRITY 标志。
	seGroupIntegrity = 0x00000020

	tokenDuplicate        = 0x0002
	tokenQuery            = 0x0008
	tokenAdjustDefault    = 0x0080
	maximumAllowed        = 0x02000000
	securityImpersonation = 2
	tokenPrimaryType      = 1
	tokenIntegrityLevel   = 25

	processTerminate = 0x0001
	processSetQuota  = 0x0100

	jobObjectExtendedLimitInformation = 9
	jobObjectLimitActiveProcess       = 0x00000008
	jobObjectLimitJobMemory           = 0x00000200
	jobObjectLimitKillOnJobClose      = 0x00002000
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procGetCurrentProcess        = kernel32.NewProc("GetCurrentProcess")
	procOpenProcess              = kernel32.NewProc("OpenProcess")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procOpenProcessToken         = advapi32.NewProc("OpenProcessToken")
	procDuplicateTokenEx         = advapi32.NewProc("DuplicateTokenEx")
	procSetTokenInformation      = advapi32.NewProc("SetTokenInformation")
)

// sidAndAttributes 对应 Win32 SID_AND_ATTRIBUTES。
type sidAndAttributes struct {
	Sid        uintptr
	Attributes uint32
}

// tokenMandatoryLabel 对应 Win32 TOKEN_MANDATORY_LABEL（SID 紧跟在结构体之后连续存放）。
type tokenMandatoryLabel struct {
	Label sidAndAttributes
}

// jobObjectBasicLimitInformation 对应 JOBOBJECT_BASIC_LIMIT_INFORMATION。
type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

// ioCounters 对应 IO_COUNTERS。
type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

// jobObjectExtendedLimitInformationStruct 对应 JOBOBJECT_EXTENDED_LIMIT_INFORMATION。
type jobObjectExtendedLimitInformationStruct struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// Start 以 Low Integrity Level 令牌启动 cmd，并在启动后把进程放进 Job Object。
//
// 全程不修改任何 DACL。调用方须先对允许写目录调用 [EnsureLowIL]，
// 否则子进程对它们也只能读不能写（这是 fail-closed 行为，不是 bug）。
//
// 返回的 cleanup 幂等：关闭 Job（KILL_ON_JOB_CLOSE 连带杀进程树）并释放令牌句柄。
func Start(cmd *exec.Cmd, spec Spec) (cleanup func(), err error) {
	tok, err := duplicateLowILToken()
	if err != nil {
		return nil, err
	}

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = tok

	job, err := createJob(spec.Limits)
	if err != nil {
		closeHandle(uintptr(tok))
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		closeHandle(job)
		closeHandle(uintptr(tok))
		return nil, fmt.Errorf("sandbox: 启动子进程失败: %w", err)
	}

	// 入 Job 需要 PROCESS_SET_QUOTA | PROCESS_TERMINATE。
	ph, _, perr := procOpenProcess.Call(processSetQuota|processTerminate, 0, uintptr(uint32(cmd.Process.Pid)))
	if ph == 0 {
		_ = cmd.Process.Kill()
		closeHandle(job)
		closeHandle(uintptr(tok))
		return nil, fmt.Errorf("sandbox: 打开子进程句柄失败: %v", perr)
	}
	jobAssigned := true
	if r, _, _ := procAssignProcessToJobObject.Call(job, ph); r == 0 {
		// 子进程已在别的 Job 中（如 IDE 的 Job）→ 无法再入 Job。
		// 降级为「只保留 Low IL」，不因此判失败（写隔离仍生效）。
		jobAssigned = false
		closeHandle(job)
		job = 0
	}
	closeHandle(ph)

	return func() {
		if jobAssigned && job != 0 {
			closeHandle(job) // KILL_ON_JOB_CLOSE → 杀进程树
		}
		closeHandle(uintptr(tok))
	}, nil
}

// Prepare 只把 Low IL 令牌挂到 cmd 上（不 Start、不建 Job），
// 供由第三方负责 Start 的场景（如 MCP SDK 的 CommandTransport）使用。
//
// 令牌句柄不显式关闭：它随本进程退出由 OS 回收，避免与第三方 Start 时机竞争。
// 每个 (server, workdir) 槽最多泄漏一个句柄，规模可控。
func Prepare(cmd *exec.Cmd, spec Spec) error {
	tok, err := duplicateLowILToken()
	if err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = tok
	return nil
}

// EnsureLowIL 给目录打 Low IL 标签（`(OI)(CI)L`，递归继承到新建子项），使 Low IL 子进程可写。
//
// 幂等：重复调用不报错。失败通常意味着当前用户对该目录没有 WRITE_OWNER / SeRelabelPrivilege，
// 调用方应据此 fail-closed（不启动沙箱进程）或提示用户手工配置。
func EnsureLowIL(dir string) error {
	out, err := exec.Command("icacls", dir, "/setintegritylevel", "(OI)(CI)L").CombinedOutput()
	if err != nil {
		return fmt.Errorf("sandbox: 给 %q 打 Low IL 标签失败: %w（%s）", dir, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// duplicateLowILToken 复制当前进程令牌为 primary token 并设为 Low IL。
//
// 刻意**不使用 restricting SIDs**（如 WRITE_RESTRICTED）：那会触发「双重允许」检查，
// 导致子进程连自己的解释器/DLL 都读不到（实测 python 在用户目录直接 Access denied）。
func duplicateLowILToken() (syscall.Token, error) {
	self, _, _ := procGetCurrentProcess.Call()
	var cur syscall.Token
	r, _, e := procOpenProcessToken.Call(self, tokenDuplicate|tokenQuery|tokenAdjustDefault,
		uintptr(unsafe.Pointer(&cur)))
	if r == 0 {
		return 0, fmt.Errorf("sandbox: OpenProcessToken: %v", e)
	}
	defer closeHandle(uintptr(cur))

	var primary syscall.Token
	r, _, e = procDuplicateTokenEx.Call(uintptr(cur), maximumAllowed, 0,
		securityImpersonation, tokenPrimaryType, uintptr(unsafe.Pointer(&primary)))
	if r == 0 {
		return 0, fmt.Errorf("sandbox: DuplicateTokenEx: %v", e)
	}

	hdrLen := int(unsafe.Sizeof(tokenMandatoryLabel{}))
	buf := make([]byte, hdrLen+lowSIDLength)
	tml := (*tokenMandatoryLabel)(unsafe.Pointer(&buf[0]))
	sid := buf[hdrLen:]
	sid[0] = lowSIDRevision
	sid[1] = lowSIDSubAuths
	sid[7] = lowSIDAuthority // IdentifierAuthority 6 字节大端（值 16）
	v := uint32(lowSIDSubAuth)
	sid[8] = byte(v)
	sid[9] = byte(v >> 8)
	sid[10] = byte(v >> 16)
	sid[11] = byte(v >> 24)
	tml.Label.Sid = uintptr(unsafe.Pointer(&sid[0]))
	tml.Label.Attributes = seGroupIntegrity

	r, _, e = procSetTokenInformation.Call(uintptr(primary), tokenIntegrityLevel,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if r == 0 {
		closeHandle(uintptr(primary))
		return 0, fmt.Errorf("sandbox: SetTokenInformation(TokenIntegrityLevel=Low): %v", e)
	}
	return primary, nil
}

// createJob 创建 Job Object 并设置资源上限 + KILL_ON_JOB_CLOSE。
func createJob(lim Limits) (uintptr, error) {
	job, _, e := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return 0, fmt.Errorf("sandbox: CreateJobObject: %v", e)
	}

	var info jobObjectExtendedLimitInformationStruct
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	if lim.MaxProcesses > 0 {
		info.BasicLimitInformation.ActiveProcessLimit = uint32(lim.MaxProcesses)
		info.BasicLimitInformation.LimitFlags |= jobObjectLimitActiveProcess
	}
	if lim.MaxMemoryBytes > 0 {
		info.JobMemoryLimit = uintptr(lim.MaxMemoryBytes)
		info.BasicLimitInformation.LimitFlags |= jobObjectLimitJobMemory
	}

	if r, _, serr := procSetInformationJobObject.Call(job, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
		closeHandle(job)
		return 0, fmt.Errorf("sandbox: SetInformationJobObject: %v", serr)
	}
	return job, nil
}

// closeHandle 关闭 Win32 句柄（忽略失败；句柄 0 为 no-op）。
func closeHandle(h uintptr) {
	if h == 0 {
		return
	}
	_, _, _ = procCloseHandle.Call(h)
}

