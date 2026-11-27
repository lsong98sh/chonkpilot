// 流式增量观察通道（P3.2 前置：token/思维链增量）。
//
// 设计约束（与事件日志分离，避免逐 token 写 Store）：
//   - MessageDelta 是**瞬态观察数据**：不分配 Event.Seq、不写事件日志、不进快照；
//     权威文本仍以轮末 assistant Message 为准，消费者必须做终态对账。
//   - 每个 Chat 一个 deltaHub，按订阅者做非阻塞扇出；满缓冲时丢最旧的一条并在
//     下一条上携带累计 Dropped，慢消费者不会阻塞 Runner/Chat loop。
//   - 订阅关闭（显式 Close / Chat 收口）关闭通道；关闭后 publish 静默丢弃。
//
// 与 Event（EventLLMDelta）的区别：Event 是持久状态流（Seq/Store/replay），
// delta 是可丢的 UI 观察流（无 Seq、无 replay）。主仓若需要 llm_delta 事件，
// 由宿主订阅本通道后自行合成 UI 帧，不把每 token 写进 bbolt。
package agent

import (
	"sync"
)

// MessageDelta 是一次流式增量。Text 与 Reasoning 可同时非空（同帧文本+思维链）。
type MessageDelta struct {
	ChatID    string `json:"chat_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	Step      int    `json:"step,omitempty"`
	Text      string `json:"text,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	// Dropped 是该订阅者自上次成功收到 delta 以来累计丢弃的条数。
	// 非零表示增量有缺口：消费者应以最终 assistant 消息为准（不要拼接残缺文本）。
	Dropped uint64 `json:"dropped,omitempty"`
}

// DeltaSubscription 是流式增量订阅。C 在 Close/Chat 收口后关闭。
type DeltaSubscription struct {
	C    <-chan MessageDelta
	ch   chan MessageDelta
	hub  *deltaHub
	once sync.Once
	// dropped 只在 hub.mu 内读写（丢帧累计，随下一帧回传给消费者）。
	dropped uint64
}

// Close 移除订阅并关闭 C；幂等且可重复调用。
func (s *DeltaSubscription) Close() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		if s.hub != nil {
			s.hub.unsubscribe(s)
		}
	})
}

type deltaHub struct {
	mu     sync.Mutex
	subs   map[*DeltaSubscription]struct{}
	closed bool
}

func newDeltaHub() *deltaHub {
	return &deltaHub{subs: make(map[*DeltaSubscription]struct{})}
}

// subscribe 注册一个订阅；buffer <= 0 → 64。
func (h *deltaHub) subscribe(buffer int) *DeltaSubscription {
	if buffer <= 0 {
		buffer = 64
	}
	ch := make(chan MessageDelta, buffer)
	sub := &DeltaSubscription{C: ch, ch: ch, hub: h}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		close(ch)
		return sub
	}
	h.subs[sub] = struct{}{}
	return sub
}

// publish 非阻塞扇出：满则丢最旧一条并累计 dropped，下一帧携带累计值。
func (h *deltaHub) publish(d MessageDelta) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || len(h.subs) == 0 {
		return
	}
	for sub := range h.subs {
		out := d
		if sub.dropped > 0 {
			out.Dropped = sub.dropped
			sub.dropped = 0
		}
		select {
		case sub.ch <- out:
			continue
		default:
		}
		// 缓冲已满：丢最旧一条后重试；仍失败则累计丢弃。
		select {
		case <-sub.ch:
			sub.dropped++
		default:
		}
		select {
		case sub.ch <- out:
		default:
			sub.dropped++
		}
	}
}

func (h *deltaHub) unsubscribe(sub *DeltaSubscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[sub]; !ok {
		return
	}
	delete(h.subs, sub)
	close(sub.ch)
}

// close 关闭全部订阅通道；幂等。close 之后 publish 静默丢弃。
func (h *deltaHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for sub := range h.subs {
		delete(h.subs, sub)
		close(sub.ch)
	}
}
