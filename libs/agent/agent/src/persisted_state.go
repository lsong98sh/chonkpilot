package agent

import "sort"

// persisted_state.go 定义快照的组件化落库形态（schema v2）与唯一组装实现。
//
// 背景：每个命令都重写一份全量 Snapshot（messages/turns/steps/...）的写放大
// 随会话长度线性增长。组件化后，Store 只持久化"变化的分量"：
//
//	Meta      = 非列表状态（ChatState/Targets/Inbox/Pending/Inflight）
//	Messages  = append-only 消息序列
//	Turns     = turn 行（不含 Steps/Request）
//	Steps     = 每个 turn 的步骤（按 Index upsert）
//	Requests  = turn 请求头（创建时写一次）
//	Asks/Tasks/Artifacts = 按 ID/Name upsert
//
// Snapshot() 是**唯一**组装实现：MemoryStore 与 agentstore 都只负责"读行 →
// PersistedState → Snapshot()"，避免两个 Store 各写一份导致字节漂移。

// PersistedState 是组件化的持久化状态。
type PersistedState struct {
	// Meta 仅含非列表字段；Messages/Turns/Tasks/Asks/Artifacts 必须为空。
	Meta      Snapshot
	Messages  []Message
	Turns     []PersistedTurn
	Asks      []AskState
	Tasks     []TaskState
	Artifacts []ArtifactState
}

// PersistedTurn 是一个 turn 的持久化形态：Turn 本身不含 Steps/Request，
// 两者各自由独立行承载（Steps 按 Index，Request 创建时写一次）。
type PersistedTurn struct {
	Turn    TurnState
	Steps   []StepState
	Request *RequestEnvelope
}

// SnapshotDelta 是一条命令对持久化状态的增量。
//
// MessagesCount / TurnsCount 是提交后的**总数**（水位），存储层用它校验连续性
// 并决定 append 位置；Messages 只含本命令新增的消息，Turns 只含新增/变更的轮。
type SnapshotDelta struct {
	Revision      uint64
	Meta          Snapshot
	Messages      []Message
	Turns         []TurnDelta
	Asks          []AskState
	Tasks         []TaskState
	Artifacts     []ArtifactState
	MessagesCount int
	TurnsCount    int
}

// TurnDelta 是单个 turn 的增量。Index 是它在 chats.turns 中的追加序号（= 存储 ord）。
type TurnDelta struct {
	Index   int
	Turn    TurnState
	Steps   []StepState
	Request *RequestEnvelope
}

// DeltaTx 是 Tx 的可选增量能力：实现它的 Store 走组件化持久化；未实现时
// Chat 回退到 SaveSnapshot（外部 Store 零改动）。
type DeltaTx interface {
	Tx
	CommitSnapshotDelta(d SnapshotDelta) error
}

// Snapshot 把组件组装为完整快照（调用方独占的深副本）。
//
// 排序规则在此固化，与 Chat.buildSnapshot 保持一致：
//   - Turns 保持持久化顺序（追加序）；
//   - Steps 按 Index 升序；
//   - Asks 按 ID、Tasks 按 ID、Artifacts 按 Name 升序；
//   - Messages 保持序列顺序。
func (p PersistedState) Snapshot() Snapshot {
	meta := stCopySnapshot(&p.Meta)
	if meta == nil {
		meta = &Snapshot{}
	}
	if meta.SchemaVersion == 0 {
		meta.SchemaVersion = SnapshotSchemaVersion
	}

	if p.Messages != nil {
		meta.Messages = make([]Message, len(p.Messages))
		for i := range p.Messages {
			meta.Messages[i] = stCopyMessage(p.Messages[i])
		}
	} else {
		meta.Messages = nil
	}

	if p.Turns != nil {
		meta.Turns = make([]TurnState, len(p.Turns))
		for i, pt := range p.Turns {
			t := stCopyTurnState(pt.Turn)
			t.Steps = append([]StepState(nil), pt.Steps...)
			sort.SliceStable(t.Steps, func(a, b int) bool { return t.Steps[a].Index < t.Steps[b].Index })
			t.Request = stCopyTurnRequest(pt.Request)
			meta.Turns[i] = t
		}
	} else {
		meta.Turns = nil
	}

	// 与 Chat.buildSnapshot 保持一致的切片形态：asks/tasks 恒为非 nil（含空），
	// messages/turns/artifacts 为空时保持 nil（字节与深比较都需要一致）。
	meta.Asks = make([]AskState, len(p.Asks))
	copy(meta.Asks, p.Asks)
	sort.Slice(meta.Asks, func(i, j int) bool { return meta.Asks[i].ID < meta.Asks[j].ID })
	meta.Tasks = make([]TaskState, len(p.Tasks))
	copy(meta.Tasks, p.Tasks)
	sort.Slice(meta.Tasks, func(i, j int) bool { return meta.Tasks[i].ID < meta.Tasks[j].ID })
	meta.Artifacts = stCopyArtifacts(p.Artifacts)
	sort.Slice(meta.Artifacts, func(i, j int) bool { return meta.Artifacts[i].Name < meta.Artifacts[j].Name })
	return *meta
}

// SplitSnapshot 是 Snapshot() 的反向拆分，供整快照写入（startup/fork/懒迁移）
// 复用。它是纯拆分：返回的切片与入参共享底层数据，存储层落库时自行深拷贝。
func SplitSnapshot(s Snapshot) PersistedState {
	p := PersistedState{
		Meta:      s,
		Messages:  s.Messages,
		Asks:      s.Asks,
		Tasks:     s.Tasks,
		Artifacts: s.Artifacts,
	}
	p.Meta.Messages = nil
	p.Meta.Tasks = nil
	p.Meta.Asks = nil
	p.Meta.Artifacts = nil
	p.Meta.Turns = nil

	if s.Turns != nil {
		p.Turns = make([]PersistedTurn, len(s.Turns))
		for i, t := range s.Turns {
			p.Turns[i] = PersistedTurn{Turn: t, Steps: t.Steps, Request: t.Request}
			p.Turns[i].Turn.Steps = nil
			p.Turns[i].Turn.Request = nil
		}
	}
	return p
}

// stCopyTurnRequest 深拷贝请求头（Tools 切片不与源共享）。
func stCopyTurnRequest(in *RequestEnvelope) *RequestEnvelope {
	if in == nil {
		return nil
	}
	out := *in
	out.Tools = stCopyStrings(in.Tools)
	return &out
}
