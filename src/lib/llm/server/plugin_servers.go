package server

import (
	"context"
	"strings"
	"time"

	pluginbridge "github.com/lsong98sh/chonkpilot-plugin-framework/bridge"
)

// RegisterPluginServer 把一个进程外插件自带的 Streamable HTTP MCP server 登记到 gateway。
//
// 与 RegisterCoreServer 的区别：name / namespace / hot_tools / origin 全部由插件 manifest
// 决定；插件进程由 PluginManager 独占管理，因此 spec 里**不带 runtime**（禁止 gateway 再 spawn）。
func (s *Server) RegisterPluginServer(ctx context.Context, reg pluginbridge.MCPRegistration) error {
	if s == nil || s.gw == nil {
		return nil
	}
	if reg.Name == "" {
		return nil
	}
	mcp := map[string]any{
		"url":       reg.URL,
		"transport": "http",
		"headers":   map[string]string{"Authorization": "Bearer " + reg.Token},
	}
	if reg.Namespace != "" {
		mcp["namespace"] = reg.Namespace
	}
	if len(reg.HotTools) > 0 {
		mcp["hot_tools"] = reg.HotTools
	}
	if reg.Category != "" {
		mcp["category"] = reg.Category
	}
	if reg.Origin != "" {
		mcp["origin"] = reg.Origin
	}
	if reg.TimeoutSec > 0 {
		mcp["timeout"] = reg.TimeoutSec
	}
	// server 级前置钩子（S5）：gateway 在工具执行前调用该主题，失败即拒绝。
	// 作用域（2026-11-29）：缺省 self（仅本 server 工具）；global = 全工具面（history 打点）。
	if subj := strings.TrimSpace(reg.PreHookSubject); subj != "" {
		mcp["pre_hook_subject"] = subj
		if scope := strings.TrimSpace(reg.PreHookScope); scope != "" {
			mcp["pre_hook_scope"] = scope
		}
	}
	_, err := s.emitGateway(ctx, "servers/register", map[string]any{
		"name":       reg.Name,
		"mcp_server": mcp,
	})
	return err
}

// UnregisterPluginServer 注销插件 MCP（幂等；失败忽略）。
func (s *Server) UnregisterPluginServer(name string) {
	if s == nil || s.gw == nil || name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.emitGateway(ctx, "servers/unregister", map[string]any{"name": name})
}
