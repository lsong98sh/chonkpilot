package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestDataMethodsRegistered：P6 数据能力端点必须全部由桥注册（否则插件拿到 method_not_found）。
func TestDataMethodsRegistered(t *testing.T) {
	s := New(Options{})
	want := []string{
		"plugin/v1/data.kv.get", "plugin/v1/data.kv.set", "plugin/v1/data.kv.del", "plugin/v1/data.kv.list",
		"plugin/v1/data.kv.del-prefix",
		"plugin/v1/data.bucket.ensure", "plugin/v1/data.bucket.list", "plugin/v1/data.bucket.query",
		"plugin/v1/prj.users.list", "plugin/v1/session.export",
	}
	methods := map[string]bool{}
	for _, m := range s.Registry().Methods() {
		methods[m] = true
	}
	for _, m := range want {
		if !methods[m] {
			t.Errorf("未注册方法 %s", m)
		}
	}
}

// TestDataKVArgsValidation：入参校验在桥完成 —— work_dir / key 必填且字符集受限；value 超限明确拒绝。
func TestDataKVArgsValidation(t *testing.T) {
	s := New(Options{})
	sess := &Session{pluginID: "p1"}
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		KVGet: func(string, string, string, string) (json.RawMessage, bool, error) { return nil, false, nil },
		KVSet: func(string, string, string, string, json.RawMessage, int64) error { return nil },
	}})

	cases := []struct {
		name string
		h    Handler
		args string
		code string
	}{
		{"缺 work_dir", s.handleDataKVGet, `{"key":"k"}`, CodeArgsInvalid},
		{"缺 key", s.handleDataKVGet, `{"work_dir":"E:\\p"}`, CodeArgsInvalid},
		{"key 非法字符", s.handleDataKVGet, `{"work_dir":"E:\\p","key":"a/b"}`, CodeArgsInvalid},
		{"kv.set 缺 value", s.handleDataKVSet, `{"work_dir":"E:\\p","key":"k"}`, CodeArgsInvalid},
		{"kv.set ttl 负数", s.handleDataKVSet, `{"work_dir":"E:\\p","key":"k","value":1,"ttl_seconds":-1}`, CodeArgsInvalid},
		{"kv.del-prefix 缺 prefix", s.handleDataKVDelPrefix, `{"work_dir":"E:\\p"}`, CodeArgsInvalid},
		{"kv.del-prefix 空 prefix", s.handleDataKVDelPrefix, `{"work_dir":"E:\\p","prefix":"  "}`, CodeArgsInvalid},
		{"kv.del-prefix prefix 非法", s.handleDataKVDelPrefix, `{"work_dir":"E:\\p","prefix":"a/b"}`, CodeArgsInvalid},
		{"bucket.query 缺 name", s.handleDataBucketQuery, `{"work_dir":"E:\\p"}`, CodeArgsInvalid},
		{"bucket.query name 非法", s.handleDataBucketQuery, `{"work_dir":"E:\\p","name":"a/b"}`, CodeArgsInvalid},
	}
	for _, c := range cases {
		_, err := c.h(context.Background(), sess, json.RawMessage(c.args))
		if err == nil || codeOf(err) != c.code {
			t.Errorf("%s: err=%v code=%s want=%s", c.name, err, codeOf(err), c.code)
		}
	}

	// 超限：MaxKVValueBytes + 1 字节 → value_too_large（不截断）。
	big, _ := json.Marshal(strings.Repeat("x", MaxKVValueBytes))
	args, _ := json.Marshal(map[string]any{"work_dir": `E:\p`, "key": "k", "value": json.RawMessage(big)})
	if _, err := s.handleDataKVSet(context.Background(), sess, args); err == nil || codeOf(err) != CodeValueTooLarge {
		t.Fatalf("超限应回 value_too_large: err=%v", err)
	}
}

// TestDataHooksNotInjected：宿未注入实现 → method_not_found（不静默成功）。
func TestDataHooksNotInjected(t *testing.T) {
	s := New(Options{})
	sess := &Session{pluginID: "p1"}
	cases := []struct {
		name string
		h    Handler
		args string
	}{
		{"kv.get", s.handleDataKVGet, `{"work_dir":"E:\\p","key":"k"}`},
		{"kv.del-prefix", s.handleDataKVDelPrefix, `{"work_dir":"E:\\p","prefix":"a-"}`},
		{"bucket.list", s.handleDataBucketList, `{"work_dir":"E:\\p"}`},
		{"bucket.query", s.handleDataBucketQuery, `{"work_dir":"E:\\p","name":"kb"}`},
		{"prj.users.list", s.handlePrjUsersList, `{"work_dir":"E:\\p"}`},
		{"session.export", s.handleSessionExport, `{"work_dir":"E:\\p","user":"u1","session_id":"s1"}`},
	}
	for _, c := range cases {
		if _, err := c.h(context.Background(), sess, json.RawMessage(c.args)); err == nil || codeOf(err) != CodeMethodNotFound {
			t.Errorf("%s: err=%v code=%s", c.name, err, codeOf(err))
		}
	}
}

// TestDataKVPassesPluginIdentity：插件 id 由会话身份决定（不接受调用方入参伪造），
// user 缺省为空串（由宿主解析当前 OS 用户）。
func TestDataKVPassesPluginIdentity(t *testing.T) {
	var gotPlugin, gotWorkDir, gotUser, gotKey string
	var gotLimit int
	var gotTTL int64
	s := New(Options{})
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		KVSet: func(pluginID, workDir, user, key string, _ json.RawMessage, ttlSeconds int64) error {
			gotPlugin, gotWorkDir, gotUser, gotKey, gotTTL = pluginID, workDir, user, key, ttlSeconds
			return nil
		},
		KVList: func(_, _, _, _ string, limit int) ([]string, error) {
			gotLimit = limit
			return nil, nil
		},
	}})
	sess := &Session{pluginID: "p1"}
	args := `{"plugin_id":"evil","work_dir":"E:\\p","key":"k","value":1,"ttl_seconds":60}`
	if _, err := s.handleDataKVSet(context.Background(), sess, json.RawMessage(args)); err != nil {
		t.Fatalf("kv.set: %v", err)
	}
	if gotPlugin != "p1" || gotWorkDir != `E:\p` || gotUser != "" || gotKey != "k" {
		t.Fatalf("透传不符 plugin=%q workdir=%q user=%q key=%q", gotPlugin, gotWorkDir, gotUser, gotKey)
	}
	if gotTTL != 60 {
		t.Fatalf("ttl_seconds 未透传: %d", gotTTL)
	}

	res, err := s.handleDataKVList(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p"}`))
	if err != nil {
		t.Fatalf("kv.list: %v", err)
	}
	if gotLimit != DefaultKVListLimit {
		t.Fatalf("缺省 limit = %d want %d", gotLimit, DefaultKVListLimit)
	}
	if m, _ := res.(map[string]any); m["keys"] == nil || m["count"] != 0 {
		t.Fatalf("空结果须归一为空数组: %#v", res)
	}
}

// TestSessionExportForwarding：G-103（2026-11-03）——入参校验在桥完成（work_dir / session_id
// 必填；user 可选 = 宿主解析当前 OS 用户）；hook 返回值经 `{ok, export}` 包装；
// hook 的 `*Error` 稳定错误码原样透传（如宿主矩阵判定的 `auth_required` / `not_found`）。
func TestSessionExportForwarding(t *testing.T) {
	s := New(Options{})
	sess := &Session{pluginID: "p1"}
	var seen SessionExportRequest
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		SessionExport: func(req SessionExportRequest) (any, error) {
			seen = req
			return map[string]any{"session_id": req.SessionID}, nil
		},
	}})

	// 入参校验：缺 work_dir / 缺 session_id → args_invalid。
	if _, err := s.handleSessionExport(context.Background(), sess, json.RawMessage(`{"session_id":"s1"}`)); err == nil || codeOf(err) != CodeArgsInvalid {
		t.Fatalf("缺 work_dir 应回 args_invalid: err=%v", err)
	}
	if _, err := s.handleSessionExport(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p"}`)); err == nil || codeOf(err) != CodeArgsInvalid {
		t.Fatalf("缺 session_id 应回 args_invalid: err=%v", err)
	}

	// user 缺省 = 空（宿主解析当前 OS 用户）；G-102 下同用户导出放行。
	res, err := s.handleSessionExport(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p","session_id":"s1"}`))
	if err != nil {
		t.Fatalf("缺省 user 导出应放行: %v", err)
	}
	if seen.PluginID != "p1" || seen.WorkDir != `E:\p` || seen.User != "" || seen.SessionID != "s1" {
		t.Fatalf("入参透传不符: %+v", seen)
	}
	m, _ := res.(map[string]any)
	if m["ok"] != true {
		t.Fatalf("ok = %#v", m["ok"])
	}
	if ex, _ := m["export"].(map[string]any); ex == nil || ex["session_id"] != "s1" {
		t.Fatalf("export 包装不符: %#v", m["export"])
	}

	// 显式跨用户：入参原样透传（放行与否由宿主矩阵判定），错误码透传。
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		SessionExport: func(req SessionExportRequest) (any, error) {
			seen = req
			return nil, &Error{Code: CodeNotFound, Msg: "会话不存在"}
		},
	}})
	_, err = s.handleSessionExport(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p","user":"u2","session_id":"s1"}`))
	if err == nil || codeOf(err) != CodeNotFound {
		t.Fatalf("hook 错误码应原样透传: err=%v", err)
	}
	if seen.User != "u2" {
		t.Fatalf("跨用户入参透传不符: %+v", seen)
	}
}

// TestBucketEnsureShape：bucket.ensure 返回桶元数据 + 是否新建；空列表归一为空数组。
func TestBucketEnsureShape(t *testing.T) {
	s := New(Options{})
	sess := &Session{pluginID: "p1"}
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		BucketEnsure: func(_, _, _, name string) (BucketInfo, bool, error) {
			return BucketInfo{Name: name, CreatedBy: "p1"}, true, nil
		},
		BucketList: func(_, _, _ string) ([]BucketInfo, error) { return nil, nil },
	}})
	res, err := s.handleDataBucketEnsure(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p","name":"kb"}`))
	if err != nil {
		t.Fatalf("bucket.ensure: %v", err)
	}
	m, _ := res.(map[string]any)
	if m["created"] != true {
		t.Fatalf("created = %#v", m["created"])
	}
	if b, _ := m["bucket"].(BucketInfo); b.Name != "kb" {
		t.Fatalf("bucket = %#v", m["bucket"])
	}

	res, err = s.handleDataBucketList(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p"}`))
	if err != nil {
		t.Fatalf("bucket.list: %v", err)
	}
	if got, _ := res.(map[string]any)["buckets"].([]BucketInfo); got == nil {
		t.Fatalf("空列表须归一为空数组: %#v", res)
	}
}

// TestDataHookGenericErrorWrapped：宿主返回普通 error → internal（保留消息），
// 返回 *Error → 原样透传码（见 TestSessionExportForwarding）。
func TestDataHookGenericErrorWrapped(t *testing.T) {
	s := New(Options{})
	sess := &Session{pluginID: "p1"}
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		KVGet: func(_, _, _, _ string) (json.RawMessage, bool, error) {
			return nil, false, errors.New("磁盘不可写")
		},
	}})
	_, err := s.handleDataKVGet(context.Background(), sess, json.RawMessage(`{"work_dir":"E:\\p","key":"k"}`))
	if err == nil || codeOf(err) != CodeInternal || !strings.Contains(err.Error(), "磁盘不可写") {
		t.Fatalf("普通错误应包成 internal: %v", err)
	}
}

// TestKVDelPrefixShape：插件身份 / prefix 原样透传，返回 deleted 计数。
func TestKVDelPrefixShape(t *testing.T) {
	var gotPlugin, gotWorkDir, gotPrefix string
	s := New(Options{})
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		KVDeletePrefix: func(pluginID, workDir, user, prefix string) (int, error) {
			gotPlugin, gotWorkDir, gotPrefix = pluginID, workDir, prefix
			return 3, nil
		},
	}})
	sess := &Session{pluginID: "p1"}
	res, err := s.handleDataKVDelPrefix(context.Background(), sess,
		json.RawMessage(`{"work_dir":"E:\\p","prefix":"tmp-"}`))
	if err != nil {
		t.Fatalf("kv.del-prefix: %v", err)
	}
	m, _ := res.(map[string]any)
	if m["deleted"] != 3 || m["prefix"] != "tmp-" || m["ok"] != true {
		t.Fatalf("返回形状不符: %#v", res)
	}
	if gotPlugin != "p1" || gotWorkDir != `E:\p` || gotPrefix != "tmp-" {
		t.Fatalf("透传不符 plugin=%q workdir=%q prefix=%q", gotPlugin, gotWorkDir, gotPrefix)
	}
}

// TestBucketQueryShape：limit 缺省 50 / 上限 500；offset 负数按 0；空 items 归一为数组。
func TestBucketQueryShape(t *testing.T) {
	var got BucketQueryRequest
	s := New(Options{})
	s.SetPluginHooks(PluginHooks{Data: PluginDataHooks{
		BucketQuery: func(req BucketQueryRequest) (BucketQueryResult, error) {
			got = req
			return BucketQueryResult{}, nil
		},
	}})
	sess := &Session{pluginID: "p1"}

	res, err := s.handleDataBucketQuery(context.Background(), sess,
		json.RawMessage(`{"work_dir":"E:\\p","name":"kb"}`))
	if err != nil {
		t.Fatalf("bucket.query: %v", err)
	}
	if got.PluginID != "p1" || got.Bucket != "kb" || got.Limit != DefaultBucketQueryLimit || got.Offset != 0 {
		t.Fatalf("缺省入参不符: %+v", got)
	}
	m, _ := res.(map[string]any)
	if items, ok := m["items"].([]BucketRecord); !ok || items == nil || len(items) != 0 {
		t.Fatalf("空 items 须归一为空数组: %#v", res)
	}
	if m["total"] != 0 {
		t.Fatalf("total = %#v", m["total"])
	}

	if _, err := s.handleDataBucketQuery(context.Background(), sess,
		json.RawMessage(`{"work_dir":"E:\\p","name":"kb","limit":100000,"offset":-5}`)); err != nil {
		t.Fatalf("bucket.query(超限): %v", err)
	}
	if got.Limit != MaxBucketQueryLimit || got.Offset != 0 {
		t.Fatalf("limit 应封顶 %d、offset 负数按 0: limit=%d offset=%d",
			MaxBucketQueryLimit, got.Limit, got.Offset)
	}
}
