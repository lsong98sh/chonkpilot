package agent

import (
	"context"
	"errors"
	"sync"
)

// 邮箱错误。enqueue 非阻塞：满 / 已关闭都同步返回错误，由调用方转成
// Receipt（CodeQueueFull 等）。
var (
	// ErrMailboxFull 表示有界邮箱已满，命令未被接受。
	ErrMailboxFull = errors.New("mailbox full")
	// ErrMailboxClosed 表示邮箱已关闭，不再接受入队。
	ErrMailboxClosed = errors.New("mailbox closed")
)

const defaultMailboxCapacity = 256

// mailbox 是每 Chat 一条的有界 FIFO 命令队列（§5.1）。
//
// 语义：
//   - 入队非阻塞；满 → ErrMailboxFull；已关闭 → ErrMailboxClosed。
//   - 出队阻塞，直到有命令、ctx 结束或邮箱关闭且已排空。
//   - close 是幂等的，且采用 drain 语义：已入队的命令仍可被取出，
//     取空之后 receive 返回 false。
//
// 实现：互斥锁保护的环形缓冲 + 容量为 1 的信号通道（条件变量）。信号
// 通道允许“丢失”唤醒（信号满时丢弃），因为每个被唤醒的接收者都会在
// 锁内把缓冲区取空后才重新阻塞，不会出现“有数据但无人被唤醒”。关闭
// 使用独立的 done 通道，避免对信号通道 send-on-closed 的竞态。
type mailbox struct {
	mu     sync.Mutex
	buf    []command
	head   int
	count  int
	size   int
	closed bool
	ready  chan struct{}
	done   chan struct{}
}

func newMailbox(size int) *mailbox {
	if size <= 0 {
		size = defaultMailboxCapacity
	}
	return &mailbox{
		buf:   make([]command, size),
		size:  size,
		ready: make(chan struct{}, 1),
		done:  make(chan struct{}),
	}
}

// enqueue 非阻塞入队。并发生产者之间由锁串行化，FIFO 顺序即加锁顺序。
func (m *mailbox) enqueue(cmd command) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrMailboxClosed
	}
	if m.count == m.size {
		m.mu.Unlock()
		return ErrMailboxFull
	}
	m.buf[(m.head+m.count)%m.size] = cmd
	m.count++
	m.mu.Unlock()

	m.signal()
	return nil
}

// receive 阻塞出队。返回 (nil, false) 表示邮箱已关闭且排空，或 ctx 结束。
// 若取命令与 ctx 结束同时就绪，优先返回命令，随后一次调用才返回 false。
func (m *mailbox) receive(ctx context.Context) (command, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		m.mu.Lock()
		if m.count > 0 {
			cmd := m.takeLocked()
			m.mu.Unlock()
			return cmd, true
		}
		if m.closed {
			m.mu.Unlock()
			return nil, false
		}
		m.mu.Unlock()

		select {
		case <-m.ready:
			// 可能只是陈旧信号；回到循环顶部重新检查。
		case <-m.done:
			// 关闭后仍可能残留数据，回到顶部尝试 drain。
		case <-ctx.Done():
			// 最后一次机会：取走与取消同时到达的命令，避免丢命令。
			m.mu.Lock()
			if m.count > 0 {
				cmd := m.takeLocked()
				m.mu.Unlock()
				return cmd, true
			}
			m.mu.Unlock()
			return nil, false
		}
	}
}

// depth 返回近似队列长度（持锁读，非原子快照）。
func (m *mailbox) depth() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.count
}

// close 幂等关闭邮箱；已入队命令保留供读取（drain），之后 receive 返回 false。
func (m *mailbox) close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()
	close(m.done)
}

func (m *mailbox) takeLocked() command {
	cmd := m.buf[m.head]
	m.buf[m.head] = nil
	m.head = (m.head + 1) % m.size
	m.count--
	return cmd
}

// signal 非阻塞唤醒一个接收者；信号通道已满意味着已有待消费的唤醒，丢弃即可。
func (m *mailbox) signal() {
	select {
	case m.ready <- struct{}{}:
	default:
	}
}
