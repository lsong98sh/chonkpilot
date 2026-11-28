package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
)

// ── `plugin/v1/tools.call` 准入校验的 L1（docs/spec/40-roadmap/49-待实现项.md §2.19）──

// gateHarness 是准入校验的最小夹具：真实总线 + 假 gateway（tools/list / tools/call）。
type gateHarness struct {
	s   *Server
	bus mq.Bus

	mu    sync.Mutex
	logs  []string
	calls []map[string]any // 收到的 mcp-tools-call 载荷
	lists int              // tools/list 拉取次数（缓存断言用）

	face []map[string]any // tools/list 返回的工具（scope ""=global；过滤语义由真实 gateway 承担）
	// faceByInst 按 instance 覆盖 face（验证「同 workdir 多实例取并集」）。
	faceByInst map[string][]map[string]any
}

func newGateHarness(t *testing.T, face ...map[string]any) *gateHarness {
	t.Helper()
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	h := &gateHarness{bus: bus, face: face}
	// 活动实例视图 = framework instance.Manager（唯一来源；桥不自持登记副本）。
	im := instance.New(bus)
	if err := im.Start(); err != nil {
		t.Fatalf("instance manager: %v", err)
	}
	h.s = New(Options{Bus: bus, Instances: im, Logf: func(format string, args ...any) {
		h.mu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.mu.Unlock()
	}})
	if _, err := bus.On(topicToolsList, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var body map[string]any
		_ = json.Unmarshal(v.Payload, &body)
		// 只计「请求」载荷：总线自动信封回执的应答（顶层 ok+result）不计入 list 计数。
		if _, hasOK := body["ok"]; hasOK {
			if _, hasRes := body["result"]; hasRes {
				return nil
			}
			if _, hasErr := body["error"]; hasErr {
				return nil
			}
		}
		inst, _ := body["instance_id"].(string)
		h.mu.Lock()
		h.lists++
		tools := h.face
		if f, ok := h.faceByInst[inst]; ok {
			tools = f
		}
		list := make([]any, 0, len(tools))
		for _, x := range tools {
			list = append(list, x)
		}
		h.mu.Unlock()
		v.Result = map[string]any{"resultType": "complete", "tools": list}
		return nil
	}); err != nil {
		t.Fatalf("on %s: %v", topicToolsList, err)
	}
	if _, err := bus.On(topicToolsCall, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var body map[string]any
		_ = json.Unmarshal(v.Payload, &body)
		// 只计「请求」载荷：总线自动信封回执的应答（顶层 ok+result）不计入转发计数。
		if _, hasOK := body["ok"]; hasOK {
			if _, hasRes := body["result"]; hasRes {
				return nil
			}
			if _, hasErr := body["error"]; hasErr {
				return nil
			}
		}
		h.mu.Lock()
		h.calls = append(h.calls, body)
		h.mu.Unlock()
		v.Result = map[string]any{"content": "ok"}
		return nil
	}); err != nil {
		t.Fatalf("on %s: %v", topicToolsCall, err)
	}
	t.Cleanup(func() {
		im.Stop()
		_ = bus.Close()
	})
	return h
}

func (h *gateHarness) call(t *testing.T, payload map[string]any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return h.s.handleToolsCallGate(context.Background(), &Session{pluginID: "unit-plugin"}, raw)
}

func (h *gateHarness) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *gateHarness) listCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lists
}

func (h *gateHarness) logLines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.logs...)
}

// mkProject 造一个合法 ChonkPilot 项目目录（含 `.chonkpilot/`）。
func mkProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".chonkpilot"), 0o755); err != nil {
		t.Fatalf("mkdir .chonkpilot: %v", err)
	}
	return dir
}

// assertAudit 断言审计行字段顺序固定：plugin / tool / work_dir / reason。
func assertAudit(t *testing.T, lines []string, tool, workDir, reason string) {
	t.Helper()
	if len(lines) != 1 {
		t.Fatalf("拒绝应写 1 行审计，实际 %d：%v", len(lines), lines)
	}
	want := fmt.Sprintf("plugin=unit-plugin tool=%s work_dir=%s reason=%s", tool, workDir, reason)
	if !strings.Contains(lines[0], want) {
		t.Fatalf("审计行不含 %q：%s", want, lines[0])
	}
	// 字段顺序（固定）；且必须在 reason 之前出现 work_dir
	order := []string{"plugin=", "tool=", "work_dir=", "reason="}
	last := -1
	for _, k := range order {
		i := strings.Index(lines[0], k)
		if i <= last {
			t.Fatalf("审计字段顺序不符（%s 不在 %s 之后）：%s", k, order, lines[0])
		}
		last = i
	}
}

// TestToolGateAllowsAndForwards：三判据全满足 → 放行；载荷原样转发（含 request_id / arguments），
// 返回结构不变（= gateway 结果）；工具面按 instance 走短 TTL 缓存（第二次调用不再拉取）。
func TestToolGateAllowsAndForwards(t *testing.T) {
	h := newGateHarness(t,
		map[string]any{"name": "task_run", "scope": ""},
		map[string]any{"name": "file_read", "scope": "win-1"},
	)
	dir := mkProject(t)
	registeredInstance(t, h.s, "win-1", dir, "")

	args := map[string]any{
		"name":       "task_run",
		"work_dir":   dir,
		"request_id": "r1",
		"arguments":  map[string]any{"command": "echo hi"},
	}
	res, err := h.call(t, args)
	if err != nil {
		t.Fatalf("放行路径不应报错：%v", err)
	}
	if m, _ := res.(map[string]any); m["content"] != "ok" {
		t.Fatalf("返回结构应原样透传 gateway 结果：%+v", res)
	}
	if got := h.callCount(); got != 1 {
		t.Fatalf("应转发 1 次 mcp-tools-call，实际 %d", got)
	}
	h.mu.Lock()
	body := h.calls[0]
	h.mu.Unlock()
	if body["name"] != "task_run" || body["work_dir"] != dir || body["request_id"] != "r1" {
		t.Fatalf("载荷必须原样转发：%+v", body)
	}
	if args, _ := body["arguments"].(map[string]any); args["command"] != "echo hi" {
		t.Fatalf("arguments 必须原样转发：%+v", body)
	}
	if lines := h.logLines(); len(lines) != 0 {
		t.Fatalf("放行不应写拒绝审计：%v", lines)
	}

	// 第二次（同 instance）→ 工具面命中短 TTL 缓存，不再拉取 tools/list。
	if _, err := h.call(t, args); err != nil {
		t.Fatalf("第二次调用：%v", err)
	}
	if got := h.listCount(); got != 1 {
		t.Fatalf("工具面应按 instance 缓存（期望 1 次 tools/list），实际 %d", got)
	}
}

// TestToolGateRejectsNotChonkpilotProject：判据 1 —— `<work_dir>/.chonkpilot` 必须是它自己，
// 不认父目录；缺失 / 空 work_dir 同样拒绝；拒绝只回桥错误（不发 mcp-tools-call）+ 一行审计。
func TestToolGateRejectsNotChonkpilotProject(t *testing.T) {
	h := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})

	parent := mkProject(t)
	sub := filepath.Join(parent, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	registeredInstance(t, h.s, "win-1", sub, "") // 实例也在：只让判据 1 失败

	_, err := h.call(t, map[string]any{"name": "task_run", "work_dir": sub, "request_id": "r1"})
	if codeOf(err) != ReasonNotAChonkPilotProject {
		t.Fatalf("父目录有 .chonkpilot 不得放行：%v", err)
	}
	if !strings.Contains(err.Error(), ReasonNotAChonkPilotProject+":") {
		t.Fatalf("错误文本须含契约码：%v", err)
	}
	if h.callCount() != 0 {
		t.Fatal("拒绝时不得发 mcp-tools-call")
	}
	norm, _ := normalizeWorkDir(sub)
	assertAudit(t, h.logLines(), "task_run", norm, ReasonNotAChonkPilotProject)

	// 空 / 非法 work_dir
	h2 := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	if _, err := h2.call(t, map[string]any{"name": "task_run"}); codeOf(err) != ReasonNotAChonkPilotProject {
		t.Fatalf("缺 work_dir 应 not_a_chonkpilot_project：%v", err)
	}
	if _, err := h2.call(t, map[string]any{"name": "task_run", "work_dir": filepath.Join(t.TempDir(), "missing")}); codeOf(err) != ReasonNotAChonkPilotProject {
		t.Fatalf("不存在的 work_dir 应 not_a_chonkpilot_project：%v", err)
	}
	if h2.callCount() != 0 {
		t.Fatal("拒绝时不得发 mcp-tools-call")
	}
}

// TestToolGateRejectsToolNotAllowed：判据 2 —— name 必须在该 workdir 实例的已装配工具面里；
// 工具面为空（gateway 未起 / 无装配）同样拒绝。
func TestToolGateRejectsToolNotAllowed(t *testing.T) {
	h := newGateHarness(t, map[string]any{"name": "file_read", "scope": ""})
	dir := mkProject(t)
	registeredInstance(t, h.s, "win-1", dir, "")

	_, err := h.call(t, map[string]any{"name": "task_run", "work_dir": dir, "request_id": "r1"})
	if codeOf(err) != ReasonToolNotAllowed {
		t.Fatalf("未装配的工具应 tool_not_allowed：%v", err)
	}
	if h.callCount() != 0 {
		t.Fatal("拒绝时不得发 mcp-tools-call")
	}
	norm, _ := normalizeWorkDir(dir)
	assertAudit(t, h.logLines(), "task_run", norm, ReasonToolNotAllowed)

	// 空 name → 同样不放行
	h2 := newGateHarness(t, map[string]any{"name": "file_read", "scope": ""})
	registeredInstance(t, h2.s, "win-1", dir, "")
	if _, err := h2.call(t, map[string]any{"work_dir": dir}); codeOf(err) != ReasonToolNotAllowed {
		t.Fatalf("空 name 应 tool_not_allowed：%v", err)
	}

	// 工具面为空（gateway 未起 / 未装配）
	h3 := newGateHarness(t)
	registeredInstance(t, h3.s, "win-1", dir, "")
	if _, err := h3.call(t, map[string]any{"name": "task_run", "work_dir": dir, "request_id": "r1"}); codeOf(err) != ReasonToolNotAllowed {
		t.Fatalf("空工具面应 tool_not_allowed：%v", err)
	}
}

// TestToolGateRejectsWorkDirNotOpen：判据 3 —— 宿主侧必须有该 work_dir 的活动实例；
// 别的 work_dir 的实例不算。
func TestToolGateRejectsWorkDirNotOpen(t *testing.T) {
	h := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	dir := mkProject(t)
	other := mkProject(t)
	registeredInstance(t, h.s, "win-other", other, "")

	_, err := h.call(t, map[string]any{"name": "task_run", "work_dir": dir, "request_id": "r1"})
	if codeOf(err) != ReasonWorkDirNotOpen {
		t.Fatalf("未打开的 work_dir 应 work_dir_not_open：%v", err)
	}
	if h.callCount() != 0 {
		t.Fatal("拒绝时不得发 mcp-tools-call")
	}
	norm, _ := normalizeWorkDir(dir)
	assertAudit(t, h.logLines(), "task_run", norm, ReasonWorkDirNotOpen)

	// 子窗口（parent_instance 非空）也算「活动实例」（任一窗口即可，不要求顶层主窗口）。
	h2 := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	registeredInstance(t, h2.s, "chat-1", dir, "main-1")
	if _, err := h2.call(t, map[string]any{"name": "task_run", "work_dir": dir, "request_id": "r1"}); err != nil {
		t.Fatalf("任一活动实例即可放行：%v", err)
	}
	if h2.callCount() != 1 {
		t.Fatalf("应转发 1 次，实际 %d", h2.callCount())
	}
}

// TestToolGateToolFaceUnion：同一 work_dir 多个活动实例时，判据 2 取**并集** ——
// 工具只装在子窗口实例（scope=chat-1）的工具面里，经该 workdir 调用同样放行。
func TestToolGateToolFaceUnion(t *testing.T) {
	h := newGateHarness(t)
	dir := mkProject(t)
	h.faceByInst = map[string][]map[string]any{
		"win-1":  nil,
		"chat-1": {{"name": "task_run", "scope": "chat-1"}},
	}
	registeredInstance(t, h.s, "win-1", dir, "")
	registeredInstance(t, h.s, "chat-1", dir, "win-1")

	if _, err := h.call(t, map[string]any{"name": "task_run", "work_dir": dir, "request_id": "r1"}); err != nil {
		t.Fatalf("同 workdir 多实例应取工具面并集：%v", err)
	}
	if h.callCount() != 1 {
		t.Fatalf("应转发 1 次，实际 %d", h.callCount())
	}
}

// TestToolGateNormalizesWorkDirCase：路径大小写不敏感（Windows）；实例登记与入参大小写不同也命中。
func TestToolGateNormalizesWorkDirCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("大小写不敏感是 Windows 路径语义")
	}
	h := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	dir := mkProject(t)
	registeredInstance(t, h.s, "win-1", strings.ToUpper(dir), "")

	if _, err := h.call(t, map[string]any{"name": "task_run", "work_dir": strings.ToLower(dir), "request_id": "r1"}); err != nil {
		t.Fatalf("大小写不同应归一后命中：%v", err)
	}
}

// TestToolGateNormalizesWorkDirDotDot：`..` / `.` 归一后按真实目录判定 ——
// 回到项目内 → 放行；逃到父目录（其下虽有项目的 .chonkpilot）→ 不放行。
func TestToolGateNormalizesWorkDirDotDot(t *testing.T) {
	h := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	dir := mkProject(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	registeredInstance(t, h.s, "win-1", dir, "")

	inside := filepath.Join(dir, "sub", "..", ".")
	if _, err := h.call(t, map[string]any{"name": "task_run", "work_dir": inside, "request_id": "r1"}); err != nil {
		t.Fatalf("`sub/..` 归一后应回到项目内并放行：%v", err)
	}

	parent := filepath.Dir(dir)
	_, err := h.call(t, map[string]any{"name": "task_run", "work_dir": parent, "request_id": "r2"})
	if codeOf(err) != ReasonNotAChonkPilotProject {
		t.Fatalf("父目录不得借子的 .chonkpilot 放行：%v", err)
	}
	if h.callCount() != 1 {
		t.Fatalf("只有放行那次应转发，实际 %d 次", h.callCount())
	}
}

// TestToolGateSymlinkEscape：目录链接按**解析后**的路径判定 ——
// 指向已打开的项目 → 放行（证明归一跟随链接）；指向项目外（那里同样是合法项目但未打开）
// → 拒绝，且**不借**链接所在目录的登记（证明不按原始路径放行）。
//
// 环境注：Windows 下创建符号链接需特权、目录联接（junction）的解析又随环境而异，故用
// `evalSymlinks` 注入模拟链接解析（真实链接语义 = filepath.EvalSymlinks，见 toolgate.go）。
func TestToolGateSymlinkEscape(t *testing.T) {
	dir := mkProject(t)                        // 已打开的项目
	root := mkProject(t)                       // 链接所在目录（也是已打开的项目）
	outside := mkProject(t)                    // 项目外：合法项目，但**未打开**
	linkTo := filepath.Join(root, "link-to")   // 链接：→ dir
	linkOut := filepath.Join(root, "link-out") // 链接：→ outside

	orig := evalSymlinks
	evalSymlinks = func(p string) (string, error) {
		switch workDirKey(p) {
		case workDirKey(linkTo):
			return dir, nil
		case workDirKey(linkOut):
			return outside, nil
		}
		return orig(p)
	}
	t.Cleanup(func() { evalSymlinks = orig })

	h := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	registeredInstance(t, h.s, "win-1", dir, "")
	if _, err := h.call(t, map[string]any{"name": "task_run", "work_dir": linkTo, "request_id": "r1"}); err != nil {
		t.Fatalf("指向已打开项目的目录链接应放行：%v", err)
	}

	// 链接指向项目外（未打开）→ 拒绝；root 已打开，但不得借它的登记
	h2 := newGateHarness(t, map[string]any{"name": "task_run", "scope": ""})
	registeredInstance(t, h2.s, "win-1", root, "")
	_, err := h2.call(t, map[string]any{"name": "task_run", "work_dir": linkOut, "request_id": "r1"})
	if codeOf(err) != ReasonWorkDirNotOpen {
		t.Fatalf("目录链接逃逸到未打开的项目应拒绝：%v", err)
	}
	if h2.callCount() != 0 {
		t.Fatal("拒绝时不得发 mcp-tools-call")
	}
}
