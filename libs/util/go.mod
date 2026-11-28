module github.com/lsong98sh/chonkpilot-util

go 1.26.0

// 唯一第三方依赖（2026-10-31 起，仅 encodingx 使用）：纯 Go 编码表，无 cgo / 无 init 副作用。
// sandbox（Low IL / Job）**只用标准库**（syscall.NewLazyDLL 直调 Win32），不引入 x/sys。
require golang.org/x/text v0.43.0
