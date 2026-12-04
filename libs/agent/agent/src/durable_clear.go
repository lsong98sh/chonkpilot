package agent

import (
	"sync"
	"time"
)

// durable_clear.go 实现命令日志的异步批量删除（CommandBatchStore 路径）。
//
// 背景：loop 每处理完一条 durable 命令都要删除它的命令日志行。逐条删除在
// bbolt 实现里是"全桶扫描 + 一次事务"，队列深时退化成 O(n²)，且把存储 I/O
// 放回了唯一 writer 的串行路径上。
//
// 语义（与逐条删除完全一致）：
//   - push 只入内存队列，不阻塞 loop、不丢 id；
//   - 删除失败时该批行保留 → 下次 resume 重放（at-least-once，命令幂等）；
//   - loop 退出后做一次收尾 flush（opCtx，不受会话取消影响）。
const (
	clearFlushInterval = 50 * time.Millisecond
	clearFlushBatch    = 128
)

// clearQueue 是 loop → 清除 goroutine 的单向 id 队列。
// 用互斥锁而不是 channel：push 必须永不阻塞（loop 不能等待存储），
// 而 channel 满了要么丢（不可接受）要么阻塞（不可接受）。
type clearQueue struct {
	mu  sync.Mutex
	ids []string
	sig chan struct{}
}

func newClearQueue() *clearQueue {
	return &clearQueue{sig: make(chan struct{}, 1)}
}

// push 追加一个待删除 id；空 id 忽略。唤醒是"边沿触发 + 丢弃重复"。
func (q *clearQueue) push(id string) {
	if id == "" {
		return
	}
	q.mu.Lock()
	q.ids = append(q.ids, id)
	q.mu.Unlock()
	select {
	case q.sig <- struct{}{}:
	default:
	}
}

// take 取走最多 max 个 id；队列空返回 nil。原地前移，避免每次 flush 分配。
func (q *clearQueue) take(max int) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ids) == 0 {
		return nil
	}
	n := len(q.ids)
	if n > max {
		n = max
	}
	// out 必须是独立切片：下面的原地前移会覆盖 q.ids[0:n]，
	// 若 out 与 q.ids 共享底层数组就会把取出的 id 冲掉。
	out := make([]string, n)
	copy(out, q.ids[:n])
	q.ids = append(q.ids[:0], q.ids[n:]...)
	return out
}

// runDurableClear 是清除 goroutine：信号或定时器触发，直到 loop 退出后收尾。
func (c *Chat) runDurableClear() {
	defer close(c.clearDone)
	ticker := time.NewTicker(clearFlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.clearQ.sig:
		case <-ticker.C:
		case <-c.clearStop:
			// loop 正在收口：不会再有 push，把队列（含已取走的批）删干净后退出。
			// 用 opCtx 是因为此时 c.ctx 可能已被取消（Delete/Shutdown 路径）。
			c.flushDurableClear()
			return
		}
		c.flushDurableClear()
	}
}

// stopDurableClear 停止清除 goroutine 并等它完成收尾删除（幂等）。
func (c *Chat) stopDurableClear() {
	if c.cmdBatch == nil {
		return
	}
	close(c.clearStop)
	<-c.clearDone
}

// flushDurableClear 连续取批提交，直到队列空或遇到失败（失败留待下个 tick）。
func (c *Chat) flushDurableClear() {
	for {
		ids := c.clearQ.take(clearFlushBatch)
		if len(ids) == 0 {
			return
		}
		if err := c.cmdBatch.RemoveCommands(c.opCtx(), c.scope, c.id, ids); err != nil {
			c.a.logger.Warn("agent: durable mailbox batch remove failed",
				"chat", c.id, "count", len(ids), "err", err)
			return
		}
	}
}
