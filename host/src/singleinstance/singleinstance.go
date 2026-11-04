// Package singleinstance 提供**按数据根隔离**的进程单例判定（TOPO-1 §2.22.6）。
//
// 判据 = 实例 UDS socket 的**独占 listen**（不是命名互斥体、也不先 Remove 旧文件）：
//  1. `dial`（≤300ms）成功 → 已有实例 → 返回 [ErrAlreadyRunning]；
//  2. `dial` 失败 → `listen`（不 Remove）成功 → 本进程唯一；
//  3. `listen` 失败 → 再 `dial` 一次：成功 → ErrAlreadyRunning；仍失败 → 判定崩溃残留 →
//     `os.Remove` 后重试一次 listen；仍失败 → 硬错误（fail-closed）。
//
// 路径 = `%LOCALAPPDATA%\chonkpilot\instance\<DataRootFingerprint>.sock`：不同数据根可并存
// （L4 多实例套件依赖），同一数据根的第二次启动立即失败。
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
)

// SocketDir 返回实例 socket 目录：`%LOCALAPPDATA%\chonkpilot\instance`
// （无 LOCALAPPDATA → 系统临时目录下的同名子目录）。
func SocketDir() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "chonkpilot", dirName)
}

// Path 返回某数据根对应的实例 socket 路径（空数据根 → `global.sock`）。
func Path(dataRoot string) string {
	fp := DataRootFingerprint(dataRoot)
	if fp == "" {
		fp = "global"
	}
	return filepath.Join(SocketDir(), fp+".sock")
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

// Instance 是本进程持有的单例句柄（Close 释放 socket）。
type Instance struct {
	path string
	ln   net.Listener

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

// Close 关闭监听并移除 socket 文件（幂等）。
func (i *Instance) Close() error {
	if i == nil || i.ln == nil {
		return nil
	}
	err := i.ln.Close()
	_ = os.Remove(i.path)
	i.ln = nil
	return err
}

// Acquire 判定并持有单例。成功返回非 nil 实例（调用方负责 Close）；
// 已有实例 → [ErrAlreadyRunning]；设施故障 → 其它 error（fail-closed，拒绝启动）。
func Acquire(dataRoot string) (*Instance, error) {
	p := Path(dataRoot)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fmt.Errorf("singleinstance: 创建实例目录失败: %w", err)
	}
	// ① 已有实例在听？
	if dialOK(p) {
		return nil, ErrAlreadyRunning
	}
	// ② 独占 listen（不 Remove 旧文件）。
	ln, err := net.Listen("unix", p)
	if err == nil {
		return serve(p, ln), nil
	}
	// ③ 再 dial 一次：可能是竞态（对方刚起来）。
	if dialOK(p) {
		return nil, ErrAlreadyRunning
	}
	// ④ 判定崩溃残留 → 移除后重试一次；仍失败 → 硬错误。
	if rmErr := os.Remove(p); rmErr != nil && !os.IsNotExist(rmErr) {
		return nil, fmt.Errorf("singleinstance: 清理残留 socket 失败: %w", rmErr)
	}
	ln, err = net.Listen("unix", p)
	if err != nil {
		return nil, fmt.Errorf("singleinstance: 无法独占实例 socket %s: %w", p, err)
	}
	return serve(p, ln), nil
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
	p := Path(dataRoot)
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
func serve(p string, ln net.Listener) *Instance {
	inst := &Instance{path: p, ln: ln}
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
