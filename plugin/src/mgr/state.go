// state.go —— 插件启停状态（plugin_state）的收敛 / 持久化。
//
// 权威面（2026-11-18 简化模型）：
//
//	目录（plugin.ini） = 启动描述（cmd/args/path）
//	plugin_state 表    = 是否启用（enabled）+ 上次 hello 的展示缓存（name/icon/version/last_seen_at）
//
// 是否 spawn **只看**该表的 enabled；不再读写 `plugin.json.enabled` / `enabled.json`
// （旧文件在 Start 时直接删除）。底层复用宿主注入的 `ConfigStore` 端口；未注入时退化为
// 进程内内存表（仅测试 / 无数据面）。
package mgr

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// pluginStateTable 是启停状态表（宿主 usr 层 `chonkpilot.db`）。
const pluginStateTable = "plugin_state"

// pluginStateStore 是 `plugin_state` 表的读写端口（底层 = ConfigStore；未注入 = 内存）。
type pluginStateStore interface {
	List() (map[string]map[string]any, error)
	Get(id string) (map[string]any, bool, error)
	Upsert(id string, values map[string]any) error
	Delete(id string) error
}

// configStateStore 把 ConfigStore 端口适配为 plugin_state 表。
type configStateStore struct{ store ConfigStore }

func (s configStateStore) List() (map[string]map[string]any, error) {
	if s.store == nil {
		return map[string]map[string]any{}, nil
	}
	rows, err := s.store.List(pluginStateTable)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]any, len(rows))
	for id, row := range rows {
		out[id] = sanitizeRow(row)
	}
	return out, nil
}

func (s configStateStore) Get(id string) (map[string]any, bool, error) {
	if s.store == nil {
		return nil, false, nil
	}
	row, ok, err := s.store.Get(pluginStateTable, id)
	if err != nil || !ok {
		return nil, ok, err
	}
	return sanitizeRow(row), true, nil
}

func (s configStateStore) Upsert(id string, values map[string]any) error {
	if s.store == nil {
		return nil
	}
	return s.store.Upsert(pluginStateTable, id, sanitizeRow(values))
}

func (s configStateStore) Delete(id string) error {
	if s.store == nil {
		return nil
	}
	return s.store.Delete(pluginStateTable, id)
}

// memStateStore 是 ConfigStore 未注入时的进程内 fallback（仅测试 / 无数据面）。
type memStateStore struct {
	mu   sync.Mutex
	rows map[string]map[string]any
}

func newMemStateStore() *memStateStore {
	return &memStateStore{rows: map[string]map[string]any{}}
}

func (s *memStateStore) List() (map[string]map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]map[string]any, len(s.rows))
	for id, row := range s.rows {
		out[id] = sanitizeRow(row)
	}
	return out, nil
}

func (s *memStateStore) Get(id string) (map[string]any, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil, false, nil
	}
	return sanitizeRow(row), true, nil
}

func (s *memStateStore) Upsert(id string, values map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[id] = sanitizeRow(values)
	return nil
}

func (s *memStateStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}

// stateStore 返回状态端口（零值 Manager 也能安全使用：懒建内存表）。
func (m *Manager) stateStore() pluginStateStore {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if m.state == nil {
		m.state = newMemStateStore()
	}
	return m.state
}

func (m *Manager) setStateStore(s pluginStateStore) {
	m.stateMu.Lock()
	m.state = s
	m.stateMu.Unlock()
}

// removeLegacyEnabled 删除旧 `<DataDir>/plugins/enabled.json`：
// 新模型不再迁移/读取该文件，启停状态只看 plugin_state。
func (m *Manager) removeLegacyEnabled() {
	if strings.TrimSpace(m.opts.DataDir) == "" {
		return
	}
	legacy := filepath.Join(m.opts.DataDir, "plugins", "enabled.json")
	if err := os.Remove(legacy); err != nil {
		if !os.IsNotExist(err) {
			m.logf("plugin_state: 删除旧 enabled.json 失败: %v", err)
		}
		return
	}
	m.logf("plugin_state: 已删除旧 enabled.json（启停状态改由 plugin_state 承载）")
}

// reconcilePluginState 把扫描结果与 plugin_state 做差量收敛：
//
//   - 无记录 → 新增（enabled=true，写 path/cmd/args）；
//   - 有记录且 cmd/args 不同 → 更新 cmd/args/path（保留 enabled 与 hello 缓存）；
//   - 有记录且一致 → 不写；
//   - 表里有、扫描不到 → 删除记录。
//
// 同时把记录里的 enabled 与 name/icon 缓存写回扫描出的 Plugin 运行态骨架
// （pre-hello 展示只靠 id + 缓存）。
func (m *Manager) reconcilePluginState(found map[string]*Plugin) error {
	store := m.stateStore()
	rows, err := store.List()
	if err != nil {
		return fmt.Errorf("plugin_state 读取: %w", err)
	}
	for id, p := range found {
		if p == nil || p.Meta == nil {
			continue
		}
		cmd, args := p.Meta.command()
		encArgs := encodeStateArgs(args)
		row, ok := rows[id]
		if !ok {
			if err := store.Upsert(id, map[string]any{
				"enabled": true,
				"path":    p.Root,
				"cmd":     cmd,
				"args":    encArgs,
			}); err != nil {
				return fmt.Errorf("plugin_state 新增 %s: %w", id, err)
			}
			p.mu.Lock()
			p.enabled = true
			p.mu.Unlock()
			continue
		}
		enabled := stateBool(row["enabled"], true)
		p.mu.Lock()
		p.enabled = enabled
		applyCachedIdentity(p, row)
		p.mu.Unlock()
		if stateString(row["cmd"]) == cmd && stateArgsValue(row["args"]) == encArgs {
			continue // 未变化：不写
		}
		merged := sanitizeRow(row)
		merged["path"] = p.Root
		merged["cmd"] = cmd
		merged["args"] = encArgs
		if err := store.Upsert(id, merged); err != nil {
			return fmt.Errorf("plugin_state 更新 %s: %w", id, err)
		}
	}
	for id := range rows {
		if _, ok := found[id]; ok {
			continue
		}
		if err := store.Delete(id); err != nil {
			return fmt.Errorf("plugin_state 删除 %s: %w", id, err)
		}
	}
	return nil
}

// patchPluginState 合并一条状态记录（保留未提及字段），用于 setEnabled / hello 缓存。
func (m *Manager) patchPluginState(id string, values map[string]any) error {
	store := m.stateStore()
	rec := map[string]any{}
	if row, ok, err := store.Get(id); err != nil {
		return err
	} else if ok {
		rec = sanitizeRow(row)
	}
	for k, v := range values {
		rec[k] = v
	}
	return store.Upsert(id, rec)
}

// recordHelloState 在 hello 成功后 upsert 展示缓存与 last_seen_at。
func (m *Manager) recordHelloState(id string, mf *Manifest) {
	if mf == nil {
		return
	}
	values := map[string]any{"last_seen_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if name := strings.TrimSpace(mf.Name); name != "" {
		values["name"] = name
	}
	if icon := strings.TrimSpace(mf.Icon); icon != "" {
		values["icon"] = icon
	}
	if version := strings.TrimSpace(mf.Version); version != "" {
		values["version"] = version
	}
	if err := m.patchPluginState(id, values); err != nil {
		m.logf("plugin_state: 记录 hello 失败 id=%s: %v", id, err)
	}
}

// applyCachedIdentity 用上次 hello 的缓存补齐 pre-hello manifest 骨架（只填空字段）。
func applyCachedIdentity(p *Plugin, row map[string]any) {
	if p == nil || p.Manifest == nil {
		return
	}
	if p.Manifest.Name == "" {
		p.Manifest.Name = stateString(row["name"])
	}
	if p.Manifest.Icon == "" {
		p.Manifest.Icon = stateString(row["icon"])
	}
}

// sanitizeRow 剔除存储层保留列（主键 / 更新时间），并复制为可写 map。
func sanitizeRow(row map[string]any) map[string]any {
	out := make(map[string]any, len(row))
	for k, v := range row {
		switch k {
		case storeKeyField, "updated_at":
			continue
		}
		out[k] = v
	}
	return out
}

// encodeStateArgs 把 args 序列化为 plugin_state 的 `args` 列（空 = "[]"）。
func encodeStateArgs(args []string) string {
	if len(args) == 0 {
		return "[]"
	}
	b, err := json.Marshal(args)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// stateArgsValue 把存储侧 args 归一为 JSON 字符串（兼容历史 string / JSON 数组）。
func stateArgsValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "[]"
	case string:
		if strings.TrimSpace(x) == "" {
			return "[]"
		}
		return x
	case []string:
		return encodeStateArgs(x)
	case []any:
		b, err := json.Marshal(x)
		if err != nil {
			return "[]"
		}
		return string(b)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return "[]"
		}
		return string(b)
	}
}

func stateString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func stateBool(v any, def bool) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	case float64:
		return x != 0
	case int:
		return x != 0
	case nil:
		return def
	default:
		return def
	}
}
