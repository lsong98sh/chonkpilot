package bridge

import (
	"context"
	"encoding/json"
	"strings"
)

// SANDBOX-WRITE-1 P2（方案 §5.5 / §6）：可选能力 `plugin/v1/sandbox.resolve{work_dir}`。
//
// 定时任务（crontab）执行前**没有 `tools/call` 上下文**，拿不到 gateway 下发的
// `_meta.chonkpilot.sandbox`；本能力把「某 work_dir 的可写白名单」以 UDS 方法暴露给插件，
// 由宿主按 prj `security-*` 快照 + 内置默认项（work_dir / <work_dir>/.chonkpilot/tmp）合成。
//
// 返回 `{writable_dirs: []string}`；宿主未注入实现 → 方法不存在（插件按 fail-open 处理，
// 不隔离执行并留痕）。与 MQ 消息面无关（UDS 方法面，不涉及 61 的 topic / payload）。
const methodSandboxResolve = "plugin/v1/sandbox.resolve"

// handleSandboxResolve 把该 work_dir 的可写白名单解析交给宿主实现（不在此处读配置/开库）。
func (s *Server) handleSandboxResolve(_ context.Context, _ *Session, args json.RawMessage) (any, error) {
	var in struct {
		WorkDir string `json:"work_dir"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "sandbox.resolve: 参数解析失败")
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	if in.WorkDir == "" {
		return nil, errf(CodeArgsInvalid, "sandbox.resolve: work_dir 必填")
	}
	h := s.pluginHooks()
	if h.SandboxResolve == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用沙箱策略解析")
	}
	dirs, err := h.SandboxResolve(in.WorkDir)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	if dirs == nil {
		dirs = []string{}
	}
	return map[string]any{"writable_dirs": dirs}, nil
}
