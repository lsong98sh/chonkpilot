package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

// SANDBOX-WRITE-1 P6（方案 §9.1 / C8 / C9 / C16 / C18，2026-11-03）：数据能力端点。
//
// 契约：**插件 / 任务脚本不得直接打开 bbolt 库**（`<work_dir>/.chonkpilot/**/*.db`）。会话、配置、
// 知识库与自定义桶的读、写、**建桶**一律经本文件的方法由宿主完成；桥只做参数校验与转发，
// **不暴露任何库句柄 / 库文件路径**。
//
// 键空间隔离（`data.kv.*` / `data.bucket.*`）= **(插件 id, work_dir, user)**：
//   - 插件 id 由会话身份决定（`plugin.hello` 自报，调用方不可伪造）；
//   - `work_dir` 必填（不依赖「当前进程恰好属于谁」）；
//   - `user` 可选：缺省 = 当前 OS 用户；**显式跨用户 = 仅「历史记录读取」类放行**
//     （G-102，2026-11-03 用户拍板：`session.get` / `session.history` / `session.export`；
//     KV / 桶的读、写跨用户一律 `auth_required`），由宿主实现判定 + 审计。
//
// 与 MQ 消息面无关（UDS 方法面）；零新增 MQ 主题。
//
// G-104（数据能力端点二期，2026-11-03）：`data.kv.set` 增可选 `ttl_seconds`；
// 新增 `data.kv.del-prefix`（当前命名空间内前缀批量删除）与 `data.bucket.query`（只读桶内查询）。
const (
	methodDataKVGet       = "plugin/v1/data.kv.get"
	methodDataKVSet       = "plugin/v1/data.kv.set"
	methodDataKVDelete    = "plugin/v1/data.kv.del"
	methodDataKVList      = "plugin/v1/data.kv.list"
	methodDataKVDelPrefix = "plugin/v1/data.kv.del-prefix"

	methodDataBucketEnsure = "plugin/v1/data.bucket.ensure"
	methodDataBucketList   = "plugin/v1/data.bucket.list"
	methodDataBucketQuery  = "plugin/v1/data.bucket.query"

	methodPrjUsersList  = "plugin/v1/prj.users.list"
	methodSessionExport = "plugin/v1/session.export"
)

// MaxKVValueBytes 是单个 KV 值的**硬上限**（序列化后的 JSON 字节数）。
// 超限 → `value_too_large`（明确拒绝，**不截断**）。
const MaxKVValueBytes = 64 << 10

// DefaultKVListLimit / MaxKVListLimit 是 `data.kv.list` 的缺省 / 上限条数。
const (
	DefaultKVListLimit = 100
	MaxKVListLimit     = 1000
)

// G-104（数据能力端点二期，2026-11-03）：`data.bucket.query` 的缺省 / 上限条数。
const (
	DefaultBucketQueryLimit = 50
	MaxBucketQueryLimit     = 500
)

// dataNamePattern 是 KV 键 / 桶名允许的字符集（`[A-Za-z0-9._-]`，1..64）。
// 同一规则在宿主实现侧再校验一次（防绕过桥直连的实现被误用）。
var dataNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// BucketInfo 是一个自定义数据桶的**元数据**（不含路径 / 句柄）。
type BucketInfo struct {
	Name      string `json:"name"`
	CreatedAt string `json:"created_at,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
}

// BucketRecord 是自定义桶里的一条**有序记录**（G-104 最小化形状定义）：
//
//		桶 = `<桶目录>/records.jsonl`（一行一条 JSON，追加写）
//		每条记录 = {id, key?, value, created_at?}
//
//	  - `id`：记录标识（字符串，调用方自行保证唯一；查询结果原样返回）；
//	  - `key`：可选分组键（`data.bucket.query` 的 `prefix` 过滤优先作用于它；缺省时退回 `id`）；
//	  - `value`：任意 JSON（与 KV 同口径，建议 ≤ 64 KiB）；
//	  - `created_at`：追加时间（RFC3339，可选）。
//
// 本轮只提供**只读**查询；记录写入由后续能力 / 宿主侧产物按该形状追加。
type BucketRecord struct {
	ID        string          `json:"id"`
	Key       string          `json:"key,omitempty"`
	Value     json.RawMessage `json:"value"`
	CreatedAt string          `json:"created_at,omitempty"`
}

// BucketQueryRequest 是 `plugin/v1/data.bucket.query` 的宿主实现入参。
type BucketQueryRequest struct {
	PluginID string
	WorkDir  string
	User     string
	Bucket   string
	// Prefix 记录前缀过滤（空 = 不过滤）；匹配 `key`（空则 `id`）。
	Prefix string
	Limit  int
	Offset int
}

// BucketQueryResult 是 `plugin/v1/data.bucket.query` 的宿主实现出参。
type BucketQueryResult struct {
	// Items 当前分页的记录（总在前 = 文件追加顺序）。
	Items []BucketRecord
	// Total 命中 Prefix 的**总条数**（分页前）。
	Total int
}

// PrjUser 是某 work_dir 下的一个用户（C16：只有身份与基础元数据，**不含任何会话内容**）。
type PrjUser struct {
	// User 用户标识（= `<work_dir>/.chonkpilot/users/<user>` 的目录名）。
	User string `json:"user"`
	// DBPresent 该用户的 prjusr 主库是否存在（只 stat，不打开）。
	DBPresent bool `json:"db_present"`
	// DialogCount 该用户 `dialogs/` 下的对话库个数（只数文件，不读内容）。
	DialogCount int `json:"dialog_count"`
	// LastActive 最近活动时间（库文件 mtime，RFC3339；未知 = 空）。
	LastActive string `json:"last_active,omitempty"`
}

// SessionExportRequest 是 `plugin/v1/session.export` 的宿主实现入参。
type SessionExportRequest struct {
	PluginID  string
	WorkDir   string
	User      string
	SessionID string
}

// PluginDataHooks 是数据能力端点的宿主实现（方案 §9.1）。
//
// nil 字段 = 该能力不可用（桥回 `method_not_found`）；宿主实现承担：
//   - 用户解析（缺省 = 当前 OS 用户）与**跨用户授权矩阵**（G-102：仅历史记录读取类放行）；
//   - 键空间隔离 `(插件 id, work_dir, user)`；
//   - 大小上限判定（`MaxKVValueBytes`，超限明确拒绝）；
//   - **授权与审计**（跨用户读 / 导出 / 建桶一律落审计）。
//
// 返回 `*Error`（如 `auth_required`）时桥原样透传错误码；其它错误按 `internal` 包装。
type PluginDataHooks struct {
	KVGet func(pluginID, workDir, user, key string) (value json.RawMessage, found bool, err error)
	// KVSet 的 ttlSeconds：>0 = 相对当前时间的存活秒数（到期后按不存在处理）；0 = 永不过期。
	KVSet    func(pluginID, workDir, user, key string, value json.RawMessage, ttlSeconds int64) error
	KVDelete func(pluginID, workDir, user, key string) (deleted bool, err error)
	KVList   func(pluginID, workDir, user, prefix string, limit int) (keys []string, err error)
	// KVDeletePrefix 删除**当前 (插件 id, work_dir, user) 命名空间内**匹配前缀的键，返回删除条数。
	// 空前缀必须由实现侧拒绝（防误删全量）。
	KVDeletePrefix func(pluginID, workDir, user, prefix string) (deleted int, err error)

	BucketEnsure func(pluginID, workDir, user, name string) (bucket BucketInfo, created bool, err error)
	BucketList   func(pluginID, workDir, user string) (buckets []BucketInfo, err error)
	// BucketQuery 桶内查询（只读；分页 + 可选前缀过滤）。桶不存在 → `not_found`。
	BucketQuery func(req BucketQueryRequest) (BucketQueryResult, error)

	// PrjUsersList 枚举某 work_dir 的用户（C16：只返回身份与基础元数据，**不读会话内容**）。
	// pluginID 供宿主写审计（谁枚举了项目用户）。
	PrjUsersList func(pluginID, workDir string) (users []PrjUser, err error)

	// SessionExport 会话只读导出（G-103，2026-11-03）：导出该会话完整 JSON
	// （会话元信息 + turns 含各自 messages）**内联返回**（不落文件）。`user` 缺省 = 当前 OS
	// 用户；显式跨用户属「历史记录读取」→ 宿主按 G-102 矩阵放行并写审计。
	SessionExport func(req SessionExportRequest) (any, error)
}

// wrapHookErr 保留宿主实现返回的稳定错误码（如 `auth_required`），其余按 internal 包装。
func wrapHookErr(err error) error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: CodeInternal, Msg: err.Error()}
}

// ── 请求解析 ─────────────────────────────

type dataScopeArgs struct {
	WorkDir string `json:"work_dir"`
	// User 显式目标用户；空 = 当前 OS 用户（由宿主解析）。
	User string `json:"user"`
}

type kvRequest struct {
	dataScopeArgs
	Key    string          `json:"key"`
	Prefix string          `json:"prefix"`
	Limit  int             `json:"limit"`
	Value  json.RawMessage `json:"value"`
	// TTLSeconds 可选存活秒数：>0 生效；缺省 / 0 = 永不过期；负数 → args_invalid。
	TTLSeconds int64 `json:"ttl_seconds"`
}

type bucketRequest struct {
	dataScopeArgs
	Name string `json:"name"`
}

// bucketQueryArgs 是 `data.bucket.query` 入参（分页 + 可选前缀过滤）。
type bucketQueryArgs struct {
	dataScopeArgs
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

type usersListRequest struct {
	WorkDir string `json:"work_dir"`
}

type sessionExportArgs struct {
	WorkDir   string `json:"work_dir"`
	User      string `json:"user"`
	SessionID string `json:"session_id"`
}

// parseKVRequest 解析并校验 `data.kv.*` 入参（work_dir 必填、key 字符集、value 大小、ttl）。
// needPrefix = true 时 prefix **必填且非空**（`data.kv.del-prefix` 防误删全量）。
func parseKVRequest(method string, args json.RawMessage, needKey, needValue, needPrefix bool) (kvRequest, error) {
	var in kvRequest
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return in, errf(CodeArgsInvalid, "%s: 参数解析失败", method)
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	if in.WorkDir == "" {
		return in, errf(CodeArgsInvalid, "%s: work_dir 必填", method)
	}
	in.User = strings.TrimSpace(in.User)
	in.Key = strings.TrimSpace(in.Key)
	in.Prefix = strings.TrimSpace(in.Prefix)
	if needKey {
		if in.Key == "" {
			return in, errf(CodeArgsInvalid, "%s: key 必填", method)
		}
		if !dataNamePattern.MatchString(in.Key) {
			return in, errf(CodeArgsInvalid, "%s: key 只允许 [A-Za-z0-9._-]{1,64}", method)
		}
	}
	if needPrefix && in.Prefix == "" {
		return in, errf(CodeArgsInvalid, "%s: prefix 必填且不能为空（防误删全量）", method)
	}
	if in.Prefix != "" && !dataNamePattern.MatchString(in.Prefix) {
		return in, errf(CodeArgsInvalid, "%s: prefix 只允许 [A-Za-z0-9._-]{1,64}", method)
	}
	if in.Limit <= 0 {
		in.Limit = DefaultKVListLimit
	}
	if in.Limit > MaxKVListLimit {
		in.Limit = MaxKVListLimit
	}
	if in.TTLSeconds < 0 {
		return in, errf(CodeArgsInvalid, "%s: ttl_seconds 必须 > 0（缺省 / 0 = 永不过期）", method)
	}
	if needValue {
		if len(in.Value) == 0 {
			return in, errf(CodeArgsInvalid, "%s: value 必填（null 请显式写 null）", method)
		}
		if len(in.Value) > MaxKVValueBytes {
			return in, errf(CodeValueTooLarge, "%s: value %d 字节超过上限 %d（不截断，请自行拆分）",
				method, len(in.Value), MaxKVValueBytes)
		}
	}
	return in, nil
}

func parseBucketRequest(method string, args json.RawMessage, needName bool) (bucketRequest, error) {
	var in bucketRequest
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return in, errf(CodeArgsInvalid, "%s: 参数解析失败", method)
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	if in.WorkDir == "" {
		return in, errf(CodeArgsInvalid, "%s: work_dir 必填", method)
	}
	in.User = strings.TrimSpace(in.User)
	in.Name = strings.TrimSpace(in.Name)
	if needName {
		if in.Name == "" {
			return in, errf(CodeArgsInvalid, "%s: name 必填", method)
		}
		if !dataNamePattern.MatchString(in.Name) {
			return in, errf(CodeArgsInvalid, "%s: name 只允许 [A-Za-z0-9._-]{1,64}", method)
		}
	}
	return in, nil
}

// ── data.kv.* ───────────────────────────

func (s *Server) handleDataKVGet(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseKVRequest(methodDataKVGet, args, true, false, false)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.KVGet == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件键值存储")
	}
	raw, found, err := h.KVGet(sess.PluginID(), in.WorkDir, in.User, in.Key)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	out := map[string]any{"found": found, "key": in.Key}
	if found {
		var v any
		if len(raw) > 0 {
			if json.Unmarshal(raw, &v) != nil {
				v = string(raw)
			}
		}
		out["value"] = v
	}
	return out, nil
}

func (s *Server) handleDataKVSet(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseKVRequest(methodDataKVSet, args, true, true, false)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.KVSet == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件键值存储")
	}
	if err := h.KVSet(sess.PluginID(), in.WorkDir, in.User, in.Key, in.Value, in.TTLSeconds); err != nil {
		return nil, wrapHookErr(err)
	}
	out := map[string]any{"ok": true, "key": in.Key, "size": len(in.Value)}
	if in.TTLSeconds > 0 {
		out["ttl_seconds"] = in.TTLSeconds
	}
	return out, nil
}

func (s *Server) handleDataKVDelete(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseKVRequest(methodDataKVDelete, args, true, false, false)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.KVDelete == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件键值存储")
	}
	deleted, err := h.KVDelete(sess.PluginID(), in.WorkDir, in.User, in.Key)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	return map[string]any{"ok": true, "key": in.Key, "deleted": deleted}, nil
}

func (s *Server) handleDataKVList(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseKVRequest(methodDataKVList, args, false, false, false)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.KVList == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件键值存储")
	}
	keys, err := h.KVList(sess.PluginID(), in.WorkDir, in.User, in.Prefix, in.Limit)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	if keys == nil {
		keys = []string{}
	}
	return map[string]any{"keys": keys, "count": len(keys)}, nil
}

// handleDataKVDelPrefix 前缀批量删除（G-104）：只作用于**当前 (插件 id, work_dir, user)**
// 命名空间；prefix 必填非空（空前缀 = 明确拒绝，防误删全量）。
func (s *Server) handleDataKVDelPrefix(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseKVRequest(methodDataKVDelPrefix, args, false, false, true)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.KVDeletePrefix == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件键值存储")
	}
	deleted, err := h.KVDeletePrefix(sess.PluginID(), in.WorkDir, in.User, in.Prefix)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	return map[string]any{"ok": true, "prefix": in.Prefix, "deleted": deleted}, nil
}

// ── data.bucket.* ───────────────────────

func (s *Server) handleDataBucketEnsure(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseBucketRequest(methodDataBucketEnsure, args, true)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.BucketEnsure == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件数据桶")
	}
	b, created, err := h.BucketEnsure(sess.PluginID(), in.WorkDir, in.User, in.Name)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	return map[string]any{"ok": true, "bucket": b, "created": created}, nil
}

func (s *Server) handleDataBucketList(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	in, err := parseBucketRequest(methodDataBucketList, args, false)
	if err != nil {
		return nil, err
	}
	h := s.pluginHooks().Data
	if h.BucketList == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件数据桶")
	}
	buckets, err := h.BucketList(sess.PluginID(), in.WorkDir, in.User)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	if buckets == nil {
		buckets = []BucketInfo{}
	}
	return map[string]any{"buckets": buckets, "count": len(buckets)}, nil
}

// handleDataBucketQuery 桶内查询（G-104）：只读、分页 + 可选前缀过滤。
// limit 缺省 50 / 上限 500；offset 负数按 0；桶不存在 → `not_found`。
func (s *Server) handleDataBucketQuery(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	var in bucketQueryArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "%s: 参数解析失败", methodDataBucketQuery)
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	in.User = strings.TrimSpace(in.User)
	in.Name = strings.TrimSpace(in.Name)
	in.Prefix = strings.TrimSpace(in.Prefix)
	if in.WorkDir == "" {
		return nil, errf(CodeArgsInvalid, "%s: work_dir 必填", methodDataBucketQuery)
	}
	if in.Name == "" {
		return nil, errf(CodeArgsInvalid, "%s: name 必填", methodDataBucketQuery)
	}
	if !dataNamePattern.MatchString(in.Name) {
		return nil, errf(CodeArgsInvalid, "%s: name 只允许 [A-Za-z0-9._-]{1,64}", methodDataBucketQuery)
	}
	if in.Limit <= 0 {
		in.Limit = DefaultBucketQueryLimit
	}
	if in.Limit > MaxBucketQueryLimit {
		in.Limit = MaxBucketQueryLimit
	}
	if in.Offset < 0 {
		in.Offset = 0
	}
	h := s.pluginHooks().Data
	if h.BucketQuery == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用插件数据桶")
	}
	res, err := h.BucketQuery(BucketQueryRequest{
		PluginID: sess.PluginID(),
		WorkDir:  in.WorkDir,
		User:     in.User,
		Bucket:   in.Name,
		Prefix:   in.Prefix,
		Limit:    in.Limit,
		Offset:   in.Offset,
	})
	if err != nil {
		return nil, wrapHookErr(err)
	}
	items := res.Items
	if items == nil {
		items = []BucketRecord{}
	}
	return map[string]any{"items": items, "total": res.Total}, nil
}

// ── prj.users.list ──────────────────────

func (s *Server) handlePrjUsersList(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	var in usersListRequest
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "prj.users.list: 参数解析失败")
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	if in.WorkDir == "" {
		return nil, errf(CodeArgsInvalid, "prj.users.list: work_dir 必填")
	}
	h := s.pluginHooks().Data
	if h.PrjUsersList == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用项目用户枚举")
	}
	users, err := h.PrjUsersList(sess.PluginID(), in.WorkDir)
	if err != nil {
		return nil, wrapHookErr(err)
	}
	if users == nil {
		users = []PrjUser{}
	}
	return map[string]any{"work_dir": in.WorkDir, "users": users, "count": len(users)}, nil
}

// ── session.export ──────────────────────

func (s *Server) handleSessionExport(_ context.Context, sess *Session, args json.RawMessage) (any, error) {
	var in sessionExportArgs
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "session.export: 参数解析失败")
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	in.User = strings.TrimSpace(in.User)
	in.SessionID = strings.TrimSpace(in.SessionID)
	if in.WorkDir == "" {
		return nil, errf(CodeArgsInvalid, "session.export: work_dir 必填")
	}
	if in.SessionID == "" {
		return nil, errf(CodeArgsInvalid, "session.export: session_id 必填")
	}
	// user 可选（G-103）：空 = 当前 OS 用户（宿主解析）；显式跨用户属历史记录读取，
	// 由宿主按 G-102 矩阵判定（放行 + 审计）。
	h := s.pluginHooks().Data
	if h.SessionExport == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用会话导出")
	}
	res, err := h.SessionExport(SessionExportRequest{
		PluginID:  sess.PluginID(),
		WorkDir:   in.WorkDir,
		User:      in.User,
		SessionID: in.SessionID,
	})
	if err != nil {
		return nil, wrapHookErr(err)
	}
	return map[string]any{"ok": true, "export": res}, nil
}
