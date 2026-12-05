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
	InsertMode InsertMode       `json:"insert_mode,omitempty"`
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
		InsertMode: m.InsertMode,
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
		InsertMode: p.InsertMode,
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

// encodeCommand 把对外命令编码为 (Kind, Payload)。是否可落盘由
// command_spec.go 的 commandSpecs 声明：没有 codec 的内部命令/定时器返回
// errNotDurable；真正的 marshal 失败返回普通 error。
func encodeCommand(cmd command) (string, json.RawMessage, error) {
	spec, ok := lookupCommandSpec(cmd)
	if !ok || !spec.durable() {
		return "", nil, errNotDurable
	}
	raw, err := spec.codec.encode(cmd)
	if err != nil {
		return "", nil, err
	}
	return string(cmd.kind()), raw, nil
}

// decodeCommand 按 Kind 还原命令。未知/内部 kind 返回 error，调用方在 resume
// 时记日志并删除该行（不可重放）。返回的命令 ID 由调用方用 CommandRecord.ID
// 填充（setCommandID/setDurableID）。
func decodeCommand(kind string, payload json.RawMessage) (command, error) {
	spec, ok := commandSpecs[commandKind(kind)]
	if !ok || !spec.durable() {
		return nil, fmt.Errorf("%w: unknown durable command kind %q", errNotDurable, kind)
	}
	return spec.codec.decode(commandBase{Kind: commandKind(kind)}, payload)
}
