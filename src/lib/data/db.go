// Package data 是统一数据层（对齐 12-数据层）：
// 三级 chonkpilot.db（usr/prj/prjusr）+ 通用 Table DAO（类 Hibernate）。
// 系统级不落库（随发布资源 + embed 常量，见 12-数据层）。
// 引擎 bbolt（纯 Go、单文件、无 CGO）。
package data

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/paths"
	wslayout "github.com/chonkpilot/chonkpilot-workspace/layout"
	bolt "go.etcd.io/bbolt"
)

// BoltOpenTimeout 是打开 chonkpilot.db（含 auth 库）的锁等待上限（bbolt 单文件排他锁）。
// Timeout=0（默认 nil）= 无限等待 → 库被另一进程长持时 CLI/GUI 会静默挂起；显式超时
// 使冲突**快速失败、报错可见**（D-45：GUI × CLI 并发访问同一项目库的第一道兜底，
// 形态级占用校验见 prjusr 单例锁（`<workDir>/.chonkpilot/chonkpilot.lock`）。
const BoltOpenTimeout = 3 * time.Second

// Layer 是数据层标识（v6：三级同构；系统级无库）。
type Layer string

const (
	LayerUsr    Layer = "usr"    // 用户（~/.chonkpilot）
	LayerPrj    Layer = "prj"    // 项目（<workdir>/.chonkpilot，团队共享）
	LayerPrjUsr Layer = "prjusr" // 项目用户（<workDir>/.chonkpilot/users/<用户名>，本机本项目；配置 + 对话目录 + 进度/名册表）
	LayerDialog Layer = "dialog" // 对话库（SESSION-COMP-1 P0）：一树一库（<prjusr>/dialogs/dialog-<hex(dialog_id)>.db）
)

// DB 是一层 chonkpilot.db。
type DB struct {
	path  string
	layer Layer
	b     *bolt.DB
	sql   *sqlDB
	scope Scope
}

// Open 打开/创建一层 chonkpilot.db（建桶）。
func Open(path string) (*DB, error) {
	return OpenLayer(path, "")
}

// OpenLayer 指定层打开（层标识决定**按层建桶**；空层 = 并集，见 bucketsFor）。
// 无版本迁移：库结构 = bucketsFor 直建（缺失即建，幂等）。
func OpenLayer(path string, layer Layer) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if sqlDriverEnabled() {
		s, err := openSQL(path, layer)
		if err != nil {
			return nil, err
		}
		return &DB{path: path, layer: layer, sql: s, scope: Scope{Layer: layer}}, nil
	}
	b, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: BoltOpenTimeout})
	if err != nil {
		return nil, err
	}
	db := &DB{path: path, layer: layer, b: b}
	err = b.Update(func(tx *bolt.Tx) error {
		return ensureLayerBuckets(tx, layer)
	})
	if err != nil {
		b.Close()
		return nil, err
	}
	return db, nil
}

// Table 返回表（桶）句柄。
func (db *DB) Table(name string) *Table {
	return &Table{db: db, name: name}
}

// HasBucket 报告桶是否已存在（只读；诊断与测试用）。
func (db *DB) HasBucket(name string) bool {
	if db.sql != nil {
		return db.sql.hasTable(name)
	}
	found := false
	_ = db.b.View(func(tx *bolt.Tx) error {
		found = tx.Bucket([]byte(name)) != nil
		return nil
	})
	return found
}

// Layer 返回层标识。
func (db *DB) Layer() Layer { return db.layer }

// Path 返回 db 文件路径。
func (db *DB) Path() string { return db.path }

// Close 关闭 db。
func (db *DB) Close() error {
	if db.sql != nil {
		return db.sql.close()
	}
	return db.b.Close()
}

// scopeKey 返回本连接使用的 SQL scope_key。
//
// 分库模式（默认）：物理文件已是隔离单位，行统一用 "root"，使「复制库/fork」无需重写 scope；
// 合库模式：按 Scope 区分（dialog/plugin/user/project）。bbolt 不使用。
func (db *DB) scopeKey() string {
	if db.sql != nil && sqlMode() != "merged" {
		return "root"
	}
	return db.scope.Key()
}

// IsSQL 报告当前 DB 是否由 SQL backend 提供（供上层缓存/诊断分派）。
func (db *DB) IsSQL() bool { return db != nil && db.sql != nil }

// withScope 返回共享同一 backend、但绑定不同逻辑 scope 的轻量句柄（仅 SQL 合库模式需要）。
// bbolt 的物理库本身就是隔离单位，直接返回原句柄。
func (db *DB) withScope(s Scope) *DB {
	if db.sql == nil || db.scope == s {
		return db
	}
	cp := *db
	cp.scope = s
	return &cp
}

// ensureBucket 事务内确保桶存在。
func ensureBucket(tx *bolt.Tx, name string) error {
	_, err := tx.CreateBucketIfNotExists([]byte(name))
	return err
}

// ─── 三级路径（12-数据层）────────────────────────

// 测试隔离用覆盖值（nil / 空串 = 走 os.UserHomeDir）。用 atomic.Pointer 保护：
// SetDataHome 可能在**运行期**被调用（persist.New 注入 UsrPath、CLI 数据根准备 prepareTemp/Custom），
// 而 UserPath/DataRoot 被任意 goroutine 并发读取 —— 无同步的包级 string 读写会构成数据竞争。
var (
	userPathOverride atomic.Pointer[string]
	dataRootOverride atomic.Pointer[string]
)

// SetDataHome 重定位数据主目录的 usr 主库路径与 prjusr 数据根（**默认 = ~/.chonkpilot**；
// 传空恢复默认）。用途：测试隔离（避免污染用户配置）、便携/dev 部署的自定义数据主目录。
// 并发安全：覆盖值经 atomic 写；读侧（UserPath/DataRoot）无锁原子读，可在运行期安全调用。
func SetDataHome(usrPath, dataRoot string) {
	userPathOverride.Store(&usrPath)
	dataRootOverride.Store(&dataRoot)
	// prjusr 根的唯一算法在 workspace/layout（PM）；此处只做转发，避免两处口径漂移。
	wslayout.SetUsrRootOverride(dataRoot)
}

// UserPath 返回 usr 层 db 路径：~/.chonkpilot/chonkpilot.db。
func UserPath() string {
	if p := userPathOverride.Load(); p != nil && *p != "" {
		return *p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".chonkpilot", "chonkpilot.db")
}

// DataRoot 返回项目用户级数据根：~/.chonkpilot/data。
func DataRoot() string {
	if p := dataRootOverride.Load(); p != nil && *p != "" {
		return *p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".chonkpilot", "data")
}

// UserDirName 返回当前 OS 用户目录名（`C:\Users\13661` → `13661`），用作 `users/<name>`。
// 唯一实现 = workspace/layout.UserDirName（PM 的物理布局）。
func UserDirName() string {
	return wslayout.UserDirName()
}

// PrjUsrPath 返回某工作目录的 prjusr **数据根目录**（非库文件所在目录）：
//
//	dataDir 非空 → <dataDir>（临时 / 覆盖形态，与 prj 同根）
//	dataDir 为空 → <workDir>/.chonkpilot/users/<OS 用户名>
//
// 数据随项目目录走：复制工作目录即分叉全部用户历史（49 DATAROOT-1）。
// `SetDataHome` 的 dataRoot 覆盖（测试隔离 / 便携部署）优先于 `<workDir>/.chonkpilot`。
func PrjUsrPath(workDir, dataDir string) string {
	// 唯一算法 = workspace/layout.Of（PM）；data 只做转发，避免两处口径漂移。
	return wslayout.Of(workDir, dataDir).PrjUsrDir
}

// PrjUsrDBPath 返回某工作目录的 prjusr 主库文件路径：
// dataDir 非空 → 与 prj 同库（`ProjectPath`）；否则 `<PrjUsrPath>/chonkpilot.db`。
func PrjUsrDBPath(workDir, dataDir string) string {
	if dataDir != "" {
		return ProjectPath(workDir, dataDir)
	}
	return filepath.Join(PrjUsrPath(workDir, ""), "chonkpilot.db")
}

// DialogDBPath 返回某对话（**一树一库**，SESSION-COMP-1 P0）的库文件路径：
//
//	<prjusr 目录>/dialogs/dialog-<hex(dialog_id)>.db
//
// 文件名（非子目录）承载 hex(dialog_id)，一库装整棵会话树（主 session + 全部子会话）。
func DialogDBPath(prjUsrDBPath, dialogID string) string {
	// SQL 合库模式：没有 per-dialog 文件；返回共享用户库路径（调用方 os.Stat/诊断不会误判缺失）。
	if IsSQLMerged() {
		return prjUsrDBPath
	}
	return filepath.Join(filepath.Dir(prjUsrDBPath), "dialogs", "dialog-"+hex.EncodeToString([]byte(dialogID))+".db")
}

// ProjectPath 返回 prj 主库路径（12-数据层）：
//
//	dataDir 非空（CLI 临时目录形态）→ <dataDir>/chonkpilot.db
//	dataDir 为空（常规形态）        → <workDir>/.chonkpilot/chonkpilot.db
func ProjectPath(workDir, dataDir string) string {
	if dataDir != "" {
		return filepath.Join(paths.ResolveDir(dataDir, workDir), "chonkpilot.db")
	}
	return filepath.Join(workDir, ".chonkpilot", "chonkpilot.db")
}

// PrjUsrDir 返回某项目的 prjusr **数据根目录**（非库文件所在目录；12-数据层 §3）。
// 等价于 [PrjUsrPath]；保留 (string, error) 签名供既有调用方复用。
//
// 用途（[24 §3.2] MW-8）：个人运行态的**非库文件** —— 日志 `logs/`、附件/截图
// `tmp/uploads/`、fileserver 白名单 —— 一律按本函数解析。**不可**用
// `<workDir>/.chonkpilot`（那是 data-dir 访问器语义 = **prj** 数据根，见 24 §3 实施注意）。
func PrjUsrDir(workDir, dataDir string) (string, error) {
	return PrjUsrPath(workDir, dataDir), nil
}
