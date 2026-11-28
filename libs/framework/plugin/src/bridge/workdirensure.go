package bridge

import (
	"context"
	"encoding/json"
	"strings"
)

// SANDBOX-WRITE-1 P3（方案 §5.5.2 ② / §7 / §8）：可选能力
// `plugin/v1/workdir.ensure{work_dir, hidden?}`。
//
// 定时任务执行时项目可能**未打开**（宿主没建过该 work_dir 的主窗口）—— 此时没有在册实例，
// 拿不到 prj `security-*`，也没有 `workdir-opened` 通知 / 索引。本能力让插件请求宿主把该项目
// **隐藏打开**（C13/C17：走**正常打开流程**——`instance-register` / `workdir-opened` / 通知各插件 /
// 索引照常，只是窗口不显示），并等待实例登记完成后返回主实例 id。
//
// 返回 `{instance_id, work_dir, opened}`：`opened=false` = 项目本来就在册（不新建窗口）；
// `opened=true` = 本次调用触发了隐藏打开。宿主实现失败 / 等待超时（≤12s）→ 明确错误（插件据此
// **跳本轮 + 记错，不 disable**）。
//
// 与 MQ 消息面无关（UDS 方法面，不涉及 61 的 topic / payload）。
const methodWorkdirEnsure = "plugin/v1/workdir.ensure"

// WorkdirEnsureResult 是宿主实现 `PluginHooks.WorkdirEnsure` 的返回形状。
type WorkdirEnsureResult struct {
	InstanceID string
	// WorkDir 是宿主实际打开的项目目录（缺省 = 入参 work_dir）。
	WorkDir string
	// Opened = 本次调用触发了隐藏打开（false = 项目本来就在册）。
	Opened bool
}

// handleWorkdirEnsure 把「确保项目已打开」交给宿主实现（不在此处建窗 / 不读配置）。
//
// `hidden` 缺省 = **true**：调用方（定时任务）不期望窗口弹出；显式 `false` = 以可见方式打开
// （等价于用户从托盘打开项目）。
func (s *Server) handleWorkdirEnsure(_ context.Context, _ *Session, args json.RawMessage) (any, error) {
	var in struct {
		WorkDir string `json:"work_dir"`
		Hidden  *bool  `json:"hidden"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "workdir.ensure: 参数解析失败")
		}
	}
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	if in.WorkDir == "" {
		return nil, errf(CodeArgsInvalid, "workdir.ensure: work_dir 必填")
	}
	hidden := true
	if in.Hidden != nil {
		hidden = *in.Hidden
	}
	h := s.pluginHooks()
	if h.WorkdirEnsure == nil {
		return nil, errf(CodeMethodNotFound, "宿主未启用项目隐藏打开")
	}
	res, err := h.WorkdirEnsure(in.WorkDir, hidden)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	id := strings.TrimSpace(res.InstanceID)
	if id == "" {
		// 宿主没等到 instance-register 就回了空 id → 明确失败（不静默返回空实例）。
		return nil, errf(CodeInternal, "workdir.ensure: 宿主未返回实例 id")
	}
	wd := res.WorkDir
	if strings.TrimSpace(wd) == "" {
		wd = in.WorkDir
	}
	return map[string]any{"instance_id": id, "work_dir": wd, "opened": res.Opened}, nil
}
