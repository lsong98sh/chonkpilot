package agent

import (
	"context"
	"errors"
	"fmt"
)

// 本文件是 G12 同步便捷层：Ask / RunOnce / WaitTurn / WaitIdle。
//
// 语义边界（重要）：
//   - 全部由公开事件流（Subscribe/Snapshot）实现，不新增轮询 goroutine，也
//     不改变 Chat 的状态机、事件序列或内核“零 wait”语义；这几个方法只是观察者。
//   - 等待一律用订阅通道 + ctx 完成：ctx 取消立即返回 ctx.Err（并关闭订阅）。
//   - **禁止在 Chat loop 或 Runner/OnUpdate 回调内调用**（会阻塞 loop）；它们
//     只供宿主、脚本与测试使用。
//   - 慢消费者/订阅被关闭时最多用 Snapshot 回查 + SubscribeFrom(lastSeq) 重建
//     一次，避免 event_lagged 后永久挂起。

// Reply 是一次同步等待（Ask/RunOnce/WaitTurn）返回的轮结果。
//
// Messages 只包含事件流里观察到的本轮新增消息（assistant / tool / user 插话）；
// 触发本轮的用户输入是 Send 的参数，不回填 Messages（若它出现在事件流中会被
// 跳过）。因此 Messages 不是“本轮全部消息”的权威历史——权威历史仍在
// Snapshot.Messages。
type Reply struct {
	TurnID   string
	Status   TurnStatus
	Text     string    // 该轮最后一条非空 assistant 文本；无则空
	Messages []Message // 事件流中收集到的本轮新增消息（不含触发消息）
}

var (
	// ErrTurnInterrupted 表示轮以 interrupted 收口（Stop/resume/取消）。
	ErrTurnInterrupted = errors.New("agent: turn interrupted")
	// ErrTurnFailed 表示轮以 error 收口（Runner 失败）。
	ErrTurnFailed = errors.New("agent: turn failed")
	// ErrTurnGone 表示轮不存在：空 turnID 或 WaitTurn 明确无法定位该轮。
	ErrTurnGone = errors.New("agent: turn not found")
)

// errEventStreamClosed 是 lag 重建一次后事件流仍关闭/无法确认终态时的明确错误。
var errEventStreamClosed = errors.New("agent: event stream closed before turn finished")

// errChatNotStarted 表示 Chat 尚未 start（hub 未创建），订阅无法建立。
var errChatNotStarted = errors.New("agent: chat not started")

// Ask 发送一条消息，并等待该消息触发的轮进入终态后返回 Reply。
//
// 流程：先建立订阅（从当前 seq 开始），再 Send；若 Send 同步拒绝（Receipt
// Accepted=false）则关闭订阅并返回拒绝原因。事件流中通过 turn_started 与
// 该消息的 message_committed 事件确定目标轮（单 Chat 同时只有一个 active 轮，
// 因此 Send 之后的首个轮一定是本消息触发的轮；消息 ID 匹配用于并发边界兜底）。
//
// 返回语义：
//   - turn_completed → (Reply, nil)；
//   - turn_interrupted → (Reply, ErrTurnInterrupted)；
//   - turn_failed → (Reply, ErrTurnFailed)；
//   - ctx 取消 → (Reply, ctx.Err())；
//   - 命令被异步拒绝（command_rejected 同 CommandID）→ 错误，TurnID 可能为空。
//
// 该方法不改变 Chat 状态；不要在 Chat loop / Runner 回调内调用。
func (c *Chat) Ask(ctx context.Context, m Message) (Reply, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Reply{}, err
	}
	if c.hub == nil {
		return Reply{}, errChatNotStarted
	}
	// 输入消息 ID 用于把事件流里的本轮消息与触发消息区分开（也用于并发兜底）。
	sentID := m.ID
	if sentID == "" {
		sentID = fmt.Sprintf("ask_%d_%d", c.a.cfg.Now().UnixNano(), c.a.seq.Add(1))
		m.ID = sentID
	}
	sub := c.Subscribe()
	receipt, err := c.Send(m)
	if err != nil {
		sub.Close()
		return Reply{}, err
	}
	if !receipt.Accepted {
		sub.Close()
		return Reply{}, sendRejectedError(receipt)
	}
	return c.waitReply(ctx, sub, sentID, receipt.CommandID)
}

// RunOnce 是 Ask 的别名：一次性发送并等待该轮终态。
func (c *Chat) RunOnce(ctx context.Context, m Message) (Reply, error) {
	return c.Ask(ctx, m)
}

// WaitTurn 等待指定 turnID 进入终态并返回它的 TurnState。
//
// 语义：
//   - 快照里已是终态 → 立即返回（completed/incomplete/superseded → nil；
//     interrupted → ErrTurnInterrupted；error → ErrTurnFailed）；
//   - 快照未找到或仍在运行 → 订阅事件等待该轮的终态，再回查 Snapshot 取
//     TurnState；快照里找不到（窗口缺失）时用事件构造最小 TurnState；
//   - ctx 到期/取消 → (TurnState{TurnID: turnID}, ctx.Err())；未知轮同样以
//     ctx 为上限（不主动报 ErrTurnGone，因为轮可能仍在 queued 尚未开轮）。
//
// 它只观察，不推进状态；不要在 Chat loop / Runner 回调内调用。
func (c *Chat) WaitTurn(ctx context.Context, turnID string) (TurnState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if turnID == "" {
		return TurnState{}, ErrTurnGone
	}
	if err := ctx.Err(); err != nil {
		return TurnState{TurnID: turnID}, err
	}
	if c.hub == nil {
		return TurnState{TurnID: turnID}, errChatNotStarted
	}
	// 先在快照里查一次：已终态立即返回。
	if ts, ok := c.turnFromSnapshot(turnID); ok && terminalTurnStatus(ts.Status) {
		return ts, turnStatusError(ts.Status)
	}
	// 订阅基线取 seq-1：覆盖“终态恰好分配到当前 seq、快照尚未发布”的边界。
	base := c.hub.seq()
	if base > 0 {
		base--
	}
	sub := c.SubscribeFrom(base)
	defer func() { sub.Close() }()

	var (
		lastSeq uint64
		rebuilt bool
	)
	for {
		select {
		case <-ctx.Done():
			return TurnState{TurnID: turnID}, ctx.Err()
		case ev, ok := <-sub.C:
			if !ok || ev.Type == EventLagged {
				if ts, ok := c.turnFromSnapshot(turnID); ok && terminalTurnStatus(ts.Status) {
					return ts, turnStatusError(ts.Status)
				}
				if !rebuilt {
					rebuilt = true
					next := c.SubscribeFrom(lastSeq)
					sub.Close()
					sub = next
					continue
				}
				return TurnState{TurnID: turnID}, errEventStreamClosed
			}
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
			// 每个事件后回查快照：终态事件可能恰好落在订阅基线之前（seq 已分配、
			// 快照尚未发布），而 chat_idle 等后续事件会带我们补上这次确认。
			if ts, ok := c.turnFromSnapshot(turnID); ok && terminalTurnStatus(ts.Status) {
				return ts, turnStatusError(ts.Status)
			}
			if ev.TurnID != turnID {
				continue
			}
			switch ev.Type {
			case EventTurnCompleted, EventTurnInterrupted, EventTurnFailed:
				// 事件已在手，不必再等快照发布：快照已含终态则返回完整
				// TurnState，否则用事件构造最小 TurnState（避免与 emit 的
				// deliver→publishSnapshot 时序竞争而漏掉终态）。
				if ts, ok := c.turnFromSnapshot(turnID); ok && terminalTurnStatus(ts.Status) {
					return ts, turnStatusError(ts.Status)
				}
				status := turnStatusFromEvent(ev)
				return TurnState{TurnID: turnID, Status: status}, turnStatusError(status)
			}
		}
	}
}

// WaitIdle 等待 Chat 快照进入 Idle（无 active 轮、无 pending Inbox）。
//
// 已经是 Idle 时立即返回；否则订阅事件，在 chat_idle（或任何事件后快照变为
// Idle）时返回。ctx 取消/到期返回 ctx.Err。只观察，不推进状态。
func (c *Chat) WaitIdle(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.hub == nil {
		return errChatNotStarted
	}
	if c.idleNow() {
		return nil
	}
	// 同 WaitTurn：基线取 seq-1，避免 chat_idle 与快照发布之间的窗口。
	base := c.hub.seq()
	if base > 0 {
		base--
	}
	sub := c.SubscribeFrom(base)
	defer func() { sub.Close() }()

	var (
		lastSeq uint64
		rebuilt bool
	)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sub.C:
			if !ok || ev.Type == EventLagged {
				if c.idleNow() {
					return nil
				}
				if !rebuilt {
					rebuilt = true
					next := c.SubscribeFrom(lastSeq)
					sub.Close()
					sub = next
					continue
				}
				return errEventStreamClosed
			}
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
			// chat_idle 是空闲的权威事件：收到它即可返回。emit 是“先 deliver 后
			// publishSnapshot”，此时快照可能还没翻到 Idle，不能只依赖 idleNow()。
			// 订阅前已确认非 Idle，因此这里收到的 chat_idle 属于本次等待之后。
			if ev.Type == EventChatIdle || c.idleNow() {
				return nil
			}
		}
	}
}

// waitReply 是 Ask 的事件消费循环。sub 在函数返回时关闭（重建后的新订阅同样
// 由这里的 defer 关闭）。seen 只对非空 Message.ID 去重，避免 lag 重建后重复
// 收集同一消息。
func (c *Chat) waitReply(ctx context.Context, sub *Subscription, sentID, commandID string) (Reply, error) {
	defer func() { sub.Close() }()

	var (
		reply   Reply
		ourTurn string
		seen    = make(map[string]bool)
		lastSeq uint64
		rebuilt bool
	)
	for {
		select {
		case <-ctx.Done():
			reply.TurnID = ourTurn
			return reply, ctx.Err()
		case ev, ok := <-sub.C:
			if !ok || ev.Type == EventLagged {
				// 通道关闭（hub Close / 订阅被关闭）或 lag：先用快照回查终态。
				if rep, done := c.replyFromSnapshot(ourTurn, sentID, reply); done {
					return rep, turnStatusError(rep.Status)
				}
				if !rebuilt {
					rebuilt = true
					next := c.SubscribeFrom(lastSeq)
					sub.Close()
					sub = next
					continue
				}
				reply.TurnID = ourTurn
				return reply, errEventStreamClosed
			}
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
			switch ev.Type {
			case EventTurnStarted:
				// 同一 Chat 同时只有一个 active 轮：Send 之后的首个 turn_started
				// 必然由本消息触发。消息 ID 匹配会在下面做更强校正。
				if ourTurn == "" {
					ourTurn = ev.TurnID
					reply.TurnID = ourTurn
				}
			case EventMessage:
				m, ok := ev.Data.(Message)
				if !ok {
					continue
				}
				if m.ID != "" && m.ID == sentID {
					// 触发消息本身：只用于确认目标轮，不进入 Reply.Messages。
					ourTurn = ev.TurnID
					reply.TurnID = ourTurn
					continue
				}
				if ourTurn == "" || ev.TurnID != ourTurn {
					continue
				}
				if m.ID != "" {
					if seen[m.ID] {
						continue
					}
					seen[m.ID] = true
				}
				reply.Messages = append(reply.Messages, m)
				if m.Role == RoleAssistant && m.Text != "" {
					reply.Text = m.Text
				}
			case EventCommandRejected:
				r, ok := ev.Data.(CommandRejected)
				if ok && commandID != "" && r.CommandID == commandID {
					reply.TurnID = ourTurn
					return reply, sendRejectedError(Receipt{Code: r.Code, Reason: r.Reason})
				}
			case EventTurnCompleted, EventTurnInterrupted, EventTurnFailed:
				// 先到的其它轮终态（例如 Send 前已在飞的轮）必须跳过。
				if ourTurn == "" || ev.TurnID != ourTurn {
					continue
				}
				reply.Status = turnStatusFromEvent(ev)
				reply.TurnID = ev.TurnID
				if reply.Text == "" {
					if txt, ok := c.lastAssistantAfter(sentID); ok {
						reply.Text = txt
					}
				}
				return reply, turnStatusError(reply.Status)
			case EventChatIdle:
				// chat_idle 在轮终态之后；若此前的终态事件因 lag/重建/时序被
				// 错过，这里用快照再确认一次（emit 的 deliver→publishSnapshot
				// 之间存在微小窗口）。
				if rep, done := c.replyFromSnapshot(ourTurn, sentID, reply); done {
					return rep, turnStatusError(rep.Status)
				}
			}
		}
	}
}

// replyFromSnapshot 在事件流不可用/未确认时用快照补一次终态确认。
// 返回 (reply, true) 表示快照里该轮已终态。Text 为空时从快照历史兜底。
func (c *Chat) replyFromSnapshot(ourTurn, sentID string, reply Reply) (Reply, bool) {
	if ourTurn == "" {
		return reply, false
	}
	ts, ok := c.turnFromSnapshot(ourTurn)
	if !ok || !terminalTurnStatus(ts.Status) {
		return reply, false
	}
	reply.TurnID = ourTurn
	reply.Status = ts.Status
	if reply.Text == "" {
		if txt, ok := c.lastAssistantAfter(sentID); ok {
			reply.Text = txt
		}
	}
	return reply, true
}

// turnStatusFromEvent 把轮终态事件折算为 TurnStatus；优先使用事件载荷里的
// status（emit 时写入），否则按事件类型回退。
func turnStatusFromEvent(ev Event) TurnStatus {
	if m, ok := ev.Data.(map[string]any); ok {
		if s, ok := m["status"].(TurnStatus); ok {
			return s
		}
	}
	switch ev.Type {
	case EventTurnCompleted:
		return TurnComplete
	case EventTurnInterrupted:
		return TurnInterrupted
	case EventTurnFailed:
		return TurnError
	default:
		return ""
	}
}

// turnStatusError 把终态映射为同步门面的返回值错误：
// completed/incomplete/superseded → nil；interrupted → ErrTurnInterrupted；
// error → ErrTurnFailed。
func turnStatusError(s TurnStatus) error {
	switch s {
	case TurnInterrupted:
		return ErrTurnInterrupted
	case TurnError:
		return ErrTurnFailed
	default:
		return nil
	}
}

func sendRejectedError(r Receipt) error {
	code := r.Code
	if code == "" {
		code = CodeInvalid
	}
	if r.Reason != "" {
		return fmt.Errorf("agent: send rejected (%s): %s", code, r.Reason)
	}
	return fmt.Errorf("agent: send rejected (%s)", code)
}

// turnFromSnapshot 在原子快照里按 ID 查轮（快照 Turns 是深拷贝，可安全只读）。
func (c *Chat) turnFromSnapshot(turnID string) (TurnState, bool) {
	s := c.snap.Load()
	if s == nil {
		return TurnState{}, false
	}
	for i := range s.Turns {
		if s.Turns[i].TurnID == turnID {
			return s.Turns[i], true
		}
	}
	return TurnState{}, false
}

// idleNow 直接读原子快照的 Idle，不做整份快照深拷贝。
func (c *Chat) idleNow() bool {
	s := c.snap.Load()
	return s != nil && s.Chat.Idle
}

// lastAssistantAfter 是 lag/订阅关闭且没有事件内消息时的文本兜底：在快照历史
// 里从触发消息之后找最后一条非空 assistant 文本。单 Chat 同一时刻只有一个
// active 轮，因此触发消息之后的消息属于本轮或后续轮，这里只用于文本兜底，
// Messages 仍以事件流为准。
func (c *Chat) lastAssistantAfter(sentID string) (string, bool) {
	s := c.snap.Load()
	if s == nil || sentID == "" {
		return "", false
	}
	start := -1
	for i := range s.Messages {
		if s.Messages[i].ID == sentID {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	var (
		text string
		ok   bool
	)
	for i := start + 1; i < len(s.Messages); i++ {
		if s.Messages[i].Role == RoleAssistant && s.Messages[i].Text != "" {
			text = s.Messages[i].Text
			ok = true
		}
	}
	return text, ok
}
