// service.go —— 待办业务服务（LLM 工具与插件 UI **共用同一套逻辑**）。
//
// 每次操作 = 读当前 prjusr 快照 → 变更 → 写回整份快照；Service 内的互斥锁把同一插件进程的
// 读改写串行化，避免 UI 多窗口 / LLM 并发写造成「后写覆盖先写」。写入后宿主会广播
// `data-prj-config-refresh`，各插件页据此刷新（多窗口同步）。
package main

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// nowMillis 是毫秒时间戳（测试可经 Service.now 注入）。
func nowMillis() int64 { return time.Now().UnixMilli() }

// Result 是一次操作的统一返回（UI 与工具共用）。
type Result struct {
	OK        bool   `json:"ok"`
	Items     []Item `json:"items"`
	Item      *Item  `json:"item,omitempty"`
	Total     int    `json:"total"`
	Active    int    `json:"active"`
	Done      int    `json:"done"`
	Filter    string `json:"filter,omitempty"`
	Query     string `json:"query,omitempty"`
	Cleared   int    `json:"cleared,omitempty"`
	Deleted   int    `json:"deleted,omitempty"`
	Changed   bool   `json:"changed"`
	Timestamp int64  `json:"timestamp"`
}

// Service 是待办服务（store 抽象便于测试）。
type Service struct {
	store *prjUsrStore
	mu    sync.Mutex
	now   func() int64
}

// NewService 组装服务；now 为空 → 系统时钟。
func NewService(store *prjUsrStore, now func() int64) *Service {
	if now == nil {
		now = nowMillis
	}
	return &Service{store: store, now: now}
}

// resultOf 组装全量返回（按当前快照计数 + 排序）。
func (s *Service) resultOf(items []Item) Result {
	sorted := sortItems(items)
	total, active, done := counts(sorted)
	return Result{OK: true, Items: sorted, Total: total, Active: active, Done: done, Timestamp: s.now()}
}

// List 读取并过滤（filter = all / active / done；query 为不区分大小写的文本搜索）。
func (s *Service) List(ctx context.Context, instanceID, filter, query string) (Result, error) {
	if filter == "" {
		filter = "all"
	}
	if filter != "all" && filter != "active" && filter != "done" {
		return Result{}, fmt.Errorf("invalid_filter: filter 只能是 all / active / done（收到 %q）", filter)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.store.Load(ctx, instanceID)
	if err != nil {
		return Result{}, err
	}
	res := s.resultOf(items)
	res.Items = filterItems(items, filter, query)
	res.Filter = filter
	res.Query = query
	return res, nil
}

// Add 新增一条待办。
func (s *Service) Add(ctx context.Context, instanceID, text string) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.store.Load(ctx, instanceID)
	if err != nil {
		return Result{}, err
	}
	next, item, code := addItem(items, text, s.now())
	if code != "" {
		return Result{}, textError(code)
	}
	if err := s.store.Save(ctx, instanceID, next); err != nil {
		return Result{}, err
	}
	res := s.resultOf(next)
	res.Item = item
	res.Changed = true
	return res, nil
}

// Update 按 id 更新文本与 / 或完成状态（至少提供一项）。
func (s *Service) Update(ctx context.Context, instanceID, id string, text *string, done *bool) (Result, error) {
	if id == "" {
		return Result{}, fmt.Errorf("invalid_args: 缺少待办 id")
	}
	if text == nil && done == nil {
		return Result{}, fmt.Errorf("invalid_args: 至少提供 text 或 done 之一")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.store.Load(ctx, instanceID)
	if err != nil {
		return Result{}, err
	}
	next, item, found, code := updateItem(items, id, text, done, s.now())
	if code != "" {
		return Result{}, textError(code)
	}
	if !found {
		return Result{}, fmt.Errorf("not_found: 待办 %q 不存在", id)
	}
	if err := s.store.Save(ctx, instanceID, next); err != nil {
		return Result{}, err
	}
	res := s.resultOf(next)
	res.Item = item
	res.Changed = true
	return res, nil
}

// Delete 删除一条待办。
func (s *Service) Delete(ctx context.Context, instanceID, id string) (Result, error) {
	if id == "" {
		return Result{}, fmt.Errorf("invalid_args: 缺少待办 id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.store.Load(ctx, instanceID)
	if err != nil {
		return Result{}, err
	}
	next, removed, found := removeItem(items, id)
	if !found {
		return Result{}, fmt.Errorf("not_found: 待办 %q 不存在", id)
	}
	if err := s.store.Save(ctx, instanceID, next); err != nil {
		return Result{}, err
	}
	res := s.resultOf(next)
	res.Item = removed
	res.Deleted = 1
	res.Changed = true
	return res, nil
}

// ClearDone 清除全部已完成条目（UI 动作；没有对应的 LLM 工具）。
func (s *Service) ClearDone(ctx context.Context, instanceID string) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.store.Load(ctx, instanceID)
	if err != nil {
		return Result{}, err
	}
	next, cleared := clearDone(items)
	if cleared > 0 {
		if err := s.store.Save(ctx, instanceID, next); err != nil {
			return Result{}, err
		}
	}
	res := s.resultOf(next)
	res.Cleared = cleared
	res.Changed = cleared > 0
	return res, nil
}

// textError 把纯函数层错误码翻成带机器可读前缀的错误。
func textError(code string) error {
	switch code {
	case "empty":
		return fmt.Errorf("empty: 待办内容不能为空")
	case "too_long":
		return fmt.Errorf("too_long: 待办内容不能超过 %d 个字符", MaxText)
	default:
		return fmt.Errorf("invalid_args: %s", code)
	}
}
