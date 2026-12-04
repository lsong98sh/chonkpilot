package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrStoreRequired  = errors.New("agent: storage=external requires Config.Store")
	ErrChatNotFound   = errors.New("agent: chat not found")
	ErrEphemeralGone  = errors.New("agent: ephemeral chat gone")
	ErrAgentClosed    = errors.New("agent: closed")
	ErrNoParticipants = errors.New("agent: chat requires at least one target")
)

// Agent 是进程级运行时：持有 Store、Runner、Chat 注册表与事件分发。
type Agent struct {
	cfg    Config
	sink   EventSink
	async  *asyncSink
	logger *slog.Logger

	disk Store
	mem  *MemoryStore

	mu     sync.RWMutex
	chats  map[string]*Chat
	meta   map[string]chatMeta
	closed bool

	seq atomic.Uint64
	// stats 是 loop 运行期指标（见 metrics.go）。
	stats metricCounters
}

type chatMeta struct {
	scope   Scope
	storage StorageMode
	opts    ChatOptions
	targets []Target
}

// Init 构造 Agent。Store 为 nil 时仍可使用 Storage: Memory 的 Chat；
// Storage: External 的 Chat 会返回 ErrStoreRequired。
func Init(cfg Config, sink EventSink) (*Agent, error) {
	if cfg.MailboxSize <= 0 {
		cfg.MailboxSize = 256
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	a := &Agent{
		cfg:    cfg,
		logger: cfg.Logger,
		disk:   cfg.Store,
		mem:    NewMemoryStore(),
		chats:  make(map[string]*Chat),
		meta:   make(map[string]chatMeta),
	}
	if sink != nil {
		a.async = newAsyncSink(sink)
		a.sink = a.async.emit
	}
	return a, nil
}

// FlushEvents 等待已入队的外部事件回调执行完毕（测试/停机/追赶观测用）。
func (a *Agent) FlushEvents(ctx context.Context) error {
	if a.async == nil {
		return nil
	}
	return a.async.Flush(ctx)
}

// CreateChat 创建一个 Chat 并启动它的 mailbox loop。
func (a *Agent) CreateChat(targets []Target, opts ChatOptions) (*Chat, error) {
	if len(targets) == 0 {
		return nil, ErrNoParticipants
	}
	if opts.Storage == "" {
		opts.Storage = StorageExternal
	}
	if opts.Storage != StorageExternal && opts.Storage != StorageMemory {
		return nil, fmt.Errorf("agent: unknown storage %q", opts.Storage)
	}
	if opts.Storage == StorageExternal && a.disk == nil {
		return nil, ErrStoreRequired
	}

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, ErrAgentClosed
	}
	id := a.newChatIDLocked()
	store := a.disk
	if opts.Storage == StorageMemory {
		store = a.mem
	}
	c := newChat(a, id, opts.Scope, opts.Storage, opts, store, targets)
	a.chats[id] = c
	a.meta[id] = chatMeta{scope: opts.Scope, storage: opts.Storage, opts: opts, targets: append([]Target(nil), targets...)}
	a.mu.Unlock()

	if err := c.start(context.Background(), nil); err != nil {
		a.mu.Lock()
		delete(a.chats, id)
		delete(a.meta, id)
		a.mu.Unlock()
		return nil, err
	}
	return c, nil
}

func (a *Agent) newChatIDLocked() string {
	n := a.seq.Add(1)
	return fmt.Sprintf("chat_%d_%d", a.cfg.Now().UnixNano(), n)
}

// ResumeChat 恢复一个已持久化的 Chat。Memory 模式只能在同一进程内恢复。
func (a *Agent) ResumeChat(ctx context.Context, id string, opts ...ResumeOption) (*Chat, error) {
	var o resumeOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	a.mu.RLock()
	c, hasChat := a.chats[id]
	meta, hasMeta := a.meta[id]
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return nil, ErrAgentClosed
	}
	if hasChat && !c.closedFlag.Load() {
		return c, nil
	}
	if hasChat {
		// 已删除/关闭的 Chat 不能直接返回 handle；Memory 会话无法重建。
		a.mu.Lock()
		delete(a.chats, id)
		delete(a.meta, id)
		a.mu.Unlock()
		if hasMeta && meta.storage == StorageMemory {
			return nil, ErrEphemeralGone
		}
	}
	if !hasMeta {
		if o.Scope == (Scope{}) {
			return nil, ErrChatNotFound
		}
		meta = chatMeta{scope: o.Scope, storage: StorageExternal, opts: ChatOptions{Scope: o.Scope, Storage: StorageExternal}}
	}
	if meta.storage == StorageMemory {
		return nil, ErrEphemeralGone
	}
	if a.disk == nil {
		return nil, ErrStoreRequired
	}
	scope := meta.scope
	if o.Scope != (Scope{}) {
		scope = o.Scope
	}
	loaded, err := a.disk.LoadChat(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if loaded.Snapshot == nil {
		return nil, fmt.Errorf("agent: chat %s has no snapshot", id)
	}
	c = newChat(a, id, scope, meta.storage, meta.opts, a.disk, meta.targets)
	if err := c.start(ctx, &loaded); err != nil {
		return nil, err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		c.stopLoop()
		return nil, ErrAgentClosed
	}
	a.chats[id] = c
	// 恢复的 chat 也要登记 meta（scope/storage/targets）：ForkChat 依赖它，
	// 否则同进程 Resume 后再 Fork 会误报 ErrChatNotFound。
	a.meta[id] = meta
	a.mu.Unlock()
	return c, nil
}

// ForkChat 从既有 Chat 的 turn/message 边界复制出一个新 Chat。
func (a *Agent) ForkChat(ctx context.Context, id string, at ForkPoint, opts ...ForkOption) (*Chat, error) {
	a.mu.RLock()
	src, ok := a.chats[id]
	meta, hasMeta := a.meta[id]
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return nil, ErrAgentClosed
	}
	if !ok || !hasMeta {
		return nil, ErrChatNotFound
	}
	var o forkOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	snap := src.Snapshot()
	newID := fmt.Sprintf("fork_%s_%d", id, a.seq.Add(1))
	scope := meta.scope
	if o.Scope != (Scope{}) {
		scope = o.Scope
	}
	store := a.disk
	if meta.storage == StorageMemory {
		store = a.mem
	}
	c := newChat(a, newID, scope, meta.storage, meta.opts, store, meta.targets)
	c.restoreFromSnapshot(&snap, at, o.PendingInbox)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, ErrAgentClosed
	}
	a.chats[newID] = c
	a.meta[newID] = chatMeta{scope: scope, storage: meta.storage, opts: meta.opts, targets: append([]Target(nil), meta.targets...)}
	a.mu.Unlock()

	if err := c.start(ctx, nil); err != nil {
		a.mu.Lock()
		delete(a.chats, newID)
		delete(a.meta, newID)
		a.mu.Unlock()
		return nil, err
	}
	return c, nil
}

// Shutdown 停止接受新命令，并关闭所有 Chat loop。
func (a *Agent) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	chats := make([]*Chat, 0, len(a.chats))
	for _, c := range a.chats {
		chats = append(chats, c)
	}
	a.mu.Unlock()

	for _, c := range chats {
		c.stopLoop()
	}
	for _, c := range chats {
		select {
		case <-c.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if a.async != nil {
		return a.async.Close(ctx)
	}
	return nil
}

// Get 返回已创建/恢复的 Chat（不触发加载）。
func (a *Agent) Get(id string) (*Chat, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	c, ok := a.chats[id]
	return c, ok
}
