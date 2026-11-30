// turn.go —— 轮次状态别名（唯一来源 = `chonkpilot-agent/types`）。
//
// 显式开轮 / 关轮 / 收口 API（`OpenTurn` / `CloseTurn` / `Finish` / `Abort` 及其
// `*Cmd` / `*Res`）生产零调用，已于批次 3 删除；轮次行由宿主按自身路径写入。
// 本文件仅保留状态字符串别名（`maintenance.go` 的启动清理按 `TurnRunning` 扫描遗留轮次）。
package sessioncomponent

import (
	llmtypes "github.com/lsong98sh/chonkpilot-agent/types"
)

// TurnRunning 是启动清理扫描遗留轮次的唯一状态别名（唯一来源 = types.TurnStatusRunning）。
const TurnRunning = string(llmtypes.TurnStatusRunning)
