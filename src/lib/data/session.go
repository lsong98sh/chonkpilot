// session.go —— **对话库**（SESSION-COMP-1：一树一库）。
//
// 布局（唯一）：
//
//	<prjusr>/dialogs/dialog-<hex(dialog_id)>.db   —— 一库 = 一棵会话树
//
// prjusr 只保留对话目录（`dialogs` 表）。旧布局（`sessions/<hex(session_id)>/chonkpilot.db`
// 每主会话一库）已随 DATA-OPT-1 ② 整体退场，不再有打开/删除原语。
//
// 连接策略：按路径缓存 + 引用计数（与 prj/usr 一致）；对话库**短开**（配对 release），
// 避免按对话堆积 fd。文件名 = hex(id)，天然规避路径穿越。
package data

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ensureDialogCatalog 在合库模式为「新建/打开」的 dialog 补一条 catalog 标记行（root scope）。
// 合库没有 per-dialog 文件，OpenExistingDialog 靠该标记区分「空对话」与「不存在的对话」。
func ensureDialogCatalog(prjUsrDBPath, dialogID string) {
	cat, release, err := openSharedLayer(prjUsrDBPath, LayerPrjUsr, Scope{})
	if err != nil {
		return
	}
	defer release()
	rec := Record{
		"dialog_id": dialogID,
		"file":      DialogFileName(dialogID),
		"title":     dialogID,
		"kind":      "main",
		"updated_at": time.Now().UTC().Format(RFC3339FixedNano),
	}
	if err := cat.Table("dialogs").Insert(dialogID, rec); err != nil && !errors.Is(err, ErrExists) {
		// catalog 是可重建索引；失败不阻断对话读写（启动对账会补齐）。
		return
	}
}

// OpenDialog 打开某对话的库文件（一树一库；短开：调用方必须配对 release）。
//
// SQL 合库模式：路径改为 prjusr 主库（同一用户一个文件），scope_key = dialog:<id>；
// SQL 分库模式：保持一树一库路径。bbolt 模式：行为不变。
func OpenDialog(prjUsrDBPath, dialogID string) (*DB, func(), error) {
	if dialogID == "" {
		return nil, nil, fmt.Errorf("data: dialog_id required")
	}
	path := DialogDBPath(prjUsrDBPath, dialogID)
	merged := IsSQLMerged()
	if merged {
		path = prjUsrDBPath
	}
	db, release, err := openSharedLayer(path, LayerDialog, Scope{Layer: LayerDialog, DialogID: dialogID})
	if err != nil {
		return nil, nil, err
	}
	// 合库：只有「全新空对话」才补 catalog 标记（有内容/已有目录行时不写，避免掩盖
	// Reconcile 的「文件在、行缺失 → 补行」语义）。
	if merged && db.sql != nil && !db.sql.dialogExists(Scope{DialogID: dialogID}.Key(), dialogID) {
		ensureDialogCatalog(prjUsrDBPath, dialogID)
	}
	return db, release, nil
}

// DeleteDialog 删除对话库文件（幂等）。
//
// 安全守卫：只允许删 `.../dialogs/dialog-*.db`（防止路径拼接失误扩大删除范围）。
// 目录行（prjusr `dialogs` 表）由调用方先删 / 后删均可。
//
// SQL 合库模式：不删文件，删除该 dialog scope 在全部表中的行；SQL 分库模式：删文件 + WAL sidecar。
func DeleteDialog(prjUsrDBPath, dialogID string) error {
	if dialogID == "" {
		return nil
	}
	if sqlDriverEnabled() {
		if sqlMode() == "merged" {
			db, release, err := openSharedLayer(prjUsrDBPath, LayerDialog, Scope{Layer: LayerDialog, DialogID: dialogID})
			if err != nil {
				return err
			}
			defer release()
			if db.sql == nil {
				return fmt.Errorf("data: delete dialog %s: sql backend not initialized", dialogID)
			}
			if err := db.sql.deleteScope(Scope{Layer: LayerDialog, DialogID: dialogID}.Key()); err != nil {
				return err
			}
			// 目录标记行（root scope）也删除；否则 OpenExistingDialog 会把已删对话当成「空对话」。
			if cat, rel, err := openSharedLayer(prjUsrDBPath, LayerPrjUsr, Scope{}); err == nil {
				_ = cat.Table("dialogs").Delete(dialogID)
				rel()
			}
			return nil
		}
		path := DialogDBPath(prjUsrDBPath, dialogID)
		if filepath.Base(filepath.Dir(path)) != "dialogs" {
			return fmt.Errorf("data: 拒绝删除非对话库文件 %s", path)
		}
		closeSharedPath(path)
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	path := DialogDBPath(prjUsrDBPath, dialogID)
	if filepath.Base(filepath.Dir(path)) != "dialogs" {
		return fmt.Errorf("data: 拒绝删除非对话库文件 %s", path)
	}
	closeSharedPath(path)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// closeSharedPath 强制关闭某路径的缓存连接（仅用于「要删文件」的场景；正常读写走 release）。
func closeSharedPath(path string) {
	storeMu.Lock()
	s := shared[path]
	delete(shared, path)
	storeMu.Unlock()
	if s != nil {
		_ = s.db.Close()
	}
}
