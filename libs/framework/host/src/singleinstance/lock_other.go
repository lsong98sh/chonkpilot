//go:build !windows && !unix

package singleinstance

// fileLock 是占位类型：本平台没有 advisory 文件锁，Acquire 退化为纯 socket 判定。
type fileLock struct{}

// tryLockFile 本平台不支持 → 返回 errLockUnsupported 触发退化路径。
func tryLockFile(string) (*fileLock, error) { return nil, errLockUnsupported }

// release 空实现。
func (l *fileLock) release() {}
