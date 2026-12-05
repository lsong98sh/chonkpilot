// SQL backend 的 schema 注册表。
//
// 设计取舍（对齐 P2 计划）：
//   - 每张逻辑表 = SQL 表：scope_key + id + 声明列 + doc(JSON)。
//   - doc 保存完整 Record（权威数据）；声明列只用于 SQL 过滤/排序/索引。
//   - Query 只允许声明列（fail-closed）；未知字段不静默全表扫。
//   - 未注册的表名统一落 plugin_kv（动态插件配置等），只支持 Get/ForEach/Upsert/Delete。
//
// 声明列取生产代码 Query/Where/OrderBy 的并集（见 indexes.go 的历史索引清单）；
// 全部用 TEXT + DEFAULT ''，与 bbolt 索引「缺失/空值同口径」保持一致。
package data

import (
	"database/sql"
	"fmt"
	"strings"
)

// sqlCommonColumns 是所有已注册表共享的声明列。多出的空列没有数据成本，
// 换来的是「跨域字段（如 tasktree 的 parent_node_id）无需逐表迁移 schema」。
var sqlCommonColumns = []string{
	"session_id", "turn_id", "role", "parent_id", "tool_call_id",
	"created_at", "updated_at", "status", "kind", "title", "file",
	"top_session", "parent_node_id", "state", "cat", "v",
	"client_msg_id", "ask_id", "inbox_id", "tool_call_status",
	"archived_at", "pinned_at", "last_status", "idle_at", "idle_read_at", "user_activity_at",
	"seq", "type", "at", "round", "plugin_id", "chat_id", "turn", "revision",
	"enabled", "name", "order", "session", "attempt", "retry_of",
}

// sqlKnownTables 是需要独立 SQL 表的逻辑表（其余表名走 plugin_kv 兜底）。
// 覆盖 buckets.go 的层桶并集 + agentstore 的 agent_* + 插件配置表 + 测试表。
var sqlKnownTables = map[string]bool{
	"config": true, "llms": true, "projects": true,
	"ai_approval_cache": true, "ai_approval_exp": true, "cost_records": true, "ai_meta": true,
	"dialogs": true, "turn_events": true, "memory_extract": true,
	"group_participants": true, "group_round_targets": true,
	"sessions": true, "turns": true, "messages": true,
	"tasktree": true, "task_shadow": true, "inbox_items": true, "snapshot": true,
	"session_vectors": true,
	"agent_meta": true, "agent_events": true, "agent_turns": true, "agent_inbox": true, "agent_commands": true,
	"plugin_config": true, "plugin_secret": true, "plugin_state": true,
	"things": true, "items": true,
}

// sqlTableIndexes 是按查询模式建的 SQL 索引（scope_key 恒为第一列）。
// 键尾统一带 id，保证同排序值 tie 组按主键续接，与 bbolt 游标语义一致。
var sqlTableIndexes = map[string][][]string{
	"messages": {
		{"session_id", "created_at"},
		{"turn_id", "created_at"},
		{"session_id", "client_msg_id"},
	},
	"turns":    {{"session_id", "created_at"}},
	"sessions": {{"parent_id", "created_at"}},
	"tasktree": {
		{"session_id", "created_at"},
		{"top_session", "created_at"},
		{"parent_node_id"},
	},
	"task_shadow": {
		{"session_id", "created_at"},
		{"top_session", "created_at"},
		{"parent_node_id"},
	},
	"inbox_items": {{"session_id", "created_at"}},
	"dialogs":     {{"created_at"}},
	"turn_events": {{"turn_id", "seq"}},
}

func sqlQuoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func sqlColumnsFor(table string) ([]string, bool) {
	if !sqlKnownTables[table] {
		return nil, false
	}
	return sqlCommonColumns, true
}

func sqlCreateTableDDL(table string) string {
	var b strings.Builder
	b.WriteString("CREATE TABLE IF NOT EXISTS ")
	b.WriteString(sqlQuoteIdent(table))
	b.WriteString(" (scope_key TEXT NOT NULL, id TEXT NOT NULL")
	for _, c := range sqlCommonColumns {
		b.WriteString(", ")
		b.WriteString(sqlQuoteIdent(c))
		b.WriteString(" TEXT NOT NULL DEFAULT ''")
	}
	b.WriteString(", doc TEXT NOT NULL, PRIMARY KEY (scope_key, id))")
	return b.String()
}

func sqlCreateIndexDDL(table string, cols []string, seq int) string {
	name := fmt.Sprintf("idx_%s_%d", table, seq)
	var b strings.Builder
	b.WriteString("CREATE INDEX IF NOT EXISTS ")
	b.WriteString(sqlQuoteIdent(name))
	b.WriteString(" ON ")
	b.WriteString(sqlQuoteIdent(table))
	b.WriteString(" (scope_key")
	for _, c := range cols {
		b.WriteString(", ")
		b.WriteString(sqlQuoteIdent(c))
	}
	b.WriteString(", id)")
	return b.String()
}

const sqlPluginKVDDL = `CREATE TABLE IF NOT EXISTS "plugin_kv" (
	scope_key TEXT NOT NULL,
	table_name TEXT NOT NULL,
	id TEXT NOT NULL,
	doc TEXT NOT NULL,
	PRIMARY KEY (scope_key, table_name, id)
)`

// ensureSQLSchema 在打开库时幂等建表/建索引。只在 open/migration 时执行，
// 不放在每次请求路径上（这是当前 bbolt OpenLayer 每次 open 跑 ensureLayerBuckets 的教训）。
func ensureSQLSchema(db *sql.DB) error {
	for table := range sqlKnownTables {
		if _, err := db.Exec(sqlCreateTableDDL(table)); err != nil {
			return fmt.Errorf("data: create sql table %s: %w", table, err)
		}
		for i, cols := range sqlTableIndexes[table] {
			if _, err := db.Exec(sqlCreateIndexDDL(table, cols, i)); err != nil {
				return fmt.Errorf("data: create sql index %s[%d]: %w", table, i, err)
			}
		}
	}
	if _, err := db.Exec(sqlPluginKVDDL); err != nil {
		return fmt.Errorf("data: create plugin_kv: %w", err)
	}
	return nil
}
