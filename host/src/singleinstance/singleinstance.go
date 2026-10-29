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
package singleinstance

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrAlreadyRunning 表示同一数据根已有实例在运行（调用方据此提示并退出）。
var ErrAlreadyRunning = errors.New("singleinstance: another instance is already running for this data root")

const (
	dirName     = "instance"
	dialTimeout = 300 * time.Millisecond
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
}

// Path 返回本实例占用的 socket 路径。
func (i *Instance) Path() string {
	if i == nil {
		return ""
	}
	return i.path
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

// serve 起最小 accept 循环：连接仅作探针，accept 后立即关闭（不做激活/置顶，TOPO-1 §2.22.6-5）。
func serve(p string, ln net.Listener) *Instance {
	inst := &Instance{path: p, ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return inst
}
