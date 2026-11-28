package sandbox

import (
	"strings"
	"sync"
)

var (
	tagMu   sync.Mutex
	tagDone = map[string]bool{}
)

// EnsureLowILCached 给目录打 Low IL 标签（幂等；进程内缓存**成功**结果）。
//
// 语义与 [EnsureLowIL] 相同，额外缓存已成功打标的真实路径 —— 脚本执行（task_run / 定时任务）
// 每次 spawn 都打一遍会起一个 icacls 子进程，高频路径上代价明显。
//
// 返回：
//   - nil：已打标（本次或此前成功，命中缓存）；
//   - [ErrUnsupportedPlatform]：非 Windows。调用方按「不隔离」降级，不应告警；
//   - 其它错误：打标失败（无 WRITE_OWNER / SeRelabelPrivilege 等）。该目录对沙箱子进程
//     **不可写**（fail-closed），调用方须如实记录，不要把它放进 Writable。
//
// 失败**不缓存**：权限可能被修正，下一次仍有机会成功。
func EnsureLowILCached(dir string) error {
	d := ExistingRealPath(strings.TrimSpace(dir))
	if d == "" {
		return nil // 空路径 = 无可打标目标（非错误）
	}
	tagMu.Lock()
	done := tagDone[d]
	tagMu.Unlock()
	if done {
		return nil
	}
	if err := EnsureLowIL(d); err != nil {
		return err
	}
	tagMu.Lock()
	tagDone[d] = true
	tagMu.Unlock()
	return nil
}
