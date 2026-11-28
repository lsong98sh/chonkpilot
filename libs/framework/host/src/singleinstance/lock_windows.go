//go:build windows

package singleinstance

import (
	"errors"

	"github.com/lsong98sh/chonkpilot-framework/host/core/lockfile"
)

// fileLock 是单例仲裁用的 OS 级排他锁：Windows 走 LockFileEx（非阻塞、失败即返回），
// 进程退出时内核自动释放，锁文件本身可以残留（内容无意义）。
type fileLock struct {
	l *lockfile.Lock
}

// tryLockFile 非阻塞取锁：成功 → (lock, nil)；已被其它进程/句柄持有 → (nil, nil)。
func tryLockFile(path string) (*fileLock, error) {
	l, err := lockfile.Acquire(path)
	if err == nil {
		return &fileLock{l: l}, nil
	}
	if errors.Is(err, lockfile.ErrBusy) {
		return nil, nil
	}
	return nil, err
}

// release 释放锁并关闭句柄（幂等）。
func (l *fileLock) release() {
	if l == nil || l.l == nil {
		return
	}
	l.l.Release()
	l.l = nil
}
