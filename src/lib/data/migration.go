// bbolt -> SQLite 一次性导入（离线工具；不改变默认 bbolt 行为）。
//
// 范围：一个 bbolt 文件 → 一个 SQLite 文件；桶名 = 逻辑表名，值 = JSON Record。
// 索引桶（*_by_*）跳过（SQL 侧由 DDL 建索引），坏行跳过并计入 Skipped。
// 目标已存在时按主键 upsert，可重复执行；批量事务默认 500 行。
package data

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// MigrateOptions 描述一次 bbolt → SQLite 导入。
type MigrateOptions struct {
	SrcDBPath string // 源 bbolt 文件
	DstDBPath string // 目标 SQLite 文件
	Layer     Layer  // 目标 schema/层
	Scope     Scope  // 写入行的 scope（分库 dialog 用 root；合库 dialog 用 dialog:<id>）
	Batch     int    // 批量事务行数（<=0 → 500）
	// Progress 每完成一个批次回调（table=逻辑表，done/total=当前表进度）。
	Progress func(table string, done, total int)
}

// MigrateResult 汇总导入结果。
type MigrateResult struct {
	Rows    int
	Skipped int
	Tables  map[string]int
}

var boltIndexBuckets = func() map[string]bool {
	out := map[string]bool{
		"sessions_by_top": true,
		"turns_by_session": true,
		"messages_by_session": true,
		"messages_by_turn": true,
		"messages_by_client_msg": true,
		"tasktree_by_parent": true,
		"tasktree_by_top": true,
		"tasktree_by_session": true,
		"task_shadow_by_parent": true,
		"task_shadow_by_top": true,
		"task_shadow_by_session": true,
	}
	for _, table := range []string{"sessions", "turns", "messages", "tasktree", "task_shadow"} {
		for _, idx := range IndexesFor(table) {
			out[idx.Bucket] = true
		}
	}
	return out
}()

// MigrateBoltToSQLite 把一个 bbolt 库导入为目标 SQLite 库（幂等 upsert）。
//
// 约束：源文件必须是 bbolt；目标路径不能与源相同。应用应处于停止状态（bbolt 只读打开）。
func MigrateBoltToSQLite(opts MigrateOptions) (MigrateResult, error) {
	res := MigrateResult{Tables: map[string]int{}}
	if opts.SrcDBPath == "" || opts.DstDBPath == "" {
		return res, fmt.Errorf("data: migrate: src/dst required")
	}
	if sameFilePath(opts.SrcDBPath, opts.DstDBPath) {
		return res, fmt.Errorf("data: migrate: src and dst are the same file")
	}
	batchSize := opts.Batch
	if batchSize <= 0 {
		batchSize = 500
	}
	src, err := bolt.Open(opts.SrcDBPath, 0o600, &bolt.Options{ReadOnly: true, Timeout: BoltOpenTimeout})
	if err != nil {
		return res, fmt.Errorf("data: migrate open src %s: %w", opts.SrcDBPath, err)
	}
	defer src.Close()
	sdb, err := openSQL(opts.DstDBPath, opts.Layer)
	if err != nil {
		return res, fmt.Errorf("data: migrate open dst %s: %w", opts.DstDBPath, err)
	}
	defer sdb.close()
	scopeKey := opts.Scope.Key()

	type tableInfo struct {
		name  string
		total int
	}
	var tables []tableInfo
	if err := src.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			n := string(name)
			if boltIndexBuckets[n] {
				return nil
			}
			tables = append(tables, tableInfo{name: n, total: b.Stats().KeyN})
			return nil
		})
	}); err != nil {
		return res, err
	}
	sort.Slice(tables, func(i, j int) bool { return tables[i].name < tables[j].name })

	type row struct {
		key string
		rec Record
	}
	for _, ti := range tables {
		done := 0
		batch := make([]row, 0, batchSize)
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			tx, err := sdb.writer.BeginTx(context.Background(), nil)
			if err != nil {
				return err
			}
			stx := &sqlTx{db: sdb, tx: tx, scopeKey: scopeKey}
			for _, r := range batch {
				if err := stx.put(ti.name, r.key, r.rec); err != nil {
					_ = tx.Rollback()
					return fmt.Errorf("data: migrate %s/%s: %w", ti.name, r.key, err)
				}
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			done += len(batch)
			if opts.Progress != nil {
				opts.Progress(ti.name, done, ti.total)
			}
			batch = batch[:0]
			return nil
		}
		err := src.View(func(tx *bolt.Tx) error {
			b := tx.Bucket([]byte(ti.name))
			if b == nil {
				return nil
			}
			c := b.Cursor()
			for k, v := c.First(); k != nil; k, v = c.Next() {
				if v == nil {
					continue // 嵌套桶
				}
				var rec Record
				if err := json.Unmarshal(v, &rec); err != nil {
					res.Skipped++
					continue
				}
				if rec == nil {
					rec = Record{}
				}
				batch = append(batch, row{key: string(k), rec: rec})
				if len(batch) >= batchSize {
					if err := flush(); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		if err := flush(); err != nil {
			return res, err
		}
		res.Tables[ti.name] = done
		res.Rows += done
	}
	return res, nil
}

func sameFilePath(a, b string) bool {
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}
