// Package transport 是与业务无关的进程间传输层（**类型别名转发**）。
//
// TOPO 收敛（2026-11-27，S3/G5）：实现唯一在 `chonkpilot-plugin-framework/protocol`
// （宿主模块本就可依赖 plugin 模块，二者共用同一套帧语义与后端）。本包只保留别名，
// 调用点（`pluginclient` / 宿主装配 / 测试）逐字不变；原先 480 行重复实现已删除，
// 顺带补上 plugin 侧已有的 `WriteTimeout`（单帧写上限，对端不读时不永久阻塞）。
//
// 帧 = 每条 WebSocket 文本消息一帧（req / res / evt / ctl）；后端只有 ws（S4：UDS/TCP 已删）。
package transport

import (
	"context"

	protocol "github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
)

// ── 类型别名 ────────────────────────────────────────────────────────

type (
	Backend       = protocol.Backend
	Kind          = protocol.Kind
	Frame         = protocol.Frame
	Result        = protocol.Result
	Principal     = protocol.Principal
	Authenticator = protocol.Authenticator
	Options       = protocol.Options
	Conn          = protocol.Conn
	Endpoint      = protocol.Endpoint
	Dialer        = protocol.Dialer
)

// ── 常量 / 变量转发 ───────────────────────────────────────────────

const (
	BackendWS = protocol.BackendWS

	KindReq = protocol.KindReq
	KindRes = protocol.KindRes
	KindEvt = protocol.KindEvt
	KindCtl = protocol.KindCtl

	DefaultMaxFrameBytes = protocol.DefaultMaxFrameBytes
	DefaultMaxConns      = protocol.DefaultMaxConns
	DefaultInboundQueue  = protocol.DefaultInboundQueue
	DefaultWriteTimeout  = protocol.DefaultWriteTimeout

	CallTimeout = protocol.CallTimeout
)

var (
	NilPrincipal     = protocol.NilPrincipal
	ErrClosed        = protocol.ErrClosed
	ErrFrameTooLarge = protocol.ErrFrameTooLarge
)

// ── 函数转发 ───────────────────────────────────────────────────────

// Listen 建立监听点（uds / tcp / ws，由 Options.Backend 决定）。
func Listen(o Options) (Endpoint, error) { return protocol.Listen(o) }

// Dial 连接一个监听点。
func Dial(ctx context.Context, o Options) (Conn, error) { return protocol.Dial(ctx, o) }