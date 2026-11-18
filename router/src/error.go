// 统一错误分类的**别名再导出**（定义处 = `internal/canon/error.go`）。
//
// 对外签名逐字不变：`ErrorKind` / `ErrorXxx` 常量 / `Error` 类型由别名与常量转发；根包内部
// 调用点（`newError` / `kindFromStatus` / `newStatusError` / `toError` / `retryableFor`）以函数
// 转发保持逐字不变（适配器侧可直接用 canon 的导出名，见 `internal/adaptor/errors.go`）。
//
// **退避计算不做根包再导出**：唯一实现 = `canon.DefaultPolicy`（`Decide`）；旧 `RetryWait` /
// 固定 1s·2s·4s… 封顶 30s 的并行实现已删除（口径重复会让两处退避漂移）。
package router

import (
	"github.com/lsong98sh/chonkpilot-agent/router/internal/canon"
)

// ErrorKind 是统一错误分类（可重试：network / timeout / rate_limit / server；不可重试：auth /
// protocol / invalid）。
type ErrorKind = canon.ErrorKind

// 错误分类取值。
const (
	ErrorNetwork   = canon.ErrorNetwork
	ErrorTimeout   = canon.ErrorTimeout
	ErrorRateLimit = canon.ErrorRateLimit
	ErrorServer    = canon.ErrorServer
	ErrorAuth      = canon.ErrorAuth
	ErrorProtocol  = canon.ErrorProtocol
	ErrorInvalid   = canon.ErrorInvalid
)

// Error 是分类错误（适配器返回、事件携带、Call 前置校验共用同一类型）。
type Error = canon.Error

// 构造 / 分类转发（实现唯一处 = canon；根包白盒与调用点口径逐字不变）。
var (
	newError       = canon.NewError
	kindFromStatus = canon.KindFromStatus
	newStatusError = canon.NewStatusError
	toError        = canon.ToError
	retryableFor   = canon.RetryableFor
)
