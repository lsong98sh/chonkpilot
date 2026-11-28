package agent

import (
	"sync"
	"time"
)

const (
	defaultEventRingSize = 256
	defaultSubBuffer     = 64
)

// eventHub 是每 Chat 的事件广播中心（§5.7）：
//
//   - 唯一的 Seq 分配点（每 Chat 从 1 开始单调递增）；
//   - 最近的环形缓冲，供断线重连补洞；
//   - 同步 sink（可选）与多个订阅者。
//
// 锁分层：
//
//	mu        保护 seq/ring/subscription 注册表；只在内存操作，绝不跨 sink 调用；
//	deliverMu 串行化“分配 Seq + 投递”，保证 sink 与订阅者看到的事件顺序与 Seq 一致。
//
// 因此慢 sink 只会阻塞其他 publish，不会阻塞 seq()/subscribeFrom() 等状态读取，
// 更不会阻塞订阅者的出队。
//
// sink 回调内不得再次调用 publish（deliverMu 不可重入）。
type eventHub struct {
	deliverMu sync.Mutex

	mu       sync.Mutex
	chatID   string
	sink     EventSink
	now      func() time.Time
	ring     []Event
	ringNext int
	ringLen  int
	ringed   uint64 // 已写入 ring 的最后一个 Seq
	seqVal   uint64
	subs     map[*Subscription]struct{}
	closed   bool
}

func newEventHub(chatID string, sink EventSink, ringSize int, now func() time.Time) *eventHub {
	if ringSize <= 0 {
		ringSize = defaultEventRingSize
	}
	if now == nil {
		now = time.Now
	}
	return &eventHub{
		chatID: chatID,
		sink:   sink,
		now:    now,
		ring:   make([]Event, ringSize),
		subs:   make(map[*Subscription]struct{}),
	}
}

// newEventHubFrom 恢复场景使用：Seq 从 startSeq 继续，ring 从空开始。
// 因此 subscribeFrom(seq <= startSeq) 只回放恢复之后产生的事件，调用方应以
// LoadedChat.Revision 作为基线。
func newEventHubFrom(chatID string, sink EventSink, ringSize int, now func() time.Time, startSeq uint64) *eventHub {
	h := newEventHub(chatID, sink, ringSize, now)
	h.seqVal = startSeq
	h.ringed = startSeq
	return h
}

// publish 分配下一个 Seq，写入环形缓冲，然后投递给 sink 与所有订阅者。
// 关闭后调用仍然分配 Seq（保持单调），但不投递，也不 panic。
// 返回的事件始终携带已分配的 Seq。
//
// 状态事件需要“先落库、后 emit”时用 build + deliver（见 Chat.emit）；
// publish 是二者的原子版本。
func (h *eventHub) publish(t EventType, data any) Event {
	h.deliverMu.Lock()
	defer h.deliverMu.Unlock()

	h.mu.Lock()
	h.seqVal++
	ev := Event{
		Seq:    h.seqVal,
		Type:   t,
		ChatID: h.chatID,
		Time:   h.now(),
		Data:   data,
	}
	h.mu.Unlock()

	h.deliverLocked(ev)
	return ev
}

// build 仅分配 Seq 并构造事件（不入 ring、不投递），用于先在 Store 事务里
// 持久化、成功后再 deliver 的路径。
//
// 约定：build/deliver 成对按 Seq 顺序调用（Chat loop 单线程 emit 即满足）；
// 需要并发安全的一步到位投递请用 publish。
func (h *eventHub) build(t EventType, data any) Event {
	h.deliverMu.Lock()
	defer h.deliverMu.Unlock()

	h.mu.Lock()
	h.seqVal++
	ev := Event{
		Seq:    h.seqVal,
		Type:   t,
		ChatID: h.chatID,
		Time:   h.now(),
		Data:   data,
	}
	h.mu.Unlock()
	return ev
}

// deliver 投递一个已由 build（或 publish）分配 Seq 的事件：写 ring，然后
// 分发给 sink 与订阅者。关闭后静默丢弃，不 panic。调用方可先修改
// ChatID/TurnID/Round/Step 等字段再 deliver（按值传递）。
func (h *eventHub) deliver(ev Event) {
	h.deliverMu.Lock()
	defer h.deliverMu.Unlock()
	h.deliverLocked(ev)
}

// deliverLocked 要求持有 deliverMu。ring 只在 deliver 时写入 committed 事件，
// 保证“先落库、后可见”；同时用 ringed 去重，避免同一 Seq 写两次。
//
// 订阅者投递（s.offer）恒为非阻塞：慢订阅者只会丢弃自己的事件并收到
// event_lagged 标记，绝不阻塞 publish/deliver（G6）。
func (h *eventHub) deliverLocked(ev Event) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if ev.Seq > h.ringed {
		h.appendRingLocked(ev)
		h.ringed = ev.Seq
	}
	sink := h.sink
	subs := h.subsLocked()
	h.mu.Unlock()

	if sink != nil {
		sink(ev)
	}
	for _, s := range subs {
		s.offer(ev)
	}
}

// seq 返回当前最后一个 Seq（初始为 0）。
func (h *eventHub) seq() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seqVal
}

// subscribe 从当前时刻开始订阅（不回放历史）。
func (h *eventHub) subscribe(buffer int) *Subscription {
	return h.subscribeFrom(h.seq(), buffer)
}

// subscribeFrom 原子地完成“回放 ring 中 Seq > from 的事件 + 注册为实时订阅”，
// 因此不会漏事件也不会重复。ring 已淘汰的历史无法回放，调用方应以 Snapshot
// 为基线；这里不返回错误。
//
// buffer <= 0 时使用默认容量；若回放数量大于 buffer，通道容量会自动放大到
// 回放数量，保证回放不丢。
//
// hub 已关闭时返回一个已关闭的订阅（读取立即得到零值，ok=false）。
func (h *eventHub) subscribeFrom(from uint64, buffer int) *Subscription {
	if buffer <= 0 {
		buffer = defaultSubBuffer
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		out := make(chan Event)
		close(out)
		return &Subscription{C: out, out: out, h: h, closed: true}
	}
	replay := h.replayLocked(from)
	size := buffer
	if len(replay) > size {
		size = len(replay)
	}
	sub := &Subscription{h: h, out: make(chan Event, size)}
	sub.C = sub.out
	for _, ev := range replay {
		sub.out <- ev
	}
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub
}

// close 关闭所有订阅者；之后 publish 仍分配 Seq 但不投递。幂等。
func (h *eventHub) close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	subs := h.subsLocked()
	h.subs = make(map[*Subscription]struct{})
	h.mu.Unlock()

	for _, s := range subs {
		s.close()
	}
}

func (h *eventHub) unsub(s *Subscription) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
}

func (h *eventHub) subsLocked() []*Subscription {
	if len(h.subs) == 0 {
		return nil
	}
	out := make([]*Subscription, 0, len(h.subs))
	for s := range h.subs {
		out = append(out, s)
	}
	return out
}

func (h *eventHub) appendRingLocked(ev Event) {
	h.ring[h.ringNext] = ev
	h.ringNext = (h.ringNext + 1) % len(h.ring)
	if h.ringLen < len(h.ring) {
		h.ringLen++
	}
}

// replayLocked 按时间升序返回 Seq > from 的保留事件。
func (h *eventHub) replayLocked(from uint64) []Event {
	var out []Event
	start := (h.ringNext - h.ringLen + len(h.ring)) % len(h.ring)
	for i := 0; i < h.ringLen; i++ {
		ev := h.ring[(start+i)%len(h.ring)]
		if ev.Seq > from {
			out = append(out, ev)
		}
	}
	return out
}

// Subscription 是只读事件游标。
//
// 慢消费者策略（G6）：投递恒为非阻塞，通道满时**不关闭订阅**，而是丢弃溢出
// 事件并尽力在通道里放一条 event_lagged 标记：
//
//   - 通道可写 → 正常入队，并清除 lag 状态（lagPending=false，丢弃计数清零）。
//   - 通道满 → 丢弃当前事件（dropped++）。若当前没有待确认的标记
//     （lagPending=false），从通道非阻塞取走最旧事件腾出槽位，再非阻塞写入
//     Event{Type:EventLagged, Seq:被丢弃事件的 Seq, Data:Lagged{...}}，并置
//     lagPending=true。标记本身占用一个槽位，因此通道容量为 1 也能工作：
//     取走唯一一条 → 放入标记。
//   - 已有标记未确认（lagPending=true）时继续丢弃并累加 dropped，不再插标记，
//     避免每次丢弃都塞标记而挤占消费者；一次溢出期最多一个标记。
//   - 取/发遇到消费者并发读写失败 → 放弃本次标记（不阻塞、不关闭），下次溢出
//     再试。
//
// Lagged.Dropped 是“自上次成功入队正常事件以来”的丢弃数（正常入队后清零，标记
// 入队不清零，便于累计展示）；Lagged.Seq 是本次缺口起点，直接复用被丢弃事件的
// Seq，不新分配 Seq、不写 ring、不写 Store。标记只是实时流提示：消费方收到后应以
// lastSeen Seq 调 SubscribeFrom 或取 Snapshot 重建；ring 已淘汰的部分只能靠
// Snapshot 补。
//
// Close 幂等；关闭后不再接收事件，hub 也会移除注册；关闭时清空丢弃计数。
type Subscription struct {
	C <-chan Event

	h   *eventHub
	out chan Event

	mu         sync.Mutex
	closed     bool
	dropped    uint64 // 自上次成功入队正常事件以来的丢弃数（下次标记的 Dropped）
	lagPending bool   // 已有 event_lagged 标记入队、尚未被正常事件取代
}

// Close 幂等关闭订阅：注销并关闭 C。重复调用安全。
func (s *Subscription) Close() {
	s.close()
	if s.h != nil {
		s.h.unsub(s)
	}
}

// offer 非阻塞投递：通道满则丢弃事件并（尽力）放一条 event_lagged 标记；
// 永不阻塞、永不因慢消费者关闭订阅。
//
// 调用方（deliverLocked）已由 deliverMu 串行化，因此同一订阅不会并发 offer；
// 这里仍用非阻塞 select 兼容消费者并发读写与 Close。不接触 hub.mu。
func (s *Subscription) offer(ev Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}

	// 快速路径：有空位就正常入队，并清除 lag 状态。
	select {
	case s.out <- ev:
		s.lagPending = false
		s.dropped = 0
		return
	default:
	}

	// 溢出：丢弃当前事件。已有标记在队时只累加计数，避免标记淹没消费者。
	s.dropped++
	if s.lagPending {
		return
	}

	// 为标记腾出槽位：取走最旧事件。若消费者同时把它读走 / 通道意外可写，
	// 直接放弃本次标记，不阻塞。
	select {
	case <-s.out:
	default:
		return
	}
	lag := Event{
		Seq:    ev.Seq, // 缺口起点：被丢弃事件的 Seq（不新分配 Seq）
		Type:   EventLagged,
		ChatID: ev.ChatID,
		Time:   ev.Time,
		Data:   Lagged{Seq: ev.Seq, Dropped: s.dropped},
	}
	select {
	case s.out <- lag:
		s.lagPending = true
	default:
		// 极端竞争下仍写不进去：放弃本次标记，下次溢出重试。
	}
}

// close 只关闭通道与本地状态，不触碰 hub 注册表；幂等。
func (s *Subscription) close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.out)
	}
	s.dropped = 0
	s.lagPending = false
	s.mu.Unlock()
}
