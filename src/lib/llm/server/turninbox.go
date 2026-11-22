// turninbox.go —— 轮次输入队列。
//
// 旧实现是 `chan ChatMsg`（容量 64）+ 满队列时为不可丢消息起一个裸 goroutine 挂起投递：
// 该消息在「任何状态之外」等待 —— 崩溃即丢、诊断不可见（无 Len、无归属）。本队列与
// chatInbox 同构：Push 永不阻塞、Len 可查、等待点只有一个（TakeOrNotify）。
//
// 丢弃策略保持既有语义：只有「工具通知」（role=user, kind=notify）在软上限后丢弃；
// tool 结果 / 用户文本 / 「继续」永不丢。
package server

import "sync"

const (
	// turnInputSoftCap 是可丢消息（工具通知）的软上限（与旧 channel 容量一致）。
	turnInputSoftCap = 64
	// turnInputHighWater 仅在日志中告警；非可丢消息永不因高水位丢弃。
	turnInputHighWater = 256
)

// turnInbox 是 per-turn 内存 FIFO（并发安全）。
type turnInbox struct {
	mu     sync.Mutex
	q      []ChatMsg
	notify chan struct{} // 关闭即广播；等待者醒来后重建
}

// newTurnInbox 构造空队列。
func newTurnInbox() *turnInbox { return &turnInbox{} }

// Push 入队并唤醒等待者（永不阻塞；非可丢消息不会丢）。
func (q *turnInbox) Push(msg ChatMsg) {
	q.mu.Lock()
	q.q = append(q.q, msg)
	if q.notify != nil {
		close(q.notify)
		q.notify = nil
	}
	q.mu.Unlock()
}

// TakeOrNotify 原子地「取队首 / 登记等待」：队列非空 → 返回消息；否则返回一个将被
// 下一次 Push 关闭的通知通道。两步必须在同一把锁内，否则会丢唤醒。
func (q *turnInbox) TakeOrNotify() (ChatMsg, bool, <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.q) > 0 {
		msg := q.q[0]
		q.q = q.q[1:]
		return msg, true, nil
	}
	if q.notify == nil {
		q.notify = make(chan struct{})
	}
	return ChatMsg{}, false, q.notify
}

// Len 返回积压条数（诊断 / 测试 / 软上限判定）。
func (q *turnInbox) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.q)
}
