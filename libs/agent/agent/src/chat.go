package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Chat 是唯一公开的会话聚合：单聊/群聊模式、生命周期、状态快照、事件订阅。
//
// 并发模型：一个 Chat 一条 mailbox + 一个 loop goroutine；loop 是全部可变状态的
// 唯一 writer。外部读者只读 atomic 快照（State/Snapshot/Members）。
type Chat struct {
	a       *Agent
	id      string
	scope   Scope
	storage StorageMode
	opts    ChatOptions
	store   Store
	// cmdStore 非 nil 表示底层 Store 支持 durable mailbox（CommandStore）。
	// 为 nil 时 enqueue 退回纯内存邮箱，行为与旧运行时一致。
	cmdStore CommandStore
	// cmdBatch 非 nil 表示 Store 支持批量删除命令日志（CommandBatchStore）。
	// 为 nil 时 clearDurable 回退逐条 RemoveCommand。
	cmdBatch CommandBatchStore
	// clearQ 是待删除的命令日志行队列；由 loop push、独立 goroutine 批量提交，
	// 保证 loop 不做存储 I/O。clearStop/clearDone 用于收口时停掉清除 goroutine
	// 并等它把已取走的 id 提交完（否则 Shutdown 后行残留 → 重放重复命令）。
	clearQ    *clearQueue
	clearStop chan struct{}
	clearDone chan struct{}
	runner    TurnRunner

	hub *eventHub
	// deltas 是流式增量扇出（瞬态，不落 Store/不占 Seq）；与事件 hub 分离，
	// 避免每 token 触发快照持久化。
	deltas *deltaHub
	mb     *mailbox

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	closedFlag atomic.Bool
	forked     bool

	// ── 以下字段仅 loop goroutine 写 ──
	status    ChatStatus
	mode      ChatMode
	members   []ParticipantState
	targets   []Target
	turns     []TurnState
	tasks     map[string]TaskState
	taskCalls map[string]string // call_id -> task_id
	asks      map[string]AskState
	askCalls  map[string]string // call_id -> ask_id
	askTimers map[string]*time.Timer
	// taskTimers / taskPollGen 是任务等待的轮询执行器（§5.11.2 的 poll 源）。
	// 任务权威状态仍是 tasks 投影；timer 只是唤醒器，不进快照、不引入第二状态源。
	taskTimers  map[string]*time.Timer
	taskPollGen map[string]uint64 // 每次重排/停止递增；迟到结果按 generation 丢弃
	// earlyMsgs 记录本轮已通过 TurnUpdateMessage 即时提交的消息 ID：轮末结果按 ID 去重。
	earlyMsgs map[string]struct{}
	// toolResults 记录本轮已投递的工具回执 call_id：重复投递不再进 Runner，
	// 只发 late_result。每开新轮重置（call_id 只在本轮内唯一）。
	toolResults map[string]struct{}
	active      int // -1 = 无 active turn
	messages    []Message
	inbox       []InboxItem
	// artifacts 是产物名称 → 最新版本（G10）；只在 loop 内写，快照投影排序后发布。
	artifacts map[string]ArtifactState
	round     int
	revision  uint64

	activeInput  chan TurnInput
	activeCancel context.CancelFunc
	stopping     bool
	stopAfter    bool
	// stopGraceful 表示已收到 StopGraceful 但尚未遇到安全点；安全点到达后由
	// maybeStopAtSafePoint 转为 stopping。stopReason 是本轮停止原因
	// （stop_immediate / stop_graceful），轮终态用它而不写死常量（G4）。
	stopGraceful bool
	stopReason   string
	// atBoundary 是“最近一次 runner 更新落在工具/步骤边界”的派生标记，只在
	// loop goroutine 内读写、不入快照，用于判定 StopGraceful 能否立即停。
	atBoundary bool

	// degraded 记录首次持久化失败。非 nil 后该会话对变更类命令 fail-closed
	// （只读），内部命令（turn_done / turn_update 等）仍放行，让在飞轮收口。
	// 首个失败即冻结，不做"重试成功就恢复"的假设：revision 已可能落后于
	// Store，继续写只会产生持续的 ErrRevisionConflict。
	degraded atomic.Pointer[persistFailure]

	// batch 是当前命令的事件批次（loop-only）：非 nil 时 emit 只缓冲，
	// 命令末尾由 commitBatch 一次事务落盘。
	batch *eventBatch
	// snapDirty 表示 batch 期间有快照发布请求（被推迟到 commitBatch）。
	snapDirty bool

	// ── 增量持久化水位（loop-only，见 persisted_state.go）──
	// persistedMessages 是已落盘的消息条数；commit 时只写 [persisted:]
	// batchActiveBefore 是 beginBatch 时的活动轮下标（0/-1），用于覆盖
	// "命令内结束旧轮并开新轮"的场景。
	persistedMessages int
	batchActiveBefore int
	// snapTurns 是已发布快照的 turn 缓存：未变更的轮复用上次的深拷贝，避免
	// 每命令 clone 全部 turns/steps（消息切片另按只读共享处理）。
	snapTurns []TurnState
	// forceFullSave 表示下一次提交必须整快照写（启动/建会话期，一次 O(n)）。
	forceFullSave  bool
	dirtyTurns     map[int]struct{}
	dirtySteps     map[int]map[int]StepState
	dirtyRequests  map[int]*RequestEnvelope
	dirtyAsks      map[string]AskState
	dirtyTasks     map[string]TaskState
	dirtyArtifacts map[string]ArtifactState

	snap atomic.Pointer[Snapshot]
}

// persistFailure 是 degraded 的载荷（只存文本，避免外部持有内部错误值）。
type persistFailure struct{ message string }

func newChat(a *Agent, id string, scope Scope, storage StorageMode, opts ChatOptions, store Store, targets []Target) *Chat {
	c := &Chat{
		a:           a,
		id:          id,
		scope:       scope,
		storage:     storage,
		opts:        opts,
		store:       store,
		runner:      a.cfg.Runner,
		mb:          newMailbox(a.cfg.MailboxSize),
		deltas:      newDeltaHub(),
		done:        make(chan struct{}),
		active:      -1,
		tasks:       make(map[string]TaskState),
		taskCalls:   make(map[string]string),
		asks:        make(map[string]AskState),
		askCalls:    make(map[string]string),
		askTimers:   make(map[string]*time.Timer),
		taskTimers:  make(map[string]*time.Timer),
		taskPollGen: make(map[string]uint64),
		toolResults: make(map[string]struct{}),
		artifacts:   make(map[string]ArtifactState),
		status:      ChatCreated,
		targets:     append([]Target(nil), targets...),
		clearQ:      newClearQueue(),
		clearStop:   make(chan struct{}),
		clearDone:   make(chan struct{}),
	}
	if c.runner == nil {
		c.runner = noopRunner{}
	}
	if store != nil {
		if cs, ok := store.(CommandStore); ok {
			c.cmdStore = cs
			if bs, ok := store.(CommandBatchStore); ok {
				c.cmdBatch = bs
			}
		}
	}
	for i, t := range targets {
		c.members = append(c.members, participantFromTarget(i+1, t, c.a.cfg.Now()))
	}
	// 宿主注入的既有历史：只在新建时写入（Resume 以 Store 快照为准）。
	for _, m := range opts.History {
		c.messages = append(c.messages, stCopyMessage(m))
	}
	c.mode = deriveMode(len(c.members), opts.Mode)
	s := c.buildSnapshot(0)
	c.snap.Store(&s)
	return c
}

func participantFromTarget(n int, t Target, now time.Time) ParticipantState {
	agent := t.Agent
	if agent == "" {
		agent = "default"
	}
	return ParticipantState{
		ID:       fmt.Sprintf("p%d", n),
		Agent:    agent,
		Role:     t.Role,
		Status:   MemberActive,
		JoinedAt: now,
	}
}

func deriveMode(n int, requested ChatMode) ChatMode {
	if n >= 2 {
		return ChatModeGroup
	}
	if requested == ChatModeGroup {
		return ChatModeGroup
	}
	return ChatModeSingle
}

func (c *Chat) ID() string            { return c.id }
func (c *Chat) Mode() ChatMode        { return c.snap.Load().Chat.Mode }
func (c *Chat) Done() <-chan struct{} { return c.done }

func (c *Chat) start(parent context.Context, loaded *LoadedChat) error {
	c.ctx, c.cancel = context.WithCancel(parent)
	startSeq := uint64(0)
	if loaded != nil && loaded.Snapshot != nil {
		startSeq = loaded.Revision
	}
	// hub 必须先于 restore 创建：恢复阶段的对账事件（tool_call_ended /
	// message_committed）从 loaded.Revision 继续分配 Seq，且要能在 emit 时落库。
	c.hub = newEventHubFrom(c.id, c.a.sink, 256, c.a.cfg.Now, startSeq)

	var restoredInterrupted []string
	if loaded != nil && loaded.Snapshot != nil {
		restoredInterrupted = c.restore(loaded.Snapshot)
	}

	// 启动期事件（chat_created / chat_restored / turn_interrupted / 对账）合并为
	// 一个事务、一次全量 checkpoint：避免每个事件都重写一遍 O(历史) 快照。
	c.beginBatch()
	c.forceFullSave = true
	if loaded == nil {
		// 新建会话：ChatCreated -> ChatIdle 是“构造即初始 idle”，不是状态机的
		// 合法转移边（Created 只出向 restoring/deleted），因此不发 state_changed。
		c.status = ChatIdle
		t := EventChatForked
		if !c.forked {
			t = EventChatCreated
		}
		c.emit(t, "", c.chatData(0))
	} else {
		// restore 不是运行时状态转移：快照状态已由 restore() 装回，restoring
		// 仅作为 chat_restored 事件的 from 标记。这里不走 transitionChat，
		// 避免 legacy 快照状态（如空/created）在恢复期触发非法转移告警。
		c.status = ChatRestoring
		from := ChatRestoring
		c.status = ChatIdle
		c.emit(EventChatRestored, "", map[string]any{"from": from, "to": ChatIdle})
		// 注意：restore 不属于“运行时状态转移”，且既有事件顺序契约固定为
		// chat_restored → turn_interrupted → 对账事件；这里不发 state_changed。
		// 恢复的对外事件顺序固定：chat_restored → turn_interrupted（本次被标中断的轮）
		// → 对账产生的 tool_call_ended / message_committed。
		for _, turnID := range restoredInterrupted {
			c.emit(EventTurnInterrupted, turnID, map[string]any{
				"status": TurnInterrupted, "error": "turn_interrupted", "reason": "resume",
			})
		}
		c.reconcileResume()
	}
	if err := c.commitBatch(); err != nil {
		c.cancel()
		return err
	}
	// durable mailbox 重放：在 loop 启动前把命令日志按 append 顺序直接放入
	// mailbox（不再 AppendCommand），随后由同一 handle 路径处理。崩溃前已
	// accepted 的 send 在空闲 Chat 上会正常开轮，这正是“已接受”的语义。
	c.replayCommands()
	// startup 的 full SaveSnapshot 已写入全部消息；此后按增量提交。
	c.persistedMessages = len(c.messages)
	go c.loop()
	if c.cmdBatch != nil {
		// 命令日志删除必须与 loop 分离：批量能力存在时由独立 goroutine 提交，
		// loop 只把 id 放进队列（纯内存），不做任何存储 I/O。
		go c.runDurableClear()
	}
	return nil
}

// restore 把持久化快照装回内存，并返回本轮 restore 中被标为 interrupted 的 turn。
func (c *Chat) restore(s *Snapshot) []string {
	c.status = s.Chat.Status
	c.mode = s.Chat.Mode
	c.round = s.Chat.Round
	c.revision = s.Revision
	c.members = append([]ParticipantState(nil), s.Chat.Members...)
	c.targets = restoreTargets(s)
	c.messages = append([]Message(nil), s.Messages...)
	c.turns = append([]TurnState(nil), s.Turns...)
	c.snapTurns = nil
	c.inbox = append([]InboxItem(nil), s.Inbox...)
	// Artifacts 恢复：旧快照没有该字段 → 空 map；恢复后按 Name 重建权威 map
	// （Meta 深拷贝，不与快照共享）。
	c.artifacts = make(map[string]ArtifactState, len(s.Artifacts))
	for _, a := range s.Artifacts {
		c.putArtifact(a)
	}
	c.tasks = make(map[string]TaskState, len(s.Tasks))
	c.taskCalls = make(map[string]string, len(s.Tasks))
	for _, task := range s.Tasks {
		if task.Status == TaskRunning || task.Status == TaskPending {
			task.Status = TaskError
			task.Error = "turn_interrupted"
		}
		c.putTask(task)
		if task.CallID != "" {
			c.taskCalls[task.CallID] = task.ID
		}
	}
	// Inbox 懒恢复：只把“已投递但未 ack”的项退回 queued（避免静默丢失）；
	// discarded / consumed 是终态，不复活；queued / blocked 保持原状。恢复后
	// 不自动开轮，队列只在下一轮开始或显式 Send/popQueuedBatch 时取用。
	for i := range c.inbox {
		if c.inbox[i].Status == InboxInserted || c.inbox[i].Status == InboxClaimed {
			c.inbox[i].Status = InboxQueued
			c.inbox[i].BlockedFor = ""
		}
	}
	interrupted := make(map[string]bool, len(c.turns))
	var interruptedTurns []string
	for i := range c.turns {
		if c.turns[i].Status == TurnRunning || c.turns[i].Status == TurnAwaitingTool || c.turns[i].Status == TurnAwaitingTask ||
			c.turns[i].Status == TurnAwaitingUser || c.turns[i].Status == TurnAwaitingContinue || c.turns[i].Status == TurnRetrying {
			interrupted[c.turns[i].TurnID] = true
			c.turns[i].Status = TurnInterrupted
			interruptedTurns = append(interruptedTurns, c.turns[i].TurnID)
		}
	}

	// Ask 恢复：回答窗口已过 -> expired；绑定被中断的 turn -> cancelled（不会自动续跑）；
	// 仍有效的 pending 重新挂超时定时器。
	c.asks = make(map[string]AskState, len(s.Asks))
	c.askCalls = make(map[string]string, len(s.Asks))
	c.askTimers = make(map[string]*time.Timer, len(s.Asks))
	now := c.a.cfg.Now()
	for _, ask := range s.Asks {
		if ask.Status == AskPending {
			switch {
			case !ask.Expires.IsZero() && !ask.Expires.After(now):
				ask.Status = AskExpired
			case interrupted[ask.TurnID]:
				ask.Status = AskCancelled
			default:
				c.armAskTimer(ask)
			}
		}
		c.putAsk(ask)
		if ask.CallID != "" {
			c.askCalls[ask.CallID] = ask.ID
		}
	}
	return interruptedTurns
}

// restoreTargets 从快照重建 targets，并保证与 members 索引对齐。
//
// 快照是权威来源（不使用 Agent.meta.targets 覆盖，它只反映 CreateChat 时的初值）：
//   - 有 targets 且长度与 Members 一致：直接深拷贝（完整 LLM/Thinking/Tools）；
//   - 长度不一致：按成员数对齐，保留前 min(len(Targets), len(Members)) 项，
//     剩余成员用最小 Target 补齐，多余 targets 丢弃（成员数优先）；
//   - 旧快照没有 targets（P3.8 之前）：从 Members 重建最小 Target{Agent, Role}。
//     LLM/Thinking/Tools 的细化配置在旧快照里本就不存在，这里降级为“能路由到
//     正确成员 / 正确 agent+role”，恢复后第一次 buildSnapshot 会把重建结果
//     写回快照（下次 resume/fork 即为完整 targets）。
func restoreTargets(s *Snapshot) []Target {
	n := len(s.Chat.Members)
	if n == 0 {
		// 无成员：targets 清零（空会话不接受新轮，不存在路由需求）。
		return nil
	}
	out := make([]Target, n)
	for i := 0; i < n && i < len(s.Targets); i++ {
		out[i] = stCopyTarget(s.Targets[i])
	}
	for i := len(s.Targets); i < n; i++ {
		out[i] = Target{Agent: s.Chat.Members[i].Agent, Role: s.Chat.Members[i].Role}
	}
	// 防御：Agent 是 @mention 与成员定位的关键字，目标里缺失时用成员的 Agent
	// 兜底（成员创建时已归一为非空）。
	for i := range out {
		if out[i].Agent == "" {
			out[i].Agent = s.Chat.Members[i].Agent
		}
	}
	return out
}

// restoreFromSnapshot 供 Fork 使用：只复制已提交历史与成员，不恢复 active turn。
func (c *Chat) restoreFromSnapshot(s *Snapshot, at ForkPoint, pending bool) {
	c.forked = true
	c.mode = s.Chat.Mode
	c.round = s.Chat.Round
	c.members = append([]ParticipantState(nil), s.Chat.Members...)
	// 快照是 targets 的权威来源（源 Chat 运行期 AddParticipant/UpdateParticipant
	// 不会回写 Agent.meta.targets）；Fork 后 @mention 与路由与源保持一致。
	c.targets = restoreTargets(s)
	c.messages = append([]Message(nil), s.Messages...)
	c.turns = append([]TurnState(nil), s.Turns...)
	c.snapTurns = nil
	// Fork 复制产物版本（Meta 深拷贝），两侧后续 Put 互不影响。
	c.artifacts = make(map[string]ArtifactState, len(s.Artifacts))
	for _, a := range s.Artifacts {
		c.putArtifact(a)
	}
	if pending {
		c.inbox = append([]InboxItem(nil), s.Inbox...)
	}
	if at.MessageIndex > 0 && at.MessageIndex < len(c.messages) {
		c.messages = c.messages[:at.MessageIndex]
	}
	if at.TurnID != "" {
		for i := range c.turns {
			if c.turns[i].TurnID == at.TurnID {
				c.turns = c.turns[:i+1]
				break
			}
		}
	}
	c.status = ChatIdle
	c.publishSnapshot(0)
}

// ── 恢复对账（F-RECOVER-02） ─────────────────────────────────────────

// 恢复对账的工具错误码（与工具层回执 JSON 的 error 字段一致）。
const (
	reconcileToolNotStarted     = "TOOL_NOT_STARTED"
	reconcileToolOutcomeUnknown = "TOOL_OUTCOME_UNKNOWN"
	reconcileReason             = "resume_reconcile"
)

// reconcileResume 对恢复出的 interrupted turn 做悬空工具调用对账：
//
//   - 未 settle 的调用直接落终态：pending（工具尚未真正开始）记 TOOL_NOT_STARTED，
//     其余（dispatched / running / waiting / detached）记 TOOL_OUTCOME_UNKNOWN；
//   - 已 settle 但缺 RoleTool 回执的调用，按 Outcome 补一条回执；
//   - 本次落终态发 tool_call_ended，补回执时并发 message_committed。
//
// 幂等：已 settled 的调用不再改状态，已有同 CallID 的 RoleTool 消息不再追加，
// 因此重复 Resume 不会产生重复事件或消息。settled 状态保留在 Inflight 里供审计。
func (c *Chat) reconcileResume() {
	for i := range c.turns {
		t := &c.turns[i]
		if t.Status != TurnInterrupted {
			continue
		}
		for j := range t.Inflight {
			tc := &t.Inflight[j]
			if tc.Phase != ToolSettled {
				c.settleDanglingToolCall(t.TurnID, tc)
			}
			// 空 CallID 无法路由回执，只做状态收口，不追加无主消息。
			if tc.CallID != "" && !c.hasToolMessage(tc.CallID) {
				c.appendReconcileToolMessage(t.TurnID, tc)
			}
		}
		t.RefreshInterruptibility()
	}
	c.publishSnapshot(c.revision)
}

// settleDanglingToolCall 把未收口的工具调用落到 settled 并发出 tool_call_ended：
// pending 阶段工具从未真正开始（Outcome=TOOL_NOT_STARTED，CancelMode=none）；
// 已派发阶段的结果已不可知（Outcome=TOOL_OUTCOME_UNKNOWN）。
func (c *Chat) settleDanglingToolCall(turnID string, tc *ToolCallState) {
	code := reconcileToolOutcomeUnknown
	if tc.Phase == ToolPending {
		code = reconcileToolNotStarted
		tc.CancelMode = CancelNoneMode
	}
	tc.Phase = ToolSettled
	tc.Outcome = ToolOutcome(code)
	tc.Reason = reconcileReason
	tc.Wait = WaitSpec{}
	tc.Interruptible = false
	c.emit(EventToolEnded, turnID, map[string]any{
		"call_id": tc.CallID,
		"phase":   ToolSettled,
		"outcome": tc.Outcome,
		"error":   code,
		"reason":  reconcileReason,
	})
}

// hasToolMessage 判断会话历史里是否已有该调用的工具回执（resume 去重的第二重保证）。
func (c *Chat) hasToolMessage(callID string) bool {
	if callID == "" {
		return false
	}
	for i := len(c.messages) - 1; i >= 0; i-- {
		if c.messages[i].Role == RoleTool && c.messages[i].ToolCallID == callID {
			return true
		}
	}
	return false
}

// appendReconcileToolMessage 追加一条工具回执并发布 message_committed；
// 内容按 Outcome 生成，空 Outcome 视为结果未知。
func (c *Chat) appendReconcileToolMessage(turnID string, tc *ToolCallState) {
	m := Message{
		ID:         fmt.Sprintf("tool_msg_%d", c.a.seq.Add(1)),
		Role:       RoleTool,
		ToolCallID: tc.CallID,
		Text:       toolOutcomeContent(tc.Outcome),
		CreatedAt:  c.a.cfg.Now(),
	}
	c.appendMessage(m)
	c.emit(EventMessage, turnID, m)
}

// toolOutcomeContent 把已知/未知的 Outcome 映射成工具层约定的回执 JSON。
func toolOutcomeContent(outcome ToolOutcome) string {
	switch outcome {
	case ToolDone:
		return `{"ok":true,"outcome":"done"}`
	case ToolError:
		return `{"ok":false,"error":"TOOL_ERROR"}`
	case ToolCancelled:
		return `{"ok":false,"state":"cancelled"}`
	case ToolInterrupted:
		return `{"ok":false,"state":"interrupted"}`
	case ToolDenied:
		// 与执行面（adapter）的拒绝回执保持同一稳定 JSON。
		return `{"ok":false,"error":"tool_denied"}`
	case "":
		return `{"ok":false,"error":"` + reconcileToolOutcomeUnknown + `"}`
	default:
		return `{"ok":false,"error":"` + string(outcome) + `"}`
	}
}

// ── 公开命令 ─────────────────────────────────────────────────────────

func (c *Chat) Send(m Message) (Receipt, error) {
	if c.closedFlag.Load() {
		return Receipt{Accepted: false, Code: CodeDeleted}, nil
	}
	if m.Role == "" {
		m.Role = RoleUser
	}
	if m.Delivery == "" {
		m.Delivery = DeliveryAuto
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = c.a.cfg.Now()
	}
	if m.Strict && m.Delivery == DeliveryInsertOnly {
		if !c.canStrictInsert() {
			return Receipt{Accepted: false, Code: CodeNotInsertable, Reason: "side_effect_in_flight"}, nil
		}
	}
	cmd := &sendCmd{commandBase: c.base(cmdSend), msg: m}
	return c.enqueue(cmd)
}

// Kick 以**库内/内存既有上下文**启动一轮（不注入新消息、不产生 message_committed）：
// 供子聊天首轮与恢复轮（工具回执已落库、只剩继续执行）使用。
//
// 仅在空闲时受理；轮内调用返回 busy（避免与在飞轮竞争上下文）。空历史也受理
// （系统消息/角色默认由 Runner 决定，宿主保证上下文已就绪）。
func (c *Chat) Kick() (Receipt, error) {
	if c.closedFlag.Load() {
		return Receipt{Accepted: false, Code: CodeDeleted}, nil
	}
	cmd := &kickCmd{commandBase: c.base(cmdKick)}
	return c.enqueue(cmd)
}

func (c *Chat) canStrictInsert() bool {
	s := c.snap.Load()
	if s == nil || s.Chat.ActiveTurn == "" {
		return true
	}
	for i := range s.Turns {
		if s.Turns[i].TurnID == s.Chat.ActiveTurn {
			return s.Turns[i].Interruptibility == AllInterruptible
		}
	}
	return true
}

func (c *Chat) Stop(opts ...StopOption) (Receipt, error) {
	var o stopOptions
	o.Mode = StopGraceful
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	return c.enqueue(&stopCmd{commandBase: c.base(cmdStop), mode: o.Mode})
}

func (c *Chat) ResumeTurn(turnID string) (Receipt, error) {
	return c.enqueue(&resumeTurnCmd{commandBase: c.base(cmdResumeTurn), turnID: turnID})
}

func (c *Chat) Retry(turnID string, opts ...RetryOption) (Receipt, error) {
	var o retryOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	return c.enqueue(&retryCmd{commandBase: c.base(cmdRetry), turnID: turnID, actor: o.Actor})
}

func (c *Chat) InboxRemove(id string) (Receipt, error) {
	return c.InboxDiscard(id)
}

// InboxRecall 取消插话意向（insert -> next_turn），不删除条目。
func (c *Chat) InboxRecall(id string) (Receipt, error) {
	return c.InboxRevert(id)
}

// InboxList 返回 pending 视图（status 空 = 全部 pending 状态）。
func (c *Chat) InboxList(status InboxStatus) []InboxItem {
	s := c.Snapshot()
	out := make([]InboxItem, 0, len(s.Inbox))
	for _, it := range s.Inbox {
		if status == "" || it.Status == status {
			out = append(out, it)
		}
	}
	return out
}

// InboxDiscard 撤回 pending 条目（旧语义：仅 queued/blocked 可撤回；inserted/consumed 拒绝）。
func (c *Chat) InboxDiscard(id string) (Receipt, error) {
	return c.enqueue(&inboxCmd{commandBase: c.base(cmdInboxDiscard), itemID: id})
}

// InboxPromote 把 queued 条目提升为 insert 意向（可批量）；相位允许时立即投递。
func (c *Chat) InboxPromote(ids ...string) (Receipt, error) {
	return c.enqueue(&inboxCmd{commandBase: c.base(cmdInboxPromote), ids: ids})
}

// InboxRevert 取消插话意向（insert -> next_turn），仍保持 pending。
func (c *Chat) InboxRevert(id string) (Receipt, error) {
	return c.enqueue(&inboxCmd{commandBase: c.base(cmdInboxRevert), itemID: id})
}

// InboxUpdate 在条目被消费前就地覆盖正文（旧 UI 的编辑/同轮合并）。
func (c *Chat) InboxUpdate(id, text string) (Receipt, error) {
	return c.enqueue(&inboxCmd{commandBase: c.base(cmdInboxUpdate), itemID: id, text: text})
}

func (c *Chat) ToolDetach(turnID, callID string) (Receipt, error) {
	return c.enqueue(&toolCmd{commandBase: c.base(cmdToolDetach), turnID: turnID, callID: callID})
}

func (c *Chat) ToolCancel(turnID, callID string, opts ...CancelOption) (Receipt, error) {
	var o cancelOptions
	o.Mode = CancelCooperativeMode
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	return c.enqueue(&toolCmd{commandBase: c.base(cmdToolCancel), turnID: turnID, callID: callID, mode: o.Mode})
}

func (c *Chat) TaskCancel(taskID string) (Receipt, error) {
	return c.enqueue(&taskCmd{commandBase: c.base(cmdTaskCancel), taskID: taskID})
}

// OpenAsk 登记一次用户询问（宿主或 Runner 发起）。空 askID 由 Chat 生成；
// 同一 ID 重复登记且仍 pending 时幂等接受，不产生重复 Ask。
// WithAskAutoAnswer 可选：到期未答时以该文本自动答复（对齐旧 server expireAsk）。
func (c *Chat) OpenAsk(askID, callID, question string, expires time.Time, opts ...AskOption) (Receipt, error) {
	var o askOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return c.enqueue(&askCmd{
		commandBase: c.base(cmdAskOpen),
		askID:       askID,
		callID:      callID,
		question:    question,
		expires:     expires,
		autoAnswer:  o.AutoAnswer,
	})
}

func (c *Chat) AskAnswer(askID, text string) (Receipt, error) {
	return c.enqueue(&askCmd{commandBase: c.base(cmdAskAnswer), askID: askID, text: text})
}

// AskCancel 取消一个 pending Ask；绑定等待调用时以 cancelled 结果让 Turn 继续。
func (c *Chat) AskCancel(askID string) (Receipt, error) {
	return c.enqueue(&askCmd{commandBase: c.base(cmdAskCancel), askID: askID})
}

// AskList 返回 Ask 只读视图；status 空 = 全部状态。
func (c *Chat) AskList(status AskStatus) []AskState {
	s := c.Snapshot()
	out := make([]AskState, 0, len(s.Asks))
	for _, ask := range s.Asks {
		if status == "" || ask.Status == status {
			out = append(out, ask)
		}
	}
	return out
}

// SubmitToolResult 投递异步工具回执给当前 Turn（宿主在工具完成/失败后调用）。
func (c *Chat) SubmitToolResult(turnID, callID, content string, isError bool) (Receipt, error) {
	return c.enqueue(&toolResultCmd{
		commandBase: c.base(cmdToolResult),
		turnID:      turnID,
		callID:      callID,
		content:     content,
		isError:     isError,
	})
}

func (c *Chat) AddParticipant(t Target, opts ...MemberOption) (Receipt, error) {
	var o memberOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	return c.enqueue(&memberCmd{commandBase: c.base(cmdAddMember), target: t, memberOpts: o})
}

// RemoveParticipant 移除成员；opts 里的 WithReassignPolicy 覆盖该次移除的
// 任务处理策略（优先级高于成员加入时记录的策略）。
func (c *Chat) RemoveParticipant(id string, opts ...MemberOption) (Receipt, error) {
	var o memberOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	return c.enqueue(&memberCmd{commandBase: c.base(cmdRemoveMember), memberID: id, memberOpts: o})
}

func (c *Chat) UpdateParticipant(id string, patch ParticipantPatch) (Receipt, error) {
	return c.enqueue(&memberCmd{commandBase: c.base(cmdUpdateMember), memberID: id, patch: patch})
}

// PutArtifact 登记一个产物版本（G10）：同一 name 每次版本 +1（首次 1），
// 只记 URI/大小/摘要/元数据，正文不进事件也不进消息。空 name/uri 在 loop 内
// 以 CodeInvalid 拒绝（异步回执见 command_rejected 事件）。
func (c *Chat) PutArtifact(name, uri string, opts ...ArtifactOption) (Receipt, error) {
	var o artifactOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	return c.enqueue(&artifactCmd{
		commandBase: c.base(cmdArtifactPut),
		name:        name,
		uri:         uri,
		size:        o.size,
		sha256:      o.sha256,
		meta:        stCopyStringMap(o.meta),
	})
}

func (c *Chat) Archive() (Receipt, error) {
	return c.enqueue(&lifecycleCmd{commandBase: c.base(cmdArchive)})
}

func (c *Chat) Delete() (Receipt, error) {
	return c.enqueue(&lifecycleCmd{commandBase: c.base(cmdDelete)})
}

func (c *Chat) Fork(at ForkPoint) (Receipt, error) {
	_, err := c.a.ForkChat(context.Background(), c.id, at)
	if err != nil {
		return Receipt{Accepted: false, Code: CodeInvalid, Reason: err.Error()}, nil
	}
	return Receipt{Accepted: true}, nil
}

// ── 只读投影 ─────────────────────────────────────────────────────────

func (c *Chat) State() ChatState { return c.snap.Load().Chat }

func (c *Chat) Snapshot() Snapshot {
	s := c.snap.Load()
	if s == nil {
		return Snapshot{ChatID: c.id}
	}
	return cloneSnapshot(*s)
}

func (c *Chat) Members() []ParticipantState {
	s := c.snap.Load()
	if s == nil {
		return nil
	}
	return append([]ParticipantState(nil), s.Chat.Members...)
}

// ArtifactList 返回当前产物的最新版本投影（按 Name 排序，副本）。
func (c *Chat) ArtifactList() []ArtifactState {
	return c.Snapshot().Artifacts
}

func (c *Chat) Subscribe() *Subscription { return c.hub.subscribe(64) }

func (c *Chat) SubscribeFrom(seq uint64) *Subscription { return c.hub.subscribeFrom(seq, 64) }

// SubscribeDeltas 订阅流式增量（token/思维链）。buffer <= 0 → 64。
//
// 瞬态语义：delta 不占 Event.Seq、不写 Store、不参与 replay；慢消费者丢最旧增量，
// 下一帧的 Dropped 给出累计丢帧数。消费者必须以最终 assistant Message 做终态对账。
func (c *Chat) SubscribeDeltas(buffer int) *DeltaSubscription { return c.deltas.subscribe(buffer) }

// ── loop ─────────────────────────────────────────────────────────────

func (c *Chat) loop() {
	defer close(c.done)
	// 收口顺序（defer 逆序执行）：先停掉清除 goroutine（它会 flush 已取走的 id），
	// 再由 loop flush 队列里剩余的 id，最后才 close(done)。这样 Shutdown 返回时
	// 已处理命令的日志行一定已删除，不会在下次 resume 重放成重复轮次。
	defer c.stopDurableClear()
	defer c.flushDurableClear()
	// 收口时关闭 delta 订阅通道（先于 done，Shutdown 等 done 时订阅方已看到关闭）。
	defer c.deltas.close()
	// 关闭时在 loop goroutine 内停掉全部任务 poll timer：timer 表只由 loop 写，
	// 因此不能从 Agent.Shutdown 的 goroutine 直接清理（会与 loop 竞争）。
	// stopAllTaskPolls 在 close(c.done) 之前执行，Shutdown 等 done 即代表清理完成。
	defer c.stopAllTaskPolls()
	for {
		cmd, ok := c.mb.receive(c.ctx)
		if !ok {
			return
		}
		// 每条命令一个事件批次：handle 内的事件先缓冲，命令处理完统一
		// "一次事务 + 一次快照"落盘，然后按序投递。
		started := time.Now()
		c.a.stats.commands.Add(1) // 按出队计数：状态对读者可见时计数已就位
		c.beginBatch()
		c.handle(cmd)
		commitErr := c.commitBatch()
		c.a.stats.handleNanosTotal.Add(uint64(time.Since(started)))
		if commitErr == nil {
			// 持久化成功才删除 splice 行；失败则保留，下次 resume 重放
			// （at-least-once，命令幂等）。
			c.clearDurable(cmd)
		}
		if c.closedFlag.Load() {
			return
		}
	}
}

func (c *Chat) handle(cmd command) {
	spec, ok := lookupCommandSpec(cmd)
	if !ok {
		// 未知 kind 不静默吞掉：记日志并按无效命令收口（fail-closed）。
		c.a.stats.unknownCommand.Add(1)
		c.a.logger.Warn("agent: unknown command kind", "chat", c.id, "kind", string(cmd.kind()))
		c.reject(cmd, CodeInvalid, "unknown command kind")
		return
	}
	// G16 admission seam：归档后所有变更类对外命令在 loop 入口统一 gate 成
	// CodeArchived。lifecycle 命令（Archive 幂等 / Delete）不在变更类之列；
	// 内部命令（turn_done/turn_update/poll 等）没有 Receipt，也不在此 gate。
	if c.status == ChatArchived && spec.change {
		c.reject(cmd, CodeArchived, "chat is archived")
		return
	}
	// 持久化失败后 fail-closed：拒绝一切变更类命令，但放行内部命令，让
	// 在飞轮的取消/终态仍能收口（它们只在内存推进，不再落盘）。
	if spec.change && c.degraded.Load() != nil {
		c.reject(cmd, CodeStoreFailure, "persistence failed; chat is read-only until restart")
		return
	}
	spec.handle(c, cmd)
}

func (c *Chat) handleKick(x *kickCmd) {
	if c.active >= 0 {
		c.reject(x, CodeBusy, "turn_in_progress")
		return
	}
	item := InboxItem{
		ID:        fmt.Sprintf("kick_%d", c.a.seq.Add(1)),
		ChatID:    c.id,
		Status:    InboxConsumed,
		CreatedAt: c.a.cfg.Now(),
	}
	c.startTurnBatch([]InboxItem{item}, "", Actor{})
	c.accept(x)
}

func (c *Chat) handleSend(x *sendCmd) {
	item := InboxItem{
		ID:        x.msg.ID,
		ChatID:    c.id,
		Message:   x.msg,
		Delivery:  x.msg.Delivery,
		Request:   x.msg.Request,
		Mentions:  append([]string(nil), x.msg.Mentions...),
		Status:    InboxQueued,
		CreatedAt: x.msg.CreatedAt,
	}
	if item.ID == "" {
		item.ID = fmt.Sprintf("inbox_%d", c.a.seq.Add(1))
	} else if c.hasMessageID(item.ID) {
		// 幂等（durable 重放）：同 ID 消息已经消费进历史，重放时丢弃，
		// 不重复开轮（at-least-once 投递 + 命令幂等）。
		c.emit(EventInboxChanged, "", map[string]any{"item": item.ID, "action": "duplicate"})
		return
	} else if i := c.findInbox(item.ID); i >= 0 {
		// 幂等：同一 ID 仍 pending 时重复上报不再入队。
		c.emit(EventInboxChanged, "", map[string]any{"item": item.ID, "action": "duplicate"})
		return
	}
	if item.Delivery == DeliveryInsertOnly && strings.TrimSpace(item.Message.Text) == "" {
		item.Status = InboxDiscarded
		c.emit(EventInboxChanged, "", map[string]any{"item": item.ID, "status": item.Status})
		return
	}
	if c.active < 0 {
		item.Status = InboxConsumed
		c.startTurnBatch([]InboxItem{item}, "", Actor{})
		return
	}

	switch item.Delivery {
	case DeliveryInsertOnly:
		t := &c.turns[c.active]
		t.RefreshInterruptibility()
		if t.Interruptibility == AllInterruptible {
			c.inbox = append(c.inbox, item)
			idx := len(c.inbox) - 1
			if c.trySendInsert(&c.inbox[idx], t) {
				c.publishSnapshot(c.revision)
				return
			}
			c.inbox = c.inbox[:idx]
		}
		if item.Message.Strict {
			c.reject(x, CodeNotInsertable, "side_effect_in_flight")
			return
		}
		item.Status = InboxBlocked
		item.BlockedFor = "side_effect_in_flight"
		c.inbox = append(c.inbox, item)
		c.emit(EventInboxBlocked, t.TurnID, map[string]any{"id": item.ID, "reason": item.BlockedFor})
		c.emit(EventInboxChanged, t.TurnID, map[string]any{"item": item.ID, "status": item.Status})
		c.publishSnapshot(c.revision)
	default:
		c.inbox = append(c.inbox, item)
		c.emit(EventInboxChanged, "", map[string]any{"item": item.ID, "status": item.Status})
		c.publishSnapshot(c.revision)
	}
}

func hasWaiting(inflight []ToolCallState) bool {
	for _, t := range inflight {
		if t.Phase == ToolWaiting {
			return true
		}
	}
	return false
}

// hasBlockingInflight 判定是否存在仍阻塞轮推进的工具调用：detached / settled
// 不阻塞（§5.11.1 的派生规则），其余阶段都算在飞。
func hasBlockingInflight(t *TurnState) bool {
	for i := range t.Inflight {
		phase := t.Inflight[i].Phase
		if phase != ToolSettled && phase != ToolDetached {
			return true
		}
	}
	return false
}

// terminalTurnStatus 判定 Turn 是否已进入终态（终态不可再转移）。
func terminalTurnStatus(s TurnStatus) bool {
	switch s {
	case TurnComplete, TurnIncomplete, TurnError, TurnInterrupted, TurnSuperseded:
		return true
	default:
		return false
	}
}

func (c *Chat) startTurn(item InboxItem, retryOf string, actor Actor) {
	c.startTurnBatch([]InboxItem{item}, retryOf, actor)
}

// startTurnBatch 把一批 queued 消息合并成同一轮（旧模式 next_turn 的合并语义：
// 逐条落消息，但只发一次 LLM 请求）。
func (c *Chat) startTurnBatch(items []InboxItem, retryOf string, actor Actor) {
	if len(items) == 0 {
		return
	}
	first := items[0]
	c.round++
	turnID := fmt.Sprintf("turn_%d_%d", c.a.cfg.Now().UnixNano(), c.a.seq.Add(1))
	participant := ""
	if actor.Agent == "" && actor.LLM == (LLMRef{}) && actor.Role == "" {
		actor, participant = c.resolveActor(first.Message)
	} else {
		participant = c.participantForActor(actor)
	}
	// 记录本轮发言者：turn 创建时成员仍可能存在（移除发言者时依据它触发安全点停轮）。
	turn := TurnState{
		TurnID:      turnID,
		SessionID:   c.id,
		Participant: participant,
		RetryOf:     retryOf,
		Status:      TurnPending,
		Actor:       actor,
		StartedAt:   c.a.cfg.Now(),
	}
	// 新建轮从 pending 起步；pending -> running 是本地构造后的首次合法转移。
	turnErr := turn.Transition(TurnRunning, "send")
	if turnErr != nil {
		c.a.logger.Warn("agent: start turn transition", "turn", turnID, "err", turnErr)
	}
	c.turns = append(c.turns, turn)
	c.active = len(c.turns) - 1
	// 回执去重按轮计数：同一 call_id 在新轮里可以合法重来。
	c.toolResults = make(map[string]struct{})
	c.earlyMsgs = make(map[string]struct{})
	chatFrom := c.status
	c.transitionChat(ChatBusy)
	for _, item := range items {
		if item.Message.Role == "" && item.Message.Text == "" {
			continue // kick：无新消息，仅以既有上下文起轮
		}
		c.appendMessage(item.Message)
	}
	// 请求头在开轮时冻结（G14）：此后不再随对话增长而变化；resume/fork 复制。
	// 上下文按发言成员视角切片（G18）：full / from_now / summary。
	msgs := c.contextForParticipant(participant)
	env := c.buildRequestEnvelope(turnID, actor, msgs)
	c.turns[c.active].Request = env
	c.markTurnDirty(c.active)
	c.markRequestDirty(c.active, env)
	// 发言成员在轮内标记 busy；其余成员保持 active。
	if participant != "" {
		c.setMemberStatus(turnID, participant, MemberBusy)
	}

	tctx, cancel := context.WithCancel(c.ctx)
	c.activeCancel = cancel
	c.activeInput = make(chan TurnInput, 16)
	// 新轮从干净状态开始：上一轮的 stop 状态不得泄漏到本轮（G4）。
	c.stopping = false
	c.stopAfter = false
	c.stopGraceful = false
	c.stopReason = ""
	c.atBoundary = false

	c.emit(EventChatBusy, turnID, nil)
	if chatFrom != ChatBusy && chatFrom.CanTransition(ChatBusy) {
		c.emitState("chat", c.id, string(chatFrom), string(ChatBusy), "turn_start", 0)
	}
	c.emit(EventTurnStarted, turnID, map[string]any{"actor": actor, "participant": participant, "retry_of": retryOf, "batch": len(items)})
	if turnErr == nil {
		c.emitState("turn", turnID, string(TurnPending), string(TurnRunning), "send", 0)
	}
	for _, item := range items {
		c.emit(EventMessage, turnID, item.Message)
		if item.Status != InboxConsumed {
			c.emit(EventInboxChanged, turnID, map[string]any{"item": item.ID, "status": InboxConsumed})
		}
	}
	// 可见性契约：runner 启动前 turn 必须已在快照里可见（订阅者/测试依赖
	// turn_started → 快照可见的顺序）。因此这里立即发布，不受 batch 延迟。
	c.publishSnapshotNow(c.revision)

	req := TurnRequest{
		ChatID:    c.id,
		SessionID: c.id,
		TurnID:    turnID,
		Messages:  msgs,
		Actor:     actor,
		Tools:     append([]string(nil), env.Tools...),
		Policies:  c.a.cfg.Policies,
		Input:     c.activeInput,
		OnUpdate: func(u TurnUpdate) {
			c.postCommand(&turnUpdateCmd{
				commandBase: commandBase{ID: fmt.Sprintf("update_%d", c.a.seq.Add(1)), Kind: cmdTurnUpdate},
				turnID:      turnID,
				update:      u,
			})
		},
		OnDelta: func(d MessageDelta) {
			// 增量不经过 mailbox：Runner goroutine 直接扇出，慢订阅者只丢增量，
			// 不阻塞执行；缺省字段由 Chat 补齐，Runner 只关心文本/步骤。
			if d.ChatID == "" {
				d.ChatID = c.id
			}
			if d.TurnID == "" {
				d.TurnID = turnID
			}
			c.deltas.publish(d)
		},
	}
	// 每轮选择执行器（P3.1 步骤 5）：RunnerFactory 可选，按本轮 TurnRequest 构造；
	// 返回值不缓存跨轮（并发轮共享实例会互相踩踏），nil 或返回 nil 时回退
	// c.runner（Config.Runner 或 noopRunner）。c.runner 字段本身不被替换。
	runner := c.runner
	if c.a.cfg.RunnerFactory != nil {
		if r := c.a.cfg.RunnerFactory(req); r != nil {
			runner = r
		}
	}
	go func() {
		res, err := runner.RunTurn(tctx, req)
		c.postTurnDone(turnID, res, err)
	}()
}

func (c *Chat) postCommand(cmd command) {
	for {
		if c.mb.enqueue(cmd) == nil {
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(time.Millisecond):
		}
	}
}

func (c *Chat) postTurnDone(turnID string, res TurnResult, err error) {
	cmd := &turnDoneCmd{commandBase: commandBase{ID: fmt.Sprintf("done_%d", c.a.seq.Add(1)), Kind: cmdTurnDone}, turnID: turnID, result: res, err: err}
	c.postCommand(cmd)
}

func (c *Chat) handleTurnUpdate(x *turnUpdateCmd) {
	if c.active < 0 || c.turns[c.active].TurnID != x.turnID {
		return
	}
	t := &c.turns[c.active]
	u := x.update
	// Retry 是轮级附加状态：先于 step/tool 处理，保证 retry_scheduled 早于后续
	// “重试成功”的 step 进展被解释（G19）。
	if u.Retry != nil {
		c.applyRetryUpdate(t, u.Retry)
	}
	switch u.Kind {
	case TurnUpdateStep:
		t.Step = u.Step.Index
		// 新 step 隐含从 pending 起步；同一状态重复 update 不重复发事件。
		fromStatus := StepPending
		found := false
		for i := range t.Steps {
			if t.Steps[i].Index == u.Step.Index {
				fromStatus = t.Steps[i].Status
				t.Steps[i] = u.Step
				found = true
				break
			}
		}
		if !found {
			t.Steps = append(t.Steps, u.Step)
		}
		c.markStepDirty(c.active, u.Step)
		c.markTurnDirty(c.active)
		if fromStatus != u.Step.Status && fromStatus.CanTransition(u.Step.Status) {
			c.emitState("step", t.TurnID, string(fromStatus), string(u.Step.Status), "runner_update", 0)
		}
		switch u.Step.Status {
		case StepRunning, StepStreaming:
			c.emit(EventStepStarted, t.TurnID, u.Step)
		case StepComplete, StepFailed, StepCancelled:
			c.emit(EventStepCompleted, t.TurnID, u.Step)
		}
		// 实际 step 进展表示本次可见重试已成功（不再停留在 scheduled/running）。
		c.maybeRetrySucceeded(t, u.Step.Status)
	case TurnUpdateMessage:
		// Runner 已产出的即时消息（assistant/tool/插话/续写提示）：产生即提交，保证旧引擎
		// 逐帧可见语义；轮末结果按同 ID 跳过（见 handleTurnDone）。
		if u.Message == nil || u.Message.ID == "" {
			return
		}
		if _, ok := c.earlyMsgs[u.Message.ID]; ok {
			return
		}
		m := stCopyMessage(*u.Message)
		c.appendMessage(m)
		c.earlyMsgs[m.ID] = struct{}{}
		c.emit(EventMessage, t.TurnID, m)
	case TurnUpdateTool:
		newCall := true
		var (
			phaseFrom ToolPhase
			phaseTo   ToolPhase
			changed   bool
		)
		for i := range t.Inflight {
			if t.Inflight[i].CallID != u.Tool.CallID {
				continue
			}
			newCall = false
			tc := &t.Inflight[i]
			// Name 是尽力附着的元数据（G7）：后续阶段 update 可能不带 Name，
			// 此时保留已知值，避免审计/UI 丢失工具名。
			if u.Tool.Name == "" && tc.Name != "" {
				u.Tool.Name = tc.Name
			}
			if tc.Phase == ToolSettled {
				break // 迟到/重复的终态更新：终态不可翻转
			}
			from := tc.Phase
			if err := tc.Transition(u.Tool.Phase, u.Tool.Outcome, u.Tool.Reason); err != nil {
				c.a.logger.Warn("agent: illegal tool update", "call", tc.CallID, "from", tc.Phase, "to", u.Tool.Phase, "err", err)
				*tc = u.Tool
			} else {
				tc.Name = u.Tool.Name
				tc.Wait = u.Tool.Wait
				tc.Interruptible = u.Tool.Interruptible
				tc.CancelMode = u.Tool.CancelMode
				tc.Reason = u.Tool.Reason
				phaseFrom, phaseTo, changed = from, u.Tool.Phase, from != u.Tool.Phase
			}
			break
		}
		if newCall {
			t.Inflight = append(t.Inflight, u.Tool)
			// 新调用隐含从 pending 进入首个上报阶段；只有合法边才发 state_changed。
			if CanTransitionTool(ToolPending, u.Tool.Phase) {
				phaseFrom, phaseTo, changed = ToolPending, u.Tool.Phase, true
			}
		}
		if changed {
			reason := u.Tool.Reason
			if u.Tool.Outcome == ToolDenied {
				// 策略拒绝的 state_changed 使用稳定原因码，不依赖 runner 是否填 Reason。
				reason = "tool_denied"
			}
			if reason == "" {
				reason = "runner_update"
			}
			c.emitState("tool", u.Tool.CallID, string(phaseFrom), string(phaseTo), reason, 0)
		}
		t.RefreshInterruptibility()
		switch {
		case u.Tool.Phase == ToolWaiting:
			c.emit(EventToolWaiting, t.TurnID, u.Tool)
		case u.Tool.Phase == ToolSettled && u.Tool.Outcome == ToolDenied:
			// denied 是独立事件（G7）：只发 tool_call_denied，不再重复发 tool_call_ended。
			// 重复终态 update 不再补发（changed 仅在本 update 真正完成转移时为 true）。
			if changed {
				c.emit(EventToolDenied, t.TurnID, u.Tool)
			}
		case u.Tool.Phase == ToolSettled:
			c.emit(EventToolEnded, t.TurnID, u.Tool)
		case newCall:
			c.emit(EventToolStarted, t.TurnID, u.Tool)
		}
	case TurnUpdateTask:
		t.Wait = u.Wait
		if u.TaskID != "" {
			st := c.tasks[u.TaskID]
			st.ID = u.TaskID
			if u.TaskCallID != "" {
				st.CallID = u.TaskCallID
				c.taskCalls[u.TaskCallID] = u.TaskID
			}
			if st.Participant == "" {
				st.Participant = t.Participant
			}
			if st.TurnID == "" {
				st.TurnID = t.TurnID
			}
			taskFrom := st.Status
			if u.TaskStatus != "" {
				st.Status = u.TaskStatus
			}
			st.Wait = u.Wait
			st.Error = u.TaskError
			st.UpdatedAt = c.a.cfg.Now()
			c.putTask(st)
			if taskFrom != st.Status {
				c.emitState("task", u.TaskID, string(taskFrom), string(st.Status), "runner_update", 0)
			}
			c.emit(EventTaskUpdated, t.TurnID, st)
			// 任务仍在等待：按 Wait.Deadline 武装 poll timer（缺省用 TaskPollInterval）。
			// 任务已到终态：停掉可能存在的 timer，避免僵尸唤醒。
			switch {
			case u.TaskStatus == TaskRunning || u.TaskStatus == TaskPending:
				c.scheduleTaskPoll(u.TaskID, u.Wait)
			case terminalTaskStatus(u.TaskStatus):
				c.stopTaskPoll(u.TaskID)
			}
		}
		if u.Status != "" {
			c.transitionTurn(t, u.Status, u.Reason, 0)
		} else if t.Status == TurnRunning || t.Status == TurnAwaitingTool {
			c.transitionTurn(t, TurnAwaitingTask, "task_wait", 0)
		}
		if u.TaskID == "" {
			c.emit(EventTaskUpdated, t.TurnID, map[string]any{"wait": u.Wait})
		}
	case TurnUpdateAsk:
		c.applyRunnerAsk(t, u)
	case TurnUpdateInbox:
		if u.InboxStatus == InboxConsumed && u.InboxID != "" {
			if i := c.findInbox(u.InboxID); i >= 0 && c.inbox[i].Status == InboxInserted {
				it := c.inbox[i]
				c.inbox = append(c.inbox[:i], c.inbox[i+1:]...)
				it.Status = InboxConsumed
				c.emit(EventInboxChanged, t.TurnID, map[string]any{"item": it.ID, "status": it.Status})
			}
		}
	}
	c.trackBoundary(t, u)
	c.maybeStopAtSafePoint(t)
	// 状态事件已由各分支在真实转移后精确发出（带 From/Reason/Attempt），
	// 这里不再发统一的 runner_update 投影事件。
	// 工具进入等待或全部收口后，若 Turn 可中断，补投此前被 blocked 的插话意向。
	if t.Interruptibility == AllInterruptible && !c.stopping {
		c.flushInsertIntents()
	}
	c.publishSnapshot(c.revision)
}

// trackBoundary 把最新一次 runner 更新折算成“是否落在安全点”：
//   - Step 进入 complete/failed/cancelled，且没有在飞工具 => 安全点；
//   - 工具刚 settle 且没有其它未收口工具 => 安全点（工具边界）；
//   - 其余（步骤 running/streaming、工具 non-settled、task/ask/inbox 更新）=> 非安全点。
func (c *Chat) trackBoundary(t *TurnState, u TurnUpdate) {
	switch u.Kind {
	case TurnUpdateStep:
		switch u.Step.Status {
		case StepComplete, StepFailed, StepCancelled:
			c.atBoundary = !hasBlockingInflight(t)
		default:
			c.atBoundary = false
		}
	case TurnUpdateTool:
		c.atBoundary = u.Tool.Phase == ToolSettled && !hasBlockingInflight(t)
	default:
		c.atBoundary = false
	}
}

// maybeStopAtSafePoint 在 StopGraceful 处于 pending 时，遇到安全点就收口本轮：
// 取消 ctx 并标记 stopping，使轮终态按 stop_graceful 收口（§5.11.3）。
// 无安全点信号时由 handleTurnDone 的 stopGraceful 检查退化为“自然结束后停”。
func (c *Chat) maybeStopAtSafePoint(t *TurnState) {
	if !c.stopGraceful || c.stopping || terminalTurnStatus(t.Status) {
		return
	}
	if !c.atBoundary {
		return
	}
	c.beginGracefulStop()
}

func (c *Chat) handleTurnDone(x *turnDoneCmd) {
	if c.active < 0 || c.turns[c.active].TurnID != x.turnID {
		return
	}
	t := &c.turns[c.active]
	stopping, gracefulPending := c.stopping, c.stopGraceful
	stopReason := c.stopReason
	status := TurnComplete
	evt := EventTurnCompleted
	reason := ""
	switch {
	case stopping && (stopReason == "stop_graceful" || stopReason == "member_removed") && x.err == nil:
		// 已经自然收口的轮保持自然终态：StopGraceful 停在边界时 runner 可能
		// 恰好正常返回，不把它伪造成 interrupted（§5.11.3 “Stop 不伪造终态”）。
		// member_removed 同理由：安全点前已自然完成的轮保持 complete。
	case stopping:
		status, evt = TurnInterrupted, EventTurnInterrupted
		reason = stopReason
		if reason == "" {
			reason = "stop_immediate"
		}
		// 立即停止优先暴露 runner 的取消错误；graceful / member_removed 等
		// 安全点停轮保留稳定的原因码（不写回 ctx canceled）。
		if x.err != nil && stopReason != "stop_graceful" && stopReason != "member_removed" {
			reason = x.err.Error()
		}
	case x.err != nil:
		switch {
		case c.ctx.Err() != nil:
			status, evt, reason = TurnInterrupted, EventTurnInterrupted, x.err.Error()
		case x.result.Incomplete:
			// 截断且执行器无续写额度：终态是 incomplete（不是 error）；用
			// turn_completed 承载轮次结束，payload.status 区分语义。
			status, evt, reason = TurnIncomplete, EventTurnCompleted, x.err.Error()
		default:
			status, evt, reason = TurnError, EventTurnFailed, x.err.Error()
		}
	}
	// 终态转移：transitionTurn 发出精确 state_changed，并把未结的重试收口为
	// exhausted（进入 error/interrupted 时，G19）。
	c.transitionTurn(t, status, reason, 0)
	t.EndedAt = c.a.cfg.Now()
	t.Error = reason
	for _, m := range x.result.Messages {
		if m.ID != "" {
			if _, ok := c.earlyMsgs[m.ID]; ok {
				continue // 已由 TurnUpdateMessage 即时提交
			}
		}
		c.appendMessage(m)
		c.emit(EventMessage, t.TurnID, m)
	}
	c.earlyMsgs = nil
	c.emit(evt, t.TurnID, map[string]any{"status": status, "error": reason, "usage": x.result.Usage})
	c.cancelPendingAsks(t.TurnID)
	// 轮已结束：绑定该轮的任务不会再有人消费 poll 结果，停掉它们的 timer
	// （任务投影保持原状态，后续 Turn/宿主仍可用 task_done 唤醒）。
	c.stopTurnTaskPolls(t.TurnID)
	// 发言成员回到 active；已被移除的成员不会被复活（setMemberStatus 找不到则跳过）。
	if t.Participant != "" {
		c.setMemberStatus(t.TurnID, t.Participant, MemberActive)
	}

	if c.activeCancel != nil {
		c.activeCancel()
	}
	if c.activeInput != nil {
		close(c.activeInput)
	}
	c.activeCancel = nil
	c.activeInput = nil
	c.active = -1
	c.stopping = false
	c.stopGraceful = false
	c.stopReason = ""
	c.atBoundary = false

	// 安全点：inserted -> consumed；blocked -> queued，准备下一轮。
	kept := c.inbox[:0]
	for _, it := range c.inbox {
		switch it.Status {
		case InboxInserted:
			// 未收到引擎消费确认（例如插入深度超限）：退回 queued，下一轮不得丢失。
			it.Status = InboxQueued
			it.BlockedFor = ""
			c.emit(EventInboxChanged, t.TurnID, map[string]any{"item": it.ID, "status": it.Status})
		case InboxBlocked:
			it.Status = InboxQueued
			it.BlockedFor = ""
			c.emit(EventInboxUnblocked, t.TurnID, map[string]any{"id": it.ID})
		}
		kept = append(kept, it)
	}
	c.inbox = kept
	c.emit(EventInboxChanged, "", map[string]any{"pending": len(c.inbox)})
	// StopAfterTurn / StopGraceful / StopImmediate 都不得自动起下一轮：
	// queued 保留，由下一次显式 Send 或后续 stop 解除后消费。
	if !c.stopAfter && !stopping && !gracefulPending {
		if items := c.popQueuedBatch(); len(items) > 0 {
			for i := range items {
				items[i].Status = InboxConsumed
			}
			c.startTurnBatch(items, "", Actor{})
			return
		}
	}
	c.stopAfter = false
	// 先发 chat 的 busy->idle state_changed，再翻转字段并补 chat_idle：
	// 这样 chat_idle 是“Idle=true”可见后的最后一个事件，避免观测者在
	// idle 快照与最终 revision 之间看到中间态（既有 e2e 契约依赖终态一致）。
	chatFrom := c.status
	if chatFrom != ChatIdle && chatFrom.CanTransition(ChatIdle) {
		c.emitState("chat", c.id, string(chatFrom), string(ChatIdle), "turn_done", 0)
	}
	c.transitionChat(ChatIdle)
	c.emit(EventChatIdle, t.TurnID, nil)
	c.publishSnapshot(c.revision)
}

func (c *Chat) popQueuedBatch() []InboxItem {
	if len(c.inbox) == 0 {
		return nil
	}
	out := make([]InboxItem, 0, len(c.inbox))
	kept := c.inbox[:0]
	for _, it := range c.inbox {
		if it.Status == InboxQueued {
			out = append(out, it)
		} else {
			kept = append(kept, it)
		}
	}
	c.inbox = kept
	return out
}

// handleStop 实现 G4 三态 Stop（§5.11.3）：
//   - StopAfterTurn：当前轮自然结束后停，不启动 queued 下一轮，终态保持自然；
//   - StopGraceful：在当前工具/步骤安全点停；没有安全点信号时退化为自然结束后停；
//   - StopImmediate：按每个在飞工具的 CancelMode 立即收口（cooperative 直接
//     settled(cancelled)、abort 只取消 ctx、none 只能等自然结束）。
//
// Stop 幂等：stopping 已置位时重复 Stop 不重复 settle / 事件；无 active 轮时
// accept 后直接返回。
func (c *Chat) handleStop(x *stopCmd) {
	c.accept(x)
	if c.active < 0 {
		return
	}
	if c.stopping {
		c.publishSnapshot(c.revision)
		return
	}
	switch x.mode {
	case StopAfterTurn:
		c.stopAfter = true
	case StopGraceful:
		c.stopGraceful = true
		if c.atBoundary && !terminalTurnStatus(c.turns[c.active].Status) {
			c.beginGracefulStop()
		}
		// 无安全点：保持 pending，由 handleTurnUpdate 的安全点或轮自然结束收口。
	case StopImmediate:
		c.beginImmediateStop()
	default:
		c.stopAfter = true
	}
	c.publishSnapshot(c.revision)
}

// sendStopInput 尽力投递一次 TurnInputStop；瞬时通道满时丢弃（runner 也会被
// ctx 取消或自然结束，不阻塞 loop）。
func (c *Chat) sendStopInput(reason string) {
	if c.activeInput == nil {
		return
	}
	select {
	case c.activeInput <- TurnInput{Kind: TurnInputStop, Reason: reason}:
	default:
	}
}

// beginGracefulStop 在安全点收口本轮：停止 pending 标记、置 stopping、
// 取消 turn ctx（让 runner 结束当前 LLM/工具等待），不启动下一轮。
// stopReason 若已被调用方预置（例如 member_removed）则保留，不覆盖成
// stop_graceful，使轮终态能暴露真实原因（G18）。
func (c *Chat) beginGracefulStop() {
	c.stopGraceful = false
	if c.stopReason == "" {
		c.stopReason = "stop_graceful"
	}
	c.stopping = true
	c.sendStopInput(c.stopReason)
	if c.activeCancel != nil {
		c.activeCancel()
	}
	c.publishSnapshot(c.revision)
}

// beginImmediateStop 按 §5.11.3 的 CancelMode 矩阵立即停止本轮：
//   - waiting + cooperative：直接 settled(cancelled) + tool_call_ended，不等 runner；
//   - abort：不直接 settle，交给 ctx 取消让 runner/工具中止；
//   - none：不直接 settle、也不取消 ctx（只能等自然结束）；
//   - 只要存在未收口的 none 工具，本轮不调用 activeCancel，只投 Stop 输入。
func (c *Chat) beginImmediateStop() {
	t := &c.turns[c.active]
	blockedByNone := false
	for i := range t.Inflight {
		tc := &t.Inflight[i]
		if tc.Phase == ToolSettled || tc.Phase == ToolDetached {
			continue
		}
		if tc.CancelMode == CancelNoneMode {
			blockedByNone = true
		}
	}
	for i := range t.Inflight {
		tc := &t.Inflight[i]
		if tc.Phase != ToolWaiting || tc.CancelMode != CancelCooperativeMode {
			continue
		}
		if err := tc.Transition(ToolSettled, ToolCancelled, "stop_immediate"); err != nil {
			c.a.logger.Warn("agent: stop immediate settle failed", "call", tc.CallID, "err", err)
			continue
		}
		c.emitState("tool", tc.CallID, string(ToolWaiting), string(ToolSettled), "stop_immediate", 0)
		c.emit(EventToolEnded, t.TurnID, map[string]any{
			"call_id": tc.CallID,
			"phase":   tc.Phase,
			"outcome": tc.Outcome,
			"reason":  "stop_immediate",
		})
	}
	t.RefreshInterruptibility()
	c.stopping = true
	c.stopReason = "stop_immediate"
	c.sendStopInput("stop_immediate")
	if !blockedByNone && c.activeCancel != nil {
		c.activeCancel()
	}
	c.publishSnapshot(c.revision)
}

func (c *Chat) handleRetry(x *retryCmd) {
	if c.active >= 0 {
		c.reject(x, CodeBusy, "turn in flight")
		return
	}
	idx := c.findTurn(x.turnID)
	if idx < 0 {
		c.reject(x, CodeTargetGone, "turn not found")
		return
	}
	msg, ok := c.lastUserMessage()
	if !ok {
		c.reject(x, CodeInvalid, "no user message")
		return
	}
	c.accept(x)
	actor := c.turns[idx].Actor
	if x.actor.Agent != "" || x.actor.LLM != (LLMRef{}) || x.actor.Role != "" {
		actor = mergeActor(actor, x.actor)
	}
	c.emit(EventRetryStarted, x.turnID, map[string]any{"turn_id": x.turnID})
	c.startTurn(InboxItem{ID: fmt.Sprintf("retry_%d", c.a.seq.Add(1)), Message: msg, Delivery: DeliveryQueueOnly}, x.turnID, actor)
}

func (c *Chat) handleResumeTurn(x *resumeTurnCmd) {
	if c.active >= 0 {
		c.reject(x, CodeBusy, "turn in flight")
		return
	}
	idx := c.findTurn(x.turnID)
	if idx < 0 {
		c.reject(x, CodeTargetGone, "turn not found")
		return
	}
	if c.turns[idx].Status != TurnInterrupted && c.turns[idx].Status != TurnError && c.turns[idx].Status != TurnIncomplete {
		c.reject(x, CodeInvalid, "turn is not resumable")
		return
	}
	msg, ok := c.lastUserMessage()
	if !ok {
		c.reject(x, CodeInvalid, "no user message")
		return
	}
	c.accept(x)
	c.startTurn(InboxItem{ID: fmt.Sprintf("resume_%d", c.a.seq.Add(1)), Message: msg, Delivery: DeliveryQueueOnly}, x.turnID, c.turns[idx].Actor)
}

func (c *Chat) handleInbox(x *inboxCmd) {
	switch x.kind() {
	case cmdInboxDiscard, cmdInboxRemove:
		c.discardInbox(x)
	case cmdInboxPromote:
		c.promoteInbox(x)
	case cmdInboxRevert, cmdInboxRecall:
		c.revertInbox(x)
	case cmdInboxUpdate:
		c.updateInbox(x)
	default:
		c.reject(x, CodeInvalid, "unknown inbox action")
	}
}

func (c *Chat) findInbox(id string) int {
	for i := range c.inbox {
		if c.inbox[i].ID == id {
			return i
		}
	}
	return -1
}

func (c *Chat) discardInbox(x *inboxCmd) {
	i := c.findInbox(x.itemID)
	if i < 0 {
		c.reject(x, CodeTargetGone, "inbox item not found")
		return
	}
	it := c.inbox[i]
	if it.Status != InboxQueued && it.Status != InboxBlocked {
		c.reject(x, CodeInvalid, "inbox item already consumed/inserted")
		return
	}
	c.inbox = append(c.inbox[:i], c.inbox[i+1:]...)
	it.Status = InboxDiscarded
	c.accept(x)
	c.emit(EventInboxChanged, "", map[string]any{"item": it.ID, "status": it.Status})
	c.publishSnapshot(c.revision)
}

func (c *Chat) promoteInbox(x *inboxCmd) {
	ids := x.ids
	if len(ids) == 0 && x.itemID != "" {
		ids = []string{x.itemID}
	}
	if len(ids) == 0 {
		c.reject(x, CodeInvalid, "no inbox ids")
		return
	}
	changed := 0
	for _, id := range ids {
		i := c.findInbox(id)
		if i < 0 {
			continue
		}
		it := &c.inbox[i]
		if it.Status != InboxQueued && it.Status != InboxBlocked {
			continue
		}
		it.Delivery = DeliveryInsertOnly
		it.BlockedFor = ""
		changed++
	}
	if changed == 0 {
		c.reject(x, CodeTargetGone, "no promotable inbox items")
		return
	}
	c.accept(x)
	c.emit(EventInboxChanged, "", map[string]any{"ids": ids, "action": "promoted"})
	if c.active >= 0 {
		c.flushInsertIntents()
	} else {
		c.maybeStartNext()
	}
	c.publishSnapshot(c.revision)
}

func (c *Chat) revertInbox(x *inboxCmd) {
	i := c.findInbox(x.itemID)
	if i < 0 {
		c.reject(x, CodeTargetGone, "inbox item not found")
		return
	}
	it := &c.inbox[i]
	if it.Status != InboxQueued && it.Status != InboxBlocked {
		c.reject(x, CodeInvalid, "inbox item already consumed/inserted")
		return
	}
	if it.Delivery != DeliveryInsertOnly {
		c.reject(x, CodeInvalid, "inbox item is not an insert intent")
		return
	}
	it.Delivery = DeliveryQueueOnly
	if it.Status == InboxBlocked {
		it.Status = InboxQueued
		it.BlockedFor = ""
	}
	c.accept(x)
	c.emit(EventInboxChanged, "", map[string]any{"item": it.ID, "action": "reverted"})
	c.publishSnapshot(c.revision)
}

func (c *Chat) updateInbox(x *inboxCmd) {
	i := c.findInbox(x.itemID)
	if i < 0 {
		c.reject(x, CodeTargetGone, "inbox item not found")
		return
	}
	it := &c.inbox[i]
	if it.Status != InboxQueued && it.Status != InboxBlocked {
		c.reject(x, CodeInvalid, "inbox item already consumed/inserted")
		return
	}
	if x.text == "" {
		c.reject(x, CodeInvalid, "empty content")
		return
	}
	it.Message.Text = x.text
	c.accept(x)
	c.emit(EventInboxChanged, "", map[string]any{"item": it.ID, "action": "updated"})
	c.publishSnapshot(c.revision)
}

// flushInsertIntents 把 pending 的 insert 意向投给当前 Turn（仅在 AllInterruptible 时）。
func (c *Chat) flushInsertIntents() {
	if c.active < 0 || c.activeInput == nil {
		return
	}
	t := &c.turns[c.active]
	t.RefreshInterruptibility()
	if t.Interruptibility != AllInterruptible {
		for i := range c.inbox {
			it := &c.inbox[i]
			if (it.Status == InboxQueued || it.Status == InboxBlocked) && it.Delivery == DeliveryInsertOnly {
				it.Status = InboxBlocked
				it.BlockedFor = "side_effect_in_flight"
			}
		}
		return
	}
	for i := range c.inbox {
		it := &c.inbox[i]
		if it.Status != InboxQueued && it.Status != InboxBlocked {
			continue
		}
		if it.Delivery != DeliveryInsertOnly {
			continue
		}
		if !c.trySendInsert(it, t) {
			it.Status = InboxBlocked
			it.BlockedFor = "turn_input_full"
			c.emit(EventInboxBlocked, t.TurnID, map[string]any{"id": it.ID, "reason": it.BlockedFor})
			return
		}
	}
}

// trySendInsert 把一条 inbox 项投给当前 Turn；成功则标记 inserted 并通知。
func (c *Chat) trySendInsert(it *InboxItem, t *TurnState) bool {
	select {
	case c.activeInput <- TurnInput{Kind: TurnInputMessage, InboxID: it.ID, Message: it.Message, InsertMode: it.Message.InsertMode}:
		it.Status = InboxInserted
		it.BlockedFor = ""
		if hasWaiting(t.Inflight) {
			c.emit(EventToolInterrupted, t.TurnID, map[string]any{"reason": "insert", "resumable": true})
		}
		c.emit(EventInboxChanged, t.TurnID, map[string]any{"item": it.ID, "status": it.Status})
		return true
	default:
		return false
	}
}

func (c *Chat) maybeStartNext() {
	if c.active >= 0 || c.stopAfter || c.closedFlag.Load() {
		return
	}
	if items := c.popQueuedBatch(); len(items) > 0 {
		for i := range items {
			items[i].Status = InboxConsumed
		}
		c.startTurnBatch(items, "", Actor{})
	}
}

func (c *Chat) handleTool(x *toolCmd) {
	if c.active < 0 {
		c.reject(x, CodeTargetGone, "no active turn")
		return
	}
	t := &c.turns[c.active]
	for i := range t.Inflight {
		if t.Inflight[i].CallID != x.callID {
			continue
		}
		tc := &t.Inflight[i]
		if x.kind() == cmdToolDetach {
			if !tc.Preemptible() && tc.Phase != ToolRunning {
				c.reject(x, CodeToolNotDetachable, "tool is not running")
				return
			}
			from := tc.Phase
			if err := tc.Transition(ToolDetached, "", "detach"); err == nil {
				c.emitState("tool", tc.CallID, string(from), string(ToolDetached), "detach", 0)
			} else {
				c.a.logger.Warn("agent: tool detach failed", "call", tc.CallID, "err", err)
			}
			c.accept(x)
			c.emit(EventToolEnded, t.TurnID, map[string]any{"call_id": tc.CallID, "phase": tc.Phase})
			t.RefreshInterruptibility()
			c.publishSnapshot(c.revision)
			return
		}
		if tc.CancelMode == CancelNoneMode {
			c.reject(x, CodeToolNotInterruptible, "tool cannot be cancelled")
			return
		}
		from := tc.Phase
		if err := tc.Transition(ToolSettled, ToolCancelled, "cancel"); err != nil {
			c.reject(x, CodeToolNotInterruptible, err.Error())
			return
		}
		c.emitState("tool", tc.CallID, string(from), string(ToolSettled), "cancel", 0)
		c.accept(x)
		c.emit(EventToolEnded, t.TurnID, map[string]any{"call_id": tc.CallID, "outcome": tc.Outcome})
		t.RefreshInterruptibility()
		c.publishSnapshot(c.revision)
		return
	}
	c.reject(x, CodeTargetGone, "tool call not found")
}

func (c *Chat) handleTaskCancel(x *taskCmd) {
	st, ok := c.tasks[x.taskID]
	if !ok {
		c.reject(x, CodeTargetGone, "task not found")
		return
	}
	if st.Status == TaskDone || st.Status == TaskError || st.Status == TaskCancelled {
		c.reject(x, CodeInvalid, "task already terminal")
		return
	}
	taskFrom := st.Status
	st.Status = TaskCancelled
	st.UpdatedAt = c.a.cfg.Now()
	c.putTask(st)
	c.stopTaskPoll(x.taskID)
	c.accept(x)
	c.emitState("task", st.ID, string(taskFrom), string(TaskCancelled), "task_cancel", 0)
	c.emit(EventTaskUpdated, "", st)

	// 若该任务绑定当前 Turn 的等待调用，投递取消结果让 Turn 继续（宿主仍需停止真实任务）。
	if c.active >= 0 && st.CallID != "" && c.activeInput != nil {
		t := &c.turns[c.active]
		select {
		case c.activeInput <- TurnInput{Kind: TurnInputToolResult, Result: &ToolResult{
			CallID: st.CallID, Content: `{"ok":false,"state":"cancelled"}`, IsError: true,
		}}:
			for i := range t.Inflight {
				if t.Inflight[i].CallID != st.CallID {
					continue
				}
				toolFrom := t.Inflight[i].Phase
				t.Inflight[i].Phase = ToolSettled
				t.Inflight[i].Outcome = ToolCancelled
				t.Inflight[i].Reason = "task_cancel"
				if toolFrom != ToolSettled {
					c.emitState("tool", st.CallID, string(toolFrom), string(ToolSettled), "task_cancel", 0)
				}
			}
			t.RefreshInterruptibility()
			if t.Status == TurnAwaitingTask {
				c.transitionTurn(t, TurnRunning, "task_cancelled", 0)
			}
		default:
		}
	}
	c.publishSnapshot(c.revision)
}

// ── Ask 生命周期 ─────────────────────────────────────────────────────

// handleAsk 分派 Ask 命令（打开 / 回答 / 取消 / 超时）。
func (c *Chat) handleAsk(x *askCmd) {
	switch x.kind() {
	case cmdAskOpen:
		c.handleAskOpen(x)
	case cmdAskAnswer:
		c.handleAskAnswer(x)
	case cmdAskCancel:
		c.handleAskCancel(x)
	case cmdAskTimeout:
		c.handleAskTimeout(x)
	default:
		c.reject(x, CodeInvalid, "unknown ask action")
	}
}

// handleAskOpen 登记一次询问：绑定当前活跃 turn（若有），进入 awaiting_user 并挂超时。
func (c *Chat) handleAskOpen(x *askCmd) {
	id := x.askID
	if id == "" {
		id = fmt.Sprintf("ask_%d", c.a.seq.Add(1))
	}
	if st, ok := c.asks[id]; ok {
		if st.Status == AskPending {
			// 幂等：同一 ID 仍 pending 时重复登记不再产生新 Ask。
			c.accept(x)
			return
		}
		c.reject(x, CodeInvalid, "ask already resolved")
		return
	}
	var t *TurnState
	turnID := ""
	if c.active >= 0 {
		t = &c.turns[c.active]
		turnID = t.TurnID
	}
	ask := AskState{
		ID:         id,
		TurnID:     turnID,
		CallID:     x.callID,
		Question:   x.question,
		Status:     AskPending,
		AutoAnswer: x.autoAnswer,
		Expires:    x.expires,
		CreatedAt:  c.a.cfg.Now(),
	}
	c.putAsk(ask)
	if x.callID != "" {
		c.askCalls[x.callID] = id
	}
	c.accept(x)
	c.emitState("ask", id, "", string(AskPending), "open", 0)
	if t != nil {
		c.bindAskToTurn(t, ask)
	}
	c.armAskTimer(ask)
	c.emit(EventAskCreated, turnID, ask)
}

// handleAskAnswer 回答 pending Ask。
//
// 与生产语义对齐（旧 server handler_ask.go）：答案**不回填 tool-result**，而是作为
// 后续用户消息投递；绑定的等待调用只收到历史占位文案（避免同一答案在历史里出现
// 两份）。有活跃等待 turn 时先以占位回执让 turn 继续，答案排到下一轮；turn 已结束
// / 没有绑定调用时直接起下一轮（同 ask 跨轮存活）。
// 瞬时通道满时以 queue_full 拒绝，避免 Ask 已 answered 但调用方永远等不到回执。
func (c *Chat) handleAskAnswer(x *askCmd) {
	ask, ok := c.asks[x.askID]
	if !ok {
		c.reject(x, CodeTargetGone, "ask not found")
		return
	}
	if ask.Status != AskPending {
		c.reject(x, CodeInvalid, "ask already resolved")
		return
	}
	if t := c.askTurnFor(ask); t != nil {
		if !c.sendAskResult(t, ask, askAnsweredHistoryResult, false, ToolDone, "ask_answered") {
			c.reject(x, CodeQueueFull, "turn input buffer full")
			return
		}
	}
	c.stopAskTimer(ask.ID)
	ask.Status = AskAnswered
	ask.Answer = x.text
	c.putAsk(ask)
	c.accept(x)
	c.emitState("ask", ask.ID, string(AskPending), string(AskAnswered), "answer", 0)
	c.emit(EventAskResolved, ask.TurnID, ask)
	c.queueAskAnswer(ask, x.text)
}

// askAnsweredHistoryResult 是回答到达后写进原 tool-result 的历史占位文案；
// 真实答案只出现在后续用户消息里（与生产 handler_ask.go 一致）。
const askAnsweredHistoryResult = "用户已回复（答案见后续用户消息）"

// askTimeoutHistoryResult 是超时自动答复到达后的历史占位文案（答案同样只在后续
// 用户消息里；与旧 server handler_ask.go 的 expireAsk 一致）。
const askTimeoutHistoryResult = "已超时，自动答复见后续用户消息"

// queueAskAnswer 把答案作为后续用户消息排队：本轮仍在跑时等它结束（queue_only），
// 无活跃轮则立即起新一轮。ID 由 askID 派生；一个 Ask 只会 resolved 一次
// （回答/超时互斥），这里再按在队 ID 去重兜底。
func (c *Chat) queueAskAnswer(ask AskState, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	id := "ask_answer_" + ask.ID
	for _, it := range c.inbox {
		if it.ID == id {
			c.a.logger.Warn("agent: duplicate ask answer enqueue", "ask", ask.ID)
			return
		}
	}
	msg := Message{
		ID:        id,
		Role:      RoleUser,
		Text:      text,
		Delivery:  DeliveryQueueOnly,
		CreatedAt: c.a.cfg.Now(),
	}
	item := InboxItem{
		ID:        msg.ID,
		ChatID:    c.id,
		Message:   msg,
		Delivery:  DeliveryQueueOnly,
		Status:    InboxQueued,
		CreatedAt: msg.CreatedAt,
	}
	c.inbox = append(c.inbox, item)
	reason := "ask_answered"
	if ask.Status == AskExpired {
		reason = "ask_timeout"
	}
	c.emit(EventInboxChanged, "", map[string]any{
		"item": item.ID, "status": item.Status, "reason": reason,
	})
	c.publishSnapshot(c.revision)
	c.maybeStartNext()
}

// handleAskCancel 取消 pending Ask：以 cancelled 结果让绑定的等待调用继续。
func (c *Chat) handleAskCancel(x *askCmd) {
	ask, ok := c.asks[x.askID]
	if !ok {
		c.reject(x, CodeTargetGone, "ask not found")
		return
	}
	if ask.Status != AskPending {
		c.reject(x, CodeInvalid, "ask already resolved")
		return
	}
	if t := c.askTurnFor(ask); t != nil {
		if !c.sendAskResult(t, ask, `{"ok":false,"state":"cancelled"}`, true, ToolCancelled, "ask_cancelled") {
			c.reject(x, CodeQueueFull, "turn input buffer full")
			return
		}
	}
	c.stopAskTimer(ask.ID)
	ask.Status = AskCancelled
	c.putAsk(ask)
	c.accept(x)
	c.emitState("ask", ask.ID, string(AskPending), string(AskCancelled), "cancel", 0)
	c.emit(EventAskResolved, ask.TurnID, ask)
}

// handleAskTimeout 由定时器触发：pending -> expired。
//
// 无自动答复（AutoAnswer == ""）时保持旧行为：投递失败回执 {"ok":false,"state":"expired"}，
// turn 因失败结果收口。有自动答复时对齐旧 server expireAsk：
//  1. 绑定的等待调用收到**历史占位文案**（IsError=true，ToolError）——超时本身仍是
//     失败结果（让模型知道没有得到及时答复），但内容不是 JSON state，避免与真实
//     答复混淆；
//  2. Ask 落 expired，Answer = AutoAnswer，发 EventAskResolved；
//  3. 自动答复作为后续用户消息经 queue_only 投递（turn 结束/无活跃轮时起下一轮）。
//
// 迟到的超时（Ask 已 resolved）静默忽略。投递回执失败（通道满）仍要落 expired 并
// 排队自动答复，不能把 Ask 永远留在 pending；只记日志。
func (c *Chat) handleAskTimeout(x *askCmd) {
	ask, ok := c.asks[x.askID]
	if !ok || ask.Status != AskPending {
		return
	}
	auto := strings.TrimSpace(ask.AutoAnswer)
	if t := c.askTurnFor(ask); t != nil {
		content := `{"ok":false,"state":"expired"}`
		reason := "ask_expired"
		if auto != "" {
			content = askTimeoutHistoryResult
			reason = "ask_timeout_auto_answer"
		}
		if !c.sendAskResult(t, ask, content, true, ToolError, reason) {
			c.a.logger.Warn("agent: ask timeout result rejected", "ask", ask.ID, "turn", t.TurnID, "auto_answer", auto != "")
		}
	}
	c.stopAskTimer(ask.ID)
	ask.Status = AskExpired
	if auto != "" {
		ask.Answer = auto
	}
	c.putAsk(ask)
	c.emitState("ask", ask.ID, string(AskPending), string(AskExpired), "timeout", 0)
	c.emit(EventAskResolved, ask.TurnID, ask)
	if auto != "" {
		c.queueAskAnswer(ask, auto)
	}
}

// applyRunnerAsk 处理 Runner 上报的 ask_user（工具调用内询问）。
func (c *Chat) applyRunnerAsk(t *TurnState, u TurnUpdate) {
	id := u.AskID
	if id == "" {
		id = fmt.Sprintf("ask_%d", c.a.seq.Add(1))
	}
	ask, exists := c.asks[id]
	if exists && ask.Status != AskPending {
		return // 已是终态：迟到/重复的 runner 上报忽略
	}
	if !exists {
		ask = AskState{
			ID:         id,
			TurnID:     t.TurnID,
			CallID:     u.AskCallID,
			Question:   u.AskQuestion,
			Status:     AskPending,
			AutoAnswer: u.AskAutoAnswer,
			Expires:    u.AskExpires,
			CreatedAt:  c.a.cfg.Now(),
		}
		c.putAsk(ask)
		if u.AskCallID != "" {
			c.askCalls[u.AskCallID] = id
		}
	} else if ask.AutoAnswer == "" && u.AskAutoAnswer != "" {
		// 先由宿主 OpenAsk 登记、随后 runner 上报补全自动答复：只填一次，不覆盖宿主值。
		ask.AutoAnswer = u.AskAutoAnswer
		c.putAsk(ask)
	}
	c.bindAskToTurn(t, ask)
	if !exists {
		c.armAskTimer(ask)
		c.emitState("ask", id, "", string(AskPending), "runner_ask", 0)
		c.emit(EventAskCreated, t.TurnID, ask)
	}
}

// bindAskToTurn 让活跃 turn 进入 awaiting_user 并记录外部等待引用。
func (c *Chat) bindAskToTurn(t *TurnState, ask AskState) {
	switch t.Status {
	case TurnRunning, TurnAwaitingTool, TurnAwaitingTask:
		c.transitionTurn(t, TurnAwaitingUser, "ask", 0)
	}
	if t.Status == TurnAwaitingUser {
		t.Wait = WaitSpec{Kind: WaitExternal, Ref: ask.ID}
	}
}

// askTurnFor 返回 Ask 绑定的当前活跃 turn；无活跃/不匹配/无 CallID 时返回 nil。
func (c *Chat) askTurnFor(ask AskState) *TurnState {
	if c.active < 0 || c.activeInput == nil || ask.CallID == "" {
		return nil
	}
	t := &c.turns[c.active]
	if ask.TurnID != "" && ask.TurnID != t.TurnID {
		return nil
	}
	return t
}

// sendAskResult 把 Ask 结果作为工具回执投给活跃 turn，并结算对应 Inflight、恢复 running。
// 通道满时返回 false（调用方决定拒绝）。
func (c *Chat) sendAskResult(t *TurnState, ask AskState, content string, isError bool, outcome ToolOutcome, reason string) bool {
	in := TurnInput{Kind: TurnInputToolResult, Result: &ToolResult{
		CallID:  ask.CallID,
		Content: content,
		IsError: isError,
	}}
	select {
	case c.activeInput <- in:
	default:
		return false
	}
	for i := range t.Inflight {
		tc := &t.Inflight[i]
		if tc.CallID != ask.CallID || tc.Phase == ToolSettled {
			continue
		}
		from := tc.Phase
		if err := tc.Transition(ToolSettled, outcome, reason); err != nil {
			c.a.logger.Warn("agent: settle ask call failed", "call", tc.CallID, "err", err)
			continue
		}
		c.emitState("tool", tc.CallID, string(from), string(ToolSettled), reason, 0)
	}
	t.RefreshInterruptibility()
	if t.Status == TurnAwaitingUser {
		c.transitionTurn(t, TurnRunning, reason, 0)
	}
	return true
}

// armAskTimer 为 pending Ask 挂超时定时器（Expires 零值 = 不超时）。
func (c *Chat) armAskTimer(ask AskState) {
	if ask.Status != AskPending || ask.Expires.IsZero() {
		return
	}
	c.stopAskTimer(ask.ID)
	delay := ask.Expires.Sub(c.a.cfg.Now())
	if delay < 0 {
		delay = 0
	}
	id := ask.ID
	c.askTimers[id] = time.AfterFunc(delay, func() {
		c.postCommand(&askCmd{
			commandBase: commandBase{ID: fmt.Sprintf("ask_timeout_%d", c.a.seq.Add(1)), Kind: cmdAskTimeout},
			askID:       id,
		})
	})
}

func (c *Chat) stopAskTimer(id string) {
	if tm, ok := c.askTimers[id]; ok {
		tm.Stop()
		delete(c.askTimers, id)
	}
}

// stopAllAskTimers 清掉全部 Ask 超时 timer（Archive/Delete 的残留清理）。
func (c *Chat) stopAllAskTimers() {
	for id := range c.askTimers {
		c.stopAskTimer(id)
	}
}

// cancelPendingAsks 在 turn 收口时把绑定该 turn 的 pending Ask 标为 cancelled
// （turn 已结束，工具回执不会再被消费）。空 TurnID 的宿主级 Ask 不受影响。
func (c *Chat) cancelPendingAsks(turnID string) {
	if turnID == "" {
		return
	}
	for id, ask := range c.asks {
		if ask.Status != AskPending || ask.TurnID != turnID {
			continue
		}
		c.stopAskTimer(id)
		ask.Status = AskCancelled
		c.putAsk(ask)
		c.emitState("ask", id, string(AskPending), string(AskCancelled), "turn_ended", 0)
		c.emit(EventAskResolved, turnID, ask)
	}
}

func (c *Chat) handleToolResult(x *toolResultCmd) {
	if c.active < 0 {
		c.dropLateResult("", x, "turn already finished")
		return
	}
	t := &c.turns[c.active]
	if x.turnID != "" && t.TurnID != x.turnID {
		c.dropLateResult(t.TurnID, x, "turn mismatch")
		return
	}
	if reason := c.toolResultLateReason(t, x.callID); reason != "" {
		c.dropLateResult(t.TurnID, x, reason)
		return
	}
	if c.activeInput == nil {
		c.reject(x, CodeTargetGone, "turn is not accepting input")
		return
	}
	in := TurnInput{
		Kind: TurnInputToolResult,
		Result: &ToolResult{
			CallID:  x.callID,
			Content: x.content,
			IsError: x.isError,
		},
	}
	select {
	case c.activeInput <- in:
		c.toolResults[x.callID] = struct{}{}
		if tid, ok := c.taskCalls[x.callID]; ok {
			st := c.tasks[tid]
			taskFrom := st.Status
			if x.isError {
				st.Status = TaskError
				st.Error = x.content
			} else {
				st.Status = TaskDone
			}
			st.UpdatedAt = c.a.cfg.Now()
			c.putTask(st)
			if taskFrom != st.Status {
				c.emitState("task", tid, string(taskFrom), string(st.Status), "tool_result", 0)
			}
			c.emit(EventTaskUpdated, t.TurnID, st)
			c.stopTaskPoll(tid)
		}
		if t.Status == TurnAwaitingTask {
			c.transitionTurn(t, TurnRunning, "tool_result", 0)
		}
		c.accept(x)
		c.publishSnapshot(c.revision)
	default:
		c.reject(x, CodeQueueFull, "turn input buffer full")
	}
}

// toolResultLateReason 判定回执是否应被丢弃：本轮已投递过同一 call_id，或该
// 调用在 Inflight 里已 settle（终态不可翻转）。空串表示可以投递。
func (c *Chat) toolResultLateReason(t *TurnState, callID string) string {
	if _, ok := c.toolResults[callID]; ok {
		return "duplicate tool result"
	}
	for i := range t.Inflight {
		if t.Inflight[i].CallID == callID && t.Inflight[i].Phase == ToolSettled {
			return "tool call already settled"
		}
	}
	return ""
}

// dropLateResult 丢弃迟到/重复的工具回执：只发 error{scope:"tool",code:"late_result"}，
// 不投递给 Runner、不触发任何状态转移（P5.3）。
func (c *Chat) dropLateResult(turnID string, x *toolResultCmd, reason string) {
	c.emit(EventError, turnID, RuntimeError{
		Scope:   "tool",
		Code:    CodeLateResult,
		Message: reason,
		TurnID:  turnID,
		CallID:  x.callID,
	})
}

// ── 任务轮询（§5.11.2 的 poll 源） ─────────────────────────────────────

// scheduleTaskPoll 为任务武装（或重排）poll timer。
//
// 延迟取 Wait.Deadline - now；Deadline 为零或已过 → Config.TaskPollInterval；
// 仍 <=0 或未配置 TaskPoller → 只保留 task_done 唤醒路径，不排 timer。
// 每个任务最多一个 timer：重排前停旧的并递增 generation，迟到结果按 generation
// 丢弃。timer 回调只投递 taskPollCmd，由 loop 统一读写状态（不在 timer goroutine
// 里读 c.tasks）。
func (c *Chat) scheduleTaskPoll(taskID string, wait WaitSpec) {
	if taskID == "" {
		return
	}
	c.stopTaskPoll(taskID) // 停旧 timer 并递增 generation
	if c.a.cfg.TaskPoller == nil {
		return
	}
	delay := time.Duration(0)
	if !wait.Deadline.IsZero() {
		delay = wait.Deadline.Sub(c.a.cfg.Now())
	}
	if delay <= 0 {
		delay = c.a.cfg.TaskPollInterval
	}
	if delay <= 0 {
		return
	}
	gen := c.taskPollGen[taskID]
	c.taskTimers[taskID] = time.AfterFunc(delay, func() {
		c.postCommand(&taskPollCmd{
			commandBase: commandBase{ID: fmt.Sprintf("task_poll_%d", c.a.seq.Add(1)), Kind: cmdTaskPoll},
			taskID:      taskID,
			gen:         gen,
		})
	})
}

// stopTaskPoll 停掉任务的 poll timer，并让在飞查询结果作废（generation++）。
// 幂等：没有 timer 时也递增 generation，保证迟到的 handleTaskPollDone 被丢弃。
func (c *Chat) stopTaskPoll(taskID string) {
	if tm, ok := c.taskTimers[taskID]; ok {
		tm.Stop()
		delete(c.taskTimers, taskID)
	}
	c.taskPollGen[taskID]++
}

// stopTurnTaskPolls 停掉绑定某轮的任务 timer（turn 结束后不再有人消费 poll 结果）。
// 任务投影保持原状：后续 Turn/宿主仍可用 task_done 唤醒。
func (c *Chat) stopTurnTaskPolls(turnID string) {
	for id, task := range c.tasks {
		if task.TurnID == turnID {
			c.stopTaskPoll(id)
		}
	}
}

// stopAllTaskPolls 清理全部 timer 与 generation 记账（Chat 关闭时在 loop 内调用）。
func (c *Chat) stopAllTaskPolls() {
	for id := range c.taskTimers {
		c.stopTaskPoll(id)
	}
	c.taskPollGen = make(map[string]uint64)
}

// handleTaskPoll 由 timer 到期触发：只在 loop 内决定是否真正发起查询。
func (c *Chat) handleTaskPoll(x *taskPollCmd) {
	if c.taskPollGen[x.taskID] != x.gen {
		return // timer 已被重排/停止
	}
	// timer 已触发：从表里摘掉（generation 仍有效，结果继续用同一 gen 校验）。
	delete(c.taskTimers, x.taskID)
	task, ok := c.tasks[x.taskID]
	if !ok || terminalTaskStatus(task.Status) {
		c.stopTaskPoll(x.taskID)
		return
	}
	if c.a.cfg.TaskPoller == nil || c.active < 0 || c.activeInput == nil || task.CallID == "" {
		// 没有可收口的 turn/调用：只停 timer，不发起查询。
		c.stopTaskPoll(x.taskID)
		return
	}
	gen := x.gen
	target := task
	go func() {
		res, err := c.a.cfg.TaskPoller.PollTask(c.ctx, target)
		c.postCommand(&taskPollDoneCmd{
			commandBase: commandBase{ID: fmt.Sprintf("task_poll_done_%d", c.a.seq.Add(1)), Kind: cmdTaskPollDone},
			taskID:      target.ID,
			gen:         gen,
			result:      res,
			err:         err,
		})
	}()
}

// handleTaskPollDone 合并一次查询结果（generation 校验：迟到结果直接丢弃）。
func (c *Chat) handleTaskPollDone(x *taskPollDoneCmd) {
	if c.taskPollGen[x.taskID] != x.gen {
		return
	}
	task, ok := c.tasks[x.taskID]
	if !ok || terminalTaskStatus(task.Status) {
		c.stopTaskPoll(x.taskID)
		return
	}
	now := c.a.cfg.Now()
	res := x.result
	from := task.Status
	switch {
	case x.err != nil || res.Missing:
		// 任务已不存在（查询失败/丢失）：投影落 error + task_lost，并以错误回执收口
		// 绑定调用，避免留下悬空 tool_call（§5.11.2）。
		task.Status = TaskError
		task.Error = "task_lost"
		task.UpdatedAt = now
		c.putTask(task)
		c.emitState("task", task.ID, string(from), string(TaskError), "task_lost", 0)
		c.emit(EventTaskUpdated, task.TurnID, task)
		c.deliverTaskOutcome(task, `{"ok":false,"error":"TASK_LOST"}`, true, ToolError, "task_lost")
		c.stopTaskPoll(task.ID)
	case terminalTaskStatus(res.Status):
		task.Status = res.Status
		if res.Status == TaskError && res.Content != "" {
			task.Error = res.Content
		}
		task.UpdatedAt = now
		c.putTask(task)
		c.emitState("task", task.ID, string(from), string(res.Status), "task_poll", 0)
		c.emit(EventTaskUpdated, task.TurnID, task)
		content := res.Content
		if content == "" {
			content = fmt.Sprintf(`{"ok":true,"state":"%s"}`, res.Status)
		}
		outcome := ToolDone
		switch res.Status {
		case TaskError, TaskDetached:
			outcome = ToolError
		case TaskCancelled:
			outcome = ToolCancelled
		}
		c.deliverTaskOutcome(task, content, res.IsError || res.Status != TaskDone, outcome, "task_poll")
		c.stopTaskPoll(task.ID)
	default:
		// 仍在运行：更新投影并按 PollAfter（缺省 TaskPollInterval）续期。
		if res.Status != "" {
			task.Status = res.Status
		} else {
			task.Status = TaskRunning
		}
		task.Error = ""
		task.UpdatedAt = now
		delay := res.PollAfter
		if delay <= 0 {
			delay = c.a.cfg.TaskPollInterval
		}
		if delay > 0 {
			task.Wait = WaitSpec{Kind: WaitTask, Ref: task.ID, Deadline: now.Add(delay)}
		} else {
			task.Wait = WaitSpec{Kind: WaitTask, Ref: task.ID} // 无轮询：只留 task_done 唤醒
		}
		c.putTask(task)
		if from != task.Status {
			c.emitState("task", task.ID, string(from), string(task.Status), "task_poll", 0)
		}
		c.emit(EventTaskUpdated, task.TurnID, task)
		c.scheduleTaskPoll(task.ID, task.Wait)
	}
}

// deliverTaskOutcome 把任务终态合成工具回执投给当前活跃 Turn，并结算等待调用。
//
// 投递失败（无活跃 turn / 输入缓冲满）只记日志：任务投影仍按结果落终态，
// poller 路径没有 Receipt 可回（与 handleToolResult 的 queue_full 拒绝不同）。
// 无论是否投递成功，Inflight 中对应的等待调用都要 settle——不留悬空 tool_call。
func (c *Chat) deliverTaskOutcome(task TaskState, content string, isError bool, outcome ToolOutcome, reason string) bool {
	if task.CallID == "" || c.active < 0 || c.activeInput == nil {
		return false
	}
	t := &c.turns[c.active]
	if task.TurnID != "" && task.TurnID != t.TurnID {
		return false
	}
	delivered := false
	select {
	case c.activeInput <- TurnInput{Kind: TurnInputToolResult, Result: &ToolResult{
		CallID: task.CallID, Content: content, IsError: isError,
	}}:
		delivered = true
	default:
		c.a.logger.Warn("agent: task result not delivered",
			"chat", c.id, "task", task.ID, "call", task.CallID, "reason", reason)
	}
	for i := range t.Inflight {
		tc := &t.Inflight[i]
		if tc.CallID != task.CallID || tc.Phase == ToolSettled {
			continue
		}
		from := tc.Phase
		tc.Phase = ToolSettled
		tc.Outcome = outcome
		tc.Reason = reason
		tc.Wait = WaitSpec{}
		c.emitState("tool", tc.CallID, string(from), string(ToolSettled), reason, 0)
		c.emit(EventToolEnded, t.TurnID, map[string]any{
			"call_id": tc.CallID, "phase": ToolSettled, "outcome": outcome, "reason": reason,
		})
	}
	t.RefreshInterruptibility()
	if delivered && t.Status == TurnAwaitingTask {
		c.transitionTurn(t, TurnRunning, reason, 0)
	}
	return delivered
}

func (c *Chat) handleMember(x *memberCmd) {
	switch x.kind() {
	case cmdAddMember:
		target := x.target
		if target.Agent == "" {
			target.Agent = "default"
		}
		if !c.memberExists(target) {
			n := len(c.members) + 1
			// 加入位置记录在成员上（G18）：from_now/summary 的上下文切片起点。
			joined := len(c.messages)
			p := participantFromTarget(n, target, c.a.cfg.Now())
			p.JoinedMessage = joined
			p.Transcript = x.memberOpts.Transcript
			p.TranscriptSummary = x.memberOpts.Summary
			p.Reassign = x.memberOpts.Reassign
			c.targets = append(c.targets, target)
			c.members = append(c.members, p)
			from := c.mode
			c.mode = deriveMode(len(c.members), c.opts.Mode)
			c.accept(x)
			c.emit(EventParticipantAdded, "", map[string]any{"member": c.members[len(c.members)-1]})
			// 新成员初始 active（从“不存在”进入）：member scope 的显式状态点。
			c.emitState("member", c.members[len(c.members)-1].ID, "", string(MemberActive), "added", 0)
			c.appendSystemMessage(fmt.Sprintf("「%s」加入会话（历史交接：%s）", target.Agent, transcriptPolicyLabel(x.memberOpts.Transcript)))
			if x.memberOpts.Transcript != "" && x.memberOpts.Transcript != TranscriptFromNow {
				c.emit(EventHandoffCommitted, "", map[string]any{
					"policy": x.memberOpts.Transcript,
					"member": c.members[len(c.members)-1].ID,
				})
			}
			if from != c.mode {
				c.emit(EventModeChanged, "", map[string]any{"from": from, "to": c.mode})
			}
			c.publishSnapshot(c.revision)
			return
		}
		c.reject(x, CodeInvalid, "participant already exists")
	case cmdRemoveMember:
		for i := range c.members {
			if c.members[i].ID == x.memberID || string(c.members[i].Agent) == x.memberID {
				m := c.members[i]
				// 移除策略：本次 Remove 的 opts 优先，其次成员加入时记录，
				// 最后回落到 transfer（旧行为）。
				policy := x.memberOpts.Reassign
				if policy == "" {
					policy = m.Reassign
				}
				// 被移除的是当前发言者：在当前工具/步骤安全点停轮（复用 P3.6
				// 安全点机制）。不立即 settle 在飞工具，也不在此处取消 ctx。
				speakerRemoved := c.active >= 0 && !c.stopping &&
					!terminalTurnStatus(c.turns[c.active].Status) &&
					c.turns[c.active].Participant == m.ID
				memberFrom := m.Status
				m.Status = MemberRemoved
				c.members = append(c.members[:i], c.members[i+1:]...)
				if i < len(c.targets) {
					c.targets = append(c.targets[:i], c.targets[i+1:]...)
				}
				from := c.mode
				c.mode = deriveMode(len(c.members), c.opts.Mode)
				c.accept(x)
				c.emitState("member", m.ID, string(memberFrom), string(MemberRemoved), "removed", 0)
				c.emit(EventParticipantRemoved, "", map[string]any{"member": m})
				c.appendSystemMessage(fmt.Sprintf("「%s」离开会话", m.Agent))
				// 归属该成员的未完成任务先转移/取消/分离，再决定群聊模式。
				c.reassignTasks(m.ID, policy)
				if from != c.mode {
					c.emit(EventModeChanged, "", map[string]any{"from": from, "to": c.mode})
				}
				if len(c.members) == 0 {
					c.appendSystemMessage("会话已无成员")
					chatFrom := c.status
					c.transitionChat(ChatEmpty)
					if chatFrom != ChatEmpty && chatFrom.CanTransition(ChatEmpty) {
						c.emitState("chat", c.id, string(chatFrom), string(ChatEmpty), "last_member_removed", 0)
					}
				}
				if speakerRemoved {
					// 复用 graceful 安全点：atBoundary 立即收口，否则等下一次
					// 安全点 update（maybeStopAtSafePoint）再收口。stopReason
					// 预置为 member_removed，beginGracefulStop 不再覆盖。
					c.stopGraceful = true
					c.stopReason = "member_removed"
					if c.atBoundary {
						c.beginGracefulStop()
					}
				}
				c.publishSnapshot(c.revision)
				return
			}
		}
		c.reject(x, CodeTargetGone, "participant not found")
	case cmdUpdateMember:
		for i := range c.members {
			if c.members[i].ID == x.memberID || string(c.members[i].Agent) == x.memberID {
				if x.patch.Agent != nil {
					c.members[i].Agent = *x.patch.Agent
				}
				if x.patch.Role != nil {
					c.members[i].Role = *x.patch.Role
				}
				// 上下文交接策略/摘要变更从下一次开轮起生效（本轮请求头已冻结）。
				if x.patch.Transcript != nil {
					c.members[i].Transcript = *x.patch.Transcript
				}
				if x.patch.TranscriptSummary != nil {
					c.members[i].TranscriptSummary = *x.patch.TranscriptSummary
				}
				if i < len(c.targets) {
					if x.patch.Agent != nil {
						c.targets[i].Agent = *x.patch.Agent
					}
					if x.patch.Role != nil {
						c.targets[i].Role = *x.patch.Role
					}
					if x.patch.LLM != nil {
						c.targets[i].LLM = *x.patch.LLM
					}
					if x.patch.Tools != nil {
						c.targets[i].Tools = *x.patch.Tools
					}
				}
				c.accept(x)
				c.emit(EventParticipantUpdated, "", map[string]any{"member": c.members[i]})
				c.appendSystemMessage(fmt.Sprintf("「%s」的配置已更新", c.members[i].Agent))
				c.publishSnapshot(c.revision)
				return
			}
		}
		c.reject(x, CodeTargetGone, "participant not found")
	}
}

// idleForLifecycle 是 Archive/Delete 共用的单一 idle 判定（§5.6 / G16 admission
// seam）。返回 false 时 reason 是第一个命中的在飞来源；discarded/consumed 的
// inbox 项已是终态，不阻塞生命周期操作。
func (c *Chat) idleForLifecycle() (bool, string) {
	if c.active >= 0 {
		return false, "turn in flight"
	}
	// active 被异常清空后仍可能有悬空调用：任何非 settled 的 Inflight 都算在飞。
	for i := range c.turns {
		for j := range c.turns[i].Inflight {
			if c.turns[i].Inflight[j].Phase != ToolSettled {
				return false, "tool in flight"
			}
		}
	}
	for _, task := range c.tasks {
		if task.Status == TaskPending || task.Status == TaskRunning {
			return false, "task in flight"
		}
	}
	for _, ask := range c.asks {
		if ask.Status == AskPending {
			return false, "ask pending"
		}
	}
	for _, it := range c.inbox {
		switch it.Status {
		case InboxQueued, InboxBlocked, InboxClaimed, InboxInserted:
			return false, "inbox pending"
		}
	}
	return true, ""
}

func (c *Chat) handleLifecycle(x *lifecycleCmd) {
	switch x.kind() {
	case cmdArchive:
		if c.status == ChatArchived {
			// 幂等：已归档时重复 Archive 只 accept，不再发事件/快照。
			c.accept(x)
			return
		}
		if ok, reason := c.idleForLifecycle(); !ok {
			c.reject(x, CodeBusy, reason)
			return
		}
		// idle 应已无 pending task/ask；仍清一次残留 timer，避免归档后僵尸唤醒。
		c.stopAllTaskPolls()
		c.stopAllAskTimers()
		chatFrom := c.status
		c.transitionChat(ChatArchived)
		c.accept(x)
		c.emit(EventChatArchived, "", nil)
		if chatFrom.CanTransition(ChatArchived) {
			c.emitState("chat", c.id, string(chatFrom), string(ChatArchived), "archive", 0)
		}
		c.publishSnapshot(c.revision)
	case cmdDelete:
		if c.status == ChatDeleted {
			// 幂等：正常路径不可达（loop 已停）；重复 Delete 只收口 loop。
			c.accept(x)
			c.stopLoop()
			return
		}
		if ok, reason := c.idleForLifecycle(); !ok {
			c.reject(x, CodeBusy, reason)
			return
		}
		// 删除前显式上报每个 discarded inbox 项（不静默）。
		for _, it := range c.inbox {
			if it.Status != InboxDiscarded {
				continue
			}
			c.emit(EventInboxChanged, "", map[string]any{
				"item": it.ID, "status": InboxDiscarded, "reason": "chat_deleted",
			})
		}
		chatFrom := c.status
		c.transitionChat(ChatDeleted)
		c.closedFlag.Store(true)
		c.accept(x)
		c.emit(EventChatDeleted, "", nil)
		if chatFrom.CanTransition(ChatDeleted) {
			c.emitState("chat", c.id, string(chatFrom), string(ChatDeleted), "delete", 0)
		}
		c.publishSnapshot(c.revision)
		c.stopAllTaskPolls()
		c.stopAllAskTimers()
		// 删除后清空该 chat 的命令日志：Delete 之前的行不再需要重放。
		c.clearCommandLog()
		c.stopLoop()
	}
}

// handleArtifact 是 PutArtifact 的 loop 侧实现：版本只在这里递增，事件只记
// ArtifactDelta（URI + 元数据），不追加聊天消息。幂等性：durable 重放同一命令
// 会再 +1 一次——version 是“写入次数”而非内容摘要，at-least-once 下允许重复；
// 宿主可用 SHA256/URI 去重，或按 command ID 自行判重。
func (c *Chat) handleArtifact(x *artifactCmd) {
	if x.name == "" || x.uri == "" {
		c.reject(x, CodeInvalid, "artifact name and uri required")
		return
	}
	version := 1
	prevURI := ""
	if prev, ok := c.artifacts[x.name]; ok {
		version = prev.Version + 1
		prevURI = prev.URI
	}
	if c.artifacts == nil {
		c.artifacts = make(map[string]ArtifactState)
	}
	c.putArtifact(ArtifactState{
		Name:      x.name,
		Version:   version,
		URI:       x.uri,
		Size:      x.size,
		SHA256:    x.sha256,
		Meta:      stCopyStringMap(x.meta),
		UpdatedAt: c.a.cfg.Now(),
	})
	c.emit(EventArtifactDelta, "", ArtifactDelta{
		Name:    x.name,
		Version: version,
		Op:      "put",
		URI:     x.uri,
		PrevURI: prevURI,
		Size:    x.size,
		SHA256:  x.sha256,
	})
	c.publishSnapshot(c.revision)
	c.accept(x)
}

// ── 事件与快照 ───────────────────────────────────────────────────────

func (c *Chat) emit(t EventType, turnID string, data any) error {
	ev := c.hub.build(t, data)
	ev.ChatID = c.id
	ev.TurnID = turnID
	c.revision = ev.Seq

	// loop 内（batch 非 nil）：只缓冲，由 commitBatch 在命令末尾统一落盘。
	// 启动/恢复阶段（batch 为 nil）：立即落盘，一次 build 同时用于持久化与发布。
	if c.batch != nil {
		payload, _ := json.Marshal(data)
		c.batch.add(ev, StoredEvent{Seq: ev.Seq, Type: t, TurnID: turnID, Payload: payload, At: ev.Time})
		return nil
	}

	var persistErr error
	var snap *Snapshot
	if c.store != nil {
		payload, _ := json.Marshal(data)
		s := c.buildSnapshot(ev.Seq)
		snap = &s
		persistErr = c.store.Tx(c.ctx, c.scope, c.id, func(tx Tx) error {
			if tx.Revision()+1 != ev.Seq {
				return ErrRevisionConflict
			}
			if err := tx.AppendEvents(StoredEvent{Seq: ev.Seq, Type: t, TurnID: turnID, Payload: payload, At: ev.Time}); err != nil {
				return err
			}
			return tx.SaveSnapshot(s)
		})
		if persistErr != nil {
			c.markPersistFailure(persistErr)
		}
	}
	// 与 commitBatch 相同的可见性顺序：先发布快照，再投递事件。
	if snap != nil {
		c.snap.Store(snap)
	} else {
		c.publishSnapshot(ev.Seq)
	}
	c.hub.deliver(ev)
	return persistErr
}

// eventBatch 收集一条命令处理期间产生的全部事件：持久化（一次事务 + 一次
// 快照）推迟到命令末尾，事件仍按 Seq 即时投递。保证：
//   - 单条命令的事件原子落盘（不再每事件一个事务/一次全量快照）；
//   - 快照只在落盘后发布，且先于事件投递：外部看到的状态一定已持久化，
//     订阅者收到事件时快照已包含其对应状态。
type eventBatch struct {
	firstSeq uint64
	lastSeq  uint64
	stored   []StoredEvent
	out      []Event
}

func (b *eventBatch) add(ev Event, se StoredEvent) {
	if len(b.out) == 0 {
		b.firstSeq = se.Seq
	}
	b.lastSeq = se.Seq
	b.stored = append(b.stored, se)
	b.out = append(b.out, ev)
}

// beginBatch 在 loop 处理每条命令前开启事件批次；无 Store（纯内存）时不缓冲。
// 脏集合按需分配：没有变化的命令不产生额外分配。
func (c *Chat) beginBatch() {
	if c.store == nil {
		c.batch = nil
		return
	}
	c.batch = &eventBatch{}
	c.snapDirty = false
	c.batchActiveBefore = c.active
	c.dirtyTurns = nil
	c.dirtySteps = nil
	c.dirtyRequests = nil
	c.dirtyAsks = nil
	c.dirtyTasks = nil
	c.dirtyArtifacts = nil
}

// commitBatch 结束当前批次：一次事务写全部事件 + 一次快照，然后按序投递。
// 持久化失败不影响投递（内存态即对外真相），但会 markPersistFailure。
func (c *Chat) commitBatch() error {
	b := c.batch
	if b == nil {
		return nil
	}
	dirty := c.snapDirty
	full := c.forceFullSave
	c.snapDirty = false
	if len(b.out) == 0 && !dirty && !full {
		c.batch = nil
		c.resetDirty()
		return nil
	}

	var persistErr error
	// 已降级时不再尝试写存储（避免每条内部命令都撞一次失败路径）。
	if c.store != nil && c.degraded.Load() == nil {
		persistErr = c.store.Tx(c.ctx, c.scope, c.id, func(tx Tx) error {
			if tx.Revision()+1 != b.firstSeq {
				return fmt.Errorf("%w: chat %s batch starts at seq %d, store revision %d",
					ErrRevisionConflict, c.id, b.firstSeq, tx.Revision())
			}
			if err := tx.AppendEvents(b.stored...); err != nil {
				return err
			}
			// 启动/建会话期一次全量 checkpoint；稳态走增量，外部 Store 回退整快照。
			if full {
				return tx.SaveSnapshot(c.buildSnapshot(b.lastSeq))
			}
			if dt, ok := tx.(DeltaTx); ok {
				return dt.CommitSnapshotDelta(c.buildDelta(b.lastSeq))
			}
			return tx.SaveSnapshot(c.buildSnapshot(b.lastSeq))
		})
		if persistErr != nil {
			c.markPersistFailure(persistErr)
		}
	}
	if persistErr == nil {
		c.persistedMessages = len(c.messages)
		c.forceFullSave = false
	}

	// 可见性顺序：快照先于事件。发布必须在清脏之前——snapshotTurns 依赖
	// dirtyTurns 只重 clone 变更的轮。用 publishSnapshotNow 绕过 batch 延迟。
	if c.batchActiveBefore >= 0 {
		c.markTurnDirty(c.batchActiveBefore)
	}
	c.markTurnDirty(c.active)
	if len(b.out) > 0 || dirty || full {
		c.publishSnapshotNow(c.revision)
	}
	c.batch = nil
	c.resetDirty()
	for _, ev := range b.out {
		c.hub.deliver(ev)
	}
	return persistErr
}

// ── 增量持久化标记（loop-only）──────────────────────────────────────

// resetDirty 清空增量标记；提交成功后调用。
func (c *Chat) resetDirty() {
	c.dirtyTurns = nil
	c.dirtySteps = nil
	c.dirtyRequests = nil
	c.dirtyAsks = nil
	c.dirtyTasks = nil
	c.dirtyArtifacts = nil
}

func (c *Chat) markTurnDirty(idx int) {
	if c.batch == nil || idx < 0 {
		return
	}
	if c.dirtyTurns == nil {
		c.dirtyTurns = make(map[int]struct{})
	}
	c.dirtyTurns[idx] = struct{}{}
}

// markTurnDirtyPtr 按指针定位 turn 下标并标脏（transitionTurn 的入口）。
func (c *Chat) markTurnDirtyPtr(t *TurnState) {
	if t == nil {
		return
	}
	for i := range c.turns {
		if &c.turns[i] == t {
			c.markTurnDirty(i)
			return
		}
	}
}

func (c *Chat) markStepDirty(turnIdx int, st StepState) {
	if c.batch == nil || turnIdx < 0 {
		return
	}
	if c.dirtySteps == nil {
		c.dirtySteps = make(map[int]map[int]StepState)
	}
	m := c.dirtySteps[turnIdx]
	if m == nil {
		m = make(map[int]StepState)
		c.dirtySteps[turnIdx] = m
	}
	m[st.Index] = st
}

func (c *Chat) markRequestDirty(idx int, req *RequestEnvelope) {
	if c.batch == nil || idx < 0 || req == nil {
		return
	}
	if c.dirtyRequests == nil {
		c.dirtyRequests = make(map[int]*RequestEnvelope)
	}
	c.dirtyRequests[idx] = req
}

// buildDelta 组装本命令的持久化增量。
//
// turn 行覆盖三类：显式标脏（transitionTurn）、命令开始时的活动轮
// （batchActiveBefore，覆盖"命令内结束旧轮"）、命令结束时的活动轮
// （覆盖轮内 inflight/wait/retry 的原地修改）。turn 行不含 Steps/Request。
func (c *Chat) buildDelta(rev uint64) SnapshotDelta {
	d := SnapshotDelta{
		Revision:      rev,
		Meta:          c.buildMetaSnapshot(rev),
		MessagesCount: len(c.messages),
		TurnsCount:    len(c.turns),
	}
	if c.persistedMessages < len(c.messages) {
		d.Messages = c.messages[c.persistedMessages:]
	}

	idxs := make(map[int]struct{}, len(c.dirtyTurns)+2)
	for idx := range c.dirtyTurns {
		idxs[idx] = struct{}{}
	}
	if c.batchActiveBefore >= 0 {
		idxs[c.batchActiveBefore] = struct{}{}
	}
	if c.active >= 0 {
		idxs[c.active] = struct{}{}
	}
	for idx := range idxs {
		if idx < 0 || idx >= len(c.turns) {
			continue
		}
		t := c.turns[idx]
		td := TurnDelta{Index: idx, Turn: t, Request: c.dirtyRequests[idx]}
		td.Turn.Steps = nil
		td.Turn.Request = nil
		if steps := c.dirtySteps[idx]; len(steps) > 0 {
			td.Steps = make([]StepState, 0, len(steps))
			for _, st := range steps {
				td.Steps = append(td.Steps, st)
			}
			sort.Slice(td.Steps, func(a, b int) bool { return td.Steps[a].Index < td.Steps[b].Index })
		}
		d.Turns = append(d.Turns, td)
	}
	sort.Slice(d.Turns, func(i, j int) bool { return d.Turns[i].Index < d.Turns[j].Index })
	for _, a := range c.dirtyAsks {
		d.Asks = append(d.Asks, a)
	}
	for _, x := range c.dirtyTasks {
		d.Tasks = append(d.Tasks, x)
	}
	for _, a := range c.dirtyArtifacts {
		d.Artifacts = append(d.Artifacts, a)
	}
	sort.Slice(d.Asks, func(i, j int) bool { return d.Asks[i].ID < d.Asks[j].ID })
	sort.Slice(d.Tasks, func(i, j int) bool { return d.Tasks[i].ID < d.Tasks[j].ID })
	sort.Slice(d.Artifacts, func(i, j int) bool { return d.Artifacts[i].Name < d.Artifacts[j].Name })
	return d
}

// putAsk/putTask/putArtifact 是实体 map 的唯一写入口：batch 期间同步记录脏值。
// 后续对同一实体的修改会覆盖脏值，提交时以最终状态为准。
func (c *Chat) putAsk(a AskState) {
	c.asks[a.ID] = a
	if c.batch == nil {
		return
	}
	if c.dirtyAsks == nil {
		c.dirtyAsks = make(map[string]AskState)
	}
	c.dirtyAsks[a.ID] = a
}

func (c *Chat) putTask(x TaskState) {
	c.tasks[x.ID] = x
	if c.batch == nil {
		return
	}
	if c.dirtyTasks == nil {
		c.dirtyTasks = make(map[string]TaskState)
	}
	c.dirtyTasks[x.ID] = x
}

func (c *Chat) putArtifact(a ArtifactState) {
	c.artifacts[a.Name] = a
	if c.batch == nil {
		return
	}
	if c.dirtyArtifacts == nil {
		c.dirtyArtifacts = make(map[string]ArtifactState)
	}
	c.dirtyArtifacts[a.Name] = a
}

// markPersistFailure 在首次持久化失败时把会话切到 degraded（只读）：
//   - 记录错误并打一条 Error 日志（后续失败静默，避免刷日志）；
//   - 取消在飞轮，避免继续消耗 LLM/工具却无法落盘；
//   - 变更类命令由 handle/enqueue 以 CodeStoreFailure 拒绝。
//
// 不尝试就地恢复：此时内存 revision 可能已领先 Store，后续写只会持续
// ErrRevisionConflict；正确恢复路径是重启进程后按命令日志重放。
func (c *Chat) markPersistFailure(err error) {
	if err == nil {
		return
	}
	// 停机取消导致的写失败不是数据损坏：c.ctx 已结束，会话正在收口，
	// 不进入 degraded（否则正常 Shutdown 会刷 ERROR 并误标只读）。
	if c.ctx != nil && c.ctx.Err() != nil && errors.Is(err, context.Canceled) {
		c.a.logger.Debug("agent: persist skipped during shutdown", "chat", c.id, "err", err)
		return
	}
	if c.degraded.CompareAndSwap(nil, &persistFailure{message: err.Error()}) {
		c.a.stats.persistFail.Add(1)
		c.a.logger.Error("agent: persistence failed; chat degraded to read-only",
			"chat", c.id, "err", err)
		if c.activeCancel != nil {
			c.activeCancel()
		}
	}
}

// Degraded 返回会话的持久化失败原因；nil 表示正常。
// 失败后该会话只读（变更类命令返回 CodeStoreFailure），重启恢复。
func (c *Chat) Degraded() error {
	if p := c.degraded.Load(); p != nil {
		return errors.New(p.message)
	}
	return nil
}

// emitState 是显式状态转移的唯一事件出口（G19）：只在 from != to 时发一条
// state_changed。调用方必须在状态**成功转移后**调用，并把转移前的值作为 from；
// 重复的同状态 update（from == to）由这里去重，不产生第二个事件。
//
// 语义：state_changed 只是投影事件；权威状态始终在 Turn/Step/Tool/Task/Ask/
// Member 的字段里（不引入第二状态源）。Attempt 只对 retry 相关转移填写。
func (c *Chat) emitState(scope, id, from, to, reason string, attempt int) {
	if from == to {
		return
	}
	turnID := ""
	switch scope {
	case "turn", "retry":
		turnID = id
	}
	c.emit(EventStateChanged, turnID, StateChanged{
		Scope:   scope,
		ID:      id,
		From:    from,
		To:      to,
		Reason:  reason,
		Attempt: attempt,
	})
}

// transitionTurn 推进 Turn 到 to 并发出精确 state_changed；非法/自转移只记日志
// 且不改变状态。进入 error/interrupted 时顺带把未结的重试收口为 exhausted。
func (c *Chat) transitionTurn(t *TurnState, to TurnStatus, reason string, attempt int) bool {
	if t == nil {
		return false
	}
	from := t.Status
	if from == to {
		return false
	}
	if err := t.Transition(to, reason); err != nil {
		c.a.stats.illegalTrans.Add(1)
		c.a.logger.Warn("agent: illegal turn transition", "turn", t.TurnID, "from", from, "to", to, "err", err)
		return false
	}
	c.markTurnDirtyPtr(t)
	c.emitState("turn", t.TurnID, string(from), string(to), reason, attempt)
	c.finalizeRetryOnTerminal(t, to)
	return true
}

// transitionChat 把 Chat 推进到 to：转移表允许才改状态，非法转移记日志并
// 保持原状态（fail-closed）。只改字段、不发事件——事件仍由调用点在既有位置
// 补发，保持既有事件顺序契约（例如 chat_idle 必须是可见终态的最后一个事件）。
func (c *Chat) transitionChat(to ChatStatus) bool {
	from := c.status
	if from == to {
		return false
	}
	if !from.CanTransition(to) {
		c.a.stats.illegalTrans.Add(1)
		c.a.logger.Warn("agent: illegal chat transition", "chat", c.id, "from", from, "to", to)
		return false
	}
	c.status = to
	return true
}

// applyRetryUpdate 合并 Runner 上报的重试状态（G19）。RetryState 仍是 TurnState
// 的字段（唯一状态源），这里只负责 phase 推进与事件：
//
//	scheduled -> Turn 转 retrying（若合法）+ retry_scheduled
//	running   -> retry_started
//	exhausted -> retry_exhausted
//	succeeded -> retry_succeeded + Turn 若 retrying 转 running
//
// 同一 phase 的重复上报不重复发事件。
func (c *Chat) applyRetryUpdate(t *TurnState, r *RetryState) {
	if t == nil || r == nil {
		return
	}
	oldPhase := RetryPhase("")
	oldAttempt := 0
	if t.Retry != nil {
		oldPhase = t.Retry.Phase
		oldAttempt = t.Retry.Attempt
	}
	next := *r
	t.Retry = &next
	if oldPhase == next.Phase && oldAttempt == next.Attempt {
		return
	}
	attempt := next.Attempt
	// 同相位、新尝试序号（如连续两次 retry_scheduled）：仍要上报事件（UI 的 n/N 进度），
	// 但不重复产生 state_changed（相位未变）。
	if oldPhase == next.Phase {
		switch next.Phase {
		case RetryScheduled:
			c.emit(EventRetryScheduled, t.TurnID, *t.Retry)
		case RetryRunning:
			c.emit(EventRetryStarted, t.TurnID, *t.Retry)
		}
		return
	}
	switch next.Phase {
	case RetryScheduled:
		if t.Status.CanTransition(TurnRetrying) {
			c.transitionTurn(t, TurnRetrying, "retry_scheduled", attempt)
		}
		c.emit(EventRetryScheduled, t.TurnID, *t.Retry)
	case RetryRunning:
		c.emit(EventRetryStarted, t.TurnID, *t.Retry)
	case RetryExhausted:
		c.emit(EventRetryExhausted, t.TurnID, *t.Retry)
	case RetrySucceeded:
		c.emit(EventRetrySucceeded, t.TurnID, *t.Retry)
		if t.Status == TurnRetrying {
			c.transitionTurn(t, TurnRunning, "retry_succeeded", attempt)
		}
	}
	c.emitState("retry", t.TurnID, string(oldPhase), string(next.Phase), "retry_"+string(next.Phase), attempt)
}

// maybeRetrySucceeded 在轮内出现实际 step 进展（running/streaming/complete）时，
// 把仍在 scheduled/running 的重试判定为成功：phase=succeeded + retry_succeeded，
// Turn 若停在 retrying 则回到 running（§5.11.3 Retry 是一等状态）。
func (c *Chat) maybeRetrySucceeded(t *TurnState, status StepStatus) {
	if t == nil || t.Retry == nil {
		return
	}
	switch status {
	case StepRunning, StepStreaming, StepComplete:
	default:
		return
	}
	if t.Retry.Phase != RetryScheduled && t.Retry.Phase != RetryRunning {
		return
	}
	old := t.Retry.Phase
	t.Retry.Phase = RetrySucceeded
	attempt := t.Retry.Attempt
	c.emit(EventRetrySucceeded, t.TurnID, *t.Retry)
	c.emitState("retry", t.TurnID, string(old), string(RetrySucceeded), "retry_succeeded", attempt)
	if t.Status == TurnRetrying {
		c.transitionTurn(t, TurnRunning, "retry_succeeded", attempt)
	}
}

// finalizeRetryOnTerminal 在轮进入 error/interrupted 时把未结的重试收口为
// exhausted（已 succeeded/exhausted 的不再改变）。
func (c *Chat) finalizeRetryOnTerminal(t *TurnState, status TurnStatus) {
	if t == nil || t.Retry == nil {
		return
	}
	if status != TurnError && status != TurnInterrupted {
		return
	}
	if t.Retry.Phase == RetrySucceeded || t.Retry.Phase == RetryExhausted {
		return
	}
	old := t.Retry.Phase
	t.Retry.Phase = RetryExhausted
	c.emit(EventRetryExhausted, t.TurnID, *t.Retry)
	c.emitState("retry", t.TurnID, string(old), string(RetryExhausted), "retry_exhausted", t.Retry.Attempt)
}

// envelopeToolCall 是 ToolCall 的规范化形式：只保留名称与参数，剔除调用 ID
// （ID 只用于运行时关联，不影响请求语义）。
type envelopeToolCall struct {
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// envelopeMessage 是 ContextHash 的规范化输入：只保留影响模型请求语义的字段，
// 剔除 ID/CreatedAt 等与内容无关的易变字段，保证同内容不同时间得到同一哈希。
type envelopeMessage struct {
	Role      Role               `json:"role"`
	Text      string             `json:"text,omitempty"`
	Name      string             `json:"name,omitempty"`
	ToolCalls []envelopeToolCall `json:"tool_calls,omitempty"`
}

// requestContextHash 对即将发送的消息做规范化 JSON 的 sha256（hex）。
func requestContextHash(msgs []Message) string {
	canon := make([]envelopeMessage, len(msgs))
	for i, m := range msgs {
		em := envelopeMessage{Role: m.Role, Text: m.Text, Name: m.Name}
		if len(m.ToolCalls) > 0 {
			em.ToolCalls = make([]envelopeToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				em.ToolCalls[j] = envelopeToolCall{Name: tc.Name, Arguments: tc.Arguments}
			}
		}
		canon[i] = em
	}
	b, err := json.Marshal(canon)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// buildRequestEnvelope 冻结本轮请求头（G14）：模型/agent/role/effort/工具集 +
// 上下文摘要。Tools 取 Actor 工具选择排序后的 Allow 列表。
func (c *Chat) buildRequestEnvelope(turnID string, actor Actor, msgs []Message) *RequestEnvelope {
	tools := append([]string(nil), actor.Tools.Allow...)
	sort.Strings(tools)
	return &RequestEnvelope{
		TurnID:       turnID,
		Model:        actor.LLM.Model,
		Agent:        string(actor.Agent),
		Role:         string(actor.Role),
		Effort:       actor.Thinking.Effort,
		Tools:        tools,
		MessageCount: len(msgs),
		ContextHash:  requestContextHash(msgs),
		CapturedAt:   c.a.cfg.Now(),
	}
}

// RequestEnvelope 返回某轮的请求头快照（只读查询）；未冻结/未知 turn 返回 false。
func (c *Chat) RequestEnvelope(turnID string) (RequestEnvelope, bool) {
	s := c.Snapshot()
	for i := range s.Turns {
		if s.Turns[i].TurnID != turnID {
			continue
		}
		if s.Turns[i].Request == nil {
			return RequestEnvelope{}, false
		}
		req := *s.Turns[i].Request
		req.Tools = append([]string(nil), req.Tools...)
		return req, true
	}
	return RequestEnvelope{}, false
}

// publishSnapshotNow 立即构建并发布快照（忽略 batch 延迟）。仅用于明确的
// 可见性契约点（如 runner 启动前），其余场景一律走 publishSnapshot。
func (c *Chat) publishSnapshotNow(rev uint64) {
	s := c.buildSnapshotForPublish(rev)
	c.snap.Store(&s)
}

func (c *Chat) publishSnapshot(rev uint64) {
	// batch 期间不发布中间态：命令级原子可见（且保证"可见即已持久化"）。
	if c.batch != nil {
		c.snapDirty = true
		return
	}
	s := c.buildSnapshot(rev)
	c.snap.Store(&s)
}

// snapshotHeader 构造快照的公共头部（ChatState/Targets/Inflight/Inbox/Pending）。
// 不包含 Messages/Turns/Tasks/Asks/Artifacts 列表，供完整快照与 meta-only 快照复用。
func (c *Chat) snapshotHeader(rev uint64) Snapshot {
	var inflight []ToolCallState
	active := ""
	if c.active >= 0 {
		active = c.turns[c.active].TurnID
		inflight = append([]ToolCallState(nil), c.turns[c.active].Inflight...)
	}
	pending := 0
	for _, it := range c.inbox {
		if it.Status == InboxQueued || it.Status == InboxBlocked {
			pending++
		}
	}
	pendingAsks := 0
	for _, ask := range c.asks {
		if ask.Status == AskPending {
			pendingAsks++
		}
	}
	cs := ChatState{
		ChatID:     c.id,
		Status:     c.status,
		Mode:       c.mode,
		Round:      c.round,
		Inbox:      pending,
		ActiveTurn: active,
		Turns:      len(c.turns),
		Tasks:      len(c.tasks),
		Asks:       pendingAsks,
		Artifacts:  len(c.artifacts),
		Members:    append([]ParticipantState(nil), c.members...),
		Revision:   rev,
		Idle:       c.active < 0 && pending == 0 && c.status != ChatBusy,
	}
	if deg := c.degraded.Load(); deg != nil {
		cs.Degraded = true
		cs.DegradedReason = deg.message
	}
	return Snapshot{
		ChatID:        c.id,
		SchemaVersion: SnapshotSchemaVersion,
		Revision:      rev,
		Chat:          cs,
		// Targets 与 Members 同序持久化：resume/fork 后 @mention 与 LLM/Thinking/
		// Tools 路由据此重建，不依赖进程内 meta.targets。
		Targets:  stCopyTargets(c.targets),
		Inflight: inflight,
		Inbox:    append([]InboxItem(nil), c.inbox...),
		Pending:  c.projectPending(),
		Idle:     cs.Idle,
	}
}

// snapshotTurns 返回本轮要发布的 turns 切片：命令批次内复用缓存，只重新
// clone 变更的轮；无批次（启动/纯内存）时全量 clone。返回值每次都是新切片
// 头，元素在未变更时与上次发布共享（TurnState 值与其副本切片均视为不可变）。
func (c *Chat) snapshotTurns() []TurnState {
	n := len(c.turns)
	if c.batch == nil || c.snapTurns == nil || len(c.snapTurns) > n {
		out := make([]TurnState, n)
		for i := range c.turns {
			out[i] = c.cloneTurnForSnapshot(i)
		}
		c.snapTurns = out
		return out
	}
	out := make([]TurnState, n)
	copy(out, c.snapTurns)
	for i := len(c.snapTurns); i < n; i++ {
		out[i] = c.cloneTurnForSnapshot(i)
	}
	for idx := range c.dirtyTurns {
		if idx >= 0 && idx < n {
			out[idx] = c.cloneTurnForSnapshot(idx)
		}
	}
	// 活跃轮即使未被显式标脏也刷新一次（轮内原地修改的兜底）。
	if c.active >= 0 && c.active < n {
		out[c.active] = c.cloneTurnForSnapshot(c.active)
	}
	c.snapTurns = out
	return out
}

func (c *Chat) cloneTurnForSnapshot(i int) TurnState {
	t := cloneTurn(c.turns[i])
	t.RefreshInterruptibility()
	return t
}

// buildMetaSnapshot 构造 meta-only 快照（组件化持久化的 Meta 分量）。
func (c *Chat) buildMetaSnapshot(rev uint64) Snapshot { return c.snapshotHeader(rev) }

// buildSnapshot 构造完整快照（只读：不写 turn 缓存，可从任意 goroutine 调用）。
func (c *Chat) buildSnapshot(rev uint64) Snapshot {
	return c.buildSnapshotWith(rev, false)
}

// buildSnapshotForPublish 是 loop 内的发布路径：复用 turn 缓存、只重新 clone
// 变更的轮。仅限 loop 线程调用（会写 c.snapTurns）。
func (c *Chat) buildSnapshotForPublish(rev uint64) Snapshot {
	return c.buildSnapshotWith(rev, true)
}

func (c *Chat) buildSnapshotWith(rev uint64, useTurnCache bool) Snapshot {
	snap := c.snapshotHeader(rev)
	// 消息严格 append-only 且元素从不就地修改 → 快照可与 c.messages 共享底层
	// 数组（旧快照的 len 固定，不会看到后续 append）；公共 Snapshot() 仍深拷贝。
	snap.Messages = c.messages
	if useTurnCache {
		snap.Turns = c.snapshotTurns()
	} else {
		turns := make([]TurnState, len(c.turns))
		for i := range c.turns {
			turns[i] = c.cloneTurnForSnapshot(i)
		}
		snap.Turns = turns
	}

	// tasks 按 ID 排序：map 遍历顺序不稳定，快照须可复现（字节级往返的前提）。
	tasks := make([]TaskState, 0, len(c.tasks))
	for _, task := range c.tasks {
		tasks = append(tasks, task)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	snap.Tasks = tasks

	asks := make([]AskState, 0, len(c.asks))
	for _, ask := range c.asks {
		asks = append(asks, ask)
	}
	sort.Slice(asks, func(i, j int) bool { return asks[i].ID < asks[j].ID })
	snap.Asks = asks

	var artifacts []ArtifactState
	if len(c.artifacts) > 0 {
		artifacts = make([]ArtifactState, 0, len(c.artifacts))
		for _, art := range c.artifacts {
			artifacts = append(artifacts, stCopyArtifactState(art))
		}
		sort.Slice(artifacts, func(i, j int) bool { return artifacts[i].Name < artifacts[j].Name })
	}
	snap.Artifacts = artifacts
	return snap
}

// ── pending writes 投影 ─────────────────────────────────────────────

// pendingToolPayload 是 tool_wait 项的最小载荷（call_id / phase / wait / reason）。
type pendingToolPayload struct {
	CallID string    `json:"call_id"`
	Phase  ToolPhase `json:"phase"`
	Wait   WaitSpec  `json:"wait,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// pendingAskPayload 是 ask 项的最小载荷（id / question / expires / call_id）。
type pendingAskPayload struct {
	ID       string    `json:"id"`
	Question string    `json:"question,omitempty"`
	Expires  time.Time `json:"expires,omitempty"`
	CallID   string    `json:"call_id,omitempty"`
}

func marshalPending(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 {
		return nil
	}
	return b
}

// projectPending 从权威状态（Turns/Tasks/Asks）派生 pending 投影；只是视图，
// 不引入第二套状态源。已 settle/cancelled/done/expired 的项不会出现。
//
// 排序固定为 Kind 再 ID，保证同一状态下的快照逐字节一致。
func (c *Chat) projectPending() []PendingWrite {
	var out []PendingWrite
	for i := range c.turns {
		t := &c.turns[i]
		for j := range t.Inflight {
			tc := &t.Inflight[j]
			// 工具没有独立的 cancelled phase：取消以 settled + Outcome=cancelled 表达。
			if tc.Phase == ToolSettled || tc.Outcome == ToolCancelled {
				continue
			}
			out = append(out, PendingWrite{
				ID:     "pw_tool_" + tc.CallID,
				ChatID: c.id,
				TurnID: t.TurnID,
				Step:   t.Step,
				Kind:   PendingToolWait,
				Ref:    tc.CallID,
				Payload: marshalPending(pendingToolPayload{
					CallID: tc.CallID,
					Phase:  tc.Phase,
					Wait:   tc.Wait,
					Reason: tc.Reason,
				}),
			})
		}
	}
	for _, task := range c.tasks {
		if task.Status != TaskPending && task.Status != TaskRunning {
			continue
		}
		out = append(out, PendingWrite{
			ID:      "pw_task_" + task.ID,
			ChatID:  c.id,
			TurnID:  task.TurnID,
			Kind:    PendingTask,
			Ref:     task.ID,
			Payload: marshalPending(task),
		})
	}
	for _, ask := range c.asks {
		if ask.Status != AskPending {
			continue
		}
		out = append(out, PendingWrite{
			ID:     "pw_ask_" + ask.ID,
			ChatID: c.id,
			TurnID: ask.TurnID,
			Kind:   PendingAsk,
			Ref:    ask.ID,
			Payload: marshalPending(pendingAskPayload{
				ID:       ask.ID,
				Question: ask.Question,
				Expires:  ask.Expires,
				CallID:   ask.CallID,
			}),
		})
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func cloneTurn(t TurnState) TurnState {
	out := t
	out.Steps = append([]StepState(nil), t.Steps...)
	out.Inflight = append([]ToolCallState(nil), t.Inflight...)
	if t.Retry != nil {
		r := *t.Retry
		out.Retry = &r
	}
	if t.Request != nil {
		req := *t.Request
		req.Tools = append([]string(nil), t.Request.Tools...)
		out.Request = &req
	}
	out.Actor = stCopyActor(t.Actor)
	return out
}

func cloneSnapshot(s Snapshot) Snapshot {
	out := s
	out.Chat.Members = append([]ParticipantState(nil), s.Chat.Members...)
	out.Targets = stCopyTargets(s.Targets)
	if s.Messages != nil {
		out.Messages = make([]Message, len(s.Messages))
		for i := range s.Messages {
			out.Messages[i] = stCopyMessage(s.Messages[i])
		}
	}
	if s.Inbox != nil {
		out.Inbox = make([]InboxItem, len(s.Inbox))
		for i := range s.Inbox {
			out.Inbox[i] = stCopyInboxItem(s.Inbox[i])
		}
	}
	out.Inflight = append([]ToolCallState(nil), s.Inflight...)
	out.Asks = append([]AskState(nil), s.Asks...)
	out.Tasks = append([]TaskState(nil), s.Tasks...)
	out.Pending = stCopyPendingWrites(s.Pending)
	out.Artifacts = stCopyArtifacts(s.Artifacts)
	out.Turns = make([]TurnState, len(s.Turns))
	for i := range s.Turns {
		out.Turns[i] = cloneTurn(s.Turns[i])
	}
	return out
}

func (c *Chat) chatData(rev uint64) map[string]any {
	return map[string]any{"chat": c.snapshotHeader(rev).Chat}
}

// ── 内部工具 ─────────────────────────────────────────────────────────

func (c *Chat) base(kind commandKind) commandBase {
	return commandBase{ID: fmt.Sprintf("cmd_%d_%d", c.a.cfg.Now().UnixNano(), c.a.seq.Add(1)), Kind: kind}
}

// changeCommand 判断命令是否属于“变更类对外命令”：归档后必须在 loop 入口
// 拒绝。语义由 commandSpecs 的 change 字段声明（唯一真相）；未登记的 kind
// 视为非变更类（与旧实现的 default 分支一致）。
func changeCommand(cmd command) bool {
	spec, ok := lookupCommandSpec(cmd)
	return ok && spec.change
}

// archivedAllowedCommand 判断命令在归档状态下是否仍可入队/执行：只有 lifecycle
// 的 Archive（幂等 accept）与 Delete 放行（commandSpecs 的 archived 字段）。
func archivedAllowedCommand(cmd command) bool {
	spec, ok := lookupCommandSpec(cmd)
	return ok && spec.archived
}

func (c *Chat) enqueue(cmd command) (Receipt, error) {
	if c.closedFlag.Load() {
		return Receipt{CommandID: cmd.commandID(), Accepted: false, Code: CodeDeleted}, nil
	}
	// 删除后 loop 已停止：命令一律同步拒绝，且不写命令日志。
	// 归档后的变更命令也不写命令日志（避免无谓行），但仍入 mailbox，由 loop
	// 统一以 CodeArchived 异步拒绝（与 busy 拒绝一致的 Receipt 语义）。
	archived := false
	if s := c.snap.Load(); s != nil {
		switch s.Chat.Status {
		case ChatDeleted:
			return Receipt{CommandID: cmd.commandID(), Accepted: false, Code: CodeDeleted}, nil
		case ChatArchived:
			archived = !archivedAllowedCommand(cmd)
		}
	}
	// 持久化失败后 fail-closed：不再接受变更类命令，也不写命令日志
	// （写进去也无法在恢复时与状态对齐）。内部命令不走 enqueue。
	if changeCommand(cmd) && c.degraded.Load() != nil {
		return Receipt{
			CommandID: cmd.commandID(), Accepted: false, Code: CodeStoreFailure,
			Reason: "persistence failed; chat is read-only until restart",
		}, nil
	}
	r := Receipt{CommandID: cmd.commandID(), Accepted: true}

	// durable mailbox：对外命令先落命令日志再入 mailbox；内部命令
	// （encodeCommand 返回 errNotDurable）原样入队，不落日志。
	dc, _ := cmd.(durableCommand)
	durableID := ""
	if c.cmdStore != nil && dc != nil && !archived {
		kind, payload, err := encodeCommand(cmd)
		if err != nil {
			if !errors.Is(err, errNotDurable) {
				r.Accepted = false
				r.Code = CodeStoreFailure
				r.Reason = err.Error()
				return r, nil
			}
		} else {
			durableID = cmd.commandID()
			if durableID == "" {
				durableID = fmt.Sprintf("cmd_%s_%d", c.id, c.a.seq.Add(1))
			}
			rec := CommandRecord{
				ID:        durableID,
				ChatID:    c.id,
				Kind:      kind,
				Payload:   payload,
				CreatedAt: c.a.cfg.Now(),
			}
			if err := c.cmdStore.AppendCommand(c.opCtx(), c.scope, c.id, rec); err != nil {
				r.Accepted = false
				r.Code = CodeStoreFailure
				r.Reason = err.Error()
				return r, nil
			}
			dc.setDurableID(durableID)
		}
	}

	if err := c.mb.enqueue(cmd); err != nil {
		r.Accepted = false
		r.Code = CodeQueueFull
		c.a.stats.queueFull.Add(1)
		if durableID != "" {
			// 未被接受：撤销 splice 行，避免 resume 重放一个已拒绝的命令。
			if rmErr := c.cmdStore.RemoveCommand(c.opCtx(), c.scope, c.id, durableID); rmErr != nil {
				c.a.logger.Warn("agent: durable mailbox rollback failed",
					"chat", c.id, "command", durableID, "err", rmErr)
			}
		}
		return r, nil
	}
	return r, nil
}

// opCtx 是 Store 侧命令日志操作使用的上下文：不受 Chat ctx 取消影响，
// 保证 Delete/Shutdown 过程中仍能删除已处理或已清理的 splice 行。
func (c *Chat) opCtx() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(c.ctx)
}

// clearDurable 在 loop 处理完命令后删除其 splice 行；失败只记日志（行保留，
// 下次 resume 会重放 → at-least-once，命令本身必须幂等）。
func (c *Chat) clearDurable(cmd command) {
	if c.cmdStore == nil {
		return
	}
	dc, ok := cmd.(durableCommand)
	if !ok {
		return
	}
	id := dc.durableCommandID()
	if id == "" {
		return
	}
	// 批量能力存在时只入队：loop 不做存储 I/O。删除失败/进程崩溃导致行残留
	// → 下次 resume 重放（at-least-once，命令幂等）。
	if c.cmdBatch != nil {
		c.clearQ.push(id)
		return
	}
	// 回退：Store 未实现批量能力时逐条删除（旧行为）。
	if err := c.cmdStore.RemoveCommand(c.opCtx(), c.scope, c.id, id); err != nil {
		c.a.logger.Warn("agent: durable mailbox remove failed",
			"chat", c.id, "command", id, "err", err)
	}
}

// clearCommandLog 清空该 chat 的全部命令日志（Delete 路径）。
func (c *Chat) clearCommandLog() {
	if c.cmdStore == nil {
		return
	}
	ctx := c.opCtx()
	if c.cmdBatch != nil {
		if err := c.cmdBatch.ClearCommands(ctx, c.scope, c.id); err != nil {
			c.a.logger.Warn("agent: durable mailbox clear failed", "chat", c.id, "err", err)
		}
		return
	}
	// 回退：先读全量再逐条删（旧行为；Store 未实现批量能力时才会走到）。
	recs, err := c.cmdStore.LoadCommands(ctx, c.scope, c.id)
	if err != nil {
		c.a.logger.Warn("agent: durable mailbox load failed", "chat", c.id, "err", err)
		return
	}
	for _, rec := range recs {
		if err := c.cmdStore.RemoveCommand(ctx, c.scope, c.id, rec.ID); err != nil {
			c.a.logger.Warn("agent: durable mailbox clear failed",
				"chat", c.id, "command", rec.ID, "err", err)
		}
	}
}

// replayCommands 在 loop 启动前把命令日志按 append 顺序放入 mailbox。
// 直接入队（不再 AppendCommand），随后与普通命令走同一 handle 路径；无法
// 解码的行记日志并删除（不可重放），不阻塞启动。
func (c *Chat) replayCommands() {
	if c.cmdStore == nil {
		return
	}
	ctx := c.opCtx()
	recs, err := c.cmdStore.LoadCommands(ctx, c.scope, c.id)
	if err != nil {
		c.a.logger.Warn("agent: durable mailbox load failed", "chat", c.id, "err", err)
		return
	}
	for _, rec := range recs {
		cmd, derr := decodeCommand(rec.Kind, rec.Payload)
		if derr != nil {
			c.a.logger.Warn("agent: durable mailbox replay skipped",
				"chat", c.id, "command", rec.ID, "kind", rec.Kind, "err", derr)
			if rmErr := c.cmdStore.RemoveCommand(ctx, c.scope, c.id, rec.ID); rmErr != nil {
				c.a.logger.Warn("agent: durable mailbox replay cleanup failed",
					"chat", c.id, "command", rec.ID, "err", rmErr)
			}
			continue
		}
		if dc, ok := cmd.(durableCommand); ok {
			dc.setCommandID(rec.ID)
			dc.setDurableID(rec.ID)
		}
		if err := c.mb.enqueue(cmd); err != nil {
			// 邮箱已满：保留该行及后续行，下次 resume 继续重放。
			c.a.logger.Warn("agent: durable mailbox replay enqueue failed",
				"chat", c.id, "command", rec.ID, "err", err)
			break
		}
	}
}

func (c *Chat) accept(cmd command) {
	c.emit(EventCommandAccepted, "", map[string]any{"command_id": cmd.commandID()})
}

func (c *Chat) reject(cmd command, code, reason string) {
	c.emit(EventCommandRejected, "", CommandRejected{CommandID: cmd.commandID(), Code: code, Reason: reason})
}

func (c *Chat) appendMessage(m Message) { c.messages = append(c.messages, m) }

// appendSystemMessage 把成员变更等运行时通知写入会话历史（RoleSystem）：
// 发布 message_committed 并刷新快照；该消息会作为下一轮 Runner 的上下文发送。
func (c *Chat) appendSystemMessage(text string) {
	if text == "" {
		return
	}
	m := Message{
		ID:        fmt.Sprintf("sys_%d", c.a.seq.Add(1)),
		Role:      RoleSystem,
		Text:      text,
		CreatedAt: c.a.cfg.Now(),
	}
	c.appendMessage(m)
	c.emit(EventMessage, "", m)
}

// transcriptPolicyLabel 是成员加入通知里的历史交接策略文案。
func transcriptPolicyLabel(p TranscriptPolicy) string {
	switch p {
	case TranscriptFull:
		return "完整"
	case TranscriptSummary:
		return "摘要"
	default: // TranscriptFromNow / 零值
		return "从当前开始"
	}
}

// setMemberStatus 更新成员状态并发布 participant_updated；成员已不存在
// （例如轮内被移除）时返回 false 且不复活。
func (c *Chat) setMemberStatus(turnID, id string, status MemberStatus) bool {
	if id == "" {
		return false
	}
	for i := range c.members {
		if c.members[i].ID != id {
			continue
		}
		from := c.members[i].Status
		c.members[i].Status = status
		if from != status {
			c.emitState("member", id, string(from), string(status), "member_status", 0)
		}
		c.emit(EventParticipantUpdated, turnID, map[string]any{"member": c.members[i]})
		return true
	}
	return false
}

// reassignTasks 在成员离开后处理其名下的未完成任务（running / pending），
// 按被移除成员的 ReassignPolicy 分支（G18）：
//   - transfer（默认）：仍有成员则交给第一位剩余成员并发布 task_reassigned +
//     task_updated；无成员则取消（error=member_removed）；
//   - detach：任务转 TaskDetached（CallID/TurnID 保留、Error 清空），只发
//     task_updated（+ state_changed），不发 task_reassigned；
//   - cancel：TaskCancelled + error=member_removed，发 task_updated。
//
// 成员全部离开时无论策略如何都按 cancel 收口（否则 detached 任务无人可回收）。
// 终态任务不受影响。
func (c *Chat) reassignTasks(removedID string, policy ReassignPolicy) {
	if removedID == "" {
		return
	}
	ids := make([]string, 0, len(c.tasks))
	for id := range c.tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		st := c.tasks[id]
		if st.Participant != removedID {
			continue
		}
		if st.Status != TaskRunning && st.Status != TaskPending {
			continue
		}
		switch {
		case policy == ReassignDetach && len(c.members) > 0:
			taskFrom := st.Status
			st.Status = TaskDetached
			st.Error = ""
			st.UpdatedAt = c.a.cfg.Now()
			c.putTask(st)
			c.emitState("task", id, string(taskFrom), string(TaskDetached), "member_removed", 0)
			c.emit(EventTaskUpdated, st.TurnID, st)
		case policy == ReassignCancel || len(c.members) == 0:
			taskFrom := st.Status
			st.Status = TaskCancelled
			st.Error = "member_removed"
			st.UpdatedAt = c.a.cfg.Now()
			c.putTask(st)
			c.emitState("task", id, string(taskFrom), string(TaskCancelled), "member_removed", 0)
			c.emit(EventTaskUpdated, st.TurnID, st)
		default: // transfer（含未知策略回落）且仍有成员
			to := c.members[0].ID
			st.Participant = to
			st.UpdatedAt = c.a.cfg.Now()
			c.putTask(st)
			// 状态不变（仅归属转移）：显式事件是 task_reassigned，不再补 state_changed。
			c.emit(EventTaskReassigned, st.TurnID, TaskReassigned{TaskID: st.ID, From: removedID, To: to})
			c.emit(EventTaskUpdated, st.TurnID, st)
		}
	}
}

func (c *Chat) findTurn(id string) int {
	for i := range c.turns {
		if c.turns[i].TurnID == id {
			return i
		}
	}
	return -1
}

// hasMessageID 判断会话历史里是否已有该 ID 的消息（用于 durable 重放去重：
// 命令已消费但 splice 行未删时，重复的 send 不得再次开轮）。
func (c *Chat) hasMessageID(id string) bool {
	if id == "" {
		return false
	}
	for i := len(c.messages) - 1; i >= 0; i-- {
		if c.messages[i].ID == id {
			return true
		}
	}
	return false
}

func (c *Chat) lastUserMessage() (Message, bool) {
	for i := len(c.messages) - 1; i >= 0; i-- {
		if c.messages[i].Role == RoleUser {
			return c.messages[i], true
		}
	}
	return Message{}, false
}

func (c *Chat) memberExists(t Target) bool {
	for _, m := range c.members {
		if m.Agent == t.Agent && m.Role == t.Role {
			return true
		}
	}
	return false
}

func (c *Chat) indexOfMember(id string) int {
	for i := range c.members {
		if c.members[i].ID == id || string(c.members[i].Agent) == id {
			return i
		}
	}
	return -1
}

func (c *Chat) resolveActor(m Message) (Actor, string) {
	a := c.a.cfg.DefaultActor
	ti := 0
	participant := ""
	if len(c.targets) > 0 {
		// 定向发言：mention 命中目标（agent/role）优先；否则首目标。
		// 群聊的轮转/发言顺序由宿主 groupdecide 决定，内核不再持有 GroupPolicy。
		if len(c.targets) > 1 {
			for i, t := range c.targets {
				matched := false
				for _, mention := range m.Mentions {
					if (t.Agent != "" && string(t.Agent) == mention) ||
						(t.Role != "" && string(t.Role) == mention) {
						matched = true
						break
					}
				}
				if matched {
					ti = i
					break
				}
			}
		}
		if ti < len(c.members) {
			participant = c.members[ti].ID
		}
		t := c.targets[ti]
		if t.Agent != "" {
			a.Agent = t.Agent
		}
		if t.Role != "" {
			a.Role = t.Role
		}
		if t.LLM != (LLMRef{}) {
			a.LLM = t.LLM
		}
		if t.Thinking != (ThinkingConfig{}) {
			a.Thinking = t.Thinking
		}
		if len(t.Tools.Allow)+len(t.Tools.Deny) > 0 {
			// 目标/agent 的工具配置是收窄项：与当前（进程默认）允许集求交，不能扩权。
			a.Tools = intersectTools(a.Tools, t.Tools)
		}
	}
	req := m.Request
	if req.Agent.Mode == OptPinned {
		a.Agent = req.Agent.Value
	}
	if req.LLM.Mode == OptPinned {
		a.LLM = req.LLM.Value
	}
	if req.LLM.Mode == OptAuto {
		a.ModelPolicy = "auto"
	}
	if req.Thinking.Mode == OptPinned {
		a.Thinking = req.Thinking.Value
	}
	if req.Role.Mode == OptPinned {
		a.Role = req.Role.Value
	}
	if req.Tools.Mode == OptPinned {
		a.Tools = intersectTools(a.Tools, req.Tools.Value)
	}
	if participant == "" {
		participant = c.participantForActor(a)
	}
	return a, participant
}

func (c *Chat) participantForActor(a Actor) string {
	if len(c.members) == 0 {
		return ""
	}
	for _, m := range c.members {
		if a.Agent != "" && m.Agent == a.Agent && (a.Role == "" || m.Role == a.Role) {
			return m.ID
		}
	}
	return c.members[0].ID
}

// contextForParticipant 返回发言成员视角的上下文副本（G18 / §5.9）：
//   - 空发言者 / 单聊 / 找不到成员 → 全量历史（旧单聊行为不变）；
//   - TranscriptFull 或零值 → 全量历史；
//   - TranscriptFromNow → 从 JoinedMessage 起（含加入通知等加入后消息）；
//   - TranscriptSummary → 一条宿主提供的“历史摘要：”系统消息 + 从
//     JoinedMessage 起的新消息，加入前的完整历史不再塞给模型。
//
// 返回值永远是副本，不修改 c.messages。JoinedMessage 在 fork 截断后可能
// 超出当前历史长度，统一 clamp 到 len(messages)。
func (c *Chat) contextForParticipant(participantID string) []Message {
	all := func() []Message { return append([]Message(nil), c.messages...) }
	if participantID == "" || c.mode != ChatModeGroup {
		return all()
	}
	var p *ParticipantState
	for i := range c.members {
		if c.members[i].ID == participantID {
			p = &c.members[i]
			break
		}
	}
	if p == nil {
		return all()
	}
	switch p.Transcript {
	case TranscriptFromNow, TranscriptSummary:
	default: // TranscriptFull / 未知 / 零值
		return all()
	}
	start := p.JoinedMessage
	if start < 0 {
		start = 0
	}
	if start > len(c.messages) {
		start = len(c.messages)
	}
	tail := append([]Message(nil), c.messages[start:]...)
	if p.Transcript == TranscriptFromNow {
		return tail
	}
	summary := p.TranscriptSummary
	if summary == "" {
		summary = "（无）"
	}
	out := make([]Message, 0, len(tail)+1)
	out = append(out, Message{Role: RoleSystem, Text: "历史摘要：" + summary})
	return append(out, tail...)
}

// intersectTools 把覆盖选择 want 收窄到 base 之上（G7 / §5.10 / §11.4 权限只收窄）。
//
// 语义：
//   - want 的 Allow/Deny 都为空 → 继承 base（空 selector 不表示“全量覆盖”）；
//   - Allow：base.Allow 空 = 全量，取 want.Allow；否则取 want.Allow ∩ base.Allow；
//     若 want 不限制 Allow（只给 Deny）则继承 base.Allow；
//   - Deny：base.Deny ∪ want.Deny（deny 优先，调用方按“deny 命中即不可用”判定）；
//   - 交集为空：空的 Allow 会被解释为“全量”，反而扩权。这里保留 base.Allow
//     （维持允许集边界）并把 base.Allow 并入 Deny，用 deny 优先表达“范围内全禁”。
//     base.Allow 为空（全量）时 want.Allow 与全量必有交集，不会进入该分支。
func intersectTools(base, want ToolSelector) ToolSelector {
	if len(want.Allow) == 0 && len(want.Deny) == 0 {
		return ToolSelector{
			Allow: append([]string(nil), base.Allow...),
			Deny:  append([]string(nil), base.Deny...),
		}
	}

	out := ToolSelector{Deny: unionNames(base.Deny, want.Deny)}
	switch {
	case len(base.Allow) == 0:
		out.Allow = append([]string(nil), want.Allow...)
	case len(want.Allow) == 0:
		out.Allow = append([]string(nil), base.Allow...)
	default:
		allowed := make(map[string]bool, len(base.Allow))
		for _, n := range base.Allow {
			allowed[n] = true
		}
		for _, n := range want.Allow {
			if allowed[n] {
				out.Allow = append(out.Allow, n)
			}
		}
		if len(out.Allow) == 0 {
			// 交集为空：保留 base 的允许边界，并用 deny 把它整体禁用。
			out.Allow = append(out.Allow, base.Allow...)
			out.Deny = unionNames(out.Deny, base.Allow)
		}
	}
	return out
}

// unionNames 返回 a ∪ b（按 a 的顺序去重，b 中未出现过的追加）。
func unionNames(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, n := range list {
			if seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func mergeActor(base, over Actor) Actor {
	out := base
	if over.Agent != "" {
		out.Agent = over.Agent
	}
	if over.LLM != (LLMRef{}) {
		out.LLM = over.LLM
	}
	if over.Thinking != (ThinkingConfig{}) {
		out.Thinking = over.Thinking
	}
	if over.Role != "" {
		out.Role = over.Role
	}
	if len(over.Tools.Allow)+len(over.Tools.Deny) > 0 {
		// 只收窄：覆盖项不能扩大 base 的工具集（G7）。
		out.Tools = intersectTools(out.Tools, over.Tools)
	}
	if over.ModelPolicy != "" {
		out.ModelPolicy = over.ModelPolicy
	}
	return out
}

func (c *Chat) stopLoop() {
	c.closedFlag.Store(true)
	if c.cancel != nil {
		c.cancel()
	}
	c.mb.close()
}

// ── 命令载荷 ─────────────────────────────────────────────────────────

type sendCmd struct {
	commandBase
	msg Message
}

type kickCmd struct{ commandBase }

type stopCmd struct {
	commandBase
	mode StopMode
}

type retryCmd struct {
	commandBase
	turnID string
	actor  Actor
}

type resumeTurnCmd struct {
	commandBase
	turnID string
}

type inboxCmd struct {
	commandBase
	itemID string
	ids    []string
	text   string
}

type toolCmd struct {
	commandBase
	turnID string
	callID string
	mode   CancelMode
}

type taskCmd struct {
	commandBase
	taskID string
}

type askCmd struct {
	commandBase
	askID      string
	callID     string
	question   string
	text       string
	expires    time.Time
	autoAnswer string
}

type memberCmd struct {
	commandBase
	target     Target
	memberID   string
	patch      ParticipantPatch
	memberOpts memberOptions
}

type lifecycleCmd struct {
	commandBase
}

// artifactCmd 是 PutArtifact 的 mailbox 命令；meta 在入队前已深拷贝。
type artifactCmd struct {
	commandBase
	name   string
	uri    string
	size   int64
	sha256 string
	meta   map[string]string
}

type turnDoneCmd struct {
	commandBase
	turnID string
	result TurnResult
	err    error
}

type turnUpdateCmd struct {
	commandBase
	turnID string
	update TurnUpdate
}

type toolResultCmd struct {
	commandBase
	turnID  string
	callID  string
	content string
	isError bool
}

// taskPollCmd 由 poll timer 投递：只携带任务 id 与 generation，不含状态读取。
type taskPollCmd struct {
	commandBase
	taskID string
	gen    uint64
}

// taskPollDoneCmd 由查询 goroutine 回投：结果只在 loop 内合并。
type taskPollDoneCmd struct {
	commandBase
	taskID string
	gen    uint64
	result TaskPollResult
	err    error
}
