// group.go —— 群聊落库两表（`group_participants` / `group_round_targets`，SESSION-COMP-1 P4-2 批次 E）。
//
// 口径与数据面 `groupParticipants{Load,Replace}` / `groupRoundTargets{Load,Save}` **逐字等价**：
//   - 两表都在**目录库（prjusr）**；主键首段恒为 `session_id`，`\x00` 分隔；
//   - 参与者名单：整表替换（未出现者删、出现者写；Seq = 入参顺序 1 基；重复 Agent 按首现；
//     既有行保留 created_at），**单事务**完成；
//   - 投递对象：`(session_id, round 6 位零填充)` 幂等覆盖；round<=0 读全部（按轮次升序）。
//
// 前缀读经「全表 ForEach + 前缀过滤」实现（store 端口无前缀 API；结果集与主键序不变）。
package sessioncomponent

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/lsong98sh/chonkpilot-agent/session/store"
	"github.com/lsong98sh/chonkpilot-util/convx"
	"github.com/lsong98sh/chonkpilot-util/jsonval"
)

const (
	groupParticipantsTable = "group_participants"
	groupRoundTargetsTable = "group_round_targets"
	// groupKeySep 是复合主键分隔符（会话 id / agent 名均不含 \x00）。
	groupKeySep = "\x00"
)

// GroupParticipant 是参与者名单一行。
type GroupParticipant struct {
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	Role      string `json:"role"`
	Seq       int    `json:"seq"`
}

// GroupRoundTarget 是一大轮次的投递对象。
type GroupRoundTarget struct {
	SessionID string   `json:"session_id"`
	Round     int      `json:"round"`
	Agents    []string `json:"agents"`
}

// groupParticipantKey 参与者主键：`<session_id>\x00<agent>`。
func groupParticipantKey(sessionID, agent string) string { return sessionID + groupKeySep + agent }

// groupRoundTargetKey 大轮次主键：`<session_id>\x00<round 6 位零填充>`。
func groupRoundTargetKey(sessionID string, round int) string {
	return fmt.Sprintf("%s%s%06d", sessionID, groupKeySep, round)
}

// GroupParticipantsLoadCmd 读参与者名单。
type GroupParticipantsLoadCmd struct{ SessionID string }

// GroupParticipantsLoad 读名单（Seq 升序、平局按 agent）。
func (c *Component) GroupParticipantsLoad(cmd GroupParticipantsLoadCmd) ([]GroupParticipant, error) {
	if cmd.SessionID == "" {
		return nil, Err(CodeInvalid, "session_id required")
	}
	cat, release, err := c.catalog()
	if err != nil {
		return nil, Err(CodeBackend, "打开目录库: %v", err)
	}
	defer release()
	prefix := cmd.SessionID + groupKeySep
	out := make([]GroupParticipant, 0)
	if err := cat.Table(groupParticipantsTable).ForEach(func(k string, rec store.Record) error {
		if !strings.HasPrefix(k, prefix) {
			return nil
		}
		agent := sval(rec["agent"])
		if agent == "" {
			agent = strings.TrimPrefix(k, prefix)
		}
		out = append(out, GroupParticipant{
			SessionID: cmd.SessionID,
			Agent:     agent,
			Role:      sval(rec["role"]),
			Seq:       intOfRecord(rec["seq"]),
		})
		return nil
	}); err != nil {
		return nil, Err(CodeBackend, "读参与者名单: %v", err)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].Agent < out[j].Agent
	})
	return out, nil
}

// GroupParticipantsSaveCmd 整表替换参与者名单（Seq 按 List 顺序重排）。
type GroupParticipantsSaveCmd struct {
	SessionID string
	List      []GroupParticipant
}

// GroupParticipantsSave 单事务整表替换。
func (c *Component) GroupParticipantsSave(cmd GroupParticipantsSaveCmd) error {
	if cmd.SessionID == "" {
		return Err(CodeInvalid, "session_id required")
	}
	seen := make(map[string]bool, len(cmd.List))
	roles := make(map[string]string, len(cmd.List))
	order := make([]string, 0, len(cmd.List))
	for _, p := range cmd.List {
		agent := strings.TrimSpace(p.Agent)
		if agent == "" || seen[agent] {
			continue
		}
		seen[agent] = true
		roles[agent] = p.Role
		order = append(order, agent)
	}
	cat, release, err := c.catalog()
	if err != nil {
		return Err(CodeBackend, "打开目录库: %v", err)
	}
	defer release()
	prefix := cmd.SessionID + groupKeySep
	now := c.nowStr()
	if err := cat.Update(func(tx store.Tx) error {
		existing := make(map[string]string, len(order))
		var toDelete []string
		if err := tx.ForEach(groupParticipantsTable, func(k string, rec store.Record) error {
			if !strings.HasPrefix(k, prefix) {
				return nil
			}
			agent := strings.TrimPrefix(k, prefix)
			if seen[agent] {
				existing[agent] = sval(rec["created_at"])
				return nil
			}
			toDelete = append(toDelete, k)
			return nil
		}); err != nil {
			return err
		}
		for _, k := range toDelete {
			if err := tx.Delete(groupParticipantsTable, k); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		for i, agent := range order {
			createdAt := existing[agent]
			if createdAt == "" {
				createdAt = now
			}
			rec := store.Record{
				"session_id": cmd.SessionID, "agent": agent, "role": roles[agent],
				"seq": i + 1, "created_at": createdAt, "updated_at": now,
			}
			if err := tx.Put(groupParticipantsTable, groupParticipantKey(cmd.SessionID, agent), rec); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return Err(CodeBackend, "写参与者名单: %v", err)
	}
	return nil
}

// GroupRoundTargetsLoadCmd 读投递对象（`Round <= 0` = 全部）。
type GroupRoundTargetsLoadCmd struct {
	SessionID string
	Round     int
}

// GroupRoundTargetsLoad 读投递对象（round>0 单条；否则全部按轮次升序）。
func (c *Component) GroupRoundTargetsLoad(cmd GroupRoundTargetsLoadCmd) ([]GroupRoundTarget, error) {
	if cmd.SessionID == "" {
		return nil, Err(CodeInvalid, "session_id required")
	}
	cat, release, err := c.catalog()
	if err != nil {
		return nil, Err(CodeBackend, "打开目录库: %v", err)
	}
	defer release()
	t := cat.Table(groupRoundTargetsTable)
	if cmd.Round > 0 {
		var rec store.Record
		ok, err := t.Get(groupRoundTargetKey(cmd.SessionID, cmd.Round), &rec)
		if err != nil {
			return nil, Err(CodeBackend, "读投递对象: %v", err)
		}
		if !ok {
			return []GroupRoundTarget{}, nil
		}
		return []GroupRoundTarget{groupRoundTargetOf(rec, cmd.SessionID, cmd.Round)}, nil
	}
	prefix := cmd.SessionID + groupKeySep
	out := make([]GroupRoundTarget, 0)
	if err := t.ForEach(func(k string, rec store.Record) error {
		if !strings.HasPrefix(k, prefix) {
			return nil
		}
		out = append(out, groupRoundTargetOf(rec, cmd.SessionID, 0))
		return nil
	}); err != nil {
		return nil, Err(CodeBackend, "读投递对象: %v", err)
	}
	return out, nil
}

// GroupRoundTargetsSaveCmd 写某轮次的投递对象（幂等覆盖）。
type GroupRoundTargetsSaveCmd struct {
	SessionID string
	Round     int
	Agents    []string
}

// GroupRoundTargetsSave 幂等覆盖写入（round < 1 → 错误）。
func (c *Component) GroupRoundTargetsSave(cmd GroupRoundTargetsSaveCmd) error {
	if cmd.SessionID == "" {
		return Err(CodeInvalid, "session_id required")
	}
	if cmd.Round <= 0 {
		return Err(CodeInvalid, "round must be >= 1")
	}
	agents := cmd.Agents
	if agents == nil {
		agents = []string{}
	}
	cat, release, err := c.catalog()
	if err != nil {
		return Err(CodeBackend, "打开目录库: %v", err)
	}
	defer release()
	rec := store.Record{
		"session_id": cmd.SessionID, "round": cmd.Round, "agents": agents,
		"updated_at": c.nowStr(),
	}
	if err := cat.Table(groupRoundTargetsTable).Upsert(groupRoundTargetKey(cmd.SessionID, cmd.Round), rec); err != nil {
		return Err(CodeBackend, "写投递对象: %v", err)
	}
	return nil
}

// groupRoundTargetOf 由落库行构造结果（列缺失时用调用方上下文兜底）。
func groupRoundTargetOf(rec store.Record, sessionID string, round int) GroupRoundTarget {
	sid := sval(rec["session_id"])
	if sid == "" {
		sid = sessionID
	}
	r := intOfRecord(rec["round"])
	if r == 0 {
		r = round
	}
	return GroupRoundTarget{SessionID: sid, Round: r, Agents: groupStrList(rec["agents"])}
}

// groupStrList 取行内字符串数组列（落库为 JSON 数组；异常形态为 JSON 文本 → 兼容解析）。
func groupStrList(v any) []string {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		var arr []string
		if json.Unmarshal([]byte(t), &arr) == nil {
			return arr
		}
		return []string{t}
	}
	return nil
}

// intOfRecord 读行内整数列（数值走 jsonval；字符串按连续数字前缀宽松解析，与数据面
// `intOfRecord` 的 Sscanf 口径一致）。
func intOfRecord(v any) int {
	if s, ok := v.(string); ok {
		return convx.IntLoose(s)
	}
	return jsonval.Int(v)
}
