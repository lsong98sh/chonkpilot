// state_codec.go 实现组件化状态行（schema v2）的编解码。
//
// 行布局与 agent.PersistedState 一一对应：
//
//	agent_state_messages        ord -> Message wire
//	agent_state_turns           ord -> TurnState wire（Steps/Request 为空）
//	agent_state_turn_steps      ord:index -> StepState
//	agent_state_turn_requests   ord -> RequestEnvelope
//	agent_state_asks            id -> AskState
//	agent_state_tasks           id -> TaskState
//	agent_state_artifacts       name -> ArtifactState
//
// 所有桶都以 agent_ 前缀命名，避免 data 层对裸 messages/turns 表名的自动索引。
package agentstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/chonkpilot/chonkpilot-data"
	agent "github.com/lsong98sh/chonkpilot-agent/agent"
)

const (
	stateMessagesBucket  = "agent_state_messages"
	stateTurnsBucket     = "agent_state_turns"
	stateTurnStepsBucket = "agent_state_turn_steps"
	stateTurnReqsBucket  = "agent_state_turn_requests"
	stateAsksBucket      = "agent_state_asks"
	stateTasksBucket     = "agent_state_tasks"
	stateArtifactsBucket = "agent_state_artifacts"

	// stateLayoutVersion 是组件行布局版本（meta.state_version）。
	// 0 = 旧格式（单快照 blob）；1 = 组件行。
	stateLayoutVersion = 1
)

var stateBuckets = []string{
	stateMessagesBucket, stateTurnsBucket, stateTurnStepsBucket,
	stateTurnReqsBucket, stateAsksBucket, stateTasksBucket, stateArtifactsBucket,
}

// stateMessageWire 是 Message 落库形态：基础 JSON + `json:"-"` 字段的 aux。
type stateMessageWire struct {
	agent.Message
	Aux messageAux `json:"aux"`
}

func encodeStateMessage(m agent.Message) (string, error) {
	raw, err := json.Marshal(stateMessageWire{Message: m, Aux: auxOfMessage(m)})
	if err != nil {
		return "", fmt.Errorf("agentstore: message 行编码失败: %w", err)
	}
	return string(raw), nil
}

func decodeStateMessage(raw string) (agent.Message, error) {
	var w stateMessageWire
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		return agent.Message{}, fmt.Errorf("agentstore: message 行解码失败: %w", err)
	}
	applyMessageAux(&w.Message, w.Aux)
	return w.Message, nil
}

// stateTurnWire 是 TurnState 落库形态（Interruptibility 是派生的 "-" 字段）。
type stateTurnWire struct {
	agent.TurnState
	Aux turnAux `json:"aux"`
}

func encodeStateTurn(t agent.TurnState) (string, error) {
	t.Steps = nil
	t.Request = nil
	raw, err := json.Marshal(stateTurnWire{TurnState: t, Aux: turnAux{Interruptibility: t.Interruptibility}})
	if err != nil {
		return "", fmt.Errorf("agentstore: turn 行编码失败: %w", err)
	}
	return string(raw), nil
}

func decodeStateTurn(raw string) (agent.TurnState, error) {
	var w stateTurnWire
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		return agent.TurnState{}, fmt.Errorf("agentstore: turn 行解码失败: %w", err)
	}
	w.TurnState.Interruptibility = w.Aux.Interruptibility
	return w.TurnState, nil
}

func encodeStateJSON(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("agentstore: 状态行编码失败: %w", err)
	}
	return string(raw), nil
}

// stateStepKey 是 steps 桶的行键：turnOrd:stepIndex（各 20 位零填充，字典序即数值序）。
func stateStepKey(turnOrd uint64, index int) string {
	return ordKey(turnOrd) + ":" + ordKey(uint64(index))
}

func parseStateStepKey(key string) (turnOrd uint64, index int, ok bool) {
	parts := strings.SplitN(key, ":", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	ord, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	idx, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return ord, int(idx), true
}

func putStateMessage(tx *data.Tx, ord uint64, m agent.Message) error {
	raw, err := encodeStateMessage(m)
	if err != nil {
		return err
	}
	return tx.Put(stateMessagesBucket, ordKey(ord), data.Record{"data": raw})
}

func putStateTurn(tx *data.Tx, ord uint64, turn agent.TurnState) error {
	raw, err := encodeStateTurn(turn)
	if err != nil {
		return err
	}
	return tx.Put(stateTurnsBucket, ordKey(ord), data.Record{"turn_id": turn.TurnID, "data": raw})
}

func putStateStep(tx *data.Tx, turnOrd uint64, st agent.StepState) error {
	raw, err := encodeStateJSON(st)
	if err != nil {
		return err
	}
	return tx.Put(stateTurnStepsBucket, stateStepKey(turnOrd, st.Index), data.Record{"data": raw})
}

func putStateRequest(tx *data.Tx, turnOrd uint64, req *agent.RequestEnvelope) error {
	if req == nil {
		return nil
	}
	raw, err := encodeStateJSON(req)
	if err != nil {
		return err
	}
	return tx.Put(stateTurnReqsBucket, ordKey(turnOrd), data.Record{"data": raw})
}

func putStateEntity(tx *data.Tx, bucket, key, idField string, id string, v any) error {
	raw, err := encodeStateJSON(v)
	if err != nil {
		return err
	}
	return tx.Put(bucket, key, data.Record{idField: id, "data": raw})
}

// clearStateBuckets 清空全部组件桶（整快照替换/懒迁移用）。
// ForEach 回调内不得改表：先收集 key，再统一删除。
func clearStateBuckets(tx *data.Tx) error {
	for _, bucket := range stateBuckets {
		var keys []string
		if err := tx.ForEach(bucket, func(key string, _ data.Record) error {
			keys = append(keys, key)
			return nil
		}); err != nil {
			return err
		}
		for _, key := range keys {
			if err := tx.Delete(bucket, key); err != nil && !errors.Is(err, data.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}
func decodeStateJSON[T any](raw string) (T, error) {
	var v T
	if raw == "" {
		return v, fmt.Errorf("agentstore: 状态行缺少 data")
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return v, fmt.Errorf("agentstore: 状态行解码失败: %w", err)
	}
	return v, nil
}

// readPersistedState 从组件桶组装 PersistedState。
//
// meta 来自 metaRow.snapshot（schema v2 起只含非列表字段）；列表按行键顺序读取：
// messages/turns 用 ord 键（追加序），steps 用 turnOrd:index，requests 用 turnOrd，
// 实体按 ID/Name upsert。
func readPersistedState(tx *data.Tx, m metaRow) (*agent.PersistedState, error) {
	var meta agent.Snapshot
	if m.snapshot != "" {
		snap, err := decodeSnapshot([]byte(m.snapshot))
		if err != nil {
			return nil, err
		}
		if snap != nil {
			meta = *snap
		}
	}
	if meta.ChatID == "" {
		status := m.status
		if status == "" {
			status = agent.ChatCreated
		}
		meta = agent.Snapshot{
			ChatID:        m.chatID,
			SchemaVersion: agent.SnapshotSchemaVersion,
			Revision:      m.revision,
			Chat:          agent.ChatState{ChatID: m.chatID, Status: status, Revision: m.revision},
		}
	}
	// 列表一律来自组件行。
	meta.Messages = nil
	meta.Turns = nil
	meta.Tasks = nil
	meta.Asks = nil
	meta.Artifacts = nil

	p := &agent.PersistedState{Meta: meta}

	if err := tx.ForEach(stateMessagesBucket, func(_ string, rec data.Record) error {
		msg, err := decodeStateMessage(recordString(rec, "data"))
		if err != nil {
			return err
		}
		p.Messages = append(p.Messages, msg)
		return nil
	}); err != nil {
		return nil, err
	}

	ordToPos := make(map[uint64]int)
	if err := tx.ForEach(stateTurnsBucket, func(key string, rec data.Record) error {
		turn, err := decodeStateTurn(recordString(rec, "data"))
		if err != nil {
			return err
		}
		ord := parseOrdKey(key)
		ordToPos[ord] = len(p.Turns)
		p.Turns = append(p.Turns, agent.PersistedTurn{Turn: turn})
		return nil
	}); err != nil {
		return nil, err
	}

	if err := tx.ForEach(stateTurnStepsBucket, func(key string, rec data.Record) error {
		ord, _, ok := parseStateStepKey(key)
		if !ok {
			return fmt.Errorf("agentstore: 非法 step 行键 %q", key)
		}
		pos, ok := ordToPos[ord]
		if !ok {
			return fmt.Errorf("agentstore: step 行 %q 对应的 turn 不存在", key)
		}
		st, err := decodeStateJSON[agent.StepState](recordString(rec, "data"))
		if err != nil {
			return err
		}
		p.Turns[pos].Steps = append(p.Turns[pos].Steps, st)
		return nil
	}); err != nil {
		return nil, err
	}

	if err := tx.ForEach(stateTurnReqsBucket, func(key string, rec data.Record) error {
		ord := parseOrdKey(key)
		pos, ok := ordToPos[ord]
		if !ok {
			return fmt.Errorf("agentstore: request 行 %q 对应的 turn 不存在", key)
		}
		req, err := decodeStateJSON[agent.RequestEnvelope](recordString(rec, "data"))
		if err != nil {
			return err
		}
		reqCopy := req
		p.Turns[pos].Request = &reqCopy
		return nil
	}); err != nil {
		return nil, err
	}

	if err := tx.ForEach(stateAsksBucket, func(_ string, rec data.Record) error {
		a, err := decodeStateJSON[agent.AskState](recordString(rec, "data"))
		if err != nil {
			return err
		}
		p.Asks = append(p.Asks, a)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := tx.ForEach(stateTasksBucket, func(_ string, rec data.Record) error {
		x, err := decodeStateJSON[agent.TaskState](recordString(rec, "data"))
		if err != nil {
			return err
		}
		p.Tasks = append(p.Tasks, x)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := tx.ForEach(stateArtifactsBucket, func(_ string, rec data.Record) error {
		a, err := decodeStateJSON[agent.ArtifactState](recordString(rec, "data"))
		if err != nil {
			return err
		}
		p.Artifacts = append(p.Artifacts, a)
		return nil
	}); err != nil {
		return nil, err
	}
	return p, nil
}
