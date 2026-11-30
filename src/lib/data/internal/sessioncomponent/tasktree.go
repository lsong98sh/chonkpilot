// tasktree.go —— 任务树（`tasktree` / `task_shadow`）四方法（SESSION-COMP-1 P4-2 批次 C）。
//
// 口径与数据面 `TasktreeList` / `TasktreeTasks` / `TasktreeUpsert` / `TasktreeDelete` **逐字等价**：
//   - 读：`Where{top_session}` / `Where{session_id, top_session}` + `created_at` 升序；
//     默认过滤逻辑删除（`closed=true` 或 `deleted_at` 非空），`IncludeClosed` 一并返回；
//     `Mode=init` 只保留 `kind=dsl_job` 或 `status=running`；
//   - 写：`UpdateIn` 单事务 RMW，本次未携带的条件写入列**保留旧值**（不整行覆盖）；
//   - 删：级联子树（**全表扫描取代 `_by_parent` 前缀索引**，结果集/主键序一致）；
//     `Shadow` → 按真实主键物理删；否则逐行逻辑删除（closed + deleted_at），错误聚合上报；
//     `task-deleted` 广播留在门面（组件不发 MQ）。
package sessioncomponent

import (
	"errors"
	"fmt"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
)

const (
	tasktreeTable = "tasktree"
	// shadowTable 是影子域（P1 回滚开关）表名。
	shadowTable = "task_shadow"
)

// tasktreeTableFor 选择读写表：影子域 → task_shadow；默认 → tasktree。
func tasktreeTableFor(shadow bool) string {
	if shadow {
		return shadowTable
	}
	return tasktreeTable
}

// closedRow 判定行是否已逻辑删除（closed=true 或 deleted_at 非空）。
func closedRow(r store.Record) bool {
	if v, ok := r["closed"].(bool); ok && v {
		return true
	}
	return sval(r["deleted_at"]) != ""
}

// TasktreeListCmd 读某主会话的任务树节点。
type TasktreeListCmd struct {
	DialogID      string
	TopSession    string
	Mode          string
	Shadow        bool
	IncludeClosed bool
}

// TasktreeList 读任务树节点原始行（DTO 整形留门面）。
func (c *Component) TasktreeList(cmd TasktreeListCmd) ([]store.Record, error) {
	if cmd.DialogID == "" {
		return nil, Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.TopSession == "" {
		return nil, Err(CodeInvalid, "top_session required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return nil, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	recs, _, err := sdb.Table(tasktreeTableFor(cmd.Shadow)).Query(store.Query{
		Where:   store.Record{"top_session": cmd.TopSession},
		OrderBy: "created_at",
	})
	if err != nil {
		return nil, Err(CodeBackend, "list tasktree: %v", err)
	}
	out := make([]store.Record, 0, len(recs))
	for _, r := range recs {
		if !cmd.IncludeClosed && closedRow(r) {
			continue
		}
		if cmd.Mode == "init" && sval(r["kind"]) != "dsl_job" && sval(r["status"]) != "running" {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// TasktreeTasksCmd 读任务快照列表（`SessionID` / `TopSession` 空 = 不过滤）。
type TasktreeTasksCmd struct {
	DialogID      string
	SessionID     string
	TopSession    string
	Shadow        bool
	IncludeClosed bool
}

// TasktreeTasks 读单库任务快照原始行（跨库聚合留门面）。
func (c *Component) TasktreeTasks(cmd TasktreeTasksCmd) ([]store.Record, error) {
	if cmd.DialogID == "" {
		return nil, Err(CodeDialogRequired, "dialog_id required")
	}
	where := store.Record{}
	if cmd.SessionID != "" {
		where["session_id"] = cmd.SessionID
	}
	if cmd.TopSession != "" {
		where["top_session"] = cmd.TopSession
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return nil, c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	recs, _, err := sdb.Table(tasktreeTableFor(cmd.Shadow)).Query(store.Query{Where: where, OrderBy: "created_at"})
	if err != nil {
		return nil, Err(CodeBackend, "task list: %v", err)
	}
	out := make([]store.Record, 0, len(recs))
	for _, r := range recs {
		if !cmd.IncludeClosed && closedRow(r) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// TasktreeUpsertCmd 节点幂等落库（`Rec` 由门面构造，含本次携带的列）。
type TasktreeUpsertCmd struct {
	DialogID string
	Shadow   bool
	ID       string
	Rec      store.Record
}

// tasktreeMergeKeys 是「本次未携带 → 保留旧值」的条件写入列（与数据面清单逐字一致）。
var tasktreeMergeKeys = []string{
	"closed", "deleted_at", "finished_at",
	"tool_call_id", "instance_id", "work_dir", "state",
	"args_digest", "result_digest", "exec_json", "started_at", "done_at",
	"return_kind", "return_inline", "return_file", "created_at",
	"loop_current", "loop_total", "return_size", "shadow", "steps",
}

// TasktreeUpsert 单事务 RMW（未携带列保留旧值；行不存在 → 新建）。
func (c *Component) TasktreeUpsert(cmd TasktreeUpsertCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.ID == "" {
		return Err(CodeInvalid, "task_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	if err := sdb.Table(tasktreeTableFor(cmd.Shadow)).UpdateIn(cmd.ID, func(cur store.Record) store.Record {
		for _, k := range tasktreeMergeKeys {
			if _, has := cmd.Rec[k]; !has {
				if v, hasOld := cur[k]; hasOld {
					cmd.Rec[k] = v
				}
			}
		}
		return cmd.Rec
	}); err != nil {
		return Err(CodeBackend, "写任务树: %v", err)
	}
	return nil
}

// TasktreeDeleteCmd 关闭任务（级联子树）。
type TasktreeDeleteCmd struct {
	DialogID string
	Shadow   bool
	NodeID   string
}

// TasktreeDelete 级联关闭/物理删除子树（错误聚合上报；不存在视为已删，幂等）。
func (c *Component) TasktreeDelete(cmd TasktreeDeleteCmd) error {
	if cmd.DialogID == "" {
		return Err(CodeDialogRequired, "dialog_id required")
	}
	if cmd.NodeID == "" {
		return Err(CodeInvalid, "node_id required")
	}
	sdb, release, err := c.store.ExistingDialog(cmd.DialogID)
	if err != nil {
		return c.mapOpenErr(err, cmd.DialogID)
	}
	defer release()
	t := sdb.Table(tasktreeTableFor(cmd.Shadow))

	// 主键 → node_id、node_id → 主键（单次全表扫描；替代数据面的 `_by_parent` 前缀索引）。
	nodeIDs := map[string]string{}
	nodePKs := map[string]string{}
	children := map[string][]string{} // 父 node_id → 子 node_id
	if err := t.ForEach(func(k string, rec store.Record) error {
		id := sval(rec["node_id"])
		if id == "" {
			id = k
		}
		nodeIDs[k] = id
		nodePKs[id] = k
		if parent := sval(rec["parent_node_id"]); parent != "" {
			children[parent] = append(children[parent], id)
		}
		return nil
	}); err != nil {
		return Err(CodeBackend, "扫描任务树: %v", err)
	}

	seen := map[string]bool{cmd.NodeID: true}
	toDelete := []string{cmd.NodeID}
	for i := 0; i < len(toDelete); i++ {
		for _, id := range children[toDelete[i]] {
			if seen[id] {
				continue
			}
			seen[id] = true
			toDelete = append(toDelete, id)
		}
	}

	if cmd.Shadow {
		var errs []error
		for _, id := range toDelete {
			if err := t.Delete(pkOfNode(nodePKs, id)); err != nil && !errors.Is(err, store.ErrNotFound) {
				errs = append(errs, fmt.Errorf("shadow delete %s: %w", id, err))
			}
		}
		return errors.Join(errs...)
	}

	now := c.nowStr()
	var errs []error
	for _, id := range toDelete {
		if err := t.UpdateIn(pkOfNode(nodePKs, id), func(rec store.Record) store.Record {
			if len(rec) == 0 {
				return nil
			}
			rec["closed"] = true
			rec["deleted_at"] = now
			rec["updated_at"] = now
			return rec
		}); err != nil {
			errs = append(errs, fmt.Errorf("close %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// pkOfNode 取 node_id 对应的真实桶主键（行主键可能 ≠ node_id；未映射 → 回落 node_id）。
func pkOfNode(nodePKs map[string]string, nodeID string) string {
	if pk, ok := nodePKs[nodeID]; ok {
		return pk
	}
	return nodeID
}
