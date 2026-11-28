package contract

import (
	"strings"
	"testing"
)

const sample = "# 基本信息\n```yaml\n" +
	"name: demo\n" +
	"title: 演示\n" +
	"category: task\n" +
	"async: never\n" +
	"timeout: 45\n" +
	"on_timeout: fail\n" +
	"policy_lock: true\n" +
	"idempotent: true\n" +
	"output: stdout\n" +
	"hot: true\n" +
	"```\n\n" +
	"# 摘要\n第一段说明。\n\n第二段规则。\n\n# 参数\n```json\n{\"type\":\"object\",\"properties\":{}}\n```\n"

func TestParseFullMeta(t *testing.T) {
	tool, err := Parse(sample)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if tool.Name != "demo" || tool.Title != "演示" || tool.Category != "task" {
		t.Fatalf("name/title/category = %q/%q/%q", tool.Name, tool.Title, tool.Category)
	}
	if tool.Async != "sync" || !tool.AsyncSet {
		t.Fatalf("async = %q set=%v，期望 sync/true（never→sync）", tool.Async, tool.AsyncSet)
	}
	if tool.Timeout != 45 || !tool.TimeoutSet {
		t.Fatalf("timeout = %d set=%v，期望 45/true", tool.Timeout, tool.TimeoutSet)
	}
	if tool.OnTimeout != "fail" || !tool.OnTimeoutSet {
		t.Fatalf("on_timeout = %q set=%v，期望 fail/true", tool.OnTimeout, tool.OnTimeoutSet)
	}
	if !tool.PolicyLock || !tool.Idempotent || !tool.Hot {
		t.Fatalf("policy_lock/idempotent/hot = %v/%v/%v，期望全 true", tool.PolicyLock, tool.Idempotent, tool.Hot)
	}
	if !strings.Contains(tool.Description, "第一段说明") || !strings.Contains(tool.Description, "第二段规则") {
		t.Fatalf("description 未保留摘要全文: %q", tool.Description)
	}
}

func TestParseDefaults(t *testing.T) {
	tool, err := Parse("# 基本信息\n```yaml\nname: bare\n```\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if tool.Async != "auto" || tool.Timeout != 30 || tool.OnTimeout != "background" {
		t.Fatalf("默认值 = %q/%d/%q，期望 auto/30/background", tool.Async, tool.Timeout, tool.OnTimeout)
	}
	if tool.AsyncSet || tool.TimeoutSet || tool.OnTimeoutSet {
		t.Fatalf("默认值不应标记为显式声明: %v/%v/%v", tool.AsyncSet, tool.TimeoutSet, tool.OnTimeoutSet)
	}
}

func TestParseTimeoutNoLimit(t *testing.T) {
	tool, err := Parse("# 基本信息\n```yaml\nname: bare\ntimeout: -1\n```\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if tool.Timeout != 0 || !tool.TimeoutSet {
		t.Fatalf("timeout(-1) = %d set=%v，期望 0/true", tool.Timeout, tool.TimeoutSet)
	}
}

func TestParseInvalidEnums(t *testing.T) {
	if _, err := Parse("# 基本信息\n```yaml\nname: x\nasync: later\n```\n"); err == nil {
		t.Fatal("非法 async 应报错")
	}
	if _, err := Parse("# 基本信息\n```yaml\nname: x\non_timeout: retry\n```\n"); err == nil {
		t.Fatal("非法 on_timeout 应报错")
	}
}

func TestMetaFor(t *testing.T) {
	tool, err := Parse(sample)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	m := MetaFor(tool)
	for _, k := range []string{"hot", "async", "timeout", "on_timeout", "category", "policy_lock", "source"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("MetaFor 缺少 %s: %+v", k, m)
		}
	}
	if m["source"] != "md" || m["async"] != "sync" || m["timeout"] != 45 || m["on_timeout"] != "fail" {
		t.Fatalf("MetaFor = %+v", m)
	}
}