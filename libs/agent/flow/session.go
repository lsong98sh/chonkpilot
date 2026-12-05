package flow

import "fmt"

// InputKind 是会话输入意图。
type InputKind string

const (
	InputFollowUp InputKind = "follow_up"
	InputSteer    InputKind = "steer"
)

// Input 是会话输入队列中的一条。
type Input struct {
	ID      string
	Kind    InputKind
	Payload any
}

// TurnResult 是一轮的最终状态；失败不再被当成成功的 nil Output 吞掉。
type TurnResult struct {
	FlowID string
	Final  ActStatus
	Output any
	Error  string
}

// Session 是最小会话层：输入队列（逐条、可编辑/撤回）+ steer 注入 + turn 调度。
//
// 每个 turn = 一个新的 Flow 实例（NewTurn 创建）；FollowUp 逐条成轮（不合并）；
// Steer 投递到当前实例的 SteerKey（由流程的 Wait/Race 消费）。
type Session struct {
	NewTurn  func(payload any) (*Engine, error)
	SteerKey string

	Engine        *Engine
	Queue         []*Input
	Inputs        map[string]*Input
	NextID        int64
	TurnCount     int
	Outputs       []any
	Results       []TurnResult
	LastTurn      *TurnResult
	DeadLetter    []*Input
	pendingFlowID string
	// StopOnFailure 为 true 时，failed/cancelled/unknown 轮次会终止 Run 并把
	// 错误返回给上层；队列保留，等待显式处理。
	StopOnFailure bool
}

// SessionState 是 Session 的可持久化队列/结果状态；活动 Engine 的 checkpoint
// 由 Runtime/Store 单独保存，不塞进 SessionState。
type SessionState struct {
	SteerKey      string
	Queue         []Input
	NextID        int64
	TurnCount     int
	Outputs       []any
	Results       []TurnResult
	DeadLetter    []Input
	StopOnFailure bool
	ActiveFlowID  string
}

// State 导出 Session 队列/结果；活动 Flow 只记录 ID，checkpoint 由驱动保存。
func (s *Session) State() SessionState {
	st := SessionState{
		SteerKey: s.SteerKey, NextID: s.NextID, TurnCount: s.TurnCount,
		Outputs:       append([]any(nil), s.Outputs...),
		Results:       append([]TurnResult(nil), s.Results...),
		StopOnFailure: s.StopOnFailure,
	}
	for _, in := range s.Queue {
		st.Queue = append(st.Queue, *in)
	}
	for _, in := range s.DeadLetter {
		st.DeadLetter = append(st.DeadLetter, *in)
	}
	if s.active() {
		st.ActiveFlowID = s.Engine.Inst.ID
	} else if s.pendingFlowID != "" {
		st.ActiveFlowID = s.pendingFlowID
	}
	return st
}

// RestoreState 恢复队列/结果；若快照里有活动 Flow，驱动必须随后用 Attach
// 绑定已恢复的 Engine，Attach 前 Run 会失败，避免跳过未完成 turn。
func (s *Session) RestoreState(st SessionState) error {
	s.pendingFlowID = st.ActiveFlowID
	s.SteerKey = st.SteerKey
	s.NextID = st.NextID
	s.TurnCount = st.TurnCount
	s.Outputs = append([]any(nil), st.Outputs...)
	s.Results = append([]TurnResult(nil), st.Results...)
	s.LastTurn = nil
	if len(s.Results) > 0 {
		s.LastTurn = &s.Results[len(s.Results)-1]
	}
	s.DeadLetter = nil
	s.Inputs = make(map[string]*Input)
	s.Queue = nil
	for _, in := range st.Queue {
		copy := in
		s.Queue = append(s.Queue, &copy)
		s.Inputs[in.ID] = &copy
	}
	for _, in := range st.DeadLetter {
		copy := in
		s.DeadLetter = append(s.DeadLetter, &copy)
	}
	s.StopOnFailure = st.StopOnFailure
	return nil
}

// Attach 绑定驱动从 checkpoint 恢复的活动 Engine；FlowID 必须与 SessionState
// 记录一致。
func (s *Session) Attach(e *Engine) error {
	if e == nil || e.Inst == nil {
		return fmt.Errorf("session: attach requires started engine")
	}
	if s.pendingFlowID == "" {
		return fmt.Errorf("session: no pending active flow")
	}
	if e.Inst.ID != s.pendingFlowID {
		return fmt.Errorf("session: attach flow %s, want %s", e.Inst.ID, s.pendingFlowID)
	}
	s.Engine = e
	s.pendingFlowID = ""
	return nil
}

// NewSession 创建会话。
func NewSession(newTurn func(any) (*Engine, error), steerKey string) *Session {
	return &Session{NewTurn: newTurn, SteerKey: steerKey, Inputs: make(map[string]*Input), StopOnFailure: true}
}

// Submit 提交一条输入；Steer 在有活动实例时直接投递，否则入队。
func (s *Session) Submit(kind InputKind, payload any) (string, error) {
	s.NextID++
	id := fmt.Sprintf("in_%d", s.NextID)
	in := &Input{ID: id, Kind: kind, Payload: payload}
	s.Inputs[id] = in
	if kind == InputSteer && s.SteerKey == "" {
		delete(s.Inputs, id)
		return "", fmt.Errorf("session: steer key is required")
	}
	if kind == InputSteer && s.active() {
		if err := s.Engine.Deliver(Signal{Kind: SigSteer, Key: s.SteerKey, Payload: payload, Dedupe: id}); err != nil {
			delete(s.Inputs, id)
			return "", err
		}
		delete(s.Inputs, id)
		return id, nil
	}
	s.Queue = append(s.Queue, in)
	return id, s.startNextIfIdle()
}

// Edit 编辑尚未开始的输入；已开始/已消费返回错误。
func (s *Session) Edit(id string, payload any) error {
	for _, in := range s.Queue {
		if in.ID == id {
			in.Payload = payload
			return nil
		}
	}
	if _, ok := s.Inputs[id]; ok {
		return fmt.Errorf("session: input %s already started", id)
	}
	return fmt.Errorf("session: unknown input %s", id)
}

// Withdraw 撤回尚未开始的输入。
func (s *Session) Withdraw(id string) error {
	for i, in := range s.Queue {
		if in.ID == id {
			s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
			delete(s.Inputs, id)
			return nil
		}
	}
	if _, ok := s.Inputs[id]; ok {
		return fmt.Errorf("session: input %s already started", id)
	}
	return fmt.Errorf("session: unknown input %s", id)
}

// Run 驱动当前实例；完成则按队列启动下一个 turn，直到 idle/waiting。
func (s *Session) Run() error {
	if s.pendingFlowID != "" {
		return fmt.Errorf("session: active flow %s not attached", s.pendingFlowID)
	}
	for {
		if !s.active() {
			if err := s.startNextIfIdle(); err != nil {
				return err
			}
			if !s.active() {
				return nil
			}
		}
		s.Engine.Run()
		if !s.Engine.Inst.Done {
			return nil // waiting for signal
		}
		res := TurnResult{
			FlowID: s.Engine.Inst.ID,
			Final:  s.Engine.Inst.Final,
			Output: s.Engine.Output(),
			Error:  sessionError(s.Engine),
		}
		s.Outputs = append(s.Outputs, res.Output)
		s.Results = append(s.Results, res)
		s.LastTurn = &s.Results[len(s.Results)-1]
		s.Engine = nil
		if res.Final != ActCompleted && s.StopOnFailure {
			return fmt.Errorf("session: turn %d %s: %s", s.TurnCount, res.Final, res.Error)
		}
		if err := s.startNextIfIdle(); err != nil {
			return err
		}
	}
}

func (s *Session) active() bool {
	return s.Engine != nil && s.Engine.Inst != nil && !s.Engine.Inst.Done
}

// Active 报告当前是否有未完成的 turn（等待信号也算 active）。
func (s *Session) Active() bool { return s.active() }

func (s *Session) startNextIfIdle() error {
	if s.pendingFlowID != "" {
		return fmt.Errorf("session: active flow %s not attached", s.pendingFlowID)
	}
	if s.active() || len(s.Queue) == 0 {
		return nil
	}
	in := s.Queue[0]
	e, err := s.NewTurn(in.Payload)
	if err == nil {
		err = e.Start(in.Payload)
	}
	if err != nil {
		// 毒输入不能阻塞后续队列：移入 DeadLetter，由上层处理。
		s.Queue = s.Queue[1:]
		delete(s.Inputs, in.ID)
		s.DeadLetter = append(s.DeadLetter, in)
		return err
	}
	s.Queue = s.Queue[1:]
	delete(s.Inputs, in.ID)
	s.Engine = e
	s.TurnCount++
	return nil
}

func sessionError(e *Engine) string { return engineError(e) }
