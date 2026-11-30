// fork.go —— 对话派生（2G §5，SESSION-COMP-1 P4）。
//
// **实现唯一 = 本组件**（2026-10-24，Persist Provider 改造）：数据面门面 `SessionFork` 也调
// `Component.ForkDialog`，存储细节全部经 `store.Store`（复制库 / 事务 / 行读写）。
//
// 机制（full）：`Store.CloneDialog` 复制库（一致性快照）→ 单事务重映射 session 引用 →
// 写 dialogs 行。context：不复制库，只写主 session 行 + 源主 session 的 snapshot。
//
// 原子性：跨库非原子 —— 库先落、dialogs 行后写；崩在中间 → 孤儿库由启动对账收敛。
package sessioncomponent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

// Fork 档位（调用方不必区分两层）。
const (
	ForkModeFull    = store.ForkModeFull
	ForkModeContext = store.ForkModeContext
)

// ForkDialogCmd 派生一个对话（`DialogID` = 源对话，必填）。
type ForkDialogCmd struct {
	DialogID string
	Mode     string // "" → full
	Title    string // "" → 源主 session 标题
}

// ForkRes 是派生结果（新 dialog_id + 新主 session_id）。
type ForkRes struct {
	DialogID  string `json:"dialog_id"`
	SessionID string `json:"session_id"`
}

// ForkDialog 派生对话（见文件头机制说明）。
func (c *Component) ForkDialog(cmd ForkDialogCmd) (ForkRes, error) {
	if cmd.DialogID == "" {
		return ForkRes{}, Err(CodeDialogRequired, "dialog_id required")
	}
	mode := firstNonEmpty(cmd.Mode, ForkModeFull)
	if mode != ForkModeFull && mode != ForkModeContext {
		return ForkRes{}, Err(CodeInvalid, "fork mode 非法: %q（full|context）", mode)
	}

	cat, release, err := c.catalog()
	if err != nil {
		return ForkRes{}, Err(CodeBackend, "打开目录库: %v", err)
	}
	srcRow, exists, err := getDialogRow(cat, cmd.DialogID)
	release()
	if err != nil {
		return ForkRes{}, Err(CodeBackend, "读 dialogs 行: %v", err)
	}
	if !exists {
		return ForkRes{}, Err(CodeDialogNotFound, "%v: %s", store.ErrForkDialogNotFound, cmd.DialogID)
	}

	srcDB, relSrc, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return ForkRes{}, Err(CodeBackend, "打开源对话库: %v", err)
	}
	srcMain, hasMain, err := mainSession(srcDB)
	if err != nil {
		relSrc()
		return ForkRes{}, Err(CodeBackend, "读 sessions: %v", err)
	}
	if !hasMain {
		relSrc()
		return ForkRes{}, Err(CodeSessionNotFound, "%v: %s", store.ErrForkNoMainSession, cmd.DialogID)
	}
	srcMainID := sval(srcMain["session_id"])
	titleOut := firstNonEmpty(cmd.Title, sval(srcMain["title"]), sval(srcRow["title"]))
	kind := firstNonEmpty(sval(srcMain["kind"]), sval(srcRow["kind"]), "main")

	newID, err := c.store.NewID()
	if err != nil {
		relSrc()
		return ForkRes{}, Err(CodeBackend, "生成 dialog_id: %v", err)
	}

	var newMainID string
	if mode == ForkModeFull {
		if err := c.store.CloneDialog(cmd.DialogID, newID); err != nil {
			relSrc()
			return ForkRes{}, c.mapForkErr(err)
		}
		newMainID, err = c.forkFull(newID)
	} else {
		newMainID, err = c.forkContext(srcDB, newID, srcMainID, titleOut, kind)
	}
	relSrc()
	if err != nil {
		_ = c.store.DeleteDialog(newID) // 清半成品（幂等）
		return ForkRes{}, c.mapForkErr(err)
	}

	cat2, relCat, err := c.catalog()
	if err != nil {
		_ = c.store.DeleteDialog(newID)
		return ForkRes{}, Err(CodeBackend, "打开目录库: %v", err)
	}
	rowErr := c.putDialogRow(cat2, DialogRow{
		DialogID: newID, Title: titleOut, Kind: kind, MainSessionID: newMainID, UpdatedAt: c.nowStr(),
	})
	relCat()
	if rowErr != nil {
		_ = c.store.DeleteDialog(newID)
		return ForkRes{}, Err(CodeBackend, "写 dialogs 行: %v", rowErr)
	}
	c.emit(Event{
		Kind: EventDialogCreated, DialogID: newID, SessionID: newMainID,
		Title: titleOut, SessionKind: kind,
	})
	return ForkRes{DialogID: newID, SessionID: newMainID}, nil
}

// forkFull 在已复制的库内做单事务 id 重映射；返回新主 session id。
//
// 重映射范围（2026-11-19）：sessions / messages / turns / snapshot / tasktree /
// task_shadow / session_vectors。**turn_id 与 task/node id 也换新** —— 运行态、`turn_events`
// （prjusr，按 turn_id 全局键）、前端任务树都以 id 为全局键；派生对话沿用旧 turn id 会与源对话
// 冲突（fork 后两棵树可同时打开/运行）。session_id 换新后，历史行仍指向同一派生会话。
func (c *Component) forkFull(newID string) (string, error) {
	tdb, release, err := c.store.OpenDialog(newID)
	if err != nil {
		return "", err
	}
	defer release()

	newMainID := ""
	err = tdb.Update(func(tx store.Tx) error {
		// sessions：先收集（勿边遍历边改），再删旧键、写新键。
		var sessions []store.Record
		if err := tx.ForEach("sessions", func(_ string, rec store.Record) error {
			sessions = append(sessions, rec)
			return nil
		}); err != nil {
			return err
		}
		if len(sessions) == 0 {
			return store.ErrForkNoSessions
		}
		mapping := make(map[string]string, len(sessions))
		for _, rec := range sessions {
			old := sval(rec["session_id"])
			if old == "" {
				continue
			}
			nid, err := c.store.NewID()
			if err != nil {
				return err
			}
			mapping[old] = nid
		}
		for _, rec := range sessions {
			old := sval(rec["session_id"])
			if old == "" {
				continue
			}
			if err := tx.Delete("sessions", old); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		for _, rec := range sessions {
			old := sval(rec["session_id"])
			if old == "" {
				continue
			}
			nr := cloneRecord(rec)
			nr["session_id"] = mapping[old]
			parent := sval(rec["parent_id"])
			if parent == "" {
				newMainID = mapping[old]
			} else if np, ok := mapping[parent]; ok {
				nr["parent_id"] = np
			}
			nr["forked_from"] = old
			if err := tx.Insert("sessions", mapping[old], nr); err != nil {
				return err
			}
		}

		turnMap, err := c.forkTurns(tx, mapping)
		if err != nil {
			return err
		}
		if err := c.forkMessages(tx, mapping, turnMap); err != nil {
			return err
		}
		if err := c.forkTurnEvents(tx, turnMap); err != nil {
			return err
		}
		if err := c.forkSnapshots(tx, mapping, turnMap); err != nil {
			return err
		}
		if err := c.forkTasks(tx, mapping, turnMap); err != nil {
			return err
		}
		if err := c.forkSessionVectors(tx, mapping, turnMap); err != nil {
			return err
		}

		// inbox_items：派生对话不带未消费插话（full 档也清空）。
		var inboxKeys []string
		if err := tx.ForEach("inbox_items", func(k string, _ store.Record) error {
			inboxKeys = append(inboxKeys, k)
			return nil
		}); err != nil {
			return err
		}
		for _, k := range inboxKeys {
			if err := tx.Delete("inbox_items", k); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return newMainID, nil
}

// forkTurns 重建 turns 表：turn_id 主键 + 字段都换新；返回 old→new 映射。
func (c *Component) forkTurns(tx store.Tx, sessionMap map[string]string) (map[string]string, error) {
	var rows []forkRow
	if err := tx.ForEach("turns", func(k string, rec store.Record) error {
		rows = append(rows, forkRow{k, rec})
		return nil
	}); err != nil {
		return nil, err
	}
	m := make(map[string]string, len(rows))
	for _, row := range rows {
		old := firstNonEmpty(sval(row.rec["turn_id"]), row.key)
		if old == "" {
			continue
		}
		nid, err := c.store.NewID()
		if err != nil {
			return nil, err
		}
		m[old] = nid
	}
	for _, row := range rows {
		old := firstNonEmpty(sval(row.rec["turn_id"]), row.key)
		nid := m[old]
		if nid == "" {
			continue
		}
		nsid, ok := sessionMap[sval(row.rec["session_id"])]
		if !ok {
			continue
		}
		nr := cloneRecord(row.rec)
		nr["session_id"] = nsid
		nr["turn_id"] = nid
		if row.key != nid {
			if err := tx.Delete("turns", row.key); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		}
		if err := tx.Insert("turns", nid, nr); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// forkMessages 重映射 messages 的 session_id / turn_id（主键不变）。
func (c *Component) forkMessages(tx store.Tx, sessionMap, turnMap map[string]string) error {
	var rows []forkRow
	if err := tx.ForEach("messages", func(k string, rec store.Record) error {
		rows = append(rows, forkRow{k, rec})
		return nil
	}); err != nil {
		return err
	}
	for _, row := range rows {
		nsid, ok := sessionMap[sval(row.rec["session_id"])]
		if !ok {
			continue
		}
		nr := cloneRecord(row.rec)
		nr["session_id"] = nsid
		if t := sval(nr["turn_id"]); t != "" {
			if nt, ok := turnMap[t]; ok {
				nr["turn_id"] = nt
			}
		}
		if err := tx.Put("messages", row.key, nr); err != nil {
			return err
		}
	}
	return nil
}

// forkTurnEvents 重映射对话库内遗留的 turn_events（主键 `<turn_id>/<seq>`，记录含 turn_id）。
// 生产 `turn_events` 在 prjusr（不随 fork 复制）；本函数只兜底历史/异常遗留的同库副本，
// 避免克隆库里留下指向旧 turn id 的孤立事件。
func (c *Component) forkTurnEvents(tx store.Tx, turnMap map[string]string) error {
	var rows []forkRow
	if err := tx.ForEach("turn_events", func(k string, rec store.Record) error {
		rows = append(rows, forkRow{k, rec})
		return nil
	}); err != nil {
		return err
	}
	for _, row := range rows {
		old, seq, ok := strings.Cut(row.key, "/")
		if !ok {
			continue
		}
		nt, ok := turnMap[old]
		if !ok {
			continue
		}
		nk := nt + "/" + seq
		nr := cloneRecord(row.rec)
		nr["turn_id"] = nt
		if err := tx.Delete("turn_events", row.key); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := tx.Insert("turn_events", nk, nr); err != nil {
			return err
		}
	}
	return nil
}

// forkSnapshots 重映射 snapshot：主键（session_id）与 snapshot_turn。
func (c *Component) forkSnapshots(tx store.Tx, sessionMap, turnMap map[string]string) error {
	var rows []forkRow
	if err := tx.ForEach("snapshot", func(k string, rec store.Record) error {
		rows = append(rows, forkRow{k, rec})
		return nil
	}); err != nil {
		return err
	}
	for _, row := range rows {
		old := firstNonEmpty(sval(row.rec["session_id"]), row.key)
		nsid, ok := sessionMap[old]
		if !ok {
			continue
		}
		nr := cloneRecord(row.rec)
		nr["session_id"] = nsid
		if t := sval(nr["snapshot_turn"]); t != "" {
			if nt, ok := turnMap[t]; ok {
				nr["snapshot_turn"] = nt
			}
		}
		if row.key != nsid {
			if err := tx.Delete("snapshot", row.key); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		if err := tx.Insert("snapshot", nsid, nr); err != nil {
			return err
		}
	}
	return nil
}

// forkTasks 重建任务树（tasktree + task_shadow）：node_id / task_id / parent_node_id 换新，
// 会话与轮次引用按映射改；否则源对话与派生对话的任务节点在前端全局 map / MQ 事件里撞键。
func (c *Component) forkTasks(tx store.Tx, sessionMap, turnMap map[string]string) error {
	for _, table := range []string{tasktreeTable, shadowTable} {
		var rows []forkRow
		if err := tx.ForEach(table, func(k string, rec store.Record) error {
			rows = append(rows, forkRow{k, rec})
			return nil
		}); err != nil {
			return err
		}
		if len(rows) == 0 {
			continue
		}
		nodeMap := make(map[string]string, len(rows))
		for _, row := range rows {
			old := firstNonEmpty(sval(row.rec["node_id"]), row.key)
			if old == "" {
				continue
			}
			if _, ok := nodeMap[old]; ok {
				continue
			}
			nid, err := c.store.NewID()
			if err != nil {
				return err
			}
			nodeMap[old] = nid
		}
		for _, row := range rows {
			old := firstNonEmpty(sval(row.rec["node_id"]), row.key)
			nid := nodeMap[old]
			if nid == "" {
				continue
			}
			nr := cloneRecord(row.rec)
			nr["node_id"] = nid
			if v := sval(nr["task_id"]); v != "" {
				if nv, ok := nodeMap[v]; ok {
					nr["task_id"] = nv
				} else {
					nr["task_id"] = nid
				}
			}
			if p := sval(nr["parent_node_id"]); p != "" {
				if np, ok := nodeMap[p]; ok {
					nr["parent_node_id"] = np
				}
			}
			if sid := sval(nr["top_session"]); sid != "" {
				if ns, ok := sessionMap[sid]; ok {
					nr["top_session"] = ns
				}
			}
			if sid := sval(nr["session_id"]); sid != "" {
				if ns, ok := sessionMap[sid]; ok {
					nr["session_id"] = ns
				}
			}
			if t := sval(nr["turn_id"]); t != "" {
				if nt, ok := turnMap[t]; ok {
					nr["turn_id"] = nt
				}
			}
			if row.key != nid {
				if err := tx.Delete(table, row.key); err != nil && !errors.Is(err, store.ErrNotFound) {
					return err
				}
			}
			if err := tx.Insert(table, nid, nr); err != nil {
				return err
			}
		}
	}
	return nil
}

// forkSessionVectors 重映射会话向量表的 session_id / turn_id（主键 = message_id，保持不变）。
func (c *Component) forkSessionVectors(tx store.Tx, sessionMap, turnMap map[string]string) error {
	if err := tx.ForEach("session_vectors", func(k string, rec store.Record) error {
		nr := cloneRecord(rec)
		if sid := sval(nr["session_id"]); sid != "" {
			if ns, ok := sessionMap[sid]; ok {
				nr["session_id"] = ns
			}
		}
		if t := sval(nr["turn_id"]); t != "" {
			if nt, ok := turnMap[t]; ok {
				nr["turn_id"] = nt
			}
		}
		return tx.Put("session_vectors", k, nr)
	}); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// forkContext 空库 + 主 session 行 + 源主 session 的 snapshot（不拷消息）。
func (c *Component) forkContext(srcDB store.DB, newID, srcMainID, title, kind string) (string, error) {
	newMainID, err := c.store.NewID()
	if err != nil {
		return "", err
	}
	now := c.nowStr()

	// 源快照：读错误必须上抛（不得当成「无快照」）；只有 err==nil && !has 才是无快照。
	// 快照读取先于建库：出错时不会留下半成品对话库（外层 ForkDialog 仍会兜底 DeleteDialog）。
	var srcSnap store.Record
	hasSnap, snapErr := srcDB.Table("snapshot").Get(srcMainID, &srcSnap)
	if snapErr != nil {
		return "", fmt.Errorf("读源快照: %w", snapErr)
	}

	tdb, release, err := c.store.OpenDialog(newID)
	if err != nil {
		return "", err
	}
	defer release()

	if err := tdb.Update(func(tx store.Tx) error {
		if err := tx.Insert("sessions", newMainID, store.Record{
			"session_id": newMainID, "title": title, "kind": kind, "parent_id": "",
			"forked_from": srcMainID, "created_at": now, "updated_at": now,
		}); err != nil {
			return err
		}
		if !hasSnap {
			return nil
		}
		nr := cloneRecord(srcSnap)
		nr["session_id"] = newMainID
		return tx.Insert("snapshot", newMainID, nr)
	}); err != nil {
		return "", err
	}
	return newMainID, nil
}

// forkRow 是「主键 + 行」对（先收集后改的中间形态）。
type forkRow struct {
	key string
	rec store.Record
}

// cloneRecord 复制一行（剥离 `_key`）。
func cloneRecord(rec store.Record) store.Record {
	out := make(store.Record, len(rec))
	for k, v := range rec {
		if k == store.KeyField {
			continue
		}
		out[k] = v
	}
	return out
}

// mapForkErr 把存储层 fork 错误映射为组件错误码。
func (c *Component) mapForkErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrForkDialogNotFound):
		return Err(CodeDialogNotFound, "%v", err)
	case errors.Is(err, store.ErrForkNoMainSession), errors.Is(err, store.ErrForkNoSessions):
		return Err(CodeSessionNotFound, "%v", err)
	default:
		return Err(CodeBackend, "派生对话: %v", err)
	}
}
