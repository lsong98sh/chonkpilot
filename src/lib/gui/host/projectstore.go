// projectstore.go —— 工作区项目清单（usr 库 `projects` 表）的宿主适配器。
//
// 框架/基座只声明端口（`workspace.ProjectStore`）；本文件把 usr 层 `chonkpilot.db` 的
// `projects` 桶接上：
//
//	key = 归一 work_dir（Clean + 小写；Windows 口径）
//	value = {work_dir, data_dir, label, sort, pinned, show_archived}
//
// **每次操作短开**（同 pluginconfigstore）：项目清单读写是低频操作（启动载入 / 拖拽 / 右键），
// 不能常持 usr 库——同用户开第二个实例时 bbolt 排他锁会让其配置读取超时。
package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/chonkpilot/chonkpilot-data"
	"github.com/chonkpilot/chonkpilot-workspace"
)

// projectsTable 是 usr 库内的项目清单桶名（12-数据层：usr 层专用表）。
const projectsTable = "projects"

// hostProjectStore 实现 workspace.ProjectStore（短开 usr 库）。
type hostProjectStore struct{}

func (hostProjectStore) withDB(fn func(db *data.DB) error) error {
	db, release, err := data.OpenSharedLayer(data.UserPath(), data.LayerUsr)
	if err != nil {
		return err
	}
	defer release()
	return fn(db)
}

// projectRowKey 归一主键（与 workspace.normKey 同口径：Clean + 小写）。
// 注意：Windows 上 Clean 会统一分隔符，大小写不敏感。
func projectRowKey(workDir string) string {
	wd := strings.TrimSpace(workDir)
	if wd == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(wd))
}

// List 读整表（顺序无关；Manager 会按 pinned/sort 排序）。
func (s hostProjectStore) List() ([]workspace.ProjectMeta, error) {
	out := make([]workspace.ProjectMeta, 0, 16)
	err := s.withDB(func(db *data.DB) error {
		return db.View(func(tx *data.Tx) error {
			return tx.ForEach(projectsTable, func(key string, rec data.Record) error {
				wd := projStr(rec["work_dir"])
				if wd == "" {
					wd = key
				}
				out = append(out, workspace.ProjectMeta{
					WorkDir:      wd,
					DataDir:      projStr(rec["data_dir"]),
					Label:        projStr(rec["label"]),
					Sort:         projFloat(rec["sort"]),
					Pinned:       projBool(rec["pinned"]),
					ShowArchived: projBool(rec["show_archived"]),
				})
				return nil
			})
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Upsert 写单行。
func (s hostProjectStore) Upsert(meta workspace.ProjectMeta) error {
	return s.UpsertMany([]workspace.ProjectMeta{meta})
}

// UpsertMany 单事务批量写（拖拽排序一次提交整组）。
func (s hostProjectStore) UpsertMany(metas []workspace.ProjectMeta) error {
	if len(metas) == 0 {
		return nil
	}
	return s.withDB(func(db *data.DB) error {
		return db.Update(func(tx *data.Tx) error {
			for _, m := range metas {
				key := projectRowKey(m.WorkDir)
				if key == "" {
					continue
				}
				rec := data.Record{
					"work_dir":      m.WorkDir,
					"data_dir":      m.DataDir,
					"label":         m.Label,
					"sort":          m.Sort,
					"pinned":        m.Pinned,
					"show_archived": m.ShowArchived,
				}
				if err := tx.Put(projectsTable, key, rec); err != nil {
					return fmt.Errorf("projects upsert %s: %w", key, err)
				}
			}
			return nil
		})
	})
}

// Delete 删除项目行（不存在 → 幂等成功）。
func (s hostProjectStore) Delete(workDir string) error {
	key := projectRowKey(workDir)
	if key == "" {
		return nil
	}
	return s.withDB(func(db *data.DB) error {
		return db.Update(func(tx *data.Tx) error {
			if err := tx.Delete(projectsTable, key); err != nil && !errors.Is(err, data.ErrNotFound) {
				return err
			}
			return nil
		})
	})
}

// projStr / projFloat / projBool：JSON 行值容错读取（缺失/类型异常 → 零值）。
func projStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func projFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	default:
		return 0
	}
}

func projBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return strings.EqualFold(b, "true")
	default:
		return false
	}
}
