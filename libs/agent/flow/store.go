package flow

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrRevisionConflict = errors.New("flow: checkpoint revision conflict")
	ErrLeaseHeld        = errors.New("flow: lease held")
	ErrLeaseLost        = errors.New("flow: lease lost")
)

// Checkpoint 是原子持久化信封：快照 + 事件游标 + revision。
type Checkpoint struct {
	FlowID      string
	Snapshot    Snapshot
	Revision    uint64
	EventCursor uint64
	SavedAt     time.Time
}

// EventRecord 是内核生命周期事件的持久化记录（与 Snapshot 分离，避免
// checkpoint 随历史线性增长）。
type EventRecord struct {
	FlowID string
	Seq    uint64
	At     time.Time
	Event  Event
}

// Store 是 Flow 持久化端口。Save 必须 CAS：expected 为 0 表示创建，
// 否则仅当当前 revision 等于 expected 才成功。
type Store interface {
	LoadCheckpoint(flowID string) (Checkpoint, bool, error)
	SaveCheckpoint(cp Checkpoint, expectedRevision uint64) (Checkpoint, error)
	AppendEvents(flowID string, events []Event, expectedCursor uint64) (uint64, error)
	LoadEvents(flowID string, after uint64, limit int) ([]EventRecord, error)
	SeenCommand(flowID, commandID string) (bool, error)
	MarkCommand(flowID, commandID string) error
	Commit(req CommitRequest) (Checkpoint, error)
}

// CommitRequest 是 checkpoint + 事件游标的原子提交。
type CommitRequest struct {
	Checkpoint       Checkpoint
	Events           []Event
	ExpectedRevision uint64
	ExpectedCursor   uint64
}

// MemoryStore 是 Store 的内存实现，用于测试与单进程驱动。
type MemoryStore struct {
	mu       sync.RWMutex
	cp       map[string]Checkpoint
	events   map[string][]EventRecord
	commands map[string]map[string]bool
}

// NewMemoryStore 创建内存 Store。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		cp:       make(map[string]Checkpoint),
		events:   make(map[string][]EventRecord),
		commands: make(map[string]map[string]bool),
	}
}

func (s *MemoryStore) Commit(req CommitRequest) (Checkpoint, error) {
	cp := req.Checkpoint
	if cp.FlowID == "" {
		return Checkpoint{}, fmt.Errorf("flow: checkpoint missing flow id")
	}
	if cp.Snapshot.FlowID != "" && cp.Snapshot.FlowID != cp.FlowID {
		return Checkpoint{}, fmt.Errorf("flow: checkpoint snapshot flow id %s != %s", cp.Snapshot.FlowID, cp.FlowID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.cp[cp.FlowID]
	if cur.Revision != req.ExpectedRevision {
		return Checkpoint{}, ErrRevisionConflict
	}
	list := s.events[cp.FlowID]
	if uint64(len(list)) != req.ExpectedCursor {
		return Checkpoint{}, ErrRevisionConflict
	}
	cp.Revision = req.ExpectedRevision + 1
	cp.SavedAt = time.Now().UTC()
	for _, ev := range req.Events {
		list = append(list, EventRecord{FlowID: cp.FlowID, Seq: uint64(len(list)) + 1, At: cp.SavedAt, Event: ev})
	}
	cp.EventCursor = uint64(len(list))
	s.cp[cp.FlowID] = cp
	s.events[cp.FlowID] = list
	return cp, nil
}

func (s *MemoryStore) LoadCheckpoint(flowID string) (Checkpoint, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp, ok := s.cp[flowID]
	return cp, ok, nil
}

func (s *MemoryStore) SaveCheckpoint(cp Checkpoint, expectedRevision uint64) (Checkpoint, error) {
	if cp.FlowID == "" {
		return Checkpoint{}, fmt.Errorf("flow: checkpoint missing flow id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.cp[cp.FlowID]
	if cur.Revision != expectedRevision {
		return Checkpoint{}, ErrRevisionConflict
	}
	cp.Revision = expectedRevision + 1
	cp.SavedAt = time.Now().UTC()
	s.cp[cp.FlowID] = cp
	return cp, nil
}

func (s *MemoryStore) AppendEvents(flowID string, events []Event, expectedCursor uint64) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.events[flowID]
	cursor := uint64(len(list))
	if cursor != expectedCursor {
		return cursor, ErrRevisionConflict
	}
	now := time.Now().UTC()
	for _, ev := range events {
		cursor++
		list = append(list, EventRecord{FlowID: flowID, Seq: cursor, At: now, Event: ev})
	}
	s.events[flowID] = list
	return cursor, nil
}

func (s *MemoryStore) LoadEvents(flowID string, after uint64, limit int) ([]EventRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.events[flowID]
	if after >= uint64(len(list)) {
		return nil, nil
	}
	start := int(after)
	end := len(list)
	if limit > 0 && start+limit < end {
		end = start + limit
	}
	out := append([]EventRecord(nil), list[start:end]...)
	return out, nil
}

func (s *MemoryStore) SeenCommand(flowID, commandID string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.commands[flowID][commandID], nil
}

func (s *MemoryStore) MarkCommand(flowID, commandID string) error {
	if commandID == "" {
		return fmt.Errorf("flow: empty command id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.commands[flowID]
	if m == nil {
		m = make(map[string]bool)
		s.commands[flowID] = m
	}
	m[commandID] = true
	return nil
}

// Lease 是单写者租约。epoch 用于 fencing：旧 epoch 的写入必须被 Store 拒绝。
type Lease struct {
	FlowID  string
	Owner   string
	Epoch   uint64
	Expires time.Time
}

// LeaseStore 是单写者租约端口。
type LeaseStore interface {
	Acquire(flowID, owner string, ttl time.Duration) (Lease, error)
	Renew(flowID, owner string, epoch uint64, ttl time.Duration) (Lease, error)
	Release(flowID, owner string, epoch uint64) error
	Current(flowID string) (Lease, bool)
}

// LeaseGuard 可选：在同一临界区内校验 epoch 并执行写入（消除 TOCTOU）。
type LeaseGuard interface {
	WithLease(flowID string, epoch uint64, fn func() error) error
}

// MemoryLeases 是 LeaseStore 的内存实现；Now 可注入用于测试。
type MemoryLeases struct {
	mu    sync.Mutex
	now   func() time.Time
	byID  map[string]Lease
	epoch uint64
}

// NewMemoryLeases 创建内存租约；now 为 nil 时使用 UTC 当前时间。
func NewMemoryLeases(now func() time.Time) *MemoryLeases {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &MemoryLeases{now: now, byID: make(map[string]Lease)}
}

// WithLease 在租约锁内校验 epoch 并执行 fn；fn 内不得回调本 LeaseStore。
func (l *MemoryLeases) WithLease(flowID string, epoch uint64, fn func() error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok := l.byID[flowID]
	if !ok || cur.Epoch != epoch || !l.now().Before(cur.Expires) {
		return ErrLeaseLost
	}
	return fn()
}

func (l *MemoryLeases) Acquire(flowID, owner string, ttl time.Duration) (Lease, error) {
	if flowID == "" || owner == "" {
		return Lease{}, fmt.Errorf("flow: lease requires flow and owner")
	}
	if ttl <= 0 {
		return Lease{}, fmt.Errorf("flow: lease requires positive ttl")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if cur, ok := l.byID[flowID]; ok && now.Before(cur.Expires) {
		return Lease{}, ErrLeaseHeld
	}
	l.epoch++
	lease := Lease{FlowID: flowID, Owner: owner, Epoch: l.epoch, Expires: now.Add(ttl)}
	l.byID[flowID] = lease
	return lease, nil
}

func (l *MemoryLeases) Renew(flowID, owner string, epoch uint64, ttl time.Duration) (Lease, error) {
	if ttl <= 0 {
		return Lease{}, fmt.Errorf("flow: lease requires positive ttl")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok := l.byID[flowID]
	now := l.now()
	if !ok || cur.Owner != owner || cur.Epoch != epoch || !now.Before(cur.Expires) {
		return Lease{}, ErrLeaseLost
	}
	cur.Expires = now.Add(ttl)
	l.byID[flowID] = cur
	return cur, nil
}

func (l *MemoryLeases) Release(flowID, owner string, epoch uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok := l.byID[flowID]
	if !ok || cur.Owner != owner || cur.Epoch != epoch {
		return ErrLeaseLost
	}
	delete(l.byID, flowID)
	return nil
}

func (l *MemoryLeases) Current(flowID string) (Lease, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok := l.byID[flowID]
	if !ok || !l.now().Before(cur.Expires) {
		return Lease{}, false
	}
	return cur, true
}

// FencedStore 给 Store 增加 epoch fencing：写入必须携带当前 lease epoch。
type FencedStore interface {
	Store
	SaveFenced(cp Checkpoint, expectedRevision uint64, epoch uint64) (Checkpoint, error)
	CommitFenced(req CommitRequest, epoch uint64) (Checkpoint, error)
}

// FencedMemoryStore 是带 fencing 的 MemoryStore 包装。
type FencedMemoryStore struct {
	*MemoryStore
	leases LeaseStore
}

// NewFencedMemoryStore 创建带租约 fencing 的 Store。
func NewFencedMemoryStore(leases LeaseStore) *FencedMemoryStore {
	return &FencedMemoryStore{MemoryStore: NewMemoryStore(), leases: leases}
}

// SaveFenced 校验 lease epoch：旧 epoch/无租约拒绝写入。
func (s *FencedMemoryStore) SaveFenced(cp Checkpoint, expectedRevision uint64, epoch uint64) (Checkpoint, error) {
	if g, ok := s.leases.(LeaseGuard); ok {
		var out Checkpoint
		err := g.WithLease(cp.FlowID, epoch, func() error {
			var err error
			out, err = s.SaveCheckpoint(cp, expectedRevision)
			return err
		})
		return out, err
	}
	cur, ok := s.leases.Current(cp.FlowID)
	if !ok || cur.Epoch != epoch {
		return Checkpoint{}, ErrLeaseLost
	}
	return s.SaveCheckpoint(cp, expectedRevision)
}

// CommitFenced 在 lease epoch 仍有效时原子提交 checkpoint + 事件。
func (s *FencedMemoryStore) CommitFenced(req CommitRequest, epoch uint64) (Checkpoint, error) {
	if g, ok := s.leases.(LeaseGuard); ok {
		var out Checkpoint
		err := g.WithLease(req.Checkpoint.FlowID, epoch, func() error {
			var err error
			out, err = s.Commit(req)
			return err
		})
		return out, err
	}
	cur, ok := s.leases.Current(req.Checkpoint.FlowID)
	if !ok || cur.Epoch != epoch {
		return Checkpoint{}, ErrLeaseLost
	}
	return s.Commit(req)
}

// SortEventRecords 便于测试/审计按 Seq 排序。
func SortEventRecords(rs []EventRecord) {
	sort.Slice(rs, func(i, j int) bool { return rs[i].Seq < rs[j].Seq })
}
