package agent

import (
	"encoding/json"
	"fmt"
)

// command_spec.go 是命令分发与命令日志的唯一真相：每种 commandKind 一行规格，
// 由这张表派生全部五个入口——
//
//	handle                   → spec.handle
//	encodeCommand            → spec.codec.encode（nil = 内部命令，不落日志）
//	decodeCommand            → spec.codec.decode
//	changeCommand            → spec.change（归档后拒绝）
//	archivedAllowedCommand   → spec.archived（归档后仍放行）
//
// 约定（与 §5.1 / G13 / G16 对齐）：
//   - 新增命令 = 加一行；漏写由 init 断言与 command_spec_test.go 兜住；
//   - codec 必须成对：要么 encode/decode 都有（durable），要么都没有（内部命令），
//     杜绝“能落盘、不能重放”的命令；
//   - change 与 archived 互斥：已经允许在归档态执行的命令，不能同时是变更类；
//   - 静态表、不提供运行期注册：命令词表是协议的一部分，动态注册会破坏重放确定性。

type commandSpec struct {
	// change 表示“变更类对外命令”：归档后必须在 loop 入口拒绝。
	change bool
	// archived 表示归档后仍放行（仅 lifecycle 的 Archive/Delete，幂等）。
	archived bool
	codec    commandCodec
	handle   func(*Chat, command)
}

// durable 报告该命令是否进入 durable mailbox（命令日志）。
func (s commandSpec) durable() bool { return s.codec.encode != nil }

type commandCodec struct {
	encode func(command) (json.RawMessage, error)
	decode func(commandBase, json.RawMessage) (command, error)
}

// jsonCodec 由 (命令 → 载荷) 与 (载荷 → 命令) 成对函数生成编解码，
// 保证两者永远同进同出。
func jsonCodec[C command, P any](to func(C) P, from func(commandBase, P) command) commandCodec {
	return commandCodec{
		encode: func(cmd command) (json.RawMessage, error) {
			return json.Marshal(to(cmd.(C)))
		},
		decode: func(base commandBase, raw json.RawMessage) (command, error) {
			var p P
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return from(base, p), nil
		},
	}
}

// handleAs 把具体类型的 handler 适配为表格签名。类型不匹配属于编程错误
// （登记的 kind 与 handler 的入参不一致），这里 fail-closed 地拒绝，不 panic。
func handleAs[T command](f func(*Chat, T)) func(*Chat, command) {
	return func(c *Chat, cmd command) {
		x, ok := cmd.(T)
		if !ok {
			c.reject(cmd, CodeInvalid, fmt.Sprintf("command/handler mismatch: %T", cmd))
			return
		}
		f(c, x)
	}
}

// ── 各命令的 codec ───────────────────────────────────────────────────
//
// 多个 kind 共用一个结构体时（inbox / ask / tool / member / lifecycle），
// codec 也共用一份：kind 是结构体字段的一部分，Action 由 encode 时写入。

func encodeSend(c *sendCmd) messagePayload { return messagePayloadOf(c.msg) }
func decodeSend(base commandBase, p messagePayload) command {
	return &sendCmd{commandBase: base, msg: p.message()}
}

func encodeStop(c *stopCmd) stopPayload { return stopPayload{Mode: c.mode} }
func decodeStop(base commandBase, p stopPayload) command {
	return &stopCmd{commandBase: base, mode: p.Mode}
}

func encodeRetry(c *retryCmd) retryPayload {
	return retryPayload{TurnID: c.turnID, Actor: c.actor}
}
func decodeRetry(base commandBase, p retryPayload) command {
	return &retryCmd{commandBase: base, turnID: p.TurnID, actor: p.Actor}
}

func encodeResumeTurn(c *resumeTurnCmd) resumeTurnPayload {
	return resumeTurnPayload{TurnID: c.turnID}
}
func decodeResumeTurn(base commandBase, p resumeTurnPayload) command {
	return &resumeTurnCmd{commandBase: base, turnID: p.TurnID}
}

func encodeInbox(c *inboxCmd) inboxPayload {
	return inboxPayload{Action: string(c.kind()), IDs: c.ids, ItemID: c.itemID, Text: c.text}
}
func decodeInbox(base commandBase, p inboxPayload) command {
	return &inboxCmd{commandBase: base, itemID: p.ItemID, ids: p.IDs, text: p.Text}
}

func encodeTool(c *toolCmd) toolPayload {
	return toolPayload{TurnID: c.turnID, CallID: c.callID, Mode: c.mode}
}
func decodeTool(base commandBase, p toolPayload) command {
	return &toolCmd{commandBase: base, turnID: p.TurnID, callID: p.CallID, mode: p.Mode}
}

func encodeToolResult(c *toolResultCmd) toolResultPayload {
	return toolResultPayload{TurnID: c.turnID, CallID: c.callID, Content: c.content, IsError: c.isError}
}
func decodeToolResult(base commandBase, p toolResultPayload) command {
	return &toolResultCmd{commandBase: base, turnID: p.TurnID, callID: p.CallID, content: p.Content, isError: p.IsError}
}

func encodeTask(c *taskCmd) taskPayload { return taskPayload{TaskID: c.taskID} }
func decodeTask(base commandBase, p taskPayload) command {
	return &taskCmd{commandBase: base, taskID: p.TaskID}
}

func encodeAsk(c *askCmd) askPayload {
	return askPayload{
		Action: string(c.kind()), AskID: c.askID, CallID: c.callID,
		Question: c.question, Expires: c.expires, Text: c.text, AutoAnswer: c.autoAnswer,
	}
}
func decodeAsk(base commandBase, p askPayload) command {
	return &askCmd{
		commandBase: base, askID: p.AskID, callID: p.CallID,
		question: p.Question, expires: p.Expires, text: p.Text, autoAnswer: p.AutoAnswer,
	}
}

func encodeMember(c *memberCmd) memberPayload {
	return memberPayload{Target: c.target, MemberID: c.memberID, Patch: c.patch, MemberOpts: c.memberOpts}
}
func decodeMember(base commandBase, p memberPayload) command {
	return &memberCmd{
		commandBase: base, target: p.Target, memberID: p.MemberID,
		patch: p.Patch, memberOpts: p.MemberOpts,
	}
}

func encodeArtifact(c *artifactCmd) artifactPayload {
	return artifactPayload{Name: c.name, URI: c.uri, Size: c.size, SHA256: c.sha256, Meta: c.meta}
}
func decodeArtifact(base commandBase, p artifactPayload) command {
	return &artifactCmd{
		commandBase: base, name: p.Name, uri: p.URI,
		size: p.Size, sha256: p.SHA256, meta: p.Meta,
	}
}

func encodeLifecycle(c *lifecycleCmd) lifecyclePayload {
	return lifecyclePayload{Action: string(c.kind())}
}
func decodeLifecycle(base commandBase, _ lifecyclePayload) command {
	return &lifecycleCmd{commandBase: base}
}

// 共用 codec：同一结构体的多个 kind 复用同一份编解码实现。
var (
	sendCodec       = jsonCodec(encodeSend, decodeSend)
	stopCodec       = jsonCodec(encodeStop, decodeStop)
	retryCodec      = jsonCodec(encodeRetry, decodeRetry)
	resumeTurnCodec = jsonCodec(encodeResumeTurn, decodeResumeTurn)
	inboxCodec      = jsonCodec(encodeInbox, decodeInbox)
	toolCodec       = jsonCodec(encodeTool, decodeTool)
	toolResultCodec = jsonCodec(encodeToolResult, decodeToolResult)
	taskCodec       = jsonCodec(encodeTask, decodeTask)
	askCodec        = jsonCodec(encodeAsk, decodeAsk)
	memberCodec     = jsonCodec(encodeMember, decodeMember)
	artifactCodec   = jsonCodec(encodeArtifact, decodeArtifact)
	lifecycleCodec  = jsonCodec(encodeLifecycle, decodeLifecycle)
)

// commandSpecs 是命令规格表（31 个 kind）。新增命令只加一行。
var commandSpecs = map[commandKind]commandSpec{
	cmdSend:       {change: true, codec: sendCodec, handle: handleAs((*Chat).handleSend)},
	cmdKick:       {handle: handleAs((*Chat).handleKick)},
	cmdStop:       {change: true, codec: stopCodec, handle: handleAs((*Chat).handleStop)},
	cmdRetry:      {change: true, codec: retryCodec, handle: handleAs((*Chat).handleRetry)},
	cmdResumeTurn: {change: true, codec: resumeTurnCodec, handle: handleAs((*Chat).handleResumeTurn)},

	cmdInboxRemove:  {change: true, codec: inboxCodec, handle: handleAs((*Chat).handleInbox)},
	cmdInboxRecall:  {change: true, codec: inboxCodec, handle: handleAs((*Chat).handleInbox)},
	cmdInboxDiscard: {change: true, codec: inboxCodec, handle: handleAs((*Chat).handleInbox)},
	cmdInboxPromote: {change: true, codec: inboxCodec, handle: handleAs((*Chat).handleInbox)},
	cmdInboxRevert:  {change: true, codec: inboxCodec, handle: handleAs((*Chat).handleInbox)},
	cmdInboxUpdate:  {change: true, codec: inboxCodec, handle: handleAs((*Chat).handleInbox)},

	cmdToolDetach: {change: true, codec: toolCodec, handle: handleAs((*Chat).handleTool)},
	cmdToolCancel: {change: true, codec: toolCodec, handle: handleAs((*Chat).handleTool)},
	cmdTaskCancel: {change: true, codec: taskCodec, handle: handleAs((*Chat).handleTaskCancel)},

	cmdAskOpen:    {change: true, codec: askCodec, handle: handleAs((*Chat).handleAsk)},
	cmdAskAnswer:  {change: true, codec: askCodec, handle: handleAs((*Chat).handleAsk)},
	cmdAskCancel:  {change: true, codec: askCodec, handle: handleAs((*Chat).handleAsk)},
	cmdAskTimeout: {handle: handleAs((*Chat).handleAsk)},

	cmdAddMember:    {change: true, codec: memberCodec, handle: handleAs((*Chat).handleMember)},
	cmdRemoveMember: {change: true, codec: memberCodec, handle: handleAs((*Chat).handleMember)},
	cmdUpdateMember: {change: true, codec: memberCodec, handle: handleAs((*Chat).handleMember)},

	cmdArchive:  {archived: true, codec: lifecycleCodec, handle: handleAs((*Chat).handleLifecycle)},
	cmdDelete:   {archived: true, codec: lifecycleCodec, handle: handleAs((*Chat).handleLifecycle)},
	cmdFork:     {handle: handleAs((*Chat).handleLifecycle)},
	cmdShutdown: {handle: handleAs((*Chat).handleLifecycle)},

	cmdArtifactPut: {change: true, codec: artifactCodec, handle: handleAs((*Chat).handleArtifact)},

	cmdTurnDone:     {handle: handleAs((*Chat).handleTurnDone)},
	cmdTurnUpdate:   {handle: handleAs((*Chat).handleTurnUpdate)},
	cmdToolResult:   {change: true, codec: toolResultCodec, handle: handleAs((*Chat).handleToolResult)},
	cmdTaskPoll:     {handle: handleAs((*Chat).handleTaskPoll)},
	cmdTaskPollDone: {handle: handleAs((*Chat).handleTaskPollDone)},
}

// init 在进程启动期校验规格表闭合性：坏表直接 panic，不带着不一致的契约上线。
// 这里只能校验表中已有的行；"kind 常量是否全部登记"由 command_spec_test.go
// 扫描 types.go 兜底（新增常量漏登记 = 测试失败）。
func init() {
	for kind, spec := range commandSpecs {
		if spec.handle == nil {
			panic("agent: command kind " + string(kind) + " has no handler")
		}
		if (spec.codec.encode == nil) != (spec.codec.decode == nil) {
			panic("agent: command kind " + string(kind) + " has a half codec")
		}
		if spec.change && spec.archived {
			panic("agent: command kind " + string(kind) + " is both change and archived-allowed")
		}
	}
}

// lookupCommandSpec 返回命令规格；未知 kind 返回 false（调用方按各自语义收口）。
func lookupCommandSpec(cmd command) (commandSpec, bool) {
	spec, ok := commandSpecs[cmd.kind()]
	return spec, ok
}
