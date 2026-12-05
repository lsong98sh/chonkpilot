// Package agent 是 chonkpilot-agent 的公开运行时门面。
//
// 分层（见 docs/agent-runtime-optimization.md）：
//
//	公开：Agent → Chat（+ 只读 State/Snapshot/Subscribe）
//	内部：Chat → Mailbox → Turn/Step/Tool 状态机 + Event Emitter + Store
//
// 本文件只放共享契约：枚举、值对象、选项、端口。行为在 agent.go / chat.go /
// state.go / store.go / mailbox.go / event.go。
package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"
)

// ── 存储 / 模式 ──────────────────────────────────────────────────────

// StorageMode 决定 Chat 的持久化后端。
type StorageMode string

const (
	// StorageExternal 使用宿主注入的 Config.Store（DB/文件/远端均可，内核不关心实现）。
	StorageExternal StorageMode = "external"
	// StorageMemory 使用内置 MemoryStore，完全不写库。
	StorageMemory StorageMode = "memory"
)

// ChatMode 是成员集合的派生视图；ChatOptions.Mode 只作为创建时的初始意图。
type ChatMode string

const (
	ChatModeSingle ChatMode = "single"
	ChatModeGroup  ChatMode = "group"
)

// Scope 是 Store 的隔离维度（tenant/project/user）。
type Scope struct {
	Tenant  string
	Project string
	User    string
}

// ── 状态枚举 ─────────────────────────────────────────────────────────

type ChatStatus string

const (
	ChatCreated   ChatStatus = "created"
	ChatRestoring ChatStatus = "restoring"
	ChatIdle      ChatStatus = "idle"
	ChatBusy      ChatStatus = "busy"
	ChatArchived  ChatStatus = "archived"
	ChatDeleting  ChatStatus = "deleting"
	ChatDeleted   ChatStatus = "deleted"
	ChatEmpty     ChatStatus = "empty" // 群聊无成员
)

type TurnStatus string

const (
	TurnPending          TurnStatus = "pending"
	TurnRunning          TurnStatus = "running"
	TurnAwaitingTool     TurnStatus = "awaiting_tool"
	TurnAwaitingTask     TurnStatus = "awaiting_task"
	TurnAwaitingUser     TurnStatus = "awaiting_user"
	TurnAwaitingContinue TurnStatus = "awaiting_continue"
	TurnRetrying         TurnStatus = "retrying"
	TurnComplete         TurnStatus = "complete"
	TurnIncomplete       TurnStatus = "incomplete"
	TurnError            TurnStatus = "error"
	TurnInterrupted      TurnStatus = "interrupted"
	TurnSuperseded       TurnStatus = "superseded"
)

type StepStatus string

const (
	StepPending   StepStatus = "pending"
	StepRunning   StepStatus = "running"
	StepStreaming StepStatus = "streaming"
	StepToolBatch StepStatus = "tool_batch"
	StepRetrying  StepStatus = "retrying"
	StepComplete  StepStatus = "complete"
	StepFailed    StepStatus = "failed"
	StepCancelled StepStatus = "cancelled"
)

type ToolPhase string

const (
	ToolPending    ToolPhase = "pending"
	ToolDispatched ToolPhase = "dispatched"
	ToolRunning    ToolPhase = "running"
	ToolWaiting    ToolPhase = "waiting"
	ToolDetached   ToolPhase = "detached"
	ToolSettled    ToolPhase = "settled"
)

type ToolOutcome string

const (
	ToolDone        ToolOutcome = "done"
	ToolError       ToolOutcome = "error"
	ToolCancelled   ToolOutcome = "cancelled"
	ToolInterrupted ToolOutcome = "interrupted"
	// ToolDenied 是策略拒绝（G7）：调用未派发到工具实现，回执固定为
	// {"ok":false,"error":"tool_denied"}。它在 settled 终态上与其它 Outcome 并列。
	ToolDenied ToolOutcome = "denied"
)

type WaitKind string

const (
	WaitResult   WaitKind = "result"
	WaitTask     WaitKind = "task"
	WaitExternal WaitKind = "external"
)

type CancelMode string

const (
	CancelCooperativeMode CancelMode = "cooperative"
	CancelAbortMode       CancelMode = "abort"
	CancelNoneMode        CancelMode = "none"
)

type TaskStatus string

const (
	TaskPending   TaskStatus = "pending"
	TaskRunning   TaskStatus = "running"
	TaskDone      TaskStatus = "done"
	TaskError     TaskStatus = "error"
	TaskCancelled TaskStatus = "cancelled"
	TaskDetached  TaskStatus = "detached"
)

type AskStatus string

const (
	AskPending   AskStatus = "pending"
	AskAnswered  AskStatus = "answered"
	AskExpired   AskStatus = "expired"
	AskCancelled AskStatus = "cancelled"
)

type MemberStatus string

const (
	MemberInvited MemberStatus = "invited"
	MemberActive  MemberStatus = "active"
	MemberBusy    MemberStatus = "busy"
	MemberLeaving MemberStatus = "leaving"
	MemberRemoved MemberStatus = "removed"
)

type InboxStatus string

const (
	InboxQueued    InboxStatus = "queued"
	InboxBlocked   InboxStatus = "blocked" // 等待安全点插入
	InboxClaimed   InboxStatus = "claimed"
	InboxInserted  InboxStatus = "inserted"
	InboxConsumed  InboxStatus = "consumed"
	InboxDiscarded InboxStatus = "discarded"
)

type RetryPhase string

const (
	RetryScheduled RetryPhase = "scheduled"
	RetryRunning   RetryPhase = "running"
	RetryExhausted RetryPhase = "exhausted"
	RetrySucceeded RetryPhase = "succeeded"
)

// Interruptibility 是 Turn 的派生能力，不单独持久化。
type Interruptibility int

const (
	AllInterruptible Interruptibility = iota // 所有阻塞等待都可安全抢占（detached 不计）
	Partial                                  // 可抢占与不可抢占并存
	NotInterruptible                         // 全部阻塞项都不可抢占
)

// ── 值对象 ───────────────────────────────────────────────────────────

type AgentRef string
type RoleRef string

// LLMRef 是一次执行使用的模型；Provider 空 = 由 ModelPolicy 解析。
type LLMRef struct {
	Provider string
	Model    string
}

type ThinkingConfig struct {
	Effort string
	Budget int
}

type ToolSelector struct {
	Allow []string
	Deny  []string
}

// Actor 是一轮的不可变执行身份快照。
type Actor struct {
	Agent       AgentRef
	LLM         LLMRef
	Thinking    ThinkingConfig
	Role        RoleRef
	Tools       ToolSelector
	ModelPolicy string // "" / "auto"
}

// OptMode 是 ExecutionRequest 的三态。
type OptMode string

const (
	OptInherit OptMode = "inherit"
	OptAuto    OptMode = "auto"
	OptPinned  OptMode = "pinned"
)

type Opt[T any] struct {
	Mode  OptMode
	Value T
}

// ExecutionRequest 是 Inbox 条目携带的“发送时选择”。
type ExecutionRequest struct {
	Agent    Opt[AgentRef]
	LLM      Opt[LLMRef]
	Thinking Opt[ThinkingConfig]
	Role     Opt[RoleRef]
	Tools    Opt[ToolSelector]
}

// Delivery 决定 Send 的投递方式。
type Delivery string

const (
	DeliveryAuto       Delivery = "auto"
	DeliveryInsertOnly Delivery = "insert_only"
	DeliveryQueueOnly  Delivery = "queue_only"
)

// InsertMode 是插话到达工具等待点时，父流程对当前工具子流程的处理策略。
// 空 = 跟随 Runner/宿主默认（flow runner 默认 safe_point）。
type InsertMode string

const (
	// InsertSafePoint 是最常用策略：等工具自然结束的安全点再插入。
	InsertSafePoint InsertMode = "safe_point"
	// InsertDetach 强制工具转异步，父流程立即插入并继续。
	InsertDetach InsertMode = "detach"
	// InsertInterrupt 发工具内部终止协议，等工具正常返回后插入。
	InsertInterrupt InsertMode = "interrupt"
	// InsertCancel 发取消协议并立即按 cancelled 收口，然后插入。
	InsertCancel InsertMode = "cancel"
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type ToolCall struct {
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Message 是发送给 Runner / 写入 Store 的消息。
type Message struct {
	ID         string           `json:"id,omitempty"`
	Role       Role             `json:"role"`
	Text       string           `json:"text,omitempty"`
	Name       string           `json:"name,omitempty"`
	ToolCalls  []ToolCall       `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Kind       string           `json:"kind,omitempty"`
	Reasoning  string           `json:"reasoning,omitempty"`
	Meta       map[string]any   `json:"_meta,omitempty"`
	Delivery   Delivery         `json:"-"`
	Strict     bool             `json:"-"`
	InsertMode InsertMode       `json:"-"`
	Request    ExecutionRequest `json:"-"`
	Mentions   []string         `json:"mentions,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
}

// Text 构造一条用户消息。选项只影响投递与执行请求，不改变正文。
func Text(text string, opts ...SendOption) Message {
	m := Message{Role: RoleUser, Text: text, Delivery: DeliveryAuto, CreatedAt: time.Now()}
	for _, opt := range opts {
		if opt != nil {
			opt(&m)
		}
	}
	return m
}

type SendOption func(*Message)

// Insert 使用 InsertOnly：可抢占则立即插入，否则进入安全点插入。
func Insert() SendOption { return func(m *Message) { m.Delivery = DeliveryInsertOnly } }

// StrictInsert 要求立即插入；当前 Turn 不可抢占时同步拒绝。
func StrictInsert() SendOption {
	return func(m *Message) {
		m.Delivery = DeliveryInsertOnly
		m.Strict = true
	}
}

// QueueOnly 明确排队到下一轮。
func QueueOnly() SendOption { return func(m *Message) { m.Delivery = DeliveryQueueOnly } }

// WithInsertMode 指定本条插话在工具等待点的处理策略（需配合 Insert()）。
// 空值表示跟随 Runner/宿主默认。
func WithInsertMode(mode InsertMode) SendOption {
	return func(m *Message) { m.InsertMode = mode }
}

func WithLLM(model string) SendOption {
	return func(m *Message) {
		m.Request.LLM = Opt[LLMRef]{Mode: OptPinned, Value: LLMRef{Model: model}}
	}
}

func WithLLMRef(ref LLMRef) SendOption {
	return func(m *Message) { m.Request.LLM = Opt[LLMRef]{Mode: OptPinned, Value: ref} }
}

func WithAgent(agent AgentRef) SendOption {
	return func(m *Message) { m.Request.Agent = Opt[AgentRef]{Mode: OptPinned, Value: agent} }
}

func WithRole(role RoleRef) SendOption {
	return func(m *Message) { m.Request.Role = Opt[RoleRef]{Mode: OptPinned, Value: role} }
}

func WithThinking(cfg ThinkingConfig) SendOption {
	return func(m *Message) { m.Request.Thinking = Opt[ThinkingConfig]{Mode: OptPinned, Value: cfg} }
}

func WithTools(sel ToolSelector) SendOption {
	return func(m *Message) { m.Request.Tools = Opt[ToolSelector]{Mode: OptPinned, Value: sel} }
}

// Target 是 CreateChat / AddParticipant 的参与者描述。
type Target struct {
	Agent    AgentRef
	Role     RoleRef
	LLM      LLMRef
	Thinking ThinkingConfig
	Tools    ToolSelector
}

type ChatOptions struct {
	Scope   Scope
	Storage StorageMode // 零值 = External（需要 Config.Store）
	Mode    ChatMode
	// History 是创建 Chat 时注入的既有上下文（宿主把既有 DB 历史交给运行时继续）。
	// 只写消息、不开轮、不发 message_committed；随快照持久化，参与后续每轮上下文。
	// Resume（Store 已有快照）时忽略本字段（以快照为准）。
	History []Message
}

type StopMode string

const (
	StopGraceful  StopMode = "graceful"
	StopImmediate StopMode = "immediate"
	StopAfterTurn StopMode = "after_turn"
)

type StopOption func(*stopOptions)

type stopOptions struct {
	Mode StopMode
}

func WithMode(mode StopMode) StopOption {
	return func(o *stopOptions) { o.Mode = mode }
}

type RetryOption func(*retryOptions)

type retryOptions struct {
	Actor Actor
}

func WithActor(actor Actor) RetryOption {
	return func(o *retryOptions) { o.Actor = actor }
}

type TranscriptPolicy string

const (
	TranscriptFull    TranscriptPolicy = "full"
	TranscriptSummary TranscriptPolicy = "summary"
	TranscriptFromNow TranscriptPolicy = "from_now"
)

// ReassignPolicy 是成员离开时其名下未完成任务的处理方式（G18）。
// 零值等价于 ReassignTransfer（保持旧行为）。
type ReassignPolicy string

const (
	ReassignTransfer ReassignPolicy = "transfer" // 转交给剩余第一位成员；无成员则取消
	ReassignDetach   ReassignPolicy = "detach"   // 任务转为 detached，不转交、不取消
	ReassignCancel   ReassignPolicy = "cancel"   // 直接取消（error=member_removed）
)

type MemberOption func(*memberOptions)

// memberOptions 同时用于 AddParticipant / RemoveParticipant：
//   - Add 使用 Transcript / Summary / Reassign（加入时的上下文交接与后续移除策略）；
//   - Remove 使用 Reassign 覆盖该次移除的策略（优先级高于成员加入时记录的策略）。
type memberOptions struct {
	Transcript TranscriptPolicy `json:"transcript,omitempty"`
	Summary    string           `json:"summary,omitempty"`
	Reassign   ReassignPolicy   `json:"reassign,omitempty"`
}

func WithTranscript(p TranscriptPolicy) MemberOption {
	return func(o *memberOptions) { o.Transcript = p }
}

// WithTranscriptSummary 为 TranscriptSummary 提供宿主生成的摘要正文
// （运行时不自造 LLM 摘要）。
func WithTranscriptSummary(text string) MemberOption {
	return func(o *memberOptions) { o.Summary = text }
}

// WithReassignPolicy 配置成员移除时未完成任务的策略：Add 时记录为默认策略，
// Remove 时覆盖该次移除的策略。
func WithReassignPolicy(p ReassignPolicy) MemberOption {
	return func(o *memberOptions) { o.Reassign = p }
}

type ParticipantPatch struct {
	Agent *AgentRef
	Role  *RoleRef
	LLM   *LLMRef
	Tools *ToolSelector
	Name  *string
	// Transcript / TranscriptSummary 允许修改上下文交接策略与摘要；
	// 变更从下一次开轮起生效（Actor/请求头不回溯）。
	Transcript        *TranscriptPolicy `json:"transcript,omitempty"`
	TranscriptSummary *string           `json:"transcript_summary,omitempty"`
}

type CancelOption func(*cancelOptions)

type cancelOptions struct {
	Mode CancelMode
}

func CancelCooperative() CancelOption {
	return func(o *cancelOptions) { o.Mode = CancelCooperativeMode }
}

func CancelAbort() CancelOption {
	return func(o *cancelOptions) { o.Mode = CancelAbortMode }
}

type ForkPoint struct {
	TurnID       string
	MessageIndex int
}

type ResumeOption func(*resumeOptions)

type resumeOptions struct {
	Scope Scope
}

func WithScope(s Scope) ResumeOption {
	return func(o *resumeOptions) { o.Scope = s }
}

type AskOption func(*askOptions)

// askOptions 是 OpenAsk 的可选项；零值保持旧行为（到期无自动答复，写失败回执）。
type askOptions struct {
	AutoAnswer string
}

// WithAskAutoAnswer 为 Ask 配置超时自动答复：到期未答时以该文本作为答案
// （作为后续用户消息投递，tool-result 只写历史占位文案）。
func WithAskAutoAnswer(text string) AskOption {
	return func(o *askOptions) { o.AutoAnswer = text }
}

type ForkOption func(*forkOptions)

type forkOptions struct {
	PendingInbox bool
	Scope        Scope
}

func WithPendingInbox() ForkOption {
	return func(o *forkOptions) { o.PendingInbox = true }
}

func WithForkScope(s Scope) ForkOption {
	return func(o *forkOptions) { o.Scope = s }
}

// ── 产物选项（G10） ──────────────────────────────────────────────────

type ArtifactOption func(*artifactOptions)

// artifactOptions 是 PutArtifact 的元数据；正文永远由 URI 指向，不在此处。
type artifactOptions struct {
	size   int64
	sha256 string
	meta   map[string]string
}

// WithArtifactSHA256 声明产物内容摘要（hex）。
func WithArtifactSHA256(v string) ArtifactOption {
	return func(o *artifactOptions) { o.sha256 = v }
}

// WithArtifactSize 声明产物字节数（<=0 视为未知）。
func WithArtifactSize(v int64) ArtifactOption {
	return func(o *artifactOptions) { o.size = v }
}

// WithArtifactMeta 附加产物元数据；内部按值深拷贝，调用方后续修改无效。
func WithArtifactMeta(m map[string]string) ArtifactOption {
	return func(o *artifactOptions) { o.meta = stCopyStringMap(m) }
}

// ── 工具元数据与策略 ─────────────────────────────────────────────────

type Risk string

const (
	RiskLow          Risk = "low"
	RiskMedium       Risk = "medium"
	RiskHigh         Risk = "high"
	RiskIrreversible Risk = "irreversible"
)

// ToolMeta 是工具自身声明的能力：`read_only` + `risk`（声明只用于收窄）。
// WaitInterruptible 是运行时事实（宿主/默认填充），不属于 .tool.md 声明面：
// 未声明工具默认 true，保持既有“等待期可插话”语义。
type ToolMeta struct {
	ReadOnly          bool
	WaitInterruptible bool
	Risk              Risk
}

// ── 状态投影（只读快照） ─────────────────────────────────────────────

type WaitSpec struct {
	Kind     WaitKind  `json:"kind,omitempty"`
	Ref      string    `json:"ref,omitempty"`
	Deadline time.Time `json:"deadline,omitempty"`
}

type ToolCallState struct {
	CallID string `json:"call_id"`
	// Name 是工具名（G7）：供 UI/审计/策略展示与关联；旧快照没有该字段 → 空。
	Name          string      `json:"name,omitempty"`
	Phase         ToolPhase   `json:"phase"`
	Wait          WaitSpec    `json:"wait,omitempty"`
	Interruptible bool        `json:"interruptible"`
	CancelMode    CancelMode  `json:"cancel_mode"`
	Outcome       ToolOutcome `json:"outcome,omitempty"`
	Reason        string      `json:"reason,omitempty"`
}

type StepState struct {
	Index  int        `json:"index"`
	Status StepStatus `json:"status"`
	Model  string     `json:"model,omitempty"`
	// Provider 是本步实际使用的 provider 名（来自本轮 Actor；空 = 未指定 / 系统默认）。
	Provider string `json:"provider,omitempty"`
	// Usage 是本步（非累计）的 token 用量；内核只透传，**不算钱**（计费归宿主策略）。
	Usage StepUsage `json:"usage,omitempty"`
}

// StepUsage 是单 step 的 token 用量快照。
//
// 内核只承载事实（provider/model/用量 + 上游原始明细），不做价格计算；宿主按自己的
// CostPolicy 决定是否计费、如何落库/广播（见 libs/agent/policies 的 UniformCost）。
type StepUsage struct {
	InputTokens  int            `json:"input_tokens,omitempty"`
	OutputTokens int            `json:"output_tokens,omitempty"`
	TotalTokens  int            `json:"total_tokens,omitempty"`
	Raw          map[string]any `json:"raw,omitempty"`
}

type RetryState struct {
	Attempt   int           `json:"attempt"`
	Max       int           `json:"max"`
	NextAt    time.Time     `json:"next_at,omitempty"`
	Wait      time.Duration `json:"wait,omitempty"` // 策略等待值（不含调度抖动），供宿主稳定上报 retry_wait_ms
	LastError string        `json:"last_error,omitempty"`
	Budget    time.Duration `json:"budget,omitempty"`
	Phase     RetryPhase    `json:"phase"`
}

// RequestEnvelope 是一次 turn 请求的不可变头部快照（G14 / B14）：
// 记录本轮实际使用的模型、agent/role/effort、工具集与上下文的规范化摘要，
// 供重放/fork 时不依赖外部状态纯函数重建请求语义。
//
// 它在 turn 创建时冻结，之后不再变化；TurnState.Request 随快照持久化。
// 旧快照没有该字段 → nil；不引入新的 schema 版本。
type RequestEnvelope struct {
	TurnID       string    `json:"turn_id"`
	Model        string    `json:"model,omitempty"`
	Agent        string    `json:"agent,omitempty"`
	Role         string    `json:"role,omitempty"`
	Effort       string    `json:"effort,omitempty"`
	Tools        []string  `json:"tools,omitempty"`
	MessageCount int       `json:"message_count"`
	ContextHash  string    `json:"context_hash,omitempty"`
	CapturedAt   time.Time `json:"captured_at,omitempty"`
}

type TurnState struct {
	TurnID           string           `json:"turn_id"`
	SessionID        string           `json:"session_id,omitempty"`
	Participant      string           `json:"participant,omitempty"`
	RetryOf          string           `json:"retry_of,omitempty"`
	Status           TurnStatus       `json:"status"`
	Step             int              `json:"step"`
	Steps            []StepState      `json:"steps,omitempty"`
	Wait             WaitSpec         `json:"wait,omitempty"`
	Inflight         []ToolCallState  `json:"inflight,omitempty"`
	Interruptibility Interruptibility `json:"-"`
	Retry            *RetryState      `json:"retry,omitempty"`
	// Request 是本轮请求头快照（G14）；旧快照/未冻结时为 nil。
	Request   *RequestEnvelope `json:"request,omitempty"`
	Actor     Actor            `json:"actor,omitempty"`
	Error     string           `json:"error,omitempty"`
	StartedAt time.Time        `json:"started_at,omitempty"`
	EndedAt   time.Time        `json:"ended_at,omitempty"`
}

type ParticipantState struct {
	ID       string       `json:"id"`
	Agent    AgentRef     `json:"agent"`
	Role     RoleRef      `json:"role"`
	Status   MemberStatus `json:"status"`
	JoinedAt time.Time    `json:"joined_at,omitempty"`
	LeftAt   time.Time    `json:"left_at,omitempty"`
	// JoinedMessage 是成员加入时的 len(messages)；TranscriptFromNow/Summary
	// 以它为上下文切片起点（旧快照为零值 = 从头，与 Full 等价）。
	JoinedMessage int              `json:"joined_message,omitempty"`
	Transcript    TranscriptPolicy `json:"transcript,omitempty"`
	// TranscriptSummary 是宿主提供的摘要正文（TranscriptSummary 模式下
	// 作为唯一的加入前上下文；运行时不自造摘要）。
	TranscriptSummary string `json:"transcript_summary,omitempty"`
	// Reassign 是该成员加入时记录的移除策略；空 = transfer（旧行为）。
	Reassign ReassignPolicy `json:"reassign,omitempty"`
}

type TaskState struct {
	ID          string     `json:"id"`
	CallID      string     `json:"call_id,omitempty"`
	Participant string     `json:"participant,omitempty"` // 任务归属成员；成员离开时随任务转移
	TurnID      string     `json:"turn_id,omitempty"`     // 上报该任务的 Turn
	Status      TaskStatus `json:"status"`
	Wait        WaitSpec   `json:"wait,omitempty"`
	Error       string     `json:"error,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at,omitempty"`
}

type ChatState struct {
	ChatID     string             `json:"chat_id"`
	Status     ChatStatus         `json:"status"`
	Mode       ChatMode           `json:"mode"`
	Round      int                `json:"round"`
	Inbox      int                `json:"inbox"`
	ActiveTurn string             `json:"active_turn,omitempty"`
	Turns      int                `json:"turns"`
	Tasks      int                `json:"tasks,omitempty"`
	Asks       int                `json:"asks,omitempty"`      // pending Ask 数量
	Artifacts  int                `json:"artifacts,omitempty"` // 产物条数（按 Name 去重）
	Members    []ParticipantState `json:"members,omitempty"`
	Revision   uint64             `json:"revision"`
	Idle       bool               `json:"idle"`
	// Degraded 表示持久化失败后会话已降级为只读（变更类命令被 CodeStoreFailure
	// 拒绝，需重启恢复）。仅降级时下发，前端据此提示并禁用输入。
	Degraded       bool   `json:"degraded,omitempty"`
	DegradedReason string `json:"degraded_reason,omitempty"`
}

// InboxItem 是 Chat 级用户可见队列条目。
type InboxItem struct {
	ID         string           `json:"id"`
	ChatID     string           `json:"chat_id,omitempty"`
	SessionID  string           `json:"session_id,omitempty"`
	Message    Message          `json:"message"`
	Delivery   Delivery         `json:"delivery"`
	Request    ExecutionRequest `json:"request"`
	Mentions   []string         `json:"mentions,omitempty"`
	Status     InboxStatus      `json:"status"`
	BlockedFor string           `json:"blocked_for,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
}

// AskState 是宿主/Runner 向用户发起的一次询问（等待回答 / 取消 / 过期）。
//
// AutoAnswer 是可选配置项（宿主/Runner 发起时给出）：到期未答时用它作为自动
// 答复，语义对齐旧 server handler_ask.go 的 expireAsk。它只在 Ask 存续期间
// 保留；Answer 只在 resolved 后写入（超时自动答复时 Answer = AutoAnswer）。
type AskState struct {
	ID         string    `json:"id"`
	TurnID     string    `json:"turn_id,omitempty"`
	CallID     string    `json:"call_id,omitempty"`
	Question   string    `json:"question"`
	Status     AskStatus `json:"status"`
	Answer     string    `json:"answer,omitempty"`
	AutoAnswer string    `json:"auto_answer,omitempty"`
	Expires    time.Time `json:"expires,omitempty"`
	CreatedAt  time.Time `json:"created_at,omitempty"`
}

// ArtifactState 是一个产物（附件）的当前版本投影（G10）。
//
// 同一 Name 每次 PutArtifact 版本 +1；历史版本不保留在快照里（只保留最新版本），
// URI 由宿主/工具自行生成，正文不进事件也不进消息。
type ArtifactState struct {
	Name      string            `json:"name"`
	Version   int               `json:"version"`
	URI       string            `json:"uri"`
	Size      int64             `json:"size,omitempty"`
	SHA256    string            `json:"sha256,omitempty"`
	Meta      map[string]string `json:"meta,omitempty"`
	UpdatedAt time.Time         `json:"updated_at,omitempty"`
}

// ArtifactDelta 是 artifact_delta 事件的载荷：只记元数据与 URI，不记正文。
// Op 目前只有 "put"；PrevURI 是同名的上一版本 URI（首次为空）。
type ArtifactDelta struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Op      string `json:"op"`
	URI     string `json:"uri"`
	PrevURI string `json:"prev_uri,omitempty"`
	Size    int64  `json:"size,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// SnapshotSchemaVersion 是当前快照 schema 版本。Store 写入 0 时归一为该版本
// （兼容旧快照/测试），高于该版本的快照被拒绝（ErrSchemaUnsupported）。
//
// v2：落库布局从"每命令一个全量 snapshot blob"升级为组件行（见
// persisted_state.go）。快照 wire 字段不变，因此迁移函数无字段改写；版本号
// 的作用是让旧二进制读新库时**显式拒绝**，而不是静默得到空历史。
const SnapshotSchemaVersion = 2

// PendingKind 是 pending write 的类别：未提交副作用 / 工具等待 / 任务等待 / 用户询问。
type PendingKind string

const (
	PendingToolWait PendingKind = "tool_wait"
	PendingTask     PendingKind = "task"
	PendingAsk      PendingKind = "ask"
)

// PendingWrite 是快照里的 pending 投影：正在飞的调用 / 任务 / 询问，与已提交状态
// 分开。它只是派生视图，权威状态始终是 Turns / Tasks / Asks（见 §5.8、附录 B）。
type PendingWrite struct {
	ID        string          `json:"id"`
	ChatID    string          `json:"chat_id,omitempty"`
	TurnID    string          `json:"turn_id,omitempty"`
	Step      int             `json:"step,omitempty"`
	Kind      PendingKind     `json:"kind"`
	Ref       string          `json:"ref"` // call_id / task_id / ask_id
	Payload   json.RawMessage `json:"payload,omitempty"`
	CreatedAt time.Time       `json:"created_at,omitempty"`
}

// Snapshot 是全部对象的只读投影；Revision = 最后 Seq。
type Snapshot struct {
	ChatID        string    `json:"chat_id"`
	SchemaVersion int       `json:"schema_version,omitempty"`
	Revision      uint64    `json:"revision"`
	Chat          ChatState `json:"chat"`
	// Targets 是与 Chat.Members 同序的参与者描述（Agent/Role/LLM/Thinking/Tools），
	// 决定群聊 @mention 与每轮 Actor 的路由。旧快照没有该字段（omitempty）→
	// restore 从 Members 重建最小 Target{Agent, Role}（降级但可用）；恢复后第一次
	// buildSnapshot 把重建结果写回完整 Targets。
	Targets  []Target        `json:"targets,omitempty"`
	Messages []Message       `json:"messages,omitempty"`
	Turns    []TurnState     `json:"turns,omitempty"`
	Tasks    []TaskState     `json:"tasks,omitempty"`
	Asks     []AskState      `json:"asks,omitempty"`
	Inflight []ToolCallState `json:"inflight,omitempty"`
	Inbox    []InboxItem     `json:"inbox,omitempty"`
	Pending  []PendingWrite  `json:"pending,omitempty"`
	// Artifacts 是产物名称 → 最新版本的投影（按 Name 排序，G10）。
	Artifacts []ArtifactState `json:"artifacts,omitempty"`
	Idle      bool            `json:"idle"`
}

// ── 事件 ─────────────────────────────────────────────────────────────

type EventType string

const (
	EventChatCreated  EventType = "chat_created"
	EventChatRestored EventType = "chat_restored"
	EventChatArchived EventType = "chat_archived"
	EventChatDeleted  EventType = "chat_deleted"
	EventChatForked   EventType = "chat_forked"
	EventChatBusy     EventType = "chat_busy"
	EventChatIdle     EventType = "chat_idle"

	EventTurnStarted     EventType = "turn_started"
	EventTurnCompleted   EventType = "turn_completed"
	EventTurnFailed      EventType = "turn_failed"
	EventTurnInterrupted EventType = "turn_interrupted"

	EventStepStarted   EventType = "step_started"
	EventStepCompleted EventType = "step_completed"

	EventLLMDelta     EventType = "llm_delta"
	EventLLMReasoning EventType = "llm_reasoning_delta"
	EventLLMRetry     EventType = "llm_retry"

	EventToolStarted     EventType = "tool_call_started"
	EventToolProgress    EventType = "tool_call_progress"
	EventToolWaiting     EventType = "tool_call_waiting"
	EventToolWoke        EventType = "tool_call_woke"
	EventToolEnded       EventType = "tool_call_ended"
	EventToolDenied      EventType = "tool_call_denied"
	EventToolInterrupted EventType = "tool_call_interrupted"

	EventAskCreated  EventType = "ask_created"
	EventAskResolved EventType = "ask_resolved"

	EventTaskUpdated   EventType = "task_updated"
	EventTaskTreeReset EventType = "task_tree_reset"

	EventInboxChanged   EventType = "inbox_changed"
	EventInboxBlocked   EventType = "inbox_blocked"
	EventInboxUnblocked EventType = "inbox_unblocked"
	EventMessage        EventType = "message_committed"

	// EventArtifactDelta 是产物版本变化（payload = ArtifactDelta，不塞正文）。
	EventArtifactDelta EventType = "artifact_delta"

	EventParticipantAdded   EventType = "participant_added"
	EventParticipantRemoved EventType = "participant_removed"
	EventParticipantUpdated EventType = "participant_updated"
	EventModeChanged        EventType = "mode_changed"
	EventHandoffCommitted   EventType = "handoff_committed"
	EventTaskReassigned     EventType = "task_reassigned"

	EventStateChanged    EventType = "state_changed"
	EventRetryScheduled  EventType = "retry_scheduled"
	EventRetryStarted    EventType = "retry_started"
	EventRetryExhausted  EventType = "retry_exhausted"
	EventRetrySucceeded  EventType = "retry_succeeded"
	EventCommandAccepted EventType = "command_accepted"
	EventCommandRejected EventType = "command_rejected"
	EventConfigAdjusted  EventType = "config_adjusted"
	EventActorChanged    EventType = "actor_changed"
	EventError           EventType = "error"
	EventLagged          EventType = "event_lagged"
)

// Event 是公开观察流；Seq 由 Agent 统一分配，每 Chat 单调。
type Event struct {
	Seq         uint64    `json:"seq"`
	Type        EventType `json:"type"`
	ChatID      string    `json:"chat_id"`
	TurnID      string    `json:"turn_id,omitempty"`
	Round       int       `json:"round,omitempty"`
	Participant string    `json:"participant,omitempty"`
	Step        int       `json:"step,omitempty"`
	Time        time.Time `json:"time"`
	Data        any       `json:"data,omitempty"`
}

// EventSink 只观察，不得改变执行。
type EventSink func(Event)

// StateChanged 是 state_changed 的标准载荷。
type StateChanged struct {
	Scope   string `json:"scope"`
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Reason  string `json:"reason,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
}

// Lagged 是 event_lagged 的标准载荷：慢订阅者发生丢弃。
//
// Seq 是触发标记的事件 Seq（消费者缺失的起点），Dropped 是自上次成功入队正常
// 事件以来的累计丢弃数。消费方收到后应以 Seq 调 SubscribeFrom 或取 Snapshot
// 重建视图；ring 已淘汰的缺口只能靠 Snapshot 补。
type Lagged struct {
	Seq     uint64 `json:"seq"`
	Dropped uint64 `json:"dropped"`
}

// TaskReassigned 是 task_reassigned 的标准载荷：成员离开后任务转交给新成员。
type TaskReassigned struct {
	TaskID string `json:"task_id"`
	From   string `json:"from"`
	To     string `json:"to"`
}

type ErrorPayload struct {
	Scope     string `json:"scope"`
	Code      string `json:"code"`
	Message   string `json:"message,omitempty"`
	Retryable bool   `json:"retryable"`
}

// RuntimeError 是 error 事件的标准载荷：Code 取错误码常量，Scope 标识错误归属
// （tool / turn / store…），TurnID/CallID 用于关联迟到或重复的调用。
type RuntimeError struct {
	Scope   string `json:"scope"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	TurnID  string `json:"turn_id,omitempty"`
	CallID  string `json:"call_id,omitempty"`
}

type CommandRejected struct {
	CommandID string `json:"command_id"`
	Code      string `json:"code"`
	Reason    string `json:"reason,omitempty"`
}

// 错误码（Receipt / command_rejected / error 共用）。
const (
	CodeQueueFull = "queue_full"
	CodeInvalid   = "invalid"
	CodeDeleted   = "deleted"
	// CodeArchived 表示 Chat 已归档：变更类对外命令在闭环后被 gate（G16 admission seam）。
	CodeArchived             = "chat_archived"
	CodeBusy                 = "busy"
	CodeNotInsertable        = "not_insertable"
	CodeToolNotDetachable    = "tool_not_detachable"
	CodeToolNotInterruptible = "tool_not_interruptible"
	CodeTargetGone           = "target_gone"
	CodeStaleActor           = "stale_actor"
	CodeStoreConflict        = "store_conflict"
	// CodeStoreFailure 表示 accepted 命令在写入命令日志时失败；命令未被接受，
	// 也不会进入 mailbox（durable mailbox 的入队前置条件，见 durable.go）。
	CodeStoreFailure      = "store_failure"
	CodeSessionClosed     = "session_closed"
	CodeIllegalTransition = "illegal_transition"
	CodeTaskLost          = "task_lost"
	// CodeLateResult 表示工具回执迟到/重复：turn 已收口、turn 不匹配，或同一
	// call_id 已在本轮投递/已 settle。回执被丢弃，只发 error{scope:"tool"}，
	// 不改任何状态（终态不可翻转，P5.3）。
	CodeLateResult = "late_result"
)

type Receipt struct {
	CommandID string `json:"command_id"`
	TurnID    string `json:"turn_id,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
	Accepted  bool   `json:"accepted"`
	Code      string `json:"code,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// ── Store 端口 ───────────────────────────────────────────────────────

type StoredEvent struct {
	Seq     uint64          `json:"seq"`
	Type    EventType       `json:"type"`
	TurnID  string          `json:"turn_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	At      time.Time       `json:"at"`
}

type TurnRow struct {
	TurnID   string     `json:"turn_id"`
	Session  string     `json:"session_id,omitempty"`
	Attempt  int        `json:"attempt,omitempty"`
	RetryOf  string     `json:"retry_of,omitempty"`
	Status   TurnStatus `json:"status"`
	Revision uint64     `json:"revision"`
}

type LoadedChat struct {
	ChatID        string
	SchemaVersion int // 快照 schema 版本；无快照时也是当前版本
	Scope         Scope
	Revision      uint64
	Status        ChatStatus
	Snapshot      *Snapshot
	Events        []StoredEvent
	Inbox         []InboxItem
}

// Store 是持久化端口：事件日志是 source of truth，快照是物化派生。
type Store interface {
	LoadChat(ctx context.Context, scope Scope, chatID string) (LoadedChat, error)
	Tx(ctx context.Context, scope Scope, chatID string, fn func(Tx) error) error
}

// Tx 是一次 loop 内同步事务。
type Tx interface {
	Revision() uint64
	AppendEvents(events ...StoredEvent) error
	SaveSnapshot(s Snapshot) error
	UpsertTurn(t TurnRow) error
	CommitInbox(ids []string, msgs []Message) error
	RemoveInbox(id string) error
}

// EventPruner 是可选能力：裁剪旧事件，保留快照锚点；revision/Seq 不回退。
//
// 语义（G2）：
//   - 删除 Seq <= uptoSeq 的事件；uptoSeq 超过当前 revision 时按 revision 截断
//     （等价于“裁剪到底”，返回删除条数，不报错）；
//   - 只动事件日志：revision、快照、inbox、turns、命令日志都不变；
//   - 快照是恢复锚点，prune 绝不删除它；prune 后新事件仍从 revision+1 开始，
//     resume/fork 只依赖快照，因此不受影响（事件日志可为空）。
//
// 与 CommandStore 一样，它刻意不并入 Store/Tx，避免破坏既有外部实现；调用方
// 通过 store.(EventPruner) 检测。实现须并发安全。
type EventPruner interface {
	PruneEvents(ctx context.Context, scope Scope, chatID string, uptoSeq uint64) (removed int, err error)
}

// CommandRecord 是 accepted 但尚未处理完的 mailbox 命令（durable mailbox 的
// splice 行，§5.1 / G13 / B13）。
//
// 语义：命令先落此行、成功处理后再删除；崩溃窗口可能留下已处理的行，
// 因此 resume 重放是 at-least-once，命令本身必须幂等。它不占事件日志 Seq，
// 与 revision/事件流完全独立。
type CommandRecord struct {
	ID        string          `json:"id"`
	ChatID    string          `json:"chat_id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// CommandStore 是可选能力：只有实现它的 Store 才启用 durable mailbox。
//
// 它刻意不并入 Store/Tx，避免破坏既有外部实现；Chat 通过
// store.(CommandStore) 检测，未实现时行为与旧运行时一致（内存 mailbox）。
// 实现须并发安全：Append 可能被多个 Send 并发调用，Remove 在 loop 中调用。
type CommandStore interface {
	AppendCommand(ctx context.Context, scope Scope, chatID string, rec CommandRecord) error
	LoadCommands(ctx context.Context, scope Scope, chatID string) ([]CommandRecord, error)
	RemoveCommand(ctx context.Context, scope Scope, chatID, id string) error
}

// CommandBatchStore 是 CommandStore 的可选批量扩展。
//
// 目的：loop 每处理一条命令都要删掉它的命令日志行；逐条 RemoveCommand 在
// bbolt 实现里是"一次全桶扫描 + 一次事务"，队列深时会退化成 O(n²)。批量
// 接口允许 loop 把删除交给独立的清除 goroutine，按批提交。
//
// 实现可选：未实现时 Chat 回退到逐条 RemoveCommand，语义不变（at-least-once，
// 删失败的行保留到下次 resume 重放）。两个方法都必须幂等。
type CommandBatchStore interface {
	CommandStore
	// RemoveCommands 批量删除给定 ID 的命令行；不存在的 ID 忽略。
	RemoveCommands(ctx context.Context, scope Scope, chatID string, ids []string) error
	// ClearCommands 清空该会话的全部命令日志（Delete 路径）。
	ClearCommands(ctx context.Context, scope Scope, chatID string) error
}

// ── Runner 端口 ──────────────────────────────────────────────────────

// TurnRequest 是一次 turn 执行的输入。Runner 拥有 LLM/工具循环；Agent 拥有邮箱与状态。
type TurnRequest struct {
	ChatID    string
	SessionID string
	TurnID    string
	Messages  []Message
	Actor     Actor
	Tools     []string
	Insert    bool
	Input     <-chan TurnInput // 插话/停止等轮内输入；Runner 非阻塞消费
	OnUpdate  func(TurnUpdate) // Runner 同步上报 step/tool 状态；Chat 入队后再返回
	// Policies 是 Agent 级策略快照（RunnerFactory 据此装配执行器；零值 = 历史默认）。
	Policies Policies
	// OnDelta 可选：Runner 上报流式增量（token/思维链）。它是**瞬态观察通道**
	// （不占 Event.Seq、不写 Store），可从任意 goroutine 调用；Chat 侧非阻塞扇出，
	// 慢订阅者只丢增量。权威文本仍以轮末 assistant Message 为准。
	OnDelta func(MessageDelta)
}

type TurnUpdateKind string

const (
	TurnUpdateStep  TurnUpdateKind = "step"
	TurnUpdateTool  TurnUpdateKind = "tool"
	TurnUpdateTask  TurnUpdateKind = "task"
	TurnUpdateInbox TurnUpdateKind = "inbox"
	// TurnUpdateAsk 是 Runner 在工具调用内发起用户询问（等待回答）。
	TurnUpdateAsk TurnUpdateKind = "ask"
	// TurnUpdateMessage 是 Runner 已产生并写入本轮消息流的即时消息（assistant/tool/插话/
	// 续写提示）。Chat 收到即提交并发布 message_committed，与旧引擎逐帧可见语义对齐；
	// 轮末 TurnResult 中同 ID 消息按 ID 去重，不重复提交。
	TurnUpdateMessage TurnUpdateKind = "message"
)

// TurnUpdate 是 Runner 对内部状态的显式上报。OnUpdate 必须同步返回，
// 保证 update 先于 turn 完成消息进入 mailbox。
type TurnUpdate struct {
	Kind        TurnUpdateKind
	Step        StepState
	Tool        ToolCallState
	Wait        WaitSpec
	Status      TurnStatus
	InboxID     string
	InboxStatus InboxStatus
	TaskID      string
	TaskCallID  string
	TaskStatus  TaskStatus
	TaskError   string
	AskID       string
	AskCallID   string
	AskQuestion string
	AskExpires  time.Time
	// AskAutoAnswer 是 Runner 给出的超时自动答复（可选）；空 = 到期写失败回执。
	AskAutoAnswer string
	Reason        string
	// Message 随 TurnUpdateMessage 上报（ID 必填；轮末结果按同 ID 去重）。
	Message *Message
	// Retry 是本轮 LLM 重试的显式状态（G19）。非 nil 时 handler 按 Phase
	// 推进 Turn/Retry 状态并发 retry_* / state_changed；权威状态仍是 TurnState.Retry。
	Retry *RetryState
}

type TurnInputKind string

const (
	TurnInputMessage    TurnInputKind = "message"
	TurnInputStop       TurnInputKind = "stop"
	TurnInputToolResult TurnInputKind = "tool_result"
)

// ToolResult 是异步工具回执（宿主完成后投递；Chat 只负责转交给当前 Turn）。
type ToolResult struct {
	CallID  string         `json:"tool_call_id"`
	Content string         `json:"content"`
	IsError bool           `json:"is_error,omitempty"`
	Meta    map[string]any `json:"_meta,omitempty"`
}

type TurnInput struct {
	Kind    TurnInputKind
	InboxID string
	Message Message
	Result  *ToolResult
	Reason  string
	// InsertMode 是逐条插话策略；空 = 宿主/Runner 默认。
	InsertMode InsertMode
}

type Usage struct {
	InputTokens  int `json:"input_tokens,omitempty"`
	OutputTokens int `json:"output_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`
}

type TurnResult struct {
	Messages []Message
	Usage    Usage
	Err      string
	// Incomplete 表示本轮输出被截断（finish=length）且执行器没有续写额度。
	// Chat 据此把终态记为 TurnIncomplete（发 turn_completed{status:incomplete}），
	// 而不是 TurnError；旧 Runner 不填 → 维持 error/complete 的既有推断。
	Incomplete bool
}

// TurnRunner 是可替换的执行内核。默认实现由宿主适配现有 chat/session 引擎。
type TurnRunner interface {
	RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
}

// RunnerFactory 每轮按 TurnRequest 构造执行器；nil 或返回 nil 时回退 Config.Runner。
//
// 它让宿主/适配层按本轮 Actor 与消息构造带闭包的工具执行器（例如把工具集合
// 与审批上下文绑定到本轮）。
// Chat 在每轮开轮时调用一次，返回值**不缓存跨轮**：并发轮若共享同一实例会互相
// 踩踏，factory 应返回每轮独立的新实例。
//
// chatadapter 仍是旧宿主/回退实现；Config.RunnerFactory 为 nil 时行为完全不变。
type RunnerFactory func(req TurnRequest) TurnRunner

// ── Agent 配置 ───────────────────────────────────────────────────────

type Config struct {
	Store  Store      // Storage=External 时必需
	Runner TurnRunner // nil = 只做状态/队列，不真正跑 LLM
	// RunnerFactory 可选：每轮按 TurnRequest 构造执行器（见 RunnerFactory 文档）。
	// nil 或返回 nil 时回退 Runner；它不替换 Chat 持有的 Runner。
	RunnerFactory RunnerFactory
	Logger        *slog.Logger
	MailboxSize   int // <=0 → 256
	DefaultActor  Actor
	Now           func() time.Time

	// TaskPoller 可选；nil = 不主动轮询（仍可靠 task_done 唤醒）。
	TaskPoller TaskPoller
	// TaskPollInterval 是 poll_after 缺省时的轮询间隔；<=0 = 不轮询。
	TaskPollInterval time.Duration

	// Policies 是可替换策略集合；零值 = 全部走历史默认。
	Policies Policies
}

// ── 任务轮询端口（§5.11.2 三源唤醒之一） ─────────────────────────────

// TaskPollResult 是一次 task_status 唤醒查询的结果。
//
// Status 为空 / running / pending 表示任务仍未结束；done / error / cancelled /
// detached 是终态，Content 作为工具回执内容合成进等待中的工具调用。
// Missing 表示任务已不存在（宿主侧丢失）→ Chat 合成 task_lost 终态。
type TaskPollResult struct {
	Status    TaskStatus // 空 / running / done / error / cancelled / detached
	Content   string     // 终态时作为工具回执内容
	IsError   bool
	Missing   bool          // 任务已不存在 -> task_lost
	PollAfter time.Duration // running 时的下次间隔（<=0 → Config.TaskPollInterval）
}

// TaskPoller 是宿主提供的任务状态查询端口（通常是 task_status 工具的非阻塞实现）。
//
// Chat 只在 poll_after 到期 / 等待态建立时调用它；实现必须立即返回，不得在内部
// 睡眠轮询。返回 error 与 Missing 等价：任务不可再确认存在 → 合成 task_lost。
type TaskPoller interface {
	PollTask(ctx context.Context, task TaskState) (TaskPollResult, error)
}

// ── 内部命令接口（同包实现） ──────────────────────────────────────────

type commandKind string

const (
	cmdSend         commandKind = "send"
	cmdKick         commandKind = "kick"
	cmdStop         commandKind = "stop"
	cmdRetry        commandKind = "retry"
	cmdResumeTurn   commandKind = "resume_turn"
	cmdInboxRemove  commandKind = "inbox_remove"
	cmdInboxRecall  commandKind = "inbox_recall"
	cmdInboxDiscard commandKind = "inbox_discard"
	cmdInboxPromote commandKind = "inbox_promote"
	cmdInboxRevert  commandKind = "inbox_revert"
	cmdInboxUpdate  commandKind = "inbox_update"
	cmdToolDetach   commandKind = "tool_detach"
	cmdToolCancel   commandKind = "tool_cancel"
	cmdTaskCancel   commandKind = "task_cancel"
	cmdAskOpen      commandKind = "ask_open"
	cmdAskAnswer    commandKind = "ask_answer"
	cmdAskCancel    commandKind = "ask_cancel"
	cmdAskTimeout   commandKind = "ask_timeout"
	cmdAddMember    commandKind = "add_member"
	cmdRemoveMember commandKind = "remove_member"
	cmdUpdateMember commandKind = "update_member"
	cmdArchive      commandKind = "archive"
	cmdDelete       commandKind = "delete"
	cmdArtifactPut  commandKind = "artifact_put"
	cmdFork         commandKind = "fork"
	cmdShutdown     commandKind = "shutdown"
	cmdTurnDone     commandKind = "turn_done"
	cmdTurnUpdate   commandKind = "turn_update"
	cmdToolResult   commandKind = "tool_result"
	cmdTaskPoll     commandKind = "task_poll"      // timer 到期，通知 loop 发起查询
	cmdTaskPollDone commandKind = "task_poll_done" // 查询结果回投 loop
)

type command interface {
	commandID() string
	kind() commandKind
}

// durableCommand 是“可落命令日志”的命令能力。只有对外命令会被 encodeCommand
// 识别；内部命令（turn_done/turn_update/task_poll/task_poll_done）虽然同样
// 嵌入 commandBase，但 encodeCommand 返回 errNotDurable，不落日志。
type durableCommand interface {
	command
	durableCommandID() string
	setDurableID(id string)
	setCommandID(id string)
}

type commandBase struct {
	ID   string
	Kind commandKind
	// durableID 非空表示该命令已写入命令日志（accept 前落盘）；loop 处理完
	// 命令后按它删除 splice 行。内部命令恒为空。
	durableID string
}

func (c commandBase) commandID() string { return c.ID }
func (c commandBase) kind() commandKind { return c.Kind }

func (c *commandBase) durableCommandID() string { return c.durableID }
func (c *commandBase) setDurableID(id string)   { c.durableID = id }
func (c *commandBase) setCommandID(id string)   { c.ID = id }
