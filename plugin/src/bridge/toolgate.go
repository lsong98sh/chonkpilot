package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/buscall"
)

// ── `plugin/v1/tools.call` 准入校验（docs/spec/40-roadmap/49-待实现项.md §2.19）────────────
//
// 背景：插件调工具走桥方法 `plugin/v1/tools.call` → 宿主 → `mcp-tools-call`，而 `work_dir`
// 由**插件自报**；gateway 的沙箱根 / 池键按该值判定 → 插件可自报宽松目录。本文件在**桥入口**
// （emit `mcp-tools-call` 之前）做三条件准入：任一不满足 → **只回桥错误**（不发 MQ）+ 一行审计。
//
// 三条判据（全部满足才放行；报告顺序 = 1 → 3 → 2，因为判据 2 需要判据 3 解析出的实例）：
//  1. `not_a_chonkpilot_project`：`work_dir` 归一（Abs + Clean + EvalSymlinks；比较键小写）后，
//     `<work_dir>/.chonkpilot` 存在且是目录 —— **只认它自己**，不沿父目录找。
//  2. `tool_not_allowed`：`name` 必须在**该 workdir 的已装配工具面**里
//     （= gateway `tools/list` 按 instance 过滤后的结果，取该 workdir 各活动实例的并集；
//     装配面即配置面，**不新增**白名单配置项）。
//  3. `work_dir_not_open`：宿主侧存在该 `work_dir` 的活动实例（任一窗口即可，不要求顶层主窗口）。
//
// 放行路径**零变化**：载荷原样转发、`request_id` 语义不变、返回结构不变。
// **消息面零变更**：拒绝走桥应答，不产生任何 MQ 消息。

const (
	// ReasonNotAChonkPilotProject 对应判据 1。
	ReasonNotAChonkPilotProject = "not_a_chonkpilot_project"
	// ReasonToolNotAllowed 对应判据 2。
	ReasonToolNotAllowed = "tool_not_allowed"
	// ReasonWorkDirNotOpen 对应判据 3。
	ReasonWorkDirNotOpen = "work_dir_not_open"
)

const (
	// methodToolsCall 是桥方法名（准入入口）。
	methodToolsCall = "plugin/v1/tools.call"
	// topicToolsCall / topicToolsList 是 gateway 方法面主题（61 §5：mcp-<组>-<动作>）。
	topicToolsCall = "mcp-tools-call"
	topicToolsList = "mcp-tools-list"
)

// toolFaceTTL 是「已装配工具面」缓存的存活时间。
//
// 口径（49 §2.19）：**不要每调用一次全量扫描**。桥侧拿不到 `chonkpilot-llm/server` 进程内
// `gwcClient` 的 tools/list 缓存（跨模块且未导出），只能实时 Emit `mcp-tools-list`（gateway
// 按载荷 `instance_id` 过滤后返回该实例可见面）——故按 instance 建**短 TTL** 缓存：同窗口内
// 的连续调用复用一份，装配变更最多滞后一个 TTL。var 便于测试覆写。
var toolFaceTTL = 3 * time.Second

// toolFaceTimeout 是实时拉取工具面的上限（gateway 未起 / 无应答 → 快速失败并按拒绝处理）。
var toolFaceTimeout = 5 * time.Second

// evalSymlinks 是路径归一的符号链接解析入口（默认 = filepath.EvalSymlinks）。
// var 仅为测试注入：部分环境无法创建目录链接，用注入模拟「链接指向项目外」的逃逸场景。
var evalSymlinks = filepath.EvalSymlinks

// toolFaceEntry 是某个 instance 的可见工具名集合（gateway 已按 instance 过滤，含 global 桶）。
type toolFaceEntry struct {
	names map[string]struct{}
	at    time.Time
}

// handleToolsCallGate 是 `plugin/v1/tools.call` 的宿主入口（覆盖 capabilities.go 的通用映射）：
// 先做三条件准入，通过后按命令类语义原样转发 `mcp-tools-call`。
func (s *Server) handleToolsCallGate(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
	var in struct {
		Name    string `json:"name"`
		WorkDir string `json:"work_dir"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, errf(CodeArgsInvalid, "tools.call: 参数解析失败: %v", err)
		}
	}
	pluginID := ""
	if sess != nil {
		pluginID = sess.PluginID()
	}
	if err := s.admitToolCall(ctx, in.Name, in.WorkDir); err != nil {
		s.auditToolCallReject(pluginID, in.Name, in.WorkDir, err)
		return nil, err
	}
	return forwardMQ(ctx, s.opts.Bus, topicToolsCall, true, args)
}

// admitToolCall 执行三条件判定；返回 nil = 放行。
func (s *Server) admitToolCall(ctx context.Context, name, rawWorkDir string) *Error {
	workDir, ok := normalizeWorkDir(rawWorkDir)
	if !ok {
		return errf(ReasonNotAChonkPilotProject,
			"work_dir 缺失或不可解析（%q）：必须是已存在的项目目录", strings.TrimSpace(rawWorkDir))
	}
	if !isChonkpilotProject(workDir) {
		return errf(ReasonNotAChonkPilotProject,
			"%s 下没有 .chonkpilot 目录（须由该目录自身的 .chonkpilot 认定，不认父目录）", workDir)
	}
	insts := s.instancesForWorkDir(workDir)
	if len(insts) == 0 {
		return errf(ReasonWorkDirNotOpen, "work_dir 无活动实例（未在宿主打开）: %s", workDir)
	}
	if !s.toolAllowed(ctx, insts, name) {
		return errf(ReasonToolNotAllowed, "工具 %q 不在该 work_dir 的已装配工具面内", name)
	}
	return nil
}

// auditToolCallReject 写一行拒绝审计（字段顺序固定：plugin / tool / work_dir / reason）。
// 宿主统一出口是 `logf`（桌面 sink = `<prjusr 数据根>/logs/gui.log`），这里只经 Options.Logf。
func (s *Server) auditToolCallReject(pluginID, tool, workDir string, e *Error) {
	if s.opts.Logf == nil {
		return
	}
	if p, ok := normalizeWorkDir(workDir); ok {
		workDir = p // 能归一就记归一后的值（否则记原始自报值）
	}
	s.opts.Logf("plugin-tools-gate plugin=%s tool=%s work_dir=%s reason=%s ts=%s",
		pluginID, tool, strings.TrimSpace(workDir), e.Code, time.Now().Format(time.RFC3339))
}

// toolAllowed 判定 name 是否在该 work_dir 的已装配工具面内（= 各活动实例工具面的并集；
// 空名一律不放行）。
func (s *Server) toolAllowed(ctx context.Context, instances []string, name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	for _, inst := range instances {
		names, err := s.toolFace(ctx, inst)
		if err != nil {
			continue
		}
		if _, ok := names[name]; ok {
			return true
		}
	}
	return false
}

// toolFace 取「某 instance 可见的工具名集合」：短 TTL 缓存 → 未命中则 Emit `mcp-tools-list`
// （载荷带 instance_id，gateway 侧按 global ∪ 该 instance 过滤）并回填缓存。
func (s *Server) toolFace(ctx context.Context, instanceID string) (map[string]struct{}, error) {
	if instanceID == "" {
		return nil, errf(CodeInternal, "工具面：instance 为空")
	}
	s.faceMu.Lock()
	if e, ok := s.faces[instanceID]; ok && time.Since(e.at) < toolFaceTTL {
		names := e.names
		s.faceMu.Unlock()
		return names, nil
	}
	s.faceMu.Unlock()

	if s.opts.Bus == nil {
		return nil, errf(CodeInternal, "未装配消息总线")
	}
	qctx, cancel := context.WithTimeout(ctx, toolFaceTimeout)
	defer cancel()
	// buscall（req_id 回执，2026-11-19 总线 promise 退场）：mcp-tools-list 由 mqadapter
	// Subscribe 的 handler 回执（或总线 Emit 自动信封回执兼容层）。
	c := buscall.New(s.opts.Bus)
	defer c.Close()
	res, err := c.CallWithTimeout(qctx, toolFaceTimeout, topicToolsList, map[string]any{"instance_id": instanceID})
	if err != nil {
		return nil, err
	}
	names := toolNames(res)

	s.faceMu.Lock()
	if s.faces == nil {
		s.faces = make(map[string]toolFaceEntry)
	}
	s.faces[instanceID] = toolFaceEntry{names: names, at: time.Now()}
	// 顺带淘汰过期项（实例数有界，只做 TTL 级清理，不做全量扫描）。
	for k, e := range s.faces {
		if time.Since(e.at) >= toolFaceTTL {
			delete(s.faces, k)
		}
	}
	s.faceMu.Unlock()
	return names, nil
}

// toolNames 从 `mcp-tools-list` 结果中提取工具名集合（`{resultType, tools:[{name,scope,…}]}`）。
func toolNames(res any) map[string]struct{} {
	out := make(map[string]struct{})
	var root map[string]any
	switch t := res.(type) {
	case map[string]any:
		root = t
	case json.RawMessage:
		_ = json.Unmarshal(t, &root)
	case []byte:
		_ = json.Unmarshal(t, &root)
	}
	if root == nil {
		return out
	}
	list, _ := root["tools"].([]any)
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if n, _ := m["name"].(string); n != "" {
			out[n] = struct{}{}
		}
	}
	return out
}

// normalizeWorkDir 归一 work_dir：TrimSpace → Abs → Clean → EvalSymlinks（解析符号链接 /
// Windows 目录联接）。不可解析（不存在 / 非法）→ ok=false。
//
// 「小写」只用于**比较键**（workDirKey），不改写真实路径 —— 大小写不敏感的比较由它承担，
// 避免在大小写敏感的文件系统上把路径改坏。
func normalizeWorkDir(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	real, err := evalSymlinks(filepath.Clean(abs))
	if err != nil {
		return "", false
	}
	return filepath.Clean(real), true
}

// workDirKey 是目录比较键（小写）。
func workDirKey(p string) string { return strings.ToLower(p) }

// dirKey 归一后取比较键；归一闪失败（目录已删 / 非法）→ Clean + 小写兜底（仅用于匹配）。
func dirKey(p string) string {
	if n, ok := normalizeWorkDir(p); ok {
		return workDirKey(n)
	}
	return workDirKey(filepath.Clean(strings.TrimSpace(p)))
}

// isChonkpilotProject 判定 `<workDir>/.chonkpilot` 存在且是目录（只认该目录自身）。
func isChonkpilotProject(workDir string) bool {
	st, err := os.Stat(filepath.Join(workDir, ".chonkpilot"))
	return err == nil && st.IsDir()
}

// instancesForWorkDir 返回该 work_dir 的**全部活动实例** id（判据 3：任一窗口即可；
// 同一项目多窗口都算）。
//
// 与 `MainInstanceForWorkDir`（只认顶层主窗口）读的是**同一份**活动实例视图
// （framework `instance.Manager`，宿主注入的 `Options.Instances`），只是放宽了 parent 过滤。
func (s *Server) instancesForWorkDir(workDir string) []string {
	key := workDirKey(workDir)
	if key == "" {
		return nil
	}
	var out []string
	for _, in := range s.activeInstances() {
		if dirKey(in.WorkDir) == key {
			out = append(out, in.ID)
		}
	}
	return out
}
