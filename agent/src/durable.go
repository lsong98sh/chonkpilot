package agent

// durable.go 实现 durable mailbox 的命令编解码（§5.1 / G13 / B13）。
//
// accepted 的对外命令在进入 mailbox 前先由 encodeCommand 编码成
// {Kind, Payload} 写入 CommandStore，处理成功后再删除；resume 时由
// decodeCommand 还原并重放。内部命令（turn_done / turn_update /
// task_poll / task_poll_done）以及定时器命令不落日志，encodeCommand
// 返回 errNotDurable。

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// errNotDurable 表示该命令不属于 durable mailbox 范围（内部命令 / 定时器），
// enqueue 遇到它只入 mailbox，不做持久化，也不视为失败。
var errNotDurable = errors.New("agent: command is not durable")

// ── 命令载荷（仅序列化必需字段，不直接 marshal commandBase） ──────────

// messagePayload 是 sendCmd 的 Message 完整线格式：
// Message.Delivery/Strict/Request 在普通 JSON 里是 "-"，这里显式携带。
type messagePayload struct {
	ID         string           `json:"id,omitempty"`
	Role       Role             `json:"role,omitempty"`
	Text       string           `json:"text,omitempty"`
	Name       string           `json:"name,omitempty"`
	ToolCalls  []ToolCall       `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Delivery   Delivery         `json:"delivery,omitempty"`
	Strict     bool             `json:"strict,omitempty"`
	Request    ExecutionRequest `json:"request,omitempty"`
	Mentions   []string         `json:"mentions,omitempty"`
	CreatedAt  time.Time        `json:"created_at,omitempty"`
}

func messagePayloadOf(m Message) messagePayload {
	return messagePayload{
		ID:         m.ID,
		Role:       m.Role,
		Text:       m.Text,
		Name:       m.Name,
		ToolCalls:  m.ToolCalls,
		ToolCallID: m.ToolCallID,
		Delivery:   m.Delivery,
		Strict:     m.Strict,
		Request:    m.Request,
		Mentions:   m.Mentions,
		CreatedAt:  m.CreatedAt,
	}
}

func (p messagePayload) message() Message {
	return Message{
		ID:         p.ID,
		Role:       p.Role,
		Text:       p.Text,
		Name:       p.Name,
		ToolCalls:  p.ToolCalls,
		ToolCallID: p.ToolCallID,
		Delivery:   p.Delivery,
		Strict:     p.Strict,
		Request:    p.Request,
		Mentions:   p.Mentions,
		CreatedAt:  p.CreatedAt,
	}
}

type stopPayload struct {
	Mode StopMode `json:"mode,omitempty"`
}

type resumeTurnPayload struct {
	TurnID string `json:"turn_id,omitempty"`
}

type retryPayload struct {
	TurnID string `json:"turn_id,omitempty"`
	Actor  Actor  `json:"actor,omitempty"`
}

type inboxPayload struct {
	Action string   `json:"action,omitempty"`
	IDs    []string `json:"ids,omitempty"`
	ItemID string   `json:"item_id,omitempty"`
	Text   string   `json:"text,omitempty"`
}

type toolPayload struct {
	TurnID string     `json:"turn_id,omitempty"`
	CallID string     `json:"call_id,omitempty"`
	Mode   CancelMode `json:"mode,omitempty"`
}

type toolResultPayload struct {
	TurnID  string `json:"turn_id,omitempty"`
	CallID  string `json:"call_id,omitempty"`
	Content string `json:"content,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
}

type taskPayload struct {
	TaskID string `json:"task_id,omitempty"`
}

type askPayload struct {
	Action     string    `json:"action,omitempty"`
	AskID      string    `json:"ask_id,omitempty"`
	CallID     string    `json:"call_id,omitempty"`
	Question   string    `json:"question,omitempty"`
	Expires    time.Time `json:"expires,omitempty"`
	Text       string    `json:"text,omitempty"`
	AutoAnswer string    `json:"auto_answer,omitempty"`
}

type memberPayload struct {
	Target     Target           `json:"target,omitempty"`
	MemberID   string           `json:"member_id,omitempty"`
	Patch      ParticipantPatch `json:"patch,omitempty"`
	MemberOpts memberOptions    `json:"member_opts,omitempty"`
}

type lifecyclePayload struct {
	Action string `json:"action,omitempty"`
}

// artifactPayload 是 artifact_put 命令的线格式：只带元数据，不带正文。
type artifactPayload struct {
	Name   string            `json:"name,omitempty"`
	URI    string            `json:"uri,omitempty"`
	Size   int64             `json:"size,omitempty"`
	SHA256 string            `json:"sha256,omitempty"`
	Meta   map[string]string `json:"meta,omitempty"`
}

// encodeCommand 把对外命令编码为 (Kind, Payload)。内部命令/定时器返回
// errNotDurable；真正的 marshal 失败返回普通 error。
func encodeCommand(cmd command) (string, json.RawMessage, error) {
	var payload any
	switch x := cmd.(type) {
	case *sendCmd:
		payload = messagePayloadOf(x.msg)
	case *stopCmd:
		payload = stopPayload{Mode: x.mode}
	case *retryCmd:
		payload = retryPayload{TurnID: x.turnID, Actor: x.actor}
	case *resumeTurnCmd:
		payload = resumeTurnPayload{TurnID: x.turnID}
	case *inboxCmd:
		payload = inboxPayload{Action: string(x.kind()), IDs: x.ids, ItemID: x.itemID, Text: x.text}
	case *toolCmd:
		payload = toolPayload{TurnID: x.turnID, CallID: x.callID, Mode: x.mode}
	case *toolResultCmd:
		payload = toolResultPayload{TurnID: x.turnID, CallID: x.callID, Content: x.content, IsError: x.isError}
	case *taskCmd:
		payload = taskPayload{TaskID: x.taskID}
	case *askCmd:
		switch x.kind() {
		case cmdAskOpen, cmdAskAnswer, cmdAskCancel:
			payload = askPayload{
				Action: string(x.kind()), AskID: x.askID, CallID: x.callID,
				Question: x.question, Expires: x.expires, Text: x.text, AutoAnswer: x.autoAnswer,
			}
		default: // ask_timeout 等内部定时器命令
			return "", nil, errNotDurable
		}
	case *memberCmd:
		payload = memberPayload{Target: x.target, MemberID: x.memberID, Patch: x.patch, MemberOpts: x.memberOpts}
	case *artifactCmd:
		payload = artifactPayload{Name: x.name, URI: x.uri, Size: x.size, SHA256: x.sha256, Meta: x.meta}
	case *lifecycleCmd:
		switch x.kind() {
		case cmdArchive, cmdDelete:
			payload = lifecyclePayload{Action: string(x.kind())}
		default:
			return "", nil, errNotDurable
		}
	default:
		// turnDoneCmd / turnUpdateCmd / taskPollCmd / taskPollDoneCmd 等
		return "", nil, errNotDurable
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}
	return string(cmd.kind()), raw, nil
}

// decodeCommand 按 Kind 还原命令。未知/内部 kind 返回 error，调用方在 resume
// 时记日志并删除该行（不可重放）。返回的命令 ID 由调用方用 CommandRecord.ID
// 填充（setCommandID/setDurableID）。
func decodeCommand(kind string, payload json.RawMessage) (command, error) {
	base := commandBase{Kind: commandKind(kind)}
	switch commandKind(kind) {
	case cmdSend:
		var p messagePayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &sendCmd{commandBase: base, msg: p.message()}, nil
	case cmdStop:
		var p stopPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &stopCmd{commandBase: base, mode: p.Mode}, nil
	case cmdRetry:
		var p retryPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &retryCmd{commandBase: base, turnID: p.TurnID, actor: p.Actor}, nil
	case cmdResumeTurn:
		var p resumeTurnPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &resumeTurnCmd{commandBase: base, turnID: p.TurnID}, nil
	case cmdInboxDiscard, cmdInboxPromote, cmdInboxRevert, cmdInboxUpdate:
		var p inboxPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &inboxCmd{commandBase: base, itemID: p.ItemID, ids: p.IDs, text: p.Text}, nil
	case cmdToolDetach, cmdToolCancel:
		var p toolPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &toolCmd{commandBase: base, turnID: p.TurnID, callID: p.CallID, mode: p.Mode}, nil
	case cmdToolResult:
		var p toolResultPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &toolResultCmd{commandBase: base, turnID: p.TurnID, callID: p.CallID, content: p.Content, isError: p.IsError}, nil
	case cmdTaskCancel:
		var p taskPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &taskCmd{commandBase: base, taskID: p.TaskID}, nil
	case cmdAskOpen, cmdAskAnswer, cmdAskCancel:
		var p askPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &askCmd{
			commandBase: base, askID: p.AskID, callID: p.CallID,
			question: p.Question, expires: p.Expires, text: p.Text, autoAnswer: p.AutoAnswer,
		}, nil
	case cmdAddMember, cmdRemoveMember, cmdUpdateMember:
		var p memberPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &memberCmd{commandBase: base, target: p.Target, memberID: p.MemberID, patch: p.Patch, memberOpts: p.MemberOpts}, nil
	case cmdArchive, cmdDelete:
		var p lifecyclePayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &lifecycleCmd{commandBase: base}, nil
	case cmdArtifactPut:
		var p artifactPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, err
		}
		return &artifactCmd{
			commandBase: base, name: p.Name, uri: p.URI,
			size: p.Size, sha256: p.SHA256, meta: p.Meta,
		}, nil
	default:
		return nil, fmt.Errorf("%w: unknown durable command kind %q", errNotDurable, kind)
	}
}
