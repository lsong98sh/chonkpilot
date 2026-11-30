package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
	"github.com/lsong98sh/chonkpilot-plugin-framework/runtime/instance"
	"github.com/lsong98sh/chonkpilot-util/pathx"

	"github.com/chonkpilot/chonkpilot-workspace/layout"
)

// instanceOrder 是工作区对 `instance-register` / `instance-exit` 的订阅顺序（P5 步骤 1）。
//
// 取 **-1** = 先于共通实例视图（`instance.Manager.Start` 的 order 0）执行：本包在
// 自己的回调里驱动 `instance.Manager.HandleRegister/HandleExit`，因此读到的实例状态
// **恒为本条事件处理后的确定值**（不依赖两个订阅者的注册先后）；后者随后的同名处理
// 幂等（同 id 重复登记 / 重复退出均无副作用）。
const instanceOrder = -1

// Options 是 Manager 构造参数。
type Options struct {
	// Logf 诊断输出（nil = slog.Warn）。
	Logf func(format string, args ...any)
	// Instances 是共通的实例视图（单一数据源，P5 步骤 1 / C15）。nil = 本包自建一个
	// **不自订阅**的 `instance.Manager`（由本包的回调驱动），行为与注入共享视图一致。
	// 宿主装配期应注入与 server / mqpolicy 相同的实例视图，避免多份投影。
	Instances *instance.Manager
	// Projects 是工作区项目清单的持久化端口（usr 库 `projects` 表）。nil = 不持久化
	// （测试 / CLI 等无 usr 库形态），运行期行为与旧版一致。
	Projects ProjectStore
	// SessionMeta 是会话归档/置顶写入端口（`workspace-action` 的 session 分支用）。
	// nil = 未接线（该分支回明确错误）；装配期也可用 SetSessionMetaOps 晚绑定。
	SessionMeta SessionMetaOps
}

// SessionMetaOps 是 workspace-action 的会话写入端口（由宿主用数据面实现；
// workspace 包不依赖 data）。归档运行中的会话仍由调用方先 llm-cancel。
type SessionMetaOps interface {
	SetSessionMeta(instanceID, workDir, dataDir, sessionID, dialogID string, archived, pinned *bool) error
}

// ProjectMeta 是工作区树的一项持久化元数据（usr 库 `projects` 表；键 = 归一 work_dir）。
//
// 只承载「用户级清单 + 显示偏好」：work_dir/data_dir 是项目身份，Label 是显示别名
// （不改磁盘目录），Sort 是项目分区内的顺序，Pinned/ShowArchived 是置顶与归档显示开关。
type ProjectMeta struct {
	WorkDir      string
	DataDir      string
	Label        string
	Sort         float64
	Pinned       bool
	ShowArchived bool
}

// ProjectStore 是 `projects` 表的持久化端口（由宿主用 usr 库实现；workspace 包不依赖 data）。
type ProjectStore interface {
	List() ([]ProjectMeta, error)
	Upsert(meta ProjectMeta) error
	UpsertMany(metas []ProjectMeta) error
	Delete(workDir string) error
}

// Space 是一个工作区快照（**不持有实例集合**：实例视图唯一来源 = instance.Manager）。
type Space struct {
	Layout
	OpenedAt time.Time
	// Pinned 表示项目由工作区树显式打开（不随最后一个实例退出而关闭）。
	Pinned bool
}

// Manager 是工作区管理器（进程内单例）。
type Manager struct {
	bus  mq.Bus
	logf func(format string, args ...any)

	// inst 是实例视图（唯一数据源）：Resolve / InstanceIDs / 开闭判定全部读它。
	inst *instance.Manager
	// ownsInst = true 表示 inst 由本包自建（Stop 时一并停用）。
	ownsInst bool

	// router 是 MQ 分发业务策略（PM 的 `Route`，P5 步骤 3）；与 host 的 mqpolicy 共享同一份。
	router *Router

	mu     sync.Mutex
	spaces map[string]*Space       // key = normKey(work_dir)
	meta   map[string]*ProjectMeta // key = normKey(work_dir)；usr projects 表的内存投影
	ops    ProjectOps              // 窗口/会话动作端口（nil = 未接线；见 pm.go）
	store  ProjectStore            // nil = 不持久化
	// sessionMeta 是 workspace-action 的会话写入端口（nil = 未接线）。
	sessionMeta SessionMetaOps

	subs []mq.Sub
}

// New 构造工作区管理器（未启动，调用 Start 后开始订阅）。
func New(bus mq.Bus, opts Options) *Manager {
	logf := opts.Logf
	if logf == nil {
		logf = func(format string, args ...any) { slog.Warn(format, args...) }
	}
	inst := opts.Instances
	owns := false
	if inst == nil {
		inst = instance.New(bus)
		owns = true
	}
	m := &Manager{
		bus:         bus,
		logf:        logf,
		inst:        inst,
		ownsInst:    owns,
		router:      NewRouter(),
		spaces:      make(map[string]*Space),
		meta:        make(map[string]*ProjectMeta),
		store:       opts.Projects,
		sessionMeta: opts.SessionMeta,
	}
	// 路由反查视图默认 = 本 PM 的实例视图（单源；宿主可经 SetInstanceWorkDir 覆盖为等价实现）。
	m.router.SetInstanceWorkDir(func(instanceID string) (string, bool) {
		info, ok := m.inst.Lookup(instanceID)
		if !ok || info.WorkDir == "" {
			return "", false
		}
		return info.WorkDir, true
	})
	return m
}

// Instances 返回本管理器使用的实例视图（单一数据源）。
// 宿主可据此把同一视图注入其它消费者（mqpolicy / 插件桥）。
func (m *Manager) Instances() *instance.Manager { return m.inst }

// Start 订阅实例生命周期（instance-register / instance-exit），开始维护工作区打开态。
func (m *Manager) Start(_ context.Context) error {
	for _, s := range []struct {
		subject string
		h       func(context.Context, string, *mq.Value) error
	}{
		{msgkeys.TopicInstanceRegister, m.onRegister},
		{msgkeys.TopicInstanceExit, m.onExit},
		{msgkeys.TopicGuiProjectAdd, m.onProjectRegister},
		{msgkeys.TopicGuiProjectRemove, m.onProjectUnregister},
		{msgkeys.TopicGuiProjectList, m.onProjectList},
		{msgkeys.TopicGuiProjectUpdate, m.onProjectUpdate},
		{msgkeys.TopicWorkspaceAction, m.onWorkspaceAction},
	} {
		sub, err := m.bus.On(s.subject, instanceOrder, s.h)
		if err != nil {
			m.Stop()
			return err
		}
		m.subs = append(m.subs, sub)
	}
	// 载入持久化项目清单（usr projects 表）→ 仅 meta 投影，不注册为 space：
	// 打开态仍由实例注册/显式 add 驱动，清单本身用于「全部显示」与显示名/顺序/置顶。
	m.loadProjectMeta()
	return nil
}

// loadProjectMeta 从持久化端口载入项目元数据（失败仅告警，不阻塞启动）。
func (m *Manager) loadProjectMeta() {
	if m.store == nil {
		return
	}
	rows, err := m.store.List()
	if err != nil {
		m.logf("workspace: load projects failed: %v", err)
		return
	}
	m.mu.Lock()
	for _, r := range rows {
		key := normKey(r.WorkDir)
		if key == "" {
			continue
		}
		cp := r
		m.meta[key] = &cp
	}
	m.mu.Unlock()
}

// Stop 退订并清空内存态（不删任何磁盘内容）。
func (m *Manager) Stop() {
	for _, s := range m.subs {
		_ = s.Unsubscribe()
	}
	m.subs = nil
	m.mu.Lock()
	m.spaces = make(map[string]*Space)
	m.meta = make(map[string]*ProjectMeta)
	m.mu.Unlock()
	if m.ownsInst && m.inst != nil {
		m.inst.Stop()
	}
}

// Resolve 按实例解析工作区（未登记 → false）。
func (m *Manager) Resolve(instanceID string) (Space, bool) {
	if instanceID == "" {
		return Space{}, false
	}
	// 实例 → work_dir 的唯一来源（本包不再自建 byInst 投影）。
	info, ok := m.inst.Lookup(instanceID)
	if !ok || info.WorkDir == "" {
		return Space{}, false
	}
	m.mu.Lock()
	s := m.spaces[normKey(info.WorkDir)]
	var sp Space
	if s != nil {
		sp = s.snapshot()
	} else {
		ok = false
	}
	m.mu.Unlock()
	return sp, ok
}

// Get 按工作目录取工作区快照（大小写不敏感，Windows 口径）。
func (m *Manager) Get(workDir string) (Space, bool) {
	m.mu.Lock()
	s := m.spaces[normKey(workDir)]
	var sp Space
	ok := s != nil
	if ok {
		sp = s.snapshot()
	}
	m.mu.Unlock()
	return sp, ok
}

// List 返回全部打开中的工作区快照（无序）。
func (m *Manager) List() []Space {
	m.mu.Lock()
	out := make([]Space, 0, len(m.spaces))
	for _, s := range m.spaces {
		out = append(out, s.snapshot())
	}
	m.mu.Unlock()
	return out
}

// RegisterProject 显式注册一个项目（工作区树“添加 workdir”）：不要求任何 instance 绑定，
// 也不打开隐藏窗口。已存在 → 幂等并转为 pinned。
func (m *Manager) RegisterProject(workDir, dataDir string) (Space, error) {
	wd := strings.TrimSpace(workDir)
	if wd == "" {
		return Space{}, fmt.Errorf("workspace: work_dir is required")
	}
	// 只接受**已存在的绝对目录**：项目路径来自原生目录选择器 / 已验证的注册表，
	// 不接受前端或插件传入的任意字符串（否则一个拼写错误就会在磁盘别处建数据根）。
	if !filepath.IsAbs(wd) {
		return Space{}, fmt.Errorf("workspace: work_dir must be an absolute path: %s", wd)
	}
	if fi, err := os.Stat(wd); err != nil {
		return Space{}, fmt.Errorf("workspace: work_dir is not accessible: %s: %w", wd, err)
	} else if !fi.IsDir() {
		return Space{}, fmt.Errorf("workspace: work_dir is not a directory: %s", wd)
	}
	if dd := strings.TrimSpace(dataDir); dd != "" && !filepath.IsAbs(dd) {
		return Space{}, fmt.Errorf("workspace: data_dir must be an absolute path: %s", dd)
	}
	lay := layout.Of(wd, dataDir)
	layout.EnsureDirs(lay, m.logf)
	key := normKey(lay.WorkDir)
	m.mu.Lock()
	sp := m.spaces[key]
	created := sp == nil
	if created {
		sp = &Space{Layout: lay, OpenedAt: time.Now()}
		m.spaces[key] = sp
	}
	sp.Pinned = true
	snap := sp.snapshot()
	m.mu.Unlock()
	if created {
		m.emit(msgkeys.TopicWorkdirOpened, lay.WorkDir, lay.DataDir, "")
	}
	m.ensureMeta(lay.WorkDir, lay.DataDir)
	return snap, nil
}

// UnregisterProject 显式移除一个项目。仍有活动实例 → 拒绝（避免把正在运行的窗口工作区摘掉）。
// 无活动实例时同时删除持久化清单行（含 meta-only 项目：从未在本进程打开过的持久化项目）。
func (m *Manager) UnregisterProject(workDir string) bool {
	key := normKey(workDir)
	m.mu.Lock()
	sp := m.spaces[key]
	meta := m.meta[key]
	if sp == nil && meta == nil {
		m.mu.Unlock()
		return false
	}
	if sp != nil && m.hasInstancesLocked(sp.WorkDir) {
		m.mu.Unlock()
		return false
	}
	wd := strings.TrimSpace(workDir)
	if sp != nil {
		wd = sp.WorkDir
		delete(m.spaces, key)
	} else if meta != nil {
		wd = meta.WorkDir
	}
	delete(m.meta, key)
	m.mu.Unlock()
	if sp != nil {
		m.emit(msgkeys.TopicWorkdirClosed, sp.WorkDir, sp.DataDir, "")
	}
	if m.store != nil {
		if err := m.store.Delete(wd); err != nil {
			m.logf("workspace: delete project row %q failed: %v", wd, err)
		}
	}
	m.emitProjectChanged()
	return true
}

// ProjectView 是工作区树的一项（持久化清单 ∪ 当前打开态）。
type ProjectView struct {
	WorkDir      string
	DataDir      string
	PrjDir       string
	PrjUsrDir    string
	Label        string
	Sort         float64
	Pinned       bool
	ShowArchived bool
	Open         bool
}

// Projects 返回工作区清单（含从未在本进程打开过的持久化项目）：
// 置顶区在前，区内按 Sort 升序（持久化顺序），同序按路径稳定排序。
func (m *Manager) Projects() []ProjectView {
	m.mu.Lock()
	keys := make(map[string]bool, len(m.meta)+len(m.spaces))
	for k := range m.meta {
		keys[k] = true
	}
	for k := range m.spaces {
		keys[k] = true
	}
	out := make([]ProjectView, 0, len(keys))
	for key := range keys {
		meta := m.meta[key]
		sp := m.spaces[key]
		var wd, dd string
		var lay layout.Layout
		open := sp != nil
		if open {
			lay = sp.Layout
			wd, dd = sp.WorkDir, sp.DataDir
		} else if meta != nil {
			wd, dd = meta.WorkDir, meta.DataDir
			lay = layout.Of(wd, dd)
		}
		if wd == "" {
			continue
		}
		pv := ProjectView{
			WorkDir:   lay.WorkDir,
			DataDir:   lay.DataDir,
			PrjDir:    lay.PrjDir,
			PrjUsrDir: lay.PrjUsrDir,
			Label:     filepath.Base(wd),
			Open:      open,
		}
		if pv.WorkDir == "" {
			pv.WorkDir = wd
		}
		if meta != nil {
			if meta.Label != "" {
				pv.Label = meta.Label
			}
			pv.Sort = meta.Sort
			pv.Pinned = meta.Pinned
			pv.ShowArchived = meta.ShowArchived
		}
		out = append(out, pv)
	}
	m.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return strings.ToLower(out[i].WorkDir) < strings.ToLower(out[j].WorkDir)
	})
	return out
}

// RegisteredProjects 返回全部显式注册（pinned）的项目快照（兼容旧调用方）。
func (m *Manager) RegisteredProjects() []Space {
	m.mu.Lock()
	out := make([]Space, 0, len(m.spaces))
	for _, s := range m.spaces {
		if s.Pinned {
			out = append(out, s.snapshot())
		}
	}
	m.mu.Unlock()
	return out
}

// ensureMeta 确保项目的持久化元数据存在（新项目追加到清单尾部），变化时落库。
func (m *Manager) ensureMeta(workDir, dataDir string) {
	key := normKey(workDir)
	if key == "" {
		return
	}
	m.mu.Lock()
	meta := m.meta[key]
	created := false
	changed := false
	if meta == nil {
		meta = &ProjectMeta{WorkDir: workDir, DataDir: dataDir, Sort: m.nextSortLocked()}
		m.meta[key] = meta
		created = true
	} else {
		if meta.WorkDir == "" && workDir != "" {
			meta.WorkDir = workDir
			changed = true
		}
		if meta.DataDir == "" && dataDir != "" {
			meta.DataDir = dataDir
			changed = true
		}
	}
	cp := *meta
	m.mu.Unlock()
	if (created || changed) && m.store != nil {
		if err := m.store.Upsert(cp); err != nil {
			m.logf("workspace: upsert project row %q failed: %v", cp.WorkDir, err)
		}
	}
	if created || changed {
		m.emitProjectChanged()
	}
}

// nextSortLocked 返回清单末尾的下一个排序值（1024 间隔，便于插入）。调用方须持 m.mu。
func (m *Manager) nextSortLocked() float64 {
	var max float64
	for _, meta := range m.meta {
		if meta.Sort > max {
			max = meta.Sort
		}
	}
	if len(m.meta) == 0 {
		return 0
	}
	return max + 1024
}

// InstanceIDs 返回某工作区当前活动实例 id（无序；事件定向投递用）。
// 唯一来源 = instance.Manager（同 work_dir，大小写 / 分隔符不敏感）。
func (m *Manager) InstanceIDs(workDir string) []string {
	if strings.TrimSpace(workDir) == "" {
		return nil
	}
	all := m.inst.List()
	ids := make([]string, 0, len(all))
	for _, in := range all {
		if pathx.Same(in.WorkDir, workDir) {
			ids = append(ids, in.ID)
		}
	}
	return ids
}

// Check 校验 p 在该工作区内（词法 + 真实路径），返回词法绝对路径。
func (m *Manager) Check(sp Space, p string) (string, bool) {
	return layout.AbsWithin(sp.WorkDir, p)
}

// ─── 显式项目注册（工作区树；不依赖窗口实例）─────────────

func (m *Manager) onProjectRegister(_ context.Context, _ string, v *mq.Value) error {
	var req struct {
		WorkDir string `json:"work_dir"`
		DataDir string `json:"data_dir"`
	}
	if err := json.Unmarshal(v.Payload, &req); err != nil {
		v.Result = map[string]any{"ok": false, "error": "bad request"}
		return nil
	}
	sp, err := m.RegisterProject(req.WorkDir, req.DataDir)
	if err != nil {
		v.Result = map[string]any{"ok": false, "error": err.Error()}
		return nil
	}
	v.Result = map[string]any{"ok": true, "project": m.projectViewByWorkDir(sp.WorkDir)}
	return nil
}

func (m *Manager) onProjectUnregister(_ context.Context, _ string, v *mq.Value) error {
	var req struct {
		WorkDir string `json:"work_dir"`
	}
	if err := json.Unmarshal(v.Payload, &req); err != nil {
		v.Result = map[string]any{"ok": false, "error": "bad request"}
		return nil
	}
	removed := m.UnregisterProject(req.WorkDir)
	v.Result = map[string]any{"ok": true, "removed": removed}
	return nil
}

func (m *Manager) onProjectList(_ context.Context, _ string, v *mq.Value) error {
	list := m.Projects()
	projects := make([]map[string]any, 0, len(list))
	for _, p := range list {
		projects = append(projects, projectViewOf(p))
	}
	v.Result = map[string]any{"ok": true, "projects": projects}
	return nil
}

// onProjectUpdate 处理项目元数据更新：label（显示名）/ order（全量顺序）/ pinned / show_archived。
// 不改磁盘目录；order 是数组顺序的唯一权威（前端拖拽后整组提交）。
func (m *Manager) onProjectUpdate(_ context.Context, _ string, v *mq.Value) error {
	var req struct {
		WorkDir      string   `json:"work_dir"`
		Label        *string  `json:"label"`
		Order        []string `json:"order"`
		Pinned       *bool    `json:"pinned"`
		ShowArchived *bool    `json:"show_archived"`
	}
	if err := json.Unmarshal(v.Payload, &req); err != nil {
		v.Result = map[string]any{"ok": false, "error": "bad request"}
		return nil
	}
	m.applyProjectUpdate(req.WorkDir, req.Label, req.Order, req.Pinned, req.ShowArchived)
	v.Result = map[string]any{"ok": true}
	return nil
}

// applyProjectUpdate 在锁内改 meta，锁外批量落库（避免持锁做 IO）。
func (m *Manager) applyProjectUpdate(workDir string, label *string, order []string, pinned, showArchived *bool) {
	changed := map[string]ProjectMeta{}
	m.mu.Lock()
	// 顺序：数组下标 × 1024（与 nextSortLocked 同量纲；置顶分区由 Pinned 单独决定）。
	for i, wd := range order {
		wd = strings.TrimSpace(wd)
		key := normKey(wd)
		if key == "" {
			continue
		}
		meta := m.meta[key]
		if meta == nil {
			meta = &ProjectMeta{WorkDir: wd}
			m.meta[key] = meta
		}
		meta.Sort = float64(i * 1024)
		changed[key] = *meta
	}
	// 单项目字段（label / pinned / show_archived）。
	key := normKey(workDir)
	if key != "" {
		meta := m.meta[key]
		if meta == nil {
			meta = &ProjectMeta{WorkDir: strings.TrimSpace(workDir), Sort: m.nextSortLocked()}
			m.meta[key] = meta
		}
		if label != nil {
			l := strings.TrimSpace(*label)
			if l == "" {
				l = filepath.Base(meta.WorkDir)
			}
			meta.Label = l
		}
		if pinned != nil {
			meta.Pinned = *pinned
		}
		if showArchived != nil {
			meta.ShowArchived = *showArchived
		}
		changed[key] = *meta
	}
	m.mu.Unlock()
	if m.store == nil || len(changed) == 0 {
		if len(changed) > 0 {
			m.emitProjectChanged()
		}
		return
	}
	list := make([]ProjectMeta, 0, len(changed))
	for _, meta := range changed {
		list = append(list, meta)
	}
	if err := m.store.UpsertMany(list); err != nil {
		m.logf("workspace: batch upsert project rows failed: %v", err)
	}
	m.emitProjectChanged()
}

// emitProjectChanged 广播项目清单快照（gui.project.changed）。
//
// **全局**：不带 instance_id / work_dir —— 工作区清单来自 usr 库、对所有窗口可见；
// 若带 work_dir 会被路由收紧到同项目窗口，导致「窗口 A 绑定项目 X 时看不到项目 Y 的改名」。
// 载荷 = 全量项目视图（含 label/pinned/show_archived/open）+ work_dir 顺序（meta Sort 升序，
// 与前端 projectOrder 同口径），窗口据此整体收敛，无需重新拉 gui.project.list。
func (m *Manager) emitProjectChanged() {
	if m == nil || m.bus == nil {
		return
	}
	list := m.Projects()
	projects := make([]map[string]any, 0, len(list))
	for _, p := range list {
		projects = append(projects, projectViewOf(p))
	}
	m.mu.Lock()
	metas := make([]ProjectMeta, 0, len(m.meta))
	for _, meta := range m.meta {
		metas = append(metas, *meta)
	}
	m.mu.Unlock()
	sort.Slice(metas, func(i, j int) bool {
		if metas[i].Sort != metas[j].Sort {
			return metas[i].Sort < metas[j].Sort
		}
		return metas[i].WorkDir < metas[j].WorkDir
	})
	order := make([]string, 0, len(metas))
	for _, meta := range metas {
		order = append(order, meta.WorkDir)
	}
	raw, err := json.Marshal(map[string]any{"projects": projects, "order": order})
	if err != nil {
		m.logf("workspace: marshal project changed failed: %v", err)
		return
	}
	_ = m.bus.Publish(msgkeys.TopicGuiProjectChanged, raw)
}

// projectViewByWorkDir 返回单个项目的工作区视图（未找到 → 最小视图）。
func (m *Manager) projectViewByWorkDir(workDir string) map[string]any {
	key := normKey(workDir)
	for _, p := range m.Projects() {
		if normKey(p.WorkDir) == key {
			return projectViewOf(p)
		}
	}
	return projectViewOf(ProjectView{WorkDir: workDir, Label: filepath.Base(workDir)})
}

// projectViewOf 是 gui.project.* 的项目行形状（列表与 add 结果共用）。
func projectViewOf(p ProjectView) map[string]any {
	label := p.Label
	if label == "" && p.WorkDir != "" {
		label = filepath.Base(p.WorkDir)
	}
	return map[string]any{
		"work_dir":      p.WorkDir,
		"data_dir":      p.DataDir,
		"prj_dir":       p.PrjDir,
		"prjusr_dir":    p.PrjUsrDir,
		"label":         label,
		"pinned":        p.Pinned,
		"show_archived": p.ShowArchived,
		"open":          p.Open,
	}
}

// ─── 实例生命周期 ───────────────────────────────────────

func (m *Manager) onRegister(_ context.Context, _ string, v *mq.Value) error {
	var req struct {
		InstanceID string `json:"instance_id"`
		WorkDir    string `json:"work_dir"`
		DataDir    string `json:"data_dir"`
	}
	_ = json.Unmarshal(v.Payload, &req)
	if req.InstanceID == "" || req.WorkDir == "" {
		return nil
	}
	// 单一写者：由本回调驱动唯一实例视图（order -1，先于 instance.Manager 自订阅）。
	if err := m.inst.HandleRegister(v.Payload); err != nil {
		m.logf("workspace: register %q rejected: %v", req.InstanceID, err)
		return nil
	}
	key := normKey(req.WorkDir)

	m.mu.Lock()
	if m.spaces[key] == nil {
		lay := layout.Of(req.WorkDir, req.DataDir)
		layout.EnsureDirs(lay, m.logf)
		m.spaces[key] = &Space{Layout: lay, OpenedAt: time.Now()}
		m.mu.Unlock()
		m.emit(msgkeys.TopicWorkdirOpened, lay.WorkDir, lay.DataDir, req.InstanceID)
		// 「打开过的项目」全部进入持久化清单（窗口打开即用户可见的工作区项目）。
		m.ensureMeta(lay.WorkDir, lay.DataDir)
		return nil
	}
	m.mu.Unlock()
	m.ensureMeta(req.WorkDir, req.DataDir)
	// 实例改绑工作区（少见）：旧工作区若无实例则摘除（**不发 closed**，与改前一致）。
	m.reapSilently()
	return nil
}

func (m *Manager) onExit(_ context.Context, _ string, v *mq.Value) error {
	var req struct {
		InstanceID string `json:"instance_id"`
	}
	_ = json.Unmarshal(v.Payload, &req)
	if req.InstanceID == "" {
		return nil
	}
	// 先取退出实例的工作目录，再从唯一实例视图摘除（order -1：此刻记录仍在）。
	info, known := m.inst.Lookup(req.InstanceID)
	_ = m.inst.HandleExit(v.Payload)
	if !known || info.WorkDir == "" {
		return nil
	}
	key := normKey(info.WorkDir)

	m.mu.Lock()
	sp := m.spaces[key]
	// 同 work_dir 仍有其它实例，或项目由工作区树显式打开 → 工作区保持打开。
	if sp == nil || sp.Pinned || m.hasInstancesLocked(info.WorkDir) {
		m.mu.Unlock()
		return nil
	}
	delete(m.spaces, key)
	m.mu.Unlock()
	m.emit(msgkeys.TopicWorkdirClosed, sp.Layout.WorkDir, sp.Layout.DataDir, req.InstanceID)
	return nil
}

// reapSilently 摘除「已无实例」的工作区（不发事件；register 改绑场景用）。
func (m *Manager) reapSilently() {
	m.mu.Lock()
	for key, sp := range m.spaces {
		if !sp.Pinned && !m.hasInstancesLocked(sp.WorkDir) {
			delete(m.spaces, key)
		}
	}
	m.mu.Unlock()
}

// hasInstancesLocked 判定某 work_dir 是否仍有活动实例（唯一来源 = instance.Manager）。
// 调用方须持 m.mu。
func (m *Manager) hasInstancesLocked(workDir string) bool {
	for _, in := range m.inst.List() {
		if pathx.Same(in.WorkDir, workDir) {
			return true
		}
	}
	return false
}

// emit 广播工作区事件（61 §2.5）：{work_dir, instance_id, data_dir}。
func (m *Manager) emit(topic, workDir, dataDir, instanceID string) {
	payload := map[string]any{
		msgkeys.FieldWorkDir:    workDir,
		msgkeys.FieldInstanceId: instanceID,
	}
	if dataDir != "" {
		payload[msgkeys.FieldDataDir] = dataDir
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		m.logf("workspace: marshal %s failed: %v", topic, err)
		return
	}
	_ = m.bus.Publish(topic, raw)
}

func (s *Space) snapshot() Space {
	return Space{Layout: s.Layout, OpenedAt: s.OpenedAt, Pinned: s.Pinned}
}

// normKey 归一工作目录键（Clean + 大小写不敏感，Windows 口径）。
//
// **分隔符必须归一**：注册键来自宿主 `--work-dir`（Windows 反斜杠），而前端部分入口
// （FileTree / CodeView 首屏 `setWorkDir`）以 POSIX 形态（`E:/a/b`）传 work_dir。
// 若只做 trim+lower，同一项目会对应两个键 → `Manager.Get` 未命中 → filesys 回
// `work dir not bound for instance`（2026-11-21 全量 e2e 实测：预置工程后展开目录/预览失败）。
func normKey(workDir string) string {
	wd := strings.TrimSpace(workDir)
	if wd == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(wd))
}
