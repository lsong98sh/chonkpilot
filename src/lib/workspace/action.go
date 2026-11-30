// action.go —— `workspace-action`：工作区动作的**唯一后端入口**（UI 菜单 / LLM 工具共用）。
//
// 为什么需要它（17-前端状态与MQ §2/§5）：
//   - 组件不得直接写共享状态；置顶/归档/显示归档/改名/排序/移除等意图统一发一个主题；
//   - 同一主题可被任意来源复用（菜单、快捷键、插件、LLM 工具）→ 「对话框里说置顶本会话」
//     只要工具发同一载荷即可生效；
//   - 后端执行成功后由数据面 / 本管理器广播（data-session-meta-changed / gui.project.changed），
//     所有窗口即时收敛，而不是等下一次列表刷新。
//
// 载荷（kind 二选一，其余字段按需）：
//
//	kind=session → {session_id, dialog_id?, work_dir?, instance_id?, pinned?, archived?}
//	kind=project → {work_dir, label?, order?, pinned?, show_archived?, remove?}
//
// 失败：回 `{ok:false,error}` 给请求方（LLM 工具可读），并定向广播
// `workspace-action-failed{instance_id,message,code}` 给源窗口（v-mq 触发不 await，不能静默）。
package workspace

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
)

// SetSessionMetaOps 注入/替换会话归档/置顶写入端口（装配期调用；nil = 清除）。
// 允许晚绑定：appwire 先构造 PM、后构造 persist 数据面。
func (m *Manager) SetSessionMetaOps(ops SessionMetaOps) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.sessionMeta = ops
	m.mu.Unlock()
}

// workspaceActionReq 是 `workspace-action` 载荷（字段与 61 契约一致）。
type workspaceActionReq struct {
	Kind         string   `json:"kind"`
	InstanceID   string   `json:"instance_id"`
	WorkDir      string   `json:"work_dir"`
	DataDir      string   `json:"data_dir"`
	SessionID    string   `json:"session_id"`
	DialogID     string   `json:"dialog_id"`
	Pinned       *bool    `json:"pinned"`
	Archived     *bool    `json:"archived"`
	Label        *string  `json:"label"`
	Order        []string `json:"order"`
	ShowArchived *bool    `json:"show_archived"`
	Remove       bool     `json:"remove"`
}

// onWorkspaceAction 是 `workspace-action` 的进程级订阅者。
func (m *Manager) onWorkspaceAction(_ context.Context, _ string, v *mq.Value) error {
	// 总线请求-应答把结果信封发回**同主题**（{req_id, ok, result}）→ 跳过应答信封，
	// 否则会被当成新动作再次处理（自激/递归）。
	var probe map[string]any
	if json.Unmarshal(v.Payload, &probe) == nil && probe != nil {
		if _, isReply := probe["ok"]; isReply {
			return nil
		}
	}
	var req workspaceActionReq
	if err := json.Unmarshal(v.Payload, &req); err != nil {
		m.actionFail(v, "", "bad_request", "workspace-action: bad request")
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(req.Kind)) {
	case "session":
		if strings.TrimSpace(req.SessionID) == "" {
			m.actionFail(v, req.InstanceID, "session_required", "workspace-action: session_id required")
			return nil
		}
		m.mu.Lock()
		ops := m.sessionMeta
		m.mu.Unlock()
		if ops == nil {
			m.actionFail(v, req.InstanceID, "session_meta_unavailable",
				"workspace-action: session meta port not wired")
			return nil
		}
		if err := ops.SetSessionMeta(req.InstanceID, req.WorkDir, req.DataDir,
			req.SessionID, req.DialogID, req.Archived, req.Pinned); err != nil {
			m.actionFail(v, req.InstanceID, "session_meta_failed", err.Error())
			return nil
		}
		v.Result = map[string]any{"ok": true}
		return nil
	case "project":
		wd := strings.TrimSpace(req.WorkDir)
		// 排序是全量数组（order），不针对某个 work_dir（前端拖拽载荷 = {kind:"project", order}）；
		// 单项目字段（label/pinned/show_archived/remove）才要求 work_dir。
		if wd == "" && len(req.Order) == 0 {
			m.actionFail(v, req.InstanceID, "project_required", "workspace-action: work_dir required")
			return nil
		}
		if req.Remove {
			if wd == "" {
				m.actionFail(v, req.InstanceID, "project_required", "workspace-action: work_dir required for remove")
				return nil
			}
			removed := m.UnregisterProject(wd)
			if !removed {
				// 仍有活动实例（或项目已不存在）：不静默成功，源窗口要能提示。
				m.actionFail(v, req.InstanceID, "project_in_use",
					"workspace-action: project is in use or not found")
				return nil
			}
			v.Result = map[string]any{"ok": true, "removed": true}
			return nil
		}
		m.applyProjectUpdate(wd, req.Label, req.Order, req.Pinned, req.ShowArchived)
		v.Result = map[string]any{"ok": true}
		return nil
	default:
		m.actionFail(v, req.InstanceID, "bad_kind",
			"workspace-action: kind must be session|project")
		return nil
	}
}

// actionFail 写失败结果并定向通知源窗口（instance_id 为空 = 无 UI 来源，不广播）。
func (m *Manager) actionFail(v *mq.Value, instanceID, code, msg string) {
	if v != nil {
		v.Result = map[string]any{"ok": false, "error": msg}
	}
	payload := map[string]any{"message": msg, "code": code}
	if strings.TrimSpace(instanceID) != "" {
		payload["instance_id"] = instanceID
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if m != nil && m.bus != nil {
		_ = m.bus.Publish(msgkeys.TopicWorkspaceActionFailed, raw)
	}
}
