// Package taskx 是「统一异步单次调用外壳」（单次调用）。
//
// 外壳只认识机制，不认识业务：
//
//   - Spec 描述闸门（Async）、尝试预算（AttemptLimits / Retries）、时间源与退避；
//   - Handler 承接三次内部决策（OnAttemptError / OnTick）与两次对外终态（OnComplete / OnError）；
//   - Action 是在独立 goroutine 中执行的一次业务尝试；
//   - Job 是可并发调用的句柄：Report / Arm / Cancel 等，本身不阻塞调用方。
//
// 总超时来自调用方 ctx 的 deadline（没有 TotalTimeout 字段）。外壳自身跑在独立
// goroutine，调用方（如 session 消息循环）不需要 Wait。
//
// 本包是仓库「无状态 utility」约定的**显式例外**：它按设计需要持 goroutine、
// 同步原语与定时器，但只依赖标准库，不引入日志或业务依赖。
package taskx
