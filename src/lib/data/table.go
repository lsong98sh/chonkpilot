// 通用 Table DAO（类 Hibernate，对齐 12-数据层）：增删改查 + 通用 Query。
package data

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// Record 是表行（bucket key → JSON value）。
//
// 2026-10-24（Persist Provider）：类型定义上移到 `chonkpilot-session/store`（组件与数据面共用
// 同一契约类型），此处仅为**别名**，主仓调用点零改动。
type Record = store.Record

// ErrLayerUnavailable 目标层未挂载（Resolver 对该层读写失败）。
var ErrLayerUnavailable = errors.New("data: layer unavailable")

// ErrExists / ErrNotFound / KeyField / RFC3339FixedNano 的唯一定义在 store 包
// （组件与数据面必须同一个哨兵 / 常量，errors.Is 才成立）。
var (
	ErrExists   = store.ErrExists
	ErrNotFound = store.ErrNotFound
)

// KeyField 是 Query 返回记录时附加的桶主键字段名（游标续查也依赖它）。
const KeyField = store.KeyField

// RFC3339FixedNano 固定 9 位纳秒 RFC3339 时间格式（数据面统一时间戳口径）。
const RFC3339FixedNano = store.RFC3339FixedNano

// Table 是表（桶）DAO。
type Table struct {
	db   *DB
	name string
}

// Name 返回表名。
func (t *Table) Name() string { return t.name }

// Insert 插入（已存在 → ErrExists）；同事务维护索引。
func (t *Table) Insert(key string, rec Record) error {
	if t.db.sql != nil {
		return t.db.sql.insert(t.name, t.db.scopeKey(), key, rec)
	}
	return t.db.b.Update(func(tx *bolt.Tx) error {
		return writeRow(tx, t.name, key, rec, writeInsert)
	})
}

// Update 覆盖更新（不存在 → ErrNotFound）；同事务迁移索引（删旧键、插新键）。
func (t *Table) Update(key string, rec Record) error {
	if t.db.sql != nil {
		return t.db.sql.update(t.name, t.db.scopeKey(), key, rec)
	}
	return t.db.b.Update(func(tx *bolt.Tx) error {
		return writeRow(tx, t.name, key, rec, writeUpdate)
	})
}

// Upsert 写入（不存在插入；已存在覆盖）；同事务迁移索引（created_at 变更亦正确）。
// updated_at：rec 未携带时隐式写当前时刻（RFC3339FixedNano 纳秒口径，A-16——秒级 RFC3339
// 与 created_at 的纳秒值混排时同秒内字典序 ≠ 时间序）；调用方已设置则保留不覆盖。
// 补充（A-26）：补 updated_at 前先对 rec 做**浅拷贝**，不改调用方传入的 map——否则调用方复用
// 同一 map 连续 Upsert 不同 key 时，第一次写入的 updated_at 会残留其中，第二次起 has=true
// 被误判为「调用方已设置」而冻结时间戳。
func (t *Table) Upsert(key string, rec Record) error {
	if rec == nil {
		rec = Record{}
	}
	if _, has := rec["updated_at"]; !has {
		cp := make(Record, len(rec)+1)
		for k, v := range rec {
			cp[k] = v
		}
		cp["updated_at"] = time.Now().UTC().Format(RFC3339FixedNano)
		rec = cp
	}
	if t.db.sql != nil {
		return t.db.sql.upsert(t.name, t.db.scopeKey(), key, rec)
	}
	return t.db.b.Update(func(tx *bolt.Tx) error {
		return writeRow(tx, t.name, key, rec, writeUpsert)
	})
}

// UpdateIn 在**单次事务内**完成「读-改-写」(RMW)：fn 接收当前行（不存在 → 空记录），
// 返回要落库的记录；fn 返回 nil = 放弃本次写入（不建行、不改行，事务原状提交）——供
// 「行须存在」的调用方在 fn 内跳过（如逻辑删除遇行已消失）。同事务迁移索引键：旧索引键
// 在 fn 调用前固化为 (桶, 键) 对，fn 原地改列（含索引列）也不残留旧键。用于把
// Get→改→Upsert 的跨事务竞态收敛为原子操作（避免并发 lost update，A-09/A-17~A-19）。
//
// 语义：**隐式 upsert**（不存在且 fn 返回非 nil → 以 fn 返回值为新行写入），与 Upsert 的
// 「不存在即插入」一致；updated_at **由 fn 自行设置**（本原语不隐式写入，调用方按需写
// RFC3339FixedNano）。
func (t *Table) UpdateIn(key string, fn func(rec Record) Record) error {
	if t.db.sql != nil {
		return t.db.sql.updateIn(t.name, t.db.scopeKey(), key, fn)
	}
	return t.db.b.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(t.name))
		if err != nil {
			return err
		}
		rec := Record{}
		var oldIdx [][2]string // 旧行索引键 (桶名, 索引键)——fn 可能原地改 rec，须先固化
		if old, ok := decodeRecord(b.Get([]byte(key)), key); ok {
			rec = old
			delete(rec, KeyField) // 主键不落 value
			for _, idx := range IndexesFor(t.name) {
				if ik, ok2 := buildIndexKey(idx, key, old); ok2 {
					oldIdx = append(oldIdx, [2]string{idx.Bucket, ik})
				}
			}
		}
		out := fn(rec)
		if out == nil {
			return nil
		}
		for _, p := range oldIdx {
			if ib := tx.Bucket([]byte(p[0])); ib != nil {
				if err := ib.Delete([]byte(p[1])); err != nil {
					return err
				}
			}
		}
		if err := indexPut(tx, t.name, key, out); err != nil {
			return err
		}
		return putRecord(b, key, out)
	})
}

// Get 按主键读（不存在 → ok=false）。
func (t *Table) Get(key string, out *Record) (bool, error) {
	if t.db.sql != nil {
		return t.db.sql.get(t.name, t.db.scopeKey(), key, out)
	}
	var found bool
	err := t.db.b.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(t.name))
		if b == nil {
			return nil
		}
		v := b.Get([]byte(key))
		if v == nil {
			return nil
		}
		rec := Record{}
		if err := json.Unmarshal(v, &rec); err != nil {
			return err
		}
		if rec == nil {
			rec = Record{} // 记录值为 JSON null 时 Unmarshal 得 nil map，防御 rec[KeyField]=key panic
		}
		rec[KeyField] = key
		*out = rec
		found = true
		return nil
	})
	return found, err
}

// Delete 删除（不存在 → ErrNotFound）；同事务清理索引键。
func (t *Table) Delete(key string) error {
	if t.db.sql != nil {
		return t.db.sql.delete(t.name, t.db.scopeKey(), key)
	}
	return t.db.b.Update(func(tx *bolt.Tx) error {
		return delRow(tx, t.name, key)
	})
}

// ListKeys 返回主键列表。
func (t *Table) ListKeys() ([]string, error) {
	if t.db.sql != nil {
		return t.db.sql.listKeys(t.name, t.db.scopeKey(), "")
	}
	var keys []string
	err := t.db.b.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(t.name))
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, _ []byte) error {
			keys = append(keys, string(k))
			return nil
		})
	})
	return keys, err
}

// ListPrefix 按主键前缀顺序返回主键列表（Seek 起扫，遇非前缀即止）。
// 供「主键本身即复合键」的表（memory_extract / config）做前缀读；仅返回键，值由调用方按需 Get。
// prefix 为空 → 等价 ListKeys（全部主键）。
func (t *Table) ListPrefix(prefix string) ([]string, error) {
	if t.db.sql != nil {
		return t.db.sql.listKeys(t.name, t.db.scopeKey(), prefix)
	}
	var keys []string
	p := []byte(prefix)
	err := t.db.b.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(t.name))
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, _ := c.Seek(p); k != nil && bytes.HasPrefix(k, p); k, _ = c.Next() {
			keys = append(keys, string(k))
		}
		return nil
	})
	return keys, err
}

// ForEach 单事务内按主键字节序遍历全部行（k = 主键，rec = 解码记录带 _key）：fn 返回错误
// 中止遍历并透传。桶不存在 → 不调用 fn；坏行（JSON 解析失败）跳过——与逐键 Get 的容错
// 口径一致。用于把「ListKeys + 逐键 Get」（每键一个独立 View 事务，万级行 = 万次事务且
// 非一致性快照，A-20）收敛为单事务扫描。
func (t *Table) ForEach(fn func(key string, rec Record) error) error {
	if t.db.sql != nil {
		return t.db.sql.forEach(t.name, t.db.scopeKey(), "", fn)
	}
	return t.db.b.View(func(tx *bolt.Tx) error {
		return scanBucket(tx, t.name, "", fn)
	})
}

// ForEachPrefix 单事务内按主键前缀顺序遍历命中行（Seek 起扫，遇非前缀即止；k = 主键，
// rec = 解码记录带 _key）：fn 返回错误中止遍历并透传；桶不存在 → 不调用 fn；坏行跳过。
// 用于把「ListPrefix + 逐键 Get」（每键一个独立 View 事务，A-33）收敛为单事务前缀扫描，
// 既不增加事务数也不劣化扫描量（仅扫本前缀，非全桶）。
func (t *Table) ForEachPrefix(prefix string, fn func(key string, rec Record) error) error {
	if t.db.sql != nil {
		return t.db.sql.forEach(t.name, t.db.scopeKey(), prefix, fn)
	}
	return t.db.b.View(func(tx *bolt.Tx) error {
		return scanBucket(tx, t.name, prefix, fn)
	})
}

// ReplaceAll 整体替换表内容（**单事务**）：先清空全部现有行（同事务清理索引键；坏行仅
// 物理删除），再写入 recs（键 = 主键；同事务建索引）。用于集合表的「清 + 写」原子化（A-22）：
// 中途失败整体回滚不残缺，清与写之间不存在空表窗口（并发读要么见旧集、要么见新集）。
func (t *Table) ReplaceAll(recs map[string]Record) error {
	if t.db.sql != nil {
		return t.db.sql.replaceAll(t.name, t.db.scopeKey(), recs)
	}
	return t.db.b.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(t.name))
		if err != nil {
			return err
		}
		type row struct {
			key string
			rec Record // nil = 坏行（无索引键可清）
		}
		var olds []row
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			old, ok := decodeRecord(v, string(k))
			if !ok {
				olds = append(olds, row{key: string(k)})
				continue
			}
			olds = append(olds, row{key: string(k), rec: old})
		}
		for _, r := range olds {
			if r.rec != nil {
				if err := indexDelete(tx, t.name, r.key, r.rec); err != nil {
					return err
				}
			}
			if err := b.Delete([]byte(r.key)); err != nil {
				return err
			}
		}
		for k, rec := range recs {
			if rec == nil {
				rec = Record{}
			}
			if err := indexPut(tx, t.name, k, rec); err != nil {
				return err
			}
			if err := putRecord(b, k, rec); err != nil {
				return err
			}
		}
		return nil
	})
}

// ─── 写 / 扫 的唯一实现（Table 与 Tx 共用；S-3 · DATA-OPT-1 P3）────────────

// writeMode 是 writeRow 的存在性语义（Insert / Update / Upsert 三档）。
type writeMode int

const (
	writeInsert writeMode = iota // 已存在 → ErrExists
	writeUpdate                  // 不存在 → ErrNotFound
	writeUpsert                  // 不存在即插入，存在即覆盖
)

// writeRow 是**写路径唯一实现**（`Table.Insert/Update/Upsert` 与 `Tx.Insert/Put` 共用）：
// 建桶 → 存在性判定 → 旧索引键清理 → 新索引键写入 → 主行落库。
//
// 口径与拆分前逐字节一致（三种模式的差异只在存在性判定与「是否先清理旧索引」）：
//   - writeInsert：已存在即失败，无旧索引可清；
//   - writeUpdate：不存在即失败，存在才清旧索引；
//   - writeUpsert：存在则清旧索引后覆盖（含索引列变更的键迁移），不存在则插入。
func writeRow(tx *bolt.Tx, table, key string, rec Record, mode writeMode) error {
	b, err := tx.CreateBucketIfNotExists([]byte(table))
	if err != nil {
		return err
	}
	existing := b.Get([]byte(key))
	switch {
	case mode == writeInsert && existing != nil:
		return ErrExists
	case mode == writeUpdate && existing == nil:
		return ErrNotFound
	}
	if rec == nil {
		rec = Record{}
	}
	if existing != nil {
		if old, ok := decodeRecord(existing, key); ok {
			if err := indexDelete(tx, table, key, old); err != nil {
				return err
			}
		}
	}
	if err := indexPut(tx, table, key, rec); err != nil {
		return err
	}
	return putRecord(b, key, rec)
}

// delRow 是**删行唯一实现**（`Table.Delete` 与 `Tx.Delete` 共用）：行不存在 → ErrNotFound；
// 存在则先清索引键再删主行。
func delRow(tx *bolt.Tx, table, key string) error {
	b := tx.Bucket([]byte(table))
	raw := []byte(nil)
	if b != nil {
		raw = b.Get([]byte(key))
	}
	if raw == nil {
		return ErrNotFound
	}
	if old, ok := decodeRecord(raw, key); ok {
		if err := indexDelete(tx, table, key, old); err != nil {
			return err
		}
	}
	return b.Delete([]byte(key))
}

// scanBucket 是**扫桶唯一实现**（`Table.ForEach/ForEachPrefix` 与 `Tx.ForEach/ForEachPrefix` 共用）：
// 键序扫描 `table`，`prefix` 为空 = 全表，非空 = 只扫该前缀区段（Seek 起扫，遇非前缀即止）。
// 桶不存在 → 不调用 fn；嵌套桶 / 坏行（JSON 解析失败）跳过；fn 返回错误即中止并透传。
func scanBucket(tx *bolt.Tx, table, prefix string, fn func(key string, rec Record) error) error {
	b := tx.Bucket([]byte(table))
	if b == nil {
		return nil
	}
	c := b.Cursor()
	p := []byte(prefix)
	var k, v []byte
	if len(p) == 0 {
		k, v = c.First()
	} else {
		k, v = c.Seek(p)
	}
	for ; k != nil; k, v = c.Next() {
		if len(p) > 0 && !bytes.HasPrefix(k, p) {
			break
		}
		if v == nil {
			continue // 嵌套桶（非行）
		}
		rec, ok := decodeRecord(v, string(k))
		if !ok {
			continue
		}
		if err := fn(string(k), rec); err != nil {
			return err
		}
	}
	return nil
}

// putRecord 序列化并写入桶。
//
// **不改调用方入参（A-27）**：`_key` 剔除在**浅拷贝**上进行 —— 若直接 `delete(rec, KeyField)`
// 会原地修改调用方传入的 map（Insert/Update/Upsert 均直传入参），调用方在并发下复用同一 map
// 即构成数据竞争。仅在确有 `_key` 时拷贝（常见路径零额外开销）。
func putRecord(b *bolt.Bucket, key string, rec Record) error {
	if rec == nil {
		rec = Record{}
	} else if _, has := rec[KeyField]; has {
		cp := make(Record, len(rec))
		for k, v := range rec {
			cp[k] = v
		}
		rec = cp
	}
	delete(rec, KeyField) // 主键不落 value
	v, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return b.Put([]byte(key), v)
}
