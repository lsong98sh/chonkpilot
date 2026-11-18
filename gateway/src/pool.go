// 动态实例池（L6 改「动态池 · 不保留 free 池」，2026-10-28 用户拍板，见 26-mcp-gateway §9）。
//
// 键 = (workdir, exe)：一个 provider 对应一个 exe / 连接点（entry.Runtime / entry.URL），
// 故 provider 内的键只需 workdir（不同 provider = 不同 exe）。`isolate=false` → 共享单槽
// （p.shared，行为与改前一致），不走本池。
//
// 生命周期只有三条清理路径：
//  1. 一次调用结束 → 在该键上最多等 handoffWait（缺省 1s）：期间取到同键任务 → **直接把同一
//     实例移交**（不重新 spawn、不重建连接）；等不到 → 销毁进程并移出；
//  2. 进程 / 会话自退（EOF / 非零退出码）→ 立即移出并记日志（不重试）；
//  3. 键关闭（workdir 关闭 / 宿主退出 / 作废重建）→ 整键清（在飞走取消阶梯，Job Object 兜底）。
//
// 实例数**按需从 0 涨到 maxConcurrent**（缺省 5，且不超过 Params.MaxTasks）；**没有 free 队列、
// 没有空闲 TTL、没有后台回收线程**。等待队列**按键分建**（不同项目互不排队）；通知一律走
// channel（waiter.wake / keyPool.arrive 广播），不做 sleep 轮询。
package mcpgateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// defaultHandoffWait 是实例释放后的「交接护栏」：调用结束在该键上最多等这么久，期间到达的
// 同键任务直接接管同一实例；超时即销毁进程。**非配置键**（单测可直改 provider.handoffWait）。
const defaultHandoffWait = time.Second

// errPoolKeyClosed 表示该键已关闭（workdir 关闭 / 宿主退出 / 作废重建），不再建新实例。
var errPoolKeyClosed = errors.New("pool key closed")

// keyPool 是一个动态池键的全部运行态（键 = (workdir, exe)）。
type keyPool struct {
	key     string // 池键（= workdir；provider 内 exe 固定）
	workdir string
	max     int // 该键实例上限（= maxConcurrent）

	mu       sync.Mutex
	live     map[*connSlot]bool // 存活实例
	idle     []*connSlot        // 空闲实例（inFlight == 0；释放者在交接护栏内等待其被取走）
	building int                // 建连中的实例数（计入上限）
	waiters  []*poolWaiter      // 该键的 FIFO 等待队列
	// arrive 是**广播**通道（关闭后替换）：空闲实例被取走 / 实例销毁 / 键关闭 → 唤醒
	// 交接护栏中的释放者与所有等待者重新判定（不做 sleep 轮询）。
	arrive chan struct{}
	closed bool
}

// poolWaiter 是一个排队中的调用：slot 接收**直接移交**的实例（缓冲 1，移交在键锁内完成，
// 不会丢实例）；wake 用于「容量释放 / 建连失败」时唤醒重试（可自行 spawn）。
type poolWaiter struct {
	slot chan *connSlot
	wake chan struct{}
}

// keyPool 取（懒建）指定 workdir 的动态池键。
func (p *proxyProvider) keyPool(wd string) *keyPool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.keys == nil {
		p.keys = map[string]*keyPool{}
	}
	if k := p.keys[wd]; k != nil {
		return k
	}
	k := &keyPool{
		key: wd, workdir: wd, max: p.maxConcurrent,
		live: map[*connSlot]bool{}, arrive: make(chan struct{}),
	}
	p.keys[wd] = k
	return k
}

// takeKey 取出并移出指定 workdir 的池键（未命中 → nil）。
func (p *proxyProvider) takeKey(wd string) *keyPool {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.keys[wd]
	if k != nil {
		delete(p.keys, wd)
	}
	return k
}

func (k *keyPool) activeLocked() int { return len(k.live) + k.building }

// broadcastLocked 广播一次状态变化（关闭当前通道并替换）。
func (k *keyPool) broadcastLocked() {
	if k.arrive != nil {
		close(k.arrive)
	}
	k.arrive = make(chan struct{})
}

// wakeAllLocked 唤醒全部等待者重试（容量释放 / 键关闭）。
func (k *keyPool) wakeAllLocked() {
	for _, w := range k.waiters {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// handOffLocked 把实例**直接移交**队首等待者（同一实例继续服务同键任务，不重新 spawn）。
// 移交在键锁内完成（缓冲通道非阻塞）→ 与 dropWaiter 原子，不会出现「实例移交给已放弃的等待者」。
func (k *keyPool) handOffLocked(s *connSlot) bool {
	if len(k.waiters) == 0 {
		return false
	}
	w := k.waiters[0]
	k.waiters = k.waiters[1:]
	s.inFlight.Add(1) // 移交即占用
	w.slot <- s
	k.broadcastLocked()
	return true
}

// dropWaiter 把等待者移出队列；返回 false = 它已被移交给实例（调用方须取回并归还）。
func (k *keyPool) dropWaiter(w *poolWaiter) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, c := range k.waiters {
		if c == w {
			k.waiters = append(k.waiters[:i], k.waiters[i+1:]...)
			return true
		}
	}
	return false
}

func (k *keyPool) inIdleLocked(s *connSlot) bool {
	for _, c := range k.idle {
		if c == s {
			return true
		}
	}
	return false
}

func (k *keyPool) removeIdleLocked(s *connSlot) {
	for i, c := range k.idle {
		if c == s {
			k.idle = append(k.idle[:i], k.idle[i+1:]...)
			return
		}
	}
}

// acquireInstance 取得该键上的一个实例（占用）：空闲实例 → 直接复用；未达上限 → spawn；
// 已达上限 → 入**该键**的等待队列（排队超时 → pool_timeout；键关闭 / ctx 取消 → 立即返回）。
func (p *proxyProvider) acquireInstance(ctx context.Context, wd string) (*connSlot, *keyPool, error) {
	k := p.keyPool(wd)
	var expired <-chan time.Time
	if p.queueTimeout > 0 {
		timer := time.NewTimer(p.queueTimeout)
		defer timer.Stop()
		expired = timer.C
	}
	for {
		k.mu.Lock()
		if k.closed {
			k.mu.Unlock()
			return nil, k, errPoolKeyClosed
		}
		if len(k.idle) > 0 {
			s := k.idle[0]
			k.idle = k.idle[1:]
			if s.destroyed.Load() || s.cancelling.Load() {
				k.mu.Unlock()
				// 已销毁 / 正被取消阶梯标记「取消中」（D-68：绝不复用待关闭的实例）→ 收口后重试。
				p.destroyInstance(k, s)
				continue
			}
			s.inFlight.Add(1)
			s.touch()
			// 唤醒交接护栏中的释放者（它据「实例已不在 idle」判定移交成功）。
			k.broadcastLocked()
			k.mu.Unlock()
			return s, k, nil
		}
		if k.activeLocked() < k.max {
			k.building++
			k.mu.Unlock()
			s, err := p.spawnInstance(ctx, k, wd)
			if err != nil {
				return nil, k, err
			}
			return s, k, nil
		}
		w := &poolWaiter{slot: make(chan *connSlot, 1), wake: make(chan struct{}, 1)}
		k.waiters = append(k.waiters, w)
		k.mu.Unlock()

		select {
		case s := <-w.slot:
			return s, k, nil
		case <-w.wake:
			// 容量释放（实例销毁/建连失败）→ 先把自己移出队列再重试，否则旧 waiter 会残留在
			// 队列里，后续移交可能投给已不再监听的等待者（实例永久占用）。
			if !k.dropWaiter(w) {
				select {
				case s := <-w.slot: // 已被并发移交 → 直接使用
					return s, k, nil
				default:
				}
			}
			continue
		case <-ctx.Done():
			p.abandonWaiter(k, w)
			return nil, k, ctx.Err()
		case <-expired:
			p.abandonWaiter(k, w)
			return nil, k, &CallError{
				Kind:  ErrKindPoolTimeout,
				Cause: fmt.Sprintf("server %s: %d instance(s) busy for work_dir %q, queued > %s", p.name, k.max, wd, p.queueTimeout),
			}
		case <-p.stopCh:
			p.abandonWaiter(k, w)
			return nil, k, errPoolKeyClosed
		}
	}
}

// abandonWaiter 放弃排队：已移交（dropWaiter=false）→ 归还实例（按交接规则收口）。
func (p *proxyProvider) abandonWaiter(k *keyPool, w *poolWaiter) {
	if k.dropWaiter(w) {
		return
	}
	select {
	case s := <-w.slot:
		p.releaseInstance(k, s)
	default:
	}
}

// spawnInstance 新建一个实例（建连在键锁外进行），并计入该键的活跃数。
func (p *proxyProvider) spawnInstance(ctx context.Context, k *keyPool, wd string) (*connSlot, error) {
	s, err := buildSlot(p.entry, p.sandboxOn, wd, p.logf, p.clientHooks)
	if err == nil {
		err = s.connect(ctx, p.endpoint)
	}
	k.mu.Lock()
	k.building--
	if err != nil {
		k.broadcastLocked()
		k.wakeAllLocked() // 容量已释放 → 等待者可重试（自行 spawn）
		k.mu.Unlock()
		if s != nil {
			_ = s.Close()
		}
		return nil, err
	}
	if k.closed || p.closed() || p.closing.Load() {
		k.broadcastLocked()
		k.wakeAllLocked()
		k.mu.Unlock()
		_ = s.Close()
		return nil, errPoolKeyClosed
	}
	s.key = k.key
	s.kpool = k
	s.gen = p.genSeq.Add(1)
	s.inFlight.Store(1)
	k.live[s] = true
	n := p.spawnSeq.Add(1)
	live := len(k.live)
	k.mu.Unlock()
	p.watchInstance(k, s)
	p.warn("[gateway] %s: instance #%d spawned for work_dir %q (live=%d/%d)", p.name, n, wd, live, k.max)
	return s, nil
}

// releaseInstance 收口一次调用占用的实例（清理唯一入口 ①）：同键已有等待任务 →
// **直接移交同一实例**（零等待）；否则把实例置为空闲并交给后台的 1s 交接护栏
// （awaitHandoff）——**不阻塞调用方返回结果**。
func (p *proxyProvider) releaseInstance(k *keyPool, s *connSlot) {
	if k == nil || s == nil {
		return
	}
	k.mu.Lock()
	s.inFlight.Add(-1)
	if s.destroyed.Load() || s.inFlight.Load() > 0 {
		k.mu.Unlock()
		return
	}
	if s.cancelling.Load() {
		// 取消中（取消阶梯 L0 已置位）→ **不**入 idle / **不**移交：该实例即将被关闭或杀进程，
		// 直接收口（下次调用重新 spawn，绝不把新调用叠上去；D-68）。
		k.mu.Unlock()
		p.destroyInstance(k, s)
		return
	}
	if k.closed {
		k.mu.Unlock()
		p.destroyInstance(k, s)
		return
	}
	if k.handOffLocked(s) {
		k.mu.Unlock()
		return
	}
	k.idle = append(k.idle, s)
	k.broadcastLocked()
	k.mu.Unlock()
	go p.awaitHandoff(k, s)
}

// awaitHandoff 是实例释放后的**交接护栏**（最长 handoffWait）：期间到达的同键任务取走实例
// （acquireInstance 从 idle 取用 → 广播唤醒本协程判定移交成功）；超时 → 销毁进程并移出。
// 只用 channel（keyPool.arrive 广播 / stopCh / 单次定时器），不做 sleep 轮询。
func (p *proxyProvider) awaitHandoff(k *keyPool, s *connSlot) {
	wait := p.handoffWait
	if wait <= 0 {
		wait = defaultHandoffWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		k.mu.Lock()
		if s.destroyed.Load() || !k.inIdleLocked(s) {
			k.mu.Unlock() // 已被同键任务取走（交接成功）或已被销毁
			return
		}
		if k.closed {
			k.mu.Unlock()
			p.destroyInstance(k, s)
			return
		}
		ch := k.arrive
		k.mu.Unlock()
		select {
		case <-ch: // 状态变化 → 重查（新任务取走 / 键关闭）
		case <-timer.C:
			p.destroyInstance(k, s)
			return
		case <-p.stopCh:
			p.destroyInstance(k, s)
			return
		}
	}
}

// destroyInstance 销毁一个实例（移出该键 → 关连接/终止进程），幂等。
func (p *proxyProvider) destroyInstance(k *keyPool, s *connSlot) {
	if k == nil || s == nil {
		return
	}
	if !s.destroyed.CompareAndSwap(false, true) {
		return
	}
	k.mu.Lock()
	delete(k.live, s)
	k.removeIdleLocked(s)
	k.broadcastLocked()
	k.wakeAllLocked() // 容量释放 → 等待者可重试
	live := len(k.live)
	k.mu.Unlock()
	_ = s.Close()
	p.warn("[gateway] %s: instance %s destroyed (work_dir %q, live=%d/%d)", p.name, s.slotID(), k.workdir, live, k.max)
}

// destroyInstanceOf 按实例反查所属键并销毁（连接已坏时的即时收口）。
func (p *proxyProvider) destroyInstanceOf(s *connSlot) {
	if s == nil || s.kpool == nil {
		return
	}
	p.destroyInstance(s.kpool, s)
}

// closeKey 整键清（清理唯一入口 ③）：workdir 关闭 / 宿主退出 / 作废重建。
// 在飞实例先按 cascade-report 收口（slot_killed），再关连接——不「无脑杀」进程树，
// 真打断由取消阶梯 / Job Object 兜底。
func (p *proxyProvider) closeKey(k *keyPool, reason string) {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.closed = true
	slots := make([]*connSlot, 0, len(k.live))
	for s := range k.live {
		slots = append(slots, s)
	}
	k.live = map[*connSlot]bool{}
	k.idle = nil
	k.wakeAllLocked()
	k.waiters = nil
	k.broadcastLocked()
	k.mu.Unlock()
	for _, s := range slots {
		p.cascadeSlot(s, "")
		s.destroyed.Store(true)
		_ = s.Close()
	}
	p.warn("[gateway] %s: pool key %q closed (%s), %d instance(s) removed", p.name, k.workdir, reason, len(slots))
}

// watchInstance 观测实例的下游会话 / 自持子进程（清理唯一入口 ②）：自退（EOF / 非零退出码）
// → **立即移出**该键并记日志（不重试；下一次调用重新 spawn）。
func (p *proxyProvider) watchInstance(k *keyPool, s *connSlot) {
	handle := func(what string, err error) {
		if s.destroyed.Load() || s.closing.Load() || p.closing.Load() || p.closed() {
			return // 主动关闭路径（Close/Stop）/ 重建窗口，静默
		}
		p.warn("[gateway] %s: instance for work_dir %q ended (%s: %v), removed from pool", p.name, k.workdir, what, err)
		p.cascadeSlot(s, "") // 同实例在飞调用收口（slot_killed）
		p.destroyInstance(k, s)
	}
	if sc, ok := s.conn.(*sdkConn); ok {
		if ss := sc.session(); ss != nil {
			go func() { handle("session closed by peer", ss.Wait()) }()
		}
	}
	if s.proc != nil && s.proc.selfHeld && s.proc.done != nil {
		go func() { handle("process exited", <-s.proc.done) }()
	}
}
