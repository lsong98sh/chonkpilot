package bridge

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
	"github.com/lsong98sh/chonkpilot-util/pathx"
)

// PLUGIN-INSTANCE-1（2.8 §③）：可选能力 `plugin/v1/instance.resolve{work_dir}`。
//
// 插件（独立进程）拿不到 GUI 进程内的「work_dir → 主窗口」表，也无法读宿主 instance 视图；
// 本能力把该解析以 UDS 方法暴露给插件：返回**同 work_dir 且 `parent_instance` 为空**（顶层 =
// 主窗口）的已登记实例 id。未命中 → `found=false`（调用方按「丢弃 + 记日志」处理，不回落广播）。
//
// 与 MQ 消息面无关（UDS 方法面），不涉及 61 的 topic / payload。
const methodInstanceResolve = "plugin/v1/instance.resolve"

// handleInstanceResolve 从活动实例视图（framework `instance.Manager`）解析主窗口实例。
func (s *Server) handleInstanceResolve(_ context.Context, _ *Session, args json.RawMessage) (any, error) {
	var in struct {
		WorkDir string `json:"work_dir"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "instance.resolve: 参数解析失败")
		}
	}
	if strings.TrimSpace(in.WorkDir) == "" {
		return nil, errf(CodeArgsInvalid, "instance.resolve: work_dir 必填")
	}
	id, ok := s.MainInstanceForWorkDir(in.WorkDir)
	if !ok {
		return map[string]any{"found": false}, nil
	}
	return map[string]any{"found": true, "instance_id": id}, nil
}

// MainInstanceForWorkDir 按 work_dir 反查**主窗口实例 id**（PLUGIN-INSTANCE-1）：
// 同 work_dir 且 `parent_instance` 为空（顶层 = 主窗口）的已登记实例；未命中 → ("", false)。
// 同 work_dir 存在多个顶层实例（异常装配）→ 返回**首个**（与 instance.TopLevelByDataDir 同口径）。
//
// 数据源 = 注入的活动实例视图（framework `instance.Manager`，唯一来源）；bridge 不自持副本，
// 故实例退出后**立即**不再命中。
func (s *Server) MainInstanceForWorkDir(workDir string) (string, bool) {
	if strings.TrimSpace(workDir) == "" {
		return "", false
	}
	for _, in := range s.activeInstances() {
		if in.ParentInstance != "" {
			continue
		}
		if !sameDir(in.WorkDir, workDir) {
			continue
		}
		return in.ID, true
	}
	return "", false
}

// activeInstances 取活动实例快照（唯一来源 = 注入的 framework `instance.Manager`；无序）。
// 未注入视图（nil）→ 空（调用方按「未命中」处理，不做回落）。
func (s *Server) activeInstances() []instance.Info {
	if s.opts.Instances == nil {
		return nil
	}
	return s.opts.Instances.List()
}

// instanceRegisterPayload 由实例视图重建 `instance-register` 载荷（字段集合 = 61 §4.1；
// 空值字段不带，与发布方「仅子窗口实例携带 parent_instance / 主窗口不带 session_id」一致）。
func instanceRegisterPayload(in instance.Info) map[string]any {
	p := map[string]any{"instance_id": in.ID, "work_dir": in.WorkDir}
	if in.DataDir != "" {
		p["data_dir"] = in.DataDir
	}
	if in.ClientType != "" {
		p["client_type"] = in.ClientType
	}
	if in.User != "" {
		p["user"] = in.User
	}
	if in.ParentInstance != "" {
		p["parent_instance"] = in.ParentInstance
	}
	if in.SessionID != "" {
		p["session_id"] = in.SessionID
	}
	return p
}

// sameDir 比较两个目录是否等价（大小写不敏感 + 分隔符归一；Windows 路径语义）。
func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return pathx.Same(a, b)
}
