// QueryIn 是批量等值查询原语（`WHERE field IN (values...)`），用于消除「循环内逐条 Query」
// 的 N+1（SQL backend 一次 IN 查询；bbolt 仍按索引逐个值查询，但只在本地 B+tree 上）。
//
// 语义：base 是附加等值过滤；orderBy 为空 → 主键序；limit > 0 → 合并排序后截断。
// 只支持已声明列（SQL fail-closed）；返回记录带 _key。
package data

import (
	"fmt"
	"sort"
	"strings"
)

// QueryIn 批量读取 field ∈ values 的行。values 会去重；空 values → nil。
func (t *Table) QueryIn(field string, values []string, base Record, orderBy string, limit int) ([]Record, error) {
	vals := dedupeStrings(values)
	if len(vals) == 0 {
		return nil, nil
	}
	if t.db.sql != nil {
		return t.db.sql.queryIn(t.name, t.db.scopeKey(), field, vals, base, orderBy, limit)
	}
	var all []Record
	for _, v := range vals {
		where := make(Record, len(base)+1)
		for k, val := range base {
			where[k] = val
		}
		where[field] = v
		recs, _, err := t.Query(Query{Where: where, OrderBy: orderBy})
		if err != nil {
			return nil, err
		}
		all = append(all, recs...)
	}
	sortRecords(all, orderBy)
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

func dedupeStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func sortRecords(recs []Record, orderBy string) {
	sort.SliceStable(recs, func(i, j int) bool {
		if orderBy != "" {
			if compare(recs[i], recs[j], orderBy, false) {
				return true
			}
			if compare(recs[j], recs[i], orderBy, false) {
				return false
			}
		}
		return keyString(recs[i]) < keyString(recs[j])
	})
}

// queryIn SQL 实现：按 500 个值分块（SQLite 变量上限约 999），合并后统一排序/截断。
func (s *sqlDB) queryIn(table, scopeKey, field string, values []string, base Record, orderBy string, limit int) ([]Record, error) {
	cols, known := sqlColumnsFor(table)
	if !known {
		return nil, fmt.Errorf("data: table %q is not in sql schema; cannot QueryIn", table)
	}
	if !sqlContains(cols, field) {
		return nil, fmt.Errorf("data: query field %q is not declared for table %q", field, table)
	}
	if orderBy != "" && !sqlContains(cols, orderBy) {
		return nil, fmt.Errorf("data: order field %q is not declared for table %q", orderBy, table)
	}
	baseKeys := make([]string, 0, len(base))
	for k := range base {
		if !sqlContains(cols, k) {
			return nil, fmt.Errorf("data: query field %q is not declared for table %q", k, table)
		}
		baseKeys = append(baseKeys, k)
	}
	sort.Strings(baseKeys)

	const chunk = 500
	var all []Record
	for start := 0; start < len(values); start += chunk {
		end := start + chunk
		if end > len(values) {
			end = len(values)
		}
		var b strings.Builder
		args := []any{scopeKey}
		b.WriteString(`SELECT id, doc FROM `)
		b.WriteString(sqlQuoteIdent(table))
		b.WriteString(` WHERE scope_key = ? AND `)
		b.WriteString(sqlQuoteIdent(field))
		b.WriteString(` IN (`)
		for i := start; i < end; i++ {
			if i > start {
				b.WriteString(`, `)
			}
			b.WriteString(`?`)
			args = append(args, values[i])
		}
		b.WriteString(`)`)
		for _, k := range baseKeys {
			b.WriteString(` AND `)
			b.WriteString(sqlQuoteIdent(k))
			b.WriteString(` = ?`)
			args = append(args, sqlValue(base[k]))
		}
		if orderBy == "" {
			b.WriteString(` ORDER BY id ASC`)
		} else {
			b.WriteString(` ORDER BY `)
			b.WriteString(sqlQuoteIdent(orderBy))
			b.WriteString(` ASC, id ASC`)
		}
		rows, err := s.reader.Query(b.String(), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var (
				k   string
				raw []byte
			)
			if err := rows.Scan(&k, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			rec, ok := sqlDecodeDoc(raw, k)
			if !ok {
				continue
			}
			all = append(all, rec)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	sortRecords(all, orderBy)
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}
