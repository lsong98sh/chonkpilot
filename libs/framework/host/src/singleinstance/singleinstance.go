// Package singleinstance 提供**按数据根隔离**的进程单例判定（TOPO-1 §2.22.6）。
//
// 判据 = 每数据根一把 **OS 级排他文件锁**（Windows LockFileEx / Unix flock）仲裁所有权
// + 实例 UDS socket 的独占 listen 作为探活与命令通道：
//  1. `dial`（≤300ms）成功 → 已有实例在听 → [ErrAlreadyRunning]；
//  2. 取仲裁锁：被占用 → 对方正在启动或运行，等其 socket 可连接（≤1s）后返回
//     [ErrAlreadyRunning]（fail-closed，绝不删除其 socket）；
//  3. 取得仲裁锁 → 确认此时无人监听 → 判定崩溃残留 → `os.Remove` 后独占 listen。
//
// **只有持有仲裁锁时才允许删除残留 socket**：`net.Listen` 内部 bind 与 listen 是两次
// 系统调用，二者之间路径已存在但 dial 会失败（Windows AF_UNIX 实测可稳定复现）。仅凭
// 「dial 失败 + listen EADDRINUSE」删文件会误删正在启动的实例，使双方各绑一个 inode，
// 出现多个「赢家」。
//
// 路径 = `%LOCALAPPDATA%\chonkpilot\instance\<DataRootFingerprint>.sock`：不同数据根可并存
// （L4 多实例套件依赖），同一数据根的第二次启动立即失败。仲裁锁文件与 socket 同目录同名
// （`<DataRootFingerprint>.lock`）；进程崩溃时 OS 自动释放锁，锁文件本身残留无害。
//
// 本包**不弹框、不退出进程** —— 弹框与退出由业务宿主（`src/desktop/main.go`）决定。
//
// 连接语义（49 §2.22.6-5，2026-11-03 起）：accept 后读**一行 JSON**（[Command]，超时 1s，
// 限长 4KB）交给 [Instance.SetHandler]；对端只 dial 不写数据的旧探针连接照旧忽略。
// 第二实例用 [Send] 发命令（典型 = [CmdActivate]），成功即退出。
package singleinstance

import (
	"bufio"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrAlreadyRunning 表示同一数据根已有实例在运行（调用方据此提示并退出）。
var ErrAlreadyRunning = errors.New("singleinstance: another instance is already running for this data root")

// errLockUnsupported 表示本平台没有可用的 advisory 文件锁（单例判定退化为纯 socket 判定）。
var errLockUnsupported = errors.New("singleinstance: platform has no advisory file lock")

// unarbitratedMu 串行化无文件锁平台上的进程内 Acquire（见 acquireUnarbitrated）。
var unarbitratedMu sync.Mutex

// Command 是「第二实例 → 既有实例」的单行 JSON 控制命令（49 §2.22.6-5）。
type Command struct {
	Cmd     string `json:"cmd"`
	WorkDir string `json:"workdir,omitempty"`
}

// CmdActivate 要求既有实例：有 workdir 窗口则前置，一个都没开则打开 WorkDir。
const CmdActivate = "activate"

const (
	dirName     = "instance"
	dialTimeout = 300 * time.Millisecond
	// readTimeout 是既有实例读取一条命令的截止时间（超时 = 探针连接，忽略）。
	readTimeout = time.Second
	// maxCommandLen 是单条命令的长度上限（超出即丢弃，防被本机其它进程灌爆内存）。
	maxCommandLen = 4 << 10
	// startupGrace 是「仲裁锁被占用、但 socket 尚不可连接」的最长等待：覆盖对端
	// net.Listen 内部 bind→listen 之间的极短窗口（此时 dial 失败但实例并非残留）。
	startupGrace = time.Second
	// retryInterval 是上述等待与残留观察期的轮询间隔。
	retryInterval = 10 * time.Millisecond
	// staleSettle 是取得仲裁锁后、判定 socket 为残留前的观察期：兼容「旧版进程已
	// bind、尚未 listen」的升级窗口，避免误删其 socket。
	staleSettle = 50 * time.Millisecond
)

// SocketDir 返回**按用户**的实例目录（`%LOCALAPPDATA%\chonkpilot\instance`；
// 无 LOCALAPPDATA → 系统临时目录）。需要**整机级**单例时用 [GlobalPath]。
func SocketDir() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "chonkpilot", dirName)
}

// GlobalPath 返回**整机级**单例 socket 路径：不随用户、HOME、数据根或 work-dir 变化。
//
//   - Windows：`%ProgramData%\chonkpilot\ipc\global.sock`（ProgramData 机器级共享；
//     标准用户可在其下创建目录/文件）；
//   - 其它平台：`<tmp>/chonkpilot/ipc/global.sock`（/tmp 为机器共享）。
//
// `CHONKPILOT_INSTANCE_DIR` 可显式覆盖目录（**仅测试隔离**：需要并行/多实例的用例
// 各自指向临时目录；生产不得设置，否则绕过整机单例）。
func GlobalPath() string {
	if dir := strings.TrimSpace(os.Getenv("CHONKPILOT_INSTANCE_DIR")); dir != "" {
		return filepath.Join(dir, "global.sock")
	}
	base := strings.TrimSpace(os.Getenv("ProgramData"))
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "chonkpilot", "ipc", "global.sock")
}

// Path 返回某数据根对应的实例 socket 路径（空数据根 → `global.sock`）。
func Path(dataRoot string) string {
	fp := DataRootFingerprint(dataRoot)
	if fp == "" {
		fp = "global"
	}
	return filepath.Join(SocketDir(), fp+".sock")
}

// lockPath 返回与 socket 同目录、同指纹的仲裁锁文件路径（`<fp>.lock`）。
func lockPath(socketPath string) string {
	return strings.TrimSuffix(socketPath, ".sock") + ".lock"
}

// DataRootFingerprint 把数据根路径归一为稳定指纹：TrimSpace → Clean → 绝对路径 → 小写
// （Windows 路径不区分大小写）→ sha1 前 16 个十六进制字符；空 → ""。
func DataRootFingerprint(dataRoot string) string {
	p := strings.TrimSpace(dataRoot)
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = strings.ToLower(p)
	sum := sha1.Sum([]byte(p))
	return hex.EncodeToString(sum[:])[:16]
}

// Instance 是本进程持有的单例句柄（Close 释放 socket 与仲裁锁）。
type Instance struct {
	path string
	ln   net.Listener
	lock *fileLock

	// mu 保护 handler / pending：accept goroutine 与业务线程（SetHandler）并发访问。
	mu sync.Mutex
	// handler 是命令回调；nil = 业务尚未就绪（命令先缓存到 pending）。
	handler func(Command)
	// pending 是 handler 未安装时缓存的最新一条命令（只留一条：重复双击无需排队）。
	pending *Command
}

// Path 返回本实例占用的 socket 路径。
func (i *Instance) Path() string {
	if i == nil {
		return ""
	}
	return i.path
}

// SetHandler 安装命令回调；若此前已收到过命令（业务尚未就绪），立即补发缓存的最新一条。
func (i *Instance) SetHandler(fn func(Command)) {
	if i == nil {
		return
	}
	i.mu.Lock()
	i.handler = fn
	p := i.pending
	i.pending = nil
	i.mu.Unlock()
	if fn != nil && p != nil {
		fn(*p)
	}
}

// dispatch 把命令交给 handler；handler 未安装 → 缓存（覆盖旧值）。
func (i *Instance) dispatch(c Command) {
	i.mu.Lock()
	h := i.handler
	if h == nil {
		cc := c
		i.pending = &cc
	}
	i.mu.Unlock()
	if h != nil {
		h(c)
	}
}

// Close 关闭监听、移除 socket 文件并释放仲裁锁（幂等）。
// 顺序必须是「先停监听并删 socket，最后放锁」：否则新实例可能在「锁已释放、旧
// socket 仍在」的窗口里误判为重复，或让旧进程删掉新实例刚创建的 socket。
func (i *Instance) Close() error {
	if i == nil || i.ln == nil {
		return nil
	}
	err := i.ln.Close()
	_ = os.Remove(i.path)
	i.ln = nil
	if i.lock != nil {
		i.lock.release()
		i.lock = nil
	}
	return err
}

// Acquire 判定并持有单例。成功返回非 nil 实例（调用方负责 Close）；
// 已有实例 → [ErrAlreadyRunning]；设施故障 → 其它 error（fail-closed，拒绝启动）。
//
// 关键不变量：删除残留 socket 的**唯一前提是持有仲裁锁**。锁由 OS 在进程退出时
// 自动释放（Windows LockFileEx / Unix flock），因此「锁被占用」= 对方进程活着，
// 即使其 socket 暂时不可 dial 也只能等待/判重，绝不能回收。
func Acquire(dataRoot string) (*Instance, error) {
	return acquirePath(Path(dataRoot))
}

// AcquireGlobal 取得**整机级**单例（不随用户 HOME/数据根/--work-dir 变化）。
// 已有实例 → ErrAlreadyRunning；设施故障 → 其它 error（fail-closed）。
func AcquireGlobal() (*Instance, error) {
	return acquirePath(GlobalPath())
}

func acquirePath(p string) (*Instance, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fmt.Errorf("singleinstance: 创建实例目录失败: %w", err)
	}
	lp := lockPath(p)
	deadline := time.Now().Add(startupGrace)
	for {
		// ① 已有实例在听 → 直接判重，不触碰它的 socket 文件。
		if dialOK(p) {
			return nil, ErrAlreadyRunning
		}
		// ② 尝试取得仲裁锁；拿不到 = 另一进程持有单例权（可能仍在 bind→listen 窗口）。
		lk, err := tryLockFile(lp)
		if err != nil {
			if errors.Is(err, errLockUnsupported) {
				return acquireUnarbitrated(p)
			}
			return nil, fmt.Errorf("singleinstance: 获取单例仲裁锁失败: %w", err)
		}
		if lk == nil {
			// 等对方完成 listen；超时仍不可连接 → fail-closed 判重（对方进程仍活着）。
			if time.Now().After(deadline) {
				return nil, ErrAlreadyRunning
			}
			time.Sleep(retryInterval)
			continue
		}
		// ③ 已仲裁：同版本对端不可能同时在 bind/listen。再确认一次，并留出观察期
		//    兼容旧版进程的 bind→listen 窗口；确认无人应答后才认定是崩溃残留。
		if waitDialable(p, staleSettle) {
			lk.release()
			return nil, ErrAlreadyRunning
		}
		// ④ 持有仲裁锁 → 安全删除残留并独占 listen。
		if rmErr := os.Remove(p); rmErr != nil && !os.IsNotExist(rmErr) {
			lk.release()
			return nil, fmt.Errorf("singleinstance: 清理残留 socket 失败: %w", rmErr)
		}
		ln, listenErr := net.Listen("unix", p)
		if listenErr != nil {
			lk.release()
			return nil, fmt.Errorf("singleinstance: 无法独占实例 socket %s: %w", p, listenErr)
		}
		return serve(p, ln, lk), nil
	}
}

// acquireUnarbitrated 是平台无 advisory 文件锁时的退化路径（项目目标平台 Windows
// 不适用）：进程内互斥串行化，跨进程仍有 bind→listen 判定窗口，属已知降级。
func acquireUnarbitrated(p string) (*Instance, error) {
	unarbitratedMu.Lock()
	defer unarbitratedMu.Unlock()

	if dialOK(p) {
		return nil, ErrAlreadyRunning
	}
	if ln, err := net.Listen("unix", p); err == nil {
		return serve(p, ln, nil), nil
	}
	// listen 失败可能是对端在 bind→listen 窗口内：等它可连接；超时后才清理。
	if waitDialable(p, startupGrace) {
		return nil, ErrAlreadyRunning
	}
	if rmErr := os.Remove(p); rmErr != nil && !os.IsNotExist(rmErr) {
		return nil, fmt.Errorf("singleinstance: 清理残留 socket 失败: %w", rmErr)
	}
	ln, err := net.Listen("unix", p)
	if err != nil {
		return nil, fmt.Errorf("singleinstance: 无法独占实例 socket %s: %w", p, err)
	}
	return serve(p, ln, nil), nil
}

// waitDialable 在 timeout 内轮询 dial：对端已完成 listen → true。
func waitDialable(p string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if dialOK(p) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(retryInterval)
	}
}

// dialOK 探测 socket 是否已有实例在监听。
func dialOK(p string) bool {
	c, err := net.DialTimeout("unix", p, dialTimeout)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Send 把控制命令发给同一数据根的**既有实例**；连接不上（无实例 / socket 残留）→ error。
// 调用方拿到 nil 即可退出（命令已交付）。
func Send(dataRoot string, cmd Command) error {
	return sendPath(Path(dataRoot), cmd)
}

// SendGlobal 向整机级单例发送命令（配合 [AcquireGlobal]）。
func SendGlobal(cmd Command) error {
	return sendPath(GlobalPath(), cmd)
}

func sendPath(p string, cmd Command) error {
	c, err := net.DialTimeout("unix", p, dialTimeout)
	if err != nil {
		return fmt.Errorf("singleinstance: 连接既有实例失败: %w", err)
	}
	defer c.Close()
	b, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("singleinstance: 编码命令失败: %w", err)
	}
	_ = c.SetWriteDeadline(time.Now().Add(readTimeout))
	if _, err := c.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("singleinstance: 发送命令失败: %w", err)
	}
	return nil
}

// serve 起 accept 循环：每条连接读一行命令交给业务（[Instance.dispatch]）。
// 只 dial、不写数据的旧探针连接读不到有效命令 → 忽略。
func serve(p string, ln net.Listener, lk *fileLock) *Instance {
	inst := &Instance{path: p, ln: ln, lock: lk}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			// 每条连接独立处理：探针连接可能读到超时才结束，不得卡住后续命令。
			go func(c net.Conn) {
				cmd, ok := readCommand(c)
				_ = c.Close()
				if ok {
					inst.dispatch(cmd)
				}
			}(c)
		}
	}()
	return inst
}

// readCommand 从连接读一行 JSON 命令（超时 readTimeout，限长 maxCommandLen）。
// 空行 / 超长 / 非法 JSON / 无 cmd → false（旧探针连接走这里）。
func readCommand(c net.Conn) (Command, bool) {
	_ = c.SetReadDeadline(time.Now().Add(readTimeout))
	// LimitReader 硬限长：对端不写换行也不能撑爆内存（超限后 ReadString 以 EOF 返回，下方长度检查丢弃）。
	br := bufio.NewReader(io.LimitReader(c, maxCommandLen+1))
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Command{}, false
	}
	line = strings.TrimSpace(line)
	if line == "" || len(line) > maxCommandLen {
		return Command{}, false
	}
	var cmd Command
	if json.Unmarshal([]byte(line), &cmd) != nil || cmd.Cmd == "" {
		return Command{}, false
	}
	return cmd, true
}
