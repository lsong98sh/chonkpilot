package main

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// TestManifestMCPContract：history 的工具面走 MCP server 注册（S5），manifest 是
// server 级打点钩子的**唯一声明处**——若这两个字段被改掉，gateway 不再在执行工具前打点，
// 文件历史会静默失效，因此在此锁死。
func TestManifestMCPContract(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("读 manifest.json: %v", err)
	}
	var m struct {
		MCP struct {
			Mode           string   `json:"mode"`
			Namespace      string   `json:"namespace"`
			HotTools       []string `json:"hot_tools"`
			PreHookSubject string   `json:"pre_hook_subject"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("解析 manifest.json: %v", err)
	}
	if m.MCP.Mode != "http" {
		t.Fatalf("mcp.mode = %q，期望 http（MCP server 注册）", m.MCP.Mode)
	}
	if m.MCP.Namespace != "-" {
		t.Fatalf("mcp.namespace = %q，期望 \"-\"（history_* 原名暴露）", m.MCP.Namespace)
	}
	if len(m.MCP.HotTools) != 0 {
		t.Fatalf("mcp.hot_tools = %v，期望空（注册 ≠ hot，按需发现）", m.MCP.HotTools)
	}
	if m.MCP.PreHookSubject != "history-pre-tool-hook" {
		t.Fatalf("mcp.pre_hook_subject = %q，期望 history-pre-tool-hook", m.MCP.PreHookSubject)
	}

	// 嵌入副本必须与磁盘 manifest 完全一致（构建期 embed 与开发期文件不得漂移）。
	var disk, embedded any
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(embeddedManifest, &embedded); err != nil {
		t.Fatalf("解析嵌入 manifest: %v", err)
	}
	if !reflect.DeepEqual(disk, embedded) {
		t.Fatal("嵌入 manifest 与 manifest.json 不一致（重新构建插件）")
	}
}
