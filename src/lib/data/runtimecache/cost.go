// 计费明细落库实现（llm/server `CostStore` 的持久后端）。
//
// 写入口径（企业级）：
//   - Append 只入内存缓冲（不碰库、不阻塞轮次主路径）；满 BatchSize / 定时 / Close 时
//     **单事务**批量写入 —— 严禁逐条开事务。
//   - 保留策略双上限：TTL 天数（按升序键早停清理）+ 行数上限（删最旧溢出），单次 flush
//     清理量有预算（剩余留到下一次），避免长持写锁。
//   - 写失败：缓冲保留（下次 flush 重试），只留痕，不阻断轮次。
package runtimecache

import (
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/chonkpilot/chonkpilot-data"
)

// CostRecord 是一条 step 计费明细（与 llm/server.CostRecord 同构；此处是**持久层 DTO**，
// 不让 data 依赖 server 包）。
type CostRecord struct {
	ID         string
	InstanceID string
	WorkDir    string
	Session    string
	Turn       string
	Step       int

	Provider string
	Model    string

	InputTokens  int
	OutputTokens int
	TotalTokens  int
	CachedTokens int

	Amount       int64
	Currency     string
	Scale        int
	PriceVersion string
	Unknown      bool
	At           time.Time
}

// CostOptions 是 CostStore 的可选项。
type CostOptions struct {
	// MaxRecords 是保留行数上限（<=0 → 100000）。
	MaxRecords int
	// RetentionDays 是保留天数（<=0 → 90；0 与负值都回落缺省）。
	RetentionDays int
	// BatchSize 是满批阈值（<=0 → 64）。
	BatchSize int
	// FlushInterval 是定时 flush 间隔（<=0 → 2s；<0 表示不启动定时器，只靠满批/Close）。
	FlushInterval time.Duration
	// Logf 是诊断 sink（nil = 静默）。
	Logf Logf
}

const costPruneBudgetPerFlush = 1024

// CostStore 是批量落库的计费 store（实现 llm/server.CostStore：Append + Flush/Close）。
type CostStore struct {
	path          string
	logf          Logf
	maxRecords    int
	retentionDays int
	batchSize     int
	flushInterval time.Duration

	mu     sync.Mutex
	buf    []CostRecord
	closed bool
	seq    uint64

	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
	flush sync.Mutex // 串行化库写（定时器与显式 Flush 并发时）
}

// NewCostStore 创建计费落库 store（path = usr 层 chonkpilot.db 路径）。
// FlushInterval > 0 时启动后台定时 flush（Close 时收口）。
func NewCostStore(path string, opts CostOptions) *CostStore {
	maxRec := opts.MaxRecords
	if maxRec <= 0 {
		maxRec = 100000
	}
	days := opts.RetentionDays
	if days <= 0 {
		days = 90
	}
	batch := opts.BatchSize
	if batch <= 0 {
		batch = 64
	}
	interval := opts.FlushInterval
	if interval == 0 {
		interval = 2 * time.Second
	}
	s := &CostStore{
		path:          path,
		logf:          opts.Logf,
		maxRecords:    maxRec,
		retentionDays: days,
		batchSize:     batch,
		flushInterval: interval,
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}
	if interval > 0 {
		go s.loop()
	} else {
		close(s.done)
	}
	return s
}

// Append 记录一条（内存缓冲；满批同步 flush，避免长缓冲丢数）。
func (s *CostStore) Append(rec CostRecord) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if rec.ID == "" {
		s.seq++
		rec.ID = strconv.FormatUint(s.seq, 36) + "-" + strconv.FormatInt(rec.At.UnixNano(), 36)
	}
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	s.buf = append(s.buf, rec)
	full := len(s.buf) >= s.batchSize
	s.mu.Unlock()
	if full {
		if err := s.Flush(); err != nil {
			logfOr(s.logf, "[runtimecache] 计费批量写入失败（缓冲保留）: %v", err)
		}
	}
}

// Flush 把缓冲写入库（单事务）。无数据 → 直接返回。
func (s *CostStore) Flush() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.flush.Lock()
	defer s.flush.Unlock()

	s.mu.Lock()
	if len(s.buf) == 0 {
		s.mu.Unlock()
		return nil
	}
	items := s.buf
	s.buf = nil
	s.mu.Unlock()

	db, release, err := data.OpenSharedLayer(s.path, data.LayerUsr)
	if err != nil {
		s.requeue(items)
		return err
	}
	defer release()
	err = db.Update(func(tx *data.Tx) error {
		for _, rec := range items {
			if err := tx.Put(CostTable, costKey(rec.At, rec.ID), costRecordRow(rec)); err != nil {
				return err
			}
		}
		if err := counterAdd(tx, "cost", len(items)); err != nil {
			return err
		}
		return s.pruneLocked(tx)
	})
	if err != nil {
		s.requeue(items)
		return err
	}
	return nil
}

// requeue 把未落库的记录放回缓冲头部（下次重试；超出 2×batchSize 的旧记录丢弃，避免无界）。
func (s *CostStore) requeue(items []CostRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	merged := append(append([]CostRecord{}, items...), s.buf...)
	limit := s.batchSize * 2
	if len(merged) > limit {
		merged = merged[len(merged)-limit:]
	}
	s.buf = merged
}

// Close 停止定时器并做最后一次 flush（幂等）。
func (s *CostStore) Close() error {
	if s == nil {
		return nil
	}
	s.once.Do(func() {
		close(s.stop)
		<-s.done
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
	})
	return s.Flush()
}

// Count 返回持久行数（诊断/测试）。
func (s *CostStore) Count() int {
	if s == nil || s.path == "" {
		return 0
	}
	n := 0
	db, release, err := data.OpenSharedLayer(s.path, data.LayerUsr)
	if err != nil {
		return 0
	}
	defer release()
	_ = db.View(func(tx *data.Tx) error {
		var err error
		n, err = counterGet(tx, "cost")
		return err
	})
	return n
}

// loop 是定时 flush（间隔 = FlushInterval）。
func (s *CostStore) loop() {
	defer close(s.done)
	t := time.NewTicker(s.flushInterval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			if err := s.Flush(); err != nil {
				logfOr(s.logf, "[runtimecache] 计费定时写入失败（缓冲保留）: %v", err)
			}
		}
	}
}

// pruneLocked 清理：TTL（升序早停）+ 超行数（删最旧），单次上限 costPruneBudgetPerFlush。
func (s *CostStore) pruneLocked(tx *data.Tx) error {
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(s.retentionDays) * 24 * time.Hour)
	budget := costPruneBudgetPerFlush

	// ① TTL：键升序 → 从最旧开始，遇到 >= cutoff 即停。
	var expired []string
	err := tx.ForEachPrefix(CostTable, "", func(k string, _ data.Record) error {
		at, ok := parseCostKey(k)
		if !ok || !at.Before(cutoff) {
			return errStopScan
		}
		expired = append(expired, k)
		if len(expired) >= budget {
			return errStopScan
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopScan) {
		return err
	}
	for _, k := range expired {
		if err := tx.Delete(CostTable, k); err != nil && !errors.Is(err, data.ErrNotFound) {
			return err
		}
	}
	if len(expired) > 0 {
		if err := counterAdd(tx, "cost", -len(expired)); err != nil {
			return err
		}
		budget -= len(expired)
	}
	if budget <= 0 {
		return nil
	}

	// ② 行数上限：删最旧溢出（键升序 → 先删最旧）。
	count, err := counterGet(tx, "cost")
	if err != nil || count <= s.maxRecords {
		return err
	}
	overflow := count - s.maxRecords
	if overflow > budget {
		overflow = budget
	}
	var oldest []string
	err = tx.ForEachPrefix(CostTable, "", func(k string, _ data.Record) error {
		oldest = append(oldest, k)
		if len(oldest) >= overflow {
			return errStopScan
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopScan) {
		return err
	}
	for _, k := range oldest {
		if err := tx.Delete(CostTable, k); err != nil && !errors.Is(err, data.ErrNotFound) {
			return err
		}
	}
	return counterAdd(tx, "cost", -len(oldest))
}

// parseCostKey 从行键解析记账时刻（非法 → zero,false）。
func parseCostKey(k string) (time.Time, bool) {
	if len(k) < 21 || k[20] != 0x1f {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(k[:20], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, n), true
}

// costRecordRow 序列化（数字一律十进制字符串：int64 金额不经 JSON float64）。
func costRecordRow(rec CostRecord) data.Record {
	return data.Record{
		"id":            rec.ID,
		"instance_id":   rec.InstanceID,
		"work_dir":      rec.WorkDir,
		"session":       rec.Session,
		"turn":          rec.Turn,
		"step":          strconv.Itoa(rec.Step),
		"provider":      rec.Provider,
		"model":         rec.Model,
		"input_tokens":  strconv.Itoa(rec.InputTokens),
		"output_tokens": strconv.Itoa(rec.OutputTokens),
		"total_tokens":  strconv.Itoa(rec.TotalTokens),
		"cached_tokens": strconv.Itoa(rec.CachedTokens),
		"amount":        strconv.FormatInt(rec.Amount, 10),
		"currency":      rec.Currency,
		"scale":         strconv.Itoa(rec.Scale),
		"price_version": rec.PriceVersion,
		"unknown":       strconv.FormatBool(rec.Unknown),
		"at":            rec.At.UTC().Format(time.RFC3339Nano),
	}
}

// RecordFromRow 反序列化（导出给统计/审计方与测试）。
func RecordFromRow(rec data.Record) CostRecord {
	out := CostRecord{
		ID:           recStr(rec, "id"),
		InstanceID:   recStr(rec, "instance_id"),
		WorkDir:      recStr(rec, "work_dir"),
		Session:      recStr(rec, "session"),
		Turn:         recStr(rec, "turn"),
		Step:         recInt(rec, "step"),
		Provider:     recStr(rec, "provider"),
		Model:        recStr(rec, "model"),
		InputTokens:  recInt(rec, "input_tokens"),
		OutputTokens: recInt(rec, "output_tokens"),
		TotalTokens:  recInt(rec, "total_tokens"),
		CachedTokens: recInt(rec, "cached_tokens"),
		Amount:       recInt64(rec, "amount"),
		Currency:     recStr(rec, "currency"),
		Scale:        recInt(rec, "scale"),
		PriceVersion: recStr(rec, "price_version"),
		Unknown:      recBool(rec, "unknown"),
	}
	if at, err := time.Parse(time.RFC3339Nano, recStr(rec, "at")); err == nil {
		out.At = at
	}
	return out
}