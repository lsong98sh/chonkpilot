// SQL backend（SQLite first, database/sql + modernc.org/sqlite）。
//
// 与 bbolt backend 的分工：
//   - bbolt：默认；行为逐字节保持不变（本文件不改既有 bbolt 路径）。
//   - SQLite：可选（CHONKPILOT_DATA_DRIVER=sqlite）；每行 = scope_key + id + 声明列 + doc(JSON)。
//
// 多读策略：writer 池 MaxOpenConns(1)（SQLite 单写者；_txlock=immediate 避免锁升级），
// reader 池 MaxOpenConns(8)（WAL 下读不阻塞写）。不要用单连接池把读也串行化。
package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

// sqlDriverEnabled 报告是否启用 SQL backend（默认 bbolt，保证既有测试/链路零变化）。
func sqlDriverEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("CHONKPILOT_DATA_DRIVER")), "sqlite")
}

// sqlMode 返回 SQL 物理布局：sharded（默认，保持一树一库路径）或 merged（同库 + scope_key）。
func sqlMode() string {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("CHONKPILOT_DATA_MODE")), "merged") {
		return "merged"
	}
	return "sharded"
}

// IsSQLMerged 报告当前是否 SQL 合库模式（供 data 内外的布局分派使用）。
func IsSQLMerged() bool { return sqlDriverEnabled() && sqlMode() == "merged" }

// sqlDB 是一个物理 SQLite 库（writer/reader 双池共享同一文件）。
type sqlDB struct {
	path   string
	writer *sql.DB
	reader *sql.DB
}

func openSQL(path string, layer Layer) (*sqlDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	slash := filepath.ToSlash(path)
	base := "file:" + slash + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	writer, err := sql.Open("sqlite", base+"&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	reader, err := sql.Open("sqlite", base)
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	reader.SetMaxOpenConns(8)
	reader.SetMaxIdleConns(8)
	s := &sqlDB{path: path, writer: writer, reader: reader}
	if err := writer.Ping(); err != nil {
		_ = s.close()
		return nil, err
	}
	if err := ensureSQLSchema(writer); err != nil {
		_ = s.close()
		return nil, err
	}
	if err := reader.Ping(); err != nil {
		_ = s.close()
		return nil, err
	}
	return s, nil
}

func (s *sqlDB) close() error {
	var first error
	if s.writer != nil {
		if err := s.writer.Close(); err != nil && first == nil {
			first = err
		}
	}
	if s.reader != nil {
		if err := s.reader.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *sqlDB) hasTable(name string) bool {
	if sqlKnownTables[name] {
		return true
	}
	var one int
	err := s.reader.QueryRow(`SELECT 1 FROM "plugin_kv" WHERE table_name = ? LIMIT 1`, name).Scan(&one)
	return err == nil
}

func (s *sqlDB) backupToFile(dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("data: backup target exists: %s", dst)
	} else if !os.IsNotExist(err) {
		return err
	}
	if _, err := s.writer.Exec(`VACUUM INTO ?`, filepath.ToSlash(dst)); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

// sqlTableRef 把逻辑表名映射为物理表；未注册表名统一落 plugin_kv。
func sqlTableRef(table string) (physical string, plugin bool) {
	if sqlKnownTables[table] {
		return table, false
	}
	return "plugin_kv", true
}

func sqlValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func sqlDoc(rec Record) (string, error) {
	if rec == nil {
		rec = Record{}
	} else if _, has := rec[KeyField]; has {
		cp := make(Record, len(rec))
		for k, v := range rec {
			cp[k] = v
		}
		rec = cp
	}
	delete(rec, KeyField)
	b, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func sqlDecodeDoc(raw []byte, key string) (Record, bool) {
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, false
	}
	if rec == nil {
		rec = Record{}
	}
	rec[KeyField] = key
	return rec, true
}

// sqlColumnsAndValues 把 Record 投影到声明列（缺失/空值 → ''，与 bbolt 索引口径一致）。
func sqlColumnsAndValues(rec Record) ([]string, []any) {
	cols := make([]string, 0, len(sqlCommonColumns))
	vals := make([]any, 0, len(sqlCommonColumns))
	for _, c := range sqlCommonColumns {
		cols = append(cols, c)
		vals = append(vals, sqlValue(rec[c]))
	}
	return cols, vals
}

func sqlContains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func sqlPrefixUpperBound(prefix string) string {
	b := []byte(prefix)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xFF {
			b[i]++
			return string(b[:i+1])
		}
	}
	return ""
}

// sqlScopeWhere 返回 scope 条件；plugin 表额外按 table_name 过滤。
func sqlScopeWhere(physical string, plugin bool) string {
	_ = physical
	if plugin {
		return "scope_key = ? AND table_name = ?"
	}
	return "scope_key = ?"
}

func sqlScopeArgs(scopeKey, logical string, plugin bool) []any {
	if plugin {
		return []any{scopeKey, logical}
	}
	return []any{scopeKey}
}

// ─── 单行 CRUD ───────────────────────────────────────────

func (s *sqlDB) get(table, scopeKey, key string, out *Record) (bool, error) {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(scopeKey, table, plugin)
	args = append(args, key)
	var raw []byte
	err := s.reader.QueryRow(`SELECT doc FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` AND id = ?`, args...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rec, ok := sqlDecodeDoc(raw, key)
	if !ok {
		return false, nil
	}
	if out != nil {
		*out = rec
	}
	return true, nil
}

func (s *sqlDB) insert(table, scopeKey, key string, rec Record) error {
	physical, plugin := sqlTableRef(table)
	doc, err := sqlDoc(rec)
	if err != nil {
		return err
	}
	args := sqlScopeArgs(scopeKey, table, plugin)
	args = append(args, key)
	var query string
	if plugin {
		args = append(args, doc)
		query = `INSERT OR IGNORE INTO ` + sqlQuoteIdent(physical) + ` (scope_key, table_name, id, doc) VALUES (?, ?, ?, ?)`
	} else {
		cols, vals := sqlColumnsAndValues(rec)
		args = append(args, vals...)
		args = append(args, doc)
		var b strings.Builder
		b.WriteString(`INSERT OR IGNORE INTO `)
		b.WriteString(sqlQuoteIdent(physical))
		b.WriteString(` (scope_key, id`)
		for _, c := range cols {
			b.WriteString(", ")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(`, doc) VALUES (?, ?`)
		for range cols {
			b.WriteString(", ?")
		}
		b.WriteString(`, ?)`)
		query = b.String()
	}
	res, err := s.writer.Exec(query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrExists
	}
	return nil
}

func sqlUpdateSet(rec Record) (string, []any) {
	cols, vals := sqlColumnsAndValues(rec)
	doc, _ := sqlDoc(rec)
	var b strings.Builder
	args := make([]any, 0, len(cols)+1)
	for i, c := range cols {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(sqlQuoteIdent(c))
		b.WriteString(" = ?")
		args = append(args, vals[i])
	}
	b.WriteString(", doc = ?")
	args = append(args, doc)
	return b.String(), args
}

func (s *sqlDB) update(table, scopeKey, key string, rec Record) error {
	physical, plugin := sqlTableRef(table)
	set, setArgs := sqlUpdateSet(rec)
	where := sqlScopeWhere(physical, plugin)
	args := append([]any{}, setArgs...)
	args = append(args, sqlScopeArgs(scopeKey, table, plugin)...)
	args = append(args, key)
	res, err := s.writer.Exec(`UPDATE `+sqlQuoteIdent(physical)+` SET `+set+` WHERE `+where+` AND id = ?`, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *sqlDB) upsert(table, scopeKey, key string, rec Record) error {
	physical, plugin := sqlTableRef(table)
	doc, err := sqlDoc(rec)
	if err != nil {
		return err
	}
	args := sqlScopeArgs(scopeKey, table, plugin)
	args = append(args, key)
	var query string
	if plugin {
		args = append(args, doc)
		query = `INSERT INTO ` + sqlQuoteIdent(physical) + ` (scope_key, table_name, id, doc) VALUES (?, ?, ?, ?) ` +
			`ON CONFLICT(scope_key, table_name, id) DO UPDATE SET doc = excluded.doc`
	} else {
		cols, vals := sqlColumnsAndValues(rec)
		args = append(args, vals...)
		args = append(args, doc)
		var b strings.Builder
		b.WriteString(`INSERT INTO `)
		b.WriteString(sqlQuoteIdent(physical))
		b.WriteString(` (scope_key, id`)
		for _, c := range cols {
			b.WriteString(", ")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(`, doc) VALUES (?, ?`)
		for range cols {
			b.WriteString(", ?")
		}
		b.WriteString(`, ?) ON CONFLICT(scope_key, id) DO UPDATE SET `)
		for i, c := range cols {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(sqlQuoteIdent(c))
			b.WriteString(" = excluded.")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(", doc = excluded.doc")
		query = b.String()
	}
	_, err = s.writer.Exec(query, args...)
	return err
}

func (s *sqlDB) delete(table, scopeKey, key string) error {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(scopeKey, table, plugin)
	args = append(args, key)
	res, err := s.writer.Exec(`DELETE FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` AND id = ?`, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ─── 扫描 / 前缀 / 替换 ──────────────────────────────────

func (s *sqlDB) listKeys(table, scopeKey, prefix string) ([]string, error) {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(scopeKey, table, plugin)
	if prefix != "" {
		where += " AND id >= ?"
		args = append(args, prefix)
		if ub := sqlPrefixUpperBound(prefix); ub != "" {
			where += " AND id < ?"
			args = append(args, ub)
		}
	}
	rows, err := s.reader.Query(`SELECT id FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (s *sqlDB) forEach(table, scopeKey, prefix string, fn func(key string, rec Record) error) error {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(scopeKey, table, plugin)
	if prefix != "" {
		where += " AND id >= ?"
		args = append(args, prefix)
		if ub := sqlPrefixUpperBound(prefix); ub != "" {
			where += " AND id < ?"
			args = append(args, ub)
		}
	}
	rows, err := s.reader.Query(`SELECT id, doc FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k   string
			raw []byte
		)
		if err := rows.Scan(&k, &raw); err != nil {
			return err
		}
		rec, ok := sqlDecodeDoc(raw, k)
		if !ok {
			continue
		}
		if err := fn(k, rec); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *sqlDB) replaceAll(table, scopeKey string, recs map[string]Record) error {
	tx, err := s.writer.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	stx := &sqlTx{db: s, tx: tx, scopeKey: scopeKey}
	if err := stx.deleteScopeTable(table); err != nil {
		_ = tx.Rollback()
		return err
	}
	keys := make([]string, 0, len(recs))
	for k := range recs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := stx.put(table, k, recs[k]); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// deleteScope 删除一个逻辑 scope 在全部已知表与 plugin_kv 中的行（合库 DeleteDialog 用）。
func (s *sqlDB) deleteScope(scopeKey string) error {
	tx, err := s.writer.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	for table := range sqlKnownTables {
		if _, err := tx.Exec(`DELETE FROM `+sqlQuoteIdent(table)+` WHERE scope_key = ?`, scopeKey); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM "plugin_kv" WHERE scope_key = ?`, scopeKey); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// dialogScopes 返回合库中所有出现过数据的 dialog scope（去掉 "dialog:" 前缀）。
// 用于替代「扫 dialogs/ 目录」的跨对话枚举：即使测试/旧路径没有写 dialogs 目录行，
// 只要 sessions/turns/messages/tasktree/inbox_items/snapshot 有行，就能枚举到。
func (s *sqlDB) dialogScopes() ([]string, error) {
	tables := []string{"sessions", "turns", "messages", "tasktree", "inbox_items", "snapshot"}
	parts := make([]string, 0, len(tables))
	for _, t := range tables {
		parts = append(parts, `SELECT DISTINCT scope_key FROM `+sqlQuoteIdent(t)+` WHERE scope_key LIKE 'dialog:%'`)
	}
	rows, err := s.reader.Query(strings.Join(parts, " UNION "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var sc string
		if err := rows.Scan(&sc); err != nil {
			return nil, err
		}
		set[strings.TrimPrefix(sc, "dialog:")] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(set))
	for id := range set {
		if id != "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// scopeExists 报告合库中某 scope 是否已有任意对话内容行（用于 OpenExistingDialog 的
// 「缺失即报错」语义，替代分库的文件存在性检查）。
func (s *sqlDB) scopeExists(scopeKey string) bool {
	for _, t := range []string{"sessions", "turns", "messages", "tasktree", "inbox_items", "snapshot"} {
		var one int
		if err := s.reader.QueryRow(`SELECT 1 FROM `+sqlQuoteIdent(t)+` WHERE scope_key = ? LIMIT 1`, scopeKey).Scan(&one); err == nil {
			return true
		}
	}
	return false
}

// dialogExists 报告合库某 dialog 是否存在：有内容行，或 root scope 的 dialogs 目录标记行
// （OpenDialog 创建时写入；用于区分「空对话」与「不存在的对话」）。
func (s *sqlDB) dialogExists(scopeKey, dialogID string) bool {
	if s.scopeExists(scopeKey) {
		return true
	}
	var one int
	err := s.reader.QueryRow(`SELECT 1 FROM "dialogs" WHERE scope_key = 'root' AND id = ? LIMIT 1`, dialogID).Scan(&one)
	return err == nil
}

// ListDialogIDs 返回合库中全部 dialog id（dialogs 目录行 ∪ 出现过内容的 scope）。
// 仅 SQL 合库模式可用；分库/ bbolt 由 sessionstore.ListDialogFiles 扫文件。
func (db *DB) ListDialogIDs() ([]string, error) {
	if db.sql == nil || !IsSQLMerged() {
		return nil, fmt.Errorf("data: ListDialogIDs requires merged SQL backend")
	}
	set := map[string]bool{}
	keys, err := db.Table("dialogs").ListKeys()
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if k != "" {
			set[k] = true
		}
	}
	scopes, err := db.sql.dialogScopes()
	if err != nil {
		return nil, err
	}
	for _, id := range scopes {
		set[id] = true
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// CloneDialogScope 在合库内把 srcDialogID 的全部行复制到 dstDialogID（同表、新 scope_key）。
// 目标 scope 已有行 → ErrExists；源 scope 无任何行 → ErrNotFound。
func CloneDialogScope(prjUsrDBPath, srcDialogID, dstDialogID string) error {
	srcScope := Scope{DialogID: srcDialogID}.Key()
	dstScope := Scope{DialogID: dstDialogID}.Key()
	db, release, err := openSharedLayer(prjUsrDBPath, LayerDialog, Scope{Layer: LayerDialog, DialogID: dstDialogID})
	if err != nil {
		return err
	}
	defer release()
	if db.sql == nil {
		return fmt.Errorf("data: CloneDialogScope requires SQL backend")
	}
	if db.sql.scopeExists(dstScope) {
		return ErrExists
	}
	if !db.sql.scopeExists(srcScope) {
		return ErrNotFound
	}
	return db.sql.cloneScope(srcScope, dstScope)
}

func (s *sqlDB) cloneScope(srcScope, dstScope string) error {
	tx, err := s.writer.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	for table := range sqlKnownTables {
		cols, _ := sqlColumnsFor(table)
		var b strings.Builder
		b.WriteString(`INSERT INTO `)
		b.WriteString(sqlQuoteIdent(table))
		b.WriteString(` (scope_key, id`)
		for _, c := range cols {
			b.WriteString(", ")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(`, doc) SELECT ?, id`)
		for _, c := range cols {
			b.WriteString(", ")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(`, doc FROM `)
		b.WriteString(sqlQuoteIdent(table))
		b.WriteString(` WHERE scope_key = ?`)
		if _, err := tx.Exec(b.String(), dstScope, srcScope); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO "plugin_kv" (scope_key, table_name, id, doc) SELECT ?, table_name, id, doc FROM "plugin_kv" WHERE scope_key = ?`, dstScope, srcScope); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ─── Query ──────────────────────────────────────────────

func (s *sqlDB) updateIn(table, scopeKey, key string, fn func(rec Record) Record) error {
	tx, err := s.writer.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	stx := &sqlTx{db: s, tx: tx, scopeKey: scopeKey}
	rec := Record{}
	if ok, err := stx.get(table, key, &rec); err != nil {
		_ = tx.Rollback()
		return err
	} else if ok {
		delete(rec, KeyField)
	}
	out := fn(rec)
	if out == nil {
		return tx.Commit()
	}
	if err := stx.put(table, key, out); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *sqlDB) query(table, scopeKey string, q Query) ([]Record, string, error) {
	physical, plugin := sqlTableRef(table)
	cols, known := sqlColumnsFor(table)
	if plugin && len(q.Where) > 0 {
		return nil, "", fmt.Errorf("data: table %q is not in sql schema; cannot Query by fields", table)
	}
	whereKeys := make([]string, 0, len(q.Where))
	for k := range q.Where {
		if !known || !sqlContains(cols, k) {
			return nil, "", fmt.Errorf("data: query field %q is not declared for table %q", k, table)
		}
		whereKeys = append(whereKeys, k)
	}
	sort.Strings(whereKeys)
	if q.OrderBy != "" && (!known || !sqlContains(cols, q.OrderBy)) {
		return nil, "", fmt.Errorf("data: order field %q is not declared for table %q", q.OrderBy, table)
	}

	var b strings.Builder
	args := sqlScopeArgs(scopeKey, table, plugin)
	b.WriteString(`SELECT id, doc FROM `)
	b.WriteString(sqlQuoteIdent(physical))
	b.WriteString(` WHERE `)
	b.WriteString(sqlScopeWhere(physical, plugin))
	for _, k := range whereKeys {
		b.WriteString(` AND `)
		b.WriteString(sqlQuoteIdent(k))
		b.WriteString(` = ?`)
		args = append(args, sqlValue(q.Where[k]))
	}

	if q.Cursor != "" {
		ov, pk, ok := decodeCursor(q.Cursor)
		if !ok {
			return nil, "", fmt.Errorf("data: bad cursor")
		}
		if q.OrderBy == "" {
			b.WriteString(` AND id > ?`)
			args = append(args, pk)
		} else {
			col := sqlQuoteIdent(q.OrderBy)
			if q.OrderDesc {
				b.WriteString(` AND (` + col + ` < ? OR (` + col + ` = ? AND id > ?))`)
			} else {
				b.WriteString(` AND (` + col + ` > ? OR (` + col + ` = ? AND id > ?))`)
			}
			args = append(args, ov, ov, pk)
		}
	}

	if q.OrderBy == "" {
		b.WriteString(` ORDER BY id ASC`)
	} else {
		dir := "ASC"
		if q.OrderDesc {
			dir = "DESC"
		}
		b.WriteString(` ORDER BY `)
		b.WriteString(sqlQuoteIdent(q.OrderBy))
		b.WriteString(" " + dir + `, id ASC`)
	}

	limit := q.Limit
	offset := q.Offset
	if q.Cursor != "" {
		offset = 0
	}
	if limit > 0 {
		b.WriteString(` LIMIT ?`)
		args = append(args, limit+1)
		if offset > 0 {
			b.WriteString(` OFFSET ?`)
			args = append(args, offset)
		}
	} else if offset > 0 {
		b.WriteString(` LIMIT -1 OFFSET ?`)
		args = append(args, offset)
	}

	rows, err := s.reader.Query(b.String(), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	all := make([]Record, 0, 16)
	for rows.Next() {
		var (
			k   string
			raw []byte
		)
		if err := rows.Scan(&k, &raw); err != nil {
			return nil, "", err
		}
		rec, ok := sqlDecodeDoc(raw, k)
		if !ok {
			continue
		}
		all = append(all, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	more := false
	if limit > 0 && len(all) > limit {
		all = all[:limit]
		more = true
	}
	var next string
	if more && len(all) > 0 {
		last := all[len(all)-1]
		next = encodeCursor(fieldString(last, q.OrderBy), keyString(last))
	}
	return all, next, nil
}

// ─── 事务 ───────────────────────────────────────────────

type sqlTx struct {
	db       *sqlDB
	tx       *sql.Tx
	scopeKey string
	readOnly bool
}

func (db *DB) sqlUpdate(fn func(tx *Tx) error) error {
	return db.sql.updateTx(db.scopeKey(), fn)
}

func (db *DB) sqlView(fn func(tx *Tx) error) error {
	return db.sql.viewTx(db.scopeKey(), fn)
}

func (s *sqlDB) updateTx(scopeKey string, fn func(*Tx) error) error {
	tx, err := s.writer.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	stx := &sqlTx{db: s, tx: tx, scopeKey: scopeKey}
	if err := fn(&Tx{sql: stx}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *sqlDB) viewTx(scopeKey string, fn func(*Tx) error) error {
	tx, err := s.reader.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		tx, err = s.reader.BeginTx(context.Background(), nil)
	}
	if err != nil {
		return err
	}
	stx := &sqlTx{db: s, tx: tx, scopeKey: scopeKey, readOnly: true}
	if err := fn(&Tx{sql: stx}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (tx *sqlTx) ensureWritable() error {
	if tx.readOnly {
		return errors.New("data: write in read-only transaction")
	}
	return nil
}

func (tx *sqlTx) get(table, key string, out *Record) (bool, error) {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(tx.scopeKey, table, plugin)
	args = append(args, key)
	var raw []byte
	err := tx.tx.QueryRow(`SELECT doc FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` AND id = ?`, args...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rec, ok := sqlDecodeDoc(raw, key)
	if !ok {
		return false, nil
	}
	if out != nil {
		*out = rec
	}
	return true, nil
}

func (tx *sqlTx) insert(table, key string, rec Record) error {
	if err := tx.ensureWritable(); err != nil {
		return err
	}
	physical, plugin := sqlTableRef(table)
	doc, err := sqlDoc(rec)
	if err != nil {
		return err
	}
	args := sqlScopeArgs(tx.scopeKey, table, plugin)
	args = append(args, key)
	var query string
	if plugin {
		args = append(args, doc)
		query = `INSERT OR IGNORE INTO ` + sqlQuoteIdent(physical) + ` (scope_key, table_name, id, doc) VALUES (?, ?, ?, ?)`
	} else {
		cols, vals := sqlColumnsAndValues(rec)
		args = append(args, vals...)
		args = append(args, doc)
		var b strings.Builder
		b.WriteString(`INSERT OR IGNORE INTO `)
		b.WriteString(sqlQuoteIdent(physical))
		b.WriteString(` (scope_key, id`)
		for _, c := range cols {
			b.WriteString(", ")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(`, doc) VALUES (?, ?`)
		for range cols {
			b.WriteString(", ?")
		}
		b.WriteString(`, ?)`)
		query = b.String()
	}
	res, err := tx.tx.Exec(query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrExists
	}
	return nil
}

func (tx *sqlTx) put(table, key string, rec Record) error {
	if err := tx.ensureWritable(); err != nil {
		return err
	}
	physical, plugin := sqlTableRef(table)
	doc, err := sqlDoc(rec)
	if err != nil {
		return err
	}
	args := sqlScopeArgs(tx.scopeKey, table, plugin)
	args = append(args, key)
	var query string
	if plugin {
		args = append(args, doc)
		query = `INSERT INTO ` + sqlQuoteIdent(physical) + ` (scope_key, table_name, id, doc) VALUES (?, ?, ?, ?) ` +
			`ON CONFLICT(scope_key, table_name, id) DO UPDATE SET doc = excluded.doc`
	} else {
		cols, vals := sqlColumnsAndValues(rec)
		args = append(args, vals...)
		args = append(args, doc)
		var b strings.Builder
		b.WriteString(`INSERT INTO `)
		b.WriteString(sqlQuoteIdent(physical))
		b.WriteString(` (scope_key, id`)
		for _, c := range cols {
			b.WriteString(", ")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(`, doc) VALUES (?, ?`)
		for range cols {
			b.WriteString(", ?")
		}
		b.WriteString(`, ?) ON CONFLICT(scope_key, id) DO UPDATE SET `)
		for i, c := range cols {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(sqlQuoteIdent(c))
			b.WriteString(" = excluded.")
			b.WriteString(sqlQuoteIdent(c))
		}
		b.WriteString(", doc = excluded.doc")
		query = b.String()
	}
	_, err = tx.tx.Exec(query, args...)
	return err
}

func (tx *sqlTx) delete(table, key string) error {
	if err := tx.ensureWritable(); err != nil {
		return err
	}
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(tx.scopeKey, table, plugin)
	args = append(args, key)
	res, err := tx.tx.Exec(`DELETE FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` AND id = ?`, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (tx *sqlTx) deleteScopeTable(table string) error {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(tx.scopeKey, table, plugin)
	_, err := tx.tx.Exec(`DELETE FROM `+sqlQuoteIdent(physical)+` WHERE `+where, args...)
	return err
}

func (tx *sqlTx) forEach(table string, fn func(string, Record) error) error {
	return tx.forEachPrefix(table, "", fn)
}

func (tx *sqlTx) forEachPrefix(table, prefix string, fn func(string, Record) error) error {
	physical, plugin := sqlTableRef(table)
	where := sqlScopeWhere(physical, plugin)
	args := sqlScopeArgs(tx.scopeKey, table, plugin)
	if prefix != "" {
		where += " AND id >= ?"
		args = append(args, prefix)
		if ub := sqlPrefixUpperBound(prefix); ub != "" {
			where += " AND id < ?"
			args = append(args, ub)
		}
	}
	rows, err := tx.tx.Query(`SELECT id, doc FROM `+sqlQuoteIdent(physical)+` WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k   string
			raw []byte
		)
		if err := rows.Scan(&k, &raw); err != nil {
			return err
		}
		rec, ok := sqlDecodeDoc(raw, k)
		if !ok {
			continue
		}
		if err := fn(k, rec); err != nil {
			return err
		}
	}
	return rows.Err()
}
