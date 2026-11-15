// 压缩的纯计算部分：CAS 判定、摘要消息 / 快照消息构造、压缩输入构造，以及
// 一次完整压缩（摘要 → CAS 回填）的编排（副作用全部经 `SnapshotStore` / `Summarizer` 端口）。
//
// 四步压缩策略（2026-11-14）：
//  1. 2.3 输入 = 全部历史消息（去掉 system，保留既有摘要）+ 末尾**追加**压缩要求
//     （`CompressionInput`；与旧 payload 复用口径不同）；
//  2. 回填 = 会话快照 `[system 摘要]`（2.3 语义 = 全量压缩，不保留旧历史原文）、
//     `snapshot_turn = Anchor`（最后一个历史轮；`CommitSummary`）；
//  3. CAS = 仅当快照仍停在压缩基准时才写，否则丢弃（同时天然保证 `snapshot_turn` 单调不减）。
//
// 旧三段口径的函数（`Due` / `PromptMessages` / `SnapshotMessages` / `CompressOnce`）保留供
// 既有调用方 / 测试使用，宿主四步路径不再调用。
package session

import (
	"context"
	"strings"
)

// SummaryPrefix 是摘要消息前缀（与既有压缩快照同形，前端 / 历史识别口径不变）。
const SummaryPrefix = "[已压缩早前对话] "

// CompressionJob 是一次压缩的输入（全部来自组装结果，压缩期间不再读消息表）。
type CompressionJob struct {
	InstanceID string
	SessionID  string
	TurnID     string    // 当前进行中的 turn（仅日志）
	Anchor     string    // 新 snapshot_turn = Assembly.LastTurnID（CAS 期望值）
	Payload    []Message // 刚发出的 payload（含 system；压缩时去掉 system）
	Retain     []Message // 保留段（简化区 + 完整区的**历史轮**；当前轮不写入快照）
}

// NewJob 由组装结果构造压缩任务（Anchor 空 = 无已完成轮 → 调用方不应触发）。
func NewJob(r Result, instanceID, sessionID, turnID string) CompressionJob {
	return CompressionJob{
		InstanceID: instanceID,
		SessionID:  sessionID,
		TurnID:     turnID,
		Anchor:     r.LastTurnID,
		Payload:    r.Context.Messages,
		Retain:     r.RetainedMessages(),
	}
}

// Due 判定是否达压缩阈值（旧三段语义；四步策略（2026-11-14）起组装侧不再使用，
// 保留函数体仅为兼容旧调用方，宿主新路径的阈值判定见 `TokenUsage.Total` + 项目级触发值）。
func Due(u TokenUsage, keepFullTokens, briefBudget int) bool {
	budget := 0
	if keepFullTokens > 0 {
		budget += keepFullTokens
	}
	if briefBudget > 0 {
		budget += briefBudget
	}
	if budget <= 0 {
		return false
	}
	return u.History > budget
}

// PromptMessages 构造压缩请求消息：**去掉全部 system**、把最后一条 user 换成压缩要求。
// 返回 ok=false = payload 里没有 user 消息 / 唯一一条就是 user（无历史可压缩）→ 无从压缩。
func PromptMessages(payload []Message, requirement string) ([]Message, bool) {
	out := make([]Message, 0, len(payload))
	lastUser := -1
	for _, m := range payload {
		if m.Role == "system" {
			continue
		}
		out = append(out, m)
		if m.Role == "user" {
			lastUser = len(out) - 1
		}
	}
	if lastUser < 0 || lastUser == 0 {
		return nil, false // 无 user / 唯一一条就是 user（无历史可压缩）
	}
	out = out[:lastUser]
	out = append(out, Message{Role: "user", Content: requirement})
	return out, true
}

// CASAccept 判定 CAS 是否命中：当前快照轮次必须仍等于压缩基准。
// 快照只会被终态写（新一轮）或压缩本身推进 → 不等即"已推进过"，本次结果必须丢弃
// （同时天然保证 `snapshot_turn` 单调不减：只在等于基准时写入同名值）。
func CASAccept(current, anchor string) bool {
	return anchor != "" && current == anchor
}

// SnapshotMessages 构造压缩后的快照消息：`[system 摘要] + 保留段`。
func SnapshotMessages(summary string, retain []Message) []Message {
	msgs := make([]Message, 0, len(retain)+1)
	msgs = append(msgs, Message{Role: "system", Content: SummaryPrefix + summary})
	msgs = append(msgs, retain...)
	return msgs
}

// CommitResult 是一次快照回填的结果（供宿主按既有文案记日志）。
type CommitResult struct {
	Written  bool     // 已写入快照
	CASMiss  bool     // CAS 基准不符 → 本次结果被丢弃
	Snapshot Snapshot // 写前读到的当前快照（CAS 判定值；无快照 = Found=false）
	Messages int      // 写入的消息条数（含摘要；Written 时有效）
}

// Commit 把摘要写回会话快照（**单事务**：摘要 + snapshot_turn 同一条记录），并做 CAS 判定。
//
// 无快照 → 丢弃（保守：不在无快照会话上凭空造快照）；CAS 不符 → 丢弃（不覆盖）。
func Commit(ctx context.Context, store SnapshotStore, job CompressionJob, summary string) (CommitResult, error) {
	cur, err := store.Current(ctx)
	if err != nil {
		return CommitResult{}, err
	}
	res := CommitResult{Snapshot: cur}
	if !cur.Found {
		return res, nil
	}
	if !CASAccept(cur.Turn, job.Anchor) {
		res.CASMiss = true
		return res, nil
	}
	msgs := SnapshotMessages(summary, job.Retain)
	if err := store.Commit(ctx, Snapshot{Found: true, Turn: job.Anchor, Messages: msgs}); err != nil {
		return CommitResult{}, err
	}
	res.Written, res.Messages = true, len(msgs)
	return res, nil
}

// CompressionInput 构造四步策略 2.3 的压缩输入：**去掉 system**（系统提示词 / 其他注入），
// 末尾**追加**一条 user 压缩要求（不替换既有最后一条 user；四步口径与旧 payload 复用不同）。
//
// 例外（工程细节，避免多次压缩丢失更早内容）：既有**摘要**（`SummaryPrefix` 开头的 system）
// 属于历史内容，保留在最前，供本次摘要合并。
//
// 返回 nil = 历史里没有可压缩的消息（调用方应按 2.4 处理）。
func CompressionInput(history []Message, requirement string) []Message {
	out := make([]Message, 0, len(history)+1)
	for _, m := range history {
		if m.Role == "system" {
			if strings.HasPrefix(m.Content, SummaryPrefix) {
				out = append(out, m) // 既有摘要 = 历史内容的压缩态，保留参与再压缩
			}
			continue
		}
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil
	}
	return append(out, Message{Role: "user", Content: requirement})
}

// SummaryMessage 构造压缩摘要消息（`[system 摘要]` + 可选 Meta）。
//
// Meta 只随快照落盘 / 门面透传，不发给 LLM（组装侧只读 Role/Content）。四步策略用它携带
// `{"compress":{"compressed_from":…,"simplified_from":…}}` 标识。
func SummaryMessage(summary string, meta map[string]any) Message {
	return Message{Role: "system", Content: SummaryPrefix + summary, Meta: meta}
}

// CommitSummary 把一次**全量压缩**（2.3：不保留旧历史原文）写入会话快照，并做 CAS 判定：
// 快照消息 = `[system 摘要]`、`snapshot_turn = anchor`（最后一个历史轮）。
//
// 无快照 → 丢弃（保守：不在无快照会话上凭空造快照）；CAS 不符 → 丢弃（快照已被推进，
// 本次结果仍在内存使用，由调用方记日志）。
func CommitSummary(ctx context.Context, store SnapshotStore, anchor string, summary Message) (CommitResult, error) {
	cur, err := store.Current(ctx)
	if err != nil {
		return CommitResult{}, err
	}
	res := CommitResult{Snapshot: cur}
	if !cur.Found {
		return res, nil
	}
	if !CASAccept(cur.Turn, anchor) {
		res.CASMiss = true
		return res, nil
	}
	if err := store.Commit(ctx, Snapshot{Found: true, Turn: anchor, Messages: []Message{summary}}); err != nil {
		return CommitResult{}, err
	}
	res.Written, res.Messages = true, 1
	return res, nil
}

// CompressOnce 一次完整压缩：构造 payload → 摘要（Summarizer 端口）→ CAS 回填快照。
// 返回 Written=true 表示已写入快照；false = 无需压缩 / CAS 丢弃（均非错误）。
func CompressOnce(ctx context.Context, store SnapshotStore, sum Summarizer, job CompressionJob, requirement string) (CommitResult, error) {
	if job.Anchor == "" {
		return CommitResult{}, nil
	}
	payload, ok := PromptMessages(job.Payload, requirement)
	if !ok {
		return CommitResult{}, nil
	}
	summary, err := sum.Summarize(ctx, payload)
	if err != nil {
		return CommitResult{}, err
	}
	return Commit(ctx, store, job, summary)
}
