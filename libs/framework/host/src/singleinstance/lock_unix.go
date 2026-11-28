//go:build unix

package singleinstance

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// fileLock 是单例仲裁用的 OS 级排他锁：Unix 走 flock(LOCK_EX|LOCK_NB)，
// 进程退出时内核自动释放，锁文件本身可以残留（内容无意义）。
type fileLock struct {
	f *os.File
}

// tryLockFile 非阻塞取锁：成功 → (lock, nil)；已被其它进程持有 → (nil, nil)。
func tryLockFile(path string) (*fileLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, nil
		}
		return nil, err
	}
	return &fileLock{f: f}, nil
}

// release 释放锁并关闭句柄（幂等）。
func (l *fileLock) release() {
	if l == nil || l.f == nil {
		return
	}
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	_ = l.f.Close()
	l.f = nil
}
