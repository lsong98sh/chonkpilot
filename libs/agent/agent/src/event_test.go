package agent

import (
	"sync"
	"testing"
	"time"
)

var testEventTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func fixedNow() time.Time { return testEventTime }

// sinkRecorder 记录 sink 收到的事件（并发安全）。
type sinkRecorder struct {
	mu     sync.Mutex
	events []Event
}

func (r *sinkRecorder) sink(ev Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *sinkRecorder) all() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Event, len(r.events))
	copy(out, r.events)
	return out
}

func (r *sinkRecorder) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func recvEvent(t *testing.T, s *Subscription) Event {
	t.Helper()
	select {
	case ev, ok := <-s.C:
		if !ok {
			t.Fatalf("subscription closed unexpectedly")
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for event")
	}
	return Event{}
}

func assertClosed(t *testing.T, s *Subscription) {
	t.Helper()
	select {
	case ev, ok := <-s.C:
		if ok {
			t.Fatalf("expected closed subscription, got event %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for subscription to close")
	}
}

// assertNotClosed 直接检查订阅本地状态（同包内部视图），避免依赖 sleep 或
// 读取通道（读取会消费事件）。
func assertNotClosed(t *testing.T, s *Subscription) {
	t.Helper()
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		t.Fatalf("subscription was closed by slow consumer")
	}
}

// assertNoPending 断言通道里没有可立即读出的事件（调用方保证无并发投递）。
func assertNoPending(t *testing.T, s *Subscription) {
	t.Helper()
	select {
	case ev, ok := <-s.C:
		if !ok {
			t.Fatalf("subscription closed unexpectedly")
		}
		t.Fatalf("unexpected pending event %+v", ev)
	default:
	}
}

// drainAvailable 非阻塞读走通道中当前所有事件（无并发投递时即全部）。
func drainAvailable(s *Subscription) []Event {
	var out []Event
drain:
	for {
		select {
		case ev, ok := <-s.C:
			if !ok {
				return out
			}
			out = append(out, ev)
		default:
			break drain
		}
	}
	return out
}

// laggedPayload 断言 ev 是 event_lagged 并返回其载荷。
func laggedPayload(t *testing.T, ev Event) Lagged {
	t.Helper()
	if ev.Type != EventLagged {
		t.Fatalf("event type = %q, want %q (event %+v)", ev.Type, EventLagged, ev)
	}
	lag, ok := ev.Data.(Lagged)
	if !ok {
		t.Fatalf("lagged payload = %T, want Lagged", ev.Data)
	}
	return lag
}

func TestEventHubSeqMonotonic(t *testing.T) {
	rec := &sinkRecorder{}
	h := newEventHub("chat-1", rec.sink, 8, fixedNow)

	types := []EventType{EventChatBusy, EventTurnStarted, EventChatIdle}
	for i, typ := range types {
		ev := h.publish(typ, map[string]int{"i": i})
		if got, want := ev.Seq, uint64(i+1); got != want {
			t.Fatalf("publish %d seq = %d, want %d", i, got, want)
		}
		if ev.ChatID != "chat-1" {
			t.Fatalf("ChatID = %q, want chat-1", ev.ChatID)
		}
		if !ev.Time.Equal(testEventTime) {
			t.Fatalf("Time = %v, want %v", ev.Time, testEventTime)
		}
		if ev.Type != typ {
			t.Fatalf("Type = %q, want %q", ev.Type, typ)
		}
		if ev.Data == nil {
			t.Fatalf("Data = nil, want payload")
		}
	}
	if got, want := h.seq(), uint64(3); got != want {
		t.Fatalf("hub seq = %d, want %d", got, want)
	}

	got := rec.all()
	if len(got) != 3 {
		t.Fatalf("sink received %d events, want 3", len(got))
	}
	for i, ev := range got {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("sink event %d seq = %d, want %d", i, ev.Seq, i+1)
		}
	}
}

func TestEventHubNilSinkAndNilNow(t *testing.T) {
	h := newEventHub("chat-2", nil, 0, nil)
	ev := h.publish(EventChatCreated, nil)
	if ev.Seq != 1 {
		t.Fatalf("seq = %d, want 1", ev.Seq)
	}
	if ev.Time.IsZero() {
		t.Fatalf("Time should default to time.Now")
	}
	if ev.ChatID != "chat-2" {
		t.Fatalf("ChatID = %q", ev.ChatID)
	}
}

func TestEventHubMultipleSubscribers(t *testing.T) {
	h := newEventHub("chat-1", nil, 8, fixedNow)
	subA := h.subscribe(8)
	subB := h.subscribe(8)
	defer subA.Close()
	defer subB.Close()

	for i := 0; i < 5; i++ {
		h.publish(EventStateChanged, i)
	}
	for i := 0; i < 5; i++ {
		for name, sub := range map[string]*Subscription{"A": subA, "B": subB} {
			ev := recvEvent(t, sub)
			if got, want := ev.Seq, uint64(i+1); got != want {
				t.Fatalf("sub %s event %d seq = %d, want %d", name, i, got, want)
			}
		}
	}
}

func TestEventHubSubscribeReplayThenLive(t *testing.T) {
	h := newEventHub("chat-1", nil, 16, fixedNow)
	for i := 0; i < 5; i++ {
		h.publish(EventLLMDelta, i)
	}

	sub := h.subscribeFrom(2, 4)
	defer sub.Close()

	for want := uint64(3); want <= 5; want++ {
		ev := recvEvent(t, sub)
		if ev.Seq != want {
			t.Fatalf("replay seq = %d, want %d", ev.Seq, want)
		}
	}

	h.publish(EventMessage, nil)
	if ev := recvEvent(t, sub); ev.Seq != 6 {
		t.Fatalf("live seq = %d, want 6", ev.Seq)
	}
}

func TestEventHubSubscribeSkipsHistory(t *testing.T) {
	h := newEventHub("chat-1", nil, 16, fixedNow)
	for i := 0; i < 3; i++ {
		h.publish(EventLLMDelta, i)
	}
	sub := h.subscribe(4)
	defer sub.Close()
	h.publish(EventMessage, nil)
	if ev := recvEvent(t, sub); ev.Seq != 4 {
		t.Fatalf("subscribe-from-now first seq = %d, want 4", ev.Seq)
	}
}

func TestEventHubRingCapReplay(t *testing.T) {
	h := newEventHub("chat-1", nil, 3, fixedNow)
	for i := 1; i <= 10; i++ {
		h.publish(EventLLMDelta, i)
	}

	sub := h.subscribeFrom(0, 4)
	defer sub.Close()
	for want := uint64(8); want <= 10; want++ {
		ev := recvEvent(t, sub)
		if ev.Seq != want {
			t.Fatalf("retained replay seq = %d, want %d", ev.Seq, want)
		}
	}

	// 很旧的游标同样只能拿到保留段，不报错。
	old := h.subscribeFrom(1, 4)
	defer old.Close()
	for want := uint64(8); want <= 10; want++ {
		ev := recvEvent(t, old)
		if ev.Seq != want {
			t.Fatalf("old cursor replay seq = %d, want %d", ev.Seq, want)
		}
	}
}

func TestEventHubSubscribeFromDoesNotGrowBeyondReplay(t *testing.T) {
	// 回放数量大于请求 buffer 时自动扩容，保证回放不丢。
	h := newEventHub("chat-1", nil, 64, fixedNow)
	for i := 0; i < 20; i++ {
		h.publish(EventLLMDelta, i)
	}
	sub := h.subscribeFrom(0, 1)
	defer sub.Close()
	for want := uint64(1); want <= 20; want++ {
		ev := recvEvent(t, sub)
		if ev.Seq != want {
			t.Fatalf("seq = %d, want %d", ev.Seq, want)
		}
	}
}

func TestEventHubReplayNoGapNoDuplicate(t *testing.T) {
	h := newEventHub("chat-1", nil, 512, fixedNow)
	for i := 0; i < 100; i++ {
		h.publish(EventLLMDelta, i)
	}
	sub := h.subscribeFrom(20, 512)
	defer sub.Close()
	for i := 0; i < 100; i++ {
		h.publish(EventMessage, i)
	}
	for want := uint64(21); want <= 200; want++ {
		ev := recvEvent(t, sub)
		if ev.Seq != want {
			t.Fatalf("seq = %d, want %d", ev.Seq, want)
		}
	}
}

func TestEventHubSlowSubscriberDoesNotBlockPublisher(t *testing.T) {
	h := newEventHub("chat-1", nil, 16, fixedNow)
	// buffer=1：第一条填满通道，第二条溢出 —— 取走最旧事件，放入 lagged 标记。
	slow := h.subscribe(1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			h.publish(EventLLMDelta, i)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("publisher blocked by slow subscriber")
	}

	// 慢消费者语义变更（P3.7）：不再关闭订阅，通道中的唯一槽位留给 lagged 标记。
	first := recvEvent(t, slow)
	lag := laggedPayload(t, first)
	if first.Seq != 2 {
		t.Fatalf("lagged seq = %d, want 2 (first dropped seq)", first.Seq)
	}
	if lag.Seq != first.Seq || lag.Dropped < 1 {
		t.Fatalf("lagged payload = %+v, want Seq=2 Dropped>=1", lag)
	}
	assertNotClosed(t, slow)
	assertNoPending(t, slow)

	// 关闭后不再发生：订阅仍可用，seq 继续单调、事件继续正常投递。
	if ev := h.publish(EventMessage, nil); ev.Seq != 101 {
		t.Fatalf("seq after slow overflow = %d, want 101", ev.Seq)
	}
	if ev := recvEvent(t, slow); ev.Seq != 101 || ev.Type != EventMessage {
		t.Fatalf("recovered event = %+v, want message seq 101", ev)
	}
}

func TestEventHubSlowSubscriberGetsLagged(t *testing.T) {
	// buffer=2 时能同时保留一条正常事件与一条标记。
	t.Run("buffer2", func(t *testing.T) {
		h := newEventHub("chat-1", nil, 16, fixedNow)
		slow := h.subscribe(2)
		defer slow.Close()

		for i := 0; i < 5; i++ {
			h.publish(EventLLMDelta, i)
		}

		got := drainAvailable(slow)
		if len(got) != 2 {
			t.Fatalf("drained %d events, want 2 (one normal + one lagged): %+v", len(got), got)
		}
		if got[0].Type != EventLLMDelta || got[0].Seq != 2 {
			t.Fatalf("surviving normal event = %+v, want llm_delta seq 2", got[0])
		}
		lag := laggedPayload(t, got[1])
		if got[1].Seq != 3 {
			t.Fatalf("lagged seq = %d, want 3 (first dropped seq)", got[1].Seq)
		}
		if lag.Seq != 3 || lag.Dropped < 1 || lag.Dropped > 3 {
			t.Fatalf("lagged payload = %+v, want Seq=3 Dropped in [1,3]", lag)
		}
		if got[1].ChatID != "chat-1" || got[1].Time.IsZero() {
			t.Fatalf("lagged envelope = %+v, want chat-1 + time", got[1])
		}
		assertNotClosed(t, slow)
	})

	// buffer=1 也要工作：取走唯一一条正常事件 → 放入标记（标记独占槽位）。
	t.Run("buffer1", func(t *testing.T) {
		h := newEventHub("chat-1", nil, 16, fixedNow)
		slow := h.subscribe(1)
		defer slow.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 5; i++ {
				h.publish(EventLLMDelta, i)
			}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("publish blocked on slow subscriber")
		}

		lagged := recvEvent(t, slow)
		lag := laggedPayload(t, lagged)
		if lagged.Seq != 2 {
			t.Fatalf("lagged seq = %d, want 2", lagged.Seq)
		}
		if lag.Dropped < 1 {
			t.Fatalf("lagged dropped = %d, want >= 1", lag.Dropped)
		}
		assertNotClosed(t, slow)
		assertNoPending(t, slow)

		// 标记消费后通道有空位：下一条事件正常投递（不是每次丢弃都补标记）。
		h.publish(EventMessage, nil)
		if ev := recvEvent(t, slow); ev.Seq != 6 || ev.Type != EventMessage {
			t.Fatalf("event after lagged = %+v, want message seq 6", ev)
		}
	})
}

func TestEventHubLaggedThenRecovers(t *testing.T) {
	h := newEventHub("chat-1", nil, 16, fixedNow)
	slow := h.subscribe(1)
	defer slow.Close()

	for i := 0; i < 2; i++ {
		h.publish(EventLLMDelta, i)
	}
	if lag := laggedPayload(t, recvEvent(t, slow)); lag.Dropped < 1 {
		t.Fatalf("lagged dropped = %d, want >= 1", lag.Dropped)
	}

	// 收到标记后继续消费：后续事件按序到达，订阅仍可用。
	// （逐条 publish→recv，避免再次溢出：buffer=1 连续 publish 必然 lag。）
	for want := uint64(3); want <= 5; want++ {
		h.publish(EventMessage, want)
		ev := recvEvent(t, slow)
		if ev.Type != EventMessage || ev.Seq != want {
			t.Fatalf("recovered event = %+v, want message seq %d", ev, want)
		}
	}
	assertNotClosed(t, slow)
	assertNoPending(t, slow)
}

func TestEventHubLaggedCoalesced(t *testing.T) {
	counts := func(t *testing.T, h *eventHub, buffer, publishes int) (normals, markers int, dropped uint64) {
		t.Helper()
		slow := h.subscribe(buffer)
		defer slow.Close()
		for i := 0; i < publishes; i++ {
			h.publish(EventLLMDelta, i)
		}
		for _, ev := range drainAvailable(slow) {
			if ev.Type == EventLagged {
				markers++
				dropped += laggedPayload(t, ev).Dropped
				continue
			}
			normals++
		}
		assertNotClosed(t, slow)
		return normals, markers, dropped
	}

	t.Run("buffer1", func(t *testing.T) {
		h := newEventHub("chat-1", nil, 64, fixedNow)
		normals, markers, dropped := counts(t, h, 1, 20)
		if markers < 1 {
			t.Fatalf("markers = %d, want >= 1", markers)
		}
		if markers > normals+1 {
			t.Fatalf("markers = %d, normals = %d: markers must not exceed normals+1", markers, normals)
		}
		if dropped < 1 || dropped > 20 {
			t.Fatalf("dropped sum = %d, want in [1,20]", dropped)
		}
	})

	t.Run("buffer4", func(t *testing.T) {
		h := newEventHub("chat-1", nil, 64, fixedNow)
		normals, markers, dropped := counts(t, h, 4, 20)
		if markers < 1 || normals < 1 {
			t.Fatalf("markers = %d, normals = %d, want both >= 1", markers, normals)
		}
		if markers > normals+1 {
			t.Fatalf("markers = %d, normals = %d: coalescing broken", markers, normals)
		}
		if dropped < 1 || dropped > 20 {
			t.Fatalf("dropped sum = %d, want in [1,20]", dropped)
		}
	})
}

func TestEventHubPublishNeverBlocksOnSlowSubscriber(t *testing.T) {
	h := newEventHub("chat-1", nil, 64, fixedNow)
	slow := h.subscribe(1) // 永不消费
	defer slow.Close()

	const publishes = 1000
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		for i := 0; i < publishes; i++ {
			h.publish(EventLLMDelta, i)
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("1000 publishes blocked on slow subscriber")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("1000 publishes took %v, want < 1s", elapsed)
	}
	if got := h.seq(); got != publishes {
		t.Fatalf("seq = %d, want %d", got, publishes)
	}
	assertNotClosed(t, slow)
}

func TestEventHubSubscribeFromAfterLagged(t *testing.T) {
	h := newEventHub("chat-1", nil, 32, fixedNow)
	slow := h.subscribe(1)
	defer slow.Close()

	for i := 0; i < 5; i++ {
		h.publish(EventLLMDelta, i)
	}
	lagged := recvEvent(t, slow)
	lag := laggedPayload(t, lagged)

	// 收到 lagged 后按缺口起点重建：ring 内事件无重复，Seq 严格递增；
	// ring 已淘汰的更旧事件允许 gap（补洞只能靠 Snapshot）。
	resumed := h.subscribeFrom(lag.Seq, 8)
	defer resumed.Close()

	seen := make(map[uint64]struct{})
	last := lag.Seq
	for _, ev := range drainAvailable(resumed) {
		if ev.Seq <= lag.Seq {
			t.Fatalf("replay seq %d <= lagged seq %d", ev.Seq, lag.Seq)
		}
		if _, dup := seen[ev.Seq]; dup {
			t.Fatalf("duplicate replay seq %d", ev.Seq)
		}
		if ev.Seq <= last {
			t.Fatalf("replay not increasing: %d after %d", ev.Seq, last)
		}
		seen[ev.Seq] = struct{}{}
		last = ev.Seq
	}
	if len(seen) == 0 {
		t.Fatalf("no replay events after lagged seq %d", lag.Seq)
	}

	// 重建后的订阅继续实时投递。
	if ev := h.publish(EventMessage, nil); ev.Seq != 6 {
		t.Fatalf("seq after resubscribe = %d, want 6", ev.Seq)
	}
	if ev := recvEvent(t, resumed); ev.Seq != 6 || ev.Type != EventMessage {
		t.Fatalf("live event after resubscribe = %+v, want message seq 6", ev)
	}
}

func TestEventHubClose(t *testing.T) {
	rec := &sinkRecorder{}
	h := newEventHub("chat-1", rec.sink, 8, fixedNow)
	subA := h.subscribe(4)
	subB := h.subscribe(4)
	h.publish(EventChatBusy, nil)
	if ev := recvEvent(t, subA); ev.Seq != 1 {
		t.Fatalf("pre-close seq = %d", ev.Seq)
	}

	h.close()
	h.close() // 幂等

	// 关闭采用 drain 语义：subB 缓冲中的事件仍可读出，随后通道关闭。
	if ev := recvEvent(t, subB); ev.Seq != 1 {
		t.Fatalf("subB buffered seq = %d, want 1", ev.Seq)
	}
	assertClosed(t, subA)
	assertClosed(t, subB)

	// 关闭后订阅者立即得到关闭的通道。
	post := h.subscribe(4)
	assertClosed(t, post)
	post.Close() // 已关闭的订阅再 Close 也安全

	// 关闭后 publish 仍分配 seq 但不投递。
	if ev := h.publish(EventMessage, nil); ev.Seq != 2 {
		t.Fatalf("post-close seq = %d, want 2", ev.Seq)
	}
	if got := h.seq(); got != 2 {
		t.Fatalf("seq after post-close publish = %d, want 2", got)
	}
	if got := rec.len(); got != 1 {
		t.Fatalf("sink received %d events, want 1 (no delivery after close)", got)
	}
}

func TestEventHubSubscriptionCloseIdempotent(t *testing.T) {
	h := newEventHub("chat-1", nil, 8, fixedNow)
	sub := h.subscribe(4)
	sub.Close()
	sub.Close()
	h.publish(EventMessage, nil) // 关闭后的订阅不影响发布
	if got := h.seq(); got != 1 {
		t.Fatalf("seq = %d, want 1", got)
	}
	assertClosed(t, sub)
}

func TestEventHubConcurrentPublish(t *testing.T) {
	const (
		publishers   = 8
		perPublisher = 100
		total        = publishers * perPublisher
	)
	rec := &sinkRecorder{}
	h := newEventHub("chat-1", rec.sink, 256, fixedNow)
	sub := h.subscribe(total)
	defer sub.Close()

	var wg sync.WaitGroup
	for p := 0; p < publishers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < perPublisher; i++ {
				h.publish(EventLLMDelta, p)
			}
		}(p)
	}
	wg.Wait()

	if got := h.seq(); got != total {
		t.Fatalf("seq = %d, want %d", got, total)
	}

	// sink 顺序 = Seq 顺序（deliverMu 串行化），且无重号。
	events := rec.all()
	if len(events) != total {
		t.Fatalf("sink got %d events, want %d", len(events), total)
	}
	for i, ev := range events {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("sink event %d seq = %d, want %d", i, ev.Seq, i+1)
		}
	}

	// 订阅者收到全部事件（缓冲足够）。
	seen := make(map[uint64]struct{}, total)
	for i := 0; i < total; i++ {
		ev := recvEvent(t, sub)
		if _, dup := seen[ev.Seq]; dup {
			t.Fatalf("duplicate seq %d at subscriber", ev.Seq)
		}
		seen[ev.Seq] = struct{}{}
	}
	if len(seen) != total {
		t.Fatalf("subscriber saw %d unique seqs, want %d", len(seen), total)
	}
}

func TestEventHubResumeStartSeq(t *testing.T) {
	h := newEventHubFrom("chat-1", nil, 8, fixedNow, 10)
	if got := h.seq(); got != 10 {
		t.Fatalf("resumed seq = %d, want 10", got)
	}
	if ev := h.publish(EventChatRestored, nil); ev.Seq != 11 {
		t.Fatalf("publish after resume seq = %d, want 11", ev.Seq)
	}
	sub := h.subscribeFrom(10, 4)
	defer sub.Close()
	if ev := recvEvent(t, sub); ev.Seq != 11 {
		t.Fatalf("replay after resume seq = %d, want 11", ev.Seq)
	}
}

func TestEventHubBuildDeliver(t *testing.T) {
	rec := &sinkRecorder{}
	h := newEventHub("chat-1", rec.sink, 8, fixedNow)
	sub := h.subscribe(4)
	defer sub.Close()

	ev := h.build(EventTurnStarted, "payload")
	ev.TurnID = "turn-1"
	if ev.Seq != 1 {
		t.Fatalf("build seq = %d, want 1", ev.Seq)
	}
	if got := rec.len(); got != 0 {
		t.Fatalf("build delivered %d events to sink, want 0", got)
	}

	h.deliver(ev)
	got := rec.all()
	if len(got) != 1 || got[0].Seq != 1 || got[0].TurnID != "turn-1" {
		t.Fatalf("sink after deliver = %+v", got)
	}
	if got := recvEvent(t, sub); got.Seq != 1 || got.TurnID != "turn-1" {
		t.Fatalf("subscriber after deliver = %+v", got)
	}

	// ring 在 deliver 后可见。
	late := h.subscribeFrom(0, 4)
	defer late.Close()
	if got := recvEvent(t, late); got.Seq != 1 {
		t.Fatalf("ring replay after build/deliver seq = %d, want 1", got.Seq)
	}

	// 重复 deliver 不重复写 ring。
	h.deliver(ev)
	again := h.subscribeFrom(0, 4)
	defer again.Close()
	if got := recvEvent(t, again); got.Seq != 1 {
		t.Fatalf("ring seq = %d, want 1", got.Seq)
	}
	select {
	case extra := <-again.C:
		t.Fatalf("ring contains duplicate event %+v", extra)
	default:
	}
}
